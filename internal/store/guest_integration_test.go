//go:build integration

package store

import (
	"maps"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"gofr.dev/pkg/gofr/migration"

	"github.com/opensi-health/opensi-health/migrations"
)

func itGuest(t *testing.T, s *Store, token, where string, services ...uint32) Guest {
	t.Helper()

	g, err := s.CreateGuest(itCtx, token, where, AlertChannel{Kind: "slack", Target: "#alerts", SecretEnc: []byte("sealed")}, services, 1, at)
	if err != nil {
		t.Fatalf("CreateGuest: %v", err)
	}

	return g
}

func itGuestRules(t *testing.T, s *Store, team uint64) []uint32 {
	t.Helper()

	rs, err := s.AlertRules(itCtx, team)
	if err != nil {
		t.Fatal(err)
	}

	var out []uint32
	for _, r := range rs {
		out = append(out, r.ServiceID)
	}

	slices.Sort(out)

	return out
}

// A guest is a Free team that nobody owns: an alert finds it, its link opens
// it, and when it goes everything of it goes.
func TestITGuests(t *testing.T) {
	s, db := itStore(t)
	_, team := itTeam(t, s, "a@example.test", "")

	users, before, err := s.AdminCounts(itCtx)
	if err != nil {
		t.Fatal(err)
	}

	g := itGuest(t, s, "token-1", "where-1", 7, 8)

	got, ok, err := s.GuestByToken(itCtx, "token-1")
	if err != nil || !ok || got.TeamID != g.TeamID || got.ChannelID != g.ChannelID || got.Kind != "slack" || got.Target != "#alerts" || string(got.SecretEnc) != "sealed" || !got.Enabled {
		t.Fatalf("GuestByToken = %+v, %v, %v", got, ok, err)
	}

	if _, ok, err := s.GuestByToken(itCtx, "token-2"); ok || err != nil {
		t.Errorf("another token opens it: %v", err)
	}

	ms, err := s.MatchingRules(itCtx, 7, RuleStatus, 4)
	if err != nil || len(ms) != 1 || ms[0].TeamID != g.TeamID || ms[0].Plan != "free" || !ms[0].Guest {
		t.Errorf("MatchingRules = %+v, %v", ms, err)
	}

	if cs, err := s.EnabledChannels(itCtx, g.TeamID); err != nil || len(cs) != 1 {
		t.Errorf("EnabledChannels = %+v, %v", cs, err)
	}

	row, ok, err := s.TeamByID(itCtx, g.TeamID)
	if err != nil || !ok || row.OwnerID != 0 {
		t.Errorf("TeamByID = %+v, %v, %v", row, ok, err)
	}

	// Nobody signed up, so nobody is counted.
	if n, after, err := s.AdminCounts(itCtx); err != nil || n != users || !maps.Equal(after, before) {
		t.Errorf("AdminCounts went from %v to %v, %v", before, after, err)
	}

	if err := s.SetGuestRules(itCtx, g.TeamID, []uint32{8, 9}, 2, at); err != nil || !slices.Equal(itGuestRules(t, s, g.TeamID), []uint32{8, 9}) {
		t.Errorf("SetGuestRules: %v, %v", itGuestRules(t, s, g.TeamID), err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM alert_rules WHERE team_id = ? AND min_severity = 2`, g.TeamID); n != 2 {
		t.Errorf("%d rules have the new severity", n)
	}

	if err := s.SetGuestRules(itCtx, team, []uint32{1}, 1, at); err == nil || len(itGuestRules(t, s, team)) != 0 {
		t.Error("the rules of a signed-in team were set")
	}

	// Its channel stops and starts; a signed-in team's does not.
	ch, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "slack", Target: "t", SecretEnc: []byte("x")}, at)
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []uint64{ch, g.ChannelID} {
		if err := s.StopGuest(itCtx, id); err != nil {
			t.Fatal(err)
		}
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM alert_channels WHERE id = ? AND enabled = 1`, ch); n != 1 {
		t.Error("a signed-in team's channel was stopped")
	}

	if got, _, _ := s.GuestByToken(itCtx, "token-1"); got.Enabled {
		t.Error("the guest's channel was not stopped")
	}

	if err := s.WakeGuest(itCtx, g.ChannelID); err != nil {
		t.Fatal(err)
	}

	if got, _, _ := s.GuestByToken(itCtx, "token-1"); !got.Enabled {
		t.Error("the guest's channel was not started")
	}

	// Failures count only in a row, and only the last ones. A send under way
	// is not one.
	// The failures say that the address is gone: two in a row stop it.
	for i, outcome := range []string{DeliveryFailed, DeliverySent, DeliveryFailed, DeliveryPending, DeliveryFailed} {
		id, _, err := s.InsertDelivery(itCtx, Delivery{TeamID: g.TeamID, ChannelID: g.ChannelID, Event: "test", DedupeKey: string(rune('a' + i))}, at)
		if err != nil {
			t.Fatal(err)
		}

		if outcome != DeliveryPending {
			said := ""
			if outcome == DeliveryFailed {
				said = AnsweredError + []string{"404", "410"}[i/2%2] + " (hooks.slack.com)"
			}

			if err := s.FinishDelivery(itCtx, id, outcome, said, at); err != nil {
				t.Fatal(err)
			}
		}

		if err := s.SilenceGuest(itCtx, g.TeamID, g.ChannelID); err != nil {
			t.Fatal(err)
		}

		if got, _, _ := s.GuestByToken(itCtx, "token-1"); got.Enabled != (i < 4) {
			t.Errorf("after %d sends: on %v", i+1, got.Enabled)
		}
	}

	// The same place again replaces it: one place, one set of alerts.
	n := itGuest(t, s, "token-3", "where-1", 7)
	if string(n.Replaced) != "sealed" {
		t.Errorf("replaced %q", n.Replaced)
	}

	if _, ok, _ := s.GuestByToken(itCtx, "token-1"); ok || len(itGuestRules(t, s, g.TeamID)) != 0 {
		t.Error("the first set is still there")
	}

	if gone, err := s.DeleteGuest(itCtx, team); gone || err != nil {
		t.Errorf("a signed-in team was deleted: %v", err)
	}

	if gone, err := s.DeleteGuest(itCtx, n.TeamID); !gone || err != nil {
		t.Errorf("DeleteGuest = %v, %v", gone, err)
	}

	// The mark of a social post has no team: it stays, or the post would go
	// out again.
	if _, _, err := s.InsertDelivery(itCtx, Delivery{IncidentID: 3, Event: "social-x-open", DedupeKey: "social"}, at); err != nil {
		t.Fatal(err)
	}

	// A send that was under way can leave a row: the daily job takes it, and
	// leaves the others.
	for i, id := range []uint64{n.TeamID, team} {
		if _, _, err := s.InsertDelivery(itCtx, Delivery{TeamID: id, ChannelID: ch, Event: "test", DedupeKey: string(rune('x' + i))}, at); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.PruneDeliveries(itCtx); err != nil {
		t.Fatal(err)
	}

	if left := itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE team_id = ?`, team); left != 1 {
		t.Error("the record of a team that is there was deleted")
	}

	if left := itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE team_id NOT IN (0, ?)`, team); left != 0 {
		t.Errorf("%d rows of guests that are gone", left)
	}

	if left := itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE team_id = 0 AND dedupe_key = 'social'`); left != 1 {
		t.Error("the mark of a social post was deleted")
	}

	for _, table := range []string{"alert_rules", "guest_links"} {
		if left := itCount(t, db, `SELECT COUNT(*) FROM `+table); left != 0 {
			t.Errorf("%d rows left in %s", left, table)
		}
	}

	if left := itCount(t, db, `SELECT COUNT(*) FROM teams`); left != 1 {
		t.Errorf("%d teams left, want the signed-in one", left)
	}
}

// A guest that was stopped goes, with everything of it, once nothing has been
// sent to it for ninety days. Those that are on, or were tried since, stay.
func TestITGuestsStoppedLongAgoAreDeleted(t *testing.T) {
	s, db := itStore(t)

	guests := map[string]Guest{}

	for name, last := range map[string]time.Duration{"old": 0, "tried since": 2 * 24 * time.Hour, "on": 0} {
		g := itGuest(t, s, name, name, 7)
		guests[name] = g

		if _, _, err := s.InsertDelivery(itCtx, Delivery{TeamID: g.TeamID, ChannelID: g.ChannelID, Event: "opened", DedupeKey: name}, at.Add(last)); err != nil {
			t.Fatal(err)
		}

		if name != "on" {
			if err := s.StopGuest(itCtx, g.ChannelID); err != nil {
				t.Fatal(err)
			}
		}
	}

	left := func() int { return itCount(t, db, `SELECT COUNT(*) FROM guest_links`) }

	if err := s.PruneGuests(itCtx, at.Add(GuestKept-time.Hour)); err != nil || left() != 3 {
		t.Fatalf("before the ninety days: %d left, %v", left(), err)
	}

	if err := s.PruneGuests(itCtx, at.Add(GuestKept+24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if _, ok, _ := s.GuestByToken(itCtx, "old"); ok || left() != 2 {
		t.Errorf("%d left", left())
	}

	for _, table := range []string{"alert_channels", "alert_rules", "alert_deliveries", "teams"} {
		column := "team_id"
		if table == "teams" {
			column = "id"
		}

		if n := itCount(t, db, `SELECT COUNT(*) FROM `+table+` WHERE `+column+` = ?`, guests["old"].TeamID); n != 0 {
			t.Errorf("%d rows left in %s", n, table)
		}
	}
}

// Guests on a host are counted, whatever the case of its name, without the
// stopped ones and the one being set up again. What a guest was told is under
// way can be read by its place.
func TestITGuestsOfAHostAndOfAPlace(t *testing.T) {
	s, db := itStore(t)

	var made []Guest

	for i, target := range []string{"hooks.example.com ••••aaaa", "hooks.example.com ••••bbbb", "hooks.example.com ••••cccc", "hooks.example.community ••••dddd"} {
		name := string(rune('a' + i))

		g, err := s.CreateGuest(itCtx, name, name, AlertChannel{Kind: "webhook", Target: target, SecretEnc: []byte("s")}, []uint32{7}, 1, at)
		if err != nil {
			t.Fatal(err)
		}

		made = append(made, g)
	}

	if err := s.StopGuest(itCtx, made[2].ChannelID); err != nil {
		t.Fatal(err)
	}

	for except, want := range map[string]int{"": 2, "a": 1} {
		if n, err := s.GuestsAt(itCtx, "HOOKS.example.com", except); err != nil || n != want {
			t.Errorf("except %q: %d, %v, want %d", except, n, err, want)
		}
	}

	if n, err := s.GuestsAt(itCtx, "hooks_example.com", ""); err != nil || n != 0 {
		t.Errorf("an underscore matches any character: %d, %v", n, err)
	}

	// Incident 5 is over; only those still open count.
	for id := 1; id <= 5; id++ {
		var over any
		if id == 5 {
			over = T(at)
		}

		if _, err := db.ExecContext(itCtx, `INSERT INTO incidents (id, service_id, severity, started_at, resolved_at, summary, affected) VALUES (?, 7, 3, ?, ?, 's', '{}')`,
			id, T(at), over); err != nil {
			t.Fatal(err)
		}
	}

	for i, d := range []struct {
		incident      uint64
		event, status string
	}{{1, "opened", DeliverySent}, {1, "updated", DeliverySent}, {2, "ongoing", DeliverySent}, {3, "opened", DeliveryFailed}, {4, "resolved", DeliverySent}, {0, "test", DeliverySent}, {5, "opened", DeliverySent}} {
		id, _, err := s.InsertDelivery(itCtx, Delivery{TeamID: made[0].TeamID, ChannelID: made[0].ChannelID, IncidentID: d.incident, Event: d.event, DedupeKey: string(rune('k' + i))}, at)
		if err != nil {
			t.Fatal(err)
		}

		if err := s.FinishDelivery(itCtx, id, d.status, "", at); err != nil {
			t.Fatal(err)
		}
	}

	told, err := s.GuestAnnounced(itCtx, "a")
	slices.Sort(told)

	if err != nil || !slices.Equal(told, []uint64{1, 2}) {
		t.Errorf("told %v, %v", told, err)
	}

	if told, err := s.GuestAnnounced(itCtx, "b"); err != nil || len(told) != 0 {
		t.Errorf("another place was told %v, %v", told, err)
	}
}

// Other failures stop a guest only when there are five in a row and the last
// came a day after the first; one "gone" after another failure does not.
func TestITGuestsFailuresOverADay(t *testing.T) {
	s, _ := itStore(t)

	n := 0

	for name, tc := range map[string]struct {
		said    []string // "" arrived
		apart   time.Duration
		stopped bool
	}{
		"five in an hour":     {[]string{"500", "500", "500", "500", "500", "500"}, time.Minute, false},
		"five over less":      {[]string{"500", "500", "500", "500", "500"}, 6*time.Hour - time.Second, false},
		"five over a day":     {[]string{"500", "500", "500", "500", "500"}, 6 * time.Hour, true},
		"four over days":      {[]string{"500", "500", "500", "500"}, 48 * time.Hour, false},
		"one arrived between": {[]string{"500", "500", "500", "", "500", "500", "500", "500"}, 7 * time.Hour, false},
		"a failure then gone": {[]string{"500", "404"}, time.Hour, false},
		"gone twice":          {[]string{"500", "404", "410"}, time.Hour, true},
	} {
		g := itGuest(t, s, name, name, 7)

		for i, code := range tc.said {
			n++
			when := at.Add(time.Duration(i) * tc.apart)

			id, _, err := s.InsertDelivery(itCtx, Delivery{TeamID: g.TeamID, ChannelID: g.ChannelID, Event: "opened", DedupeKey: "k" + strconv.Itoa(n)}, when)
			if err != nil {
				t.Fatal(err)
			}

			outcome, said := DeliverySent, ""
			if code != "" {
				outcome, said = DeliveryFailed, AnsweredError+code+" (h.example)"
			}

			if err := s.FinishDelivery(itCtx, id, outcome, said, when); err != nil {
				t.Fatal(err)
			}

			if err := s.SilenceGuest(itCtx, g.TeamID, g.ChannelID); err != nil {
				t.Fatal(err)
			}
		}

		if got, _, _ := s.GuestByToken(itCtx, name); got.Enabled == tc.stopped {
			t.Errorf("%s: on %v", name, got.Enabled)
		}
	}
}

// More orphan rows than one batch all go, and the others stay.
func TestITPruneDeliveriesInBatches(t *testing.T) {
	s, db := itStore(t)
	_, team := itTeam(t, s, "a@example.test", "")

	for i := range 2*pruneBatch + 100 {
		to := uint64(999999)
		switch {
		case i%700 == 0:
			to = team
		case i%900 == 1:
			to = 0
		}

		if _, _, err := s.InsertDelivery(itCtx, Delivery{TeamID: to, Event: "test", DedupeKey: strconv.Itoa(i)}, at); err != nil {
			t.Fatal(err)
		}
	}

	kept := itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE team_id IN (0, ?)`, team)

	if err := s.PruneDeliveries(itCtx); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries`); n != kept {
		t.Errorf("%d rows left, want %d", n, kept)
	}
}

// Two presses at once for one place leave one set of alerts and no half of
// another.
func TestITGuestsAtOnce(t *testing.T) {
	s, db := itStore(t)

	// From an empty table, where MySQL locks the gap that every new row goes
	// into: two presses for each of two places.
	for round := range 10 {
		var wg sync.WaitGroup

		for i := range 4 {
			wg.Go(func() {
				name := string(rune('a'+round)) + string(rune('a'+i))
				if _, err := s.CreateGuest(itCtx, name, "where"+string(rune('0'+i%2)), AlertChannel{Kind: "slack", Target: "#a", SecretEnc: []byte("s")}, []uint32{7, 8}, 1, time.Now()); err != nil {
					t.Errorf("round %d: %v", round, err)
				}
			})
		}

		wg.Wait()

		for _, table := range []string{"teams", "alert_channels", "guest_links"} {
			if n := itCount(t, db, `SELECT COUNT(*) FROM `+table); n != 2 {
				t.Errorf("round %d: %d rows in %s, want 2", round, n, table)
			}
		}

		if _, err := db.ExecContext(itCtx, `DELETE FROM teams`); err != nil {
			t.Fatal(err)
		}
	}
}

// The migration can run again over itself, with a guest in the table.
func TestITGuestMigrationRunsAgain(t *testing.T) {
	s, db := itStore(t)

	g := itGuest(t, s, "token", "where", 7)

	if err := migrations.All()[20261225000001].UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatal(err)
	}

	if got, ok, err := s.GuestByToken(itCtx, "token"); !ok || err != nil || got.TeamID != g.TeamID {
		t.Errorf("after the second run: %+v, %v, %v", got, ok, err)
	}
}
