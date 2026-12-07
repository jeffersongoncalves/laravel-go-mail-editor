package maileditor

import (
	"crypto/rand"
	"embed"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"unicode/utf8"
)

// Block is one block of a template: {"id": "b_x", "type": "heading", "props": {...}}.
type Block struct {
	ID    string `json:"id,omitempty"`
	Type  string `json:"type"`
	Props Props  `json:"props"`
}

// Props are a block's (or the settings') values, as decoded from JSON.
type Props map[string]any

// Get is PHP's $props[key] ?? fallback: the value unless it is missing or null.
func (p Props) Get(key string, fallback any) any {
	if v, ok := p[key]; ok && v != nil {
		return v
	}
	return fallback
}

// BlockType describes a block: its catalog entry, defaults and how it renders.
type BlockType struct {
	Type, Label, Icon string
	// Category is structure, content or marketing; empty = content.
	Category string
	Defaults Props
	// MediaQueries is CSS the exported email's <head> gets once when the block is used.
	MediaQueries string
	// Render renders a custom block from its merged props; built-in blocks use the embedded views.
	Render func(props Props) (string, error)
}

//go:embed views/*.tmpl
var viewFiles embed.FS

var views = template.Must(template.New("").Funcs(template.FuncMap{
	"e":       escape,
	"s":       toString,
	"truthy":  truthy,
	"is":      func(a, b any) bool { return toString(a) == toString(b) },
	"list":    asList,
	"ismap":   func(v any) bool { _, ok := asMap(v); return ok },
	"field":   field,
	"has":     func(v any, key string) bool { return field(v, key, nil) != nil },
	"inc":     func(i int) int { return i + 1 },
	"odd":     func(i int) bool { return i%2 == 1 },
	"replace": func(v any, old, new string) string { return strings.ReplaceAll(toString(v), old, new) },
}).ParseFS(viewFiles, "views/*.tmpl"))

// view is what a block template receives: the merged props plus values computed in Go.
type view struct {
	Props
	X map[string]any
}

func render(name string, v view) (string, error) {
	var b strings.Builder
	err := views.ExecuteTemplate(&b, name+".tmpl", v)
	return b.String(), err
}

// BuiltinBlocks are the 22 blocks of the PHP package, in its order.
func BuiltinBlocks() []BlockType {
	columns := func(class string) string {
		return "@media only screen and (max-width: 600px) { ." + class + " { display: block !important; width: 100% !important; padding-left: 0 !important; padding-right: 0 !important; } }"
	}
	return []BlockType{
		{Type: "preheader", Label: "Preheader", Icon: "heroicon-o-eye-slash", Category: "structure", Defaults: Props{"text": ""}},
		{Type: "header", Label: "Header", Icon: "heroicon-o-bars-3", Category: "structure", Defaults: Props{"logo_src": "", "logo_alt": "", "bg_color": "#1A3A5C", "web_link": "", "align": "center"}},
		{Type: "hero", Label: "Hero", Icon: "heroicon-o-photo", Category: "marketing", Defaults: Props{"bg_color": "#185FA5", "bg_image": nil, "overlay_opacity": 0.5, "title": "", "subtitle": "", "cta_text": "", "cta_url": "", "cta_bg_color": "#ffffff", "cta_text_color": "#185FA5", "align": "center"}},
		{Type: "heading", Label: "Heading", Icon: "heroicon-o-h1", Defaults: Props{"text": "", "level": "h2", "color": "#1a1a1a", "font_size": nil, "align": "left", "font_family": "Arial, sans-serif"}},
		{Type: "paragraph", Label: "Paragraph", Icon: "heroicon-o-bars-3-bottom-left", Defaults: Props{"html": "", "color": "#555555", "font_size": 14, "line_height": 1.7, "align": "left"}},
		{Type: "button", Label: "Button", Icon: "heroicon-o-cursor-arrow-rays", Defaults: Props{"text": "", "url": "", "bg_color": "#378ADD", "text_color": "#ffffff", "border_radius": 4, "align": "center", "width": "auto", "font_size": 14, "padding": "12px 28px"}},
		{Type: "image", Label: "Image", Icon: "heroicon-o-photo", Defaults: Props{"src": "", "alt": "", "link": nil, "width": "100%", "align": "center", "border_radius": 0}},
		{Type: "divider", Label: "Divider", Icon: "heroicon-o-minus", Category: "structure", Defaults: Props{"color": "#e8e8e8", "thickness": 1, "width": "100%", "style": "solid"}},
		{Type: "spacer", Label: "Spacer", Icon: "heroicon-o-arrows-up-down", Category: "structure", Defaults: Props{"height": 24, "mobile_height": 12}},
		{Type: "testimonial", Label: "Testimonial", Icon: "heroicon-o-chat-bubble-bottom-center-text", Category: "marketing", Defaults: Props{"quote": "", "author": "", "role": "", "avatar_src": nil, "accent_color": "#378ADD"}},
		{Type: "alert", Label: "Alert", Icon: "heroicon-o-exclamation-triangle", Defaults: Props{"type": "info", "text": "", "bg_color": nil, "text_color": nil, "border_color": nil}},
		{Type: "two-columns", Label: "Two Columns", Icon: "heroicon-o-view-columns", Category: "structure", MediaQueries: columns("two-col-td"), Defaults: Props{"left_content": "", "right_content": "", "ratio": "50-50", "gap": 16, "bg_color_left": nil, "bg_color_right": nil, "stack_mobile": true}},
		{Type: "three-columns", Label: "Three Columns", Icon: "heroicon-o-view-columns", Category: "structure", MediaQueries: columns("three-col-td"), Defaults: Props{"col1_content": "", "col2_content": "", "col3_content": "", "gap": 12, "stack_mobile": true}},
		{Type: "footer", Label: "Footer", Icon: "heroicon-o-bars-3-bottom-right", Category: "structure", Defaults: Props{"address": "", "unsubscribe_url": "", "unsubscribe_text": "Unsubscribe", "web_version_url": nil, "copyright": nil, "social_links": []any{}, "bg_color": "#f8f9fa", "text_color": "#999999", "font_size": 11}},
		{Type: "list", Label: "List", Icon: "heroicon-o-list-bullet", Defaults: Props{"items": []any{}, "type": "unordered", "bullet_char": "•", "bullet_color": "#378ADD", "indent": 0, "color": "#333333", "font_size": 14}},
		{Type: "video-thumb", Label: "Video Thumbnail", Icon: "heroicon-o-play-circle", Category: "marketing", Defaults: Props{"thumb_src": "", "video_url": "", "alt": "Watch video", "width": "100%", "play_icon_color": "rgba(255,255,255,0.9)"}},
		{Type: "product-card", Label: "Product Card", Icon: "heroicon-o-shopping-bag", Category: "marketing", Defaults: Props{"image_src": "", "image_alt": "", "name": "", "price": "", "old_price": "", "description": "", "cta_text": "Buy Now", "cta_url": "", "cta_bg_color": "#378ADD", "badge_text": "", "badge_bg_color": "#e53e3e"}},
		{Type: "rating", Label: "Rating", Icon: "heroicon-o-star", Category: "marketing", Defaults: Props{"stars": 5, "text": "", "author": "", "star_color": "#EF9F27"}},
		{Type: "data-table", Label: "Data Table", Icon: "heroicon-o-table-cells", Defaults: Props{"headers": []any{}, "rows": []any{}, "striped": true, "header_bg_color": "#378ADD", "header_text_color": "#ffffff", "stripe_color": "#f8f9fa", "font_size": 13, "border_color": "#e8e8e8"}},
		{Type: "coupon", Label: "Coupon", Icon: "heroicon-o-ticket", Category: "marketing", Defaults: Props{"code": "", "discount_text": "", "expires_text": "", "bg_color": "#fff3cd", "border_color": "#EF9F27", "border_style": "dashed", "text_color": "#333333"}},
		{Type: "logo-grid", Label: "Logo Grid", Icon: "heroicon-o-squares-2x2", Category: "marketing", Defaults: Props{"logos": []any{}, "cols": 3, "grayscale": true, "cell_padding": 16}},
		{Type: "countdown", Label: "Countdown", Icon: "heroicon-o-clock", Category: "marketing", Defaults: Props{"end_date": nil, "timezone": "America/Sao_Paulo", "label": "Offer ends in", "style": "default", "width": 500, "height": 80, "expired_text": "Offer expired"}},
	}
}

// prepare computes what the Blade views did in @php that text/template can't express.
func (p *Package) prepare(kind string, props Props) map[string]any {
	x := map[string]any{}
	switch kind {
	case "alert":
		types := map[string][4]string{
			"info":    {"#E6F1FB", "#185FA5", "#185FA5", "&#8505;"},
			"warning": {"#FAEEDA", "#854F0B", "#854F0B", "&#9888;"},
			"error":   {"#FCEBEB", "#A32D2D", "#A32D2D", "&#10005;"},
			"success": {"#EAF3DE", "#3B6D11", "#3B6D11", "&#10003;"},
		}
		c, ok := types[toString(props.Get("type", "info"))]
		if !ok {
			c = types["info"]
		}
		x["bg"], x["border"], x["color"], x["icon"] = props.Get("bg_color", c[0]), props.Get("border_color", c[1]), props.Get("text_color", c[2]), c[3]
	case "button":
		x["arcsize"] = int(math.Round(toFloat(props.Get("border_radius", "4")) / 44 * 100))
	case "countdown":
		x["width"], x["height"] = toInt(props.Get("width", 500)), toInt(props.Get("height", 80))
		if end := props.Get("end_date", nil); truthy(end) {
			query := []string{}
			for _, kv := range [][2]any{{"end", end}, {"tz", props.Get("timezone", "America/Sao_Paulo")},
				{"style", props.Get("style", "default")}, {"w", x["width"]}, {"h", x["height"]},
				{"expired", props.Get("expired_text", "Offer expired")}} {
				query = append(query, kv[0].(string)+"="+url.QueryEscape(toString(kv[1])))
			}
			x["url"] = strings.TrimRight(p.config.AppURL, "/") + "/mail-editor/countdown?" + strings.Join(query, "&")
		}
	case "heading":
		// ponytail: PHP casts "h2" to 0 and renders <h1>; "h2" and 2 both mean level 2 here.
		level := toInt(strings.TrimPrefix(strings.ToLower(toString(props.Get("level", 2))), "h"))
		sizes := map[int]any{1: 32, 2: 24, 3: 20, 4: 16}
		size, ok := sizes[level]
		if !ok {
			size = 24
		}
		x["size"], x["tag"] = props.Get("font_size", size), fmt.Sprintf("h%d", min(max(level, 1), 6))
	case "logo-grid":
		cols := max(toInt(props.Get("cols", 3)), 1)
		x["colWidth"] = 100 / cols
		x["imgWidth"] = int(math.Floor(552/float64(cols) - toFloat(props.Get("cell_padding", 16))*2))
		type row struct {
			Logos []any
			Fill  []int
		}
		var rows []row
		for chunk := range slices.Chunk(asList(props.Get("logos", nil)), cols) {
			rows = append(rows, row{Logos: chunk, Fill: make([]int, cols-len(chunk))})
		}
		x["rows"] = rows
	case "rating":
		stars := min(max(toInt(props.Get("stars", 5)), 0), 5)
		x["stars"] = strings.Repeat("★", stars) + strings.Repeat("☆", 5-stars)
	case "spacer":
		x["id"] = "spacer-" + strings.ToLower(rand.Text()[:13])
	case "three-columns":
		x["halfGap"] = toString(float64(toInt(props.Get("gap", 12))) / 2)
		x["cols"] = []any{props.Get("col1_content", ""), props.Get("col2_content", ""), props.Get("col3_content", "")}
	case "two-columns":
		ratios := map[string][2]string{"50-50": {"50%", "50%"}, "60-40": {"60%", "40%"}, "40-60": {"40%", "60%"}, "70-30": {"70%", "30%"}, "30-70": {"30%", "70%"}}
		r, ok := ratios[toString(props.Get("ratio", "50-50"))]
		if !ok {
			r = ratios["50-50"]
		}
		x["left"], x["right"] = r[0], r[1]
		x["halfGap"] = toString(float64(toInt(props.Get("gap", "16"))) / 2)
	case "video-thumb":
		width := toString(props.Get("width", "100%"))
		if x["imgWidth"] = strings.ReplaceAll(width, "px", ""); strings.ReplaceAll(width, "%", "") == "100" {
			x["imgWidth"] = "552"
		}
	}
	return x
}

// Block finds a registered block type.
func (p *Package) Block(kind string) (BlockType, bool) {
	b, ok := p.blocks[kind]
	return b, ok
}

// Catalog lists the registered blocks in registration order.
func (p *Package) Catalog() []BlockType {
	out := make([]BlockType, 0, len(p.order))
	for _, kind := range p.order {
		out = append(out, p.blocks[kind])
	}
	return out
}

// RenderBlock renders one block over its defaults; an unknown type renders "".
func (p *Package) RenderBlock(b Block) (string, error) {
	t, ok := p.blocks[b.Type]
	if !ok {
		return "", nil
	}
	props := Props{}
	for k, v := range t.Defaults {
		props[k] = v
	}
	for k, v := range b.Props {
		props[k] = v
	}
	if t.Render != nil {
		return t.Render(props)
	}
	return render(t.Type, view{Props: props, X: p.prepare(t.Type, props)})
}

func (p *Package) body(blocks []Block) (content, mediaQueries string, err error) {
	var parts, queries []string
	for _, b := range blocks {
		if t, ok := p.blocks[b.Type]; ok && t.MediaQueries != "" && !slices.Contains(queries, t.MediaQueries) {
			queries = append(queries, t.MediaQueries)
		}
		out, err := p.RenderBlock(b)
		if err != nil {
			return "", "", err
		}
		parts = append(parts, out)
	}
	return strings.Join(parts, "\n"), strings.Join(queries, "\n"), nil
}

// Export renders blocks into the full email document (XHTML, MSO conditionals, dark mode, the
// blocks' media queries once each). Settings references (@key) are resolved first.
func (p *Package) Export(blocks []Block, settings Props) (string, error) {
	content, queries, err := p.body(blocks)
	if err != nil {
		return "", err
	}
	return render("email-wrapper", view{Props: ResolveReferences(settings), X: map[string]any{"content": content, "mediaQueries": queries}})
}

// Preview renders the builder's preview frame for a mail client: gmail, outlook, apple or mobile.
func (p *Package) Preview(blocks []Block, settings Props, client string) (string, error) {
	content, queries, err := p.body(blocks)
	if err != nil {
		return "", err
	}
	return render("preview", view{Props: settings, X: map[string]any{"content": content, "mediaQueries": queries, "client": client}})
}

// Validate returns the exporter's warnings: no footer, no preheader, images without alt, size.
func Validate(blocks []Block) []string {
	var warnings []string
	if !hasType(blocks, "footer") {
		warnings = append(warnings, "No Footer block found. Unsubscribe is required by law (CAN-SPAM/LGPD).")
	}
	if !hasType(blocks, "preheader") {
		warnings = append(warnings, "No Preheader block found. Recommended to improve open rates.")
	}
	for _, b := range blocks {
		if b.Type == "image" && !truthy(b.Props["alt"]) {
			warnings = append(warnings, "Image without alt text. Required for accessibility.")
		}
	}
	if estimatedSize(blocks) > 102400 {
		warnings = append(warnings, "Template may exceed 100KB. Some clients clip larger emails.")
	}
	return warnings
}

func hasType(blocks []Block, kind string) bool {
	return slices.ContainsFunc(blocks, func(b Block) bool { return b.Type == kind })
}

func firstOf(blocks []Block, kind string) (Block, bool) {
	i := slices.IndexFunc(blocks, func(b Block) bool { return b.Type == kind })
	if i < 0 {
		return Block{}, false
	}
	return blocks[i], true
}

func estimatedSize(blocks []Block) float64 {
	data, _ := json.Marshal(blocks)
	return float64(len(data)) * 1.5
}

// ---- Variables ----

var (
	eachOpen  = regexp.MustCompile(`\{\{#each\s+(\w+)\}\}`)
	ifOpen    = regexp.MustCompile(`\{\{#if\s+(\w+)\}\}`)
	simpleVar = regexp.MustCompile(`\{\{(\w+)(?:\|([^}]*))?\}\}`)
)

// Process applies the variable syntax to text: {{#each items}}{{this.name}} {{@index}}{{/each}},
// {{#if var}}a{{#else}}b{{/if}}, then {{name}} and {{name|fallback}}. Unknown variables without a
// fallback stay as they are.
func Process(text string, vars map[string]any) string {
	text = innermost(text, eachOpen, "{{/each}}", func(name, body string) string {
		items := vars[name]
		if _, isMap := asMap(items); !isList(items) && !isMap {
			return ""
		}
		var out strings.Builder
		for i, item := range asList(items) {
			row := body
			if m, ok := asMap(item); ok {
				for k, v := range m {
					row = strings.ReplaceAll(row, "{{this."+k+"}}", toString(v))
				}
			} else {
				row = strings.ReplaceAll(row, "{{this}}", toString(item))
			}
			out.WriteString(strings.ReplaceAll(row, "{{@index}}", strconv.Itoa(i)))
		}
		return out.String()
	})
	text = innermost(text, ifOpen, "{{/if}}", func(name, body string) string {
		yes, no, _ := strings.Cut(body, "{{#else}}")
		if v := vars[name]; truthy(v) && toString(v) != "false" {
			return yes
		}
		return no
	})
	var out strings.Builder
	last := 0
	for _, m := range simpleVar.FindAllStringSubmatchIndex(text, -1) {
		out.WriteString(text[last:m[0]])
		last = m[1]
		if v, ok := vars[text[m[2]:m[3]]]; ok && v != nil && v != "" {
			out.WriteString(toString(v))
		} else if m[4] >= 0 {
			out.WriteString(text[m[4]:m[5]])
		} else {
			out.WriteString(text[m[0]:m[1]])
		}
	}
	out.WriteString(text[last:])
	return out.String()
}

// innermost replaces open...close sections that hold no other opener, in up to 10 passes (the
// PHP regex used a negative lookahead, which RE2 lacks).
func innermost(text string, open *regexp.Regexp, closing string, fn func(name, body string) string) string {
	for range 10 {
		var out strings.Builder
		rest, changed := text, false
		for {
			c := strings.Index(rest, closing)
			if c < 0 {
				break
			}
			opens := open.FindAllStringSubmatchIndex(rest[:c], -1)
			if len(opens) == 0 {
				out.WriteString(rest[:c+len(closing)])
				rest = rest[c+len(closing):]
				continue
			}
			o := opens[len(opens)-1]
			out.WriteString(rest[:o[0]])
			out.WriteString(fn(rest[o[2]:o[3]], rest[o[1]:c]))
			rest, changed = rest[c+len(closing):], true
		}
		out.WriteString(rest)
		text = out.String()
		if !changed {
			break
		}
	}
	return text
}

// ProcessProps applies Process to every string in props, recursively.
func ProcessProps(props Props, vars map[string]any) Props {
	out := make(Props, len(props))
	for k, v := range props {
		out[k] = processValue(v, vars)
	}
	return out
}

func processValue(v any, vars map[string]any) any {
	switch x := v.(type) {
	case string:
		return Process(x, vars)
	case map[string]any:
		return map[string]any(ProcessProps(x, vars))
	case Props:
		return ProcessProps(x, vars)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = processValue(item, vars)
		}
		return out
	}
	return v
}

// ProcessBlocks returns the blocks with ProcessProps applied.
func ProcessBlocks(blocks []Block, vars map[string]any) []Block {
	out := make([]Block, len(blocks))
	for i, b := range blocks {
		out[i] = Block{ID: b.ID, Type: b.Type, Props: ProcessProps(b.Props, vars)}
	}
	return out
}

// ExtractVariables lists the variable names used in text ({{x}}, {{x|y}}, {{#if x}}, {{#each x}}).
func ExtractVariables(text string) []string {
	var names []string
	for _, re := range []*regexp.Regexp{simpleVar, ifOpen, eachOpen} {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			if m[1] != "" && !slices.Contains(names, m[1]) {
				names = append(names, m[1])
			}
		}
	}
	return names
}

// ExtractBlockVariables lists the variables used in the blocks' props.
func ExtractBlockVariables(blocks []Block) []string {
	var parts []string
	for _, b := range blocks {
		data, _ := json.Marshal(b.Props)
		parts = append(parts, string(data))
	}
	return ExtractVariables(strings.Join(parts, " "))
}

// ---- Plain text ----

var (
	brTag   = regexp.MustCompile(`(?i)<br\s*/?>`)
	pClose  = regexp.MustCompile(`(?i)</p>`)
	anyTag  = regexp.MustCompile(`<!--[\s\S]*?-->|<[^>]*>`)
	divider = strings.Repeat("-", 40)
)

func stripHTML(s string) string {
	s = pClose.ReplaceAllString(brTag.ReplaceAllString(s, "\n"), "\n")
	return html.UnescapeString(strings.TrimSpace(anyTag.ReplaceAllString(s, "")))
}

func joinTruthy(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return !truthy(s) }), sep)
}

// Plaintext is the text version of the blocks, one paragraph per block.
func Plaintext(blocks []Block) string {
	var parts []string
	for _, b := range blocks {
		if text := blockText(b); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func blockText(b Block) string {
	p := b.Props
	str := func(key, fallback string) string { return toString(p.Get(key, fallback)) }
	cta := func() string {
		if truthy(p["cta_text"]) {
			return str("cta_text", "") + ": " + str("cta_url", "")
		}
		return ""
	}
	switch b.Type {
	case "heading":
		return strings.ToUpper(str("text", "")) + "\n" + strings.Repeat("=", 40)
	case "paragraph":
		return stripHTML(str("html", ""))
	case "button":
		return str("text", "Link") + ": " + str("url", "")
	case "image":
		return "[Image: " + str("alt", "no description") + "]"
	case "divider":
		return divider
	case "hero":
		return joinTruthy("\n", str("title", ""), str("subtitle", ""), cta())
	case "testimonial":
		return `"` + str("quote", "") + `" — ` + str("author", "")
	case "alert":
		return "[" + strings.ToUpper(str("type", "INFO")) + "] " + str("text", "")
	case "footer":
		unsubscribe := ""
		if truthy(p["unsubscribe_url"]) {
			unsubscribe = "Unsubscribe: " + str("unsubscribe_url", "")
		}
		return joinTruthy("\n", str("address", ""), unsubscribe, str("copyright", ""))
	case "list":
		var lines []string
		for i, item := range asList(p["items"]) {
			prefix := str("bullet_char", "*")
			if str("type", "unordered") == "ordered" {
				prefix = strconv.Itoa(i+1) + "."
			}
			lines = append(lines, "  "+prefix+" "+toString(field(item, "text", item)))
		}
		return strings.Join(lines, "\n")
	case "product-card":
		price := str("price", "")
		if truthy(p["old_price"]) {
			price = "From: " + str("old_price", "") + " -> " + price
		}
		return joinTruthy("\n", str("name", ""), price, str("description", ""), cta())
	case "coupon":
		code := ""
		if truthy(p["code"]) {
			code = "Code: " + str("code", "")
		}
		return joinTruthy("\n", str("discount_text", ""), code, str("expires_text", ""))
	case "rating":
		author := ""
		if truthy(p["author"]) {
			author = "— " + str("author", "")
		}
		return joinTruthy("\n", strings.Repeat("*", max(toInt(p.Get("stars", 5)), 0))+"/5", str("text", ""), author)
	case "video-thumb":
		return "[Video: " + str("alt", "Watch video") + "]: " + str("video_url", "")
	case "data-table":
		headers := asList(p["headers"])
		if len(headers) == 0 {
			return ""
		}
		row := func(cells []any) string {
			out := make([]string, len(cells))
			for i, c := range cells {
				out[i] = toString(c)
			}
			return strings.Join(out, " | ")
		}
		lines := []string{row(headers)}
		lines = append(lines, strings.Repeat("-", len(lines[0])))
		for _, r := range asList(p["rows"]) {
			lines = append(lines, row(asList(r)))
		}
		return strings.Join(lines, "\n")
	case "countdown":
		return str("label", "Countdown") + ": " + str("end_date", "")
	case "two-columns":
		return joinTruthy("\n\n", stripHTML(str("left_content", "")), stripHTML(str("right_content", "")))
	case "three-columns":
		return joinTruthy("\n\n", stripHTML(str("col1_content", "")), stripHTML(str("col2_content", "")), stripHTML(str("col3_content", "")))
	case "logo-grid":
		return "[Logos]"
	}
	return ""
}

// ---- Themes ----

var themeMapping = map[string]map[string]string{
	"button":       {"bg_color": "button_bg", "text_color": "button_text"},
	"hero":         {"bg_color": "primary_color", "cta_bg_color": "button_bg", "cta_text_color": "button_text"},
	"heading":      {"color": "text_color"},
	"paragraph":    {"color": "text_color"},
	"product-card": {"cta_bg_color": "button_bg"},
	"coupon":       {"border_color": "accent_color"},
	"footer":       {"text_color": "muted_color"},
}

// ApplyTheme maps theme keys (primary_color, button_bg, button_text, text_color, accent_color,
// muted_color, font_family) onto the blocks' props.
func ApplyTheme(blocks []Block, theme Props) []Block {
	out := make([]Block, len(blocks))
	for i, b := range blocks {
		props := Props{}
		for k, v := range b.Props {
			props[k] = v
		}
		for prop, key := range themeMapping[b.Type] {
			if v := theme[key]; v != nil {
				props[prop] = v
			}
		}
		if f := theme["font_family"]; f != nil && slices.Contains([]string{"heading", "paragraph", "button", "hero"}, b.Type) {
			props["font_family"] = f
		}
		out[i] = Block{ID: b.ID, Type: b.Type, Props: props}
	}
	return out
}

// ResolveReferences replaces "@key" setting values with settings[key] when it exists.
func ResolveReferences(settings Props) Props {
	out := make(Props, len(settings))
	for k, v := range settings {
		out[k] = v
		if s, ok := v.(string); ok && strings.HasPrefix(s, "@") {
			if ref, ok := settings[s[1:]]; ok && ref != nil {
				out[k] = ref
			}
		}
	}
	return out
}

// ---- PHP-ish value helpers ----

var htmlEscaper = strings.NewReplacer("&", "&amp;", `"`, "&quot;", "'", "&#039;", "<", "&lt;", ">", "&gt;")

// escape is Blade's {{ }}: htmlspecialchars of the value as a string.
func escape(v any) string { return htmlEscaper.Replace(toString(v)) }

// toString is PHP's (string) cast: null and false are "", true is "1", 14.0 is "14".
func toString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "1"
		}
		return ""
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return toString(float64(x))
	case json.Number:
		return x.String()
	case fmt.Stringer:
		return x.String()
	}
	return fmt.Sprint(v)
}

// toFloat is PHP's numeric cast: leading number of a string, 0 otherwise.
func toFloat(v any) float64 {
	switch x := v.(type) {
	case bool:
		if x {
			return 1
		}
		return 0
	case nil:
		return 0
	}
	rv := reflect.ValueOf(v)
	switch {
	case rv.CanInt():
		return float64(rv.Int())
	case rv.CanUint():
		return float64(rv.Uint())
	case rv.CanFloat():
		return rv.Float()
	}
	s := strings.TrimSpace(toString(v))
	end := 0
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || s[end] == '.' || (end == 0 && (s[end] == '-' || s[end] == '+'))) {
		end++
	}
	f, _ := strconv.ParseFloat(s[:end], 64)
	return f
}

func toInt(v any) int { return int(toFloat(v)) }

// truthy is PHP truthiness: null, false, 0, "", "0" and empty arrays are false.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != "" && x != "0"
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return rv.Len() > 0
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return toFloat(v) != 0
	case reflect.Pointer:
		return !rv.IsNil()
	}
	return true
}

func isList(v any) bool {
	k := reflect.ValueOf(v).Kind()
	return k == reflect.Slice || k == reflect.Array
}

// asList is PHP's (array) cast for lists: a slice as []any, a map as its values in key order,
// a scalar as one item, nil as none.
func asList(v any) []any {
	if v == nil {
		return nil
	}
	if l, ok := v.([]any); ok {
		return l
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]any, rv.Len())
		for i := range out {
			out[i] = rv.Index(i).Interface()
		}
		return out
	case reflect.Map:
		m, _ := asMap(v)
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]any, len(keys))
		for i, k := range keys {
			out[i] = m[k]
		}
		return out
	}
	return []any{v}
}

// asMap reads any string-keyed map.
func asMap(v any) (map[string]any, bool) {
	switch x := v.(type) {
	case map[string]any:
		return x, true
	case Props:
		return x, true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String {
		return nil, false
	}
	out := make(map[string]any, rv.Len())
	for it := rv.MapRange(); it.Next(); {
		out[it.Key().String()] = it.Value().Interface()
	}
	return out, true
}

// field is $item[key] ?? fallback for a map item, fallback otherwise.
func field(item any, key string, fallback any) any {
	if m, ok := asMap(item); ok {
		return Props(m).Get(key, fallback)
	}
	return fallback
}

func runes(s string) int { return utf8.RuneCountInString(s) }
