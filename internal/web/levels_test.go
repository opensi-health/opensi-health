package web

import (
	"html"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// L1 on the pages: an incident that eased after its first hours is a major
// outage for those alone, on the days, on the page of outages, hour by hour
// and in the month's report.
func TestL1ThePagesGiveEachLevelItsOwnTime(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	def := w.Config.Get().Catalog.Service("notion")
	now := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
	from := now.Add(-14 * time.Hour)

	eased := func(end time.Time) *incident.Incident {
		inc := &incident.Incident{ID: 931, ServiceID: def.ID, Service: def.Slug, ServiceName: def.Name, Severity: status.Major, Current: status.Partial,
			StartedAt: from, ResolvedAt: end, Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Failing requests", VendorStarted: from,
				DurationSource: incident.DurationPosted, MinSuccess: 1, Timeline: []incident.Entry{
					{At: from, Text: "The official status page lists an incident: “Failing requests”."},
					{At: from.Add(210 * time.Minute), Text: "We now show it as a partial outage."},
				}}}

		return inc
	}

	v := numbered(def.ID, def.Slug, status.Partial)
	days := statusDays(v, []*incident.Incident{eased(time.Time{})}, now.Add(-48*time.Hour), now)

	if got, want := days[len(days)-1].Tip, "26 Dec: major outage for 3 h 30 min and partial outage for 10 h 30 min, from the official status page"; got != want {
		t.Errorf("the day says %q, want %q", got, want)
	}

	hours := problemHours([]*incident.Incident{eased(time.Time{})}, def.ID, now)
	for _, h := range hours {
		want := status.NoData

		switch {
		case h.Minutes == 0:
		case h.At.Before(from.Add(210 * time.Minute)):
			want = status.Major
		default:
			want = status.Partial
		}

		if h.Worst != want {
			t.Errorf("the hour from %s is %s, want %s", h.At.Format("15:04"), h.Worst, want)
		}
	}

	rep := reportIncident(v, eased(now), now)
	if rep.LevelLine() != "Major outage at its worst" {
		t.Errorf("the report says %q", rep.LevelLine())
	}
}

// The page of a service's outages does not give the worst level the length of
// the whole incident.
func TestL1TheLastOutageIsNotItsWorstLevelForItsLength(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		open       bool
		want, lack string
	}{
		"over":     {false, "an incident of 3 h (as posted), a major outage at its worst.", "major outage for 3 h"},
		"going on": {true, "so far. We show it as a partial outage now, a major outage at its worst.", "partial outage since"},
	} {
		w, now := site(t)
		def := w.Config.Get().Catalog.Service("notion")
		from := now.Add(-3 * time.Hour)
		inc := incident.Incident{ID: 932, ServiceID: def.ID, Service: def.Slug, ServiceName: def.Name, Severity: status.Major, Current: status.Partial, StartedAt: from, ResolvedAt: now,
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Failing requests", VendorStarted: from, MinSuccess: 1, Impact: probe.ImpactHigher,
				DurationSource: incident.DurationPosted, Timeline: []incident.Entry{{At: from, Text: "The official status page lists an incident: “Failing requests”."}, {At: from.Add(time.Hour), Text: "We now show it as a partial outage."}}}}

		if c.open {
			inc.ResolvedAt = time.Time{}
		}

		w.Engine.LoadIncidents([]incident.Incident{inc})
		w.Engine.Build(now)

		page := html.UnescapeString(do(t, w.outages, in{path: map[string]string{"slug": "notion"}}).body)
		if !strings.Contains(page, c.want) || strings.Contains(page, c.lack) {
			i := max(strings.Index(page, "happening now"), strings.Index(page, "an incident of"), 0)
			t.Errorf("%s: %.300s", name, page[i:])
		}
	}
}
