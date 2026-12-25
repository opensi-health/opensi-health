package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

var (
	vendorBegan = time.Date(2025, 3, 1, 12, 51, 0, 0, time.UTC)
	bahrain     = "Amazon EC2 in Bahrain: Increased Error Rates"
)

// siteWith is the built site with these incidents loaded, as after a restart.
func siteWith(t *testing.T, make func(now time.Time, id func(string) uint32) []incident.Incident) (*Web, time.Time) {
	t.Helper()

	w, now := site(t)
	c := w.Engine.Snapshot().Catalog()
	w.Engine.LoadIncidents(make(now, func(slug string) uint32 { return c.Service(slug).ID }))
	w.Engine.Build(now)

	return w, now
}

func alreadyOpen(id uint64, service uint32, now time.Time, vendor time.Time) incident.Incident {
	return incident.Incident{
		ID: id, ServiceID: service, Service: "aws", ServiceName: "AWS", Severity: status.Degraded, Current: status.Degraded,
		StartedAt: now.Add(-30 * time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true, VendorStarted: vendor,
			OfficialTitle: "Increased Error Rates"},
	}
}

func longEvent(id uint64, service uint32, now time.Time) incident.Incident {
	i := alreadyOpen(id, service, now, vendorBegan)
	i.Detail.LongRunning, i.Detail.LongRegions, i.Detail.OfficialTitle = true, "Bahrain", bahrain

	return i
}

// page is the text of a page, spaces squeezed.
func pageText(t *testing.T, body string, code int) string {
	t.Helper()

	if code != 200 {
		t.Fatalf("status %d", code)
	}

	return squeeze(body)
}

// I45: a service is dated from our first reading of it, never another's.
func TestI45AServiceIsDatedFromItsOwnFirstReading(t *testing.T) {
	now := time.Date(2026, 12, 22, 9, 40, 0, 0, time.UTC)
	since := now.Add(-18 * time.Minute)

	old := svc("old", "Old", "", catalog.CatLLM, status.Operational)
	old.Def.ID, old.Days = 1, []engine.Day{{Date: now.AddDate(0, 0, -70).Truncate(24 * time.Hour), Status: status.Operational, Measured: true, Uptime: 1}}

	v := svc("new", "New", "", catalog.CatInfra, status.Operational)
	v.Def.ID = 2
	s := &engine.Snapshot{Services: []*engine.Service{old, v}}

	if got := sinceFor(s, v); !got.IsZero() {
		t.Errorf("a service never read is dated %v, from another service", got)
	}

	s.Incidents = []*incident.Incident{{ServiceID: 2, StartedAt: since.Add(time.Minute)}}
	if got := sinceFor(s, v); !got.Equal(since.Add(time.Minute)) {
		t.Errorf("sinceFor = %v, want the start of its own incident", got)
	}

	v.Since = since
	if got := sinceFor(s, v); !got.Equal(since) {
		t.Errorf("sinceFor = %v, want its first reading", got)
	}

	if got := noIncidents(time.Time{}, now); got != "No incidents since we started watching." {
		t.Errorf("noIncidents(zero) = %q", got)
	}

	// The hours before the first reading say "No data" and draw nothing.
	hours := problemHours(nil, 2, now)
	unwatched(hours, since)
	c := hourChart(hours, since)
	c.since(since, now)

	for i, b := range c.Bars {
		want, say := status.NoData, " · No data"
		if i == len(c.Bars)-1 {
			want, say = status.Operational, " · No problem"
		}

		if b.Status != want || b.Height != 0 || !strings.HasSuffix(b.Tip, say) {
			t.Errorf("hour %d of %d is %+v", i, len(c.Bars), b)
		}
	}

	if c.NoData != "No data before 22 Dec 09:22 UTC." {
		t.Errorf("note = %q", c.NoData)
	}

	if c.Quiet != "No problem since we started watching at 09:22 UTC" {
		t.Errorf("headline = %q", c.Quiet)
	}

	// Read for more than a day, every hour is ours.
	hours = problemHours(nil, 2, now)
	unwatched(hours, now.Add(-48*time.Hour))

	c = hourChart(hours, time.Time{})
	if c.since(now.Add(-48*time.Hour), now); c.NoData != "" || c.Quiet != "No problem in the last 24 hours" || len(c.Bars) != 24 || c.Bars[0].Status != status.Operational {
		t.Errorf("an old service: %q %q", c.NoData, c.Quiet)
	}
}

func TestI45TheStatusPageSaysSinceWhen(t *testing.T) {
	w, _ := site(t)
	v := w.Engine.Snapshot().Public().Service("aws")

	if v.Since.IsZero() {
		t.Fatal("aws has no first reading")
	}

	body, code, _ := call(t, w.status, map[string]string{"slug": "aws"}, "")
	text := pageText(t, body, code)

	for _, want := range []string{
		"No incidents since we started watching on " + v.Since.Format("2 Jan 2006") + ".",
		"No problem since we started watching at " + v.Since.Format("15:04 UTC"),
		"No data before " + v.Since.Format("2 Jan 15:04 UTC") + ".",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
}

// I46: an incident that was already open is never dated, or timed, from our
// first reading.
func TestI46AListDatesAnAlreadyOpenIncidentFromTheProvider(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	given := alreadyOpen(1, 7, now, vendorBegan)
	sameYear := alreadyOpen(2, 7, now, time.Date(2026, 3, 1, 12, 51, 0, 0, time.UTC))
	none := alreadyOpen(3, 7, now, time.Time{})

	resolved := given
	resolved.ResolvedAt = now

	long := longEvent(4, 7, now)
	long.Detail.AlreadyOpen = false

	// One that we followed from its first day, and that has run for weeks.
	moved := long
	moved.Detail.VendorStarted = now.Add(-20 * time.Hour)

	for name, tc := range map[string]struct {
		inc  *incident.Incident
		want string
	}{
		"given":     {&given, "Open since 1 Mar 2025, already open when we started watching"},
		"this year": {&sameYear, "Open since 1 Mar, already open when we started watching"},
		"none":      {&none, "Already open when we started watching on 22 Dec"},
		"resolved":  {&resolved, "Started 1 Mar 2025, already open when we started watching"},
		"long":      {&long, "Open since 1 Mar 2025, already open when we first recorded it"},
		"moved":     {&moved, "Open since 21 Dec"},
	} {
		if got := RowLine(tc.inc, now); got.When != tc.want || got.Label != "" || strings.Contains(got.Facts, "min") {
			t.Errorf("%s: %q, want %q", name, got.Facts, tc.want)
		}
	}

	if got := openSince(&given, now); got != "Open since 1 Mar 2025, already open when we started watching" {
		t.Errorf("admin row = %q", got)
	}

	if got := IncidentMeta(&none, now); got != "ongoing" {
		t.Errorf("meta with no start = %q", got)
	}

	if got := IncidentMeta(&given, now); !strings.HasSuffix(got, "since the provider’s start time") {
		t.Errorf("meta = %q", got)
	}

	if got := IncidentMeta(&resolved, now); !strings.Contains(got, "from the provider’s start time") {
		t.Errorf("meta of a resolved one = %q", got)
	}

	given.Detail.Series = []incident.Point{{At: now.Add(-time.Hour), Success: 1}, {At: now, Success: 1}}
	given.Detail.Source = ""
	if SuccessChart(&given, now).Has {
		t.Error("an incident already open has a success chart")
	}
}

func TestI46TheIncidentPageGivesNoDurationFromOurReading(t *testing.T) {
	for name, vendor := range map[string]time.Time{"given": vendorBegan, "none": {}} {
		w, now := siteWith(t, func(now time.Time, id func(string) uint32) []incident.Incident {
			return []incident.Incident{alreadyOpen(1001, id("aws"), now, vendor)}
		})

		body, code, _ := call(t, w.incident, map[string]string{"id": "1001"}, "")
		text := pageText(t, body, code)
		watched := "already open when we started watching on " + now.Format("2 Jan 2006")

		if !strings.Contains(text, watched) || strings.Contains(text, "30 min") || strings.Contains(text, "under a minute") ||
			strings.Contains(text, "started "+now.Add(-30*time.Minute).Format("2 Jan 2006")) {
			t.Errorf("%s: %s", name, text)
		}

		if vendor.IsZero() {
			if strings.Contains(text, ">Duration") {
				t.Errorf("%s: a duration tile with no start", name)
			}
		} else if !strings.Contains(text, "since the provider’s start time") || !strings.Contains(text, "started 1 Mar 2025, 12:51 UTC") ||
			!strings.Contains(body, "<title>AWS degraded, 1 Mar 2025") {
			t.Errorf("%s: not dated from the provider", name)
		}

		// The hero names it without a span of ours.
		home, code, _ := call(t, w.home, nil, "")
		if text := pageText(t, home, code); strings.Contains(text, "for 30 min") {
			t.Errorf("%s: the hero times it from our reading", name)
		}

		// The day it touches says why it has no time.
		status, code, _ := call(t, w.status, map[string]string{"slug": "aws"}, "")
		if text := pageText(t, status, code); !strings.Contains(strings.ToLower(text+status), "degraded, already open when we started watching") {
			t.Errorf("%s: the day tip", name)
		}

		out, code, _ := call(t, w.outages, map[string]string{"slug": "aws"}, "")
		text = pageText(t, out, code)

		if strings.Contains(text, "under a minute") || strings.Contains(text, "30 min") {
			t.Errorf("%s: outages times it from our reading", name)
		}

		if vendor.IsZero() && strings.Contains(text, ">Longest<") {
			t.Errorf("%s: a longest tile with no duration", name)
		}
	}
}

// I47: a long-running regional event is listed, and never counted as down.
func TestI47ALongRunningEventIsListedAndNotCounted(t *testing.T) {
	w, now := siteWith(t, func(now time.Time, id func(string) uint32) []incident.Incident {
		return []incident.Incident{longEvent(1002, id("aws"), now)}
	})

	s := w.Engine.Snapshot().Public()
	if v := s.Service("aws"); v.LongRunning == nil || v.Status.Bad() {
		t.Fatalf("aws = %v, long %v", v.Status, v.LongRunning)
	}

	hero := w.hero(s, now)
	if strings.Contains(hero.Title, "AWS") || strings.Contains(hero.Sub, "region") {
		t.Errorf("hero = %q, %q", hero.Title, hero.Sub)
	}

	for _, d := range hero.Down {
		if d.V.Def.Slug == "aws" {
			t.Error("aws is listed as down")
		}
	}

	note := "Open for more than 14 days in part of a service’s regions. Not counted as down."
	get := func(name, body string, code int, wants ...string) string {
		text := pageText(t, body, code)
		for _, want := range wants {
			if !strings.Contains(text, want) && !strings.Contains(body, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}

		return text
	}

	body, code, _ := call(t, w.home, nil, "")
	get("home", body, code, `id="regional"`, "AWS has had a problem in part of its regions for more than 14 days. Not counted as down.", `href="/incidents#regional"`)

	if i := strings.Index(body, `id="regional"`); i > strings.Index(body, `id="watched"`) {
		t.Error("the section is after Most watched")
	}

	body, code, _ = call(t, w.incidents, nil, "")
	list := get("incidents", body, code, "Happening now", `id="regional"`, "Long-running regional events", note, bahrain)

	_ = list
	if a, b := strings.Index(body, "Long-running regional events"), strings.Index(body, `href="/incidents/1002"`); b < a {
		t.Error("the event is listed before its own section")
	}

	body, code, _ = call(t, w.status, map[string]string{"slug": "aws"}, "")
	page := get("status", body, code, "Long-running regional event: "+bahrain+". Open since 1 Mar 2025.", "Details →",
		"No other incidents since we started watching on", "no other incident reported by the official status page")

	if strings.Contains(page, "Ongoing incident:") {
		t.Error("shown as an ongoing incident")
	}

	body, code, _ = call(t, w.outages, map[string]string{"slug": "aws"}, "")
	if code == 200 {
		get("outages", body, code, "Long-running regional event: "+bahrain)
	}

	body, code, _ = call(t, w.incident, map[string]string{"id": "1002"}, "")
	get("incident", body, code, "AWS long-running regional event", "Long-running")

	body, code, _ = call(t, w.tools, map[string]string{"category": "infra"}, "")
	get("tools", body, code, "Long-running regional event")

	body, code, _ = call(t, w.static_("methodology"), nil, "")
	get("methodology", body, code, "open for more than 14 days", "Not counted as down")

	for _, feed := range []struct {
		h    string
		path map[string]string
	}{{"all", nil}, {"aws", map[string]string{"slug": "aws"}}} {
		h := w.rss
		if feed.path != nil {
			h = w.rssService
		}

		body, code, _ = call(t, h, feed.path, "")
		if code != 200 || strings.Contains(body, "/incidents/1002") {
			t.Errorf("feed %s: %d, the event is in it", feed.h, code)
		}
	}

	if body, _, _ = call(t, w.home, nil, ""); strings.Contains(body, `href="/incidents/1002"`) {
		t.Error("the event has a row of its own on the home page")
	}
}

// The count of what is open says that long-running events are not in it.
func TestI47TheOpenCountSaysItLeavesOutLongEvents(t *testing.T) {
	for _, long := range []bool{true, false} {
		w, _ := siteWith(t, func(now time.Time, id func(string) uint32) []incident.Incident {
			list := []incident.Incident{alreadyOpen(1004, id("aws"), now, vendorBegan)}
			if long {
				list = append(list, longEvent(1005, id("aws"), now))
			}

			return list
		})

		want := "<dt>Open now</dt><dd>1</dd>"
		if long {
			want = "<dt>Open now, apart from long-running events</dt><dd>1</dd>"
		}

		body, code, _ := call(t, w.outages, map[string]string{"slug": "aws"}, "")
		if code != 200 || !strings.Contains(body, want) {
			t.Errorf("long %v: %d, the outage page lacks %q:\n%s", long, code, want, section(body, `<section aria-label="Key numbers"`))
		}
	}
}

// A resolved long-running event joins the past incidents, as another
// product's does.
func TestI47AResolvedLongEventIsAPastIncident(t *testing.T) {
	w, now := siteWith(t, func(now time.Time, id func(string) uint32) []incident.Incident {
		i := longEvent(1003, id("aws"), now)
		i.ResolvedAt = now.Add(-time.Minute)

		return []incident.Incident{i}
	})

	s := w.Engine.Snapshot().Public()
	found := false

	for _, r := range incidentRows(s) {
		found = found || r.I.ID == 1003
	}

	if !found {
		t.Error("not in the incident list")
	}

	if hero := w.hero(s, now); strings.Contains(hero.Sub, "long-running") {
		t.Errorf("hero counts a resolved one: %q", hero.Sub)
	}
}
