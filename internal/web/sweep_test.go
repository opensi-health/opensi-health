package web

import (
	"html"
	"regexp"
	"strings"
	"testing"
)

// One pass over every page the sitemap lists, plus the pages it leaves out,
// for the faults a reader sees and no other test names: a word the product
// does not use, a duration printed by Go, a template left unrendered, stray
// spacing, a provider's name in lower case, and the basics a screen reader
// needs.

var (
	inlineRe    = regexp.MustCompile(`(?i)</?(span|a|strong|em|b|i|code|small|sup|sub|time|abbr)\b[^>]*>`)
	tagRe       = regexp.MustCompile(`<[^>]*>`)
	hiddenRe    = regexp.MustCompile(`(?s)<(script|style|head|svg|datalist)\b.*?</(script|style|head|svg|datalist)>`)
	headRe      = regexp.MustCompile(`(?s)<h([1-6])\b[^>]*>(.*?)</h[1-6]>`)
	roleImgRe   = regexp.MustCompile(`<[a-z]+\b[^>]*\brole="img"[^>]*>`)
	imgRe       = regexp.MustCompile(`<img\b[^>]*>`)
	hereRe      = regexp.MustCompile(`(?is)<a\b[^>]*>\s*(click here|here|this link|link)\s*</a>`)
	doubledRe   = regexp.MustCompile(`>[^<]*[^\s<] {2,}[^\s<][^<]*<`)
	spaceStopRe = regexp.MustCompile(`\S [.,;:!?](\s|$)`)
)

// prose is the text a reader sees, block by block: an inline tag joins its
// neighbours as it does on the page, a block tag ends the line.
func prose(body string) []string {
	body = hiddenRe.ReplaceAllString(body, "\n")
	body = inlineRe.ReplaceAllString(body, "")
	body = tagRe.ReplaceAllString(body, "\n")

	var out []string

	for _, line := range strings.Split(html.UnescapeString(body), "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			out = append(out, line)
		}
	}

	return out
}

func TestEveryPageReadsCleanly(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	all := pages(t, w, "")

	// The words that stay: the setting's own name, on the operators' page,
	// and the timeline line the owner keeps.
	allowed := strings.NewReplacer("calm_after", "", "calm minutes", "")

	var names []*regexp.Regexp

	// The names of the services themselves (a monitor's name, such as
	// "Official status page", is ours and is an ordinary phrase).
	proper := []string{"OpenSI"}
	for _, s := range w.Config.Get().Catalog.Services {
		proper = append(proper, s.Name, s.ShortName())
	}

	for _, n := range proper {
		if lower := strings.ToLower(n); lower != n && len(n) > 3 {
			names = append(names, regexp.MustCompile(`(^|[^\w/.@-])`+regexp.QuoteMeta(lower)+`($|[^\w/.-])`))
		}
	}

	if len(names) < 20 {
		t.Fatalf("only %d names to check", len(names))
	}

	checked := 0

	for path, body := range all {
		// A redirect (the admin page for a visitor who is not signed in)
		// has no page to read.
		if !strings.Contains(body, "</html>") {
			continue
		}

		checked++

		if strings.Contains(body, "{{") || strings.Contains(body, "<no value>") || strings.Contains(body, "%!") {
			t.Errorf("%s shows an unrendered template or a bad format verb", path)
		}

		lines := prose(body)
		text := strings.Join(lines, "\n")

		if strings.Contains(strings.ToLower(allowed.Replace(text)), "calm") {
			t.Errorf("%s says “calm” in the product's voice", path)
		}

		if m := goDuration.FindString(text); m != "" {
			t.Errorf("%s shows a Go duration: %q", path, m)
		}

		for _, line := range lines {
			if m := spaceStopRe.FindString(line); m != "" && !strings.Contains(line, " · ") && !strings.Contains(line, "…") {
				t.Errorf("%s: a space before punctuation in %q", path, line)
			}
		}

		if m := doubledRe.FindString(hiddenRe.ReplaceAllString(body, "")); m != "" {
			t.Errorf("%s: doubled spaces in %q", path, m)
		}

		// A provider's name, or ours, in lower case where a reader meets it:
		// the title, the description and the headings.
		fields := []string{meta(body, `<title>([^<]*)</title>`), meta(body, `<meta name="description" content="([^"]*)">`)}

		h1 := 0

		for _, h := range headRe.FindAllStringSubmatch(hiddenRe.ReplaceAllString(body, ""), -1) {
			inner := strings.TrimSpace(html.UnescapeString(tagRe.ReplaceAllString(h[2], "")))
			if inner == "" {
				t.Errorf("%s has an empty h%s", path, h[1])
			}

			if h[1] == "1" {
				h1++
			}

			fields = append(fields, inner)
		}

		for _, f := range fields {
			for _, re := range names {
				if m := re.FindString(f); m != "" {
					t.Errorf("%s writes a name in lower case: %q in %q", path, strings.TrimSpace(m), f)
				}
			}
		}

		// The embed widget is a fragment for another site's page.
		if bare := strings.HasPrefix(path, "/embed/"); h1 != 1 && !bare {
			t.Errorf("%s has %d h1 elements, want one", path, h1)
		}

		if m := hereRe.FindString(body); m != "" {
			t.Errorf("%s has a link that says only %q", path, visible(m))
		}

		for _, tag := range roleImgRe.FindAllString(body, -1) {
			if a := attrs(tag); strings.TrimSpace(a["aria-label"]) == "" {
				t.Errorf("%s has an image with no name: %.120s", path, tag)
			}
		}

		for _, tag := range imgRe.FindAllString(body, -1) {
			if _, ok := attrs(tag)["alt"]; !ok {
				t.Errorf("%s has an <img> with no alt: %.120s", path, tag)
			}
		}
	}

	if checked < 60 {
		t.Fatalf("only %d pages were swept", checked)
	}
}
