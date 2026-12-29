//go:build integration

package itest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/notify"
	"github.com/opensi-health/opensi-health/internal/store"
)

// I166 in docs/INVARIANTS.md: a real server on a row of the version before,
// with two alerts stored under its keys, tells each time it gets worse, holds an
// easing back within the half hour, and tells nothing again after a restart.
func TestI166AnIncidentWorseAgainIsAlerted(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	type obj = map[string]any

	now := time.Now().UTC().Truncate(time.Second)
	began := now.Add(-70 * time.Minute)

	var major atomic.Bool

	page := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		indicator, part := "major", "partial_outage"
		if major.Load() {
			indicator, part = "critical", "major_outage"
		}

		_ = json.NewEncoder(w).Encode(obj{"page": obj{"id": "p", "name": "Flips", "url": ""},
			"status":     obj{"indicator": indicator, "description": "System Outage"},
			"components": []obj{{"id": "c", "name": "API", "status": part}}, "scheduled_maintenances": []obj{},
			"incidents": []obj{{"id": "one", "name": "Failing requests", "status": "monitoring", "impact": "major", "started_at": began.Format(time.RFC3339),
				"components":       []obj{{"id": "c", "name": "API", "status": part}},
				"incident_updates": []obj{{"status": "monitoring", "body": "We are on it.", "created_at": began.Format(time.RFC3339), "display_at": began.Format(time.RFC3339)}}}}})
	}))
	defer page.Close()

	dir := configOf(t, page, fmt.Sprintf("- slug: flips\n  name: Flips\n  category: llm-api\n  website: https://flips.example\n  official: { format: statuspage, url: %q }\n",
		page.URL+"/api/v2/summary.json"))
	env := map[string]string{"MODE": "", "SIMULATE": "", "CONFIG_DIR": dir, "SSL_CERT_FILE": filepath.Join(dir, "cert.pem")}

	const id = 31

	service := catalog.Hash("service", "flips")
	line := func(ago int, level string) obj {
		return obj{"at": now.Add(-time.Duration(ago) * time.Minute).Format(time.RFC3339), "text": "We now show it as a " + level + " outage.", "tone": "bad"}
	}

	// Opened major, eased, major again and eased again, as the version before
	// left it: it keeps no level it opened at.
	b, err := json.Marshal(obj{"source": "official", "min_success": 1, "official_title": "Failing requests", "vendor_id": "one", "vendor_impact": "higher",
		"vendor_started_at": began.Format(time.RFC3339), "level_now": "partial-outage",
		"timeline": []obj{line(50, "partial"), line(45, "major"), line(40, "partial")}})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`INSERT INTO incidents (id, service_id, severity, started_at, official_started_at, summary, affected) VALUES (?,?,4,?,?,?,?)`,
		id, service, sqlTime(began), sqlTime(began), "Stored text.", string(b)); err != nil {
		t.Fatal(err)
	}

	ctx, st := context.Background(), &store.Store{DB: db}
	team, _ := person(t, st, "worse@example.com", "pro")

	channel, err := st.CreateAlertChannel(ctx, store.AlertChannel{TeamID: team, Kind: account.ChannelEmail, Target: "worse@example.com", Enabled: true}, now)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.CreateAlertRule(ctx, store.AlertRule{TeamID: team, ServiceID: service, Kind: store.RuleStatus, MinSeverity: 2}, now); err != nil {
		t.Fatal(err)
	}

	var rule uint64
	if err := db.QueryRow(`SELECT id FROM alert_rules WHERE team_id = ?`, team).Scan(&rule); err != nil {
		t.Fatal(err)
	}

	// The two alerts the version before sent, under its keys.
	for _, level := range []int{3, 4} {
		if _, _, err := st.InsertDelivery(ctx, store.Delivery{TeamID: team, RuleID: rule, ChannelID: channel, IncidentID: id, Event: "updated",
			DedupeKey: notify.DedupeKey(rule, channel, id, "updated", "4", strconv.Itoa(level)), ServiceID: service}, now); err != nil {
			t.Fatal(err)
		}
	}

	up := func(what string) *proc {
		t.Helper()

		p := h.launch(what, name, env)
		if !p.logged(30*time.Second, fmt.Sprintf("'%s' database at '%s'", name, h.cfg.Addr)) ||
			!p.logged(60*time.Second, "opensi ready: 1 services, 1 monitors") || !p.logged(10*time.Second, "provider keys set: none") {
			p.kill()
			t.Fatalf("the %s server is not up on its own database with this page alone", what)
		}

		return p
	}

	// reaches waits for the row to hold the level, which the server writes
	// once a minute, and then for the alerts to be what they should.
	reaches := func(level string, alerts int) {
		t.Helper()

		eventually(t, 4*time.Minute, "the level is "+level, func() bool {
			var s string

			return db.QueryRow(`SELECT COALESCE(affected->>'$.level_now', '') FROM incidents WHERE id = ?`, id).Scan(&s) == nil && s == level
		})

		sent := func() int { return count(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE event = 'updated'`) }
		eventually(t, 30*time.Second, fmt.Sprintf("%d alerts", alerts), func() bool { return sent() >= alerts })
		time.Sleep(3 * time.Second)

		if n := sent(); n != alerts {
			t.Fatalf("at %s: %d alerts, want %d", level, n, alerts)
		}
	}

	p := up("first")

	major.Store(true)
	reaches("major-outage", 3)
	major.Store(false)
	reaches("partial-outage", 4)
	major.Store(true)
	reaches("major-outage", 5)
	p.stop(syscall.SIGTERM, grace+5*time.Second)

	p = up("second")

	major.Store(false)
	reaches("partial-outage", 5)
	major.Store(true)
	reaches("major-outage", 5)
	p.stop(syscall.SIGTERM, grace+5*time.Second)
}

// I166: a server killed right after it told an easing, before the minute's
// flush, knows that it did: the return to the level before is told by the
// server started next.
func TestI166AnIncidentAlertIsKeptThroughAKill(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	type obj = map[string]any

	now := time.Now().UTC().Truncate(time.Second)
	began := now.Add(-70 * time.Minute)

	var eased atomic.Bool

	page := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		indicator, part := "major", "partial_outage"
		if eased.Load() {
			indicator, part = "minor", "degraded_performance"
		}

		_ = json.NewEncoder(w).Encode(obj{"page": obj{"id": "p", "name": "Killed", "url": ""},
			"status":     obj{"indicator": indicator, "description": "System Outage"},
			"components": []obj{{"id": "c", "name": "API", "status": part}}, "scheduled_maintenances": []obj{},
			"incidents": []obj{{"id": "one", "name": "Failing requests", "status": "monitoring", "impact": "major", "started_at": began.Format(time.RFC3339),
				"components":       []obj{{"id": "c", "name": "API", "status": part}},
				"incident_updates": []obj{{"status": "monitoring", "body": "We are on it.", "created_at": began.Format(time.RFC3339), "display_at": began.Format(time.RFC3339)}}}}})
	}))
	defer page.Close()

	dir := configOf(t, page, fmt.Sprintf("- slug: killed\n  name: Killed\n  category: llm-api\n  website: https://killed.example\n  official: { format: statuspage, url: %q }\n",
		page.URL+"/api/v2/summary.json"))
	env := map[string]string{"MODE": "", "SIMULATE": "", "CONFIG_DIR": dir, "SSL_CERT_FILE": filepath.Join(dir, "cert.pem")}

	const id = 32

	service := catalog.Hash("service", "killed")

	b, err := json.Marshal(obj{"source": "official", "min_success": 1, "official_title": "Failing requests", "vendor_id": "one", "vendor_impact": "higher",
		"vendor_started_at": began.Format(time.RFC3339), "opened_level": "partial-outage", "level_now": "partial-outage"})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`INSERT INTO incidents (id, service_id, severity, started_at, official_started_at, summary, affected) VALUES (?,?,3,?,?,?,?)`,
		id, service, sqlTime(began), sqlTime(began), "Stored text.", string(b)); err != nil {
		t.Fatal(err)
	}

	ctx, st := context.Background(), &store.Store{DB: db}
	team, _ := person(t, st, "killed@example.com", "pro")

	if _, err := st.CreateAlertChannel(ctx, store.AlertChannel{TeamID: team, Kind: account.ChannelEmail, Target: "killed@example.com", Enabled: true}, now); err != nil {
		t.Fatal(err)
	}

	if _, err := st.CreateAlertRule(ctx, store.AlertRule{TeamID: team, ServiceID: service, Kind: store.RuleStatus, MinSeverity: 2}, now); err != nil {
		t.Fatal(err)
	}

	up := func(what string) *proc {
		t.Helper()

		p := h.launch(what, name, env)
		if !p.logged(30*time.Second, fmt.Sprintf("'%s' database at '%s'", name, h.cfg.Addr)) ||
			!p.logged(60*time.Second, "opensi ready: 1 services, 1 monitors") || !p.logged(10*time.Second, "provider keys set: none") {
			p.kill()
			t.Fatalf("the %s server is not up on its own database with this page alone", what)
		}

		return p
	}

	sent := func() int { return count(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE event = 'updated'`) }

	p := up("first")
	eased.Store(true)
	eventually(t, 4*time.Minute, "the easing is told", func() bool { return sent() == 1 })
	// Far less than the minute between two flushes.
	time.Sleep(time.Second)
	p.kill()
	eased.Store(false)

	p = up("second")
	eventually(t, 4*time.Minute, "the return is told", func() bool { return sent() == 2 })
	p.stop(syscall.SIGTERM, grace+5*time.Second)
}
