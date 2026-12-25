package web

import (
	"strconv"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An incident read from a provider's page is headed by the provider's own
// title, with their name in the breadcrumb and the line under it, and the
// parts they named in a tile. With no parts there is no tile about them, and
// no tile that only repeats where it came from. An incident that was already
// open keeps our own heading.
func TestAnOfficialIncidentIsHeadedByTheVendorsTitle(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	v := w.Engine.Snapshot().Public().Service("notion")
	start := now.Add(-time.Hour)
	mk := func(id uint64, edit func(*incident.Detail)) string {
		d := incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Slow exports for some workspaces"}
		edit(&d)

		return incidentPage(t, w, now, &incident.Incident{ID: id, ServiceID: v.Def.ID, Service: v.Def.Slug, ServiceName: v.Def.Name,
			Severity: status.Degraded, Current: status.Degraded, StartedAt: start, ResolvedAt: start.Add(20 * time.Minute), Detail: d})
	}

	with := mk(901, func(d *incident.Detail) { d.Parts = []string{"Exports", "API"} })
	mustHave(t, "titled", with,
		`<h1>Slow exports for some workspaces</h1>`,
		`<title>Slow exports for some workspaces`,
		`property="og:title" content="Slow exports for some workspaces`,
		`href="/status/notion"`, "<span>"+v.Def.FullName()+"</span> <span><i>· </i>From the official page</span>",
		"Affected", "Exports, API")

	without := mk(902, func(*incident.Detail) {})
	for name, body := range map[string]string{"with parts": with, "without parts": without} {
		mustLack(t, name, body, `>Official status page<`, `text-mint">From the official page`)
	}

	mustLack(t, "without parts", without, ">Affected<")

	open := mk(903, func(d *incident.Detail) { d.AlreadyOpen = true })
	mustHave(t, "already open", open, "<h1>Slow exports for some workspaces</h1>", alreadyOpenNote)
}

// incidentPage is the page of one incident the engine holds.
func incidentPage(t *testing.T, w *Web, now time.Time, inc *incident.Incident) string {
	t.Helper()

	w.Engine.LoadIncidents([]incident.Incident{*inc})
	w.Engine.Build(now)

	return with(t, w, capsMail, w.incident, map[string]string{"id": strconv.FormatUint(inc.ID, 10)})
}
