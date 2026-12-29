//go:build integration

package store

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// What waits for a daily digest goes nowhere once its alert or its channel is
// paused, and does not come when it is started again.
func TestITAPauseDropsWhatWaitsForTheDigest(t *testing.T) {
	s, db := itStore(t)
	p := itTwo(t, s)

	one, two := itChannel(t, s, p.adas, "email", "one@example.test"), itChannel(t, s, p.adas, "email", "two@example.test")
	rules := itRules(t, s, p.ada, p.adas, 1, 2)
	held := map[uint64]bool{}

	for i, d := range []Delivery{
		{RuleID: rules[0].ID, ChannelID: one}, {RuleID: rules[1].ID, ChannelID: one}, {RuleID: rules[1].ID, ChannelID: two},
	} {
		d.TeamID, d.IncidentID, d.Event, d.DedupeKey = p.adas, 7, "opened", fmt.Sprintf("%064d", i)

		id, _, err := s.InsertDelivery(itCtx, d, at)
		if err != nil {
			t.Fatal(err)
		}

		if err := s.HoldForDigest(itCtx, id, "line"); err != nil {
			t.Fatal(err)
		}

		held[id] = true
	}

	due := func() (to []string) {
		t.Helper()

		items, err := s.DigestDue(itCtx, at.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}

		for _, it := range items {
			to = append(to, it.To)
		}

		return to
	}

	if err := s.PauseAlertRules(itCtx, p.adas, []uint64{rules[0].ID}, true, -1); err != nil {
		t.Fatal(err)
	}

	if got := due(); !slices.Equal(got, []string{"one@example.test", "two@example.test"}) {
		t.Errorf("with one alert paused: %v", got)
	}

	for _, paused := range []bool{true, false} {
		if err := s.PauseAlertChannel(itCtx, p.adas, one, paused); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.PauseAlertRules(itCtx, p.adas, []uint64{rules[0].ID}, false, -1); err != nil {
		t.Fatal(err)
	}

	if got := due(); !slices.Equal(got, []string{"two@example.test"}) {
		t.Errorf("after both were started again: %v", got)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE status = 'paused' AND line = ''`); n != 2 {
		t.Errorf("%d are recorded as not sent", n)
	}

	if told, err := s.ToldOfIncident(itCtx, p.adas, 7, at); err != nil || !slices.Equal(told, []uint64{two}) {
		t.Errorf("told = %v, %v", told, err)
	}
}

// Moving to an address that a paused channel has keeps the person's alerts
// coming.
func TestITAMoveKeepsAChannelThatWorks(t *testing.T) {
	s, _ := itStore(t)
	p := itTwo(t, s)

	itChannel(t, s, p.bobs, "email", "bob@example.test")
	have := itChannel(t, s, p.bobs, "email", "bob@other.test")

	if err := s.PauseAlertChannel(itCtx, p.bobs, have, true); err != nil {
		t.Fatal(err)
	}

	if err := s.CreateAlertEmailLink(itCtx, "h", p.bob, "bob@other.test", at, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := s.ConfirmAlertEmail(itCtx, "h", at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if on, err := s.EnabledChannels(itCtx, p.bobs); err != nil || len(on) != 1 || on[0].ID != have {
		t.Errorf("%+v, %v", on, err)
	}
}

// An agent's account that nobody took over is told apart from a guest.
func TestITAgentRulesSayTheyAreAnAgents(t *testing.T) {
	s, _ := itStore(t)
	team, user := itAgent(t, s, "k", at)
	itRules(t, s, user, team, 1)

	got, err := s.MatchingRules(itCtx, 1, RuleStatus, 4)
	if err != nil || len(got) != 1 || !got[0].Agent || !got[0].Guest {
		t.Errorf("%+v, %v", got, err)
	}
}

// Paused and started again twice over one outage, the daily email still tells
// of it, whether the alert was paused or the place.
func TestITAHeldAlertCanBeHeldAgain(t *testing.T) {
	s, _ := itStore(t)
	p := itTwo(t, s)

	one := itChannel(t, s, p.adas, "email", "one@example.test")
	rule := itRules(t, s, p.ada, p.adas, 1)[0].ID
	d := Delivery{TeamID: p.adas, RuleID: rule, ChannelID: one, IncidentID: 7, Event: "ongoing", DedupeKey: fmt.Sprintf("%064d", 1)}

	hold := func(round string) {
		t.Helper()

		id, ok, err := s.InsertDelivery(itCtx, d, at)
		if err != nil || !ok {
			t.Fatalf("%s: not taken: %v", round, err)
		}

		if err := s.HoldForDigest(itCtx, id, "line"); err != nil {
			t.Fatal(err)
		}
	}

	alert := func(paused bool) error { return s.PauseAlertRules(itCtx, p.adas, []uint64{rule}, paused, -1) }
	place := func(paused bool) error { return s.PauseAlertChannel(itCtx, p.adas, one, paused) }

	for i, pause := range []func(bool) error{alert, alert, place, place, alert} {
		hold(fmt.Sprint("round ", i))

		if err := pause(true); err != nil {
			t.Fatal(err)
		}

		if err := pause(false); err != nil {
			t.Fatal(err)
		}
	}

	hold("at last")

	if due, err := s.DigestDue(itCtx, at.Add(time.Hour)); err != nil || len(due) != 1 {
		t.Errorf("%+v, %v", due, err)
	}
}

// Moving the alert address keeps what waits for the daily email.
func TestITAMoveTakesWhatWaitsForTheDigest(t *testing.T) {
	s, db := itStore(t)
	p := itTwo(t, s)

	old := itChannel(t, s, p.bobs, "email", "bob@example.test")
	// The new address is a place already.
	itChannel(t, s, p.bobs, "email", "bob@other.test")
	rule := itRules(t, s, p.bob, p.bobs, 1)[0].ID

	id, _, err := s.InsertDelivery(itCtx, Delivery{TeamID: p.bobs, RuleID: rule, ChannelID: old, IncidentID: 7, Event: "opened",
		DedupeKey: fmt.Sprintf("%064d", 2)}, at)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.HoldForDigest(itCtx, id, "line"); err != nil {
		t.Fatal(err)
	}

	if err := s.CreateAlertEmailLink(itCtx, "h", p.bob, "bob@other.test", at, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	// What the new address holds already is not listed twice.
	to := uint64(itCount(t, db, `SELECT id FROM alert_channels WHERE target = 'bob@other.test'`))
	for i, channel := range []uint64{old, to} {
		id, _, err := s.InsertDelivery(itCtx, Delivery{TeamID: p.bobs, RuleID: rule, ChannelID: channel, IncidentID: 8, Event: "opened",
			DedupeKey: fmt.Sprintf("%064d", 3+i)}, at)
		if err != nil {
			t.Fatal(err)
		}

		if err := s.HoldForDigest(itCtx, id, "line"); err != nil {
			t.Fatal(err)
		}
	}

	if _, ok, err := s.ConfirmAlertEmail(itCtx, "h", at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	due, err := s.DigestDue(itCtx, at.Add(time.Hour))
	if err != nil || len(due) != 2 || due[0].To != "bob@other.test" {
		t.Errorf("%+v, %v", due, err)
	}
}

// The statements of the rollback in docs/DECISIONS-accounts.md, as written.
func TestITTheRollbackStatementsStartWhatFits(t *testing.T) {
	s, db := itStore(t)
	p := itTwo(t, s)

	doc, err := os.ReadFile("../../docs/DECISIONS-accounts.md")
	if err != nil {
		t.Fatal(err)
	}

	_, part, _ := strings.Cut(string(doc), "## Watching from any AI app")
	_, block, _ := strings.Cut(part, "```sql\n")
	block, _, _ = strings.Cut(block, "\n```")

	statements := strings.Split(strings.TrimSuffix(strings.TrimSpace(block), ";"), ";\n")
	if len(statements) != 3 {
		t.Fatalf("%d statements", len(statements))
	}

	team, agent := itAgent(t, s, "k", at)

	ids := func(user uint64, team uint64, services ...uint32) {
		t.Helper()

		for _, r := range itRules(t, s, user, team, services...) {
			if err := s.PauseAlertRules(itCtx, team, []uint64{r.ID}, true, -1); err != nil {
				t.Fatal(err)
			}
		}
	}

	ids(p.ada, p.adas, 1, 2, 3)
	ids(agent, team, 1)

	// Bob's has more than Free covers.
	ids(p.bob, p.bobs, 1, 2)
	ids(p.bob, p.bobs, 3, 4)

	for _, q := range statements[:2] {
		if _, err := db.ExecContext(itCtx, q); err != nil {
			t.Fatal(err)
		}
	}

	for who, want := range map[uint64]int{p.adas: 3, p.bobs: 0, team: 0} {
		if n := itCount(t, db, fmt.Sprintf(`SELECT COUNT(*) FROM alert_rules WHERE team_id = %d AND enabled = 1`, who)); n != want {
			t.Errorf("team %d has %d alerts on, want %d", who, n, want)
		}
	}

	var id, owner uint64
	if err := db.QueryRowContext(itCtx, statements[2]).Scan(&id, &owner); err != nil || id != p.bobs {
		t.Errorf("listed %d, %v", id, err)
	}
}

// A claim is forgotten, and a question to a person on the same host is not.
func TestITForgetSiteClaimKeepsAQuestion(t *testing.T) {
	s, db := itStore(t)

	for host, said := range map[string]string{"one.test": "owner-says", "two.test": "unsure"} {
		if err := s.AskSiteReview(itCtx, host, ReviewFit, said, at); err != nil {
			t.Fatal(err)
		}

		if err := s.ForgetSiteClaim(itCtx, host, "unsure"); err != nil {
			t.Fatal(err)
		}
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM site_reviews WHERE host = 'two.test'`); n != 1 {
		t.Errorf("the question: %d", n)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM site_reviews`); n != 1 {
		t.Errorf("%d entries", n)
	}
}

// What was claimed and not yet sent stays unsent once its alert or its channel
// is paused, and is not what the channel last heard.
func TestITAPauseDropsWhatIsStillToBeSent(t *testing.T) {
	s, db := itStore(t)
	p := itTwo(t, s)

	one, two := itChannel(t, s, p.adas, "email", "one@example.test"), itChannel(t, s, p.adas, "email", "two@example.test")
	rules := itRules(t, s, p.ada, p.adas, 1, 2)

	for i, d := range []Delivery{{RuleID: rules[0].ID, ChannelID: one}, {RuleID: rules[1].ID, ChannelID: two}} {
		d.TeamID, d.IncidentID, d.Event, d.Subject, d.DedupeKey = p.adas, 7, "opened", "said", fmt.Sprintf("%064d", i)

		if _, _, err := s.InsertDelivery(itCtx, d, at); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.PauseAlertRules(itCtx, p.adas, []uint64{rules[0].ID}, true, -1); err != nil {
		t.Fatal(err)
	}

	if err := s.PauseAlertChannel(itCtx, p.adas, two, true); err != nil {
		t.Fatal(err)
	}

	if left, err := s.Unsent(itCtx, at.Add(-time.Hour), at.Add(time.Hour)); err != nil || len(left) != 0 {
		t.Errorf("Unsent = %+v, %v", left, err)
	}

	if said, err := s.LastSaid(itCtx, p.adas, one, 7, 0, at); err != nil || said != "" {
		t.Errorf("LastSaid = %q, %v", said, err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE status = 'paused'`); n != 2 {
		t.Errorf("%d are recorded as not sent", n)
	}
}

// What waits to be sent to an address goes with it when the address is moved.
func TestITAMoveTakesWhatWaitsToBeSent(t *testing.T) {
	s, _ := itStore(t)
	p := itTwo(t, s)

	old := itChannel(t, s, p.bobs, "email", "bob@example.test")
	rule := itRules(t, s, p.bob, p.bobs, 1)[0].ID
	d := Delivery{TeamID: p.bobs, RuleID: rule, ChannelID: old, IncidentID: 7, Event: "opened", DedupeKey: fmt.Sprintf("%064d", 1)}

	id, _, err := s.InsertDelivery(itCtx, d, at)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.CreateAlertEmailLink(itCtx, "h", p.bob, "bob@other.test", at, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := s.ConfirmAlertEmail(itCtx, "h", at); !ok || err != nil {
		t.Fatal(ok, err)
	}

	on, err := s.EnabledChannels(itCtx, p.bobs)
	if err != nil || len(on) != 1 {
		t.Fatalf("%+v, %v", on, err)
	}

	left, err := s.Unsent(itCtx, at.Add(-time.Hour), at.Add(time.Hour))
	if err != nil || len(left) != 1 || left[0].ID != id || left[0].ChannelID != on[0].ID {
		t.Errorf("Unsent = %+v, %v", left, err)
	}
}

// An agent's account that ends unused takes what it had not sent with it.
func TestITAnEndedAgentAccountLeavesNothingToSend(t *testing.T) {
	s, db := itStore(t)
	team, user := itAgent(t, s, "k", at)
	one := itChannel(t, s, team, "email", "one@example.test")
	rule := itRules(t, s, user, team, 1)[0].ID
	d := Delivery{TeamID: team, RuleID: rule, ChannelID: one, IncidentID: 7, Event: "opened", DedupeKey: fmt.Sprintf("%064d", 1)}

	id, _, err := s.InsertDelivery(itCtx, d, at)
	if err != nil {
		t.Fatal(err)
	}

	if gone, err := s.DeleteUnclaimed(itCtx, team, func(AgentAccount) bool { return true }); !gone || err != nil {
		t.Fatal(gone, err)
	}

	if left, err := s.Unsent(itCtx, at.Add(-time.Hour), at.Add(time.Hour)); err != nil || len(left) != 0 {
		t.Errorf("Unsent = %+v, %v", left, err)
	}

	if ok, err := s.Retake(itCtx, id, d.DedupeKey, d.DedupeKey, "opened", "", at.Add(time.Hour), at); ok || err != nil {
		t.Errorf("Retake = %v, %v", ok, err)
	}

	if m, err := s.MatchingRules(itCtx, 1, RuleStatus, 4); err != nil || len(m) != 0 {
		t.Errorf("MatchingRules = %+v, %v", m, err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM alert_channels WHERE team_id = ?`, team); n != 0 {
		t.Errorf("%d channels are left", n)
	}
}

// Owed nothing of a change are the alerts and places set up after it, and the
// channels with a delivery about the incident from since then.
func TestITNotDue(t *testing.T) {
	s, _ := itStore(t)
	p := itTwo(t, s)

	one, two := itChannel(t, s, p.adas, "email", "one@example.test"), itChannel(t, s, p.adas, "email", "two@example.test")
	rule := itRules(t, s, p.ada, p.adas, 1)[0].ID
	d := Delivery{TeamID: p.adas, RuleID: rule, ChannelID: one, IncidentID: 7, Event: "opened", DedupeKey: fmt.Sprintf("%064d", 1)}

	id, _, err := s.InsertDelivery(itCtx, d, at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	rules, channels, err := s.NotDue(itCtx, 7, at.Add(time.Minute))
	if err != nil || len(rules) != 0 || !slices.Equal(channels, []uint64{one}) {
		t.Errorf("after both were set up: %v %v, %v", rules, channels, err)
	}

	rules, channels, err = s.NotDue(itCtx, 7, at.Add(-time.Hour))
	slices.Sort(channels)

	if err != nil || !slices.Equal(rules, []uint64{rule}) || !slices.Equal(slices.Compact(channels), []uint64{one, two}) {
		t.Errorf("before both were set up: %v %v, %v", rules, channels, err)
	}

	if paused, err := s.PausedDelivery(itCtx, id); paused || err != nil {
		t.Errorf("PausedDelivery = %v, %v", paused, err)
	}

	if err := s.PauseAlertChannel(itCtx, p.adas, one, true); err != nil {
		t.Fatal(err)
	}

	if paused, err := s.PausedDelivery(itCtx, id); !paused || err != nil {
		t.Errorf("PausedDelivery = %v, %v", paused, err)
	}
}
