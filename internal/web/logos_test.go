package web

import (
	"bytes"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/image/webp"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
)

// letters are the services that show two letters on purpose, each with why.
var letters = map[string]string{
	"grok":    "its own site could not be opened from here to take the logo from",
	"tabnine": "its site shows no logo of its own any more, only a 16-pixel icon",
}

// otherLogos are the files that belong to no service: apps and chat tools.
var otherLogos = []string{"discord", "goose", "kiro", "opencode", "slack", "vscode"}

const logoSide, logoMost = 128, 6 << 10

func TestEveryServiceHasACleanLogoOrIsMeantToShowLetters(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	known := slices.Clone(otherLogos)

	for _, s := range w.Config.Get().Catalog.Services {
		known = append(known, s.Slug)

		switch why, asLetters := letters[s.Slug]; {
		case asLetters && w.logo(s.Slug) != "":
			t.Errorf("%s has a logo and is on the list of those without (%s)", s.Slug, why)
		case !asLetters && w.logo(s.Slug) == "":
			t.Errorf("%s has no logo: add web/static/logos/%s.webp, or say in letters why it has none", s.Slug, s.Slug)
		}
	}

	for slug := range letters {
		if !slices.Contains(known, slug) {
			t.Errorf("letters names %s, which is not in the catalog", slug)
		}
	}

	files, err := fs.ReadDir(opensi.WebFS, "web/static/logos")
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range files {
		name := strings.TrimSuffix(f.Name(), ".webp")
		if path.Ext(f.Name()) != ".webp" || !slices.Contains(known, name) {
			t.Errorf("%s belongs to nothing on the site", f.Name())

			continue
		}

		b, err := fs.ReadFile(opensi.WebFS, "web/static/logos/"+f.Name())
		if err != nil {
			t.Fatal(err)
		}

		img, err := webp.Decode(bytes.NewReader(b))
		if err != nil {
			t.Errorf("%s is not a WebP picture: %v", f.Name(), err)

			continue
		}

		if at := img.Bounds(); at.Dx() != logoSide || at.Dy() != logoSide || len(b) > logoMost {
			t.Errorf("%s is %d by %d and %d bytes, want %d by %d and at most %d", f.Name(), at.Dx(), at.Dy(), len(b), logoSide, logoSide, logoMost)
		}

		// One flat colour is a picture that failed on its way here.
		r, g, bl, _ := img.At(0, 0).RGBA()
		flat := true

		for y := 0; y < logoSide && flat; y += 2 {
			for x := 0; x < logoSide && flat; x += 2 {
				r2, g2, b2, a2 := img.At(x, y).RGBA()
				flat = r == r2 && g == g2 && bl == b2

				if a2 != 0xffff {
					t.Fatalf("%s is see-through at %d,%d: a logo stands on white in both themes", f.Name(), x, y)
				}
			}
		}

		if flat {
			t.Errorf("%s is one flat colour", f.Name())
		}
	}
}

func directoryOf(t *testing.T, w *Web) string {
	t.Helper()

	return do(t, w.tools, in{path: map[string]string{"category": string(catalog.CatLLM)}}).body
}

func mcpGuideOf(t *testing.T, w *Web) string {
	t.Helper()

	return howtoPage(t, w, testCaps, "/guides/mcp")
}

// logosOff is the site with those logos switched off.
func logosOff(t *testing.T, names string) (*Web, *[]string) {
	t.Helper()

	w, _ := site(t)
	said := &[]string{}
	d := w.Deps
	d.LogosOff, d.Logf = names, func(format string, args ...any) { *said = append(*said, format) }

	off, err := New(d)
	if err != nil {
		t.Fatal(err)
	}

	return off, said
}

func TestALogoCanBeSwitchedOff(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	img := regexp.MustCompile(`<img class="mark logo[^>]*src="/static/logos/openai\.webp\?v=[0-9a-f]+"[^>]*>`)

	on := directoryOf(t, w)
	if n := len(img.FindAllString(on, -1)); n == 0 {
		t.Fatal("the services page does not show OpenAI's logo")
	}

	for _, tag := range img.FindAllString(on, -1) {
		if !strings.Contains(tag, `loading="lazy"`) || !strings.Contains(tag, `alt=""`) || !strings.Contains(tag, `width="36" height="36"`) {
			t.Errorf("want a logo that loads when it is near, says nothing twice and keeps its place: %s", tag)
		}
	}

	off, said := logosOff(t, " ChatGPT, tabnine,")
	page := directoryOf(t, off)

	if img.MatchString(page) || strings.Contains(page, "logos/openai.webp") {
		t.Error("the services page still shows a logo that is off")
	}

	if !regexp.MustCompile(`<span class="mark [^"]*" aria-hidden="true">OA</span>`).MatchString(page) {
		t.Error("OpenAI does not show its two letters")
	}

	if !strings.Contains(page, "logos/anthropic.webp") {
		t.Error("switching one logo off took another down")
	}

	if !off.hiddenLogo("logos/openai.webp") || off.hiddenLogo("logos/anthropic.webp") || off.hiddenLogo("look.css") {
		t.Error("the picture that is off, and only that one, is not served")
	}

	if len(*said) != 1 {
		t.Errorf("tabnine has no logo to switch off, and the log says it %d times", len(*said))
	}

	if none, _ := logosOff(t, "all"); strings.Contains(directoryOf(t, none)+mcpGuideOf(t, none), "/static/logos/") {
		t.Error("a page shows a logo while all are off")
	}
}

// The guide's buttons show the app's own logo, the same file as the service's.
func TestTheInstallButtonsShowTheAppsLogos(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, in := range installs("https://opensi.health/mcp", false) {
		if w.logo(in.App) == "" {
			t.Errorf("%s has no logo", in.App)
		}
	}

	if n := strings.Count(mcpGuideOf(t, w), `<img class="mark logo`); n < 4 {
		t.Errorf("the guide shows %d logos, want one on each of the four buttons", n)
	}
}

// The first screen must stay quick: what the home page may load in logos,
// all of them scrolled into view, is about 60 KB.
func TestTheHomePageStaysLight(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	seen, sum := map[string]bool{}, 0

	for _, m := range regexp.MustCompile(`/static/(logos/[a-z0-9-]+\.webp)`).FindAllStringSubmatch(do(t, w.home, in{}).body, -1) {
		if seen[m[1]] {
			continue
		}

		seen[m[1]] = true

		b, err := fs.ReadFile(w.static, m[1])
		if err != nil {
			t.Fatal(err)
		}

		sum += len(b)
	}

	t.Logf("%d logos, %d bytes", len(seen), sum)

	if len(seen) == 0 || sum > 60<<10 {
		t.Errorf("the home page shows %d logos of %d bytes in all, want some and at most 60 KB", len(seen), sum)
	}
}

// lightOf is what the picture of the home page has on a service.
func lightOf(t *testing.T, w *Web, slug string) cityLight {
	t.Helper()

	for _, l := range w.cityOf(w.Engine.Snapshot().Public(), time.Now()) {
		if l[0] == slug {
			return l
		}
	}

	t.Fatalf("%s has no building", slug)

	return cityLight{}
}

// The best-known services have a sign on their tower. All of them are one
// picture, and their names are in words for whoever can't see it.
func TestTheCityHasSigns(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	home := do(t, w.home, in{}).body

	mustHave(t, "/", home, `data-signs="/static/`+signsFile+`?v=`, "Their logos stand over Anthropic, OpenAI")

	for i, slug := range signs {
		if got := lightOf(t, w, slug)[6]; got != i+2 {
			t.Errorf("%s has %v for its sign, want %d", slug, got, i+2)
		}
	}

	if got := lightOf(t, w, "groq")[6]; got != 1 {
		t.Errorf("groq has a logo and no sign, and is %v, want 1", got)
	}

	b, err := fs.ReadFile(w.static, signsFile)
	if err != nil {
		t.Fatal(err)
	}

	if len(b) > 24<<10 {
		t.Errorf("the picture of signs is %d bytes, want at most 24 KB", len(b))
	}
}

// With one logo of the signs switched off its tower is a plain one, and the
// picture that holds it is neither named nor served.
func TestASignCanBeSwitchedOff(t *testing.T) {
	t.Parallel()

	off, _ := logosOff(t, "claude")
	home := do(t, off.home, in{}).body

	mustLack(t, "/ without Anthropic's logo", home, signsFile, "logos/anthropic.webp", "stand over Anthropic")
	mustHave(t, "/ without Anthropic's logo", home, "Their logos stand over OpenAI")

	if got := lightOf(t, off, "anthropic")[6]; got != 0 {
		t.Errorf("Anthropic's building has %v, want 0", got)
	}

	if got := lightOf(t, off, "openai")[6]; got != 3 {
		t.Errorf("OpenAI's building has %v, want its sign, 3", got)
	}

	if !off.hiddenLogo(signsFile) {
		t.Error("the picture of signs is served with a logo in it that is off")
	}

	if on, _ := site(t); on.hiddenLogo(signsFile) {
		t.Error("the picture of signs is not served")
	}
}
