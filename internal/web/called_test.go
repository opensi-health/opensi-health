package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A page must not claim the profile's schedule for calls that do not run: an
// instance that calls one small model once a day says so.
func TestThePagesStateTheIntervalsThatRun(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	b := w.Config.Get()

	model := func(tier string, every time.Duration, st status.Status) *engine.Model {
		return &engine.Model{Monitor: &catalog.Monitor{Tier: tier, Every: every}, Status: st}
	}

	for _, tc := range []struct {
		name         string
		models       []*engine.Model
		line         string
		want, absent []string
	}{
		{
			"one small model a day; the flagship gives no result",
			[]*engine.Model{model("cheap", 24*time.Hour, status.Operational), model(catalog.TierFlagship, 15*time.Minute, status.NoData)},
			"every 24 h",
			[]string{"a small model every 24 h, official status pages"},
			[]string{"a flagship model", "until 30 min pass without a new trigger"},
		},
		{
			"both tiers", []*engine.Model{model("cheap", 5*time.Minute, status.Operational), model(catalog.TierFlagship, 15*time.Minute, status.Operational)},
			"every 5 to 15 min",
			[]string{"a small model every 5 min, a flagship model every 15 min", "until 30 min pass without a new trigger"}, nil,
		},
		{"nothing called: the plan", nil, "every 5 to 15 min", []string{"a small model every 5 min, a flagship model every 15 min"}, nil},
	} {
		p := asCalled(&engine.Snapshot{Services: []*engine.Service{{Models: tc.models}}}, b.Cost.Active())

		if got := callsEvery(p); got != tc.line {
			t.Errorf("%s: calls run %q, want %q", tc.name, got, tc.line)
		}

		pg := w.page("t", "d", "/methodology")
		pg.D = map[string]any{"Profile": p, "Heading": "h", "Lead": "l", "F": w.facts(b, pg.S), "Calls": 1}

		body, err := w.html("methodology", pg)
		if err != nil {
			t.Fatal(err)
		}

		text := squeeze(string(body))
		for _, s := range append(tc.want, "no call starts that could take the day past its budget") {
			if !strings.Contains(text, s) {
				t.Errorf("%s: the methodology does not say %q", tc.name, s)
			}
		}

		for _, s := range tc.absent {
			if strings.Contains(text, s) {
				t.Errorf("%s: the methodology says %q", tc.name, s)
			}
		}
	}
}

func TestASmallAmountIsNotShownAsZero(t *testing.T) {
	t.Parallel()

	for f, want := range map[float64]string{0: "$0", 0.00004: "$0.00004", 0.0000001: "under $0.000001", 0.42: "$0.42", 0.1234: "$0.1234", 12: "$12.00"} {
		if got := usd(f); got != want {
			t.Errorf("usd(%v) = %q, want %q", f, got, want)
		}
	}
}
