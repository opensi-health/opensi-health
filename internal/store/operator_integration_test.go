//go:build integration

package store

import (
	"reflect"
	"testing"
	"time"
)

// The operators' overview counts what is there on a real database, and
// nothing on an empty one.
func TestTheOverviewCountsWhatIsThere(t *testing.T) {
	t.Parallel()

	s, db := itStore(t)
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)

	empty := OperatorWork{Places: map[string]int{}, AlertsFailed: map[string]int{}}
	if got, err := s.OperatorWork(itCtx, now); err != nil || !reflect.DeepEqual(got, empty) {
		t.Fatalf("empty: %+v, %v", got, err)
	}

	user, team := itTeam(t, s, "a@example.com", "pro")

	up, err := s.CreateService(itCtx, svc(team, "up"), 20, true, now)
	if err != nil {
		t.Fatal(err)
	}

	down, err := s.CreateService(itCtx, svc(team, "down"), 20, true, now)
	if err != nil {
		t.Fatal(err)
	}

	do := func(q string, args ...any) {
		t.Helper()

		if _, err := db.ExecContext(itCtx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	do(`INSERT INTO private_outages (target_id, started_at, ended_at, reason) VALUES (?, ?, NULL, 'timeout'), (?, ?, ?, 'timeout')`,
		down, T(now.Add(-time.Hour)), up, T(now.Add(-3*time.Hour)), T(now.Add(-2*time.Hour)))
	do(`INSERT INTO teams (id, owner_id, name, plan, created_at) VALUES (900, NULL, 'guest', 'free', ?)`, T(now))
	do(`INSERT INTO alert_channels (id, team_id, kind, target, enabled, created_at) VALUES
		(1, ?, 'email', 'a', 1, ?), (2, ?, 'slack', 'b', 1, ?), (3, 900, 'discord', 'c', 1, ?), (4, ?, 'webhook', 'd', 0, ?)`,
		team, T(now), team, T(now), T(now), team, T(now))

	for i, d := range []struct {
		channel int
		status  string
		ago     time.Duration
	}{{1, DeliveryFailed, time.Hour}, {2, DeliveryFailed, 2 * time.Hour}, {2, DeliveryFailed, 3 * time.Hour}, {2, DeliveryFailed, 30 * time.Hour},
		{1, DeliverySent, time.Hour}, {1, DeliveryCapped, time.Hour}} {
		do(`INSERT INTO alert_deliveries (team_id, rule_id, channel_id, event, dedupe_key, status, created_at) VALUES (?, 1, ?, 'opened', ?, ?, ?)`,
			team, d.channel, i, d.status, T(now.Add(-d.ago)))
	}

	// A test alert is somebody trying their own channel, not an alert that
	// was owed.
	for i, status := range []string{DeliveryFailed, DeliveryCapped} {
		do(`INSERT INTO alert_deliveries (team_id, rule_id, channel_id, event, dedupe_key, status, created_at) VALUES (?, 1, 1, 'test', ?, ?, ?)`,
			team, 100+i, status, T(now.Add(-time.Hour)))
	}

	do(`INSERT INTO subscriptions (team_id, provider, external_id, plan, status, updated_at) VALUES (?, 'dodo', 'x1', 'pro', 'past_due', ?), (900, 'dodo', 'x2', 'pro', 'active', ?)`,
		team, T(now), T(now))
	do(`INSERT INTO owner_claims (id, user_id, service_id, domain, token, stop, created_at, proved_at) VALUES
		(1, ?, 11, 'x.example', 't', 's1', ?, ?), (2, ?, 12, 'y.example', 't', 's2', ?, NULL)`, user, T(now), T(now), user, T(now))
	do(`INSERT INTO owner_requests (claim_id, field, value, source_url, state, created_at) VALUES (1, 'name', 'v', 'u', 'open', ?), (1, 'name', 'v', 'u', 'done', ?)`, T(now), T(now))

	_, stopped := itTeam(t, s, "b@example.com", "free")
	do(`INSERT INTO subscriptions (team_id, provider, external_id, plan, status, updated_at) VALUES (?, 'dodo', 'x3', 'pro', 'halted', ?)`, stopped, T(now))

	want := OperatorWork{Corrections: 1, PaymentsLate: 1, LateWho: []string{"a@example.com"}, PaymentsStopped: 1, StoppedWho: []string{"b@example.com"}, AlertsCapped: 1, AlertsFailed: map[string]int{"email": 1, "slack": 2},
		Claims: 1, Websites: 2, WebsitesDown: 1, NoAccount: 1, Places: map[string]int{"email": 1, "slack": 1, "discord": 1}}

	if got, err := s.OperatorWork(itCtx, now); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v, %v\nwant %+v", got, err, want)
	}
}
