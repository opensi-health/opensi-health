package engine

import (
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// siteCatalog is the services the precedence tests use: an app with an
// official page and a website check, an app with a website check and nothing
// else, and an API we call that has an official page and a website check too.
const siteCatalog = `
- slug: editor
  name: Editor
  category: app
  official: { format: statuspage, url: "https://status.editor.test/api/v2/summary.json" }
  http:
    - { name: Website, url: "https://editor.test/" }
- slug: lonely
  name: Lonely
  category: app
  http:
    - { name: Website, url: "https://lonely.test/" }
- slug: called
  name: Called
  category: llm-api
  official: { format: statuspage, url: "https://status.called.test/api/v2/summary.json" }
  monitors:
    - { kind: llm.openai, base_url: "https://api.called.test/v1", key_env: K, models: [{ id: small, tier: cheap, name: Small }] }
  http:
    - { name: Website, url: "https://called.test/" }
`

// site is an engine over siteCatalog and a clock.
type site struct {
	t      *testing.T
	b      *config.Bundle
	eng    *Engine
	now    time.Time
	events []incident.Event
}

func newSite(t *testing.T) *site {
	t.Helper()

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(testCost)}, "catalog/c.yaml": {Data: []byte(siteCatalog)},
	}, Kinds: map[string]bool{"llm.openai": true, "official": true, "http": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	s := &site{t: t, b: b, now: time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)}
	s.eng = New(Options{
		Config: config.Static(b), Region: "bom", Heartbeat: func() time.Time { return s.now },
		Getenv: func(k string) string {
			if k == "K" {
				return "key"
			}

			return ""
		},
	})

	return s
}

// monitor finds the one monitor of a service in a mode. A fixture without it
// proves nothing, so that is fatal.
func (s *site) monitor(slug, mode string) *catalog.Monitor {
	s.t.Helper()

	for _, m := range s.b.Catalog.Service(slug).Monitors {
		if m.Mode == mode {
			return m
		}
	}

	s.t.Fatalf("the catalog gave %s no %s monitor", slug, mode)

	return nil
}

// minutes runs n minutes. Each minute every monitor in classes gets one
// result of its class, and every official page in pages reports its state.
func (s *site) minutes(n int, classes map[*catalog.Monitor]probe.ErrClass, pages map[*catalog.Monitor]string) *Snapshot {
	s.t.Helper()

	var snap *Snapshot

	for range n {
		for m, class := range classes {
			r := probe.Result{MonitorID: m.ID, At: s.now, Region: "bom", Class: class, HTTP: 200, Total: 120 * time.Millisecond}
			if m.Mode == catalog.ModeInference {
				r.TTFT = 100 * time.Millisecond
			}

			s.eng.Ingest(r)
		}

		for m, state := range pages {
			s.eng.Ingest(probe.Result{MonitorID: m.ID, At: s.now, Class: probe.OK, Official: &probe.OfficialState{State: state, IncidentTitle: "Reported by the provider"}})
		}

		s.now = s.now.Add(time.Minute)
		s.events = append(s.events, s.eng.Step(s.now)...)
		snap = s.eng.Build(s.now)
	}

	return snap
}

// service is a service of the snapshot; a missing one is fatal.
func (s *site) service(snap *Snapshot, slug string) *Service {
	s.t.Helper()

	v := snap.Service(slug)
	if v == nil {
		s.t.Fatalf("%s is not in the snapshot", slug)
	}

	return v
}

// An app we cannot call may have two things: a GET of its public website and
// its official status page. The website answering says the site is up, not
// that the product works, so it is a note and the page is the status
// (docs/DECISIONS.md, "Status rules").
func TestAWebsiteCheckIsANoteBesideTheOfficialPage(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  status.Status
	}{
		{probe.OfficialPartial, status.Partial},
		{probe.OfficialDegraded, status.Degraded},
		{probe.OfficialMajor, status.Major},
		{probe.OfficialOperational, status.Operational},
	} {
		t.Run(tc.state, func(t *testing.T) {
			s := newSite(t)

			// Five minutes: the website answers every time, the official
			// page says the same thing every time.
			snap := s.minutes(5,
				map[*catalog.Monitor]probe.ErrClass{s.monitor("editor", catalog.ModeHTTP): probe.OK},
				map[*catalog.Monitor]string{s.monitor("editor", catalog.ModeOfficial): tc.state})
			v := s.service(snap, "editor")

			// The fixture is what the test says it is: both are there.
			if v.WebsiteCheck != status.Operational || v.Official != tc.want {
				t.Fatalf("fixture: website check %s, official %s; want a website that answers, and %s",
					v.WebsiteCheck.Slug(), v.Official.Slug(), tc.want.Slug())
			}

			if v.Status != tc.want || v.Source != SourceOfficial {
				t.Errorf("headline %q from %q, want %q from the official page: a website that answers does not speak for the product",
					v.Status.Label(), v.Source, tc.want.Label())
			}

			if v.Measured != status.NoData || v.HasM {
				t.Errorf("measured %s, has a measurement %v; a website check is not a measurement of ours", v.Measured.Slug(), v.HasM)
			}
		})
	}
}

// A website check is never the source of a status. A service that has
// nothing else has no status, whatever its website does, and a service with
// an official page has none until that page is read: a page that cannot be
// fetched in the middle of an incident must not turn the row green.
func TestAWebsiteCheckIsNeverTheSourceOfAStatus(t *testing.T) {
	for _, tc := range []struct {
		name  string
		class probe.ErrClass
		note  status.Status
	}{
		{"the website answers", probe.OK, status.Operational},
		{"the website does not answer", probe.Timeout, status.Major},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSite(t)

			snap := s.minutes(8, map[*catalog.Monitor]probe.ErrClass{
				s.monitor("lonely", catalog.ModeHTTP): tc.class,
				s.monitor("editor", catalog.ModeHTTP): tc.class,
			}, nil)

			for _, slug := range []string{"lonely", "editor"} {
				v := s.service(snap, slug)

				// The check ran and its result is kept, as a note.
				if v.WebsiteCheck != tc.note {
					t.Fatalf("fixture: %s website check %s, want %s", slug, v.WebsiteCheck.Slug(), tc.note.Slug())
				}

				if v.Status != status.NoData || v.Source != SourceNone {
					t.Errorf("%s: %q from %q; a website check alone gives no status", slug, v.Status.Label(), v.Source)
				}

				if v.Measured != status.NoData || v.HasM || v.Open != nil {
					t.Errorf("%s: measured %s, has a measurement %v, open incident %v; a website check is not a measurement of ours",
						slug, v.Measured.Slug(), v.HasM, v.Open != nil)
				}
			}

			if lonely := s.service(snap, "lonely"); lonely.HasO {
				t.Fatal("fixture: lonely has an official page")
			}

			for _, ev := range s.events {
				t.Errorf("incident event %v for %s: a website check opens no incident", ev.Kind, ev.Incident.Service)
			}
		})
	}
}

// A service with a website check and nothing else is kept in the snapshot
// pages read, so that its own page can say what we have and what we lack. A
// service with no result of any kind is not.
func TestAWebsiteNoteKeepsAServiceItsPageAndNothingMore(t *testing.T) {
	s := newSite(t)

	snap := s.minutes(5, map[*catalog.Monitor]probe.ErrClass{s.monitor("lonely", catalog.ModeHTTP): probe.OK}, nil)

	if !s.service(snap, "lonely").Present() || snap.Public().Service("lonely") == nil {
		t.Error("lonely has a website note and is not in the public snapshot: its own page would be a dead end")
	}

	if s.service(snap, "editor").Present() || snap.Public().Service("editor") != nil {
		t.Error("editor has no result of any kind and is in the public snapshot")
	}

	if snap.Totals.Operational != 0 || snap.Totals.Monitored != 0 {
		t.Errorf("totals: %d operational, %d monitored; a website note counts as neither", snap.Totals.Operational, snap.Totals.Monitored)
	}
}

// A website that stops answering while the official page reports no problem
// does not move the headline: the failed check is listed on the status page
// and opens no incident.
func TestAFailingWebsiteCheckDoesNotMoveAnOfficialHeadline(t *testing.T) {
	s := newSite(t)

	snap := s.minutes(8,
		map[*catalog.Monitor]probe.ErrClass{s.monitor("editor", catalog.ModeHTTP): probe.Timeout},
		map[*catalog.Monitor]string{s.monitor("editor", catalog.ModeOfficial): probe.OfficialOperational})

	editor := s.service(snap, "editor")
	if editor.WebsiteCheck != status.Major || editor.Official != status.Operational {
		t.Fatalf("fixture: editor website check %s, official %s; want a website that is down and a page that says operational",
			editor.WebsiteCheck.Slug(), editor.Official.Slug())
	}

	if editor.Status != status.Operational || editor.Source != SourceOfficial {
		t.Errorf("editor: %q from %q; want operational from the official page", editor.Status.Label(), editor.Source)
	}

	if len(editor.Failures) == 0 {
		t.Error("editor: the failed website checks are not listed; they are the note on its status page")
	}

	for _, ev := range s.events {
		t.Errorf("incident event %v for %s: a website check opens no incident", ev.Kind, ev.Incident.Service)
	}
}

// The headline is the worse of our own calls and the official page: a
// problem that either of them reports is shown. A website check beside them
// changes nothing, whether it answers or not, and it is not shown as a note
// there.
func TestTheWorseOfOurCallsAndTheOfficialPageDecides(t *testing.T) {
	for _, tc := range []struct {
		name  string
		calls probe.ErrClass
		site  probe.ErrClass
		state string
		want  status.Status
		from  string
	}{
		{"calls fail, the page says operational", probe.ServerError, probe.OK, probe.OfficialOperational, status.Major, SourceMeasured},
		{"calls pass, the page says major outage", probe.OK, probe.OK, probe.OfficialMajor, status.Major, SourceOfficial},
		{"calls pass, the website does not answer", probe.OK, probe.Timeout, probe.OfficialOperational, status.Operational, SourceMeasured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSite(t)

			snap := s.minutes(8,
				map[*catalog.Monitor]probe.ErrClass{
					s.monitor("called", catalog.ModeInference): tc.calls,
					s.monitor("called", catalog.ModeLiveness):  tc.calls,
					s.monitor("called", catalog.ModeHTTP):      tc.site,
				},
				map[*catalog.Monitor]string{s.monitor("called", catalog.ModeOfficial): tc.state})

			v := s.service(snap, "called")
			if v.Official == status.NoData || !v.HasM {
				t.Fatalf("fixture: official %s, has a measurement %v; want an official reading and calls of ours", v.Official.Slug(), v.HasM)
			}

			if v.Status != tc.want || v.Source != tc.from {
				t.Errorf("headline %q from %q, want %q from %q", v.Status.Label(), v.Source, tc.want.Label(), tc.from)
			}

			if v.WebsiteCheck != status.NoData {
				t.Errorf("website note %s on a service we call", v.WebsiteCheck.Slug())
			}
		})
	}
}

// An endpoint check of ours is a status; a website check beside it is not
// part of it. The API answers and the website does not: operational, with an
// uptime figure made of the endpoint checks alone.
func TestAWebsiteCheckIsNoPartOfAnEndpointStatus(t *testing.T) {
	s := newSite(t)

	live, web := s.monitor("called", catalog.ModeLiveness), s.monitor("called", catalog.ModeHTTP)

	for i := range 600 {
		at := s.now.Add(-time.Duration(600-i) * time.Minute)
		s.eng.History().AddMinute(live.ID, Bucket{At: at, N: 1, OK: 1})
		s.eng.History().AddMinute(web.ID, Bucket{At: at, N: 1, OK: 0})
	}

	snap := s.minutes(8, map[*catalog.Monitor]probe.ErrClass{live: probe.OK, web: probe.Timeout}, nil)

	v := s.service(snap, "called")
	if len(v.Failures) == 0 {
		t.Fatal("fixture: the failed website checks did not arrive")
	}

	if v.Status != status.Operational || v.Source != SourceMeasured || v.Measured != status.Operational {
		t.Errorf("called: %q from %q (measured %s); want operational from the endpoint check", v.Status.Label(), v.Source, v.Measured.Slug())
	}

	if !v.HasUptime || v.Uptime24h != 1 {
		t.Errorf("called: uptime %v (has %v); want 1 from the endpoint checks, with no website check in it", v.Uptime24h, v.HasUptime)
	}

	for _, ev := range s.events {
		t.Errorf("incident event %v for %s: a website check opens no incident", ev.Kind, ev.Incident.Service)
	}
}

// A website that answered is not the history of a service: with or without
// an official page, a service known through its website has no uptime
// figure, no days and no sparkline of ours.
func TestAWebsiteCheckIsNeverAnUptimeFigure(t *testing.T) {
	s := newSite(t)

	for _, slug := range []string{"editor", "lonely"} {
		m := s.monitor(slug, catalog.ModeHTTP)

		for i := range 600 {
			s.eng.History().AddMinute(m.ID, Bucket{At: s.now.Add(-time.Duration(600-i) * time.Minute), N: 1, OK: 1})
		}

		for d := 1; d <= 3; d++ {
			s.eng.History().Load(m.ID, Grain1d, Bucket{At: s.now.Add(-time.Duration(d) * 24 * time.Hour).Truncate(24 * time.Hour), N: 1440, OK: 1440})
		}

		// The history is there: the check keeps its data.
		if got := len(s.eng.History().Span(m.ID, Grain1d, s.now.Add(-5*24*time.Hour), s.now)); got < 3 {
			t.Fatalf("fixture: %s holds %d days of website checks, want 3", slug, got)
		}
	}

	snap := s.minutes(2,
		map[*catalog.Monitor]probe.ErrClass{
			s.monitor("editor", catalog.ModeHTTP): probe.OK,
			s.monitor("lonely", catalog.ModeHTTP): probe.OK,
		},
		map[*catalog.Monitor]string{s.monitor("editor", catalog.ModeOfficial): probe.OfficialOperational})

	for _, slug := range []string{"editor", "lonely"} {
		v := s.service(snap, slug)

		known := 0

		for _, d := range v.Days {
			if d.Status != status.NoData {
				known++
			}
		}

		if v.WebsiteCheck != status.Operational {
			t.Fatalf("fixture: %s website check %s", slug, v.WebsiteCheck.Slug())
		}

		if v.HasUptime || v.Has90d || known != 0 || v.SparkPoints != 0 {
			t.Errorf("%s: uptime %v, long run %v, %d days, %d sparkline points; a website that answers is not an uptime figure",
				slug, v.HasUptime, v.Has90d, known, v.SparkPoints)
		}
	}
}
