package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// played plays one call every 5 minutes to a service with one model, a step a
// minute, and returns the status after each minute. closer says whether a miss
// is followed by a call a minute, as when the budget has room for it.
func played(f *fixture, answers []probe.Result, closer bool) []status.Status {
	f.t.Helper()

	m := f.monitor("quiet", catalog.ModeInference, "q1")
	until := time.Time{}

	f.eng.o.Every = func(x *catalog.Monitor) time.Duration {
		if x.ID == m.ID && f.now.Before(until) {
			return time.Minute
		}

		return 5 * time.Minute
	}

	var out []status.Status

	last, start := answers[0], f.now

	for i := range len(answers) * 5 {
		f.now = start.Add(time.Duration(i) * time.Minute)

		if i%5 == 0 {
			last = answers[i/5]
		}

		if i%5 == 0 || f.now.Before(until) {
			r := last
			r.MonitorID, r.At, r.Region = m.ID, f.now, "bom"

			// A closer look right after a lone miss is answered.
			if i%5 != 0 && answers[min(i/5+1, len(answers)-1)].Class == probe.OK {
				r.Class, r.TTFT = probe.OK, 300*time.Millisecond
			}

			f.eng.Ingest(r)

			if closer && r.Class != probe.OK {
				until = f.now.Add(30 * time.Minute)
			}
		}

		f.now = f.now.Add(20 * time.Second)
		out = append(out, f.minute().Service("quiet").Status)
	}

	return out
}

func answer(c probe.ErrClass, ttft time.Duration) probe.Result {
	return probe.Result{Class: c, TTFT: ttft, Total: 2 * time.Second}
}

// With a call every 5 minutes one failed or slow call is all a window holds. It
// changes no status and opens no incident; two in a row do, whether or not the
// budget has room for a closer look in between.
func TestI167OneMissedCallIsNeverAProblem(t *testing.T) {
	ok, late := answer(probe.OK, 300*time.Millisecond), answer(probe.OK, 3*time.Second)

	for _, closer := range []bool{true, false} {
		for name, bad := range map[string]probe.Result{
			"timeout": answer(probe.Timeout, 0), "server error": answer(probe.ServerError, 0),
			"no connection": answer(probe.Network, 0), "wrong reply": answer(probe.BadResponse, 0), "slow": late,
		} {
			f := newFixture(t)
			id := f.monitor("quiet", catalog.ModeInference, "q1").ID
			f.eng.SetBaselines(map[uint32]time.Duration{id: 500 * time.Millisecond})

			// One miss, then good calls, then another one much later.
			for i, s := range played(f, []probe.Result{ok, ok, bad, ok, ok, ok, bad, ok, ok}, closer) {
				if s != status.Operational {
					t.Errorf("%s, closer look %v: minute %d shows %s after one miss", name, closer, i, s.Label())
				}
			}

			if len(f.events) != 0 {
				t.Errorf("%s, closer look %v: one miss opened an incident: %+v", name, closer, f.events)
			}

			if f.fired["quiet/"+config.TriggerInference] == 0 {
				t.Errorf("%s: a miss asks for no closer look", name)
			}
		}

		// A real problem: from the second miss on it shows, and it ends up as
		// a major outage.
		f := newFixture(t)
		down := answer(probe.ServerError, 0)
		got := played(f, []probe.Result{ok, ok, down, down, down, down, down}, closer)

		if got[10] != status.Operational {
			t.Errorf("closer look %v: the first miss alone shows %s", closer, got[10].Label())
		}

		if got[15] < status.Partial || got[len(got)-1] != status.Major {
			t.Errorf("closer look %v: %v at the second regular miss, %v at the end", closer, got[15].Label(), got[len(got)-1].Label())
		}

		if len(f.events) == 0 {
			t.Errorf("closer look %v: an outage opened no incident", closer)
		}
	}
}

// Where only one of a service's models is called, its failure is no major
// outage of the service while the API server answers, and its answers are not
// the service's uptime. With a second one called, both are as before.
func TestI167OneModelOfSeveralIsNotTheService(t *testing.T) {
	for _, one := range []bool{true, false} {
		f := newFixture(t)
		small, big := f.monitor("acme", catalog.ModeInference, "small"), f.monitor("acme", catalog.ModeInference, "big")
		live := f.monitor("acme", catalog.ModeLiveness, "")
		h := f.eng.History()

		if one {
			// The dearer model costs more than one call may.
			f.b.Cost.Prices[big.Target] = config.Price{In: 1000, Out: 4000}
			f.b.Cost.Cost.MaxCallUSD = 0.001
		}

		for at := f.now.Add(-24 * time.Hour).Truncate(time.Hour); at.Before(f.now); at = at.Add(time.Hour) {
			for _, m := range []*catalog.Monitor{small, live} {
				h.Load(m.ID, Grain1h, Bucket{At: at, N: 12, OK: 12})
				h.AddMinute(m.ID, Bucket{At: at, N: 12, OK: 12, P50: 300, P95: 320})
			}
		}

		for range 8 {
			f.now = f.now.Add(time.Minute)
			f.eng.Ingest(probe.Result{MonitorID: live.ID, At: f.now, Region: "bom", Class: probe.OK, HTTP: 200})
			f.probe("acme", "small", probe.ServerError, 0)

			if !one {
				f.probe("acme", "big", probe.ServerError, 0)
			}

			f.minute()
		}

		v := f.eng.Snapshot().Service("acme")

		want := status.Major
		if one {
			want = status.Partial
		}

		if v.OneModel != one || v.Status != want || v.Reach != one {
			t.Errorf("one model called %v: OneModel %v, status %s (want %s), figures of the API server %v", one, v.OneModel, v.Status.Label(), want.Label(), v.Reach)
		}
	}
}
