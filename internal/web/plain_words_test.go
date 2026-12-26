package web

import (
	"html"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An event recorded long after it began is dated in full, says that it was
// open already, and links the page it quotes.
func TestAnEventRecordedLateDoesNotReadAsNew(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	inc := longEvent(910, w.Config.Get().Catalog.Service("aws").ID, now)
	inc.Detail.AlreadyOpen = false
	inc.Detail.Timeline = []incident.Entry{
		{At: inc.StartedAt, Text: "The official status page lists an incident: “" + longTitle + "”. We show it as degraded."},
		{At: inc.StartedAt.Add(2 * time.Minute), Text: "Incident opened: the official status page reported a problem on 2 readings in a row."},
	}

	body := html.UnescapeString(incidentPage(t, w, now, &inc))
	v := w.Engine.Snapshot().Service("aws")

	mustHave(t, "the page", body,
		"already open when we first recorded it on "+inc.StartedAt.UTC().Format("2 Jan 2006"),
		">"+inc.StartedAt.UTC().Format(stampLayout)+"</time>",
		"We recorded it once the page had listed it on 2 readings in a row. It was already open.",
		`<a href="`+v.Def.OfficialPage()+`" rel="noopener nofollow" class="go wraps">The official AWS status page →</a>`)
	mustLack(t, "the page", body, "Incident opened", "Super Intelligence incident ·")

	// One recorded as it began keeps the line.
	now2 := inc.StartedAt
	if got := openedText(&incident.Incident{StartedAt: now2}, "Incident opened: x"); got != "Incident opened: x" {
		t.Errorf("a new incident says %q", got)
	}
}

// The "is it down" page of a service in trouble says once that its page
// reports a problem, since when, and links the incident.
func TestIsItDownLinksTheOpenIncident(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	def := w.Config.Get().Catalog.Service("notion")
	w.Engine.LoadIncidents([]incident.Incident{{
		ID: 911, ServiceID: def.ID, Service: def.Slug, ServiceName: def.Name, Severity: status.Partial, Current: status.Partial,
		StartedAt: now.Add(-3 * time.Hour), Detail: incident.Detail{Source: incident.SourceOfficial, VendorStarted: now.Add(-3 * time.Hour)},
	}})
	reads(t, w, now, "notion", probe.OfficialState{State: probe.OfficialPartial, Description: "Partial outage"})

	body := html.UnescapeString(do(t, w.isDown, in{path: map[string]string{"slug": "notion"}}).body)
	live := section(body, `id="live"`)

	mustHave(t, "the answer", live, `<a href="/incidents/911"><strong>Ongoing incident</strong> since `+now.Add(-3*time.Hour).UTC().Format("2 Jan, 15:04 UTC")+`, 3 h so far. <u>Details →</u></a>`,
		"We show it as a partial outage.")

	if n := strings.Count(live, "reports a problem"); n != 1 {
		t.Errorf("the answer says %d times that the page reports a problem", n)
	}
}

// A service that could hardly set off an alert offers none, and its box says
// why it has no status.
func TestNoAlertIsOfferedForAPageThatMonitorsNothing(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	w.Caps = capsMail
	reads(t, w, now, "smithery", probe.OfficialState{State: probe.OfficialUnknown, Unmonitored: true, Description: "none"})

	slug := in{path: map[string]string{"slug": "smithery"}}
	for name, body := range map[string]string{"status": do(t, w.status, slug).body, "is it down": do(t, w.isDown, slug).body} {
		body = html.UnescapeString(body)
		mustLack(t, name, body, "Alert me about", "Turn on alerts", "service=smithery")
		mustHave(t, name, body, "We would see a problem only if Smithery posts one there itself.")
	}

	list := squeeze(html.UnescapeString(do(t, w.tools, in{}).body))
	mustHave(t, "/tools", list, "Smithery is listed without a status: its page gives none.", "Its page gives no status · ")
}

// The line under a category's heading counts its pages and names a check of
// ours only where one of its services has one.
func TestACategoryNamesOnlyTheChecksItHas(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s, cost := w.Engine.Snapshot().Public(), w.Config.Get().Cost

	for _, c := range catalog.Categories {
		lead, own := categoryLead(s, cost, c)

		has := false
		for _, v := range listed(s) {
			has = has || v.Def.Category == c && (v.Reached || callers(s, cost)[v])
		}

		if own != has || strings.Contains(lead, "we also check") != has && !strings.Contains(lead, "We call") {
			t.Errorf("%s: %q names a check of ours: %v, want %v", c, lead, own, has)
		}

		if !strings.HasPrefix(lead, "We read ") || !strings.HasSuffix(lead, ".") || strings.Contains(lead, "  ") {
			t.Errorf("%s: %q", c, lead)
		}
	}
}

// An incident that began before the month and was open in it is no incident
// of the report, and its row says so.
func TestAReportNotesAnOlderOpenIncident(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	began := time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)

	v := svc("cloudflare", "Cloudflare", "Cloudflare", catalog.CatInfra, status.Operational)
	v.Def.ID, v.HasO = 1, true

	row := func(incs ...*incident.Incident) ReportRow {
		incs = append(incs, &incident.Incident{ID: 9, ServiceID: 1, Severity: status.Degraded, StartedAt: now.Add(-48 * time.Hour), ResolvedAt: now.Add(-47 * time.Hour)})

		return worstRow(t, v, incs, "2026-12", now)
	}

	older := &incident.Incident{ID: 1, ServiceID: 1, Severity: status.Degraded, StartedAt: began}
	if r := row(older); r.Earlier != "1 older incident open since 10 Nov 2026, not counted here" || r.Incidents != 1 {
		t.Errorf("open: %+v", r)
	}

	closed := *older
	closed.ResolvedAt = time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	if r := row(&closed); r.Earlier != "1 older incident from 10 Nov 2026 to 2 Dec 2026, not counted here" {
		t.Errorf("closed in the month: %q", r.Earlier)
	}

	closed.ResolvedAt = began.Add(time.Hour)
	if r := row(&closed); r.Earlier != "" {
		t.Errorf("closed before the month: %q", r.Earlier)
	}

	watched := *older
	watched.Detail.AlreadyOpen = true

	if r := row(&watched); r.Earlier != "1 older incident already open on 10 Nov 2026, not counted here" {
		t.Errorf("already open, no start: %q", r.Earlier)
	}

	watched.Detail.VendorStarted = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	if r := row(&watched); r.Earlier != "1 older incident open since 1 Oct 2026, not counted here" {
		t.Errorf("already open, provider's start: %q", r.Earlier)
	}
}

// The badge on a page has the word that the badge image has.
func TestTheBadgePreviewSaysWhatTheBadgeSays(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, slug := range []string{"gemini-api", "openai"} {
		v := w.Engine.Snapshot().Service(slug)
		body := do(t, w.status, in{path: map[string]string{"slug": slug}}).body

		mustHave(t, slug, body, `<div class="badge-is"><span>`+badgeLabel(v)+`</span>`)
		mustHave(t, slug+" image", badgeOf(t, w, slug), ">"+badgeLabel(v)+"</text>")
	}

	mustHave(t, "the Gemini app", do(t, w.status, in{path: map[string]string{"slug": "gemini-api"}}).body,
		`<a href="/is-gemini-api-down">Is the Gemini API down right now? →</a>`)
}

// A past outage of a service that the list above it does not hold says why.
func TestAPastOutageOutsideTheListSaysWhy(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	const why = "It is not in the list above"

	for _, u := range s.Impact() {
		for _, x := range pastOutages(s, u) {
			in := false
			for _, l := range u.Links {
				in = in || l.Service == x.Service
			}

			if strings.Contains(x.Text, why) == in {
				t.Errorf("%s: %q, in the list: %v", u.Slug, x.Text, in)
			}
		}
	}
}

// Only a service we check can be seen in trouble before its page says so.
func TestAnOutagePagePromisesAFirstLookOnlyWhereWeCheck(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	for _, p := range familyPaths(w, "/outages/") {
		v := w.Engine.Snapshot().Public().Service(strings.TrimPrefix(p, "/outages/"))
		text := page(t, w, p)

		if strings.Contains(text, "whether we saw it before") && measuredHow(v) == howNone {
			t.Errorf("%s promises what no check of ours can see", p)
		}
	}
}
