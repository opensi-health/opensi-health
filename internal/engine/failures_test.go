package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

func TestFailedChecksAreListedWithWhatAndWhen(t *testing.T) {
	f := newFixture(t)
	start := f.now

	// A real failure on acme's own API.
	f.probe("acme", "small", probe.ServerError, 0)

	// Through the gateway: listed under the gateway and under the provider.
	f.now = f.now.Add(time.Minute)
	f.probe("gate", "beta/b1", probe.Timeout, 0)

	// Not the service failing: our key, a refused request, a status-page fetch.
	f.now = f.now.Add(time.Minute)
	f.probe("acme", "big", probe.AuthError, 0)
	f.probe("acme", "big", probe.Inconclusive, 0)
	f.eng.Ingest(probe.Result{MonitorID: f.monitor("acme", catalog.ModeOfficial, "").ID, At: f.now, Class: probe.Timeout})

	f.now = f.now.Add(time.Minute)
	s := f.eng.Build(f.now)

	acme := s.Service("acme").Failures
	if len(acme) != 1 || acme[0].Check != "Small" || acme[0].Class != probe.ServerError || !acme[0].At.Equal(start) || acme[0].Via != "" {
		t.Errorf("acme failures = %+v, want the one server error on Small", acme)
	}

	gate, beta := s.Service("gate").Failures, s.Service("beta").Failures
	if len(gate) != 1 || gate[0].Via != "" || gate[0].Class != probe.Timeout {
		t.Errorf("gate failures = %+v, want its own timeout", gate)
	}

	if len(beta) != 1 || beta[0].Via != "Gate" || beta[0].Check != gate[0].Check {
		t.Errorf("beta failures = %+v, want the same call marked via Gate", beta)
	}

	// Older than a day: gone.
	if late := f.eng.Build(f.now.Add(25 * time.Hour)); len(late.Service("acme").Failures) != 0 {
		t.Errorf("a failure is still listed after 25 hours: %+v", late.Service("acme").Failures)
	}
}

func TestOurOwnOutageIsNotListedAsAFailedCheck(t *testing.T) {
	f := newFixture(t)

	// Four unrelated services time out together and nothing answers.
	for i, slug := range []string{"acme", "quiet", "gate"} {
		m := f.b.Catalog.Service(slug).Monitors[0]
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now.Add(time.Duration(i) * time.Second), Class: probe.Timeout, Total: 30 * time.Second})
	}

	app := f.monitor("app", catalog.ModeOfficial, "")
	f.eng.Ingest(probe.Result{MonitorID: app.ID, At: f.now.Add(3 * time.Second), Class: probe.Timeout, Total: 30 * time.Second})

	s := f.eng.Build(f.now.Add(time.Minute))

	for _, slug := range []string{"acme", "quiet", "gate"} {
		if got := s.Service(slug).Failures; len(got) != 0 {
			t.Errorf("%s lists %d failed checks from our own outage", slug, len(got))
		}
	}
}

func TestFailedChecksSurviveARestart(t *testing.T) {
	f := newFixture(t)
	m := f.monitor("acme", catalog.ModeInference, "small")
	at := f.now.Add(-3 * time.Hour)

	f.eng.LoadDay([]probe.Result{
		{MonitorID: m.ID, At: at, Class: probe.OK, HTTP: 200, Total: time.Second},
		{MonitorID: m.ID, At: at.Add(5 * time.Minute), Class: probe.ServerError, HTTP: 503, Total: time.Second},
	})

	got := f.eng.Build(f.now).Service("acme").Failures
	if len(got) != 1 || got[0].HTTP != 503 || !got[0].At.Equal(at.Add(5*time.Minute)) {
		t.Errorf("after reload: %+v, want the 503 from three hours ago", got)
	}
}

// Pages are built while the day is still being read. No failure of it may be
// judged before the answers around it are there: judged on the failures alone,
// these would all be taken for our own outage, for good.
func TestTheDaysResultsAreJudgedTogether(t *testing.T) {
	f := newFixture(t)
	at := f.now.Add(-3 * time.Hour)
	call := func(slug, target string) uint32 { return f.monitor(slug, catalog.ModeInference, target).ID }
	failing := []struct{ slug, target string }{{"acme", "small"}, {"quiet", "q1"}, {"gate", "acme/small"}, {"beta", "b1"}}

	day := f.eng.StartDay()

	for i, c := range failing {
		day.Add(probe.Result{MonitorID: call(c.slug, c.target), At: at.Add(time.Duration(i) * time.Second), Class: probe.Timeout, Total: 30 * time.Second})
	}

	f.eng.Build(f.now)

	// Many answers came in the same half minute: we were not cut off.
	for range 20 {
		day.Add(probe.Result{MonitorID: call("acme", "big"), At: at.Add(5 * time.Second), Class: probe.OK, HTTP: 200, Total: time.Second})
	}

	day.Done()

	s := f.eng.Build(f.now)

	for _, c := range failing {
		if got := s.Service(c.slug).Failures; len(got) == 0 {
			t.Errorf("%s lists no failed check, want its timeout", c.slug)
		}
	}
}

func TestAProviderIsNotBlamedWhileItsGatewayIsFailing(t *testing.T) {
	// beta is known only through the gateway.
	one := newFixture(t)

	// Only beta's route fails, twice: that is evidence about beta.
	for range 2 {
		one.probe("gate", "beta/b1", probe.Timeout, 0)
		one.probe("gate", "acme/small", probe.OK, 300*time.Millisecond)
		one.probe("gate", "quiet/q1", probe.OK, 300*time.Millisecond)
		one.now = one.now.Add(time.Minute)
	}

	if got := one.eng.Build(one.now).Service("beta"); !got.Measured.Bad() || got.MeasuredVia != "Gate" {
		t.Errorf("one failing route: beta measured = %v via %q, want a bad status through Gate", got.Measured, got.MeasuredVia)
	}

	// Every route fails together: the gateway is the problem, and beta has
	// no measurement to judge it by.
	all := newFixture(t)

	for range 2 {
		all.probe("gate", "beta/b1", probe.Timeout, 0)
		all.probe("gate", "acme/small", probe.Timeout, 0)
		all.probe("gate", "quiet/q1", probe.Timeout, 0)
		all.now = all.now.Add(time.Minute)
	}

	s := all.eng.Build(all.now)

	if got := s.Service("beta"); got.Measured.Bad() {
		t.Errorf("gateway failing: beta measured = %v, want no verdict on beta", got.Measured)
	}

	if got := s.Service("gate"); !got.Measured.Bad() {
		t.Errorf("gateway failing: gate measured = %v, want a bad status", got.Measured)
	}
}
