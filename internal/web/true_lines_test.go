package web

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A chart ends at now, as its axis says: a point stands where its time does.
func TestTheSpeedChartEndsNow(t *testing.T) {
	now := time.Date(2026, 12, 24, 19, 0, 0, 0, time.UTC)
	pts := []engine.Pt{{At: now.Add(-48 * time.Hour), P50: 500, P95: 500}, {At: now.Add(-12 * time.Hour), P50: 600, P95: 600}}

	if c := TTFTChart(pts, now); !strings.HasPrefix(c.P50, "0,") || !strings.Contains(c.P50, " 600,") || !strings.Contains(c.Dots, "M600 ") {
		t.Errorf("points at %q, dots %q: want the last at three quarters", c.P50, c.Dots)
	}

	for _, h := range []string{TTFTHover(pts, now), TTFTHoverFew(pts, now)} {
		if !strings.Contains(h, `"x":[0,0.75]`) {
			t.Errorf("the hover has %s", h)
		}
	}
}

// An incident open from the first hour of the strip to now was open all the
// time, though the strip holds a little less than 24 hours.
func TestAnIncidentOpenForTheWholeStripIsOpenAllTheTime(t *testing.T) {
	now := time.Date(2026, 12, 24, 19, 2, 30, 0, time.UTC)
	from := func(d time.Duration) []*incident.Incident {
		return []*incident.Incident{{ServiceID: 7, StartedAt: now.Add(-d), Severity: status.Degraded}}
	}

	if c := hourChart(problemHours(from(40*time.Hour), 7, now), time.Time{}); !c.Always || c.Total != "23 h 2 min" {
		t.Errorf("open for 40 h: always %v, total %q", c.Always, c.Total)
	}

	if c := hourChart(problemHours(from(22*time.Hour), 7, now), time.Time{}); c.Always {
		t.Error("open for 22 h is said to be all the time")
	}

	short := from(40 * time.Hour)
	short[0].ResolvedAt = now.Add(-10 * time.Minute)

	if c := hourChart(problemHours(short, 7, now), time.Time{}); c.Always {
		t.Error("one that ended is said to be open all the time")
	}
}

// A duration of something that is over runs "from" the provider's start.
func TestADurationIsSinceAStartOnlyWhileItRuns(t *testing.T) {
	inc := &incident.Incident{StartedAt: time.Date(2026, 12, 24, 13, 53, 0, 0, time.UTC)}
	if got := vendorStart(inc); !strings.HasPrefix(got, "since ") {
		t.Errorf("an open one says %q", got)
	}

	inc.ResolvedAt = inc.StartedAt.Add(time.Hour)
	if got := vendorStart(inc); !strings.HasPrefix(got, "from ") {
		t.Errorf("one that ended says %q", got)
	}
}

// An incident's page gives the provider's start and our first reading once.
func TestAnIncidentsPageGivesItsStartOnce(t *testing.T) {
	w, now := siteWith(t, func(now time.Time, id func(string) uint32) []incident.Incident {
		return []incident.Incident{{
			ID: 77, ServiceID: id("notion"), Service: "notion", ServiceName: "Notion", Severity: status.Major, Current: status.Operational,
			StartedAt: now.Add(-58 * time.Minute), ResolvedAt: now.Add(-30 * time.Minute),
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Errors", VendorStarted: now.Add(-60 * time.Minute)},
		}}
	})

	body, code, _ := call(t, w.incident, map[string]string{"id": "77"}, "")
	text := pageText(t, body, code)

	mustHave(t, "the page", text, "We showed it as a major outage.", "from the provider’s start time",
		"started "+now.Add(-60*time.Minute).UTC().Format(stampLayout), "we first read it at")
	mustLack(t, "the page", text, "The provider gives", "since the provider’s start time")

	if n := strings.Count(text, "we first read it at"); n != 1 {
		t.Errorf("our first reading is given %d times", n)
	}
}

// The line of what ended says that there are more when the list has one that
// it does not name, also of a service with a problem now.
func TestTheLineOfEndedIncidentsKnowsWhatItLeavesOut(t *testing.T) {
	now := time.Date(2026, 12, 24, 19, 0, 0, 0, time.UTC)
	ended := func(id uint64, service uint32, ago time.Duration) *incident.Incident {
		return &incident.Incident{ID: id, ServiceID: service, Service: fmt.Sprintf("s%d", service), StartedAt: now.Add(-ago - time.Hour), ResolvedAt: now.Add(-ago)}
	}

	s := &engine.Snapshot{Services: []*engine.Service{numbered(1, "s1", status.Operational), numbered(2, "s2", status.Degraded)}}
	none := func(uint32) engine.InterestCount { return engine.InterestCount{} }

	s.Incidents = []*incident.Incident{ended(1, 1, time.Hour), ended(2, 2, 30*time.Hour)}
	if b := boardFor(s, now, none); b.EarlierMore || len(b.Earlier) != 1 {
		t.Errorf("one ended today: %d named, more %v", len(b.Earlier), b.EarlierMore)
	}

	s.Incidents[1] = ended(2, 2, 2*time.Hour)
	if b := boardFor(s, now, none); !b.EarlierMore || len(b.Earlier) != 1 {
		t.Errorf("one of a service in trouble ended too: %d named, more %v", len(b.Earlier), b.EarlierMore)
	}
}

// An incident named by its status alone is not said twice in its row.
func TestAProblemRowSaysAStatusOnce(t *testing.T) {
	r := downRow{Tile: tile{Detail: "Partial outage"}, Line: &IncidentLine{Title: "Partial Outage"}}
	if got := r.Title(); got != "" {
		t.Errorf("the row adds %q", got)
	}

	if r.Line.Title = "Partial outage in Frankfurt"; r.Title() != r.Line.Title {
		t.Errorf("the row leaves out %q", r.Line.Title)
	}
}

// The line under a name does not repeat the category over it, nor the name.
func TestTheLineUnderANameRepeatsNothing(t *testing.T) {
	cloud := svc("cf", "Cloudflare", "Cloudflare", catalog.CatInfra, status.Operational)
	if got := underTitle(cloud, "from the official status page"); !slices.Equal(got, []string{"From the official status page"}) {
		t.Errorf("a cloud says %q", got)
	}

	model := svc("an", "Anthropic", "Claude", catalog.CatLLM, status.Operational)
	if got := underTitle(model, "from its page"); !slices.Equal(got, []string{"Super Intelligence service", "Claude", "from its page"}) {
		t.Errorf("a model API says %q", got)
	}
}

// "Is it down?" is asked only of a service that has a status to answer with.
func TestIsItDownIsNotAskedOfAServiceWithNoStatus(t *testing.T) {
	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	asked, left := downChecks(s, "", ""), 0

	for _, v := range s.Services {
		listed := slices.ContainsFunc(asked, func(c Crumb) bool { return c.URL == "/is-"+v.Def.Slug+"-down" })

		if none := noSource(v) || Blind(v); listed == none {
			t.Errorf("%s: no status %v, listed %v", v.Def.Slug, none, listed)
		} else if none {
			left++
		}
	}

	if left == 0 {
		t.Skip("every service of the fixture has a status")
	}
}

// A row's second source is in mid-sentence; the button to all models stands
// only where there are others; the list of status pages is under Services.
func TestSmallWordsOfTheServicePages(t *testing.T) {
	w, _ := site(t)

	list := page(t, w, "/tools")
	mustHave(t, "/tools", list, `<span class="sr">official status page</span>`, `<span class="sr">Official status page</span>`)

	for _, v := range w.Engine.Snapshot().Public().Services {
		if len(v.Models) == 0 || !v.Models[0].Called24h() {
			continue
		}

		body := page(t, w, "/status/"+v.Def.Slug+"/"+v.Models[0].Slug)
		if got := strings.Contains(body, ">All "+v.Def.Name+" models</a>"); got != (len(v.Models) > 1) {
			t.Errorf("%s has %d models, button %v", v.Def.Slug, len(v.Models), got)
		}
	}

	mustHave(t, "/status", do(t, w.hubPage(hubs[0]), in{}).body, `href="/tools" aria-current="page"`, "every service we track")
}

// When more recover at once than the line names, it says that there are more.
func TestTheLineOfEndedIncidentsSaysWhenItWasCut(t *testing.T) {
	now := time.Date(2026, 12, 24, 19, 0, 0, 0, time.UTC)
	s := &engine.Snapshot{}

	for i := range earlierMax + 2 {
		id := uint32(i + 1)
		slug := fmt.Sprintf("p%d", i)
		s.Services = append(s.Services, numbered(id, slug, status.Operational))

		inc := &incident.Incident{ID: uint64(id), ServiceID: id, Service: slug, Severity: status.Degraded, StartedAt: now.Add(-time.Hour)}
		inc.Detail.RecoveringSince = now.Add(-3 * time.Minute)
		s.Incidents = append(s.Incidents, inc)
	}

	b := boardFor(s, now, func(uint32) engine.InterestCount { return engine.InterestCount{} })
	if len(b.Earlier) != earlierMax || !b.EarlierMore {
		t.Errorf("%d recovering: %d named, more %v", earlierMax+2, len(b.Earlier), b.EarlierMore)
	}
}

// A provider can post on the 1st an impact that lies in the month before. The
// month it is counted in has all of its time, as its own page says.
func TestAnImpactBeforeTheMonthIsNotLost(t *testing.T) {
	now := time.Date(2026, 12, 24, 19, 0, 0, 0, time.UTC)
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	for _, c := range []struct{ from, to time.Duration }{{-4 * time.Hour, -time.Hour}, {-4 * time.Hour, 20 * time.Minute}} {
		inc := &incident.Incident{ID: 1, ServiceID: 1, StartedAt: day.Add(30 * time.Minute), ResolvedAt: day.Add(40 * time.Minute),
			Detail: incident.Detail{Source: incident.SourceOfficial, DurationSource: incident.DurationImpact, ImpactStart: day.Add(c.from), ImpactEnd: day.Add(c.to)}}
		want := c.to - c.from

		months := monthsOf([]*incident.Incident{inc}, now)
		if len(months) != 1 || months[0].Count != 1 || months[0].Downtime != want {
			t.Errorf("the months are %+v, want one with %s", months, want)
		}

		v := svc("acme", "Acme", "", catalog.CatLLM, status.Operational)
		v.Def.ID, v.HasO, v.Official = 1, true, status.Operational

		rep := Build(&engine.Snapshot{Services: []*engine.Service{v}, Incidents: []*incident.Incident{inc}}, "2026-12", now)
		if rep == nil || len(rep.Rows) != 1 || rep.Rows[0].Downtime != want {
			t.Errorf("the report is %+v, want %s in incident", rep, want)
		}
	}
}

// Of two older incidents the one we knew of first is named, also when its
// provider gives no start.
func TestTheFirstOlderIncidentIsNamed(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	v := svc("acme", "Acme", "", catalog.CatLLM, status.Degraded)
	v.Def.ID = 1

	open := &incident.Incident{ID: 1, ServiceID: 1, StartedAt: time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC),
		Detail: incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true}}
	later := &incident.Incident{ID: 2, ServiceID: 1, StartedAt: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC),
		Detail: incident.Detail{Source: incident.SourceOfficial, VendorStarted: time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)}}

	for _, list := range [][]*incident.Incident{{open, later}, {later, open}} {
		got := earlierNote(&engine.Snapshot{Incidents: list}, v, start, start.AddDate(0, 1, 0))
		if want := "2 older incidents, the first already open on 10 Oct 2026, not counted here"; got != want {
			t.Errorf("the note is %q, want %q", got, want)
		}
	}
}

// With an older incident still open, the page counts what is open and does
// not call the last one open.
func TestAnOutagePageCountsWhatIsOpen(t *testing.T) {
	w, now := site(t)
	def := w.Config.Get().Catalog.Service("notion")

	ended := now.Add(-26 * time.Hour)
	one := func(id uint64, from time.Time) incident.Incident {
		return incident.Incident{ID: id, ServiceID: def.ID, Service: def.Slug, ServiceName: def.Name, Severity: status.Degraded, Current: status.Degraded,
			StartedAt: from, Detail: incident.Detail{Source: incident.SourceOfficial, VendorStarted: from}}
	}

	last := one(922, now.Add(-27*time.Hour))
	last.ResolvedAt = ended
	w.Engine.LoadIncidents([]incident.Incident{one(921, now.Add(-60*time.Hour)), last})

	reads(t, w, now, "notion", probe.OfficialState{State: probe.OfficialDegraded, Description: "Slow"})

	body := do(t, w.outages, in{path: map[string]string{"slug": "notion"}}).body
	if !strings.Contains(body, "<dt>Open now</dt><dd>1</dd>") || strings.Contains(body, "Last one ended") {
		t.Errorf("the outage page does not count the one that is open:\n%s", section(body, `<section aria-label="Key numbers"`))
	}
}
