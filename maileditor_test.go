package maileditor_test

import (
	"context"
	"errors"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/mailtest"
	"go.laravel.com/model"

	maileditor "github.com/jeffersongoncalves/laravel-go-mail-editor"
)

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func contains(t *testing.T, s string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Errorf("missing %q", w)
		}
	}
}

func newApp(t *testing.T) (*laraveltest.Client, context.Context) {
	t.Helper()
	client := laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{maileditor.New()},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:", "APP_URL": "https://app.example.com"}),
		laraveltest.RefreshDatabase)
	return client, client.Context()
}

func TestVariables(t *testing.T) {
	vars := map[string]any{"name": "John", "premium": false, "vip": "yes",
		"products": []map[string]any{{"name": "Widget", "price": "9.99"}, {"name": "Gadget", "price": "19.99"}},
		"items":    []string{"a", "b"}}
	for in, want := range map[string]string{
		"Hello {{name}}!":                                            "Hello John!",
		"Hello {{guest|Visitor}}!":                                   "Hello Visitor!",
		"Hello {{name|Visitor}}!":                                    "Hello John!",
		"Hello {{missing}}!":                                         "Hello {{missing}}!",
		"{{#if premium}}VIP{{#else}}Free{{/if}}":                     "Free",
		"{{#if vip}}{{#if name}}in{{/if}}{{/if}}":                    "in",
		"{{#each products}}{{this.name}}: ${{this.price}} {{/each}}": "Widget: $9.99 Gadget: $19.99 ",
		"{{#each items}}{{@index}}-{{this}} {{/each}}":               "0-a 1-b ",
		"{{#each name}}x{{/each}}":                                   "",
	} {
		if got := maileditor.Process(in, vars); got != want {
			t.Errorf("Process(%q) = %q, want %q", in, got, want)
		}
	}
	got := maileditor.ExtractVariables("{{name}} {{#if premium}}{{plan}}{{/if}} {{#each items}}{{this}}{{/each}} {{email|x}}")
	if strings.Join(got, ",") != "name,plan,this,email,premium,items" {
		t.Errorf("vars = %v", got)
	}
}

func TestExportAndPlaintext(t *testing.T) {
	p := maileditor.New(func(cfg *maileditor.Config) { cfg.AppURL = "https://app.example.com/" })
	blocks := []maileditor.Block{
		{Type: "preheader", Props: maileditor.Props{"text": "Hidden <preview>"}},
		{Type: "heading", Props: maileditor.Props{"text": "First & <Heading>", "level": "h3"}},
		{Type: "paragraph", Props: maileditor.Props{"html": "<b>Bold</b> text<br>next"}},
		{Type: "button", Props: maileditor.Props{"text": "Click Me", "url": "https://example.com", "width": "full"}},
		{Type: "nonexistent", Props: maileditor.Props{"text": "Should be ignored"}},
		{Type: "two-columns", Props: maileditor.Props{"left_content": "L", "right_content": "R", "ratio": "70-30"}},
		{Type: "two-columns", Props: maileditor.Props{"left_content": "L2", "right_content": "R2"}},
		{Type: "list", Props: maileditor.Props{"items": []any{"One", map[string]any{"text": "Two", "link": "https://two.test"}}, "type": "ordered"}},
		{Type: "data-table", Props: maileditor.Props{"headers": []any{"A", "B"}, "rows": []any{[]any{"1", "2"}, []any{"3", "4"}}}},
		{Type: "countdown", Props: maileditor.Props{"end_date": "2030-12-31T23:59:59", "label": "Sale ends in"}},
		{Type: "logo-grid", Props: maileditor.Props{"logos": []any{"https://l.test/1.png"}, "cols": 2}},
		{Type: "rating", Props: maileditor.Props{"stars": 4, "author": "Ann"}},
		{Type: "footer", Props: maileditor.Props{"unsubscribe_url": "https://u.test", "copyright": "© Acme"}},
	}
	html, err := p.Export(blocks, maileditor.Props{"bg_color": "#f0f0f0", "font_family": "Georgia, serif", "dark_bg_color": "@bg_color"})
	ok(t, err)
	contains(t, html, "<!DOCTYPE", `xmlns:v="urn:schemas-microsoft-com:vml"`, "prefers-color-scheme: dark",
		"#f0f0f0", "Georgia, serif", "background-color: #f0f0f0 !important", "Hidden &lt;preview&gt;",
		"<h3 ", "First &amp; &lt;Heading&gt;", "font-size:20px", "<b>Bold</b> text", "<!--[if mso]>", "v:roundrect",
		`arcsize="9%"`, "display:block", `width="70%"`, `href="https://two.test"`, "2.</span>",
		"background-color:#f8f9fa;padding:8px 12px", "https://app.example.com/mail-editor/countdown?end=2030-12-31T23%3A59%3A59&amp;tz=America%2FSao_Paulo",
		`alt="Sale ends in"`, `width="50%"`, `width="244"`, "★★★★☆", "&mdash; Ann")
	if strings.Contains(html, "Should be ignored") || strings.Count(html, ".two-col-td {") != 1 {
		t.Error("unknown block rendered or media query duplicated")
	}
	if strings.Index(html, "First &amp;") > strings.Index(html, "Click Me") {
		t.Error("blocks out of order")
	}

	for _, b := range p.Catalog() {
		out, err := p.RenderBlock(maileditor.Block{Type: b.Type})
		if err != nil || strings.Contains(out, "<no value>") || (out == "" && b.Type != "image") {
			t.Errorf("%s with defaults: %v %q", b.Type, err, out)
		}
	}

	text := maileditor.Plaintext(blocks)
	contains(t, text, "FIRST & <HEADING>\n========", "Bold text\nnext", "Click Me: https://example.com",
		"  1. One\n  2. Two", "A | B\n-----\n1 | 2", "****/5\n— Ann", "Unsubscribe: https://u.test\n© Acme")
	if got := maileditor.Validate(blocks[1:3]); len(got) != 2 {
		t.Errorf("warnings = %v", got)
	}
	themed := maileditor.ApplyTheme(blocks[1:4], maileditor.Props{"text_color": "#111111", "button_bg": "#222222", "font_family": "Inter"})
	if themed[0].Props["color"] != "#111111" || themed[2].Props["bg_color"] != "#222222" || themed[1].Props["font_family"] != "Inter" {
		t.Errorf("themed = %+v", themed)
	}
}

func TestChecks(t *testing.T) {
	blocks := []maileditor.Block{
		{Type: "image", Props: maileditor.Props{"src": "http://localhost/x.png"}},
		{Type: "button", Props: maileditor.Props{"text": "click here", "url": "#", "bg_color": "#ffffff", "text_color": "#eeeeee"}},
		{Type: "heading", Props: maileditor.Props{"text": "FREE CASH WINNER URGENT", "level": "h1"}},
		{Type: "heading", Props: maileditor.Props{"text": "x", "level": "h3"}},
		{Type: "paragraph", Props: maileditor.Props{"html": "Go to https://bit.ly/x", "font_size": 11}},
	}
	status := func(checks []maileditor.Check) map[string]string {
		out := map[string]string{}
		for _, c := range checks {
			out[c.Label] = c.Status
		}
		return out
	}
	q := status(maileditor.QualityCheck("Hi", blocks))
	for label, want := range map[string]string{"Preheader": "warning", "Unsubscribe": "error", "Image Alt Text": "warning",
		"Subject Line": "warning", "Button URLs": "error", "Images Hosted": "error", "Font Size": "warning", "Spam Score": "warning"} {
		if q[label] != want {
			t.Errorf("quality %s = %s, want %s", label, q[label], want)
		}
	}
	score, checks := maileditor.SpamScore("", blocks)
	s := status(checks)
	if score >= 50 || s["Subject Line"] != "error" || s["Unsubscribe"] != "error" || s["Spam Words"] != "warning" || s["ALL CAPS"] != "warning" {
		t.Errorf("score = %d, %v", score, s)
	}
	a := status(maileditor.AccessibilityCheck(blocks))
	if a["Image Alt Text"] != "error" || a["Color Contrast"] != "warning" || a["Link Text"] != "warning" || a["Heading Hierarchy"] != "warning" || a["Button Labels"] != "ok" {
		t.Errorf("a11y = %v", a)
	}
	if r := maileditor.ContrastRatio("#000", "#ffffff"); r != 21 {
		t.Errorf("ratio = %v", r)
	}
}

func TestCheckLinks(t *testing.T) {
	// IPv6 loopback: the checker flags "localhost" and "127.0.0.1" URLs without requesting them.
	listener, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 loopback")
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get-only":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		case "/gone":
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srv.Listener.Close()
	srv.Listener = listener
	srv.Start()
	defer srv.Close()
	base := srv.URL
	blocks := []maileditor.Block{
		{Type: "button", Props: maileditor.Props{"url": base + "/get-only"}},
		{Type: "paragraph", Props: maileditor.Props{"html": `<a href="` + base + `/gone">x</a> <a href="https://x.test/{{token}}">y</a>`}},
		{Type: "footer", Props: maileditor.Props{"unsubscribe_url": base + "/get-only", "social_links": []any{map[string]any{"url": "http://localhost/fb"}}}},
	}
	links := maileditor.ExtractLinks(blocks)
	if len(links) != 4 || links[3].BlockType != "footer (social)" {
		t.Fatalf("links = %+v", links)
	}
	results := maileditor.CheckLinks(context.Background(), blocks)
	got := []string{}
	for _, r := range results {
		got = append(got, r.Status)
	}
	if strings.Join(got, ",") != "ok,error,skipped,warning" {
		t.Errorf("statuses = %v", results)
	}
}

func TestTemplatesWorkflowAndMail(t *testing.T) {
	client, ctx := newApp(t)
	client.CommandArgs([]string{"mail-editor:make-template", "--category=marketing", "Black", "Friday"}).AssertSuccessful().
		AssertOutputContains("Template 'Black Friday' created successfully")
	client.Command("mail-editor:make-template Black-Friday").AssertFailed()

	tpl, err := maileditor.FindBySlug(ctx, "black-friday")
	ok(t, err)
	if !tpl.IsActive || tpl.Status != maileditor.StatusDraft || len(tpl.Blocks.V) != 5 || tpl.Blocks.V[2].Props["cta_text"] != "Learn More" {
		t.Fatalf("template = %+v", tpl)
	}
	ok(t, model.Update(ctx, &tpl, db.Values{"subject": "Hi {{name}}", "blocks": db.JSON[[]maileditor.Block]{V: []maileditor.Block{
		{ID: "b_1", Type: "heading", Props: maileditor.Props{"text": "Welcome, {{name}}! Code {{code}}"}},
		{ID: "b_2", Type: "paragraph", Props: maileditor.Props{"html": "Company: {{company|Acme}}"}},
	}}}))

	emails := mailtest.New(client)
	msg, err := maileditor.Mail(ctx, "black-friday", map[string]any{"name": "Jefferson"})
	ok(t, err)
	ok(t, mail.To(mail.Addr("j@example.com")).Send(ctx, msg))
	emails.AssertSent(func(_ mail.Message, e *mail.Email) bool {
		return e.Subject == "Hi Jefferson" && strings.Contains(e.HTML, "Welcome, Jefferson! Code {{code}}") &&
			strings.Contains(e.Text, "Company: Acme")
	})

	// Workflow
	if err := tpl.Approve(ctx, "ann"); !errors.Is(err, maileditor.ErrInvalidTransition) {
		t.Errorf("draft -> approved: %v", err)
	}
	ok(t, tpl.SubmitForReview(ctx, "bob"))
	ok(t, tpl.Approve(ctx, "ann"))
	if tpl.Status != maileditor.StatusApproved || *tpl.ApprovedBy != "ann" {
		t.Errorf("approved = %+v", tpl)
	}
	if editable, err := tpl.IsEditable(ctx, "ann"); err != nil || editable {
		t.Error("approved templates are not editable")
	}
	ok(t, tpl.RejectToDraft(ctx, "ann"))
	activity, err := tpl.Activities(ctx)
	ok(t, err)
	if len(activity) != 3 || activity[2].Action != maileditor.ActionRejected || tpl.ApprovedBy != nil {
		t.Errorf("activity = %+v", activity)
	}

	// Locks
	ok(t, tpl.Lock(ctx, "ann"))
	if other, _ := tpl.IsLockedByOther(ctx, "bob"); !other {
		t.Error("locked by ann")
	}
	if editable, _ := tpl.IsEditable(ctx, "ann"); !editable {
		t.Error("ann holds the lock")
	}
	ok(t, model.Update(ctx, &tpl, db.Values{"lock_expires_at": time.Now().UTC().Add(-time.Minute)}))
	client.Command("mail-editor:release-locks").AssertSuccessful().AssertOutputContains("Released 1 expired lock(s).")

	// Versions
	v1, err := tpl.CreateVersion(ctx, "first", "ann")
	ok(t, err)
	ok(t, model.Update(ctx, &tpl, db.Values{"subject": "Changed"}))
	v2, err := tpl.CreateVersion(ctx, "", "")
	ok(t, err)
	if v1.VersionNumber != 1 || v2.VersionNumber != 2 {
		t.Errorf("versions = %d %d", v1.VersionNumber, v2.VersionNumber)
	}
	ok(t, tpl.RestoreVersion(ctx, v1.ID))
	if tpl.Subject != "Hi {{name}}" {
		t.Errorf("restored subject = %q", tpl.Subject)
	}

	// Import / export
	data, err := tpl.ExportJSON(ctx)
	ok(t, err)
	contains(t, data, `"format": "mail-editor"`, `"name": "Black Friday"`)
	imported, err := maileditor.ImportJSON(ctx, strings.Replace(data, `"type": "paragraph"`, `"type": "bogus"`, 1))
	ok(t, err)
	if imported.Name != "Black Friday (import 1)" || imported.IsActive || len(imported.Blocks.V) != 1 || imported.Blocks.V[0].ID == "b_1" {
		t.Errorf("imported = %+v", imported)
	}
	if _, err := maileditor.ImportJSON(ctx, `{"format":"other","template":{"blocks":[]}}`); err == nil {
		t.Error("bad format imported")
	}

	// A/B variants
	ok(t, model.Create(ctx, &maileditor.Variant{TemplateID: tpl.ID, Name: "B", SendPercentage: 100,
		Blocks: db.JSON[[]maileditor.Block]{V: []maileditor.Block{{Type: "heading", Props: maileditor.Props{"text": "Version B"}}}}}))
	_, variant, err := maileditor.SelectVariant(ctx, "black-friday", "user-1")
	ok(t, err)
	if variant == nil || variant.Name != "B" {
		t.Fatalf("variant = %+v", variant)
	}
	html, err := variant.Render(ctx, nil)
	ok(t, err)
	contains(t, html, "Version B")
	if valid, _ := maileditor.ValidPercentages(ctx, tpl.ID); !valid {
		t.Error("100% is valid")
	}
}

func TestRoutes(t *testing.T) {
	client, _ := newApp(t)
	blocks := url.QueryEscape(`[{"type":"two-columns","props":{"left_content":"Left side"}}]`)
	client.Get("/mail-editor/preview?client=mobile&blocks=" + blocks).AssertOK().
		AssertSee("Left side").AssertSee("max-width: 375px").AssertSee(".two-col-td {")
	client.Get("/mail-editor/preview?blocks=not-json").AssertOK().AssertSee("Email Preview")

	res := client.Get("/mail-editor/countdown?end=2999-01-01&w=2000&h=50&style=dark").AssertOK().
		AssertHeader("Content-Type", "image/png").AssertHeader("Cache-Control", "no-cache, no-store, must-revalidate")
	img, err := png.Decode(strings.NewReader(res.Body))
	ok(t, err)
	if b := img.Bounds(); b.Dx() != 800 || b.Dy() != 50 {
		t.Errorf("size = %v", b)
	}
	client.Get("/mail-editor/countdown?end=2000-01-01").AssertOK().AssertHeader("Content-Type", "image/png")
}
