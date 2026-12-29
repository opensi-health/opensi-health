//go:build integration

package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// itPeople are Ada, who owns a team, and Bob, who owns one and is a member of
// hers.
type itPeople struct {
	ada, bob, adas, bobs uint64
}

func itTwo(t *testing.T, s *Store) itPeople {
	t.Helper()

	must := func(id uint64, err error) uint64 {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}

		return id
	}

	var p itPeople
	p.ada = must(s.CreateUser(itCtx, "ada@example.test", "Ada", "", at))
	p.bob = must(s.CreateUser(itCtx, "bob@example.test", "Bob", "", at))
	p.adas = must(s.CreateTeam(itCtx, "Ada's team", p.ada, at))
	p.bobs = must(s.CreateTeam(itCtx, "Bob's team", p.bob, at))

	if ok, err := s.AddMember(itCtx, p.adas, p.bob, RoleMember, at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	return p
}

func itChannel(t *testing.T, s *Store, team uint64, kind, to string) uint64 {
	t.Helper()

	id, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: kind, Target: to}, at)
	if err != nil {
		t.Fatal(err)
	}

	return id
}

// itTargets are a team's channels, "kind target", in order.
func itTargets(t *testing.T, s *Store, team uint64) []string {
	t.Helper()

	cs, err := s.AlertChannels(itCtx, team)
	if err != nil {
		t.Fatal(err)
	}

	out := []string{}
	for _, c := range cs {
		out = append(out, c.Kind+" "+c.Target)
	}

	return out
}

func TestITI61TimeZoneIsReadWithTheSession(t *testing.T) {
	s, _ := itStore(t)
	p := itTwo(t, s)

	if err := s.CreateSession(itCtx, "sess", p.bob, p.bobs, "csrf", at, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if r, ok, err := s.SessionByID(itCtx, "sess", at); !ok || err != nil || r.TimeZone != "" || r.AlertEmail != "" || r.Seat != 1 {
		t.Fatalf("a new account: %+v, %v, %v", r, ok, err)
	}

	if err := s.SetTimeZone(itCtx, p.bob, "America/Argentina/ComodRivadavia"); err != nil {
		t.Fatal(err)
	}

	if r, _, _ := s.SessionByID(itCtx, "sess", at); r.TimeZone != "America/Argentina/ComodRivadavia" {
		t.Fatalf("zone = %q", r.TimeZone)
	}

	if v, _, _ := s.Profile(itCtx, p.ada, at); v.TimeZone != "" || v.Email != "ada@example.test" {
		t.Fatalf("another person's settings = %+v", v)
	}

	if _, ok, err := s.Profile(itCtx, 999, at); ok || err != nil {
		t.Fatalf("nobody's settings: %v, %v", ok, err)
	}
}

func TestITI62AlertEmailLinks(t *testing.T) {
	s, db := itStore(t)
	p := itTwo(t, s)
	expires := at.Add(24 * time.Hour)

	if err := s.CreateAlertEmailLink(itCtx, "h1", p.bob, "one@example.test", at, expires); err != nil {
		t.Fatal(err)
	}

	// A second link replaces the first.
	if err := s.CreateAlertEmailLink(itCtx, "h2", p.bob, "bob@other.test", at.Add(time.Minute), expires); err != nil {
		t.Fatal(err)
	}

	if _, ok, _ := s.AlertEmailLink(itCtx, "h1", at); ok {
		t.Error("the replaced link still works")
	}

	if v, _, err := s.Profile(itCtx, p.bob, at); err != nil || v.Pending != "bob@other.test" || !v.PendingUntil.Equal(expires) || v.AlertEmail != "" {
		t.Fatalf("Profile = %+v, %v", v, err)
	}

	for range 2 { // reading uses nothing up
		if l, ok, err := s.AlertEmailLink(itCtx, "h2", at); !ok || err != nil || l.Email != "bob@other.test" || l.Account != "bob@example.test" {
			t.Fatalf("AlertEmailLink = %+v, %v, %v", l, ok, err)
		}
	}

	if _, ok, _ := s.AlertEmailLink(itCtx, "h2", expires); ok {
		t.Error("an expired link still works")
	}

	if _, ok, err := s.ConfirmAlertEmail(itCtx, "h2", expires); ok || err != nil {
		t.Fatalf("confirming an expired link: %v, %v", ok, err)
	}

	// Bob's channels: his own team has both addresses, Ada's has his old one,
	// hers and a webhook whose hint is the same text.
	itChannel(t, s, p.bobs, "email", "bob@example.test")
	itChannel(t, s, p.bobs, "email", "bob@other.test")
	itChannel(t, s, p.adas, "email", "ada@example.test")
	moved := itChannel(t, s, p.adas, "email", "bob@example.test")
	itChannel(t, s, p.adas, "webhook", "bob@example.test")

	// Of many presses at once one confirms.
	var (
		wg   sync.WaitGroup
		wins atomic.Int64
		got  AlertEmailChange
	)

	for range 8 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			c, ok, err := s.ConfirmAlertEmail(itCtx, "h2", at.Add(time.Hour))
			if err != nil {
				t.Errorf("confirm: %v", err)
			}

			if ok {
				wins.Add(1)

				got = c
			}
		}()
	}

	wg.Wait()

	if wins.Load() != 1 || got.UserID != p.bob || got.From != "bob@example.test" || got.To != "bob@other.test" ||
		!slices.Equal(got.Teams, []uint64{p.adas, p.bobs}) {
		t.Fatalf("%d confirmed; change = %+v", wins.Load(), got)
	}

	if c := itTargets(t, s, p.bobs); !slices.Equal(c, []string{"email bob@other.test"}) {
		t.Errorf("his team = %v", c)
	}

	if c := itTargets(t, s, p.adas); !slices.Equal(c, []string{"email ada@example.test", "email bob@other.test", "webhook bob@example.test"}) {
		t.Errorf("her team = %v", c)
	}

	// The channel is the same one, so its record of alerts stays with it.
	if n := itCount(t, db, `SELECT COUNT(*) FROM alert_channels WHERE id = ? AND target = 'bob@other.test'`, moved); n != 1 {
		t.Error("the channel was replaced, not moved")
	}

	if v, _, _ := s.Profile(itCtx, p.bob, at.Add(time.Hour)); v.AlertEmail != "bob@other.test" || v.Pending != "" {
		t.Fatalf("after confirming: %+v", v)
	}

	// Back: NULL, not a second copy of the sign-in address, and what waits is
	// forgotten.
	if err := s.CreateAlertEmailLink(itCtx, "h3", p.bob, "three@example.test", at, expires); err != nil {
		t.Fatal(err)
	}

	if _, err := s.ResetAlertEmail(itCtx, p.bob, at); err != nil {
		t.Fatal(err)
	}

	if v := itText(t, db, `SELECT alert_email FROM users WHERE id = ?`, p.bob); v != "NULL" {
		t.Errorf("alert_email = %s", v)
	}

	if c := itTargets(t, s, p.adas); !slices.Contains(c, "email bob@example.test") || slices.Contains(c, "email bob@other.test") {
		t.Errorf("after going back her team = %v", c)
	}

	if _, ok, _ := s.AlertEmailLink(itCtx, "h3", at); ok {
		t.Error("a waiting link survived going back")
	}

	// Cancel and the sweep.
	if err := s.CreateAlertEmailLink(itCtx, "h4", p.bob, "four@example.test", at, expires); err != nil {
		t.Fatal(err)
	}

	if err := s.CancelAlertEmailLink(itCtx, p.bob); err != nil || itCount(t, db, `SELECT COUNT(*) FROM alert_email_links`) != 0 {
		t.Errorf("cancel: %v", err)
	}

	if err := s.CreateAlertEmailLink(itCtx, "h5", p.bob, "five@example.test", at, expires); err != nil {
		t.Fatal(err)
	}

	if err := s.SweepAuth(itCtx, expires.Add(-time.Millisecond)); err != nil || itCount(t, db, `SELECT COUNT(*) FROM alert_email_links`) != 1 {
		t.Errorf("the sweep took a live link: %v", err)
	}

	if err := s.SweepAuth(itCtx, expires); err != nil || itCount(t, db, `SELECT COUNT(*) FROM alert_email_links`) != 0 {
		t.Errorf("the sweep left an expired link: %v", err)
	}
}

// Two members who share a mailbox: when one moves away or leaves, the other's
// alerts keep coming there.
func TestITI62ASharedMailboxStaysForTheOther(t *testing.T) {
	s, _ := itStore(t)
	p := itTwo(t, s)

	for i, u := range []uint64{p.ada, p.bob} {
		h := fmt.Sprint("h", i)
		if err := s.CreateAlertEmailLink(itCtx, h, u, "ops@example.test", at, at.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}

		if _, ok, err := s.ConfirmAlertEmail(itCtx, h, at); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}

	itChannel(t, s, p.adas, "email", "ops@example.test")

	if ids, err := s.AlertEmailUsers(itCtx, "ops@example.test"); err != nil || !slices.Equal(ids, []uint64{p.ada, p.bob}) {
		t.Fatalf("who gets alerts there: %v, %v", ids, err)
	}

	if _, err := s.ResetAlertEmail(itCtx, p.bob, at); err != nil {
		t.Fatal(err)
	}

	if c := itTargets(t, s, p.adas); !slices.Equal(c, []string{"email ops@example.test", "email bob@example.test"}) {
		t.Fatalf("after he moved away: %v", c)
	}

	if ok, err := s.RemoveMember(itCtx, p.adas, p.bob); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if c := itTargets(t, s, p.adas); !slices.Equal(c, []string{"email ops@example.test"}) {
		t.Fatalf("after he left: %v", c)
	}
}

func TestITI64LeavingRemovesTheEmailChannel(t *testing.T) {
	s, _ := itStore(t)
	p := itTwo(t, s)

	itChannel(t, s, p.adas, "email", "ada@example.test")
	itChannel(t, s, p.adas, "email", "bob@example.test")
	itChannel(t, s, p.adas, "webhook", "bob@example.test")
	itChannel(t, s, p.bobs, "email", "bob@example.test")

	// The owner's seat is never taken, and neither is her channel.
	if ok, err := s.RemoveMember(itCtx, p.adas, p.ada); ok || err != nil {
		t.Fatalf("the owner's seat: %v, %v", ok, err)
	}

	if ok, err := s.RemoveMember(itCtx, p.adas, p.bob); !ok || err != nil {
		t.Fatalf("RemoveMember = %v, %v", ok, err)
	}

	if c := itTargets(t, s, p.adas); !slices.Equal(c, []string{"email ada@example.test", "webhook bob@example.test"}) {
		t.Errorf("the team he left = %v", c)
	}

	if c := itTargets(t, s, p.bobs); !slices.Equal(c, []string{"email bob@example.test"}) {
		t.Errorf("his own team = %v", c)
	}
}

// itFill gives a team and its owner a row in every table that can hold one.
func itFill(t *testing.T, s *Store, db *sql.DB, user, team uint64, email string) {
	t.Helper()

	key := fmt.Sprint(user)
	expires := at.Add(time.Hour)

	itChannel(t, s, team, "email", email)
	ch := itChannel(t, s, team, "slack", "hooks.slack.com ••••"+key)

	for _, err := range []error{
		s.CreateSession(itCtx, "s"+key, user, team, "csrf", at, expires),
		s.CreateMagicLink(itCtx, "m"+key, email, at, expires),
		s.CreateAlertEmailLink(itCtx, "a"+key, user, "new-"+email, at, expires),
		s.UpsertSubscription(itCtx, Subscription{TeamID: team, Provider: "dodo", ExternalID: "sub" + key, CustomerID: "cus" + key, Plan: "pro", Status: "canceled", UpdatedAt: at}),
		s.AddAPIUsage(itCtx, team, "2026-10", 7),
		s.InsertNewsletter(itCtx, email, "n"+key, at),
		s.InsertWaitlist(itCtx, email, "api", "/", "", true, at),
		s.InsertWaitlist(itCtx, email, "alerts", "/", "openai", true, at),
		s.SaveContribution(itCtx, "code", email, "", "hello", at),
		s.SaveIssue(itCtx, Issue{At: at, About: "site", Text: "write to " + email, Email: email, Known: true}),
		s.InsertAudit(itCtx, AuditRow{At: at, TeamID: team, ActorUserID: user, Action: "signin", TargetType: "user", TargetID: key, Outcome: "ok", Detail: "{}"}),
		s.InsertAudit(itCtx, AuditRow{At: at, ActorUserID: user, Action: "signin", Outcome: "ok", Detail: "{}"}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	if _, err := s.CreateAlertRule(itCtx, AlertRule{TeamID: team, UserID: user, ServiceID: 1, Kind: RuleStatus, MinSeverity: 1}, at); err != nil {
		t.Fatal(err)
	}

	sent, _, err := s.InsertDelivery(itCtx, Delivery{TeamID: team, RuleID: 1, ChannelID: ch, Event: "opened", DedupeKey: "d" + key}, at)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.SaveMessage(itCtx, team, sent, "to "+email, at); err != nil {
		t.Fatal(err)
	}

	if undo, err := s.RemoveAlertChannel(itCtx, team, itChannel(t, s, team, "email", email), at); undo == 0 || err != nil {
		t.Fatal(undo, err)
	}

	if _, err := s.CreatePrivateTarget(itCtx, PrivateTarget{TeamID: team, Name: "check", Kind: "http", CredentialsEnc: []byte("x"), EveryS: 300}, at); err != nil {
		t.Fatal(err)
	}

	one, err := s.CreateService(itCtx, Service{TeamID: team, Name: "site " + email, Address: "https://" + key + ".example.com", EveryS: 300, FailAfter: 3, Channels: []uint64{ch}}, 20, true, at)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`INSERT INTO private_uses (target_id, services) VALUES (?, "1")`, one); err != nil {
		t.Fatal(err)
	}

	if _, err := s.CreateAppGrant(itCtx, AppGrant{UserID: user, TeamID: team, Client: "c" + key, Name: "Claude of " + email, Host: "claude.ai"},
		AppToken{Hash: "t" + key, Kind: AppRefresh, ExpiresAt: expires}, 20, at); err != nil {
		t.Fatal(err)
	}

	if err := s.StartOwnerClaim(itCtx, user, uint32(team), key+".example.com", "token"+key, "stop"+key, at); err != nil {
		t.Fatal(err)
	}

	claim, _, err := s.OwnerClaimOf(itCtx, user, uint32(team))
	if err != nil {
		t.Fatal(err)
	}

	if err := s.ProveOwner(itCtx, claim.ID, "dns", at); err != nil {
		t.Fatal(err)
	}

	if ok, err := s.AddOwnerRequest(itCtx, claim.ID, "other", "from "+email, "https://"+key+".example.com", 10, at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if _, err := s.CreateAPIKey(itCtx, team, "ci", "k"+key, "opensi_"+key, at); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`INSERT INTO digest_sends (subscriber_id, week, claimed_at) SELECT id, '2026-W40', ? FROM newsletter_subscribers WHERE email = ?`,
		T(at), email); err != nil {
		t.Fatal(err)
	}
}

// itTraces lists every column of every table that still holds one of the
// texts, or, in a column named for a user or a team, one of the IDs. It reads
// the schema, so a table added later is looked at too.
func itTraces(t *testing.T, db *sql.DB, texts []string, user, team uint64) []string {
	t.Helper()

	rows, err := db.Query(`SELECT TABLE_NAME, COLUMN_NAME, DATA_TYPE FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() ORDER BY TABLE_NAME, ORDINAL_POSITION`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	var cols [][3]string

	for rows.Next() {
		var c [3]string
		if err := rows.Scan(&c[0], &c[1], &c[2]); err != nil {
			t.Fatal(err)
		}

		cols = append(cols, c)
	}

	var out []string

	for _, c := range cols {
		n := 0

		switch {
		case slices.Contains([]string{"varchar", "char", "text", "mediumtext", "json"}, c[2]):
			for _, text := range texts {
				n += itCount(t, db, "SELECT COUNT(*) FROM `"+c[0]+"` WHERE INSTR(`"+c[1]+"`, ?) > 0", text)
			}
		case strings.HasSuffix(c[1], "user_id") || c[1] == "owner_id" || (c[0] == "users" && c[1] == "id"):
			n = itCount(t, db, "SELECT COUNT(*) FROM `"+c[0]+"` WHERE `"+c[1]+"` = ?", user)
		case c[1] == "team_id" || (c[0] == "teams" && c[1] == "id"):
			n = itCount(t, db, "SELECT COUNT(*) FROM `"+c[0]+"` WHERE `"+c[1]+"` = ?", team)
		}

		if n > 0 {
			out = append(out, fmt.Sprintf("%s.%s %d", c[0], c[1], n))
		}
	}

	return out
}

// Deleting an account leaves no address and no ID of the person or their
// team in any table, but for the two that are other teams' own records, and
// takes nothing of anyone else's.
func TestITI63DeleteAccountLeavesNoTrace(t *testing.T) {
	s, db := itStore(t)
	p := itTwo(t, s)

	// Bob goes. He is a member of Ada's team, with a channel, an alert and
	// some activity there, and an alert address of his own.
	itFill(t, s, db, p.ada, p.adas, "ada@example.test")

	if err := s.CreateAlertEmailLink(itCtx, "first", p.bob, "bob@other.test", at, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := s.ConfirmAlertEmail(itCtx, "first", at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	before := itTraces(t, db, []string{"ada@example.test"}, p.ada, p.adas)

	itFill(t, s, db, p.bob, p.bobs, "bob@example.test")

	for _, err := range []error{
		s.InsertWaitlist(itCtx, "bob@other.test", "api", "/", "", true, at),
		s.InsertNewsletter(itCtx, "bob@other.test", "n-other", at),
		// Another person: the column finds them equal, the address is not.
		s.SaveContribution(itCtx, "code", "bob@éxample.test", "", "not his", at),
		s.InsertAudit(itCtx, AuditRow{At: at, TeamID: p.adas, ActorUserID: p.bob, Action: "team.switch", Outcome: "ok", Detail: "{}"}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	theirs := itChannel(t, s, p.adas, "email", "bob@other.test")

	sent, _, err := s.InsertDelivery(itCtx, Delivery{TeamID: p.adas, RuleID: 1, ChannelID: theirs, Event: "opened", DedupeKey: "dx"}, at)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.SaveMessage(itCtx, p.adas, sent, "an alert that did not reach him", at); err != nil {
		t.Fatal(err)
	}

	// One that was removed a moment ago, and could be put back.
	if undo, err := s.RemoveAlertChannel(itCtx, p.adas, itChannel(t, s, p.adas, "email", "bob@example.test"), at); undo == 0 || err != nil {
		t.Fatal(undo, err)
	}

	if _, err := s.CreateAlertRule(itCtx, AlertRule{TeamID: p.adas, UserID: p.bob, ServiceID: 2, Kind: RuleStatus, MinSeverity: 1}, at); err != nil {
		t.Fatal(err)
	}

	h, ok, err := s.Holdings(itCtx, p.bob)
	if err != nil || !ok || h.Email != "bob@example.test" || h.AlertEmail != "bob@other.test" || len(h.Owned) != 1 || h.Apps != 1 || h.Claims != 1 || !slices.Equal(h.Member, []string{"Ada's team"}) {
		t.Fatalf("Holdings = %+v, %v, %v", h, ok, err)
	}

	if o := h.Owned[0]; o.ID != p.bobs || o.Others != 0 || o.Alerts != 1 || o.Channels != 2 || o.Checks != 1 || o.Services != 1 || o.Keys != 1 || !o.HasSub || o.Sub.Status != "canceled" {
		t.Fatalf("his team = %+v", o)
	}

	// A refusal takes nothing.
	all := itTraces(t, db, []string{"bob@example.test", "bob@other.test"}, p.bob, p.bobs)
	no := errors.New("not yet")

	if _, ok, err := s.DeleteAccount(itCtx, p.bob, func(Holdings) error { return no }); ok || !errors.Is(err, no) {
		t.Fatalf("a refused delete = %v, %v", ok, err)
	}

	if now := itTraces(t, db, []string{"bob@example.test", "bob@other.test"}, p.bob, p.bobs); !slices.Equal(now, all) {
		t.Fatalf("a refused delete changed the tables:\n%v\n%v", all, now)
	}

	if _, ok, err := s.DeleteAccount(itCtx, p.bob, func(got Holdings) error {
		if len(got.Owned) != 1 || got.Owned[0] != h.Owned[0] {
			t.Errorf("asked with %+v, want %+v", got, h)
		}

		return nil
	}); !ok || err != nil {
		t.Fatalf("DeleteAccount = %v, %v", ok, err)
	}

	left := itTraces(t, db, []string{"bob@example.test", "bob@other.test"}, p.bob, p.bobs)
	if want := []string{"alert_rules.user_id 1", "audit_log.actor_user_id 1"}; !slices.Equal(left, want) {
		t.Errorf("left of him: %v, want only the other team's own records: %v", left, want)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE channel_id = ?`, theirs); n != 0 {
		t.Error("the record of what was sent to him in the other team is left")
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM alert_messages m LEFT JOIN alert_deliveries d ON d.id = m.delivery_id WHERE d.id IS NULL`); n != 0 {
		t.Errorf("%d texts are left of deliveries that are gone", n)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM digest_sends`); n != 1 {
		t.Errorf("%d digest_sends rows, want the other subscriber's", n)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM contributions WHERE note = 'not his'`); n != 1 {
		t.Error("the offer of an address that differs by an accent was deleted")
	}

	// Hers is as it was, plus the alert he added to her team and his row in
	// its log, which are the team's.
	after := itTraces(t, db, []string{"ada@example.test"}, p.ada, p.adas)
	for i, line := range before {
		switch line {
		case "alert_rules.team_id 1", "audit_log.team_id 1":
			before[i] = strings.TrimSuffix(line, "1") + "2"
		case "team_members.team_id 2":
			before[i] = "team_members.team_id 1"
		}
	}

	if !slices.Equal(before, after) {
		t.Errorf("another person's rows changed:\nbefore %v\nafter  %v", before, after)
	}

	// Gone means gone, and the address starts again.
	if _, ok, err := s.DeleteAccount(itCtx, p.bob, func(Holdings) error { return nil }); ok || err != nil {
		t.Errorf("deleting twice = %v, %v", ok, err)
	}

	if id, err := s.CreateUser(itCtx, "bob@example.test", "", "", at); err != nil || id == p.bob {
		t.Errorf("a new account = %d, %v", id, err)
	}
}

// An alert address that is also another account's stays that account's: its
// newsletter and waitlist rows are not the deleted person's.
func TestITI63AnotherAccountsAddressIsKept(t *testing.T) {
	s, db := itStore(t)
	p := itTwo(t, s)

	if err := s.CreateAlertEmailLink(itCtx, "h", p.bob, "ada@example.test", at, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := s.ConfirmAlertEmail(itCtx, "h", at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	itChannel(t, s, p.adas, "email", "ada@example.test")

	if err := s.InsertNewsletter(itCtx, "ada@example.test", "n", at); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := s.DeleteAccount(itCtx, p.bob, func(Holdings) error { return nil }); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if itCount(t, db, `SELECT COUNT(*) FROM newsletter_subscribers`) != 1 || len(itTargets(t, s, p.adas)) != 1 {
		t.Error("the other account lost its weekly email or its alerts")
	}
}

// Someone who is being added to a team as its owner deletes the account
// either stops the delete or is refused; nobody ends up in a team that is
// gone.
func TestITI63NobodyJoinsATeamThatIsBeingDeleted(t *testing.T) {
	s, db := itStore(t)

	for i := range 10 {
		owner, err := s.CreateUser(itCtx, fmt.Sprintf("o%d@example.test", i), "", "", at)
		if err != nil {
			t.Fatal(err)
		}

		guest, _ := s.CreateUser(itCtx, fmt.Sprintf("g%d@example.test", i), "", "", at)
		team, _ := s.CreateTeam(itCtx, "t", owner, at)
		busy := errors.New("has members")

		var wg sync.WaitGroup

		wg.Add(2)

		var added, gone bool

		go func() {
			defer wg.Done()

			added, _ = s.AddMember(itCtx, team, guest, RoleMember, at)
		}()
		go func() {
			defer wg.Done()

			var err error
			if _, gone, err = s.DeleteAccount(itCtx, owner, func(h Holdings) error {
				if h.Owned[0].Others > 0 {
					return busy
				}

				return nil
			}); err != nil && !errors.Is(err, busy) {
				t.Errorf("delete: %v", err)
			}
		}()

		wg.Wait()

		if added == gone {
			t.Errorf("round %d: added %v and deleted %v", i, added, gone)
		}
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM team_members m LEFT JOIN teams t ON t.id = m.team_id WHERE t.id IS NULL`); n != 0 {
		t.Errorf("%d seats in teams that are gone", n)
	}
}

// A channel to someone who left the team is told from every other by the
// activity log: it says who left which team.
func TestITI64WhoLeftIsReadFromTheLog(t *testing.T) {
	s, db := itStore(t)
	p := itTwo(t, s)

	log := func(team, user uint64, action, outcome string) {
		t.Helper()

		if err := s.InsertAudit(itCtx, AuditRow{At: at, TeamID: team, ActorUserID: user, Action: action, TargetType: "user",
			TargetID: strconv.FormatUint(user, 10), Outcome: outcome}); err != nil {
			t.Fatal(err)
		}
	}

	// Cleo has an account and was never in Ada's team. Dan asked to leave
	// it and was refused.
	cleo, err := s.CreateUser(itCtx, "cleo@else.test", "Cleo", "", at)
	if err != nil {
		t.Fatal(err)
	}

	dan, err := s.CreateUser(itCtx, "dan@else.test", "Dan", "", at)
	if err != nil {
		t.Fatal(err)
	}

	log(p.bobs, cleo, AuditLeft, "ok") // another team's row
	log(p.adas, dan, AuditLeft, "refused")
	log(p.adas, cleo, "team.invite", "ok")

	const bob = "bob@example.test"

	for _, c := range []string{"ada@example.test", bob, "cleo@else.test", "dan@else.test", "ops@nobody.test"} {
		itChannel(t, s, p.adas, "email", c)
	}

	itChannel(t, s, p.adas, "webhook", bob)
	itChannel(t, s, p.bobs, "email", bob)

	left := func(when string, want ...string) {
		t.Helper()

		list, err := s.AlertChannels(itCtx, p.adas)
		if err != nil {
			t.Fatal(err)
		}

		on, err := s.EnabledChannels(itCtx, p.adas)
		if err != nil {
			t.Fatal(err)
		}

		many, err := s.ChannelsOfTeams(itCtx, []uint64{p.adas, p.bobs})
		if err != nil {
			t.Fatal(err)
		}

		for what, cs := range map[string][]AlertChannel{"AlertChannels": list, "EnabledChannels": on, "ChannelsOfTeams": many[p.adas]} {
			got := []string{}

			for _, c := range cs {
				if c.Left {
					got = append(got, c.Kind+" "+c.Target)
				}
			}

			if len(cs) != 6 || !slices.Equal(got, append([]string{}, want...)) {
				t.Errorf("%s, %s: %d channels, left %v, want %v", when, what, len(cs), got, want)
			}
		}

		if own := many[p.bobs]; len(own) != 1 || own[0].Left {
			t.Errorf("%s: his own team's = %+v", when, own)
		}
	}

	left("while he is in it")

	// The seat goes, the channel stays.
	if _, err := db.Exec(`DELETE FROM team_members WHERE team_id = ? AND user_id = ?`, p.adas, p.bob); err != nil {
		t.Fatal(err)
	}

	left("with no row that says so") // nothing is guessed

	log(p.adas, p.bob, AuditRemoved, "ok")
	left("after he was removed", "email "+bob)

	// The daily email and the history know it too.
	var id uint64
	if err := db.QueryRow(`SELECT id FROM alert_channels WHERE team_id = ? AND kind = 'email' AND target = ?`, p.adas, bob).Scan(&id); err != nil {
		t.Fatal(err)
	}

	held := itSent(t, s, Delivery{TeamID: p.adas, ChannelID: id, IncidentID: 5}, DeliveryPending, "", at)
	if err := s.HoldForDigest(itCtx, held, "a line"); err != nil {
		t.Fatal(err)
	}

	if due, err := s.DigestDue(itCtx, at.Add(time.Hour)); err != nil || len(due) != 1 || !due[0].Left || due[0].To != bob {
		t.Errorf("DigestDue = %+v, %v", due, err)
	}

	failed := itSent(t, s, Delivery{TeamID: p.adas, ChannelID: id, IncidentID: 6}, DeliveryFailed, "down", at.Add(time.Minute))
	if err := s.SaveMessage(itCtx, p.adas, failed, "{}", at); err != nil {
		t.Fatal(err)
	}

	if sent, _, err := s.SentAlerts(itCtx, p.adas, SentFilter{Failed: true}, 0, 10); err != nil || len(sent) != 1 || sent[0].CanRetry {
		t.Errorf("SentAlerts = %+v, %v", sent, err)
	}

	if err := s.FinishDelivery(itCtx, held, DeliveryLeft, "", at); err != nil {
		t.Fatal(err)
	}

	if told, err := s.ToldOfIncident(itCtx, p.adas, 5, at); err != nil || len(told) != 0 {
		t.Errorf("told = %v, %v", told, err)
	}

	// The row that says it stays while the channel does.
	later := at.Add(24 * time.Hour)
	if _, err := s.PruneAudit(itCtx, later, 100); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM audit_log`); n != 1 {
		t.Errorf("%d rows are kept, want the one", n)
	}

	left("after the log was pruned", "email "+bob)

	// Back in the team, it is a member's address again.
	if ok, err := s.AddMember(itCtx, p.adas, p.bob, RoleMember, at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	left("after he came back")

	// And with the channel gone the row goes too.
	if ok, err := s.DeleteAlertChannel(itCtx, p.adas, id); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if n, err := s.PruneAudit(itCtx, later, 100); n != 1 || err != nil {
		t.Errorf("PruneAudit = %d, %v", n, err)
	}
}
