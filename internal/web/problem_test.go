package web

import (
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The example of an alert is the newest problem of the service whose words we
// can stand by, one that is open first. With none it says from when on we
// have seen none, and no earlier than the problems go back.
func TestLastProblemIsOneWeCanStandBy(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	ago := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	official := func(id uint32, began, seen, over int) *incident.Incident {
		i := &incident.Incident{ServiceID: id, ServiceName: "Acme", Severity: status.Partial, Current: status.Operational,
			StartedAt: ago(seen), OfficialStartedAt: ago(began), Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Elevated errors."}}
		if over >= 0 {
			i.ResolvedAt = ago(over)
		} else {
			i.Current = status.Major
		}

		return i
	}

	view := func(id uint32, since time.Time) *engine.Service {
		return &engine.Service{Def: &catalog.Service{ID: id}, Since: since}
	}

	s := &engine.Snapshot{
		Services: []*engine.Service{view(1, ago(200)), view(2, ago(200)), view(3, ago(24*400)), view(4, ago(200)), view(5, time.Time{})},
		Incidents: []*incident.Incident{
			official(1, 30, 29, 28), official(1, 10, 9, 8), official(1, 50, 49, -1),
			{ServiceID: 2, Severity: status.Partial, StartedAt: ago(40), Detail: incident.Detail{LongRunning: true}},
		},
	}

	p, since := LastProblem(s, 1, now)
	if p == nil || !since.IsZero() || !p.Open || p.State != "Major outage" || p.Level != status.Major || p.Title != "Elevated errors" || p.From != "From their status page" || !p.Seen.Equal(ago(49)) || p.Length != "" {
		t.Fatalf("the open one: %+v, %v", p, since)
	}

	s.Incidents = s.Incidents[:2]

	if p, _ = LastProblem(s, 1, now); p == nil || p.Open || !p.Seen.Equal(ago(9)) || p.Has != "has a partial outage" {
		t.Fatalf("the newest that is over: %+v", p)
	}

	// One that was there when we began to look has no start that we saw.
	s.Incidents[1].Detail.AlreadyOpen = true
	if p, _ = LastProblem(s, 1, now); !p.Seen.IsZero() || !p.Began.IsZero() {
		t.Errorf("one that was already open: %+v", p)
	}

	s.Incidents = []*incident.Incident{{ServiceID: 2, Severity: status.Partial, StartedAt: ago(40), Detail: incident.Detail{LongRunning: true}}}

	for id, want := range map[uint32]time.Time{2: {}, 3: now.Add(-problemsHeld), 4: ago(200), 5: {}, 6: {}} {
		if p, since := LastProblem(s, id, now); p != nil || !since.Equal(want) {
			t.Errorf("service %d: %+v, no problem since %v, want %v", id, p, since, want)
		}
	}
}

// The guide has its own two files, on the pages that have it and on no other.
func TestTheGuideLoadsItsFiles(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.Viewer = func(*gofr.Context) Viewer {
		return Viewer{SignedIn: true, Email: "ann@example.com", Team: "ann@example.com"}
	}

	page := func(data map[string]any) string {
		data["Heading"] = "Hello"

		return do(t, func(ctx *gofr.Context) (any, error) { return w.Page(ctx, "app_message", data) }, in{url: "/app"}).body
	}

	files := []string{"/static/guide.css?v=", "/static/guide.js?v="}

	mustHave(t, "a page with the card", page(map[string]any{"Section": "overview", "Guide": struct{}{}}), files...)
	mustLack(t, "another page", page(map[string]any{"Section": "alerts"}), files...)
}

// The privacy page names the cookie that remembers a closed guide.
func TestThePrivacyPageNamesTheGuidesCookie(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.Visitor.SessionCookie, w.Visitor.GuideCookie, w.Visitor.GuideDays = "opensi_session", "opensi_guide", 365

	mustHave(t, "/privacy", do(t, w.static_("privacy"), in{}).body, "<code>opensi_guide</code>, remembers that for a year")

	// With analytics on, it says what is counted of the card.
	w, _ = site(t)
	w.Visitor.SessionCookie, w.Visitor.GuideCookie, w.Visitor.GuideDays = "opensi_session", "opensi_guide", 365
	w.PostHogKey = "phc_x"
	mustHave(t, "/privacy", do(t, w.static_("privacy"), in{}).body, "which step the card showed on your overview")
}

// Every source a service's card names has its short tag too, or a row of the
// overview would show no status for it.
func TestShortSourceIsThereWhereASourceNoteIs(t *testing.T) {
	t.Parallel()

	for _, v := range []*engine.Service{
		{Source: engine.SourceMeasured, EndpointOnly: true}, {Source: engine.SourceMeasured, MeasuredVia: "AWS Bedrock"},
		{Source: engine.SourceMeasured}, {Source: engine.SourceOfficial}, {},
	} {
		if (SourceNote(v) == "") != (ShortSource(v) == "") {
			t.Errorf("%q has the tag %q", SourceNote(v), ShortSource(v))
		}
	}
}

// One that showed no problem at its last reading is recovering, not going on,
// and one that is going on comes before it.
func TestLastProblemSaysRecovering(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	back := &incident.Incident{ServiceID: 1, Severity: status.Partial, Current: status.Operational, StartedAt: now.Add(-time.Hour),
		Detail: incident.Detail{RecoveringSince: now.Add(-time.Minute)}}
	s := &engine.Snapshot{Incidents: []*incident.Incident{back}}

	p, _ := LastProblem(s, 1, now)
	if p == nil || p.Open || !p.Recovering || p.State != "Recovering" || p.Has != "is recovering" || p.Length != "" {
		t.Fatalf("recovering: %+v", p)
	}

	s.Incidents = append(s.Incidents, &incident.Incident{ServiceID: 1, Severity: status.Major, Current: status.Major, StartedAt: now.Add(-3 * time.Hour)})

	if p, _ = LastProblem(s, 1, now); !p.Open || p.Recovering {
		t.Errorf("the one going on: %+v", p)
	}
}

// Our first reading is not said to be a start on the provider's page.
func TestLastProblemTakesNoStartFromOurReading(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	s := &engine.Snapshot{Incidents: []*incident.Incident{{ServiceID: 1, Severity: status.Partial, Current: status.Partial,
		StartedAt: now.Add(-time.Hour), Detail: incident.Detail{Source: incident.SourceOfficial}}}}

	if p, _ := LastProblem(s, 1, now); p == nil || !p.Began.IsZero() || p.Seen.IsZero() {
		t.Errorf("with no start on their page: %+v", p)
	}
}

// "No problem since" is not said where one could not have been seen, or where
// one shows or is held.
func TestNoProblemSinceIsNotSaidWhereItMayBeWrong(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	since := now.Add(-200 * time.Hour)
	long := &incident.Incident{ServiceID: 1, Severity: status.Partial, StartedAt: since, Detail: incident.Detail{LongRunning: true}}

	for what, c := range map[string]struct {
		v    engine.Service
		long []*incident.Incident
	}{
		"blind":                {v: engine.Service{HasO: true, Official: status.NoData, Measured: status.NoData, Unmonitored: true}},
		"a long-running event": {long: []*incident.Incident{long}},
		"not confirmed yet":    {v: engine.Service{Status: status.Degraded}},
	} {
		c.v.Def, c.v.Since = &catalog.Service{ID: 1}, since

		p, from := LastProblem(&engine.Snapshot{Services: []*engine.Service{&c.v}, LongRunning: c.long}, 1, now)
		if p != nil || !from.IsZero() {
			t.Errorf("%s: %+v, no problem since %v", what, p, from)
		}
	}
}
