//go:build integration

package itest

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/notify"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// tally counts the emails to each address.
type tally struct {
	mu  sync.Mutex
	got map[string]int
}

func (m *tally) Send(_ context.Context, msg account.Message) error {
	time.Sleep(20 * time.Millisecond)

	m.mu.Lock()
	defer m.mu.Unlock()

	m.got[msg.To]++

	return nil
}

func (m *tally) count() (addresses, emails int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, n := range m.got {
		emails += n
	}

	return len(m.got), emails
}

// I166: a database that does not answer for a while, with no connection free or
// the delivery log locked, delays alerts and drops none: each of 200 teams is
// told once.
func TestI166AStalledDatabaseDropsNoAlert(t *testing.T) {
	t.Parallel()

	const teams = 200

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	ctx, st := context.Background(), &store.Store{DB: db}
	now := time.Now().UTC().Truncate(time.Second)

	for i := range teams {
		to := fmt.Sprintf("stall%d@example.com", i)
		team, _ := person(t, st, to, "pro")

		if _, err := st.CreateAlertChannel(ctx, store.AlertChannel{TeamID: team, Kind: account.ChannelEmail, Target: to, Enabled: true}, now); err != nil {
			t.Fatal(err)
		}

		if _, err := st.CreateAlertRule(ctx, store.AlertRule{TeamID: team, ServiceID: 7, Kind: store.RuleStatus, MinSeverity: 2}, now); err != nil {
			t.Fatal(err)
		}
	}

	for n, c := range []struct {
		name   string
		held   time.Duration // no connection of the pool is free
		locked time.Duration // nothing is written to the delivery log
	}{
		{name: "pool held for 8 s", held: 8 * time.Second},
		{name: "pool held for 20 s", held: 20 * time.Second},
		{name: "table locked for 8 s", locked: 8 * time.Second},
	} {
		id := uint64(101 + n)

		cfg := h.cfg.Clone()
		cfg.DBName, cfg.ParseTime, cfg.Loc = name, true, time.UTC

		pool, err := sql.Open("mysql", cfg.FormatDSN())
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()

		pool.SetMaxOpenConns(20)

		mail := &tally{got: map[string]int{}}
		d := notify.NewDispatcher(&store.Store{DB: pool}, nil, mail, notify.Options{BaseURL: "https://health.example", EmailCap: -1})
		ev := incident.Event{Kind: incident.Opened, At: now, Incident: incident.Incident{ID: id, ServiceID: 7, Service: "openai", ServiceName: "OpenAI",
			Severity: status.Major, Current: status.Major, StartedAt: now.Add(-20 * time.Minute), Summary: "Elevated error rates."}}

		var lock *sql.Conn

		if c.locked > 0 {
			if lock, err = db.Conn(ctx); err != nil {
				t.Fatal(err)
			}

			if _, err := lock.ExecContext(ctx, `LOCK TABLES alert_deliveries WRITE`); err != nil {
				t.Fatal(err)
			}
		}

		var wg sync.WaitGroup

		start := time.Now()

		wg.Go(func() { d.HandleIncident(ctx, ev) })

		if c.held > 0 {
			time.Sleep(20 * time.Millisecond)

			for range 60 {
				wg.Go(func() {
					conn, err := pool.Conn(ctx)
					if err != nil {
						return
					}
					defer conn.Close()

					time.Sleep(time.Until(start.Add(c.held)))
				})
			}
		}

		if lock != nil {
			time.Sleep(c.locked)

			if _, err := lock.ExecContext(ctx, `UNLOCK TABLES`); err != nil {
				t.Fatal(err)
			}

			lock.Close()
		}

		wg.Wait()

		eventually(t, 90*time.Second, "every team is told, "+c.name, func() bool { told, _ := mail.count(); return told == teams })
		t.Logf("%s: all told after %s", c.name, time.Since(start).Round(time.Second))

		// The late claims have run out, and have sent nothing again.
		time.Sleep(3 * time.Second)

		if told, emails := mail.count(); told != teams || emails != teams {
			t.Errorf("%s: %d emails to %d teams, want %d", c.name, emails, told, teams)
		}

		if n := count(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE status = 'sent' AND incident_id = ?`, id); n != teams {
			t.Errorf("%s: %d deliveries marked sent", c.name, n)
		}
	}
}

// I166: the channels locked for longer than one question to the database may
// take delay the first alert and do not drop it.
func TestI166LockedChannelsDelayAnAlertAndDropNone(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	ctx, st := context.Background(), &store.Store{DB: db}
	now := time.Now().UTC().Truncate(time.Second)

	team, _ := person(t, st, "locked@example.com", "pro")

	if _, err := st.CreateAlertChannel(ctx, store.AlertChannel{TeamID: team, Kind: account.ChannelEmail, Target: "locked@example.com", Enabled: true}, now); err != nil {
		t.Fatal(err)
	}

	if _, err := st.CreateAlertRule(ctx, store.AlertRule{TeamID: team, ServiceID: 7, Kind: store.RuleStatus, MinSeverity: 2}, now); err != nil {
		t.Fatal(err)
	}

	mail := &tally{got: map[string]int{}}
	d := notify.NewDispatcher(st, nil, mail, notify.Options{BaseURL: "https://health.example", EmailCap: -1})

	lock, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	if _, err := lock.ExecContext(ctx, `LOCK TABLES alert_channels WRITE`); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		d.HandleIncident(ctx, incident.Event{Kind: incident.Opened, At: now, Incident: incident.Incident{ID: 201, ServiceID: 7, Service: "openai",
			ServiceName: "OpenAI", Severity: status.Major, Current: status.Major, StartedAt: now.Add(-time.Minute), Summary: "Elevated error rates."}})
	}()

	time.Sleep(40 * time.Second)

	if _, err := lock.ExecContext(ctx, `UNLOCK TABLES`); err != nil {
		t.Fatal(err)
	}

	<-done
	eventually(t, 30*time.Second, "the team is told", func() bool { told, _ := mail.count(); return told == 1 })
}
