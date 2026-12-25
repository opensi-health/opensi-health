package web

import (
	"html"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/vendor"
)

// The incidents of the test, as our readings of Anthropic's page recorded
// them in December 2026.
const (
	mythos     = 9001 // Anthropic, 15:29 to 15:59
	mythosCode = 9002 // the same one, on Claude Code, 15:30 to 15:34
	apple      = 9003 // "sign in with Apple", open for three days
	msAddIn    = 9004 // a product Anthropic's entry does not cover
	postedOnly = 9005 // 11 Dec: made one whose vendor gives no time of impact
)

// vendorSite is the site on 22 December 2026 with those incidents and the
// list Anthropic's page gave that day.
func vendorSite(t *testing.T) *Web {
	t.Helper()

	w, _ := siteFrom(t, fixture{silent: []string{"anthropic", "claude-code"}})
	now := time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC)
	w.Now = func() time.Time { return now }

	cat := w.Config.Get().Catalog
	claude, code := cat.Service("anthropic"), cat.Service("claude-code")

	at := func(s string) time.Time {
		v, err := time.Parse("2006-01-02 15:04:05", s)
		if err != nil {
			t.Fatal(err)
		}

		return v
	}

	mk := func(id uint64, svc uint32, slug, name, title, from, to, vendorStart string, sev status.Status) incident.Incident {
		i := incident.Incident{
			ID: id, ServiceID: svc, Service: slug, ServiceName: name, Severity: sev, Current: sev,
			StartedAt: at(from), ResolvedAt: at(to), OfficialStartedAt: at(vendorStart),
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: title, VendorStarted: at(vendorStart),
				DurationSource: incident.DurationPosted, Timeline: []incident.Entry{{At: at(from), Text: "Our reading of the page"}}},
		}
		i.Summary = incident.Summarise(&i, now)

		return i
	}

	const big = "Elevated errors for Claude Mythos 5.2 and Claude Fable 5.2"

	other := mk(msAddIn, claude.ID, "anthropic", claude.Name, "Claude for Microsoft 365 add-in missing for some users",
		"2026-11-24 00:12:00", "2026-11-30 20:46:00", "2026-11-24 00:10:40", status.Degraded)
	other.Detail.Other = "Anthropic"

	w.Engine.LoadIncidents([]incident.Incident{
		mk(mythos, claude.ID, "anthropic", claude.Name, big, "2026-12-18 15:29:00", "2026-12-18 15:59:30", "2026-12-18 15:27:46", status.Partial),
		mk(mythosCode, code.ID, "claude-code", code.Name, big, "2026-12-18 15:30:00", "2026-12-18 15:34:00", "2026-12-18 15:27:46", status.Partial),
		mk(apple, claude.ID, "anthropic", claude.Name, "Some users unable to sign in with Apple on the Claude iOS app",
			"2026-12-19 17:57:00", "2026-12-21 16:38:00", "2026-12-19 17:55:43", status.Degraded),
		mk(postedOnly, claude.ID, "anthropic", claude.Name, "Elevated errors for Claude Fable 5.2, Claude Mythos 5.2 and Claude Opus 5.5 fast mode",
			"2026-12-11 00:51:00", "2026-12-11 01:18:00", "2026-12-11 00:49:32", status.Partial),
		other,
	})

	body, err := os.ReadFile("../vendor/testdata/claude_incidents.json")
	if err != nil {
		t.Fatal(err)
	}

	list, err := vendor.Parse("statuspage", body, "status.claude.com", "https://status.claude.com", now)
	if err != nil {
		t.Fatal(err)
	}

	// The real one states its times. Without that sentence it is one of the
	// many that do not.
	for n := range list {
		if list[n].VendorID == "ny2cxjf1b0hr" {
			list[n].ImpactStart, list[n].ImpactEnd, list[n].ImpactFrom, list[n].ImpactText = time.Time{}, time.Time{}, "", ""
		}
	}

	w.Vendor = &vendor.Book{}
	w.Vendor.Put(list)

	if n := w.Engine.ApplyVendor(w.Vendor, now, nil); n != 5 {
		t.Fatalf("%d incidents found their record, want 5", n)
	}

	w.Engine.Build(now)

	return w
}

func incidentBody(t *testing.T, w *Web, id int) string {
	t.Helper()

	o := do(t, w.incident, in{path: map[string]string{"id": strconv.Itoa(id)}})
	if o.code != 200 {
		t.Fatalf("incident %d: %d", id, o.code)
	}

	return html.UnescapeString(o.body)
}

// I121 and I122 in docs/INVARIANTS.md: an incident's page tells it as the
// vendor does: every update in its words with its time, a link to it at the
// vendor, and the time people were affected as the vendor states it.
func TestI121AnIncidentPageTellsItAsTheVendorDid(t *testing.T) {
	w := vendorSite(t)

	for _, id := range []int{mythos, mythosCode} {
		body := incidentBody(t, w, id)

		mustHave(t, "incident "+strconv.Itoa(id), body,
			"What Anthropic posted",
			"Anthropic says people were affected from 15:08 to 15:27 UTC on 18 Dec 2026.",
			`href="https://status.claude.com/incidents/2bh29nlrjdcv"`, "See this incident on status.claude.com",
			"How we recorded this", "Our reading of the page",
			">19 min<", "ended 18 Dec 2026, 15:27 UTC",
			`<q class="vendor-quote">`)

		if n := strings.Count(body, "<li>\n<p class=\"line tight\">"); n != 3 {
			t.Errorf("incident %d shows %d of the vendor's 3 updates", id, n)
		}

		// The figures our readings gave are gone from the head of the page.
		mustLack(t, "incident "+strconv.Itoa(id), body, "30 min", ">4 min<", "marked it resolved.</small>")
	}

	// An earlier update of this one says that something "still" fails: its
	// window is not read, and the times are the posting times.
	sso := incidentBody(t, w, apple)
	mustHave(t, "sign in with Apple", sso, "These are the times Anthropic posted, not when people were affected.")
	mustLack(t, "sign in with Apple", sso, "people were affected from")
}

// I122 in docs/INVARIANTS.md: where the vendor does not say when people were
// affected, the times are its posting times, and the page says so.
func TestI122APostingTimeIsCalledOne(t *testing.T) {
	body := incidentBody(t, vendorSite(t), postedOnly)

	mustHave(t, "posted only", body,
		"This was first posted at 00:49 UTC on 11 Dec 2026 and marked resolved at 01:17 UTC on 11 Dec 2026.",
		"These are the times Anthropic posted, not when people were affected.",
		"posted 11 Dec 2026, 00:49 UTC", "resolved 11 Dec 2026, 01:17 UTC", asPostedLine)
	mustLack(t, "posted only", body, "people were affected from")
}

// I123 in docs/INVARIANTS.md: one incident of a vendor is one row and one
// record for every service it touched, and each page names the others.
func TestI123OneVendorIncidentIsOneRowForEveryService(t *testing.T) {
	w := vendorSite(t)

	mustHave(t, "Anthropic's", incidentBody(t, w, mythos), `Also affected <a href="/status/claude-code">Claude Code</a>`)
	mustHave(t, "Claude Code's", incidentBody(t, w, mythosCode), `Also affected <a href="/status/anthropic">Anthropic`)
	mustLack(t, "one part only", incidentBody(t, w, apple), "Also affected")
	mustLack(t, "another product's", incidentBody(t, w, msAddIn), "Also affected")

	list := do(t, w.incidents, in{}).body
	if a, c := strings.Contains(list, `href="/incidents/9001"`), strings.Contains(list, `href="/incidents/9002"`); !a || c {
		t.Errorf("the list links Anthropic's %v and Claude Code's %v, want the first alone", a, c)
	}

	mustHave(t, "/incidents", list, "Also affected Claude Code", "18 Dec 15:08 UTC · 19 min")

	// Asked for Claude Code, the row is its own.
	code := do(t, w.incidents, in{query: map[string]string{"service": "claude-code"}}).body
	mustHave(t, "/incidents?service=claude-code", code, `href="/incidents/9002"`, "Also affected Anthropic")
	mustLack(t, "/incidents?service=claude-code", code, `href="/incidents/9001"`, `href="/incidents/9003"`)
}

// The list is grouped by the day each incident began by the vendor's record,
// newest first.
func TestTheIncidentListIsGroupedByDay(t *testing.T) {
	body := do(t, vendorSite(t).incidents, in{}).body

	last := -1

	for _, want := range []string{
		`<time datetime="2026-12-19">Sat 19 Dec 2026</time>`, `href="/incidents/9003"`,
		`<time datetime="2026-12-18">Fri 18 Dec 2026</time>`, `href="/incidents/9001"`,
		`<time datetime="2026-12-11">Fri 11 Dec 2026</time>`, `href="/incidents/9005"`,
		`<time datetime="2026-11-24">Tue 24 Nov 2026</time>`, `href="/incidents/9004"`,
	} {
		at := strings.Index(body, want)
		if at <= last {
			t.Errorf("%q is at %d, want it after %d", want, at, last)
		}

		last = at
	}

	if n := strings.Count(body, `<time datetime="2026-12-18">`); n != 1 {
		t.Errorf("18 December has %d headings", n)
	}
}

func TestTheIncidentListIsFiltered(t *testing.T) {
	w := vendorSite(t)

	for _, c := range []struct {
		query    string
		has, not []int
	}{
		{"service=anthropic", []int{mythos, apple, postedOnly}, []int{mythosCode, msAddIn}},
		{"category=coding", []int{mythosCode}, []int{mythos, apple, postedOnly, msAddIn}},
		{"severity=partial", []int{mythos, postedOnly}, []int{apple, msAddIn}},
		{"severity=degraded&service=anthropic", []int{apple}, []int{mythos, postedOnly}},
		{"from=2026-12-12", []int{mythos, apple}, []int{postedOnly, msAddIn}},
		{"to=2026-12-11", []int{postedOnly, msAddIn}, []int{mythos, apple}},
		// One that lasted over the day asked for is shown.
		{"from=2026-11-26&to=2026-11-26", []int{msAddIn}, []int{mythos, apple, postedOnly}},
		{"from=2026-12-20&to=2026-12-20", []int{apple}, []int{mythos, postedOnly, msAddIn}},
		{"from=2026-12-20&to=2026-12-18", []int{mythos, apple}, []int{postedOnly, msAddIn}},
	} {
		q, err := url.ParseQuery(c.query)
		if err != nil {
			t.Fatal(err)
		}

		flat := map[string]string{}
		for k := range q {
			flat[k] = q.Get(k)
		}

		body := do(t, w.incidents, in{query: flat}).body

		for _, id := range c.has {
			mustHave(t, c.query, body, `href="/incidents/`+strconv.Itoa(id)+`"`)
		}

		for _, id := range c.not {
			mustLack(t, c.query, body, `href="/incidents/`+strconv.Itoa(id)+`"`)
		}

		// A view of the list, not a page of its own.
		mustHave(t, c.query, body, `content="noindex`, `property="og:url" content="https://opensi.health/incidents"`, "Clear filters")
	}

	mustHave(t, "nothing found", do(t, w.incidents, in{query: map[string]string{"service": "claude-code", "severity": "degraded"}}).body,
		"No past incident matches these filters.")
}

// A value the list does not know changes nothing: neither the page nor the
// number of copies the cache holds.
func TestAnUnknownFilterIsIgnored(t *testing.T) {
	w := vendorSite(t)
	s := w.Engine.Snapshot().Public()

	for _, q := range []url.Values{
		{"service": {"nobody"}}, {"category": {"x"}}, {"severity": {"operational"}}, {"from": {"yesterday"}},
		{"from": {"2019-01-01"}}, {"to": {"2030-01-01"}}, {"utm": {"1"}},
	} {
		if f := filterOf(q, s, w.Now()); f.Any() || f.address(1) != "/incidents" {
			t.Errorf("%v: filter %+v, address %q", q, f, f.address(1))
		}
	}

	if got := filterOf(url.Values{"to": {"2026-12-18"}, "severity": {"major"}}, s, w.Now()).address(2); got != "/incidents?page=2&severity=major&to=2026-12-18" {
		t.Errorf("address %q", got)
	}
}

// Two services' incidents that are one row count once for the later pages
// of the list, in the sitemap as on the page.
func TestTheSitemapCountsASharedIncidentOnce(t *testing.T) {
	w := vendorSite(t)
	cat, now := w.Config.Get().Catalog, w.Now()

	var (
		list    []incident.Incident
		records []vendor.Incident
	)

	// More than a page of incidents by the number of services, and one page
	// by the number of the vendor's.
	for n := range uint64(ListPage * 3 / 4) {
		key := "s" + strconv.FormatUint(n, 10)
		at := now.Add(-time.Duration(n+1) * 24 * time.Hour / 2)
		title := "Errors, case " + key

		records = append(records, vendor.Incident{Page: "status.claude.com", VendorID: key, Title: title, Parts: []string{"claude.ai", "Claude Code"},
			PostedAt: at, ResolvedAt: at.Add(time.Hour), FirstReadAt: now, ReadAt: now})

		for i, slug := range []string{"anthropic", "claude-code"} {
			svc := cat.Service(slug)
			list = append(list, incident.Incident{ID: 100 + 2*n + uint64(i), ServiceID: svc.ID, Service: slug, ServiceName: svc.Name, Severity: status.Partial, Current: status.Partial,
				StartedAt: at.Add(time.Minute), ResolvedAt: at.Add(time.Hour), OfficialStartedAt: at,
				Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: title, VendorStarted: at}})
		}
	}

	w.Vendor.Put(records)
	w.Engine.LoadIncidents(list)
	w.Engine.ApplyVendor(w.Vendor, now, nil)
	w.Engine.Build(now)

	if o := do(t, w.incidents, in{query: map[string]string{"page": "2"}}); o.code != 404 {
		t.Fatalf("page 2 answers %d, want none", o.code)
	}

	mustLack(t, "sitemap", do(t, w.sitemap, in{}).body, "/incidents?page=2")
}

// The other services are looked up for the rows a page shows, on every page
// of the list, and the services' status pages once for a catalog.
func TestTheRowsOfEachPageNameTheOtherServices(t *testing.T) {
	w := vendorSite(t)
	cat, now := w.Config.Get().Catalog, w.Now()
	svc := cat.Service("anthropic")

	var (
		list    []incident.Incident
		records []vendor.Incident
	)

	for n := range uint64(ListPage + 5) {
		key := "s" + strconv.FormatUint(n, 10)
		at := now.Add(-time.Duration(n+1) * 24 * time.Hour)

		records = append(records, vendor.Incident{Page: "status.claude.com", VendorID: key, Title: "Errors " + key, Parts: []string{"claude.ai", "Claude Code"},
			PostedAt: at, ResolvedAt: at.Add(time.Hour), FirstReadAt: now, ReadAt: now})
		list = append(list, incident.Incident{ID: 100 + n, ServiceID: svc.ID, Service: "anthropic", ServiceName: svc.Name, Severity: status.Partial,
			StartedAt: at.Add(time.Minute), ResolvedAt: at.Add(time.Hour), OfficialStartedAt: at,
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Errors " + key, VendorID: key, VendorStarted: at}})
	}

	// The other service is on the site for one of them.
	code := cat.Service("claude-code")
	one := list[0]
	one.ID, one.ServiceID, one.Service, one.ServiceName = 500, code.ID, "claude-code", code.Name

	w.Vendor.Put(records)
	w.Engine.LoadIncidents(append(list, one))
	w.Engine.ApplyVendor(w.Vendor, now, nil)
	w.Engine.Build(now)

	for page, want := range map[string]int{"1": ListPage, "2": 5} {
		body := do(t, w.incidents, in{query: map[string]string{"page": page}}).body
		if n := strings.Count(body, "Also affected Claude Code"); n != want {
			t.Errorf("page %s names Claude Code on %d rows, want %d", page, n, want)
		}
	}

	s := w.Engine.Snapshot().Public()
	for _, r := range w.listRows(s, listFilter{}, now) {
		if r.Also != nil {
			t.Fatal("the services are looked up for rows that no page shows")
		}
	}

	hosts := w.pageHosts(s)
	hosts[0] = "kept"

	if w.pageHosts(s)[0] != "kept" {
		t.Error("the status pages are worked out again for the same catalog")
	}
}
