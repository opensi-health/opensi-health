package web

import (
	"bytes"
	"image/color"
	"image/png"
	"io/fs"
	"regexp"
	"strings"
	"testing"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The logo is four bars with one out of line, which is close to the shape of
// an uptime history. So it says nothing about any status: it takes the colour
// of the text beside it, carries no status class and never moves.
func TestTheLogoIsNeverALiveReading(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	links := map[string]string{} // each link home that holds the logo
	brand := regexp.MustCompile(`(?s)<a [^>]*href="(?:/|/app)"[^>]*>\s*<svg class="logo-mark".*?</a>`)

	for name, p := range map[string]*Page{"site": {}, "dashboard": {Section: "overview"}, "sign-in": {Auth: true}} {
		q := w.page("Test", "", "/")
		q.Section, q.Auth, q.D = p.Section, p.Auth, map[string]any{"Code": 404, "Message": "x", "Path": "/"}

		b, err := w.html("error", q)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		found := brand.FindAllString(string(b), -1)
		if want := map[string]int{"site": 2, "dashboard": 2, "sign-in": 1}[name]; len(found) != want {
			t.Errorf("%s: %d links home with the logo, want %d", name, len(found), want)
		}

		links[name] = strings.Join(found, "\n")
	}

	for name, link := range links {
		if !strings.Contains(link, `fill="currentColor"`) || !strings.Contains(link, `aria-hidden="true"`) || !strings.Contains(link, "OpenSI <span") {
			t.Errorf("%s: want the mark in the colour of the text, with the name beside it: %s", name, link)
		}

		for _, live := range []string{"breathe", "animat", "dot-", "bar-", "pill", "bg-accent", "text-sub", "style=", "var("} {
			if strings.Contains(link, live) {
				t.Errorf("%s: the logo holds %q, which moves or colours it", name, live)
			}
		}
	}

	css, err := fs.ReadFile(opensi.WebFS, "web/static/dash.css")
	if err != nil {
		t.Fatal(err)
	}

	for _, rule := range regexp.MustCompile(`[^{}]*\.(?:brand|logo-mark)\b[^{}]*\{[^{}]*\}`).FindAllString(string(css), -1) {
		// Spelt with [o]: Tailwind reads this file for class names too, and the
		// bare word would add a rule to app.css.
		if regexp.MustCompile(`animation|transiti[o]n|fill|--accent|--ok|--deg|--maj`).MatchString(rule) {
			t.Errorf("dash.css moves or colours the logo: %s", strings.TrimSpace(rule))
		}
	}
}

// A page names every picture of the logo that a browser or a phone asks for,
// and each one is there.
func TestTheLogoFiles(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	b, err := w.html("error", func() *Page {
		p := w.page("Test", "", "/")
		p.D = map[string]any{"Code": 404, "Message": "x", "Path": "/"}

		return p
	}())
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{`rel="icon" href="/favicon.ico" sizes="32x32"`, `rel="icon" href="` + "/static/favicon.svg?v=", `rel="apple-touch-icon" href="/static/apple-touch-icon.png?v=`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the head does not hold %s", want)
		}
	}

	if r := do(t, w.favicon, in{}); r.code != 200 || !strings.HasPrefix(r.body, "\x00\x00\x01\x00") {
		t.Errorf("/favicon.ico: %d, %d bytes, want an icon", r.code, len(r.body))
	}

	r := do(t, w.asset, in{path: map[string]string{"path": "apple-touch-icon.png"}})
	if cfg, err := png.DecodeConfig(strings.NewReader(r.body)); err != nil || cfg.Width != 180 || cfg.Height != 180 {
		t.Errorf("apple-touch-icon.png is %dx%d (%v), want 180x180", cfg.Width, cfg.Height, err)
	}
}

// The mark on a share image keeps its one colour whatever the status is, and
// its third bar is the lower one.
func TestTheShareImageDrawsTheLogoInOneColour(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	ink := color.RGBAModel.Convert(hexColor(shareInk))

	for _, st := range []status.Status{status.Operational, status.Major} {
		b, err := w.ShareImage(Share{Name: "OpenAI", State: "label", Status: st, Line: "line"})
		if err != nil {
			t.Fatal(err)
		}

		img, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}

		for i, top := range []int{62, 62, 73, 62} {
			x := shareLeft + 11*i + 4
			for _, y := range []int{top + 1, top + 22} {
				if got := color.RGBAModel.Convert(img.At(x, y)); got != ink {
					t.Errorf("%s: bar %d at %d,%d is %v, want ink", st.Slug(), i+1, x, y, got)
				}
			}

			for _, y := range []int{top - 1, top + 24} {
				if got := color.RGBAModel.Convert(img.At(x, y)); got == ink {
					t.Errorf("%s: bar %d runs past its end at %d,%d", st.Slug(), i+1, x, y)
				}
			}
		}
	}
}
