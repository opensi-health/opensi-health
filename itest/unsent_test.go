//go:build integration

package itest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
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

// slowly passes on to MySQL and holds each answer back for delay, so that the
// sending of many alerts takes long enough to stop the server in the middle.
func slowly(t *testing.T, addr string, delay *atomic.Int64) string {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { l.Close() })

	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}

			go func() {
				defer c.Close()

				s, err := net.Dial("tcp", addr)
				if err != nil {
					return
				}
				defer s.Close()

				go func() {
					_, _ = io.Copy(s, c)
					s.Close()
				}()

				b := make([]byte, 65536)

				for {
					n, err := s.Read(b)
					if n > 0 {
						time.Sleep(time.Duration(delay.Load()))
						_, _ = c.Write(b[:n])
					}

					if err != nil {
						return
					}
				}
			}()
		}
	}()

	return l.Addr().String()
}

// I166: a server killed, or told to stop, in the middle of the alerts about an
// incident that opened, got worse or ended leaves nobody untold: it or the one
// started next sends each team its alert, and none of them twice by the log.
func TestI166NobodyIsLeftUntoldWhenAServerStops(t *testing.T) {
	t.Parallel()

	for _, phase := range []string{"opened", "worse", "resolved"} {
		for _, how := range []string{"kill", "term", "kill-then-term"} {
			// An end takes a quarter of an hour to see: one way of it is enough.
			if phase == "resolved" && how != "kill" || phase == "worse" && how == "kill-then-term" {
				continue
			}

			t.Run(phase+"/"+how, func(t *testing.T) {
				t.Parallel()
				stoppedMidway(t, phase, how)
			})
		}
	}
}

func stoppedMidway(t *testing.T, phase, how string) {
	// Two emails for each are within the emails of a day.
	const teams, id = 24, 33

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	type obj = map[string]any

	now := time.Now().UTC().Truncate(time.Second)
	began := now.Add(-70 * time.Minute)

	// What the provider's page lists: 0 nothing, 1 a partial outage, 2 a
	// major one.
	var level atomic.Int32

	switch phase {
	case "worse":
		level.Store(1)
	case "opened":
		level.Store(2)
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

		// The end, as the provider posts it.
		if level.Load() == 0 && phase == "resolved" {
			listed = []obj{{"id": "one", "name": "Failing requests", "status": "resolved", "impact": "major", "started_at": began.Format(time.RFC3339),
				"resolved_at": now.Format(time.RFC3339), "components": []obj{{"id": "c", "name": "API", "status": "operational"}},
				"incident_updates": []obj{{"status": "resolved", "body": "This has been resolved.", "created_at": now.Format(time.RFC3339), "display_at": now.Format(time.RFC3339)}}}}
		}

		_ = json.NewEncoder(w).Encode(obj{"page": obj{"id": "p", "name": "Halted", "url": ""},
			"status":     obj{"indicator": indicator, "description": "x"},
			"components": []obj{{"id": "c", "name": "API", "status": part}}, "scheduled_maintenances": []obj{}, "incidents": listed})
	}))
	defer page.Close()

	dir := configOf(t, page, fmt.Sprintf("- slug: halted\n  name: Halted\n  category: llm-api\n  website: https://halted.example\n  official: { format: statuspage, url: %q }\n",
		page.URL+"/api/v2/summary.json"))

	// A reading a minute.
	cost, err := os.ReadFile("../configs/cost.yaml")
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "cost.yaml"), []byte(strings.Replace(string(cost), "profile: lean ", "profile: full ", 1)), 0o600); err != nil {
		t.Fatal(err)
	}

	var delay atomic.Int64

	host, port, err := net.SplitHostPort(slowly(t, h.cfg.Addr, &delay))
	if err != nil {
		t.Fatal(err)
	}

	env := map[string]string{"MODE": "", "SIMULATE": "", "CONFIG_DIR": dir, "SSL_CERT_FILE": filepath.Join(dir, "cert.pem"), "DB_HOST": host, "DB_PORT": port}
	service := catalog.Hash("service", "halted")

	// An incident that was open before: partial, and in one case recovered
	// long enough ago to end at the first readings.
	if phase != "opened" {
		detail := obj{"source": "official", "min_success": 1, "official_title": "Failing requests", "vendor_id": "one", "vendor_impact": "higher",
			"vendor_started_at": began.Format(time.RFC3339), "opened_level": "partial-outage", "level_now": "partial-outage"}
		if phase == "resolved" {
			detail["recovering_since"] = now.Add(-30 * time.Minute).Format(time.RFC3339)
		}

		b, err := json.Marshal(detail)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := db.Exec(`INSERT INTO incidents (id, service_id, severity, started_at, official_started_at, summary, affected) VALUES (?,?,3,?,?,?,?)`,
			id, service, sqlTime(began), sqlTime(began), "Stored text.", string(b)); err != nil {
			t.Fatal(err)
		}
	}

	ctx, st := context.Background(), &store.Store{DB: db}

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

		// Told of its opening.
		if phase != "opened" {
			if _, err := db.Exec(`INSERT INTO alert_deliveries (team_id, rule_id, channel_id, incident_id, event, dedupe_key, status, created_at, sent_at, service_id, subject)
				SELECT ?, id, ?, ?, 'opened', SHA2(CONCAT('told', id), 256), 'sent', ?, ?, ?, 'Halted: Partial outage' FROM alert_rules WHERE team_id = ?`,
				team, channel, id, sqlTime(began), sqlTime(began), service, team); err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Cleanup(func() {
		if !t.Failed() {
			return
		}

		rows, err := db.Query(`SELECT CONCAT_WS(' | ', event, status, COALESCE(subject, ''), COUNT(*), MIN(created_at), MAX(created_at), MAX(incident_id)) FROM alert_deliveries GROUP BY event, status, subject`)
		if err != nil {
			return
		}
		defer rows.Close()

		for rows.Next() {
			var line string
			_ = rows.Scan(&line)
			t.Log(line)
		}
	})

	up := func(what string) *proc {
		t.Helper()

		p := h.launch(what, name, env)
		if !p.logged(90*time.Second, "opensi ready: 1 services, 1 monitors") {
			p.kill()
			t.Fatalf("the %s server is not up", what)
		}

		return p
	}

	// Each team's alert of the change, by the delivery log.
	want := map[string]string{"opened": "Halted: Major outage%", "worse": "Halted: now a major outage", "resolved": "Resolved: Halted%"}[phase]
	told := func() int {
		return count(t, db, `SELECT COUNT(DISTINCT team_id) FROM alert_deliveries WHERE status = 'sent' AND subject LIKE ?`, want)
	}

	delay.Store(int64(150 * time.Millisecond))

	p := up("first")

	if phase == "worse" {
		level.Store(2)
	}

	// The first alert has gone and the incident is stored: others wait.
	for end := time.Now().Add(14 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if told() > 0 && count(t, db, `SELECT COUNT(*) FROM incidents`) > 0 {
			break
		}

		if time.Now().After(end) {
			p.kill()
			t.Fatal("no alert was sent")
		}
	}

	if how != "term" {
		p.kill()

		if told() == teams {
			t.Fatal("every team was told before the server was killed: nothing is tried")
		}
	} else {
		p.stop(syscall.SIGTERM, grace+5*time.Second)
	}

	t.Logf("%d of %d told when the first server was gone", told(), teams)

	// The next one is told to stop while its minute's job is sending what was
	// left: the job's context is canceled at that, and the sends are not.
	if how == "kill-then-term" {
		before := told()
		p = up("second")

		for end := time.Now().Add(5 * time.Minute); told() == before; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				p.kill()
				t.Fatal("nothing was taken up")
			}
		}

		p.stop(syscall.SIGTERM, grace+5*time.Second)

		if n := count(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE status = 'failed'`); n != 0 {
			t.Errorf("%d sends were cut off", n)
		}

		t.Logf("%d of %d told when the second server was gone", told(), teams)
	}

	delay.Store(0)

	p = up("last")

	eventually(t, 5*time.Minute, "every team is told", func() bool { return told() == teams })
	// The minute's run comes round once more, and sends nothing again.
	time.Sleep(70 * time.Second)

	if n := count(t, db, `SELECT COUNT(*) FROM (SELECT team_id FROM alert_deliveries WHERE status = 'sent' AND subject LIKE ? GROUP BY team_id HAVING COUNT(*) > 1) x`, want); n != 0 {
		t.Errorf("%d teams were told twice", n)
	}

	p.stop(syscall.SIGTERM, grace+5*time.Second)
}
