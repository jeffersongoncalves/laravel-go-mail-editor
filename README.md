![Laravel Go Mail Editor](banners/laravel-go-mail-editor.png)

# Laravel Go Mail Editor

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-mail-editor?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-mail-editor/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-mail-editor/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-mail-editor/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-mail-editor?style=flat-square)](LICENSE.md)

Block-based email templates for [Laravel for Go](https://go.laravel.com): a template is a list of blocks (heading, paragraph, button, hero, columns, product card, coupon, countdown...) stored as JSON and rendered into bulletproof email HTML (Outlook VML buttons, dark mode, mobile media queries) plus a plain-text version. Blocks take `{{variables}}`, `{{name|fallback}}`, `{{#if}}...{{#else}}...{{/if}}` and `{{#each}}` loops. Around it: a draft → review → approved workflow with edit locks, versions, activity log, A/B variants, themes and brand kits, JSON import/export, quality, spam-score, accessibility and link checks, the preview and countdown-image routes and two commands.

Go port of [jeffersongoncalves/laravel-mail-editor](https://github.com/jeffersongoncalves/laravel-mail-editor).

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-mail-editor
```

```go
import maileditor "github.com/jeffersongoncalves/laravel-go-mail-editor"

laravel.Options{
	Packages: []laravel.Package{maileditor.New()},
}
```

The package adds the migration for its ten tables (`email_templates`, `email_template_versions`, `email_template_variants`, `email_template_activities`, `email_template_categories`, `email_template_notifications`, `email_template_schedules`, `email_themes`, `email_brand_kits`, `saved_email_blocks`), two routes in the `web` group and two commands.

| Config | Default | |
|---|---|---|
| `AppURL` | `APP_URL` | Prefix of the countdown image URL |
| `DefaultSettings` | primary/bg/dark colors, Arial | Settings of templates made by `MakeTemplate` |
| `LockTimeout` | `30m` | How long `Lock` holds a template |
| `Blocks` | | Custom `BlockType`s (with a `Render` func), added after the built-in 22 |

```go
maileditor.New(func(cfg *maileditor.Config) { cfg.LockTimeout = time.Hour })
```

## Sending

```go
msg, err := maileditor.Mail(ctx, "welcome", map[string]any{"name": "Ana", "items": orders})
err = mail.To(user).Send(ctx, msg) // or Queue
```

`Mail` finds the template by slug and returns a `mail.Message` with the subject, the HTML and the text version, all with the variables applied. Unknown variables without a fallback stay as `{{name}}`.

## Rendering without the database

```go
p := maileditor.New()
html, err := p.Export(blocks, settings)          // full email document
text := maileditor.Plaintext(blocks)
blocks = maileditor.ProcessBlocks(blocks, vars)  // apply variables
blocks = maileditor.ApplyTheme(blocks, theme.ThemeProps())
names := maileditor.ExtractBlockVariables(blocks)
warnings := maileditor.Validate(blocks)
p.Catalog()                                      // type, label, icon, category, defaults
```

Built-in blocks: preheader, header, hero, heading, paragraph, button, image, divider, spacer, testimonial, alert, two-columns, three-columns, footer, list, video-thumb, product-card, rating, data-table, coupon, logo-grid, countdown.

## Templates and workflow

```go
tpl, err := maileditor.FindBySlug(ctx, "welcome")
html, err := tpl.Render(ctx, vars)

err = tpl.SubmitForReview(ctx, "bob") // draft → review
err = tpl.Approve(ctx, "ann")         // review → approved (errors.Is(err, maileditor.ErrInvalidTransition) otherwise)
err = tpl.RejectToDraft(ctx, "ann")
err = tpl.Lock(ctx, "ann")
editable, err := tpl.IsEditable(ctx, "bob")

v, err := tpl.CreateVersion(ctx, "before redesign", "ann")
err = tpl.RestoreVersion(ctx, v.ID)

data, err := tpl.ExportJSON(ctx)
copy, err := maileditor.ImportJSON(ctx, data) // inactive, "Name (import 1)" when taken

tpl, variant, err := maileditor.SelectVariant(ctx, "welcome", userID) // variant nil = the template
```

The workflow and lock methods dispatch `StatusChanged`, `TemplateLocked`, `TemplateUnlocked`, `VersionCreated` and `VersionRestored` events and log `Activity` rows. Themes, brand kits, categories (`FullPath`), schedules (`DueSchedules`, `Cancel`, `MarkAsSent`...), notifications and saved blocks are plain models.

## Checks

```go
checks := maileditor.QualityCheck(tpl.Subject, tpl.Blocks.V)    // pre-send checklist
score, checks := maileditor.SpamScore(tpl.Subject, tpl.Blocks.V) // 0-100
checks = maileditor.AccessibilityCheck(tpl.Blocks.V)            // WCAG criteria
results := maileditor.CheckLinks(ctx, tpl.Blocks.V)             // HEAD/GET every URL
```

## Routes and commands

- `GET /mail-editor/preview?blocks=[...]&settings={...}&client=gmail|outlook|apple|mobile`: the builder's preview frame (`mail-editor.preview`).
- `GET /mail-editor/countdown?end=2030-12-31T23:59:59&tz=America/Sao_Paulo&style=default|dark|minimal&w=500&h=80&expired=...`: the countdown block's PNG (`mail-editor.countdown`).

```bash
your-app mail-editor:make-template --category=marketing "Black Friday"
your-app mail-editor:release-locks
```

## Differences from the PHP package

Errors come back as `error` (no `findOrFail` exceptions). The current user isn't read from auth: workflow methods take the user name. Left out:

- No CSS inlining (`tijsverkoyen/css-to-inline-styles`): the blocks already carry inline styles.
- No `Mail::template` macro: `Mail` returns a `mail.Message`. The subject also gets the variables applied.
- `CheckLinksJob` (cache-backed progress) isn't ported; call `CheckLinks` from a job of your own.
- The table name and model class aren't configurable; no factories or seeders; soft-deleted rows are skipped by `FindBySlug` and imports, but no soft-delete helpers.
- Enum labels, icons and colors, translations and the events only the Filament UI dispatched (`TemplateCreated`, `TemplateUpdated`, `TemplateExported`, `TestEmailSent`) are UI concerns of [filament-mail-editor](https://github.com/jeffersongoncalves/filament-mail-editor) and not ported, nor the older `TemplateVariantSelector` (`SelectVariant` is `VariantDistributor`).
- The countdown image uses a 7x13 bitmap font (GD's built-in font in PHP).
- Small fixes: heading `level` `"h2"` renders `<h2>` (PHP cast it to `<h1>`), testimonials show `author`/`role` when `author_name`/`author_role` are missing, the button's width attributes are no longer HTML-escaped and the link checker reads the video block's `video_url`.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
