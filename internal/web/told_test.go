package web

import (
	"html"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// failing gives the one Claude model we call three failed calls.
func failing(w *Web, now time.Time) {
	for _, x := range w.Config.Get().Catalog.Service("anthropic").Monitors {
		if x.Mode == catalog.ModeInference && x.Target == "claude-haiku-5-5" {
			for i := range 3 {
				w.Engine.Ingest(probe.Result{MonitorID: x.ID, At: now.Add(time.Duration(i-3) * time.Second), Region: "bom", Class: probe.ServerError})
			}
		}
	}
}

// Where only the calls to one model fail, the card of our checks does not say
// that the endpoint checks do.
func TestTheCardNamesTheCallsThatFail(t *testing.T) {
	t.Parallel()

	w, now := seoSiteFrom(t, fixture{shipped: true})
	failing(w, now)
	w.Engine.Build(now)

	page := squeeze(html.UnescapeString(fetch(t, w, "/is-claude-down").body))
	mustHave(t, "is-claude-down", page, "Our calls to Claude Haiku 5.5 failing")
	mustLack(t, "is-claude-down", page, "Endpoint checks failing")
}

// A page that lists no incident is not said to still list one, whatever is
// open here.
func TestAPageThatListsNothingIsNotSaidToListOne(t *testing.T) {
	t.Parallel()

	// The same incident is open on two sites whose pages were last read with
	// it on their list, and without it.
	read := func(listed bool) string {
		w, now := seoSiteFrom(t, fixture{shipped: true})
		def := w.Config.Get().Catalog.Service("anthropic")
		w.Engine.LoadIncidents([]incident.Incident{{
			ID: 912, ServiceID: def.ID, Service: def.Slug, ServiceName: def.Name, Severity: status.Partial, Current: status.Partial,
			StartedAt: now.Add(-time.Hour),
			Detail:    incident.Detail{Source: incident.SourceOfficial, VendorID: "x1", OfficialTitle: "API errors", MinSuccess: 1},
		}})

		st := probe.OfficialState{State: probe.OfficialOperational, Description: "All good", Listed: true}
		if listed {
			st.Notices = probe.PackNotices([]probe.Notice{{ID: "x1", Title: "API errors", Started: now.Add(-time.Hour)}})
		}

		failing(w, now)
		reads(t, w, now, "anthropic", st)

		slug := in{path: map[string]string{"slug": "anthropic"}}
		page := fetch(t, w, "/status/anthropic").body + fetch(t, w, "/is-claude-down").body +
			fetch(t, w, "/incidents/912").body + do(t, w.rssService, slug).body

		return html.UnescapeString(page)
	}

	mustHave(t, "while it is listed", read(true), "still lists an incident")
	mustLack(t, "once it is not", read(false), "still lists an incident", "Still lists an incident", "incident still listed", "status page lists an incident")
}

// The one model we call is the only one we call directly where a gateway
// serves another of the provider's.
func TestAGatewayCallIsNotLeftOut(t *testing.T) {
	t.Parallel()

	v := svc("anthropic", "Anthropic", "", catalog.CatLLM, status.Partial)
	v.OneModel, v.Source, v.Measured = true, engine.SourceMeasured, status.Partial
	v.Models = []*engine.Model{
		{Monitor: &catalog.Monitor{ID: 1, Mode: catalog.ModeInference}, Name: "Claude Haiku 5.5", Status: status.Partial},
		{Monitor: &catalog.Monitor{ID: 2, Mode: catalog.ModeInference}, Name: "Claude Haiku 4.5", Status: status.Operational, Via: "OpenRouter"},
	}

	got := answerDetail(v, time.Now(), false)
	if !strings.Contains(got, "It is the only Anthropic model we call directly.") {
		t.Errorf("detail = %q", got)
	}

	v.Official = status.Partial
	v.Models[0].Status, v.Measured = status.Operational, status.Operational

	if got := verdictOf(v).Text; !strings.Contains(got, "the only model we call directly") {
		t.Errorf("verdict = %q", got)
	}
}

// An incident of a problem the status page had before us says so, and claims no
// lead though the page posted it again after ours opened.
func TestAProblemThePageHadFirstClaimsNoLead(t *testing.T) {
	at := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	inc := &incident.Incident{StartedAt: at, Detail: incident.Detail{PageFirst: true}}

	for _, posted := range []time.Time{{}, at.Add(9 * time.Minute)} {
		inc.OfficialStartedAt = posted

		if got := LeadNote(inc); got != "Official page was first" || LeadMinutes(inc) != 0 {
			t.Errorf("posted %v: %q, %d min", posted, got, LeadMinutes(inc))
		}
	}
}
