package api

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I122 in docs/INVARIANTS.md: the data API gives the start, the end and the
// length the pages give, for an incident with a stated window, one with the
// list's times alone and one of ours.
func TestI122TheDataAPIGivesThePagesTimes(t *testing.T) {
	f := newFixture(t)
	at := func(m int) time.Time { return now.Add(time.Duration(m-600) * time.Minute) }

	official := func(change func(*incident.Incident)) *incident.Incident {
		i := &incident.Incident{ID: 1, Service: "acme", ServiceName: "Acme", Severity: status.Partial, StartedAt: at(2), ResolvedAt: at(43),
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "API errors", VendorStarted: at(0), MinSuccess: 1, DurationSource: incident.DurationRead}}
		change(i)

		return i
	}

	listed := incident.Vendor{Key: "p/1", Posted: at(0), First: at(0), Resolved: at(40)}
	stated := listed
	stated.ImpactStart, stated.ImpactEnd = at(-20), at(20)

	for name, c := range map[string]struct {
		i        *incident.Incident
		from, to time.Time
		words    string
	}{
		"a stated window":       {official(func(i *incident.Incident) { i.SetVendor(stated, now) }), at(-20), at(20), "40 min"},
		"the times of the list": {official(func(i *incident.Incident) { i.SetVendor(listed, now) }), at(0), at(40), "40 min"},
		"our own": {official(func(i *incident.Incident) {
			i.Detail = incident.Detail{MinSuccess: 0.4}
			i.StartedAt, i.ResolvedAt = at(0), at(40)
			i.Summary = "Acme had a partial outage; the incident lasted 40 min."
		}), at(0), at(40), "40 min"},
	} {
		got := f.incidentJSON(c.i)
		if !got.StartedAt.Equal(c.from) || got.ResolvedAt == nil || !got.ResolvedAt.Equal(c.to) || !strings.Contains(got.Summary, c.words) {
			t.Errorf("%s: %v to %v, %q", name, got.StartedAt, got.ResolvedAt, got.Summary)
		}
	}
}
