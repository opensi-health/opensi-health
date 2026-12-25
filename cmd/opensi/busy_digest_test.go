package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

func pageSvc(name, page string) *engine.Service {
	s := svc(name, false, false, nil)
	s.Def.Official = &catalog.OfficialSpec{Page: page}

	return s
}

func paged(id uint64, name string, sev status.Status, start time.Time, lasted time.Duration, title, vendorID string) *incident.Incident {
	i := &incident.Incident{ID: id, Service: strings.ToLower(name), ServiceName: name, Severity: sev, Current: sev, StartedAt: start,
		Detail: incident.Detail{Source: incident.SourceOfficial, VendorStarted: start, OfficialTitle: title, VendorID: vendorID}}
	if lasted > 0 {
		i.ResolvedAt = start.Add(lasted)
	}

	return i
}

// busyWeekFixture is a week with 39 readings: 38 incidents, as Cursor and xAI
// share one, at 21 services.
func busyWeekFixture() *engine.Snapshot {
	const shared = "https://status.x.ai"

	s := &engine.Snapshot{Services: []*engine.Service{pageSvc("xAI", shared), pageSvc("Cursor", shared)}}
	at := digestFrom.Add(3 * time.Hour)
	id := uint64(0)

	add := func(name string, sev status.Status, lasted time.Duration, title, vendorID string) *incident.Incident {
		id++
		i := paged(id, name, sev, at.Add(time.Duration(id)*time.Minute), lasted, title, vendorID)
		s.Incidents = append([]*incident.Incident{i}, s.Incidents...)

		return i
	}

	a := add("xAI", status.Partial, 5*time.Hour, "Elevated errors on Grok", "g-1")
	b := add("Cursor", status.Partial, 5*time.Hour, "Elevated errors on Grok", "g-1")
	b.StartedAt, b.ResolvedAt, b.Detail.VendorStarted = a.StartedAt, a.ResolvedAt, a.Detail.VendorStarted

	add("GitHub", status.Major, 2*time.Hour, "Copilot is unavailable", "gh-1")
	add("GitHub", status.Major, 3*time.Hour, "Copilot is unavailable again", "gh-2")
	add("GitHub", status.Degraded, 0, "Slow answers", "gh-3")

	old := add("AWS", status.Major, 0, "Power in one building", "aws-1")
	old.StartedAt, old.Detail.VendorStarted = digestFrom.AddDate(0, 0, -3), digestFrom.AddDate(0, 0, -3)

	minor := add("Vercel", status.Major, 90*time.Hour, "Build queue", "v-1")
	minor.Detail.Impact = "minor"

	for n := range 16 {
		name := fmt.Sprintf("Maker%02d", n)
		add(name, status.Degraded, time.Duration(n+1)*time.Minute, "Errors", name+"-1")
		add(name, status.Degraded, time.Minute, "Errors", name+"-2")
	}

	return s
}

// A week with many incidents is told short: the few worst, one line for each
// other service, one line for one incident of a shared page, and the address
// of the whole list. Both parts say the same.
func TestTheWeeklyEmailIsShortInABusyWeek(t *testing.T) {
	f := digestFacts(busyWeekFixture(), digestFrom, digestTo, false)
	f.Unread, f.UnreadSince = 7*time.Hour+48*time.Minute, digestFrom.Add(-time.Hour)

	subject, body := account.DigestText(f, "https://health.example")
	page := account.DigestHTML(f, "https://health.example", "https://health.example/u")

	t.Logf("%s\n\n%s", subject, body)

	if subject != "OpenSI Health weekly: 38 incidents at 21 services" {
		t.Errorf("subject %q", subject)
	}

	for _, want := range []string{
		"38 incidents at 21 services in these days. 1 began earlier.",
		"We had no readings of any service for 7 h 48 min in these days.",
		"What mattered most\nThe worst first, then the longest, one for each service.\n- AWS, ",
		`- GitHub, reported by the provider's status page: "Copilot is unavailable again". We showed it as a major outage.`,
		`- Cursor and xAI, reported by the provider's status page: "Elevated errors on Grok". We showed it as a partial outage.`,
		"The rest, by service\n- GitHub: 2 incidents, a major outage at worst, 1 still open\n",
		"- Maker15: 2 incidents, degraded at worst\n",
		"- 10 more: ",
		"Vercel",
		"Every incident, with its times: https://health.example/incidents\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the text lacks %q", want)
		}
	}

	if strings.Count(body, "Elevated errors on Grok") != 1 || strings.Count(body, "xAI") != 1 {
		t.Error("one incident of a shared page is told twice")
	}

	if n := strings.Count(body, "\n"); n > 32 {
		t.Errorf("the text has %d lines", n)
	}

	if strings.Index(body, "- AWS, ") > strings.Index(body, "- GitHub, ") || strings.Index(body, "- GitHub, ") > strings.Index(body, "- Cursor and xAI") {
		t.Error("the worst do not come first")
	}

	for _, want := range []string{
		`href="https://health.example/incidents/4"`, ">Cursor and xAI</a>", ">Maker15</b>: 2 incidents, degraded at worst",
		"See every incident", `href="https://health.example/incidents"`, "Live status", "7 h 48 min",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the HTML part lacks %q", want)
		}
	}
}

// What makes two services' incidents one, and what doesn't.
func TestOneIncidentOfASharedPageIsToldOnce(t *testing.T) {
	const shared = "https://status.x.ai"

	at := digestFrom.Add(time.Hour)
	mk := func(name string, start time.Time, title, id string) *incident.Incident {
		return paged(1, name, status.Degraded, start, time.Hour, title, id)
	}

	for _, c := range []struct {
		name string
		page string
		x, y *incident.Incident
		want int
	}{
		{name: "one id", page: shared, x: mk("xAI", at, "Errors", "1"), y: mk("Cursor", at.Add(time.Minute), "Errors", "1"), want: 1},
		{name: "two ids", page: shared, x: mk("xAI", at, "Errors", "1"), y: mk("Cursor", at, "Errors", "2"), want: 2},
		{name: "no id, one title and start", page: shared, x: mk("xAI", at, "Errors", ""), y: mk("Cursor", at, "Errors", ""), want: 1},
		{name: "no id, a title that came back", page: shared, x: mk("xAI", at, "Errors", ""), y: mk("Cursor", at.Add(24*time.Hour), "Errors", ""), want: 2},
		{name: "two pages", page: "https://status.cursor.example", x: mk("xAI", at, "Errors", "1"), y: mk("Cursor", at, "Errors", "1"), want: 2},
		{name: "one service", page: shared, x: mk("xAI", at, "Errors", ""), y: mk("xAI", at, "Errors", ""), want: 2},
	} {
		s := &engine.Snapshot{Services: []*engine.Service{pageSvc("xAI", shared), pageSvc("Cursor", c.page)}, Incidents: []*incident.Incident{c.y, c.x}}

		f := digestFacts(s, digestFrom, digestTo, false)
		if len(f.Incidents) != c.want {
			t.Errorf("%s: %d incidents, want %d", c.name, len(f.Incidents), c.want)
		}
	}

	// Shown differently for each, the mail says how each is.
	x, y := mk("xAI", at, "Errors", "1"), mk("Cursor", at, "Errors", "1")
	x.Severity, x.Current = status.Partial, status.Partial
	s := &engine.Snapshot{Services: []*engine.Service{pageSvc("xAI", shared), pageSvc("Cursor", shared)}, Incidents: []*incident.Incident{y, x}}

	_, body := account.DigestText(digestFacts(s, digestFrom, digestTo, false), "https://health.example")
	if want := `"Errors". xAI: We showed it as a partial outage. Cursor: We showed it as degraded. Started `; !strings.Contains(body, want) {
		t.Errorf("the text lacks %q:\n%s", want, body)
	}
}
