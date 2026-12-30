package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The design tokens are web/tailwind.config.js: one palette, one type scale,
// one set of radii and spacing steps. These tests keep pages on them, so a
// page cannot drift into sizes and colours of its own. A size or colour a
// page needs is added to the config (and to the components in
// web/input.css or web/static/dash.css), never written into a template.

var (
	// A Tailwind value written in brackets: text-[15px], rounded-[20px].
	oneOff = regexp.MustCompile(`[a-z]-\[[^\]\s"]+\]`)
	hexRGB = regexp.MustCompile(`#[0-9A-Fa-f]{6}\b`)
	styleA = regexp.MustCompile(`style="([^"]*)"`)
	// A data-driven style: a bar or meter whose size is a figure.
	dataStyle = regexp.MustCompile(`^\s*(width|height):\s*\{\{[^}]+\}\}%\s*$`)
)

func readGlob(t *testing.T, pattern string) map[string]string {
	t.Helper()

	files, err := filepath.Glob(pattern)
	if err != nil || len(files) == 0 {
		t.Fatalf("no files for %s: %v", pattern, err)
	}

	out := map[string]string{}

	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}

		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}

		out[f] = string(b)
	}

	return out
}

// palette is every colour in the config.
func palette(t *testing.T) map[string]bool {
	t.Helper()

	b, err := os.ReadFile("../../web/tailwind.config.js")
	if err != nil {
		t.Fatal(err)
	}

	out := map[string]bool{}
	for _, h := range hexRGB.FindAllString(string(b), -1) {
		out[strings.ToUpper(h)] = true
	}

	return out
}

// lookPalette is every colour of the new look: the tokens at the top of
// look.css.
func lookPalette(t *testing.T) map[string]bool {
	t.Helper()

	b, err := os.ReadFile("../../web/static/look.css")
	if err != nil {
		t.Fatal(err)
	}

	out := map[string]bool{}

	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}

		for _, h := range hexRGB.FindAllString(line, -1) {
			out[strings.ToUpper(h)] = true
		}
	}

	if len(out) < 60 {
		t.Fatalf("look.css names %d colours in its tokens; the test reads the wrong lines", len(out))
	}

	return out
}

func lineOf(s string, at int) int { return strings.Count(s[:at], "\n") + 1 }

func TestPagesUseTheTokens(t *testing.T) {
	t.Parallel()

	sources := readGlob(t, "../../web/templates/*.html")
	for f, s := range readGlob(t, "*.go") {
		sources[f] = s
	}

	for f, s := range readGlob(t, "../account/*.go") {
		sources[f] = s
	}

	for f, s := range readGlob(t, "../../web/static/*.js") {
		if !strings.HasSuffix(f, ".min.js") {
			sources[f] = s
		}
	}

	for f, s := range sources {
		for _, at := range oneOff.FindAllStringIndex(s, -1) {
			t.Errorf("%s:%d: %q is a one-off value: use a token from web/tailwind.config.js", f, lineOf(s, at[0]), s[at[0]:at[1]])
		}
	}
}

func TestTemplatesHaveNoStylesOfTheirOwn(t *testing.T) {
	t.Parallel()

	pal, look := palette(t), lookPalette(t)

	for f, s := range readGlob(t, "../../web/templates/*.html") {
		for _, m := range styleA.FindAllStringSubmatchIndex(s, -1) {
			if v := s[m[2]:m[3]]; !dataStyle.MatchString(v) {
				t.Errorf("%s:%d: style=%q: use a class from web/input.css or web/static/dash.css", f, lineOf(s, m[0]), v)
			}
		}

		// An SVG stroke or fill may name a colour, but only one of the
		// palette's.
		for _, at := range hexRGB.FindAllStringIndex(s, -1) {
			if h := strings.ToUpper(s[at[0]:at[1]]); !pal[h] && !look[h] {
				t.Errorf("%s:%d: %s is not in the palette", f, lineOf(s, at[0]), h)
			}
		}
	}
}

// The signed-in app has its own stylesheet; its light theme takes every
// colour from the same palette or from the tokens of look.css, and its rules name colours only through
// its custom properties.
func TestTheAppStylesheetUsesThePalette(t *testing.T) {
	t.Parallel()

	pal, look := palette(t), lookPalette(t)

	b, err := os.ReadFile("../../web/static/dash.css")
	if err != nil {
		t.Fatal(err)
	}

	css := string(b)

	start := strings.Index(css, ".app {")
	if start < 0 {
		t.Fatal("dash.css has no .app token block")
	}

	block := css[start : start+strings.Index(css[start:], "}")]
	if n := len(hexRGB.FindAllString(block, -1)); n < 20 {
		t.Fatalf("the token block names %d colours; the test reads the wrong block", n)
	}

	for _, h := range hexRGB.FindAllString(block, -1) {
		if h = strings.ToUpper(h); !pal[h] && !look[h] {
			t.Errorf("dash.css light theme: %s is in neither web/tailwind.config.js nor the tokens of look.css", h)
		}
	}

	// The dark theme is the one other colour set, and stays in its block.
	light := css
	if dark := strings.Index(css, "@media (prefers-color-scheme: dark)"); dark > 0 {
		light = css[:dark]
	}

	decl := regexp.MustCompile(`^\s*--[a-z0-9-]+:|;\s*--[a-z0-9-]+:`)
	for i, line := range strings.Split(light, "\n") {
		if hexRGB.MatchString(line) && !decl.MatchString(line) {
			t.Errorf("dash.css:%d: a colour outside a custom property: %s", i+1, strings.TrimSpace(line))
		}
	}
}

// Every class a template names is one a stylesheet defines: a token the
// Tailwind build did not make (h-30 when the scale has no 30) styles
// nothing, and the page breaks with no error anywhere.
func TestEveryClassATemplateNamesExists(t *testing.T) {
	t.Parallel()

	var css strings.Builder

	for _, f := range []string{"../../web/static/app.css", "../../web/static/dash.css", "../../web/static/look.css", "../../web/static/outage3d.css", "../../web/static/problem-days.css", "../../web/static/down-or-me.css", "../../web/static/guide.css", "../../web/static/ask.css"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}

		css.Write(b)
	}

	defined := map[string]bool{}
	for _, m := range regexp.MustCompile(`\.((?:\\.|[A-Za-z0-9_-])+)`).FindAllStringSubmatch(css.String(), -1) {
		defined[strings.ReplaceAll(m[1], `\`, "")] = true
	}

	// Hooks for scripts and tests, and prefixes a template completes at
	// run time (pill-{{.Slug}}).
	hooks := map[string]bool{
		"bar-": true, "board-": true, "dot-": true, "pd-": true, "pill-": true, "text-st-": true,
		// What PostHog leaves alone.
		"ph-no-capture": true,
		"first":         true, "hero-answer": true, "onlist": true, "tell-mail": true, "tell-code": true,
	}

	expr := regexp.MustCompile(`\{\{.*?\}\}`)
	classes := regexp.MustCompile(`class="([^"]*)"`)

	for f, s := range readGlob(t, "../../web/templates/*.html") {
		for _, m := range classes.FindAllStringSubmatch(expr.ReplaceAllString(s, " "), -1) {
			for _, c := range strings.Fields(m[1]) {
				if !defined[c] && !hooks[c] {
					t.Errorf("%s: class %q is defined by no stylesheet", f, c)
				}
			}
		}
	}
}
