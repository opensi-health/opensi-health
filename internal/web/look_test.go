package web

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"

	"gofr.dev/pkg/gofr"
)

// somedays is n days up to 22 Dec 2026, all operational but the ones given.
func somedays(n int, bad map[int]status.Status) []engine.Day {
	last := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	out := make([]engine.Day, n)

	for i := range out {
		d := last.AddDate(0, 0, i-n+1)
		out[i] = engine.Day{Date: d, Status: status.Operational, Tip: d.Format("2 Jan") + " · Operational"}

		if s, ok := bad[i]; ok {
			out[i].Status = s
		}
	}

	return out
}

func TestAStripHasExactlyItsDays(t *testing.T) {
	t.Parallel()

	for _, have := range []int{0, 1, 5, 30, 90} {
		for _, want := range []int{1, 30, 90} {
			got := padDays(somedays(have, nil), want)
			if len(got) != want {
				t.Fatalf("%d days in a strip of %d gave %d bars", have, want, len(got))
			}

			for i, d := range got {
				watched := i >= want-have
				if !watched && (d.Status != status.NoData || !strings.Contains(strings.ToLower(d.Tip), notWatched)) {
					t.Errorf("day %d of %d, before the first reading, is %s and says %q", i, want, d.Status, d.Tip)
				}

				if watched && d.Status == status.NoData {
					t.Errorf("day %d of %d was watched and has no status", i, want)
				}
			}
		}
	}

	if got := padDays(somedays(5, nil), 30)[0]; got.Tip != "23 Nov · not watched yet" {
		t.Errorf("the first bar says %q", got.Tip)
	}
}

func TestAStripSaysInWordsWhatItsColoursSay(t *testing.T) {
	t.Parallel()

	days := somedays(5, map[int]status.Status{0: status.Partial, 2: status.Degraded, 3: status.Degraded})

	if got, want := daysLabel(days, 30), "Last 30 days: 1 day with a partial outage at worst, 2 days degraded, 25 with no data"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	if got, want := daysLabel(somedays(30, nil), 30), "Last 30 days: no problem recorded"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	svg := string(stripSVG(days, 30))
	for k, n := range map[string]int{"none": 25, "ok": 2, "deg": 2, "part": 1} {
		_, path, ok := strings.Cut(svg, `<path class="`+k+`" d="`)
		if !ok {
			t.Errorf("the drawing has no %s bars", k)

			continue
		}

		path, _, _ = strings.Cut(path, `"`)
		if got := strings.Count(path, "M"); got != n {
			t.Errorf("%d %s bars, want %d", got, k, n)
		}
	}

	if strings.Contains(svg, `class="maj"`) {
		t.Error("the drawing has a bar for a status no day had")
	}
}

// A status is a shape, a colour and a word: each has a shape of its own.
func TestEveryStatusHasAShapeOfItsOwn(t *testing.T) {
	t.Parallel()

	seen := map[string]string{}

	for _, s := range []status.Status{status.NoData, status.Operational, status.Degraded, status.Partial, status.Major} {
		k := statusKey(s)

		svg := string(glyph(s))
		if glyphs[k] == "" || !strings.Contains(svg, glyphs[k]) || !strings.Contains(svg, `aria-hidden="true"`) {
			t.Errorf("%s draws %q", s, svg)
		}

		if o := seen[glyphs[k]]; o != "" {
			t.Errorf("%s and %s have one shape", o, k)
		}

		seen[glyphs[k]] = k
	}
}

func TestAMarkStandsOnItsFloor(t *testing.T) {
	t.Parallel()

	for _, c := range catalog.Categories {
		if f := categoryFloor(c); f != "cloud" && f != "model" && f != "app" {
			t.Errorf("%s stands on %q", c, f)
		}
	}
}

var stylesheetRe = regexp.MustCompile(`<link rel="stylesheet" href="/static/([a-z0-9]+\.css)`)

// A page has the stylesheet of the new look or the one before it, never both:
// they share class names.
func TestAPageHasOneOfTheTwoStylesheets(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	seen := map[string]int{}

	for _, cookie := range []string{"", cookieAda} {
		for path, body := range pages(t, w, cookie) {
			if !strings.Contains(body, "</html>") {
				continue
			}

			n := 0

			for _, m := range stylesheetRe.FindAllStringSubmatch(body, -1) {
				if m[1] == "look.css" || m[1] == "app.css" {
					n++
					seen[m[1]]++
				}
			}

			if n != 1 {
				t.Errorf("%s has %d of the two stylesheets, want 1", path, n)
			}
		}
	}

	if seen["look.css"] < 100 {
		t.Fatalf("pages by stylesheet: %v; the test needs more", seen)
	}

	visitors(w)

	// The signed-in shell stands on app.css and dash.css, and the sign-in
	// page on look.css alone.
	for name, want := range map[string]string{"app_dashboard": "app.css dash.css", "app_signin": "look.css"} {
		var got []string

		page := do(t, func(ctx *gofr.Context) (any, error) { return w.Page(ctx, name, map[string]any{"Title": "x"}) }, in{header: map[string]string{"Cookie": cookieAda}})
		for _, m := range stylesheetRe.FindAllStringSubmatch(page.body, -1) {
			got = append(got, m[1])
		}

		if strings.Join(got, " ") != want {
			t.Errorf("%s loads %q, want %q", name, got, want)
		}
	}
}

// A service nobody gives a status of has no building beside the sign-in, and its row
// draws no day.
func TestAServiceWithNoReadingShowsNone(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	signin := do(t, func(ctx *gofr.Context) (any, error) {
		return w.Page(ctx, "app_signin", map[string]any{"Title": "Sign in"})
	}, in{}).body

	_, city, _ := strings.Cut(signin, `<script type="application/json" id="city-data">`)
	city, _, _ = strings.Cut(city, "</script>")

	var lights []cityLight
	if err := json.Unmarshal([]byte(city), &lights); err != nil || len(lights) != len(listed(s.AI())) || len(lights) < 10 {
		t.Errorf("the city beside the sign-in has %d buildings for %d services with a status (%v)", len(lights), len(listed(s.AI())), err)
	}

	body := do(t, w.tools, in{}).body
	soon := section(body, `id="no-sources"`)

	n := 0

	for _, v := range s.Services {
		if !noSource(v) {
			continue
		}

		n++

		if !strings.Contains(soon, `href="/status/`+v.Def.Slug+`"`) || strings.Contains(section(body, `id="live"`), `href="/status/`+v.Def.Slug+`"`) {
			t.Errorf("%s has no source and is not among the lines for one alone", v.Def.Slug)
		}

		if page := do(t, w.status, in{path: map[string]string{"slug": v.Def.Slug}}).body; strings.Contains(page, `class="strip`) {
			t.Errorf("/status/%s draws days of a service with no source", v.Def.Slug)
		}
	}

	if n == 0 || strings.Contains(soon, `class="strip`) {
		t.Errorf("%d services with no source, or a strip among them: %s", n, soon)
	}
}

// The public pages draw the kit's icons, and a name the kit lacks draws
// nothing rather than a broken box. The signed-in app keeps its own set.
func TestThePublicPagesDrawTheKitsIcons(t *testing.T) {
	for name, path := range kitIcons {
		got := string(kitIcon(name))
		if !strings.HasPrefix(got, `<svg class="i" viewBox="0 0 24 24" aria-hidden="true">`) || !strings.Contains(got, path) {
			t.Errorf("kicon %q: %s", name, got)
		}
	}

	if got := kitIcon("no-such-icon"); got != "" {
		t.Errorf("an unknown name drew %q", got)
	}

	if kitIcons["chevron"] == icons["chevron"] {
		t.Error("the signed-in app's chevron is the kit's: the app's own set was replaced")
	}
}
