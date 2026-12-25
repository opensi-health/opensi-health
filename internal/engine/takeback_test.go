package engine

import (
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A company that takes its first word back leaves nobody named, whether it
// does so in the same update, in a later one, or in the one that closes the
// incident.
func TestACauseTakenBackNamesNobody(t *testing.T) {
	const blamed = "Errors are due to an AWS outage."

	for _, c := range []struct {
		name  string
		texts []string // one per update
		want  string
	}{
		{"kept", []string{blamed, "We are still seeing errors in all regions."}, "aws"},
		{"kept, our database is fine", []string{blamed, "We have confirmed that our own database is healthy."}, "aws"},
		{"kept, another is ruled out", []string{blamed, "It was not caused by Cloudflare."}, "aws"},
		{"same update, correction", []string{blamed + " Correction: this was caused by our own deploy."}, ""},
		{"same update, not caused by", []string{blamed + " This was not caused by AWS."}, ""},
		{"same update, not the cause", []string{blamed + " AWS was not the cause."}, ""},
		{"same update, incorrect", []string{blamed + " This was incorrect."}, ""},
		{"later update, ruled out", []string{blamed, "AWS has been ruled out as the cause."}, ""},
		{"later update, not caused by", []string{blamed, "This was not caused by AWS."}, ""},
		{"later update, not the cause", []string{blamed, "AWS was not the cause."}, ""},
		{"later update, correction", []string{blamed, "Correction: this was caused by our own deploy."}, ""},
		{"later update, own root cause", []string{blamed, "We have identified the root cause: a faulty configuration change on our side."}, ""},
		{"later update, our earlier update was wrong", []string{blamed, "Our earlier update was incorrect. The errors came from our own deploy."}, ""},
		{"same update, our own deploy", []string{blamed + " We now know it was our own deploy."}, ""},
		{"later update, now known", []string{blamed, "We now know it was our own deploy."}, ""},
		{"later update, our side", []string{blamed, "Actually, the problem was on our side."}, ""},
		{"later update, the cause was ours", []string{blamed, "The cause was our own deploy."}, ""},
		{"later update, not our own deploy", []string{blamed, "This was not our own deploy."}, "aws"},
		{"later update, our own API affected", []string{blamed, "It is affecting our own API."}, "aws"},
		{"later update, not our own", []string{blamed, "This is not caused by our own deploy."}, "aws"},
		{"later update, another provider", []string{blamed, "The root cause was a Cloudflare outage."}, "cloudflare"},
	} {
		b, err := (&config.Loader{Embedded: fstest.MapFS{
			"configs/cost.yaml": {Data: []byte(testCost)},
			"catalog/c.yaml": {Data: []byte(`
- { slug: hub, name: Hub, category: inference, official: { format: statuspage, url: "https://status.hub.test/api/v2/summary.json", page: "https://status.hub.test" } }
- { slug: aws, name: AWS, category: infra, called: [AWS], official: { format: awshealth, url: "https://health.aws.test/e" } }
- { slug: cloudflare, name: Cloudflare, category: infra, called: [Cloudflare], official: { format: awshealth, url: "https://health.cf.test/e" } }
`)},
		}, Kinds: map[string]bool{"official": true}}).Load()
		if err != nil {
			t.Fatal(err)
		}

		now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		start := now.Add(-time.Minute)
		eng := New(Options{Config: config.Static(b), OnIncident: func(incident.Event) {}})
		m := b.Catalog.Service("hub").Monitors[0]

		var (
			said []probe.Said
			s    *Snapshot
		)

		for _, x := range c.texts {
			said = append(said, probe.Said{At: now, Text: x})

			for range 3 {
				eng.Ingest(probe.Result{MonitorID: m.ID, At: now, Class: probe.OK, Official: &probe.OfficialState{
					State: probe.OfficialPartial, IncidentTitle: "Errors", IncidentStarted: start, Listed: true,
					Notices: probe.PackNotices([]probe.Notice{{ID: "n", Title: "Errors", State: probe.OfficialPartial, Started: start, Updates: said}}),
				}})
				now = now.Add(time.Minute)
				eng.Step(now)
				s = eng.Build(now)
			}
		}

		open := s.Service("hub").Open
		if open == nil {
			t.Fatalf("%s: no incident", c.name)
		}

		got := ""
		if x := open.Detail.Cause; x != nil {
			got = x.Upstream
		}

		if got != c.want {
			t.Errorf("%s: the cause shown is %q, want %q", c.name, got, c.want)
		}
	}
}

// A stored incident whose start is our own reading loses "(as posted)" when it
// is loaded, once, and is handed back to be saved.
func TestLoadingPutsAFalseAsPostedRight(t *testing.T) {
	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(testCost)},
		"catalog/c.yaml":    {Data: []byte("\n- { slug: hub, name: Hub, category: inference, official: { format: statuspage, url: \"https://status.hub.test/api/v2/summary.json\", page: \"https://status.hub.test\" } }\n")},
	}, Kinds: map[string]bool{"official": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	start := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	inc := incident.Incident{
		ID: 5, ServiceID: b.Catalog.Service("hub").ID, Service: "hub", ServiceName: "Hub", StartedAt: start, ResolvedAt: start.Add(4 * time.Minute),
		Summary: "The incident lasted 4 min (as posted).", Detail: incident.Detail{Source: incident.SourceOfficial, DurationSource: incident.DurationPosted},
	}
	eng := New(Options{Config: config.Static(b), OnIncident: func(incident.Event) {}})

	saved := eng.LoadIncidents([]incident.Incident{inc})
	if len(saved) != 1 || saved[0].Summary != "The incident lasted 4 min (from our first reading)." {
		t.Fatalf("to save: %+v", saved)
	}

	if again := eng.LoadIncidents(saved); len(again) != 0 {
		t.Errorf("saved again: %+v", again)
	}
}

// A reading of a page that monitors none of its parts gives no status, opens
// no incident, and is known to be a reading.
func TestAPageThatMonitorsNothingGivesNoStatus(t *testing.T) {
	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(testCost)},
		"catalog/c.yaml":    {Data: []byte("\n- { slug: hub, name: Hub, category: inference, official: { format: betterstack, url: \"https://status.hub.test/index.json\", page: \"https://status.hub.test\" } }\n")},
	}, Kinds: map[string]bool{"official": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	eng := New(Options{Config: config.Static(b), OnIncident: func(ev incident.Event) { t.Errorf("incident: %+v", ev) }})
	hub := b.Catalog.Service("hub")

	for i := range 6 {
		at := now.Add(time.Duration(i) * time.Minute)
		eng.Ingest(probe.Result{MonitorID: hub.Monitors[0].ID, At: at, Class: probe.OK,
			Official: &probe.OfficialState{State: probe.OfficialUnknown, Unmonitored: true, Listed: true}})
		eng.Step(at)
	}

	v := eng.Build(now.Add(6 * time.Minute)).Services[0]
	if v.Status != status.NoData || !v.Unmonitored || v.OfficialAt.IsZero() {
		t.Errorf("status %v, unmonitored %v, read %v", v.Status, v.Unmonitored, v.OfficialAt)
	}
}

func TestATextIsReadOnceForAsLongAsThePageShowsIt(t *testing.T) {
	f := newFixture(t)
	c := f.b.Catalog
	s := c.Service("acme")
	words := probe.Words{Updates: []probe.Said{{At: f.now, Text: "We take back what we said about the cause. This was caused by our own deploy."}}}

	first := f.eng.remarks(c, s, "Errors", f.now, words)
	if len(first) == 0 {
		t.Fatal("the text must say something, or this test proves nothing")
	}

	// What is kept is what is given: a changed entry shows.
	k := heardKey{self: s.Slug, text: words.Updates[0].Text}
	h := f.eng.heard[k]
	h.back = "kept"
	f.eng.heard[k] = h

	f.eng.Step(f.now) // the last step's texts are still known

	if got := f.eng.remarks(c, s, "Errors", f.now, words); len(got) != 1 || got[0].Sentence != "kept" {
		t.Errorf("the text was read again: %+v", got)
	}

	// Two steps without it, and it is forgotten.
	f.eng.Step(f.now)
	f.eng.Step(f.now)

	if n := len(f.eng.heard) + len(f.eng.heardLast); n != 0 {
		t.Errorf("%d texts are kept that no page shows", n)
	}
}
