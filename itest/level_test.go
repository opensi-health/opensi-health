//go:build integration

package itest

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/store"
)

// I165 in docs/INVARIANTS.md: a server that starts again shows an incident that
// has eased as it was shown before, on every page, before anything new is read.
// The provider's page answers the first server and leaves the second waiting.
func TestI165ARestartKeepsTheLevelNow(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	type obj = map[string]any

	now := time.Now().UTC().Truncate(time.Second)
	began := now.Add(-50 * time.Minute)

	var silent atomic.Bool

	free := make(chan struct{})

	page := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if silent.Load() || strings.HasPrefix(r.URL.Path, "/older/") {
			select {
			case <-free:
			case <-r.Context().Done():
			}

			http.NotFound(w, r)

			return
		}

		doc := obj{"page": obj{"id": "p", "name": "Eased", "url": ""}, "status": obj{"indicator": "major", "description": "Partial System Outage"},
			"components": []obj{{"id": "c", "name": "API", "status": "partial_outage"}}, "scheduled_maintenances": []obj{},
			"incidents": []obj{{"id": "one", "name": "Failing requests", "status": "monitoring", "impact": "major", "started_at": began.Format(time.RFC3339),
				"components":       []obj{{"id": "c", "name": "API", "status": "partial_outage"}},
				"incident_updates": []obj{{"status": "monitoring", "body": "Most requests work again.", "created_at": began.Format(time.RFC3339), "display_at": began.Format(time.RFC3339)}}}}}

		_ = json.NewEncoder(w).Encode(doc)
	}))
	defer page.Close()
	defer close(free)

	entry := func(slug, title, path string) string {
		return fmt.Sprintf("- slug: %s\n  name: %s\n  category: llm-api\n  website: https://%s.example\n  official: { format: statuspage, url: %q }\n",
			slug, title, slug, page.URL+path+"/api/v2/summary.json")
	}

	dir := configOf(t, page, entry("eased", "Eased", "")+entry("older", "Older", "/older"))
	env := map[string]string{"MODE": "", "SIMULATE": "", "CONFIG_DIR": dir, "SSL_CERT_FILE": filepath.Join(dir, "cert.pem")}

	// Both as the version before left them: at their worst, with no level now.
	// The page of the first says it has eased. The second says so itself.
	for id, c := range map[int]struct {
		slug string
		line string
	}{21: {"eased", "As it was read."}, 22: {"older", "We now show it as a partial outage."}} {
		b, err := json.Marshal(obj{"source": "official", "min_success": 1, "official_title": "Failing requests", "vendor_id": "one", "vendor_impact": "higher",
			"vendor_started_at": began.Format(time.RFC3339), "timeline": []obj{{"at": began.Add(20 * time.Minute).Format(time.RFC3339), "text": c.line, "tone": "bad"}}})
		if err != nil {
			t.Fatal(err)
		}

		if _, err := db.Exec(`INSERT INTO incidents (id, service_id, severity, started_at, official_started_at, summary, affected) VALUES (?,?,4,?,?,?,?)`,
			id, catalog.Hash("service", c.slug), sqlTime(began), sqlTime(began), "Stored text.", string(b)); err != nil {
			t.Fatal(err)
		}
	}

	up := func(what string) *proc {
		t.Helper()

		p := h.launch(what, name, env)
		if !p.logged(30*time.Second, fmt.Sprintf("'%s' database at '%s'", name, h.cfg.Addr)) ||
			!p.logged(60*time.Second, "opensi ready: 2 services, 2 monitors") || !p.logged(10*time.Second, "provider keys set: none") {
			p.kill()
			t.Fatalf("the %s server is not up on its own database with these two pages alone", what)
		}

		eventually(t, 30*time.Second, "the "+what+" server answers", func() bool {
			code, _ := p.get("/.well-known/alive")

			return code == 200
		})

		return p
	}

	level := func(id int) string {
		t.Helper()

		var s string
		if err := db.QueryRow(`SELECT CONCAT(severity, ' ', COALESCE(affected->>'$.level_now', '')) FROM incidents WHERE id = ?`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}

		return s
	}

	p := up("first")
	eventually(t, 4*time.Minute, "the level now is stored", func() bool { return level(21) == "4 partial-outage" })
	p.stop(syscall.SIGTERM, grace+5*time.Second)
	silent.Store(true)

	p = up("second")

	shown := func(path string) string {
		t.Helper()

		code, body := p.get(path)
		if code != 200 {
			t.Fatalf("%s answers %d", path, code)
		}

		return html.UnescapeString(string(body))
	}

	const both = "a partial outage now, a major outage at its worst"

	eventually(t, 30*time.Second, "the service is shown", func() bool { return p.status()["eased"].Status == "partial-outage" })

	for path, want := range map[string][]string{
		"/":              {"Eased", "Partial outage"},
		"/status/eased":  {"Partial outage"},
		"/incidents":     {"Partial outage"},
		"/incidents/21":  {both, "Major outage at its worst"},
		"/incidents/22":  {both, "Major outage at its worst"},
		"/outages/eased": {"partial outage"},
	} {
		body := shown(path)
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s does not say %q", path, w)
			}
		}

		if !strings.HasPrefix(path, "/incidents/") && (strings.Contains(body, "has a major outage") || strings.Contains(body, "· Major outage")) {
			t.Errorf("%s says a major outage as the level now", path)
		}
	}

	var list struct {
		Data struct {
			Incidents []struct {
				Service     string `json:"service"`
				Severity    string `json:"severity"`
				SeverityNow string `json:"severity_now"`
			} `json:"incidents"`
		} `json:"data"`
	}

	// The API needs a key of a Pro team.
	_, dev := person(t, &store.Store{DB: db}, "level@example.com", "pro")

	code, answer := p.askAs(dev, "GET", "/api/v1/incidents", nil)
	_, body, _ := strings.Cut(answer, "\n") // the headers are one line

	if err := json.Unmarshal([]byte(body), &list); err != nil || code != 200 || len(list.Data.Incidents) != 2 {
		t.Fatalf("/api/v1/incidents answers %d: %v, %+v", code, err, list)
	}

	for _, inc := range list.Data.Incidents {
		if inc.Severity != "major-outage" || inc.SeverityNow != "partial-outage" {
			t.Errorf("the API says of %s: %q, now %q", inc.Service, inc.Severity, inc.SeverityNow)
		}
	}

	// What AI apps read is free and needs none.
	if _, _, told := p.tool("", "get_incidents", nil); strings.Count(told, `severity_now`) == 0 || !strings.Contains(told, "Partial outage") || strings.Contains(told, "Major outage,") {
		t.Errorf("get_incidents answers %s", told)
	}

	if level(21) != "4 partial-outage" {
		t.Errorf("after the restart the row holds %q", level(21))
	}

	p.stop(syscall.SIGTERM, grace+5*time.Second)
}
