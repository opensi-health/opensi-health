package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// I33: a service's figures never mix two kinds of history. Model calls that
// began within the last day do not cover a 24-hour figure, let alone the
// weeks that the API endpoint checks reach back: until the first call is a
// day old, the figures are the endpoint checks (Reach), not uptime. After
// that the figures follow what most of the strip measured: calls only once
// they ran on at least as many days as the endpoint checks ran alone.
func TestI33CallsYoungerThanADayAreNotUptimeOverTheEndpointsHistory(t *testing.T) {
	for _, tc := range []struct {
		name      string
		callsFor  time.Duration // how long ago the first model call ran
		checksFor time.Duration // how long ago the first endpoint check ran
		reach     bool
	}{
		{"calls began 13 hours ago, checks 60 days ago", 13 * time.Hour, 60 * 24 * time.Hour, true},
		{"calls began 25 hours ago, checks 60 days ago", 25 * time.Hour, 60 * 24 * time.Hour, true},
		{"calls for 20 of the 60 days the checks ran", 20 * 24 * time.Hour, 60 * 24 * time.Hour, true},
		{"calls for 40 of the 60 days the checks ran", 40 * 24 * time.Hour, 60 * 24 * time.Hour, false},
		{"calls began 25 hours ago, checks 2 days ago", 25 * time.Hour, 2 * 24 * time.Hour, false},
		{"a young deployment: both began 2 hours ago", 2 * time.Hour, 2 * time.Hour, false},
		{"no endpoint checks at all", 13 * time.Hour, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			h := f.eng.History()
			small := f.monitor("acme", catalog.ModeInference, "small")
			live := f.monitor("acme", catalog.ModeLiveness, "")

			fill := func(id uint32, span time.Duration) {
				if span == 0 {
					return
				}

				from := f.now.Add(-span)

				// Days and hours as a restart loads them, minutes for the last day.
				for d := from.Truncate(24 * time.Hour); d.Before(f.now); d = d.Add(24 * time.Hour) {
					h.Load(id, Grain1d, Bucket{At: d, N: 1000, OK: 1000})
				}

				for at := from.Truncate(time.Hour); at.Before(f.now); at = at.Add(time.Hour) {
					if f.now.Sub(at) <= 30*24*time.Hour {
						h.Load(id, Grain1h, Bucket{At: at, N: 100, OK: 100})
					}
				}

				for at := from.Truncate(time.Minute); at.Before(f.now); at = at.Add(30 * time.Minute) {
					if f.now.Sub(at) < 24*time.Hour {
						h.AddMinute(id, Bucket{At: at, N: 100, OK: 100, P50: 300, P95: 320})
					}
				}
			}

			fill(small.ID, tc.callsFor)
			fill(live.ID, tc.checksFor)

			v := f.eng.Build(f.now).Service("acme")
			if !v.HasUptime {
				t.Fatal("no figure at all")
			}

			if v.Reach != tc.reach {
				t.Errorf("Reach = %v, want %v: the figures stand on the %s", v.Reach, tc.reach, map[bool]string{true: "endpoint checks", false: "model calls"}[tc.reach])
			}
		})
	}
}

// I33: calls that ran for a while, stopped and began again are counted by
// the days they ran, not by how long ago the first one was. Twenty days of
// calls two months ago and one day now, against sixty days of endpoint
// checks, leave most of the strip to the checks.
func TestI33CallsThatStoppedForWeeksAreCountedByTheDaysTheyRan(t *testing.T) {
	f := newFixture(t)
	h := f.eng.History()
	small := f.monitor("acme", catalog.ModeInference, "small")
	live := f.monitor("acme", catalog.ModeLiveness, "")

	today := f.now.UTC().Truncate(24 * time.Hour)

	for i := 1; i <= 60; i++ {
		d := today.Add(-time.Duration(i) * 24 * time.Hour)
		h.Load(live.ID, Grain1d, Bucket{At: d, N: 10, OK: 10})

		if i >= 40 {
			h.Load(small.ID, Grain1d, Bucket{At: d, N: 10, OK: 10})
		}
	}

	for at := f.now.Add(-30 * time.Hour).Truncate(time.Minute); at.Before(f.now); at = at.Add(30 * time.Minute) {
		if f.now.Sub(at) < 24*time.Hour {
			h.AddMinute(small.ID, Bucket{At: at, N: 1, OK: 1, P50: 300, P95: 320})
			h.AddMinute(live.ID, Bucket{At: at, N: 1, OK: 1})
		}
	}

	h.Load(small.ID, Grain1h, Bucket{At: f.now.Add(-30 * time.Hour).Truncate(time.Hour), N: 1, OK: 1})

	v := f.eng.Build(f.now).Service("acme")
	if !v.Reach {
		t.Error("Reach = false: 21 days of calls were called uptime over 60 days of endpoint checks")
	}
}

// I44: model calls made once a day are a handful of samples, not a day's
// uptime. While endpoint checks run, a service whose every call is sparse
// shows its endpoint figures, named "API endpoint answered"; its model pages
// still show the calls. Calls every few minutes keep the uptime figure.
func TestI44DailyCallsAreNotUptime(t *testing.T) {
	for _, tc := range []struct {
		name  string
		every time.Duration
		live  bool
		reach bool
	}{
		{"a daily call beside endpoint checks", 24 * time.Hour, true, true},
		{"an hourly call beside endpoint checks", time.Hour, true, true},
		{"a call every 5 minutes beside endpoint checks", 5 * time.Minute, true, false},
		{"a daily call with no endpoint checks", 24 * time.Hour, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			h := f.eng.History()
			small := f.monitor("acme", catalog.ModeInference, "small")
			live := f.monitor("acme", catalog.ModeLiveness, "")
			small.Every = tc.every

			for d := f.now.Add(-60 * 24 * time.Hour).Truncate(24 * time.Hour); d.Before(f.now); d = d.Add(24 * time.Hour) {
				h.Load(small.ID, Grain1d, Bucket{At: d, N: 1, OK: 1})

				if tc.live {
					h.Load(live.ID, Grain1d, Bucket{At: d, N: 288, OK: 288})
				}
			}

			// The last day as a restart loads it: hours, and minutes.
			for at := f.now.Add(-24 * time.Hour).Truncate(time.Hour); at.Before(f.now); at = at.Add(time.Hour) {
				// Twelve calls stand in each hour, so that a figure of the
				// calls has enough of them (MinFigureCalls) where it is kept.
				h.Load(small.ID, Grain1h, Bucket{At: at, N: 12, OK: 12})
				h.AddMinute(small.ID, Bucket{At: at, N: 12, OK: 12, P50: 300, P95: 320})

				if tc.live {
					h.Load(live.ID, Grain1h, Bucket{At: at, N: 12, OK: 12})
					h.AddMinute(live.ID, Bucket{At: at, N: 12, OK: 12, P50: 80, P95: 90})
				}
			}

			v := f.eng.Build(f.now).Service("acme")
			if !v.HasUptime {
				t.Fatal("no figure at all")
			}

			if v.Reach != tc.reach {
				t.Errorf("Reach = %v, want %v", v.Reach, tc.reach)
			}
		})
	}
}
