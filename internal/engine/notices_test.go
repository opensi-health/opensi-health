package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// A page's list of incidents reaches the service one incident at a time: the
// title shown says how many more there are, each is listed, the most severe
// is the one open, and a stored "Test incident" is not shown.
func TestEachListedIncidentIsFollowedAndCounted(t *testing.T) {
	f := newSince(t)
	m := f.monitor("cloud", catalog.ModeOfficial)

	started := f.now.Add(-time.Hour)
	state := probe.OfficialState{
		State: probe.OfficialPartial, IncidentTitle: "Console errors", IncidentStarted: started, Listed: true,
		Notices: probe.PackNotices([]probe.Notice{
			{ID: "a", Title: "API errors", State: probe.OfficialDegraded, Started: started.Add(-time.Hour)},
			{ID: "b", Title: "Console errors", State: probe.OfficialPartial, Started: started},
		}),
	}

	f.eng.LoadIncidents([]incident.Incident{{
		ID: 1, ServiceID: m.ServiceID, StartedAt: f.now, ResolvedAt: f.now,
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Test incident"},
	}})

	// The page was quiet when we started watching.
	f.read(operational())

	var s *Snapshot

	for range 3 {
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: f.now, Class: probe.OK, Official: &state})
		f.eng.Step(f.now)
		s = f.eng.Build(f.now)
		f.now = f.now.Add(time.Minute)
	}

	v := s.Service("cloud")
	if len(s.Incidents) != 2 || v.Open == nil || v.Open.Detail.VendorID != "b" {
		t.Fatalf("%d incidents, open %+v", len(s.Incidents), v.Open)
	}

	if !strings.HasSuffix(v.OfficialTitle, "(and 1 more)") {
		t.Errorf("title = %q", v.OfficialTitle)
	}

	// Ordered and counted by the provider's start, which is earlier for "a".
	if s.Incidents[0].Detail.VendorID != "b" || !s.Incidents[1].CountStart().Equal(started.Add(-time.Hour)) {
		t.Errorf("order: %s then %s", s.Incidents[0].Detail.VendorID, s.Incidents[1].Detail.VendorID)
	}
}

// The incident that names the cause need not be the one shown: a milder one
// open beside it is the service's own word too. Two incidents on one page
// are one only by the provider's id, whatever their titles.
func TestI100ACauseNamedInAnyOpenIncidentIsShown(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	named := &incident.Incident{ID: 2, StartedAt: at, Detail: incident.Detail{
		Source: incident.SourceOfficial, VendorID: "n", OfficialTitle: "Errors",
		Cause: &incident.Cause{Upstream: "cloud", Name: "Cloud", Sentence: "Caused by Cloud.", At: at},
	}}
	worse := &incident.Incident{ID: 1, StartedAt: at, Detail: incident.Detail{
		Source: incident.SourceOfficial, VendorID: "w", OfficialTitle: "Down",
	}}
	def := &catalog.Service{Slug: "acme", Official: &catalog.OfficialSpec{Page: "https://status.test"}}
	v := &Service{Def: def, Open: worse, AlsoOpen: []*incident.Incident{named}}

	row := ImpactLink{Claim: ClaimUses}
	if judge(&row, v, nil, "cloud"); row.Claim != ClaimNamed || row.IncidentID != 2 {
		t.Errorf("row = %+v", row)
	}

	twin := *worse
	if twin.Detail.VendorID = "other"; sameIncident(def, worse, def, &twin) {
		t.Error("two ids with one title are taken to be one incident")
	}

	if twin.Detail.VendorID, twin.Detail.OfficialTitle = "w", "Down (updated)"; !sameIncident(def, worse, def, &twin) {
		t.Error("one id is not taken to be one incident")
	}
}
