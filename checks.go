package maileditor

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.laravel.com/str"
)

// Check is one result of QualityCheck, SpamScore or AccessibilityCheck. Status is ok, warning
// or error; Points (SpamScore) is the deduction; WCAG (AccessibilityCheck) is the criterion.
type Check struct {
	Label   string `json:"label"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Points  int    `json:"points"`
	WCAG    string `json:"wcag,omitempty"`
}

func ok(label, message string) Check { return Check{Label: label, Status: "ok", Message: message} }

func warn(label, message string, points int) Check {
	return Check{Label: label, Status: "warning", Message: message, Points: points}
}

func fail(label, message string, points int) Check {
	return Check{Label: label, Status: "error", Message: message, Points: points}
}

// allText joins the subject and every top-level string prop.
func allText(subject string, blocks []Block, lower bool) string {
	text := subject
	for _, b := range blocks {
		for _, v := range b.Props {
			if s, isString := v.(string); isString {
				text += " " + s
			}
		}
	}
	if lower {
		return strings.ToLower(text)
	}
	return text
}

func missingAlts(blocks []Block) int {
	missing := 0
	for _, b := range blocks {
		if b.Type == "image" && !truthy(b.Props["alt"]) {
			missing++
		}
		if b.Type == "product-card" && !truthy(b.Props["image_alt"]) && truthy(b.Props["image_src"]) {
			missing++
		}
	}
	return missing
}

// ---- QualityChecker ----

var qualitySpamWords = []string{"free", "grátis", "gratuito", "100%", "act now", "limited time",
	"click here", "buy now", "order now", "don't miss", "urgent",
	"congratulations", "winner", "prize", "cash", "guarantee"}

var notUpper = regexp.MustCompile(`[^A-Z]`)

// QualityCheck runs the pre-send checklist: preheader, unsubscribe, alt text, subject, size,
// button URLs, hosted images, font size and spam words.
func QualityCheck(subject string, blocks []Block) []Check {
	checks := []Check{}

	if pre, found := firstOf(blocks, "preheader"); !found {
		checks = append(checks, warn("Preheader", "No preheader block found. Recommended to improve open rates.", 0))
	} else if n := runes(toString(pre.Props["text"])); n < 30 {
		checks = append(checks, warn("Preheader", fmt.Sprintf("Preheader too short (%d chars). Recommended: 30-90 characters.", n), 0))
	} else if n > 90 {
		checks = append(checks, warn("Preheader", fmt.Sprintf("Preheader too long (%d chars). May be truncated. Recommended: 30-90 characters.", n), 0))
	} else {
		checks = append(checks, ok("Preheader", "Preheader looks good."))
	}

	if footer, found := firstOf(blocks, "footer"); !found {
		checks = append(checks, fail("Unsubscribe", "No footer block found. Unsubscribe link is required by law (CAN-SPAM/LGPD).", 0))
	} else if !truthy(footer.Props["unsubscribe_url"]) {
		checks = append(checks, fail("Unsubscribe", "Footer has no unsubscribe URL. Required by law.", 0))
	} else {
		checks = append(checks, ok("Unsubscribe", "Unsubscribe link present."))
	}

	if n := missingAlts(blocks); n > 0 {
		checks = append(checks, warn("Image Alt Text", fmt.Sprintf("%d image(s) without alt text. Required for accessibility.", n), 0))
	} else {
		checks = append(checks, ok("Image Alt Text", "All images have alt text."))
	}

	n := runes(subject)
	switch {
	case n < 20:
		checks = append(checks, warn("Subject Line", fmt.Sprintf("Subject too short (%d chars). Recommended: 20-60 characters.", n), 0))
	case n > 60:
		checks = append(checks, warn("Subject Line", fmt.Sprintf("Subject too long (%d chars). May be truncated. Recommended: 20-60 characters.", n), 0))
	case float64(len(notUpper.ReplaceAllString(subject, "")))/float64(max(n, 1)) > 0.5:
		checks = append(checks, warn("Subject Line", "Subject has excessive ALL CAPS. This may trigger spam filters.", 0))
	default:
		checks = append(checks, ok("Subject Line", "Subject line looks good."))
	}

	if estimatedSize(blocks) > 102400 {
		checks = append(checks, warn("HTML Size", "Template may exceed 100KB. Some clients (Gmail) clip larger emails.", 0))
	} else {
		checks = append(checks, ok("HTML Size", "Template size is within limits."))
	}

	invalid := 0
	for _, b := range blocks {
		key := map[string]string{"button": "url", "hero": "cta_url", "product-card": "cta_url"}[b.Type]
		if key == "" {
			continue
		}
		if u := toString(b.Props[key]); slices.Contains([]string{"#", "", "http://", "https://"}, u) {
			invalid++
		}
	}
	if invalid > 0 {
		checks = append(checks, fail("Button URLs", fmt.Sprintf("%d button(s) with empty or placeholder URL (#).", invalid), 0))
	} else {
		checks = append(checks, ok("Button URLs", "All buttons have valid URLs."))
	}

	hosted := 0
	for _, b := range blocks {
		key := map[string]string{"image": "src", "hero": "bg_image", "product-card": "image_src", "video-thumb": "thumb_src", "header": "logo_src"}[b.Type]
		src := toString(b.Props[key])
		if key == "" || !truthy(src) {
			continue
		}
		if strings.Contains(src, "localhost") || strings.Contains(src, "127.0.0.1") || !strings.HasPrefix(src, "http") {
			hosted++
		}
	}
	if hosted > 0 {
		checks = append(checks, fail("Images Hosted", fmt.Sprintf("%d image(s) using localhost or relative URLs. Must use publicly hosted URLs.", hosted), 0))
	} else {
		checks = append(checks, ok("Images Hosted", "All images use hosted URLs."))
	}

	if small := smallFonts(blocks, 13); small > 0 {
		checks = append(checks, warn("Font Size", fmt.Sprintf("%d block(s) with font size below 13px. May be hard to read on mobile.", small), 0))
	} else {
		checks = append(checks, ok("Font Size", "All font sizes are readable."))
	}

	text := allText(subject, blocks, true)
	found := []string{}
	for _, w := range qualitySpamWords {
		if strings.Contains(text, w) {
			found = append(found, w)
		}
	}
	if len(found) > 3 || strings.Count(text, "!") > 5 {
		checks = append(checks, warn("Spam Score", "Potential spam triggers detected: "+strings.Join(found[:min(len(found), 5)], ", ")+". Excessive use may affect deliverability.", 0))
	} else {
		checks = append(checks, ok("Spam Score", "No significant spam triggers detected."))
	}
	return checks
}

func smallFonts(blocks []Block, limit int) int {
	small := 0
	for _, b := range blocks {
		if size := b.Props["font_size"]; size != nil && toInt(size) < limit && b.Type != "footer" && b.Type != "preheader" {
			small++
		}
	}
	return small
}

// ---- SpamScoreAnalyzer ----

var spamWordsHigh = []string{"act now", "apply now", "buy direct", "buy now", "click below",
	"click here", "click now", "direct email", "don't delete",
	"don't miss", "exclusive deal", "expire", "free", "grátis",
	"gratuito", "great offer", "increase", "incredible deal",
	"limited time", "new customers only", "no obligation",
	"offer expires", "once in a lifetime", "order now", "please read",
	"special promotion", "urgent", "what are you waiting for",
	"while supplies last", "winner", "you have been selected"}

var spamWordsMedium = []string{"100%", "additional income", "be your own boss", "cash",
	"congratulations", "credit", "discount", "double your",
	"earn extra", "extra cash", "fast cash", "financial freedom",
	"guarantee", "income", "investment", "lowest price",
	"luxury", "money back", "no catch", "no cost", "no fees",
	"no strings", "obligation", "prize", "profit", "promise",
	"risk free", "satisfaction", "save big", "save up to",
	"special offer", "trial", "unlimited", "unsecured"}

var (
	capsWord   = regexp.MustCompile(`\b[A-Z]{3,}\b`)
	shortener  = regexp.MustCompile(`(?i)\b(bit\.ly|tinyurl|goo\.gl|t\.co|ow\.ly|is\.gd)\b`)
	ipURL      = regexp.MustCompile(`https?://\d+\.\d+\.\d+\.\d+`)
	htmlTagsRe = regexp.MustCompile(`<[^>]*>`)
)

// SpamScore returns a deliverability score from 0 to 100 (100 minus the checks' deductions) and
// the twelve checks behind it.
func SpamScore(subject string, blocks []Block) (int, []Check) {
	checks := []Check{}

	textLen, images := 0, 0
	for _, b := range blocks {
		if slices.Contains([]string{"paragraph", "heading", "alert", "testimonial", "list"}, b.Type) {
			textLen += runes(htmlTagsRe.ReplaceAllString(toString(b.Props.Get("html", b.Props.Get("text", ""))), ""))
		}
		if slices.Contains([]string{"image", "hero", "product-card", "video-thumb", "logo-grid"}, b.Type) {
			images++
		}
	}
	switch {
	case textLen == 0 && images > 0:
		checks = append(checks, fail("Text/Image Ratio", "Email is image-only. Add text content — image-only emails are flagged by spam filters.", -25))
	case images > 0 && textLen < 100:
		checks = append(checks, warn("Text/Image Ratio", "Very low text-to-image ratio. Recommended: at least 60% text, 40% images.", -10))
	default:
		checks = append(checks, ok("Text/Image Ratio", "Good text-to-image ratio."))
	}

	lower := allText(subject, blocks, true)
	var high, medium []string
	for _, w := range spamWordsHigh {
		if strings.Contains(lower, w) {
			high = append(high, w)
		}
	}
	for _, w := range spamWordsMedium {
		if strings.Contains(lower, w) {
			medium = append(medium, w)
		}
	}
	if total := len(high) + len(medium); total == 0 {
		checks = append(checks, ok("Spam Words", "No spam trigger words detected."))
	} else {
		words := append(slices.Clone(high), medium...)
		c := warn("Spam Words", fmt.Sprintf("Found %d spam trigger word(s): %s.", total, strings.Join(words[:min(len(words), 5)], ", ")), max(-(len(high)*5+len(medium)*2), -30))
		if total > 5 {
			c.Status = "error"
		}
		checks = append(checks, c)
	}

	text := allText(subject, blocks, false)
	switch n := strings.Count(text, "!"); {
	case n > 10:
		checks = append(checks, fail("Exclamation Marks", fmt.Sprintf("Excessive exclamation marks (%d). This is a strong spam signal.", n), -15))
	case n > 5:
		checks = append(checks, warn("Exclamation Marks", fmt.Sprintf("Multiple exclamation marks (%d). Try to reduce them.", n), -5))
	default:
		checks = append(checks, ok("Exclamation Marks", "Exclamation usage is reasonable."))
	}

	switch n := len(capsWord.FindAllString(text, -1)); {
	case n > 10:
		checks = append(checks, fail("ALL CAPS", fmt.Sprintf("Excessive ALL CAPS words (%d). Major spam trigger.", n), -15))
	case n > 3:
		checks = append(checks, warn("ALL CAPS", fmt.Sprintf("Multiple ALL CAPS words (%d). Reduce usage.", n), -5))
	default:
		checks = append(checks, ok("ALL CAPS", "No excessive capitalization."))
	}

	switch n := runes(subject); {
	case n == 0:
		checks = append(checks, fail("Subject Line", "No subject line. This will likely be flagged as spam.", -20))
	case n < 20:
		checks = append(checks, warn("Subject Line", fmt.Sprintf("Subject too short (%d chars). Recommended: 20-60 characters.", n), -5))
	case n > 60:
		checks = append(checks, warn("Subject Line", fmt.Sprintf("Subject too long (%d chars). May be truncated on mobile.", n), -3))
	default:
		checks = append(checks, ok("Subject Line", "Subject line length is good."))
	}

	if pre, found := firstOf(blocks, "preheader"); !found {
		checks = append(checks, warn("Preheader", "No preheader text. Adding one improves open rates.", -3))
	} else if n := runes(toString(pre.Props["text"])); n < 30 || n > 90 {
		checks = append(checks, warn("Preheader", fmt.Sprintf("Preheader length (%d chars) outside optimal range (30-90).", n), -2))
	} else {
		checks = append(checks, ok("Preheader", "Preheader looks good."))
	}

	if footer, found := firstOf(blocks, "footer"); !found {
		checks = append(checks, fail("Unsubscribe", "No footer with unsubscribe link. Required by CAN-SPAM/LGPD.", -20))
	} else if !truthy(footer.Props["unsubscribe_url"]) {
		checks = append(checks, fail("Unsubscribe", "Footer has no unsubscribe URL.", -15))
	} else {
		checks = append(checks, ok("Unsubscribe", "Unsubscribe link present."))
	}

	if n := missingAlts(blocks); n > 0 {
		checks = append(checks, warn("Image Alt Text", fmt.Sprintf("%d image(s) without alt text.", n), -n*2))
	} else {
		checks = append(checks, ok("Image Alt Text", "All images have alt text."))
	}

	switch size := estimatedSize(blocks); {
	case size > 102400:
		checks = append(checks, fail("Email Size", "Template may exceed 100KB. Gmail clips larger emails.", -10))
	case size > 80000:
		checks = append(checks, warn("Email Size", "Template approaching 100KB limit.", -3))
	default:
		checks = append(checks, ok("Email Size", "Email size is within limits."))
	}

	var issues []string
	for _, b := range blocks {
		for _, v := range b.Props {
			s, isString := v.(string)
			if !isString || !strings.HasPrefix(s, "http") {
				continue
			}
			if shortener.MatchString(s) {
				issues = append(issues, "URL shortener detected")
			}
			if ipURL.MatchString(s) {
				issues = append(issues, "IP-based URL detected")
			}
		}
	}
	if len(issues) > 0 {
		unique := slices.Compact(slices.Sorted(slices.Values(issues)))
		checks = append(checks, warn("URL Patterns", "Suspicious URL patterns: "+strings.Join(unique, ", ")+".", -len(issues)*5))
	} else {
		checks = append(checks, ok("URL Patterns", "All URLs look clean."))
	}

	hidden := ok("Hidden Text", "No hidden text detected.")
	for _, b := range blocks {
		color, isString := b.Props.Get("color", b.Props.Get("text_color", nil)).(string)
		if isString && slices.Contains([]string{"#ffffff", "#fff", "#fefefe", "#fafafa"}, strings.ToLower(color)) && b.Type != "preheader" {
			hidden = warn("Hidden Text", "Detected near-white font color. This can trigger spam filters.", -10)
			break
		}
	}
	checks = append(checks, hidden)

	links := 0
	for _, b := range blocks {
		if slices.Contains([]string{"button", "hero", "product-card"}, b.Type) {
			links++
		}
		if b.Type == "paragraph" {
			links += strings.Count(strings.ToLower(toString(b.Props["html"])), "<a ")
		}
	}
	if links > 15 {
		checks = append(checks, warn("Link Density", fmt.Sprintf("High number of links (%d). Excessive links can trigger spam filters.", links), -5))
	} else {
		checks = append(checks, ok("Link Density", "Link density is reasonable."))
	}

	score := 100
	for _, c := range checks {
		score += c.Points
	}
	return max(score, 0), checks
}

// ---- AccessibilityChecker ----

var rtlText = regexp.MustCompile(`[\x{0600}-\x{06FF}\x{0590}-\x{05FF}]`)

// AccessibilityCheck runs the WCAG checks: alt text, contrast, font sizes, link text, heading
// order, button labels, text direction and data tables.
func AccessibilityCheck(blocks []Block) []Check {
	wcag := func(c Check, criterion string) Check { c.WCAG = criterion; return c }
	checks := []Check{}

	missing := 0
	for _, b := range blocks {
		keys, found := map[string][2]string{"image": {"src", "alt"}, "product-card": {"image_src", "image_alt"}, "header": {"logo_src", "logo_alt"}}[b.Type]
		if found && truthy(b.Props[keys[0]]) && !truthy(b.Props[keys[1]]) {
			missing++
		}
	}
	if missing > 0 {
		checks = append(checks, wcag(fail("Image Alt Text", fmt.Sprintf("%d image(s) missing alt text. Screen readers cannot describe these images.", missing), 0), "1.1.1"))
	} else {
		checks = append(checks, wcag(ok("Image Alt Text", "All images have alt text."), "1.1.1"))
	}

	var low []string
	for _, b := range blocks {
		text, bg := b.Props.Get("color", b.Props.Get("text_color", nil)), b.Props["bg_color"]
		if truthy(text) && truthy(bg) {
			if r := ContrastRatio(toString(text), toString(bg)); r < 4.5 {
				low = append(low, fmt.Sprintf("%s block: contrast ratio %s:1 (minimum 4.5:1)", b.Type, toString(r)))
			}
		}
		if slices.Contains([]string{"button", "hero", "product-card"}, b.Type) {
			btnBg, btnText := b.Props.Get("bg_color", b.Props.Get("cta_bg_color", nil)), b.Props.Get("text_color", b.Props.Get("cta_text_color", nil))
			if truthy(btnBg) && truthy(btnText) {
				if r := ContrastRatio(toString(btnText), toString(btnBg)); r < 4.5 {
					low = append(low, fmt.Sprintf("%s button: contrast ratio %s:1", b.Type, toString(r)))
				}
			}
		}
	}
	if len(low) > 0 {
		checks = append(checks, wcag(warn("Color Contrast", "Low contrast detected: "+strings.Join(low[:min(len(low), 3)], "; ")+".", 0), "1.4.3"))
	} else {
		checks = append(checks, wcag(ok("Color Contrast", "Color contrast meets WCAG AA standards."), "1.4.3"))
	}

	if small := smallFonts(blocks, 14); small > 0 {
		checks = append(checks, wcag(warn("Font Sizes", fmt.Sprintf("%d block(s) with font size below 14px. May be hard to read on mobile devices.", small), 0), "1.4.4"))
	} else {
		checks = append(checks, wcag(ok("Font Sizes", "All font sizes are accessible."), "1.4.4"))
	}

	generic := []string{"click here", "here", "read more", "learn more", "link", "more"}
	vague := 0
	for _, b := range blocks {
		if b.Type == "button" && slices.Contains(generic, strings.ToLower(strings.TrimSpace(toString(b.Props["text"])))) {
			vague++
		}
		if b.Type == "paragraph" {
			html := strings.ToLower(toString(b.Props["html"]))
			for _, g := range generic {
				if regexp.MustCompile(`(?i)<a[^>]*>\s*` + regexp.QuoteMeta(g) + `\s*</a>`).MatchString(html) {
					vague++
				}
			}
		}
	}
	if vague > 0 {
		checks = append(checks, wcag(warn("Link Text", fmt.Sprintf(`%d link(s) with generic text (e.g., "click here"). Use descriptive text for screen readers.`, vague), 0), "2.4.4"))
	} else {
		checks = append(checks, wcag(ok("Link Text", "All links have descriptive text."), "2.4.4"))
	}

	var levels []int
	for _, b := range blocks {
		if b.Type == "heading" {
			levels = append(levels, toInt(strings.ReplaceAll(toString(b.Props.Get("level", "h2")), "h", "")))
		}
	}
	skip := false
	for i := 1; i < len(levels); i++ {
		skip = skip || levels[i] > levels[i-1]+1
	}
	switch {
	case len(levels) == 0:
		checks = append(checks, wcag(ok("Heading Hierarchy", "No heading hierarchy issues."), "1.3.1"))
	case skip:
		checks = append(checks, wcag(warn("Heading Hierarchy", "Heading levels are skipped (e.g., h1 to h3). Use sequential levels for screen readers.", 0), "1.3.1"))
	default:
		checks = append(checks, wcag(ok("Heading Hierarchy", "Heading hierarchy is correct."), "1.3.1"))
	}

	unlabeled := 0
	for _, b := range blocks {
		if !slices.Contains([]string{"button", "hero", "product-card"}, b.Type) {
			continue
		}
		key := "cta_text"
		if b.Type == "button" {
			key = "text"
		}
		if !truthy(strings.TrimSpace(toString(b.Props[key]))) {
			unlabeled++
		}
	}
	if unlabeled > 0 {
		checks = append(checks, wcag(fail("Button Labels", fmt.Sprintf("%d button(s) without visible text. Buttons must have labels.", unlabeled), 0), "4.1.2"))
	} else {
		checks = append(checks, wcag(ok("Button Labels", "All buttons have labels."), "4.1.2"))
	}

	rtl := slices.ContainsFunc(blocks, func(b Block) bool {
		for _, v := range b.Props {
			if s, isString := v.(string); isString && rtlText.MatchString(s) {
				return true
			}
		}
		return false
	})
	if rtl {
		checks = append(checks, wcag(warn("Text Direction", `RTL text detected. Ensure dir="rtl" is set for right-to-left content sections.`, 0), "1.3.2"))
	} else {
		checks = append(checks, wcag(ok("Text Direction", "No text direction issues."), "1.3.2"))
	}

	if hasType(blocks, "data-table") {
		checks = append(checks, wcag(ok("Data Tables", "Data tables use proper table markup with headers."), "1.3.1"))
	} else {
		checks = append(checks, wcag(ok("Data Tables", "No data table issues."), "1.3.1"))
	}
	return checks
}

// ContrastRatio is the WCAG contrast ratio of two hex colors, rounded to one decimal.
func ContrastRatio(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	return math.Round((max(la, lb)+0.05)/(min(la, lb)+0.05)*10) / 10
}

func luminance(hex string) float64 {
	hex = strings.TrimLeft(hex, "#")
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	if len(hex) != 6 {
		return 0
	}
	channel := func(s string) float64 {
		n, _ := strconv.ParseUint(s, 16, 8)
		c := float64(n) / 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*channel(hex[0:2]) + 0.7152*channel(hex[2:4]) + 0.0722*channel(hex[4:6])
}

// ---- LinkChecker ----

// Link is a URL found in a block.
type Link struct {
	URL       string `json:"url"`
	BlockType string `json:"block_type"`
}

// LinkResult is a checked URL; Status is ok, warning, error or skipped.
type LinkResult struct {
	Link
	Status  string `json:"status"`
	Message string `json:"message"`
}

var hrefRe = regexp.MustCompile(`(?i)href=["']([^"']+)["']`)

// ExtractLinks lists the blocks' http(s) URLs (props, paragraph hrefs, footer social links), once each.
func ExtractLinks(blocks []Block) []Link {
	var links []Link
	add := func(u, kind string) {
		if strings.HasPrefix(u, "http") && !slices.ContainsFunc(links, func(l Link) bool { return l.URL == u }) {
			links = append(links, Link{URL: u, BlockType: kind})
		}
	}
	keys := map[string][]string{"button": {"url"}, "hero": {"cta_url"}, "product-card": {"cta_url"},
		"image": {"link", "src"}, "video-thumb": {"video_url", "thumb_src"}, "header": {"web_link", "logo_src"},
		"footer": {"unsubscribe_url", "web_version_url"}, "coupon": {"cta_url"}}
	for _, b := range blocks {
		for _, key := range keys[b.Type] {
			add(toString(b.Props[key]), b.Type)
		}
		if b.Type == "paragraph" {
			for _, m := range hrefRe.FindAllStringSubmatch(toString(b.Props["html"]), -1) {
				add(m[1], "paragraph")
			}
		}
		if b.Type == "footer" {
			for _, social := range asList(b.Props["social_links"]) {
				add(toString(field(social, "url", "")), "footer (social)")
			}
		}
	}
	return links
}

// CheckLinks requests every link (HEAD, then GET on 405; 10s timeout, 5 redirects). URLs with
// {{variables}} are skipped and localhost ones flagged.
func CheckLinks(ctx context.Context, blocks []Block) []LinkResult {
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(_ *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("stopped after 5 redirects")
		}
		return nil
	}}
	request := func(method, u string) (int, error) {
		req, err := http.NewRequestWithContext(ctx, method, u, nil)
		if err != nil {
			return 0, err
		}
		res, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		res.Body.Close()
		return res.StatusCode, nil
	}
	var results []LinkResult
	for _, l := range ExtractLinks(blocks) {
		r := LinkResult{Link: l}
		switch {
		case strings.Contains(l.URL, "{{"):
			r.Status, r.Message = "skipped", "Contains template variable — cannot check."
		case strings.Contains(l.URL, "localhost") || strings.Contains(l.URL, "127.0.0.1"):
			r.Status, r.Message = "warning", "Development URL — will not work in production."
		default:
			code, err := request(http.MethodHead, l.URL)
			if err == nil && code == http.StatusMethodNotAllowed {
				code, err = request(http.MethodGet, l.URL)
			}
			switch {
			case err != nil:
				r.Status, r.Message = "error", "Connection failed: "+str.Limit(err.Error(), 80)
			case code >= 200 && code < 400:
				r.Status, r.Message = "ok", fmt.Sprintf("HTTP %d — Link is working.", code)
			default:
				r.Status, r.Message = "error", fmt.Sprintf("HTTP %d — Link may be broken.", code)
			}
		}
		results = append(results, r)
	}
	return results
}
