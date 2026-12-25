package web

import (
	"html"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Of a service with one model call a day, a check of its API server and a
// page: the call is not "right now", the page's word is said once, and our
// checks agree on no more than what they reach.
func TestADailyCallIsSaidAsTheLastOne(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{shipped: true})
	v := *w.Engine.Snapshot().Public().Service("anthropic")
	v.HasUptime = false
	v.Models = append(v.Models[:0:0], v.Models...)

	for i, m := range v.Models {
		c := *m
		c.Status, v.Models[i] = status.Operational, &c
	}

	v.Source, v.Status, v.Measured, v.Reached, v.EndpointOnly = "measured", status.Operational, status.Operational, true, false

	detail := answerDetail(&v, now, false)
	mustHave(t, "the detail", detail, "Our last daily model call to the Claude API got an answer, and its API server answers our checks.")
	mustLack(t, "the detail", detail, "right now")

	if got := verdictAfter(&v, detail).Text; got != "" {
		t.Errorf("said again under the detail: %q", got)
	}

	if got, want := verdictOf(&v).Text, "The official Anthropic status page reports no problem with the Claude API and claude.ai, and our own checks of the Claude API find none."; got != want {
		t.Errorf("verdict = %q, want %q", got, want)
	}

	// A call that failed is not said to have got an answer.
	for _, m := range v.Models {
		m.Status = status.Degraded
	}

	mustLack(t, "after a failed call", answerDetail(&v, now, false), "got an answer")
}

// Between the first green reading and the close, a problem read from the
// page's headline alone is over everywhere, and the page listed no incident.
func TestAGreenReadingEndsAHeadline(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	def := w.Config.Get().Catalog.Service("notion")
	from := now.Add(-3 * time.Hour)
	inc := incident.Incident{
		ID: 911, ServiceID: def.ID, Service: def.Slug, ServiceName: def.Name, Severity: status.Partial, Current: status.Partial,
		StartedAt: from, Detail: incident.Detail{Source: incident.SourceOfficial, AlreadyOpen: true, MinSuccess: 1},
	}
	w.Engine.LoadIncidents([]incident.Incident{inc})
	reads(t, w, now, "notion", probe.OfficialState{State: probe.OfficialOperational, Description: "All good"})

	slug := in{path: map[string]string{"slug": "notion"}}

	page := html.UnescapeString(do(t, w.status, slug).body)
	mustHave(t, "status", page, "Incident just ending:", "is counted from our first reading of it.")
	mustLack(t, "status", page, "Ongoing incident", "still lists an incident")

	down := html.UnescapeString(do(t, w.isDown, slug).body)
	mustHave(t, "is-down", down, "Notion’s status page reports no problem", "to hear when its status changes:")
	mustLack(t, "is-down", down, "still lists an incident", "reports no incidents", "when it recovers")

	// Once closed, the history says that it is over.
	inc.ResolvedAt, inc.Current = now.Add(-time.Hour), status.Operational
	w.Engine.LoadIncidents([]incident.Incident{inc})
	reads(t, w, now, "notion", probe.OfficialState{State: probe.OfficialOperational, Description: "All good"})
	mustHave(t, "outages", html.UnescapeString(do(t, w.outages, slug).body), "It ended on "+inc.ResolvedAt.UTC().Format(stampLayout)+".")
}
