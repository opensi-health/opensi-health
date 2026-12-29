//go:build integration

package store

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func itAgent(t *testing.T, s *Store, key string, now time.Time) (team, user uint64) {
	t.Helper()

	team, user, err := s.CreateAgentAccount(itCtx, NewAgentAccount{
		Email: "agent-" + key + "@" + AgentEmailDomain, Team: "Set up by Claude Code", Agent: "Claude Code",
		ClaimHash: itHash("claim " + key), KeyHash: itHash(key), Host: "an account it opened", Scope: "alerts", KeyUntil: now.Add(365 * 24 * time.Hour),
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	return team, user
}

func count(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()

	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

// AG7: what an agent opens is a team like any other, reached by its key
// alone, and no user of ours until a person takes it over.
func TestITAnAgentsAccount(t *testing.T) {
	s, db := itStore(t)
	itTeam(t, s, "ada@example.test", "free")

	team, user := itAgent(t, s, "one", at)

	c, ok, err := s.AppTokenByHash(itCtx, itHash("one"), at)
	if err != nil || !ok || !c.Unclaimed || c.Token.Kind != AppKey || c.Grant.TeamID != team || c.Grant.UserID != user || c.Grant.Scope != "alerts" {
		t.Fatalf("%+v, %v, %v", c, ok, err)
	}

	if err := s.ExtendAppKey(itCtx, itHash("one"), at.Add(700*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if c, _, _ = s.AppTokenByHash(itCtx, itHash("one"), at.Add(500*24*time.Hour)); !c.Token.ExpiresAt.Equal(at.Add(700 * 24 * time.Hour)) {
		t.Errorf("the key ends %s", c.Token.ExpiresAt)
	}

	if users, plans, err := s.AdminCounts(itCtx); err != nil || users != 1 || plans["free"] != 1 {
		t.Errorf("counted %d users, plans %v, %v", users, plans, err)
	}

	itAgent(t, s, "two", at.Add(-48*time.Hour))

	if all, recent, err := s.CountAgentAccounts(itCtx, at.Add(-24*time.Hour)); all != 2 || recent != 1 || err != nil {
		t.Errorf("%d unclaimed, %d recent, %v", all, recent, err)
	}

	if _, err := db.Exec(`INSERT INTO audit_log (at, team_id, actor_user_id, action, target_type, target_id, outcome, detail) VALUES (?, ?, ?, 'agent.open', '', '', 'ok', '{}')`,
		T(at), team, user); err != nil {
		t.Fatal(err)
	}

	rows, _, err := s.AuditByTeam(itCtx, team, 0, 0, 10)
	if err != nil || len(rows) != 1 || rows[0].ActorName != "Agent “Claude Code”" || rows[0].ActorEmail != "" {
		t.Errorf("%+v, %v", rows, err)
	}
}

// AG11: of two people with one link at once, one gets the account, whole.
func TestITAClaimLinkWorksOnce(t *testing.T) {
	s, db := itStore(t)
	ada, adas := itTeam(t, s, "ada@example.test", "free")
	bob, bobs := itTeam(t, s, "bob@example.test", "free")

	team, user := itAgent(t, s, "one", at)
	itRules(t, s, user, team, 1, 2)

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins []uint64
	)

	for _, p := range []uint64{ada, bob} {
		wg.Add(1)

		go func() {
			defer wg.Done()

			got, ok, err := s.ClaimAgentAccount(itCtx, itHash("claim one"), p, "Set up by Claude Code", "projects alerts", 2, 0, at)
			if err != nil {
				t.Error(err)
			}

			if ok && got == team {
				mu.Lock()
				wins = append(wins, p)
				mu.Unlock()
			}
		}()
	}

	wg.Wait()

	if len(wins) != 1 {
		t.Fatalf("%d people got it", len(wins))
	}

	owner := wins[0]

	if n := count(t, db, `SELECT COUNT(*) FROM teams t JOIN team_members m ON m.team_id = t.id WHERE t.id = ? AND t.owner_id = ? AND m.user_id = ? AND m.role = 'owner'`, team, owner, owner); n != 1 {
		t.Error("the account is not theirs")
	}

	if n := count(t, db, `SELECT COUNT(*) FROM users WHERE id = ?`, user) + count(t, db, `SELECT COUNT(*) FROM team_members WHERE user_id = ?`, user); n != 0 {
		t.Error("the placeholder is still there")
	}

	if n := count(t, db, `SELECT COUNT(*) FROM alert_rules WHERE team_id = ? AND user_id = ?`, team, owner); n != 2 {
		t.Errorf("%d alerts are theirs", n)
	}

	if c, ok, err := s.AppTokenByHash(itCtx, itHash("one"), at); err != nil || !ok || c.Unclaimed || c.Grant.UserID != owner || c.Grant.Scope != "projects alerts" {
		t.Errorf("%+v, %v, %v", c, ok, err)
	}

	if gone, err := s.DeleteUnclaimed(itCtx, team, func(AgentAccount) bool { return true }); gone || err != nil {
		t.Errorf("an account of a person was ended: %v", err)
	}

	// Without the agent, its key opens nothing.
	other, _ := itAgent(t, s, "two", at)
	if _, _, err := s.ClaimAgentAccount(itCtx, itHash("claim two"), owner, "x", "", 2, 0, at); !errors.Is(err, ErrOwnsMany) {
		t.Fatalf("more accounts than one may own: %v", err)
	}

	if _, ok, err := s.ClaimAgentAccount(itCtx, itHash("claim two"), owner, "x", "", 3, 0, at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if _, ok, _ := s.AppTokenByHash(itCtx, itHash("two"), at); ok {
		t.Error("the key of an agent that was cut off works")
	}

	_ = other

	// Their own team was never used, so it goes; one that holds anything, or
	// belongs to somebody else, stays.
	mine, theirs, them := adas, bobs, bob
	if owner == bob {
		mine, theirs, them = bobs, adas, ada
	}

	if ok, err := s.ReplaceEmptyTeam(itCtx, owner, theirs, team, "salt", at); ok || err != nil {
		t.Errorf("another person's team was replaced: %v", err)
	}

	itRules(t, s, them, theirs, 3)

	if ok, err := s.ReplaceEmptyTeam(itCtx, them, theirs, team, "salt", at); ok || err != nil {
		t.Errorf("a team in use was replaced: %v", err)
	}

	if ok, err := s.ReplaceEmptyTeam(itCtx, owner, team, mine, "salt", at); ok || err != nil {
		t.Errorf("the account that was taken over was replaced: %v", err)
	}

	// While a payment page may still be paid, the team stays.
	if there, err := s.NoteCheckout(itCtx, mine, at.Add(time.Minute)); !there || err != nil {
		t.Fatal(there, err)
	}

	if there, err := s.NoteCheckout(itCtx, mine, at.Add(time.Minute)); !there || err != nil {
		t.Errorf("twice in one moment: %v, %v", there, err)
	}

	if ok, err := s.ReplaceEmptyTeam(itCtx, owner, mine, team, "salt", at); ok || err != nil {
		t.Errorf("a team with an open payment page was replaced: %v", err)
	}

	if there, err := s.NoteCheckout(itCtx, mine, at.Add(-time.Minute)); !there || err != nil {
		t.Fatal(there, err)
	}

	if there, err := s.NoteCheckout(itCtx, 987654, at); there || err != nil {
		t.Errorf("a payment page for a team that is gone: %v, %v", there, err)
	}

	if _, err := db.Exec(`INSERT INTO audit_log (at, team_id, actor_user_id, action, target_type, target_id, outcome, detail) VALUES (?, ?, ?, 'signin.email', '', '', 'ok', '{}')`, T(at), mine, owner); err != nil {
		t.Fatal(err)
	}

	if ok, err := s.ReplaceEmptyTeam(itCtx, owner, mine, team, "salt", at); !ok || err != nil {
		t.Errorf("the empty team was kept: %v", err)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM audit_log WHERE team_id = ? AND action = 'signin.email'`, team); n != 1 {
		t.Error("what they did before is no longer in their log")
	}

	ms, err := s.Memberships(itCtx, owner)
	if err != nil || len(ms) != 2 || !ms[0].Taken || !ms[1].Taken {
		t.Errorf("%+v, %v", ms, err)
	}
}

// Every table that holds something of a team is looked at before a team
// counts as empty, so that a table added later is not forgotten.
func TestITEmptyTeamLooksEverywhere(t *testing.T) {
	_, db := itStore(t)

	rows, err := db.Query(`SELECT DISTINCT table_name FROM information_schema.columns WHERE table_schema = DATABASE() AND column_name = 'team_id'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	// A session only shows a team, and moves to the other one.
	fine := []string{"sessions"}
	n := 0

	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}

		n++

		if !slices.Contains(fine, name) && !strings.Contains(emptyTeamSQL, " "+name+" ") {
			t.Errorf("%s holds something of a team, and nobody looks there", name)
		}
	}

	if n < 10 {
		t.Fatalf("only %d tables", n)
	}
}

// AG10: an account that ends takes everything of it along, and nothing else.
func TestITAnUnusedAgentsAccountIsRemovedWhole(t *testing.T) {
	s, db := itStore(t)
	itTeam(t, s, "ada@example.test", "free")

	before := map[string]int{}
	tables := []string{"users", "teams", "team_members", "app_grants", "app_tokens", "agent_accounts", "alert_rules", "alert_channels", "alert_deliveries", "audit_log"}

	for _, x := range tables {
		before[x] = count(t, db, `SELECT COUNT(*) FROM `+x)
	}

	team, user := itAgent(t, s, "one", at)
	itRules(t, s, user, team, 1, 2)

	for _, q := range []string{
		`INSERT INTO alert_channels (team_id, kind, name, target, enabled, created_at) VALUES (?, 'slack', '', 'hooks.slack.com ••••1234', 1, '2026-12-01')`,
		`INSERT INTO audit_log (at, team_id, actor_user_id, action, target_type, target_id, outcome, detail) VALUES ('2026-12-01', ?, 0, 'agent.open', '', '', 'ok', '{}')`,
	} {
		if _, err := db.Exec(q, team); err != nil {
			t.Fatal(err)
		}
	}

	chans, err := s.AlertChannels(itCtx, team)
	if err != nil || len(chans) != 1 {
		t.Fatalf("%+v, %v", chans, err)
	}

	if _, err := db.Exec(`INSERT INTO alert_deliveries (team_id, rule_id, channel_id, event, dedupe_key, status, created_at, sent_at) VALUES (?, 0, ?, 'x', 'k', 'sent', ?, ?)`,
		team, chans[0].ID, T(at), T(at.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}

	a, ok, err := s.UnclaimedAgentAccount(itCtx, team)
	if err != nil || !ok || a.Places != 1 || !a.DeliveredAt.Equal(at.Add(time.Hour)) || !a.UsedAt.IsZero() || a.Agent != "Claude Code" {
		t.Fatalf("%+v, %v, %v", a, ok, err)
	}

	if err := s.MarkAgentWarned(itCtx, team, at); err != nil {
		t.Fatal(err)
	}

	if list, err := s.UnclaimedAgentAccounts(itCtx); err != nil || len(list) != 1 || !list[0].WarnedAt.Equal(at) {
		t.Fatalf("%+v, %v", list, err)
	}

	if gone, err := s.DeleteUnclaimed(itCtx, team, func(a AgentAccount) bool { return a.Places != 1 || a.Agent != "Claude Code" }); gone || err != nil {
		t.Fatal("removed against what the record says now", err)
	}

	if gone, err := s.DeleteUnclaimed(itCtx, team, func(AgentAccount) bool { return true }); !gone || err != nil {
		t.Fatal(gone, err)
	}

	for _, x := range tables {
		if n := count(t, db, `SELECT COUNT(*) FROM `+x); n != before[x] {
			t.Errorf("%s holds %d rows, and held %d", x, n, before[x])
		}
	}
}

// AG11: a person removes an account they took over, whole, and lands in the
// one they keep. One that is theirs from the start, or holds a plan, a payment
// or somebody else, stays.
func TestITATakenAccountCanBeRemoved(t *testing.T) {
	s, db := itStore(t)
	ada, own := itTeam(t, s, "ada@example.test", "free")
	bob, bobs := itTeam(t, s, "bob@example.test", "free")

	team, _ := itAgent(t, s, "one", at)
	if _, ok, err := s.ClaimAgentAccount(itCtx, itHash("claim one"), ada, "Set up by x", "projects", 2, 0, at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	itRules(t, s, ada, team, 1)

	if _, err := db.Exec(`INSERT INTO sessions (id, user_id, team_id, csrf, created_at, expires_at) VALUES (?, ?, ?, 'c', ?, ?)`,
		itHash("session"), ada, team, T(at), T(at.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}

	stays := func(why string, user, from, to uint64) {
		t.Helper()

		if _, gone, err := s.RemoveTaken(itCtx, user, from, to, "", "salt", at, at); gone || err != nil {
			t.Errorf("%s: removed %v, %v", why, gone, err)
		}
	}

	stays("their own account", ada, own, team)
	stays("somebody else's", bob, team, bobs)
	stays("nowhere to go", ada, team, team)
	stays("to somebody else's", ada, team, bobs)

	for why, q := range map[string][2]string{
		"a plan":         {`UPDATE teams SET plan = 'pro' WHERE id = ?`, `UPDATE teams SET plan = 'free' WHERE id = ?`},
		"a payment":      {`INSERT INTO subscriptions (team_id, provider, external_id, plan, status, updated_at) VALUES (?, 'dodo', 'sub_x', 'pro', 'canceled', '2026-12-01')`, `DELETE FROM subscriptions WHERE team_id = ?`},
		"a member":       {`INSERT INTO team_members (team_id, user_id, role, created_at) SELECT ?, id, 'member', '2026-12-01' FROM users WHERE email = 'bob@example.test'`, `DELETE FROM team_members WHERE team_id = ? AND role = 'member'`},
		"a plan before":  {`INSERT INTO audit_log (at, team_id, actor_user_id, action, target_type, target_id, outcome, detail) VALUES ('2020-01-01', ?, 0, 'billing.plan_changed', '', '', 'ok', '{}')`, `DELETE FROM audit_log WHERE team_id = ? AND action = 'billing.plan_changed'`},
		"a new checkout": {`UPDATE teams SET checkout_at = '2030-01-01' WHERE id = ?`, `UPDATE teams SET checkout_at = '2020-01-01' WHERE id = ?`},
	} {
		if _, err := db.Exec(q[0], team); err != nil {
			t.Fatalf("%s: %v", why, err)
		}

		stays(why, ada, team, own)

		if _, err := db.Exec(q[1], team); err != nil {
			t.Fatal(err)
		}
	}

	if to, gone, err := s.RemoveTaken(itCtx, ada, team, own, "", "salt", at, at); !gone || to != own || err != nil {
		t.Fatal(to, gone, err)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM sessions WHERE team_id = ? AND csrf <> 'c' AND LENGTH(csrf) = 64`, own); n != 1 {
		t.Error("the person was signed out, left in an account that is gone, or their old forms still work")
	}

	// Somebody with no other account gets a new one.
	eve, eves := itTeam(t, s, "eve@example.test", "free")
	only, _ := itAgent(t, s, "two", at)

	if _, ok, err := s.ClaimAgentAccount(itCtx, itHash("claim two"), eve, "x", "", 2, 0, at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if ok, err := s.ReplaceEmptyTeam(itCtx, eve, eves, only, "salt", at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	fresh, gone, err := s.RemoveTaken(itCtx, eve, only, 0, "eve's team", "salt", at, at)
	if ms, _ := s.Memberships(itCtx, eve); !gone || err != nil || len(ms) != 1 || ms[0].TeamID != fresh || ms[0].Role != RoleOwner || ms[0].Taken || ms[0].Name != "eve's team" {
		t.Errorf("%v, %v, %+v", gone, err, ms)
	}

	for _, x := range []string{"teams WHERE id", "alert_rules WHERE team_id", "app_grants WHERE team_id", "agent_accounts WHERE team_id", "audit_log WHERE team_id"} {
		if count(t, db, `SELECT COUNT(*) FROM `+x+` = ?`, team) != 0 {
			t.Errorf("%s is left", x)
		}
	}
}

// AG9: until a person takes it over, an account's webhooks are sent apart from
// everybody else's and stopped when they are dead, and its places are not
// counted among people's.
func TestITAnAgentsPlacesAreSentApart(t *testing.T) {
	s, db := itStore(t)
	ada, own := itTeam(t, s, "ada@example.test", "free")
	team, user := itAgent(t, s, "one", at)

	itRules(t, s, ada, own, 7)
	itRules(t, s, user, team, 7)

	ids := map[uint64]uint64{}

	for _, x := range []uint64{own, team} {
		id, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: x, Kind: "slack", Target: "x", SecretEnc: []byte("s"), Enabled: true}, at)
		if err != nil {
			t.Fatal(err)
		}

		ids[x] = id
	}

	apart := func(want bool) {
		t.Helper()

		ms, err := s.MatchingRules(itCtx, 7, RuleStatus, 3)
		if err != nil || len(ms) != 2 {
			t.Fatalf("%+v, %v", ms, err)
		}

		for _, m := range ms {
			if m.Guest != (want && m.TeamID == team) {
				t.Errorf("%+v, want apart %v", m, want)
			}
		}

		w, err := s.OperatorWork(itCtx, at)
		if n := w.Places["slack"]; err != nil || (n == 1) != want {
			t.Errorf("%d places are counted, %v", n, err)
		}

		for _, id := range ids {
			if err := s.StopGuest(itCtx, id); err != nil {
				t.Fatal(err)
			}
		}

		on := count(t, db, `SELECT COUNT(*) FROM alert_channels WHERE enabled = 1`)
		if want && on != 1 || !want && on != 2 {
			t.Errorf("%d places are on after the dead ones were stopped", on)
		}

		if _, err := db.Exec(`UPDATE alert_channels SET enabled = 1`); err != nil {
			t.Fatal(err)
		}
	}

	apart(true)

	// It has a place that the person was not shown.
	if _, _, err := s.ClaimAgentAccount(itCtx, itHash("claim one"), ada, "x", "", 2, 0, at); !errors.Is(err, ErrClaimChanged) {
		t.Errorf("taken over with a place nobody saw: %v", err)
	}

	if still, err := s.StillUnclaimed(itCtx, team); !still || err != nil {
		t.Error(still, err)
	}

	if _, ok, err := s.ClaimAgentAccount(itCtx, itHash("claim one"), ada, "x", "", 2, 1, at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	apart(false)

	if still, err := s.StillUnclaimed(itCtx, team); still || err != nil {
		t.Error(still, err)
	}
}

// AG11: a person who takes an account over at the moment the hourly job ends
// it gets it, or is told that it is gone, and never an error of ours.
func TestITTakingOverWhatEndsNow(t *testing.T) {
	s, _ := itStore(t)

	for i := range 40 {
		key := "race-" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		who, _ := itTeam(t, s, key+"@example.test", "free")
		team, _ := itAgent(t, s, key, at)

		var (
			wg         sync.WaitGroup
			took, gone bool
			terr, gerr error
		)

		wg.Go(func() { _, took, terr = s.ClaimAgentAccount(itCtx, itHash("claim "+key), who, "x", "", 2, 0, at) })
		wg.Go(func() { gone, gerr = s.DeleteUnclaimed(itCtx, team, func(AgentAccount) bool { return true }) })
		wg.Wait()

		if terr != nil || deadlock(gerr) && !took || gerr != nil && !deadlock(gerr) || took == gone {
			t.Fatalf("taken over %v, %v; ended %v, %v", took, terr, gone, gerr)
		}
	}
}
