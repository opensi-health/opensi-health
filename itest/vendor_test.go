//go:build integration

package itest

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// I120 in docs/INVARIANTS.md: a server that starts on the rows of the version
// before the vendors' lists were read, with an incident open on the provider's
// page, opens and closes nothing. It adds the vendor's record to them, and
// leaves what was read of each as it was. The provider is a page on this
// machine; nothing else is in the catalog.
func TestI120AnUpgradeKeepsTheStoredIncidents(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	exec := func(q string, args ...any) {
		t.Helper()

		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	// The schema as it was.
	exec(`DROP TABLE vendor_incidents`)
	// Those after it too: only what is newer than the newest one run is run.
	exec(`DELETE FROM gofr_migrations WHERE version >= 20261228010007`)

	now := time.Now().UTC().Truncate(time.Second)
	open := now.Add(-50 * time.Minute)
	day := now.Truncate(24 * time.Hour).Add(-48 * time.Hour)
	at := func(hour, minute int) time.Time { return day.Add(time.Duration(hour*60+minute) * time.Minute) }

	type obj = map[string]any

	update := func(state, body string, at time.Time) obj {
		return obj{"status": state, "body": body, "created_at": at.Format(time.RFC3339), "display_at": at.Format(time.RFC3339)}
	}

	live := obj{"id": "live1", "name": "Slow answers", "status": "investigating", "impact": "major", "started_at": open.Format(time.RFC3339),
		"components": []obj{{"id": "c", "name": "API", "status": "partial_outage"}}, "incident_updates": []obj{update("investigating", "We are looking into slow answers.", open)}}
	over := obj{"id": "over1", "name": "API errors", "status": "resolved", "impact": "major", "started_at": at(10, 0).Format(time.RFC3339), "resolved_at": at(11, 0).Format(time.RFC3339),
		"components": []obj{{"id": "c", "name": "API", "status": "operational"}}, "incident_updates": []obj{
			update("resolved", "This has been resolved. Impact occurred from 09:40 to 10:50 UTC.", at(11, 0)), update("investigating", "We are investigating this issue.", at(10, 0))}}

	page := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doc := obj{"page": obj{"id": "p", "name": "Upgrade", "url": ""}}

		switch {
		case strings.HasSuffix(r.URL.Path, "/summary.json"):
			doc["status"] = obj{"indicator": "major", "description": "Partial System Outage"}
			doc["components"] = []obj{{"id": "c", "name": "API", "status": "partial_outage"}}
			doc["incidents"], doc["scheduled_maintenances"] = []obj{live}, []obj{}
		case strings.HasSuffix(r.URL.Path, "/incidents.json"):
			doc["incidents"] = []obj{live, over}
		default:
			http.NotFound(w, r)

			return
		}

		_ = json.NewEncoder(w).Encode(doc)
	}))
	defer page.Close()

	dir := configOf(t, page, "- slug: upgrade\n  name: Upgrade\n  category: llm-api\n  website: https://upgrade.example\n"+
		"  official: { format: statuspage, url: \""+page.URL+"/api/v2/summary.json\" }\n")

	svc := catalog.Hash("service", "upgrade")
	store := func(id uint64, started time.Time, ended any, detail obj) {
		t.Helper()

		detail["source"], detail["min_success"] = "official", 1
		detail["timeline"] = []obj{{"at": started.Format(time.RFC3339), "text": "As it was read.", "tone": "bad"}}

		b, err := json.Marshal(detail)
		if err != nil {
			t.Fatal(err)
		}

		exec(`INSERT INTO incidents (id, service_id, severity, started_at, resolved_at, official_started_at, summary, affected) VALUES (?,?,?,?,?,?,?,?)`,
			id, svc, 3, sqlTime(started), ended, sqlTime(started), "Stored text.", string(b))
	}

	store(11, open.Add(2*time.Minute), nil, obj{"official_title": "Slow answers", "vendor_id": "live1", "vendor_started_at": open.Format(time.RFC3339), "vendor_impact": "higher"})
	store(12, at(10, 2), sqlTime(at(11, 0)), obj{"official_title": "API errors", "vendor_id": "over1", "vendor_started_at": at(10, 0).Format(time.RFC3339),
		"official_resolved_at": at(11, 0).Format(time.RFC3339), "duration_source": "posted", "vendor_impact": "higher"})
	store(13, at(4, 0), sqlTime(at(4, 30)), obj{"official_title": "One the list no longer holds", "duration_source": "posted"})

	const rows = `SELECT COALESCE(GROUP_CONCAT(CONCAT_WS('|', id, severity, started_at, COALESCE(resolved_at, 'open')) ORDER BY id SEPARATOR ' '), '') FROM incidents`

	text := func(q string) string {
		t.Helper()

		var s string
		if err := db.QueryRow(q).Scan(&s); err != nil {
			t.Fatal(err)
		}

		return s
	}

	was := text(rows)

	// Not simulated, so not started by start: the log must say that the one
	// page above is all there is to ask.
	p := h.launch("upgraded", name, map[string]string{"MODE": "", "SIMULATE": "", "CONFIG_DIR": dir, "SSL_CERT_FILE": filepath.Join(dir, "cert.pem")})

	if !p.logged(30*time.Second, fmt.Sprintf("'%s' database at '%s'", name, h.cfg.Addr)) ||
		!p.logged(60*time.Second, "opensi ready: 1 services, 1 monitors") || !p.logged(10*time.Second, "provider keys set: none") {
		p.kill()
		t.Fatal("the server is not up on its own database with this one page alone")
	}

	eventually(t, 4*time.Minute, "the records are on the stored incidents", func() bool {
		return count(t, db, `SELECT COUNT(*) FROM incidents WHERE JSON_CONTAINS_PATH(affected, 'one', '$.vendor.key')`) == 2
	})

	// Long enough for an incident to open or to close (two readings, ten
	// minutes for a close without the page's word: the page still lists it).
	sleepUntil(time.Now().Add(2 * time.Minute))

	if got := text(rows); got != was {
		t.Errorf("the stored incidents were\n%s\nand are\n%s", was, got)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM vendor_incidents`); n != 2 {
		t.Errorf("%d records are stored, want 2", n)
	}

	if got := text(`SELECT CONCAT(id, affected->>'$.vendor.key') FROM incidents WHERE id = 12`); !strings.HasSuffix(got, "/over1") {
		t.Errorf("the closed one has the record %s", got)
	}

	if got := text(`SELECT summary FROM incidents WHERE id = 13`); got != "Stored text." {
		t.Errorf("a text with no record became %q", got)
	}

	code, body := p.get("/incidents/12")
	if want := "says people were affected from 09:40 to 10:50 UTC"; code != 200 || !strings.Contains(string(body), want) {
		t.Errorf("/incidents/12 answers %d and does not say %q", code, want)
	}

	if code, body := p.get("/incidents"); code != 200 || !strings.Contains(string(body), fmt.Sprintf("%s 09:40 UTC", day.Format("2 Jan"))) {
		t.Errorf("/incidents answers %d without the stated start", code)
	}

	p.stop(syscall.SIGTERM, grace+5*time.Second)
}

// configOf is a CONFIG_DIR with the services of llm alone, and the certificate
// of page, the one server they are read from, as cert.pem.
func configOf(t *testing.T, page *httptest.Server, llm string) string {
	t.Helper()

	dir := t.TempDir()

	write := func(file, text string) {
		t.Helper()

		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Mkdir(filepath.Join(dir, "catalog"), 0o700); err != nil {
		t.Fatal(err)
	}

	shipped, err := filepath.Glob("../catalog/*.yaml")
	if err != nil || len(shipped) == 0 {
		t.Fatalf("no shipped catalog: %v", err)
	}

	// Every shipped file, whatever it is for, is there and holds nothing: a
	// list as an empty list, one of named settings as none.
	for _, f := range shipped {
		text, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}

		var doc yaml.Node
		if err := yaml.Unmarshal(text, &doc); err != nil {
			t.Fatalf("%s: %v", f, err)
		}

		empty := "[]\n"
		if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
			empty = "{}\n"
		}

		write(filepath.Join("catalog", filepath.Base(f)), empty)
	}

	write("catalog/llm.yaml", llm)
	write("cert.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: page.Certificate().Raw})))

	return dir
}
