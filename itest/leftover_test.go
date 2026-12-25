//go:build integration

package itest

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// gone is a service that left the catalog: the app of a provider that is now
// one service. Its rows are still in the database.
type gone struct {
	slug, name, kind, target string
	provider                 string // the service its name now belongs to
}

var leftApps = []gone{
	{"chatgpt", "ChatGPT", catalog.KindOfficial, "https://status.openai.com/api/v2/summary.json", "openai"},
	{"claude", "Claude", catalog.KindOfficial, "https://status.claude.com/api/v2/summary.json#component=claude.ai", "anthropic"},
	{"perplexity", "Perplexity", catalog.KindOfficial, "https://status.perplexity.com/api/v2/summary.json", "perplexity-api"},
	{"gemini", "Gemini", catalog.KindHTTP, "https://gemini.google.com/", "gemini-api"},
}

// leftover is how many rows of the services that left the catalog each table
// holds. It is compared before and after a boot: nothing may be deleted.
func leftover(t *testing.T, db *sql.DB, services, monitors string) map[string]int {
	t.Helper()

	return map[string]int{
		"services":        count(t, db, `SELECT COUNT(*) FROM services WHERE id IN (`+services+`)`),
		"monitors":        count(t, db, `SELECT COUNT(*) FROM monitors WHERE id IN (`+monitors+`)`),
		"probes":          count(t, db, `SELECT COUNT(*) FROM probes WHERE monitor_id IN (`+monitors+`)`),
		"rollups":         count(t, db, `SELECT COUNT(*) FROM rollups WHERE monitor_id IN (`+monitors+`)`),
		"incidents":       count(t, db, `SELECT COUNT(*) FROM incidents WHERE service_id IN (`+services+`)`),
		"open incidents":  count(t, db, `SELECT COUNT(*) FROM incidents WHERE resolved_at IS NULL AND service_id IN (`+services+`)`),
		"official_events": count(t, db, `SELECT COUNT(*) FROM official_events WHERE service IN ('chatgpt','claude','perplexity','gemini')`),
		"crowd_reports":   count(t, db, `SELECT COUNT(*) FROM crowd_reports WHERE service_id IN (`+services+`)`),
		"waitlist":        count(t, db, `SELECT COUNT(*) FROM waitlist WHERE service = 'chatgpt'`),
	}
}

// The production database holds rows of the four apps that were services of
// their own before a provider became one service: services, monitors, probes,
// rollups, incidents, vendor incidents, problem reports and a waitlist row.
// The binary boots on them, shows none of it anywhere, and deletes nothing.
// The app's name still leads to its provider.
func TestBootWithRowsOfServicesThatLeftTheCatalog(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	now := time.Now().UTC()
	hour := now.Truncate(time.Hour)

	exec := func(q string, args ...any) {
		t.Helper()

		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", strings.Fields(q)[2], err)
		}
	}

	var (
		serviceIDs, monitorIDs []string
		ghosts                 []uint64 // incident IDs that must be shown nowhere
	)

	// history writes what a monitor leaves behind: raw results, a day of
	// minutes with failures in it, hours and days.
	history := func(monitor uint32) {
		for i := 1; i <= 30; i++ {
			exec(`INSERT INTO probes (monitor_id, at, region, class, ttft_ms, total_ms, http) VALUES (?,?,?,?,?,?,?)`,
				monitor, sqlTime(now.Add(-time.Duration(i)*time.Minute)), "bom", 0, nil, 300, 200)
			exec(`INSERT INTO rollups (monitor_id, grain, bucket, n, ok, total_p50_ms, total_p95_ms, total_p99_ms) VALUES (?,?,?,?,?,?,?,?)`,
				monitor, "1m", sqlTime(now.Truncate(time.Minute).Add(-time.Duration(i)*time.Minute)), 1, i%2, 300, 300, 300)
		}

		for i := 1; i <= 6; i++ {
			exec(`INSERT INTO rollups (monitor_id, grain, bucket, n, ok, total_p50_ms, total_p95_ms, total_p99_ms) VALUES (?,?,?,?,?,?,?,?)`,
				monitor, "1h", sqlTime(hour.Add(-time.Duration(i)*time.Hour)), 60, 30, 300, 300, 300)
		}

		exec(`INSERT INTO rollups (monitor_id, grain, bucket, n, ok, total_p50_ms, total_p95_ms, total_p99_ms) VALUES (?,?,?,?,?,?,?,?)`,
			monitor, "1d", sqlTime(now.Truncate(24*time.Hour).Add(-24*time.Hour)), 1440, 700, 300, 300, 300)
	}

	for i, g := range leftApps {
		svc := catalog.Hash("service", g.slug)
		mon := catalog.Hash("monitor", g.slug, g.kind, g.kind, g.target)

		serviceIDs = append(serviceIDs, fmt.Sprint(svc))
		monitorIDs = append(monitorIDs, fmt.Sprint(mon))

		exec(`INSERT INTO services (id, slug, name, category, official_url, enabled) VALUES (?,?,?,?,?,1)`, svc, g.slug, g.name, "app", "")
		exec(`INSERT INTO monitors (id, service_id, kind, target, tier, every_s, enabled) VALUES (?,?,?,?,?,?,1)`, mon, svc, g.kind, g.target, g.kind, 120)
		history(mon)

		// One incident that is over and one that was open when the service
		// left the catalog.
		over, open := uint64(900000+i*10), uint64(900001+i*10)
		ghosts = append(ghosts, over, open)

		exec(`INSERT INTO incidents (id, service_id, severity, started_at, resolved_at, summary, affected) VALUES (?,?,?,?,?,?,?)`,
			over, svc, 2, sqlTime(now.Add(-5*time.Hour)), sqlTime(now.Add(-4*time.Hour)), "Ghost incident of "+g.name, "{}")
		exec(`INSERT INTO incidents (id, service_id, severity, started_at, resolved_at, summary, affected) VALUES (?,?,?,?,?,?,?)`,
			open, svc, 3, sqlTime(now.Add(-20*time.Minute)), nil, "Open ghost incident of "+g.name, "{}")

		exec(`INSERT INTO official_events (service, state, title, started, resolved) VALUES (?,?,?,?,NULL)`,
			g.slug, "major_outage", "Ghost vendor incident of "+g.name, sqlTime(now.Add(-20*time.Minute)))
		exec(`INSERT INTO crowd_reports (service_id, bucket, n) VALUES (?,?,?)`, svc, sqlTime(now.Truncate(10*time.Minute)), 40)
	}

	// The monitor of a status-page component that the provider no longer
	// reads on its own: it left the catalog, its service did not.
	anthropic := catalog.Hash("service", "anthropic")
	component := catalog.Hash("monitor", "anthropic", catalog.KindOfficial, catalog.ModeOfficial,
		"https://status.claude.com/api/v2/summary.json#component=Claude%20API%20(api.anthropic.com)")

	exec(`INSERT INTO services (id, slug, name, category, official_url, enabled) VALUES (?,?,?,?,?,1)`, anthropic, "anthropic", "Anthropic", "llm-api", "")
	exec(`INSERT INTO monitors (id, service_id, kind, target, tier, every_s, enabled) VALUES (?,?,?,?,?,?,1)`,
		component, anthropic, catalog.KindOfficial, "https://status.claude.com/api/v2/summary.json#component=Claude%20API%20(api.anthropic.com)", "official", 120)
	history(component)

	monitorIDs = append(monitorIDs, fmt.Sprint(component))

	// An incident of a service that is in the catalog. It must be shown:
	// without it "no ghost on the page" would also hold for a page that
	// shows no incident at all.
	const kept = uint64(900900)

	exec(`INSERT INTO incidents (id, service_id, severity, started_at, resolved_at, summary, affected) VALUES (?,?,?,?,?,?,?)`,
		kept, catalog.Hash("service", "openai"), 2, sqlTime(now.Add(-3*time.Hour)), sqlTime(now.Add(-2*time.Hour)), "An incident of a service in the catalog", "{}")

	exec(`INSERT INTO waitlist (email, feature, source, service, created_at) VALUES (?,?,?,?,?)`,
		"ghost@example.com", "alerts", "/is-{id}-down", "chatgpt", sqlTime(now.Add(-24*time.Hour)))

	services, monitors := strings.Join(serviceIDs, ","), strings.Join(monitorIDs, ",")
	before := leftover(t, db, services, monitors)

	for table, n := range before {
		if n == 0 {
			t.Fatalf("the fixture has no leftover rows in %s: the test proves nothing", table)
		}
	}

	// Boot succeeds on the leftover rows.
	p := h.start("leftover", name, nil)

	// Nothing is deleted, and nothing of it is touched: the open incidents
	// stay as they were. What left the catalog is switched off.
	after := leftover(t, db, services, monitors)
	for table, n := range before {
		if after[table] != n {
			t.Errorf("%s: %d leftover rows before the boot, %d after: nothing may be deleted or closed", table, n, after[table])
		}
	}

	if n := count(t, db, `SELECT COUNT(*) FROM services WHERE enabled = 1 AND id IN (`+services+`)`); n != 0 {
		t.Errorf("%d services that left the catalog are still enabled", n)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM monitors WHERE enabled = 1 AND id IN (`+monitors+`)`); n != 0 {
		t.Errorf("%d monitors that left the catalog are still enabled", n)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM services WHERE enabled = 1 AND slug IN ('openai','anthropic','gemini-api','perplexity-api')`); n != 4 {
		t.Errorf("%d of the four providers are enabled, want 4", n)
	}

	// The provider reads its whole status page now, under a new monitor.
	if n := count(t, db, `SELECT COUNT(*) FROM monitors WHERE enabled = 1 AND service_id = ? AND kind = 'official' AND target = 'https://status.claude.com/api/v2/summary.json'`, anthropic); n != 1 {
		t.Errorf("anthropic has %d enabled monitors of its whole status page, want 1", n)
	}

	// A service has a page from its first result on. The pages are read
	// once each of the four providers has one.
	eventually(t, 150*time.Second, "a first result for each of the four providers", func() bool {
		for _, g := range leftApps {
			if code, _ := p.get("/status/" + g.provider); code != 200 {
				return false
			}
		}

		return true
	})

	// The API lists a provider once and no app.
	st := p.status()
	for _, g := range leftApps {
		if _, listed := st[g.slug]; listed {
			t.Errorf("/api/v1/status lists %s, which is not a service", g.slug)
		}

		if _, listed := st[g.provider]; !listed {
			t.Errorf("/api/v1/status does not list %s", g.provider)
		}
	}

	// No page shows a ghost: not its incidents, not a tile, not a row.
	month := now.Format("2006-01")
	pages := []string{"/", "/tools", "/tools/app", "/incidents", "/rss/incidents.xml", "/sitemap.xml", "/reports/" + month, "/api/v1/status", "/contribute"}

	for _, g := range leftApps {
		pages = append(pages, "/status/"+g.slug, "/is-"+g.slug+"-down", "/status/"+g.provider, "/is-"+g.provider+"-down", "/outages/"+g.provider)
	}

	shown := map[string]string{}

	for _, path := range pages {
		code, body := p.get(path)
		if code == 301 && strings.HasPrefix(path, "/outages/") {
			continue
		}

		// An outage history exists only for a service with an incident.
		if code == 404 && strings.HasPrefix(path, "/outages/") {
			continue
		}

		if code != 200 {
			t.Errorf("%s: %d", path, code)

			continue
		}

		shown[path] = string(body)

		for _, id := range ghosts {
			if strings.Contains(string(body), fmt.Sprintf("/incidents/%d", id)) {
				t.Errorf("%s links the incident %d of a service that left the catalog", path, id)
			}
		}

		for _, text := range []string{"Ghost incident", "Open ghost incident", "Ghost vendor incident"} {
			if strings.Contains(string(body), text) {
				t.Errorf("%s shows %q", path, text)
			}
		}

		for _, g := range leftApps {
			if strings.Contains(string(body), `data-service="`+g.slug+`"`) || strings.Contains(string(body), `href="/status/`+g.slug+`"`) ||
				strings.Contains(string(body), "/badge/"+g.slug+".svg") {
				t.Errorf("%s has a tile, a row or a badge of %s", path, g.slug)
			}
		}
	}

	// The incident of the service that stayed is on every list, once. It is
	// over, so the home page has no word of it.
	for _, path := range []string{"/incidents", "/rss/incidents.xml", "/sitemap.xml", "/status/openai"} {
		if n := strings.Count(shown[path], fmt.Sprintf("/incidents/%d<", kept)) + strings.Count(shown[path], fmt.Sprintf(`/incidents/%d"`, kept)); n == 0 {
			t.Errorf("%s does not show the incident of a service in the catalog: the ghost checks on it prove nothing", path)
		}
	}

	if n := strings.Count(shown["/rss/incidents.xml"], "<item>"); n != 1 {
		t.Errorf("the feed has %d items, want the one incident of a service in the catalog", n)
	}

	// The report lists the provider once, with its one incident.
	report := shown["/reports/"+month]
	if n := strings.Count(report, `href="/status/openai"`); n != 1 || !strings.Contains(report, "OpenAI · ChatGPT") {
		t.Errorf("the report lists openai %d times, or not under the name of its tile", n)
	}

	for _, id := range ghosts {
		if code, _ := p.get(fmt.Sprintf("/incidents/%d", id)); code != 404 {
			t.Errorf("/incidents/%d (a service that left the catalog): %d, want 404", id, code)
		}
	}

	if code, _ := p.get(fmt.Sprintf("/incidents/%d", kept)); code != 200 {
		t.Errorf("/incidents/%d (a service in the catalog): %d", kept, code)
	}

	// The app's name still leads to the provider: its own "is it down" page,
	// the provider's status page, and the waitlist a stored row came from.
	for _, g := range leftApps {
		if !strings.Contains(shown["/is-"+g.slug+"-down"], "Is "+g.name+" down right now?") ||
			!strings.Contains(shown["/is-"+g.slug+"-down"], `rel="canonical" href="`+p.base+`/is-`+g.slug+`-down"`) {
			t.Errorf("/is-%s-down is not a page of its own under the name %s", g.slug, g.name)
		}

		if !strings.Contains(shown["/status/"+g.slug], `rel="canonical" href="`+p.base+`/status/`+g.provider+`"`) {
			t.Errorf("/status/%s is not the page of %s", g.slug, g.provider)
		}

		if !strings.Contains(shown["/sitemap.xml"], "/is-"+g.slug+"-down</loc>") || strings.Contains(shown["/sitemap.xml"], "/status/"+g.slug+"</loc>") {
			t.Errorf("the sitemap does not list /is-%s-down, or lists /status/%s", g.slug, g.slug)
		}
	}

	// The 40 problem reports of the app that left are not the provider's.
	if strings.Contains(shown["/is-chatgpt-down"], "40 reports") || strings.Contains(shown["/is-openai-down"], "40 reports") {
		t.Errorf("the problem reports of a service that left the catalog are shown for its provider")
	}

	// The thanks page a stored chatgpt row came from: it is about OpenAI.
	// (This run has alerts live, so the form itself is not shown; the web
	// and account tests cover it.)
	code, body := p.get("/waitlist?joined=alerts&service=chatgpt")
	if code != 200 || !strings.Contains(string(body), `href="/status/openai#badge"`) || strings.Contains(string(body), "/status/chatgpt") {
		t.Errorf("the waitlist page for chatgpt (%d) is not about OpenAI", code)
	}

	p.noRealCalls(db)

	// Running on them: the flush and the minute logic do not trip on what
	// is left, and still nothing is deleted.
	eventually(t, 150*time.Second, "the first flush", func() bool {
		return count(t, db, `SELECT COUNT(*) FROM probes WHERE monitor_id NOT IN (`+monitors+`)`) > 0
	})

	if !p.alive() {
		t.Fatalf("the server stopped:\n%s", tail(p.log(), 20))
	}

	if n := count(t, db, `SELECT COUNT(*) FROM probes WHERE monitor_id IN (`+monitors+`) AND at > ?`, sqlTime(now)); n != 0 {
		t.Errorf("%d new results were written for monitors that left the catalog", n)
	}

	last := leftover(t, db, services, monitors)
	for table, n := range before {
		// The hourly rollup job summarises the raw results that are already
		// there, whoever they belong to. When this minute holds that job the
		// rollups of the left-over results grow; they must never shrink.
		if table == "rollups" && last[table] >= n {
			continue
		}

		if last[table] != n {
			t.Errorf("%s: %d leftover rows before the boot, %d after a minute of running", table, n, last[table])
		}
	}

	for _, word := range []string{"panic", "PANIC"} {
		if strings.Contains(p.log(), word) {
			t.Errorf("the log has %q:\n%s", word, tail(p.log(), 20))
		}
	}
}
