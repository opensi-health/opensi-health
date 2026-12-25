//go:build integration

package store

import (
	"context"
	"slices"
	"testing"
	"time"
)

// Everything the page for owners does with the two tables, on a real MySQL.
func TestITOwnerClaims(t *testing.T) {
	s, db := itStore(t)
	ada, _ := itTeam(t, s, "ada@example.test", "")
	bob, _ := itTeam(t, s, "bob@example.test", "")

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}

	const a, b = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	must(s.StartOwnerClaim(itCtx, ada, 7, "acme.com", a, a, at))
	// A second start keeps the value; a claim without proof follows the domain.
	must(s.StartOwnerClaim(itCtx, ada, 7, "acme.ai", b, b, at))
	must(s.StartOwnerClaim(itCtx, bob, 7, "acme.ai", b, b, at))

	c, ok, err := s.OwnerClaimOf(itCtx, ada, 7)
	if err != nil || !ok || c.Token != a || c.Stop != a || c.Domain != "acme.ai" || c.Email != "ada@example.test" || !c.ProvedAt.IsZero() || c.MailOff {
		t.Fatalf("claim = %+v, %v, %v", c, ok, err)
	}

	if _, ok, err := s.OwnerClaimOf(itCtx, ada, 8); ok || err != nil {
		t.Errorf("another service: %v, %v", ok, err)
	}

	add := func(limit int) bool {
		t.Helper()

		ok, err := s.AddOwnerRequest(itCtx, c.ID, "name", "Acme é", "https://acme.ai/about", limit, at)
		must(err)

		return ok
	}

	if add(10) {
		t.Error("a correction without proof was stored")
	}

	if ok, err := s.AskOwnerCode(itCtx, c.ID, time.Time{}, at); ok || err != nil {
		t.Errorf("a code without proof: %v, %v", ok, err)
	}

	if ps, err := s.ProvedOwners(itCtx); err != nil || len(ps) != 0 {
		t.Errorf("ProvedOwners = %+v, %v", ps, err)
	}

	must(s.ProveOwner(itCtx, c.ID, "dns", at))
	must(s.ProveOwner(itCtx, c.ID, "file", at.Add(time.Hour)))

	other, _, err := s.OwnerClaimOf(itCtx, bob, 7)
	must(err)
	must(s.ProveOwner(itCtx, other.ID, "file", at.Add(-time.Hour)))

	// The first proof of the service is the one shown.
	if ps, err := s.ProvedOwners(itCtx); err != nil || len(ps) != 1 || ps[0].ServiceID != 7 || ps[0].Domain != "acme.ai" || !ps[0].At.Equal(at.Add(-time.Hour)) {
		t.Errorf("ProvedOwners = %+v, %v", ps, err)
	}

	// So is the first on each domain, after the page moved.
	must(s.StartOwnerClaim(itCtx, ada, 9, "new.com", "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", at))
	must(s.StartOwnerClaim(itCtx, bob, 9, "old.com", "ffffffffffffffffffffffffffffffff", "ffffffffffffffffffffffffffffffff", at))

	for i, who := range []uint64{bob, ada} {
		moved, _, err := s.OwnerClaimOf(itCtx, who, 9)
		must(err)
		must(s.ProveOwner(itCtx, moved.ID, "dns", at.Add(time.Duration(i)*time.Hour)))
	}

	if ps, err := s.ProvedOwners(itCtx); err != nil || len(ps) != 3 || ps[1].Domain != "new.com" || ps[2].Domain != "old.com" {
		t.Errorf("ProvedOwners = %+v, %v", ps, err)
	}

	for _, who := range []uint64{ada, bob} {
		if ok, err := s.DropOwnerClaim(itCtx, who, 9); !ok || err != nil {
			t.Errorf("drop: %v, %v", ok, err)
		}
	}

	// A proven claim keeps its domain.
	must(s.StartOwnerClaim(itCtx, ada, 7, "elsewhere.com", b, "cccccccccccccccccccccccccccccccc", at))

	if c, _, err = s.OwnerClaimOf(itCtx, ada, 7); err != nil || c.Domain != "acme.ai" || c.ProvedBy != "dns" || !c.ProvedAt.Equal(at) {
		t.Errorf("proven claim = %+v, %v", c, err)
	}

	// The code, once, and the reminder after it.
	remind := at.Add(7 * 24 * time.Hour)

	if ok, err := s.AskOwnerCode(itCtx, c.ID, remind, at); !ok || err != nil {
		t.Fatalf("AskOwnerCode = %v, %v", ok, err)
	}

	if ok, err := s.AskOwnerCode(itCtx, c.ID, remind, at); ok || err != nil {
		t.Errorf("asked twice: %v, %v", ok, err)
	}

	ids := func(cs []OwnerClaim, err error) (out []uint64) {
		t.Helper()
		must(err)

		for _, c := range cs {
			out = append(out, c.ID)
		}

		return out
	}

	if got := ids(s.OwnerCodesDue(itCtx, 10)); !slices.Equal(got, []uint64{c.ID}) {
		t.Errorf("codes due = %v", got)
	}

	if got := ids(s.OwnerRemindersDue(itCtx, remind, 10)); got != nil {
		t.Errorf("a reminder before the code: %v", got)
	}

	take := func(kind string, id uint64, now time.Time) bool {
		t.Helper()

		ok, err := s.TakeOwnerMail(itCtx, kind, id, now)
		must(err)

		return ok
	}

	if !take(OwnerCode, c.ID, at) || take(OwnerCode, c.ID, at) {
		t.Error("the code was not taken exactly once")
	}

	must(s.ReleaseOwnerMail(itCtx, OwnerCode, c.ID))

	if !take(OwnerCode, c.ID, at) {
		t.Error("a code given back can't be taken")
	}

	if got := ids(s.OwnerRemindersDue(itCtx, remind.Add(-time.Second), 10)); got != nil {
		t.Errorf("early: %v", got)
	}

	if got := ids(s.OwnerRemindersDue(itCtx, remind, 10)); !slices.Equal(got, []uint64{c.ID}) {
		t.Errorf("reminders due = %v", got)
	}

	if !take(OwnerReminder, c.ID, remind) || ids(s.OwnerRemindersDue(itCtx, remind, 10)) != nil {
		t.Error("the reminder is not sent exactly once")
	}

	// Corrections: at most the limit, a reading first, one answer each.
	if !add(2) || !add(2) || add(2) {
		t.Error("the limit of open corrections doesn't hold")
	}

	if ok, err := s.AddOwnerRequest(itCtx, c.ID, "reading", "Down", "https://status.acme.ai", 10, at); !ok || err != nil {
		t.Fatalf("%v, %v", ok, err)
	}

	open, err := s.OwnerRequestsOpen(itCtx, 10)
	if err != nil || len(open) != 3 || open[0].Field != "reading" || open[1].ID > open[2].ID || open[1].Value != "Acme é" || open[1].ServiceID != 7 || open[1].Email != "ada@example.test" {
		t.Fatalf("open = %+v, %v", open, err)
	}

	if ok, err := s.AnswerOwnerRequest(itCtx, open[0].ID, RequestNo, "It says up.", at); !ok || err != nil {
		t.Errorf("answer: %v, %v", ok, err)
	}

	if ok, err := s.AnswerOwnerRequest(itCtx, open[0].ID, RequestDone, "", at); ok || err != nil {
		t.Errorf("a second answer: %v, %v", ok, err)
	}

	if due, err := s.OwnerAnswersDue(itCtx, 10); err != nil || len(due) != 1 || due[0].Answer != "It says up." || !due[0].Answered.Equal(at) {
		t.Errorf("answers due = %+v, %v", due, err)
	}

	if !take(OwnerAnswer, open[0].ID, at) || take(OwnerAnswer, open[0].ID, at) {
		t.Error("the answer was not taken exactly once")
	}

	// Each email is counted by itself, in the caps that all mail shares too.
	first, err := s.LogOwnerMail(itCtx, at)
	must(err)

	_, err = s.LogOwnerMail(itCtx, at.Add(time.Hour))
	must(err)

	counts := func(since time.Time, want int) {
		t.Helper()

		for name, count := range map[string]func(context.Context, time.Time) (int, error){
			"owners": s.OwnerMailsSince, "weekly": s.WeeklyEmailsSince, "alerts": s.AlertEmailsSince,
		} {
			if n, err := count(itCtx, since); n != want || err != nil {
				t.Errorf("%s: %d emails counted, %v; want %d", name, n, err, want)
			}
		}
	}

	counts(at, 2)
	counts(at.Add(time.Second), 1)
	must(s.UnlogOwnerMail(itCtx, first))
	counts(at, 1)

	// The operators hear of each correction once.
	if last, err := s.OwnersToldAt(itCtx); err != nil || !last.IsZero() {
		t.Errorf("told at %v, %v", last, err)
	}

	must(s.TellOwnerRequests(itCtx, open[1].ID, at))
	must(s.TellOwnerRequests(itCtx, open[1].ID, at.Add(time.Hour)))

	if last, err := s.OwnersToldAt(itCtx); err != nil || !last.Equal(at) {
		t.Errorf("told at %v, %v", last, err)
	}

	if rs, err := s.OwnerRequestsOpen(itCtx, 10); err != nil || len(rs) != 2 || rs[0].Told.IsZero() || !rs[1].Told.IsZero() {
		t.Errorf("open = %+v, %v", rs, err)
	}

	if rs, err := s.OwnerRequestsOf(itCtx, c.ID, 2); err != nil || len(rs) != 2 || rs[0].ID < rs[1].ID {
		t.Errorf("own = %+v, %v", rs, err)
	}

	// After the last failed try the code can be asked for again.
	must(s.ForgetOwnerCode(itCtx, c.ID))

	if ok, err := s.AskOwnerCode(itCtx, c.ID, remind, at); !ok || err != nil {
		t.Errorf("asking again: %v, %v", ok, err)
	}

	// The link in an email ends all of them.
	if ok, err := s.StopOwnerMail(itCtx, a); !ok || err != nil {
		t.Errorf("stop: %v, %v", ok, err)
	}

	if ok, err := s.StopOwnerMail(itCtx, a); !ok || err != nil {
		t.Errorf("stop again: %v, %v", ok, err)
	}

	if ok, err := s.StopOwnerMail(itCtx, "dddddddddddddddddddddddddddddddd"); ok || err != nil {
		t.Errorf("an unknown link: %v, %v", ok, err)
	}

	if ok, err := s.AnswerOwnerRequest(itCtx, open[1].ID, RequestDone, "", at); !ok || err != nil {
		t.Errorf("answer: %v, %v", ok, err)
	}

	if due, err := s.OwnerAnswersDue(itCtx, 10); err != nil || len(due) != 0 {
		t.Errorf("answers due after the stop = %+v, %v", due, err)
	}

	// Asking for the code again starts with the next answer. One that waited
	// at a stop, or was given after it, is never emailed.
	again := func() {
		t.Helper()
		must(s.ForgetOwnerCode(itCtx, c.ID))

		if ok, err := s.AskOwnerCode(itCtx, c.ID, time.Time{}, at); !ok || err != nil {
			t.Fatalf("asking again: %v, %v", ok, err)
		}
	}

	again()

	if due, err := s.OwnerAnswersDue(itCtx, 10); err != nil || len(due) != 0 {
		t.Errorf("an answer from the stop is due: %+v, %v", due, err)
	}

	if ok, err := s.AnswerOwnerRequest(itCtx, open[2].ID, RequestDone, "", at); !ok || err != nil {
		t.Errorf("answer: %v, %v", ok, err)
	}

	if due, err := s.OwnerAnswersDue(itCtx, 10); err != nil || len(due) != 1 || due[0].ID != open[2].ID {
		t.Errorf("the next answer: %+v, %v", due, err)
	}

	if ok, err := s.StopOwnerMail(itCtx, a); !ok || err != nil {
		t.Errorf("stop: %v, %v", ok, err)
	}

	again()

	if due, err := s.OwnerAnswersDue(itCtx, 10); err != nil || len(due) != 0 {
		t.Errorf("an answer that waited at the stop is due: %+v, %v", due, err)
	}

	// Giving up a claim, and deleting an account, take everything along.
	count := func(table string) (n int) {
		t.Helper()
		must(db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n))

		return n
	}

	if ok, err := s.DropOwnerClaim(itCtx, ada, 7); !ok || err != nil || count("owner_requests") != 0 || count("owner_claims") != 1 {
		t.Errorf("drop: %v, %v", ok, err)
	}

	if ok, err := s.DropOwnerClaim(itCtx, ada, 7); ok || err != nil {
		t.Errorf("drop again: %v, %v", ok, err)
	}

	if _, err := db.Exec(`DELETE FROM teams WHERE owner_id = ?`, bob); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`DELETE FROM users WHERE id = ?`, bob); err != nil || count("owner_claims") != 0 {
		t.Errorf("a deleted account leaves its claim: %v", err)
	}
}
