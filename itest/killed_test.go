//go:build integration

package itest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/store"
)

// I166: an alert about a change goes out also where the server was killed once
// the change was stored and before it claimed anything.
func TestI166AChangeStoredAsTheServerDiedIsTold(t *testing.T) {
	for _, phase := range []string{"opening", "worse"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			killedUntold(t, phase)
		})
	}
}

// killedUntold kills a server once the change is stored and no claim of its
// alerts can have been written: the delivery log is locked until it is gone.
func killedUntold(t *testing.T, phase string) {
	const teams, id = 6, 33

	h := setup(t)

	name, db := h.newDB()
	h.migrate(name)

	type obj = map[string]any

	now := time.Now().UTC().Truncate(time.Second)
	began := now.Add(-5 * time.Minute)

	var level atomic.Int32
	if phase == "worse" {
		level.Store(1)
		began = now.Add(-70 * time.Minute)
	}

	page := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		indicator, part, listed := "none", "operational", []obj{}

		switch level.Load() {
		case 1:
			indicator, part = "major", "partial_outage"
		case 2:
			indicator, part = "critical", "major_outage"
		}

		if level.Load() > 0 {
			listed = []obj{{"id": "one", "name": "Failing requests", "status": "monitoring", "impact": "major", "started_at": began.Format(time.RFC3339),
				"components":       []obj{{"id": "c", "name": "API", "status": part}},
				"incident_updates": []obj{{"status": "monitoring", "body": "We are on it.", "created_at": began.Format(time.RFC3339), "display_at": began.Format(time.RFC3339)}}}}
		}

		_ = json.NewEncoder(w).Encode(obj{"page": obj{"id": "p", "name": "Halted", "url": ""},
			"status":     obj{"indicator": indicator, "description": "x"},
			"components": []obj{{"id": "c", "name": "API", "status": part}}, "scheduled_maintenances": []obj{}, "incidents": listed})
	}))
	defer page.Close()

	dir := configOf(t, page, fmt.Sprintf("- slug: halted\n  name: Halted\n  category: llm-api\n  website: https://halted.example\n  official: { format: statuspage, url: %q }\n",
		page.URL+"/api/v2/summary.json"))

	cost, err := os.ReadFile("../configs/cost.yaml")
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "cost.yaml"), []byte(strings.Replace(string(cost), "profile: lean ", "profile: full ", 1)), 0o600); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{"MODE": "", "SIMULATE": "", "CONFIG_DIR": dir, "SSL_CERT_FILE": filepath.Join(dir, "cert.pem")}
	service := catalog.Hash("service", "halted")
	ctx, st := context.Background(), &store.Store{DB: db}

	if phase == "worse" {
		b, _ := json.Marshal(obj{"source": "official", "min_success": 1, "official_title": "Failing requests", "vendor_id": "one", "vendor_impact": "higher",
			"vendor_started_at": began.Format(time.RFC3339), "opened_level": "partial-outage", "level_now": "partial-outage"})
		if _, err := db.Exec(`INSERT INTO incidents (id, service_id, severity, started_at, official_started_at, summary, affected) VALUES (?,?,3,?,?,?,?)`,
			id, service, sqlTime(began), sqlTime(began), "Stored text.", string(b)); err != nil {
			t.Fatal(err)
		}
	}

	for i := range teams {
		mail := fmt.Sprintf("halted%d@example.com", i)
		team, _ := person(t, st, mail, "pro")

		channel, err := st.CreateAlertChannel(ctx, store.AlertChannel{TeamID: team, Kind: account.ChannelEmail, Target: mail, Enabled: true}, now)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := st.CreateAlertRule(ctx, store.AlertRule{TeamID: team, ServiceID: service, Kind: store.RuleStatus, MinSeverity: 2}, now); err != nil {
			t.Fatal(err)
		}

		if phase == "worse" {
			if _, err := db.Exec(`INSERT INTO alert_deliveries (team_id, rule_id, channel_id, incident_id, event, dedupe_key, status, created_at, sent_at, service_id, subject)
				SELECT ?, id, ?, ?, 'opened', SHA2(CONCAT('told', id), 256), 'sent', ?, ?, ?, 'Halted: Partial outage' FROM alert_rules WHERE team_id = ?`,
				team, channel, id, sqlTime(began), sqlTime(began), service, team); err != nil {
				t.Fatal(err)
			}
		}
	}

	up := func(what string) *proc {
		t.Helper()

		p := h.launch(what, name, env)
		if !p.logged(90*time.Second, "opensi ready: 1 services, 1 monitors") {
			p.kill()
			t.Fatalf("the %s server is not up", what)
		}

		return p
	}

	p := up("first")
	time.Sleep(20 * time.Second)

	lock, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	if _, err := lock.ExecContext(ctx, `LOCK TABLES alert_deliveries WRITE`); err != nil {
		t.Fatal(err)
	}

	level.Store(2)

	stored := func() bool {
		return count(t, db, `SELECT COUNT(*) FROM incidents WHERE affected->>'$.level_now' = 'major-outage' OR (? = 'opening')`, phase) > 0
	}
	set := time.Now()
	for !stored() {
		if time.Since(set) > 5*time.Minute {
			p.kill()
			t.Fatal("never stored")
		}

		time.Sleep(100 * time.Millisecond)
	}

	t.Logf("%s: stored %s after the change; killing", t.Name(), time.Since(set).Round(time.Second))
	p.kill()

	// The statements the dead server left waiting are not to run.
	var waiting []int64

	rows, err := lock.QueryContext(ctx, `SELECT id FROM information_schema.processlist WHERE db = ? AND id <> CONNECTION_ID()`, name)
	if err != nil {
		t.Fatal(err)
	}

	for rows.Next() {
		var n int64
		_ = rows.Scan(&n)
		waiting = append(waiting, n)
	}

	rows.Close()

	for _, n := range waiting {
		_, _ = lock.ExecContext(ctx, fmt.Sprintf("KILL %d", n))
	}

	time.Sleep(time.Second)

	if _, err := lock.ExecContext(ctx, `UNLOCK TABLES`); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{"opening": "Halted: Major outage%", "worse": "Halted: now a major outage"}[phase]
	told := func() int {
		return count(t, db, `SELECT COUNT(DISTINCT team_id) FROM alert_deliveries WHERE status = 'sent' AND subject LIKE ?`, want)
	}

	t.Logf("%s: at the kill %d told, %d rows of the change", t.Name(), told(), count(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE subject LIKE ?`, want))

	p = up("second")
	for i := 0; i < 200 && told() < teams; i++ {
		time.Sleep(time.Second)
	}
	time.Sleep(65 * time.Second) // any second send
	if n := count(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE subject LIKE ?`, want); n != teams {
		t.Errorf("%d rows of the change, want %d", n, teams)
	}
	if got := told(); got != teams {
		t.Errorf("%d of %d told", got, teams)
	}
	p.stop(syscall.SIGTERM, grace+5*time.Second)
}
