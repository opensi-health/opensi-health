//go:build integration

package store

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// itTeam creates a user and that user's team on a plan.
func itTeam(t testing.TB, s *Store, email, plan string) (user, team uint64) {
	t.Helper()

	user, err := s.CreateUser(itCtx, email, "", "", at)
	if err != nil {
		t.Fatalf("CreateUser %s: %v", email, err)
	}

	team, err = s.CreateTeam(itCtx, email+"'s team", user, at)
	if err != nil {
		t.Fatalf("CreateTeam %s: %v", email, err)
	}

	if plan != "" {
		if err := s.SetTeamPlan(itCtx, team, plan); err != nil {
			t.Fatalf("SetTeamPlan: %v", err)
		}
	}

	return user, team
}

func TestITAlertRulesAndChannels(t *testing.T) {
	s, db := itStore(t)
	user, team := itTeam(t, s, "a@example.test", "pro")
	_, other := itTeam(t, s, "b@example.test", "")

	// Empty tables.
	if rs, err := s.AlertRules(itCtx, team); err != nil || len(rs) != 0 {
		t.Fatalf("AlertRules on an empty table = %v, %v", rs, err)
	}

	if cs, err := s.AlertChannels(itCtx, team); err != nil || len(cs) != 0 {
		t.Fatalf("AlertChannels on an empty table = %v, %v", cs, err)
	}

	if cs, err := s.EnabledChannels(itCtx, team); err != nil || len(cs) != 0 {
		t.Fatalf("EnabledChannels on an empty table = %v, %v", cs, err)
	}

	if n, err := s.CountAlertServices(itCtx, team, 0); err != nil || n != 0 {
		t.Fatalf("CountAlertServices on an empty table = %d, %v", n, err)
	}

	if ms, err := s.MatchingRules(itCtx, 7, RuleStatus, 4); err != nil || len(ms) != 0 {
		t.Fatalf("MatchingRules on an empty table = %v, %v", ms, err)
	}

	// A rule, and the same rule again: (team, service, kind) is unique.
	rule := AlertRule{TeamID: team, UserID: user, ServiceID: 7, Kind: RuleStatus, MinSeverity: 2}

	if ok, err := s.CreateAlertRule(itCtx, rule, at); err != nil || !ok {
		t.Fatalf("CreateAlertRule = %v, %v", ok, err)
	}

	if ok, err := s.CreateAlertRule(itCtx, rule, at.Add(time.Hour)); err != nil || ok {
		t.Fatalf("CreateAlertRule of a duplicate = %v, %v; want false", ok, err)
	}

	// The other kind for the same service is its own rule, and uses no
	// allowance; another team's rule for the same service is not a duplicate.
	drift := rule
	drift.Kind, drift.MinSeverity = RuleDrift, 3

	if ok, err := s.CreateAlertRule(itCtx, drift, at); err != nil || !ok {
		t.Fatalf("CreateAlertRule of the drift rule = %v, %v", ok, err)
	}

	if ok, err := s.CreateAlertRule(itCtx, AlertRule{TeamID: other, UserID: user, ServiceID: 7, Kind: RuleStatus, MinSeverity: 4}, at); err != nil || !ok {
		t.Fatalf("CreateAlertRule for the other team = %v, %v", ok, err)
	}

	if ok, err := s.CreateAlertRule(itCtx, AlertRule{TeamID: team, UserID: user, ServiceID: 8, Kind: RuleStatus, MinSeverity: 2}, at); err != nil || !ok {
		t.Fatalf("CreateAlertRule for a second service = %v, %v", ok, err)
	}

	rules, err := s.AlertRules(itCtx, team)
	if err != nil || len(rules) != 3 {
		t.Fatalf("AlertRules = %+v, %v", rules, err)
	}

	if r := rules[0]; r.TeamID != team || r.UserID != user || r.ServiceID != 7 || r.Kind != RuleStatus || r.MinSeverity != 2 || !r.Enabled || !r.CreatedAt.Equal(at) {
		t.Fatalf("the first rule reads back as %+v (created_at must be the first insert's)", r)
	}

	// Two services; one when the service being added is left out.
	if n, _ := s.CountAlertServices(itCtx, team, 0); n != 2 {
		t.Fatalf("CountAlertServices = %d, want 2", n)
	}

	if n, _ := s.CountAlertServices(itCtx, team, 7); n != 1 {
		t.Fatalf("CountAlertServices except 7 = %d, want 1", n)
	}

	// MatchingRules: by service, kind and severity, across teams, with the plan.
	ms, err := s.MatchingRules(itCtx, 7, RuleStatus, 2)
	if err != nil || len(ms) != 1 || ms[0] != (RuleMatch{RuleID: rules[0].ID, TeamID: team, Plan: "pro", Position: 1}) {
		t.Fatalf("MatchingRules at severity 2 = %+v, %v", ms, err)
	}

	if ms, _ := s.MatchingRules(itCtx, 7, RuleStatus, 4); len(ms) != 2 || ms[1].TeamID != other || ms[1].Plan != "free" || ms[1].Position != 1 {
		t.Fatalf("MatchingRules at severity 4 = %+v", ms)
	}

	// TeamMatchingRules: the same, for one team.
	if ms, _ := s.TeamMatchingRules(itCtx, other, 7, RuleStatus, 4); len(ms) != 1 || ms[0].TeamID != other || ms[0].Position != 1 {
		t.Fatalf("TeamMatchingRules of the other team = %+v", ms)
	}

	if ms, _ := s.TeamMatchingRules(itCtx, team, 7, RuleStatus, 2); len(ms) != 1 || ms[0].TeamID != team {
		t.Fatalf("TeamMatchingRules of the team = %+v", ms)
	}

	if ms, _ := s.MatchingRules(itCtx, 7, RuleStatus, 1); len(ms) != 0 {
		t.Fatalf("MatchingRules below every rule's severity = %+v", ms)
	}

	if ms, _ := s.MatchingRules(itCtx, 7, RuleDrift, 4); len(ms) != 1 || ms[0].RuleID != rules[1].ID {
		t.Fatalf("MatchingRules for drift = %+v", ms)
	}

	// A disabled rule does not match.
	if _, err := db.Exec(`UPDATE alert_rules SET enabled = 0 WHERE id = ?`, rules[0].ID); err != nil {
		t.Fatal(err)
	}

	if ms, _ := s.MatchingRules(itCtx, 7, RuleStatus, 4); len(ms) != 1 || ms[0].TeamID != other {
		t.Fatalf("MatchingRules with a disabled rule = %+v", ms)
	}

	// Deleting needs the right team.
	if ok, err := s.DeleteAlertRule(itCtx, other, rules[0].ID); err != nil || ok {
		t.Fatalf("DeleteAlertRule through another team = %v, %v", ok, err)
	}

	if ok, err := s.DeleteAlertRule(itCtx, team, rules[0].ID); err != nil || !ok {
		t.Fatalf("DeleteAlertRule = %v, %v", ok, err)
	}

	if ok, _ := s.DeleteAlertRule(itCtx, team, rules[0].ID); ok {
		t.Fatal("DeleteAlertRule of a rule that is gone reported true")
	}

	// Channels: an email has no secret, a webhook has one that only
	// EnabledChannels returns, byte for byte.
	secret := []byte{0, 1, 2, 0xff, 0xfe, '\'', '\\', 0}

	mail, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "email", Target: "a@example.test"}, at)
	if err != nil {
		t.Fatal(err)
	}

	hook, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "webhook", Target: "https://hooks.example.test/…abcd", SecretEnc: secret}, at)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: other, Kind: "email", Target: "b@example.test"}, at); err != nil {
		t.Fatal(err)
	}

	cs, err := s.AlertChannels(itCtx, team)
	if err != nil || len(cs) != 2 {
		t.Fatalf("AlertChannels = %+v, %v", cs, err)
	}

	if c := cs[0]; c.ID != mail || c.Kind != "email" || c.HasSecret || c.SecretEnc != nil || !c.Enabled || !c.CreatedAt.Equal(at) {
		t.Fatalf("the email channel lists as %+v", c)
	}

	if c := cs[1]; c.ID != hook || !c.HasSecret || c.SecretEnc != nil || c.Target != "https://hooks.example.test/…abcd" {
		t.Fatalf("the webhook channel lists as %+v", c)
	}

	if _, err := db.Exec(`UPDATE alert_channels SET enabled = 0 WHERE id = ?`, mail); err != nil {
		t.Fatal(err)
	}

	en, err := s.EnabledChannels(itCtx, team)
	if err != nil || len(en) != 1 || en[0].ID != hook || string(en[0].SecretEnc) != string(secret) || !en[0].HasSecret || !en[0].Enabled {
		t.Fatalf("EnabledChannels = %+v, %v", en, err)
	}

	// ChannelsOfTeams: the same rows, for many teams in one query.
	byTeam, err := s.ChannelsOfTeams(itCtx, []uint64{team, other, 999999})
	if err != nil || len(byTeam) != 2 || len(byTeam[team]) != 1 || byTeam[team][0].ID != hook ||
		string(byTeam[team][0].SecretEnc) != string(secret) || len(byTeam[other]) != 1 || byTeam[other][0].TeamID != other {
		t.Fatalf("ChannelsOfTeams = %+v, %v", byTeam, err)
	}

	if none, err := s.ChannelsOfTeams(itCtx, nil); err != nil || len(none) != 0 {
		t.Fatalf("ChannelsOfTeams of no team = %+v, %v", none, err)
	}

	if ok, err := s.DeleteAlertChannel(itCtx, other, hook); err != nil || ok {
		t.Fatalf("DeleteAlertChannel through another team = %v, %v", ok, err)
	}

	if ok, err := s.DeleteAlertChannel(itCtx, team, hook); err != nil || !ok {
		t.Fatalf("DeleteAlertChannel = %v, %v", ok, err)
	}
}

// A team that downgraded keeps its rules; only the first N services still
// alert. Position is the rank of the rule's service among the services the
// team has rules for, oldest first, whichever of the service's rules matched.
func TestITMatchingRulesPositionAfterDowngrade(t *testing.T) {
	s, _ := itStore(t)
	user, team := itTeam(t, s, "owner@example.test", "pro")

	const a, b, c, d = 101, 102, 103, 104

	// On Pro: a drift rule for A first, then status rules for B, C and D, and
	// only then the status rule for A.
	for _, r := range []AlertRule{
		{ServiceID: a, Kind: RuleDrift}, {ServiceID: b, Kind: RuleStatus}, {ServiceID: c, Kind: RuleStatus},
		{ServiceID: d, Kind: RuleStatus}, {ServiceID: a, Kind: RuleStatus},
	} {
		r.TeamID, r.UserID, r.MinSeverity = team, user, 2

		if ok, err := s.CreateAlertRule(itCtx, r, at); err != nil || !ok {
			t.Fatalf("CreateAlertRule %+v = %v, %v", r, ok, err)
		}
	}

	// The subscription ends.
	if err := s.SetTeamPlan(itCtx, team, "free"); err != nil {
		t.Fatal(err)
	}

	position := func(service uint32, kind string) int {
		t.Helper()

		ms, err := s.MatchingRules(itCtx, service, kind, 4)
		if err != nil || len(ms) != 1 || ms[0].Plan != "free" {
			t.Fatalf("MatchingRules(%d, %s) = %+v, %v", service, kind, ms, err)
		}

		return ms[0].Position
	}

	got := fmt.Sprintf("drift A=%d status B=%d C=%d D=%d status A=%d",
		position(a, RuleDrift), position(b, RuleStatus), position(c, RuleStatus), position(d, RuleStatus), position(a, RuleStatus))

	// A is the team's oldest service: both of its rules are at position 1. The
	// Free plan alerts for three services, so A, B and C alert and D does not.
	if want := "drift A=1 status B=2 C=3 D=4 status A=1"; got != want {
		t.Fatalf("positions: %s\n          want: %s", got, want)
	}
}

// Positions are per team: another team's rules never move them.
func TestITMatchingRulesPositionIsPerTeam(t *testing.T) {
	s, _ := itStore(t)
	u1, t1 := itTeam(t, s, "one@example.test", "")
	u2, t2 := itTeam(t, s, "two@example.test", "")

	add := func(team, user uint64, service uint32) {
		t.Helper()

		if ok, err := s.CreateAlertRule(itCtx, AlertRule{TeamID: team, UserID: user, ServiceID: service, Kind: RuleStatus, MinSeverity: 2}, at); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}

	add(t1, u1, 1)
	add(t2, u2, 2)
	add(t2, u2, 3)
	add(t1, u1, 3)
	add(t2, u2, 1)

	ms, err := s.MatchingRules(itCtx, 3, RuleStatus, 4)
	if err != nil || len(ms) != 2 {
		t.Fatalf("MatchingRules = %+v, %v", ms, err)
	}

	if ms[0].TeamID != t2 || ms[0].Position != 2 || ms[1].TeamID != t1 || ms[1].Position != 2 {
		t.Fatalf("service 3 is at %+v; want position 2 for both teams", ms)
	}

	if ms, _ := s.MatchingRules(itCtx, 1, RuleStatus, 4); len(ms) != 2 || ms[0].Position != 1 || ms[1].TeamID != t2 || ms[1].Position != 3 {
		t.Fatalf("service 1 is at %+v; want 1 for the first team and 3 for the second", ms)
	}

	// Deleting a team's first rule moves its later services up.
	rules, _ := s.AlertRules(itCtx, t2)
	if ok, err := s.DeleteAlertRule(itCtx, t2, rules[0].ID); err != nil || !ok {
		t.Fatal(ok, err)
	}

	if ms, _ := s.MatchingRules(itCtx, 1, RuleStatus, 4); len(ms) != 2 || ms[1].Position != 2 {
		t.Fatalf("after deleting the first rule, service 1 is at %+v", ms)
	}
}

// Adding a rule is "count the services, then insert" (notify.Manager.AddRule).
// Nothing ties the two statements together, so two requests at the limit can
// both pass the count.
func TestITAlertServiceLimitUnderConcurrentAdds(t *testing.T) {
	s, _ := itStore(t)
	user, team := itTeam(t, s, "race@example.test", "")

	const limit = 3 // account.LimitsFor(Free).MaxAlertServices

	for svc := uint32(1); svc <= limit-1; svc++ {
		if ok, err := s.CreateAlertRule(itCtx, AlertRule{TeamID: team, UserID: user, ServiceID: svc, Kind: RuleStatus, MinSeverity: 2}, at); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}

	// The same steps as AddRule, with both requests past the count before
	// either inserts.
	add := func(svc uint32, counted, insert *sync.WaitGroup) bool {
		n, err := s.CountAlertServices(itCtx, team, svc)
		if err != nil {
			t.Error(err)
		}

		counted.Done()
		insert.Wait()

		if n >= limit {
			return false
		}

		ok, err := s.CreateAlertRule(itCtx, AlertRule{TeamID: team, UserID: user, ServiceID: svc, Kind: RuleStatus, MinSeverity: 2}, at)
		if err != nil {
			t.Error(err)
		}

		return ok
	}

	var (
		counted, insert, done sync.WaitGroup
		added                 atomic.Int32
	)

	counted.Add(2)
	insert.Add(1)

	for _, svc := range []uint32{50, 60} {
		done.Add(1)

		go func() {
			defer done.Done()

			if add(svc, &counted, &insert) {
				added.Add(1)
			}
		}()
	}

	counted.Wait()
	insert.Done()
	done.Wait()

	n, err := s.CountAlertServices(itCtx, team, 0)
	if err != nil {
		t.Fatal(err)
	}

	// What limits the damage: the dispatcher alerts by position, so the
	// service over the limit never sends.
	var over []string

	for _, svc := range []uint32{50, 60} {
		ms, err := s.MatchingRules(itCtx, svc, RuleStatus, 4)
		if err != nil || len(ms) != 1 {
			t.Fatalf("MatchingRules(%d) = %+v, %v", svc, ms, err)
		}

		if ms[0].Position > limit {
			over = append(over, fmt.Sprint(svc))
		}
	}

	if n == limit+1 && added.Load() == 2 {
		if len(over) != 1 {
			t.Fatalf("the team has %d services and %d of the two new ones are past the limit; exactly one must be", n, len(over))
		}

		itDefect(t, "internal/notify/manage.go AddRule: two concurrent adds at the limit both succeed; a Free team now has rules for %d services (limit %d). "+
			"The rule past the limit stays silent (MatchingRules position %d > %d, service %s), so nothing is sent that the plan does not include; the list on the dashboard shows one rule too many. "+
			"Fix outside the store: do the count and the insert in one transaction with `SELECT ... FOR UPDATE` on the team row, or one INSERT ... SELECT with the count in its WHERE",
			n, limit, limit+1, limit, strings.Join(over, ","))
	}

	if n != limit {
		t.Fatalf("the team has rules for %d services, limit %d", n, limit)
	}
}

func TestITDeliveries(t *testing.T) {
	s, db := itStore(t)

	key := strings.Repeat("a", 64)
	d := Delivery{TeamID: 1, RuleID: 2, ChannelID: 3, IncidentID: 1 << 62, Event: "opened", DedupeKey: key}

	id, fresh, err := s.InsertDelivery(itCtx, d, at)
	if err != nil || !fresh || id == 0 {
		t.Fatalf("InsertDelivery = %d, %v, %v", id, fresh, err)
	}

	// The same key again, from any rule or channel: already claimed.
	dup := d
	dup.RuleID, dup.ChannelID = 9, 9

	if id2, fresh, err := s.InsertDelivery(itCtx, dup, at.Add(time.Minute)); err != nil || fresh || id2 != 0 {
		t.Fatalf("InsertDelivery of a claimed key = %d, %v, %v", id2, fresh, err)
	}

	// Twenty attempts at one key at the same time: one claim.
	var (
		wg   sync.WaitGroup
		wins atomic.Int32
	)

	race := d
	race.DedupeKey = strings.Repeat("b", 64)

	for range 20 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if _, fresh, err := s.InsertDelivery(itCtx, race, at); err != nil {
				t.Error(err)
			} else if fresh {
				wins.Add(1)
			}
		}()
	}

	wg.Wait()

	if wins.Load() != 1 || itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries`) != 2 {
		t.Fatalf("%d of 20 concurrent claims won, %d rows", wins.Load(), itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries`))
	}

	if got := itText(t, db, `SELECT CONCAT_WS('|', team_id, rule_id, channel_id, incident_id, event, status, error, CAST(created_at AS CHAR), COALESCE(sent_at, 'NULL')) FROM alert_deliveries WHERE id = ?`, id); got != "1|2|3|4611686018427387904|opened|pending||2026-10-04 12:00:00.000|NULL" {
		t.Fatalf("the delivery is stored as %s", got)
	}

	// Failed: the error text is cut to the column on a character boundary.
	long := strings.Repeat("x", 254) + "日本語"

	if err := s.FinishDelivery(itCtx, id, DeliveryFailed, long, at.Add(time.Second)); err != nil {
		t.Fatalf("FinishDelivery with a long error: %v", err)
	}

	if got := itText(t, db, `SELECT CONCAT_WS('|', status, error, COALESCE(sent_at, 'NULL')) FROM alert_deliveries WHERE id = ?`, id); got != "failed|"+strings.Repeat("x", 254)+"|NULL" {
		t.Fatalf("after a failure: %s", got)
	}

	if err := s.FinishDelivery(itCtx, id, DeliverySent, "", at.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}

	if got := itText(t, db, `SELECT CONCAT_WS('|', status, error, CAST(sent_at AS CHAR)) FROM alert_deliveries WHERE id = ?`, id); got != "sent||2026-10-04 12:00:02.000" {
		t.Fatalf("after sending: %s", got)
	}
}

// A free team's email alert is kept with its line until the digest, which
// lists it once per channel, oldest first; a digest and each email sent on
// its own count against the day's cap, a Slack message does not.
func TestITDigestAndDailyEmailCount(t *testing.T) {
	s, db := itStore(t)

	_, team := itTeam(t, s, "ada@example.com", "free")

	email, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "email", Target: "ada@example.com"}, at)
	if err != nil {
		t.Fatal(err)
	}

	discord, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "discord", Target: "discord.com …x", SecretEnc: []byte{1}}, at)
	if err != nil {
		t.Fatalf("a Discord channel is not stored: %v", err)
	}

	claim := func(n int, channel uint64, when time.Time) uint64 {
		id, fresh, err := s.InsertDelivery(itCtx, Delivery{TeamID: team, RuleID: 1, ChannelID: channel, Event: "opened",
			DedupeKey: fmt.Sprintf("%064d", n)}, when)
		if err != nil || !fresh {
			t.Fatalf("InsertDelivery %d: %v", n, err)
		}

		return id
	}

	first, second := claim(1, email, at), claim(2, email, at.Add(time.Minute))
	later := claim(3, email, at.Add(2*time.Hour))
	slack := claim(4, discord, at)

	for i, id := range []uint64{second, first, later} {
		if err := s.HoldForDigest(itCtx, id, fmt.Sprintf("line %d %s", i, strings.Repeat("é", 300))); err != nil {
			t.Fatalf("HoldForDigest: %v", err)
		}
	}

	if err := s.FinishDelivery(itCtx, slack, DeliverySent, "", at); err != nil {
		t.Fatal(err)
	}

	due, err := s.DigestDue(itCtx, at.Add(time.Hour))
	if err != nil || len(due) != 2 || due[0].ID != first || due[1].ID != second || due[0].To != "ada@example.com" ||
		due[0].ChannelID != email || due[0].TeamID != team || !strings.HasPrefix(due[0].Line, "line 1 ") {
		t.Fatalf("DigestDue = %+v, %v", due, err)
	}

	if err := s.FinishDigest(itCtx, []uint64{first, second}, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE status = 'digested' AND sent_at IS NOT NULL`); n != 2 {
		t.Fatalf("%d deliveries marked as carried by the digest", n)
	}

	// One digest so far; the Discord message is no email.
	if n, err := s.AlertEmailsSince(itCtx, at.Add(-time.Hour)); err != nil || n != 1 {
		t.Fatalf("AlertEmailsSince = %d, %v; want 1 digest", n, err)
	}

	// The weekly email shares the cap: one sent counts, one only claimed
	// does not.
	for i, sub := range []uint64{7, 8} {
		if won, err := s.ClaimDigest(itCtx, sub, "2026-W41", at); err != nil || !won {
			t.Fatalf("ClaimDigest %d: %v", sub, err)
		}

		if i == 0 {
			if err := s.MarkDigestSent(itCtx, sub, "2026-W41", at); err != nil {
				t.Fatal(err)
			}
		}
	}

	if n, err := s.AlertEmailsSince(itCtx, at.Add(-time.Hour)); err != nil || n != 2 {
		t.Fatalf("AlertEmailsSince = %d, %v; want 1 digest and 1 weekly email", n, err)
	}

	if due, err := s.DigestDue(itCtx, at.Add(3*time.Hour)); err != nil || len(due) != 1 || due[0].ID != later {
		t.Fatalf("DigestDue after the digest = %+v, %v", due, err)
	}
}

// Each channel is listed with its latest delivery, alert or test, and no
// other team's.
func TestITChannelsCarryTheirLastDelivery(t *testing.T) {
	s, _ := itStore(t)
	_, team := itTeam(t, s, "last@example.test", "pro")
	_, other := itTeam(t, s, "other@example.test", "pro")

	hook, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "webhook", Target: "hooks.example.com ••••abcd", SecretEnc: []byte{1}}, at)
	if err != nil {
		t.Fatal(err)
	}

	mail, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "email", Target: "last@example.test"}, at)
	if err != nil {
		t.Fatal(err)
	}

	deliver := func(teamID, channel uint64, key, status, errText string, when time.Time) {
		t.Helper()

		id, fresh, err := s.InsertDelivery(itCtx, Delivery{TeamID: teamID, RuleID: 0, ChannelID: channel, Event: "test", DedupeKey: key}, when)
		if err != nil || !fresh {
			t.Fatalf("InsertDelivery: %v %v", fresh, err)
		}

		if status != DeliveryPending {
			if err := s.FinishDelivery(itCtx, id, status, errText, when.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
		}
	}

	key := func(n int) string { return fmt.Sprintf("%064d", n) }

	deliver(team, hook, key(1), DeliverySent, "", at)
	deliver(team, hook, key(2), DeliveryFailed, "endpoint answered 404", at.Add(time.Hour))
	// Another team's row with the same channel ID is not this channel's.
	deliver(other, hook, key(3), DeliverySent, "", at.Add(2*time.Hour))

	cs, err := s.AlertChannels(itCtx, team)
	if err != nil || len(cs) != 2 {
		t.Fatalf("AlertChannels = %+v, %v", cs, err)
	}

	byID := map[uint64]AlertChannel{cs[0].ID: cs[0], cs[1].ID: cs[1]}

	// A failure has no sent time: it is shown at the time it was tried.
	if c := byID[hook]; c.LastStatus != DeliveryFailed || c.LastError != "endpoint answered 404" ||
		!c.LastAt.Equal(at.Add(time.Hour)) {
		t.Errorf("webhook = %+v", c)
	}

	if c := byID[mail]; c.LastStatus != "" || c.LastError != "" || !c.LastAt.IsZero() {
		t.Errorf("email = %+v", c)
	}

	// A delivery still pending shows its claim time.
	deliver(team, mail, key(4), DeliveryPending, "", at.Add(3*time.Hour))

	cs, _ = s.AlertChannels(itCtx, team)
	for _, c := range cs {
		if c.ID == mail && (c.LastStatus != DeliveryPending || !c.LastAt.Equal(at.Add(3*time.Hour))) {
			t.Errorf("pending email = %+v", c)
		}
	}
}
