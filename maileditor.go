// Package maileditor is a block-based email template engine for Laravel for Go: templates are a
// list of blocks (heading, button, hero, product card, countdown...) stored as JSON, rendered into
// bulletproof email HTML (MSO/VML, dark mode, media queries) and plain text, with {{variables}},
// {{#if}} and {{#each}}. It adds the template tables (versions, variants, activity, categories,
// themes, brand kits, schedules...), a review workflow with locks, A/B variant selection, JSON
// import/export, quality, spam and accessibility checks, a link checker, the preview and countdown
// image routes and the mail-editor:make-template and mail-editor:release-locks commands.
package maileditor

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/mail"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/str"
	"go.laravel.com/web"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// Config is the package config.
type Config struct {
	// AppURL (APP_URL) prefixes the countdown image URL. Default http://localhost.
	AppURL string
	// DefaultSettings are the settings MakeTemplate gives new templates.
	DefaultSettings Props
	// LockTimeout is how long Lock holds a template. Default 30 minutes.
	LockTimeout time.Duration
	// Blocks are custom blocks, added after (or replacing) the built-in ones.
	Blocks []BlockType
}

// DefaultConfig is the config without env vars.
func DefaultConfig() Config {
	return Config{AppURL: "http://localhost", LockTimeout: 30 * time.Minute, DefaultSettings: Props{
		"primary_color": "#378ADD", "bg_color": "#f8f9fa", "font_family": "Arial, sans-serif",
		"dark_bg_color": "#1a1a1a", "dark_text_color": "#e0e0e0",
	}}
}

// Package registers the migrations, the preview and countdown routes and the commands.
type Package struct {
	configure []func(cfg *Config)
	config    Config
	blocks    map[string]BlockType
	order     []string
}

// New returns the package, usable unregistered for rendering. configure runs after the env vars.
func New(configure ...func(cfg *Config)) *Package {
	p := &Package{configure: configure}
	cfg := DefaultConfig()
	for _, c := range configure {
		c(&cfg)
	}
	p.setConfig(cfg)
	return p
}

// WithConfig returns a package with exactly cfg (plus the built-in blocks).
func WithConfig(cfg Config) *Package {
	p := &Package{}
	p.setConfig(cfg)
	return p
}

func (p *Package) setConfig(cfg Config) {
	p.config, p.blocks, p.order = cfg, map[string]BlockType{}, nil
	for _, b := range append(BuiltinBlocks(), cfg.Blocks...) {
		b.Category = cmp.Or(b.Category, "content")
		if _, seen := p.blocks[b.Type]; !seen {
			p.order = append(p.order, b.Type)
		}
		p.blocks[b.Type] = b
	}
}

// Register reads APP_URL and adds the migrations, the commands and GET /mail-editor/preview and
// /mail-editor/countdown in the web group (named mail-editor.preview and mail-editor.countdown).
func (p *Package) Register(app *laravel.Registrar) error {
	cfg := DefaultConfig()
	cfg.AppURL = app.Env().String("APP_URL", cfg.AppURL)
	for _, c := range p.configure {
		c(&cfg)
	}
	p.setConfig(cfg)
	app.Services(p)
	app.Migrations(Migrations...)
	app.Commands(&MakeTemplateCommand{}, &ReleaseLocksCommand{})
	app.Web(func(route *routing.Router, _ *config.Config) {
		route.Get("/mail-editor/preview", p.PreviewHandler).Name("mail-editor.preview")
		route.Get("/mail-editor/countdown", CountdownHandler).Name("mail-editor.countdown")
	})
	return nil
}

// From resolves the registered package.
func From(ctx context.Context) *Package { return laravel.ServicesOf[*Package](ctx) }

func now(ctx context.Context) time.Time { return date.Now(ctx).UTC() }

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ---- Enums ----

// TemplateStatus is the review state: draft → review → approved (or back to draft).
type TemplateStatus string

const (
	StatusDraft    TemplateStatus = "draft"
	StatusReview   TemplateStatus = "review"
	StatusApproved TemplateStatus = "approved"
)

// AllowedTransitions are the statuses s may move to.
func (s TemplateStatus) AllowedTransitions() []TemplateStatus {
	switch s {
	case StatusDraft:
		return []TemplateStatus{StatusReview}
	case StatusReview:
		return []TemplateStatus{StatusApproved, StatusDraft}
	case StatusApproved:
		return []TemplateStatus{StatusDraft}
	}
	return nil
}

// CanTransitionTo reports whether s may move to target.
func (s TemplateStatus) CanTransitionTo(target TemplateStatus) bool {
	return slices.Contains(s.AllowedTransitions(), target)
}

// ErrInvalidTransition is wrapped by the workflow methods' errors for a forbidden move.
var ErrInvalidTransition = errors.New("invalid status transition")

// TemplateCategory is the template type: transactional, marketing or notification.
type TemplateCategory string

const (
	CategoryTransactional TemplateCategory = "transactional"
	CategoryMarketing     TemplateCategory = "marketing"
	CategoryNotification  TemplateCategory = "notification"
)

// ActivityAction is what an Activity records.
type ActivityAction string

const (
	ActionCreated            ActivityAction = "created"
	ActionUpdated            ActivityAction = "updated"
	ActionApproved           ActivityAction = "approved"
	ActionRejected           ActivityAction = "rejected"
	ActionSubmittedForReview ActivityAction = "submitted_for_review"
	ActionExported           ActivityAction = "exported"
	ActionLocked             ActivityAction = "locked"
	ActionUnlocked           ActivityAction = "unlocked"
	ActionVersionCreated     ActivityAction = "version_created"
	ActionVersionRestored    ActivityAction = "version_restored"
	ActionTestSent           ActivityAction = "test_sent"
	ActionBrandKitApplied    ActivityAction = "brand_kit_applied"
	ActionThemeApplied       ActivityAction = "theme_applied"
	ActionImported           ActivityAction = "imported"
)

// ScheduleStatus is a Schedule's state.
type ScheduleStatus string

const (
	SchedulePending    ScheduleStatus = "pending"
	ScheduleProcessing ScheduleStatus = "processing"
	ScheduleSent       ScheduleStatus = "sent"
	ScheduleFailed     ScheduleStatus = "failed"
	ScheduleCancelled  ScheduleStatus = "cancelled"
)

// ---- Events (dispatched with event.Dispatch) ----

// StatusChanged is dispatched by SubmitForReview, Approve and RejectToDraft.
type StatusChanged struct {
	TemplateID int64
	From, To   TemplateStatus
}

// TemplateLocked is dispatched by Lock.
type TemplateLocked struct {
	TemplateID int64
	LockedBy   string
}

// TemplateUnlocked is dispatched by Unlock.
type TemplateUnlocked struct{ TemplateID int64 }

// VersionCreated is dispatched by CreateVersion.
type VersionCreated struct{ TemplateID, VersionID, Number int64 }

// VersionRestored is dispatched by RestoreVersion.
type VersionRestored struct{ TemplateID, VersionID int64 }

// ---- Models ----

// Template is an email template (table email_templates).
type Template struct {
	ID            int64
	Name          string
	Slug          string
	Subject       string
	Preheader     *string
	Blocks        db.JSON[[]Block]
	Settings      *db.JSON[Props]
	Category      *TemplateCategory
	CategoryID    *int64 `db:"category_id"`
	IsActive      bool
	Status        TemplateStatus `db:",default"`
	LockedBy      *string
	LockedAt      *time.Time
	LockExpiresAt *time.Time
	ApprovedBy    *string
	ApprovedAt    *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
	DeletedAt     *time.Time
}

func (Template) TableName() string { return "email_templates" }

// Variant is an A/B variant of a template (email_template_variants).
type Variant struct {
	ID             int64
	TemplateID     int64 `db:"template_id"`
	Name           string
	Blocks         db.JSON[[]Block]
	Settings       *db.JSON[Props]
	SendPercentage int `db:",default"`
	IsWinner       bool
	SendsCount     int64
	OpensCount     int64
	ClicksCount    int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (Variant) TableName() string { return "email_template_variants" }

// Version is a snapshot of a template (email_template_versions).
type Version struct {
	ID            int64
	TemplateID    int64 `db:"template_id"`
	VersionNumber int64
	Blocks        db.JSON[[]Block]
	Settings      *db.JSON[Props]
	Subject       string
	Preheader     *string
	Reason        *string
	CreatedBy     *string
	CreatedAt     time.Time
}

func (Version) TableName() string { return "email_template_versions" }

// Activity is a template's audit entry (email_template_activities).
type Activity struct {
	ID          int64
	TemplateID  int64 `db:"template_id"`
	Action      ActivityAction
	PerformedBy *string
	Metadata    *db.JSON[map[string]any]
	CreatedAt   time.Time
}

func (Activity) TableName() string { return "email_template_activities" }

// Category is a template folder (email_template_categories), nested through ParentID.
type Category struct {
	ID          int64
	Name        string
	Slug        string
	Color       *string
	Icon        *string
	Description *string
	ParentID    *int64 `db:"parent_id"`
	SortOrder   int
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
}

func (Category) TableName() string { return "email_template_categories" }

// FullPath is "Root > Child > This".
func (c Category) FullPath(ctx context.Context) (string, error) {
	parts := []string{c.Name}
	for parent := c.ParentID; parent != nil; {
		p, err := model.Find[Category](ctx, *parent)
		if err != nil {
			return "", err
		}
		parts = append([]string{p.Name}, parts...)
		parent = p.ParentID
	}
	return strings.Join(parts, " > "), nil
}

// SavedBlock is a reusable block (saved_email_blocks), per user or global.
type SavedBlock struct {
	ID          int64
	Name        string
	Description *string
	Thumbnail   *string
	Type        string
	Props       db.JSON[Props]
	UserID      *int64 `db:"user_id"`
	IsGlobal    bool
	Category    *string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
}

func (SavedBlock) TableName() string { return "saved_email_blocks" }

// SavedBlocksFor lists the global saved blocks plus the user's own.
func SavedBlocksFor(ctx context.Context, userID int64) ([]SavedBlock, error) {
	return model.Query[SavedBlock]().WhereNull("deleted_at").
		WhereGroup(func(q *model.Builder[SavedBlock]) *model.Builder[SavedBlock] {
			return q.WhereEq("user_id", userID).OrWhereEq("is_global", true)
		}).Get(ctx)
}

// Theme is a color/typography preset (email_themes).
type Theme struct {
	ID         int64
	Name       string
	Slug       string
	IsDefault  bool
	IsSystem   bool
	Colors     db.JSON[Props]
	Typography db.JSON[Props]
	CreatedAt  time.Time
	UpdatedAt  time.Time
	DeletedAt  *time.Time
}

func (Theme) TableName() string { return "email_themes" }

// ThemeProps merges colors and typography, ready for ApplyTheme.
func (t Theme) ThemeProps() Props { return merge(t.Colors.V, t.Typography.V) }

// BrandKit is a brand's logo, colors, typography and footer data (email_brand_kits).
type BrandKit struct {
	ID             int64
	Name           string
	Slug           string
	IsDefault      bool
	LogoURL        *string `db:"logo_url"`
	LogoAlt        *string
	Colors         db.JSON[Props]
	Typography     db.JSON[Props]
	SocialLinks    *db.JSON[[]map[string]any]
	FooterAddress  *string
	UnsubscribeURL *string `db:"unsubscribe_url"`
	CreatedAt      time.Time
	UpdatedAt      time.Time
	DeletedAt      *time.Time
}

func (BrandKit) TableName() string { return "email_brand_kits" }

// ThemeProps merges colors and typography, ready for ApplyTheme.
func (k BrandKit) ThemeProps() Props { return merge(k.Colors.V, k.Typography.V) }

func orProps(p Props) Props {
	if p == nil {
		return Props{}
	}
	return p
}

func orEmpty(b []Block) []Block {
	if b == nil {
		return []Block{}
	}
	return b
}

func merge(a, b Props) Props {
	out := Props{}
	for _, m := range []Props{a, b} {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// DefaultTheme finds the theme marked default.
func DefaultTheme(ctx context.Context) (Theme, error) {
	return model.Query[Theme]().WhereNull("deleted_at").WhereEq("is_default", true).First(ctx)
}

// DefaultBrandKit finds the brand kit marked default.
func DefaultBrandKit(ctx context.Context) (BrandKit, error) {
	return model.Query[BrandKit]().WhereNull("deleted_at").WhereEq("is_default", true).First(ctx)
}

// SetDefaultTheme makes the theme the only default one.
func SetDefaultTheme(ctx context.Context, t *Theme) error {
	if _, err := model.Query[Theme]().WhereEq("is_default", true).Update(ctx, db.Values{"is_default": false}); err != nil {
		return err
	}
	return model.Update(ctx, t, db.Values{"is_default": true})
}

// SetDefaultBrandKit makes the brand kit the only default one.
func SetDefaultBrandKit(ctx context.Context, k *BrandKit) error {
	if _, err := model.Query[BrandKit]().WhereEq("is_default", true).Update(ctx, db.Values{"is_default": false}); err != nil {
		return err
	}
	return model.Update(ctx, k, db.Values{"is_default": true})
}

// Notification is a review notification about a template (email_template_notifications).
type Notification struct {
	ID             int64
	TemplateID     int64 `db:"template_id"`
	Type           string
	NotifiableType string
	NotifiableID   int64 `db:"notifiable_id"`
	Message        *string
	ReadAt         *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (Notification) TableName() string { return "email_template_notifications" }

// MarkAsRead sets ReadAt.
func (n *Notification) MarkAsRead(ctx context.Context) error {
	return model.Update(ctx, n, db.Values{"read_at": now(ctx)})
}

// Schedule is a planned send of a template (email_template_schedules).
type Schedule struct {
	ID             int64
	TemplateID     int64          `db:"template_id"`
	Status         ScheduleStatus `db:",default"`
	ScheduledAt    time.Time
	SentAt         *time.Time
	RecipientsType string
	Recipients     db.JSON[[]any]
	Variables      *db.JSON[map[string]any]
	VariantID      *int64 `db:"variant_id"`
	ScheduledBy    *string
	CancelledBy    *string
	CancelledAt    *time.Time
	CancelReason   *string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	DeletedAt      *time.Time
}

func (Schedule) TableName() string { return "email_template_schedules" }

// DueSchedules lists the pending schedules whose time has come.
func DueSchedules(ctx context.Context) ([]Schedule, error) {
	return model.Query[Schedule]().WhereNull("deleted_at").WhereEq("status", SchedulePending).
		Where("scheduled_at", "<=", now(ctx)).Get(ctx)
}

// Cancel marks the schedule cancelled.
func (s *Schedule) Cancel(ctx context.Context, by, reason string) error {
	return model.Update(ctx, s, db.Values{"status": ScheduleCancelled, "cancelled_by": optional(by),
		"cancelled_at": now(ctx), "cancel_reason": optional(reason)})
}

// MarkAsSent marks the schedule sent now.
func (s *Schedule) MarkAsSent(ctx context.Context) error {
	return model.Update(ctx, s, db.Values{"status": ScheduleSent, "sent_at": now(ctx)})
}

// MarkAsFailed marks the schedule failed.
func (s *Schedule) MarkAsFailed(ctx context.Context) error {
	return model.Update(ctx, s, db.Values{"status": ScheduleFailed})
}

// MarkAsProcessing marks the schedule processing.
func (s *Schedule) MarkAsProcessing(ctx context.Context) error {
	return model.Update(ctx, s, db.Values{"status": ScheduleProcessing})
}

// ---- Templates ----

// FindBySlug finds a template that isn't soft-deleted; a missing one is a *db.NotFoundError.
func FindBySlug(ctx context.Context, slug string) (Template, error) {
	return model.Query[Template]().WhereNull("deleted_at").WhereEq("slug", slug).First(ctx)
}

// SettingsProps are the template's settings (nil when NULL).
func (t Template) SettingsProps() Props {
	if t.Settings == nil {
		return nil
	}
	return t.Settings.V
}

// Render is the email HTML with the variables applied to every block.
func (t Template) Render(ctx context.Context, vars map[string]any) (string, error) {
	return From(ctx).Export(ProcessBlocks(t.Blocks.V, vars), t.SettingsProps())
}

// Render is the variant's email HTML with the variables applied.
func (v Variant) Render(ctx context.Context, vars map[string]any) (string, error) {
	var settings Props
	if v.Settings != nil {
		settings = v.Settings.V
	}
	return From(ctx).Export(ProcessBlocks(v.Blocks.V, vars), settings)
}

// Mail renders the template with the variables into a mail.Message (subject, HTML and the text
// version), ready for mail.To(user).Send(ctx, msg) or Queue.
func Mail(ctx context.Context, slug string, vars map[string]any) (mail.Message, error) {
	t, err := FindBySlug(ctx, slug)
	if err != nil {
		return mail.Message{}, err
	}
	html, err := t.Render(ctx, vars)
	if err != nil {
		return mail.Message{}, err
	}
	return mail.Message{Subject: Process(cmp.Or(t.Subject, slug), vars), HTML: html,
		Text: Plaintext(ProcessBlocks(t.Blocks.V, vars))}, nil
}

// LogActivity records an action on the template.
func (t Template) LogActivity(ctx context.Context, action ActivityAction, by string, metadata map[string]any) (Activity, error) {
	a := Activity{TemplateID: t.ID, Action: action, PerformedBy: optional(by), CreatedAt: now(ctx)}
	if metadata != nil {
		a.Metadata = &db.JSON[map[string]any]{V: metadata}
	}
	return a, model.Create(ctx, &a)
}

// Activities lists the template's activity, oldest first.
func (t Template) Activities(ctx context.Context) ([]Activity, error) {
	return model.Query[Activity]().WhereEq("template_id", t.ID).OrderBy("id").Get(ctx)
}

// Versions lists the template's versions, oldest first.
func (t Template) Versions(ctx context.Context) ([]Version, error) {
	return model.Query[Version]().WhereEq("template_id", t.ID).OrderBy("version_number").Get(ctx)
}

// Variants lists the template's A/B variants by id.
func (t Template) Variants(ctx context.Context) ([]Variant, error) {
	return model.Query[Variant]().WhereEq("template_id", t.ID).OrderBy("id").Get(ctx)
}

// CreateVersion snapshots blocks, settings, subject and preheader as the next version number.
func (t Template) CreateVersion(ctx context.Context, reason, createdBy string) (Version, error) {
	latest, err := model.Query[Version]().WhereEq("template_id", t.ID).Max[*int64](ctx, "version_number")
	if err != nil {
		return Version{}, err
	}
	v := Version{TemplateID: t.ID, VersionNumber: 1, Blocks: t.Blocks, Settings: t.Settings, Subject: t.Subject,
		Preheader: t.Preheader, Reason: optional(reason), CreatedBy: optional(createdBy), CreatedAt: now(ctx)}
	if latest != nil {
		v.VersionNumber = *latest + 1
	}
	if err := model.Create(ctx, &v); err != nil {
		return Version{}, err
	}
	return v, event.Dispatch(ctx, VersionCreated{TemplateID: t.ID, VersionID: v.ID, Number: v.VersionNumber})
}

// RestoreVersion copies one of the template's versions back onto it.
func (t *Template) RestoreVersion(ctx context.Context, versionID int64) error {
	v, err := model.Query[Version]().WhereEq("template_id", t.ID).WhereEq("id", versionID).First(ctx)
	if err != nil {
		return err
	}
	var settings any
	if v.Settings != nil {
		settings = v.Settings
	}
	if err := model.Update(ctx, t, db.Values{"blocks": v.Blocks, "settings": settings, "subject": v.Subject, "preheader": v.Preheader}); err != nil {
		return err
	}
	return event.Dispatch(ctx, VersionRestored{TemplateID: t.ID, VersionID: v.ID})
}

func (t *Template) transitionTo(ctx context.Context, target TemplateStatus) error {
	from := cmp.Or(t.Status, StatusDraft)
	if !from.CanTransitionTo(target) {
		return fmt.Errorf("maileditor: cannot transition from '%s' to '%s': %w", from, target, ErrInvalidTransition)
	}
	if err := model.Update(ctx, t, db.Values{"status": target}); err != nil {
		return err
	}
	return event.Dispatch(ctx, StatusChanged{TemplateID: t.ID, From: from, To: target})
}

// SubmitForReview moves a draft to review and logs it.
func (t *Template) SubmitForReview(ctx context.Context, by string) error {
	if err := t.transitionTo(ctx, StatusReview); err != nil {
		return err
	}
	_, err := t.LogActivity(ctx, ActionSubmittedForReview, by, nil)
	return err
}

// Approve moves a template in review to approved, records who and when, and logs it.
func (t *Template) Approve(ctx context.Context, by string) error {
	if err := t.transitionTo(ctx, StatusApproved); err != nil {
		return err
	}
	if err := model.Update(ctx, t, db.Values{"approved_by": optional(by), "approved_at": now(ctx)}); err != nil {
		return err
	}
	_, err := t.LogActivity(ctx, ActionApproved, by, nil)
	return err
}

// RejectToDraft moves the template back to draft, clears the approval and logs it.
func (t *Template) RejectToDraft(ctx context.Context, by string) error {
	if err := t.transitionTo(ctx, StatusDraft); err != nil {
		return err
	}
	if err := model.Update(ctx, t, db.Values{"approved_by": nil, "approved_at": nil}); err != nil {
		return err
	}
	_, err := t.LogActivity(ctx, ActionRejected, by, nil)
	return err
}

// Lock holds the template for by during Config.LockTimeout.
func (t *Template) Lock(ctx context.Context, by string) error {
	at := now(ctx)
	if err := model.Update(ctx, t, db.Values{"locked_by": optional(by), "locked_at": at,
		"lock_expires_at": at.Add(From(ctx).config.LockTimeout)}); err != nil {
		return err
	}
	return event.Dispatch(ctx, TemplateLocked{TemplateID: t.ID, LockedBy: by})
}

// Unlock releases the lock.
func (t *Template) Unlock(ctx context.Context) error {
	if err := model.Update(ctx, t, db.Values{"locked_by": nil, "locked_at": nil, "lock_expires_at": nil}); err != nil {
		return err
	}
	return event.Dispatch(ctx, TemplateUnlocked{TemplateID: t.ID})
}

// IsLockExpired reports a lock past its expiry.
func (t Template) IsLockExpired(ctx context.Context) bool {
	return t.LockExpiresAt != nil && t.LockExpiresAt.Before(now(ctx))
}

// IsLockedByOther reports a live lock held by someone other than user; an expired lock is
// released first.
func (t *Template) IsLockedByOther(ctx context.Context, user string) (bool, error) {
	if t.LockedBy == nil || *t.LockedBy == "" {
		return false, nil
	}
	if t.IsLockExpired(ctx) {
		return false, t.Unlock(ctx)
	}
	return *t.LockedBy != user, nil
}

// IsEditable reports a template that isn't approved and isn't locked by someone else.
func (t *Template) IsEditable(ctx context.Context, user string) (bool, error) {
	if t.Status == StatusApproved {
		return false, nil
	}
	locked, err := t.IsLockedByOther(ctx, user)
	return !locked, err
}

// ReleaseExpiredLocks clears every lock past its expiry and returns how many there were.
func ReleaseExpiredLocks(ctx context.Context) (int64, error) {
	return model.Query[Template]().WhereNotNull("locked_by").WhereNotNull("lock_expires_at").
		Where("lock_expires_at", "<", now(ctx)).
		Update(ctx, db.Values{"locked_by": nil, "locked_at": nil, "lock_expires_at": nil})
}

// ---- A/B variants ----

// SelectVariant picks deterministically what userID receives: crc32(userID+slug) % 100 against
// the variants' cumulative send percentages, by id; nil means the template itself.
func SelectVariant(ctx context.Context, slug, userID string) (Template, *Variant, error) {
	t, err := FindBySlug(ctx, slug)
	if err != nil {
		return Template{}, nil, err
	}
	variants, err := t.Variants(ctx)
	if err != nil {
		return t, nil, err
	}
	hash, cumulative := int(crc32.ChecksumIEEE([]byte(userID+slug))%100), 0
	for _, v := range variants {
		if cumulative += v.SendPercentage; hash < cumulative {
			return t, &v, nil
		}
	}
	return t, nil, nil
}

// ValidPercentages reports whether the template's variants add up to 100% or less.
func ValidPercentages(ctx context.Context, templateID int64) (bool, error) {
	total, err := model.Query[Variant]().WhereEq("template_id", templateID).Sum[int64](ctx, "send_percentage")
	return total <= 100, err
}

// ---- Import / export ----

const (
	// ExportFormat is the "format" of exported JSON.
	ExportFormat = "mail-editor"
	// LegacyExportFormat is filament-mail-editor's format, still importable.
	LegacyExportFormat = "filament-mail-editor"
)

// Export is a template as portable data.
type Export struct {
	Format     string         `json:"format"`
	Version    string         `json:"version"`
	ExportedAt string         `json:"exported_at"`
	Template   ExportTemplate `json:"template"`
}

// ExportTemplate is the template part of an Export.
type ExportTemplate struct {
	Name      string            `json:"name"`
	Subject   string            `json:"subject"`
	Preheader *string           `json:"preheader"`
	Category  *TemplateCategory `json:"category"`
	Blocks    []Block           `json:"blocks"`
	Settings  Props             `json:"settings"`
}

// Export returns the template as portable data.
func (t Template) Export(ctx context.Context) Export {
	return Export{Format: ExportFormat, Version: "1.0", ExportedAt: date.Now(ctx).Format(time.RFC3339),
		Template: ExportTemplate{Name: t.Name, Subject: t.Subject, Preheader: t.Preheader, Category: t.Category,
			Blocks: orEmpty(t.Blocks.V), Settings: orProps(t.SettingsProps())}}
}

// ExportJSON is Export as indented JSON.
func (t Template) ExportJSON(ctx context.Context) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "    ")
	err := enc.Encode(t.Export(ctx))
	return strings.TrimSuffix(buf.String(), "\n"), err
}

// ImportJSON creates an inactive template from exported JSON: unknown block types are dropped,
// block ids regenerated and a taken name gets " (import N)".
func ImportJSON(ctx context.Context, data string) (Template, error) {
	var raw struct {
		Format   string `json:"format"`
		Template *struct {
			Name      *string           `json:"name"`
			Subject   string            `json:"subject"`
			Preheader *string           `json:"preheader"`
			Category  *TemplateCategory `json:"category"`
			Blocks    *[]Block          `json:"blocks"`
			Settings  Props             `json:"settings"`
		} `json:"template"`
	}
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return Template{}, err
	}
	switch {
	case raw.Format != ExportFormat && raw.Format != LegacyExportFormat:
		return Template{}, fmt.Errorf("maileditor: invalid import format, expected %q", ExportFormat)
	case raw.Template == nil:
		return Template{}, errors.New(`maileditor: missing "template" key in import data`)
	case raw.Template.Blocks == nil:
		return Template{}, errors.New(`maileditor: missing or invalid "blocks" in template data`)
	}
	in := raw.Template
	p := From(ctx)
	blocks := []Block{}
	for _, b := range *in.Blocks {
		if _, known := p.blocks[b.Type]; known {
			blocks = append(blocks, Block{ID: "b_" + str.Random(7), Type: b.Type, Props: orProps(b.Props)})
		}
	}
	name := "Imported Template"
	if in.Name != nil {
		name = *in.Name
	}
	for base, i := name, 1; ; i++ {
		taken, err := model.Query[Template]().WhereNull("deleted_at").WhereEq("name", name).Exists(ctx)
		if err != nil {
			return Template{}, err
		}
		if !taken {
			break
		}
		name = fmt.Sprintf("%s (import %d)", base, i)
	}
	category := cmp.Or(in.Category, new(CategoryTransactional))
	t := Template{Name: name, Slug: str.Slug(name) + "-" + str.Random(5), Subject: in.Subject, Preheader: in.Preheader,
		Category: category, Blocks: db.JSON[[]Block]{V: blocks}, Settings: &db.JSON[Props]{V: orProps(in.Settings)}}
	return t, model.Create(ctx, &t)
}

// ---- Commands ----

// MakeTemplate creates an active template named name with the starter blocks (preheader,
// header, hero, paragraph, footer) and the default settings.
func MakeTemplate(ctx context.Context, name string, category TemplateCategory) (Template, error) {
	slug := str.Slug(name)
	taken, err := model.Query[Template]().WhereEq("slug", slug).Exists(ctx)
	if err != nil {
		return Template{}, err
	}
	if taken {
		return Template{}, fmt.Errorf("Template with slug '%s' already exists.", slug)
	}
	cta := ""
	if category == CategoryMarketing {
		cta = "Learn More"
	}
	id := func() string { return "b_" + str.Random(7) }
	blocks := []Block{
		{ID: id(), Type: "preheader", Props: Props{"text": ""}},
		{ID: id(), Type: "header", Props: Props{"logo_src": "", "logo_alt": name, "bg_color": "#1A3A5C", "align": "center"}},
		{ID: id(), Type: "hero", Props: Props{"title": name, "subtitle": "", "bg_color": "#185FA5", "cta_text": cta, "cta_url": "", "align": "center"}},
		{ID: id(), Type: "paragraph", Props: Props{"html": "<p>Your content here...</p>", "color": "#555555", "font_size": 14}},
		{ID: id(), Type: "footer", Props: Props{"address": "{{company_address}}", "unsubscribe_url": "{{unsubscribe_url}}",
			"unsubscribe_text": "Unsubscribe", "copyright": "© " + strconv.Itoa(date.Now(ctx).Year()) + " {{company_name}}",
			"bg_color": "#f8f9fa", "text_color": "#999999", "font_size": 11}},
	}
	t := Template{Name: name, Slug: slug, Subject: name, Preheader: new(""), Category: &category,
		Blocks: db.JSON[[]Block]{V: blocks}, Settings: &db.JSON[Props]{V: From(ctx).config.DefaultSettings}, IsActive: true}
	return t, model.Create(ctx, &t)
}

// MakeTemplateCommand is mail-editor:make-template [--category=transactional] <name>.
type MakeTemplateCommand struct{ category string }

func (*MakeTemplateCommand) Name() string { return "mail-editor:make-template" }
func (*MakeTemplateCommand) Description() string {
	return "Create a new email template with default blocks"
}
func (c *MakeTemplateCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.category, "category", "transactional", "Template category (transactional, marketing, notification)")
}
func (*MakeTemplateCommand) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "name", Description: "The template name", Required: true, Many: true}}
}
func (c *MakeTemplateCommand) Run(ctx context.Context, out *console.Console) error {
	name := strings.Join(out.Args, " ")
	t, err := MakeTemplate(ctx, name, TemplateCategory(c.category))
	if err != nil {
		return err
	}
	out.Linef("Template '%s' created successfully (ID: %d).", name, t.ID)
	return nil
}

// ReleaseLocksCommand is mail-editor:release-locks.
type ReleaseLocksCommand struct{}

func (*ReleaseLocksCommand) Name() string        { return "mail-editor:release-locks" }
func (*ReleaseLocksCommand) Description() string { return "Release expired template locks" }
func (*ReleaseLocksCommand) Run(ctx context.Context, out *console.Console) error {
	n, err := ReleaseExpiredLocks(ctx)
	if err != nil {
		return err
	}
	out.Linef("Released %d expired lock(s).", n)
	return nil
}

// ---- Routes ----

// PreviewHandler is GET /mail-editor/preview?blocks=[...]&settings={...}&client=gmail: the
// builder's preview frame. Invalid JSON previews nothing.
func (p *Package) PreviewHandler(r *web.Request) *web.Response {
	q := r.URL.Query()
	var blocks []Block
	var settings Props
	_ = json.Unmarshal([]byte(cmp.Or(q.Get("blocks"), "[]")), &blocks)
	_ = json.Unmarshal([]byte(cmp.Or(q.Get("settings"), "{}")), &settings)
	out, err := p.Preview(blocks, settings, cmp.Or(q.Get("client"), "gmail"))
	if err != nil {
		return web.Fail(err)
	}
	return web.HTML(out)
}

// CountdownHandler is GET /mail-editor/countdown?end=&tz=&style=&w=&h=&expired=: a PNG showing
// "Xd HHh MMm SSs" until end (in tz), or the expired text. Width is capped at 800, height at 200.
func CountdownHandler(r *web.Request) *web.Response {
	q := r.URL.Query()
	get := func(key, fallback string) string {
		if q.Has(key) {
			return q.Get(key)
		}
		return fallback
	}
	loc, err := time.LoadLocation(get("tz", "America/Sao_Paulo"))
	if err != nil {
		loc = time.UTC
	}
	width, height := min(max(toInt(get("w", "500")), 1), 800), min(max(toInt(get("h", "80")), 1), 200)
	current := date.Now(r).In(loc)
	text, expired := get("expired", "Offer expired"), true
	if end, ok := parseTime(get("end", ""), loc); ok && current.Before(end) {
		left := int64(end.Sub(current) / time.Second)
		text, expired = fmt.Sprintf("%dd %02dh %02dm %02ds", left/86400, left%86400/3600, left%3600/60, left%60), false
	}
	data, err := CountdownImage(text, width, height, get("style", "default"), expired)
	if err != nil {
		return web.Fail(err)
	}
	res := &web.Response{Status: http.StatusOK, Header: http.Header{}, Body: data}
	res.Header.Set("Content-Type", "image/png")
	res.Header.Set("Cache-Control", "no-cache, no-store, must-revalidate")
	res.Header.Set("Pragma", "no-cache")
	return res
}

func parseTime(s string, loc *time.Location) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// CountdownImage draws text centered on a width x height PNG; style is default, dark or minimal
// and expired switches to the accent color.
func CountdownImage(text string, width, height int, style string, expired bool) ([]byte, error) {
	palette := map[string][3]color.RGBA{
		"dark":    {{30, 30, 30, 255}, {255, 255, 255, 255}, {239, 159, 39, 255}},
		"minimal": {{255, 255, 255, 255}, {51, 51, 51, 255}, {100, 100, 100, 255}},
		"default": {{55, 138, 221, 255}, {255, 255, 255, 255}, {255, 243, 205, 255}},
	}
	colors, ok := palette[style]
	if !ok {
		colors = palette["default"]
	}
	ink := colors[1]
	if expired {
		ink = colors[2]
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: colors[0]}, image.Point{}, draw.Src)
	// ponytail: 7x13 bitmap font, as GD's built-in font; a TTF needs a font file.
	face := basicfont.Face7x13
	d := &font.Drawer{Dst: img, Src: &image.Uniform{C: ink}, Face: face}
	x := max(0, (width-d.MeasureString(text).Round())/2)
	y := max(0, (height-face.Height)/2) + face.Ascent
	d.Dot = fixed.P(x, y)
	d.DrawString(text)
	var buf bytes.Buffer
	err := png.Encode(&buf, img)
	return buf.Bytes(), err
}

// ---- Migrations ----

// Migrations create the ten tables; Register adds them.
var Migrations = []db.Migration{{Name: "2026_12_07_700000_create_mail_editor_tables", Run: func(ctx context.Context) error {
	tables := []struct {
		name string
		fn   func(t *schema.Blueprint)
	}{
		{"email_template_categories", func(t *schema.Blueprint) {
			t.ID()
			t.String("name")
			t.String("slug").Unique()
			t.String("color").Nullable()
			t.String("icon").Nullable()
			t.Text("description").Nullable()
			t.ForeignID("parent_id").Nullable().References("email_template_categories").NullOnDelete()
			t.Integer("sort_order").Default(0).Index()
			t.Timestamps()
			t.SoftDeletes()
		}},
		{"email_templates", func(t *schema.Blueprint) {
			t.ID()
			t.String("name")
			t.String("slug").Unique()
			t.String("subject")
			t.Text("preheader").Nullable()
			t.JSON("blocks")
			t.JSON("settings").Nullable()
			t.String("category").Length(20).Nullable().Index()
			t.ForeignID("category_id").Nullable().References("email_template_categories").NullOnDelete()
			t.Boolean("is_active").Default(true).Index()
			t.String("status").Length(20).Default("draft").Index()
			t.String("locked_by").Nullable()
			t.Timestamp("locked_at").Nullable()
			t.Timestamp("lock_expires_at").Nullable()
			t.String("approved_by").Nullable()
			t.Timestamp("approved_at").Nullable()
			t.Timestamps()
			t.SoftDeletes()
		}},
		{"saved_email_blocks", func(t *schema.Blueprint) {
			t.ID()
			t.String("name")
			t.Text("description").Nullable()
			t.String("thumbnail").Nullable()
			t.String("type").Length(30).Index()
			t.JSON("props")
			t.BigInteger("user_id").Nullable()
			t.Boolean("is_global").Default(false)
			t.String("category").Nullable().Index()
			t.Timestamps()
			t.SoftDeletes()
			t.Index("user_id", "is_global")
		}},
		{"email_template_variants", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("template_id").References("email_templates").CascadeOnDelete()
			t.String("name")
			t.JSON("blocks")
			t.JSON("settings").Nullable()
			t.SmallInteger("send_percentage").Default(50)
			t.Boolean("is_winner").Default(false)
			t.BigInteger("sends_count").Default(0)
			t.BigInteger("opens_count").Default(0)
			t.BigInteger("clicks_count").Default(0)
			t.Timestamps()
			t.Index("template_id")
		}},
		{"email_template_versions", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("template_id").References("email_templates").CascadeOnDelete()
			t.Integer("version_number")
			t.JSON("blocks")
			t.JSON("settings").Nullable()
			t.String("subject")
			t.Text("preheader").Nullable()
			t.String("reason").Nullable()
			t.String("created_by").Nullable()
			t.Timestamp("created_at")
			t.Index("template_id", "version_number")
		}},
		{"email_brand_kits", func(t *schema.Blueprint) {
			t.ID()
			t.String("name")
			t.String("slug").Unique()
			t.Boolean("is_default").Default(false)
			t.String("logo_url").Nullable()
			t.String("logo_alt").Nullable()
			t.JSON("colors")
			t.JSON("typography")
			t.JSON("social_links").Nullable()
			t.Text("footer_address").Nullable()
			t.String("unsubscribe_url").Nullable()
			t.Timestamps()
			t.SoftDeletes()
		}},
		{"email_template_activities", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("template_id").References("email_templates").CascadeOnDelete()
			t.String("action").Length(30).Index()
			t.String("performed_by").Nullable()
			t.JSON("metadata").Nullable()
			t.Timestamp("created_at")
			t.Index("template_id", "action")
			t.Index("template_id", "created_at")
		}},
		{"email_template_notifications", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("template_id").References("email_templates").CascadeOnDelete()
			t.String("type").Length(30).Index()
			t.String("notifiable_type")
			t.BigInteger("notifiable_id")
			t.Text("message").Nullable()
			t.Timestamp("read_at").Nullable()
			t.Timestamps()
			t.Index("notifiable_type", "notifiable_id")
			t.Index("template_id", "type")
		}},
		{"email_template_schedules", func(t *schema.Blueprint) {
			t.ID()
			t.ForeignID("template_id").References("email_templates").CascadeOnDelete()
			t.String("status").Length(20).Default("pending").Index()
			t.Timestamp("scheduled_at")
			t.Timestamp("sent_at").Nullable()
			t.String("recipients_type").Length(30)
			t.JSON("recipients")
			t.JSON("variables").Nullable()
			t.ForeignID("variant_id").Nullable().References("email_template_variants").NullOnDelete()
			t.String("scheduled_by").Nullable()
			t.String("cancelled_by").Nullable()
			t.Timestamp("cancelled_at").Nullable()
			t.Text("cancel_reason").Nullable()
			t.Timestamps()
			t.SoftDeletes()
			t.Index("status", "scheduled_at")
			t.Index("template_id")
		}},
		{"email_themes", func(t *schema.Blueprint) {
			t.ID()
			t.String("name")
			t.String("slug").Unique()
			t.Boolean("is_default").Default(false).Index()
			t.Boolean("is_system").Default(false).Index()
			t.JSON("colors")
			t.JSON("typography")
			t.Timestamps()
			t.SoftDeletes()
		}},
	}
	for _, table := range tables {
		if err := schema.Create(ctx, table.name, table.fn); err != nil {
			return err
		}
	}
	return nil
}}}
