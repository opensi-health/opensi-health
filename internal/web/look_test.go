package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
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
	days := somedays(5, map[int]status.Status{0: status.Partial, 2: status.Degraded, 3: status.Degraded})

	if got, want := daysLabel(days, 30), "Last 30 days: 1 day partial outage, 2 days degraded, 25 with no data"; got != want {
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
	for _, c := range catalog.Categories {
		if f := categoryFloor(c); f != "cloud" && f != "model" && f != "app" {
			t.Errorf("%s stands on %q", c, f)
		}
	}
}
