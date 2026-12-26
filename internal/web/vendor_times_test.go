package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/vendor"
)

// I122 in docs/INVARIANTS.md: the head of an incident's page and what the
// page says of the vendor's posts give the same times, whichever of them the
// incident takes.
func TestI122APageGivesNoTwoTimes(t *testing.T) {
	t.Parallel()

	w := vendorSite(t)
	now := w.Now()
	svc := w.Config.Get().Catalog.Service("anthropic")
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return day.Add(time.Duration(h*60+m) * time.Minute) }

	const statedLine = "Impact occurred from 09:40 to 10:20 UTC."

	posts := func(at10 bool, again bool) []vendor.Update {
		ups := []vendor.Update{{At: at(10, 0), State: "investigating", Text: "We are looking."}}
		if at10 {
			ups = append(ups, vendor.Update{At: at(10, 40), State: "resolved", Text: statedLine})
		}

		if again {
			ups = append(ups, vendor.Update{At: at(11, 0), State: "investigating", Text: "It is back."}, vendor.Update{At: at(11, 30), State: "resolved", Text: "Over now."})
		}

		return ups
	}

	rec := func(id string, change func(*vendor.Incident)) vendor.Incident {
		i := vendor.Incident{Page: "status.claude.com", VendorID: id, Title: "Errors " + id, Parts: []string{"claude.ai"}, URL: "https://status.claude.com/incidents/" + id,
			PostedAt: at(10, 0), ResolvedAt: at(10, 40), Updates: posts(true, false), FirstReadAt: now, ReadAt: now}
		change(&i)

		return i
	}

	stated := func(i *vendor.Incident) {
		i.ImpactStart, i.ImpactEnd, i.ImpactFrom, i.ImpactText = at(9, 40), at(10, 20), vendor.FromText, statedLine
	}

	var (
		list    []incident.Incident
		records []vendor.Incident
	)

	add := func(id uint64, name string, record func(*vendor.Incident), change func(*incident.Incident)) {
		i := incident.Incident{ID: id, ServiceID: svc.ID, Service: svc.Slug, ServiceName: svc.Name, Severity: status.Partial,
			StartedAt: at(10, 2), ResolvedAt: at(10, 43), OfficialStartedAt: at(10, 0),
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Errors " + name, VendorID: name, VendorStarted: at(10, 0), MinSuccess: 1,
				DurationSource: incident.DurationRead, Timeline: []incident.Entry{{At: at(10, 2), Text: "Our reading of the page"}}}}
		change(&i)

		if i.Open() {
			i.Current = i.Severity
		}

		i.Summary = incident.Summarise(&i, now)
		list, records = append(list, i), append(records, rec(name, record))
	}

	none := func(*vendor.Incident) {}
	keep := func(*incident.Incident) {}

	total := func(text string) func(*incident.Incident) {
		return func(i *incident.Incident) {
			i.Detail.Timeline = append(i.Detail.Timeline, incident.Entry{At: at(10, 45), Text: "Resolved: the page no longer lists it. Total " + text + "."})
		}
	}

	add(1, "window", stated, total("43 min"))
	add(2, "posted", none, keep)
	add(3, "back", func(i *vendor.Incident) { i.PostedAt = at(8, 30) }, func(i *incident.Incident) { i.Detail.VendorStarted = at(8, 30) })
	add(4, "again", func(i *vendor.Incident) { stated(i); i.ResolvedAt, i.Updates = at(11, 30), posts(true, true) }, func(i *incident.Incident) {
		i.Detail.Periods, i.Detail.ReopenedAt = []incident.Period{{From: at(10, 0), To: at(10, 40)}}, at(11, 0)
		i.ResolvedAt, i.Detail.OfficialResolvedAt, i.Detail.DurationSource = at(11, 30), at(11, 30), incident.DurationPosted
	})
	// Listed as open while its part shows no problem.
	add(5, "green", func(i *vendor.Incident) { i.ResolvedAt, i.Updates = time.Time{}, posts(false, false) }, func(i *incident.Incident) {
		i.ResolvedAt = time.Time{}
	})
	// The page's own end is one its updates contradict: the end is our reading.
	add(6, "contradicted", func(i *vendor.Incident) { i.ResolvedAt, i.Updates = time.Time{}, posts(false, false) }, keep)
	add(7, "long", stated, func(i *incident.Incident) {
		i.Detail.LongRunning, i.Detail.LongRegions, i.Detail.VendorStarted, i.ResolvedAt = true, "Mumbai", at(-24*30, 0), time.Time{}
	})
	add(8, "ours", stated, func(i *incident.Incident) {
		i.Detail = incident.Detail{VendorID: "ours", MinSuccess: 0.4, Timeline: []incident.Entry{{At: at(9, 50), Text: "Our probes see it"}},
			Series: []incident.Point{{At: at(9, 50), Success: 0.4}, {At: at(10, 30), Success: 1}}}
		i.StartedAt, i.ResolvedAt = at(9, 50), at(10, 30)
	})

	// The vendor has rewritten the update that stated the times.
	add(9, "rewritten", func(i *vendor.Incident) { stated(i); i.Updates[1].Text = "This is resolved." }, func(i *incident.Incident) {
		// Stored since its record was found.
		i.Detail.Vendor = &incident.Vendor{Key: "k", Posted: at(10, 0), First: at(10, 0), Resolved: at(10, 40), ImpactStart: at(9, 40), ImpactEnd: at(10, 20)}
		total("40 min")(i)
	})

	w.Vendor.Put(records)
	w.Engine.LoadIncidents(list)

	if n := w.Engine.ApplyVendor(w.Vendor, now, nil); n != len(list) {
		t.Fatalf("%d of %d incidents have their record", n, len(list))
	}

	w.Engine.Build(now)

	for _, c := range []struct {
		id        int
		has, lack []string
	}{
		{1, []string{"started 20 Dec 2026, 09:40 UTC", "ended 20 Dec 2026, 10:20 UTC", ">40 min<", "says people were affected from 09:40 to 10:20 UTC on 20 Dec 2026.",
			statedLine, "The times at the top come from the list of incidents that Anthropic keeps", "The total below, 43 min, comes from our own readings."},
			[]string{"In its words:", "The end is our own reading", "resolved 20 Dec", "(as posted)", "10:43"}},
		{2, []string{"posted 20 Dec 2026, 10:00 UTC", "resolved 20 Dec 2026, 10:40 UTC", ">40 min<", "This was first posted at 10:00 UTC on 20 Dec 2026 and marked resolved at 10:40 UTC", asPostedLine},
			[]string{"people were affected from", "In its words:", "The end is our own reading", "10:43"}},
		{3, []string{"started 20 Dec 2026, 08:30 UTC", "Anthropic gives 08:30 UTC on 20 Dec 2026 as the start and marked it resolved at 10:40 UTC", ">2 h 10 min<"},
			[]string{"first posted at", "posted 20 Dec"}},
		{4, []string{"started 20 Dec 2026, 10:00 UTC", "resolved 20 Dec 2026, 11:30 UTC", "2 periods, 1 h 10 min in all", "Anthropic closed this incident and opened it again. The time it was closed is not counted."},
			[]string{"people were affected from", "In its words:", "The times at the top come from"}},
		{5, []string{"posted 20 Dec 2026, 10:00 UTC", "This was first posted at 10:00 UTC on 20 Dec 2026.", "since the provider first posted it", "Ongoing"},
			[]string{"resolved 20 Dec", "marked"}},
		{6, []string{"posted 20 Dec 2026, 10:00 UTC", "resolved 20 Dec 2026, 10:43 UTC", "The end is our own reading."}, []string{"(as posted)", "marked resolved"}},
		{7, []string{"What Anthropic posted", "20 Nov 2026"}, []string{"people were affected from", "09:40 UTC on 20 Dec"}},
		{8, []string{"started 20 Dec 2026, 09:50 UTC", "resolved 20 Dec 2026, 10:30 UTC", ">40 min<",
			"Anthropic first posted about this at 10:00 UTC on 20 Dec 2026 and marked it resolved at 10:40 UTC on 20 Dec 2026. The times at the top of this page are from our own checks.", "Timeline"},
			[]string{"people were affected from", "How we recorded this", "In its words:"}},
		{9, []string{">40 min<", "says people were affected from 09:40 to 10:20 UTC on 20 Dec 2026.", "In its words:", statedLine}, []string{"The total below"}},
	} {
		body := incidentBody(t, w, c.id)
		mustHave(t, list[c.id-1].Detail.VendorID, body, c.has...)
		mustLack(t, list[c.id-1].Detail.VendorID, body, c.lack...)

		// The vendor's sentence stands once, in its update or by itself.
		if n := strings.Count(body, statedLine); n > 1 {
			t.Errorf("%s: the vendor's sentence stands %d times", list[c.id-1].Detail.VendorID, n)
		}
	}

	// The list gives the same times as the pages.
	rows := do(t, w.incidents, in{}).body
	mustHave(t, "/incidents", rows, "20 Dec 09:40 UTC · 40 min", "20 Dec 10:00 UTC · 40 min", "Posted 20 Dec 10:00 UTC", "20 Dec 08:30 UTC · 2 h 10 min", "2 periods, 1 h 10 min in all")
}

// I123 in docs/INVARIANTS.md: an incident joins another's row only where the
// row says all of it. A service the vendor does not name keeps its own, and so
// does an incident that we measured.
func TestI123NoIncidentIsLostInARow(t *testing.T) {
	t.Parallel()

	w := vendorSite(t)
	now := w.Now()
	cat := w.Config.Get().Catalog
	claude, code := cat.Service("anthropic"), cat.Service("claude-code")
	at := now.Add(-26 * time.Hour)

	mk := func(id uint64, svc uint32, slug, vid string, ours bool) incident.Incident {
		i := incident.Incident{ID: id, ServiceID: svc, Service: slug, ServiceName: slug, Severity: status.Partial, StartedAt: at, ResolvedAt: at.Add(time.Hour),
			OfficialStartedAt: at, Detail: incident.Detail{VendorID: vid, OfficialTitle: "Errors " + vid, Source: incident.SourceOfficial, VendorStarted: at, MinSuccess: 1}}
		if ours {
			i.Detail.Source, i.Detail.OfficialTitle, i.Detail.VendorStarted = "", "", time.Time{}
		}

		return i
	}

	list := []incident.Incident{
		mk(1, claude.ID, "anthropic", "nameless", false), mk(2, code.ID, "claude-code", "nameless", false),
		mk(3, claude.ID, "anthropic", "named", true), mk(4, code.ID, "claude-code", "named", false),
	}

	w.Vendor.Put([]vendor.Incident{
		{Page: "status.claude.com", VendorID: "nameless", Title: "Errors nameless", PostedAt: at, ResolvedAt: at.Add(time.Hour), FirstReadAt: now, ReadAt: now},
		{Page: "status.claude.com", VendorID: "named", Title: "Errors named", Parts: []string{"claude.ai", "Claude Code"}, PostedAt: at, ResolvedAt: at.Add(time.Hour), FirstReadAt: now, ReadAt: now},
	})
	w.Engine.LoadIncidents(list)
	w.Engine.ApplyVendor(w.Vendor, now, nil)
	w.Engine.Build(now)

	body := do(t, w.incidents, in{}).body
	mustHave(t, "/incidents", body, `href="/incidents/1"`, `href="/incidents/2"`, `href="/incidents/3"`, `href="/incidents/4"`)

	// Where the vendor names no part, no other service is said to be hit.
	mustLack(t, "nameless", incidentBody(t, w, 1), "Also affected")

	if n := strings.Count(body, "Also affected Claude Code"); n != 1 {
		t.Errorf("Claude Code is named on %d rows, want 1: the one whose record names it", n)
	}
}
