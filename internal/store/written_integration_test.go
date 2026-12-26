//go:build integration

package store

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type writtenRig struct {
	t  *testing.T
	s  *Store
	db *sql.DB
	at time.Time
}

func newWrittenRig(t *testing.T) *writtenRig {
	t.Helper()
	t.Parallel()

	s, db := itStore(t)

	return &writtenRig{t: t, s: s, db: db, at: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)}
}

func (r *writtenRig) must(err error) {
	r.t.Helper()

	if err != nil {
		r.t.Fatal(err)
	}
}

// joins puts people on a waitlist and gives their rows' IDs.
func (r *writtenRig) joins(feature string, emails ...string) []uint64 {
	r.t.Helper()

	var ids []uint64

	for _, e := range emails {
		r.must(r.s.InsertWaitlist(itCtx, e, feature, "/pricing", "", true, r.at))
	}

	for _, e := range emails {
		var id uint64

		r.must(r.db.QueryRowContext(itCtx, `SELECT id FROM waitlist WHERE email = ? AND feature = ?`, e, feature).Scan(&id))
		ids = append(ids, id)
	}

	return ids
}

func (r *writtenRig) form(n int) string {
	s := strconv.Itoa(n)

	return "0123456789abcdef0123456789abcdef"[:32-len(s)] + s
}

func (r *writtenRig) write(form int, feature string, issue uint64, to ...string) uint64 {
	r.t.Helper()

	id, added, err := r.s.AddWritten(itCtx, Written{Form: r.form(form), Feature: feature, IssueID: issue, Subject: "Hello", Body: "A line"}, to, r.at)
	if err != nil || !added {
		r.t.Fatalf("written: %v %v", added, err)
	}

	return id
}

func (r *writtenRig) due(at time.Time) []WrittenMail {
	r.t.Helper()

	out, err := r.s.WrittenDue(itCtx, 0, at, 50)
	r.must(err)

	return out
}

// went takes and sends every email that is due.
func (r *writtenRig) went(at time.Time) {
	r.t.Helper()

	for _, m := range r.due(at) {
		ok, err := r.s.TakeWritten(itCtx, m.ID, at)
		if err != nil || !ok {
			r.t.Fatalf("taken: %v %v", ok, err)
		}

		_, err = r.s.WrittenWent(itCtx, m.ID, at)
		r.must(err)
	}
}

func (r *writtenRig) count(q string, args ...any) int {
	r.t.Helper()

	return itCount(r.t, r.db, q, args...)
}

// A text is stored once however often its form is sent, with one email for
// each person, and each of those is taken by one sender alone.
func TestN7WrittenOnceAndTakenOnceOnRealMySQL(t *testing.T) {
	r := newWrittenRig(t)
	r.joins("plan_pro", "ada@example.com", "bob@example.com")

	var (
		wg    sync.WaitGroup
		added atomic.Int32
		ids   sync.Map
	)

	for range 8 {
		wg.Go(func() {
			id, ok, err := r.s.AddWritten(itCtx, Written{Form: r.form(1), Feature: "plan_pro", Subject: "Hi", Body: "B"}, []string{"ada@example.com", "bob@example.com"}, r.at)
			if err != nil {
				t.Error(err)
			}

			if ok {
				added.Add(1)
			}

			ids.Store(id, true)
		})
	}

	wg.Wait()

	n := 0

	ids.Range(func(any, any) bool { n++; return true })

	if added.Load() != 1 || n != 1 || r.count(`SELECT COUNT(*) FROM written_mails`) != 2 {
		t.Fatalf("stored %d times under %d IDs", added.Load(), n)
	}

	due := r.due(r.at)
	if len(due) != 2 || due[0].Email != "ada@example.com" || due[0].ListID == 0 || due[0].Free || due[0].Subject != "Hi" || due[0].Feature != "plan_pro" {
		t.Fatalf("due = %+v", due)
	}

	var won atomic.Int32

	for range 8 {
		wg.Go(func() {
			ok, err := r.s.TakeWritten(itCtx, due[0].ID, r.at)
			if err != nil {
				t.Error(err)
			}

			if ok {
				won.Add(1)
			}
		})
	}

	wg.Wait()

	if won.Load() != 1 {
		t.Fatalf("taken by %d senders", won.Load())
	}

	if id, ok, err := r.s.WrittenAs(itCtx, r.form(1)); err != nil || !ok || id != due[0].Message {
		t.Errorf("found again: %d %v %v", id, ok, err)
	}

	if _, ok, err := r.s.WrittenAs(itCtx, r.form(2)); err != nil || ok {
		t.Errorf("another form is found: %v %v", ok, err)
	}
}

// An email that nobody finished waits again and says that it may have gone
// out. One that failed for good can be sent again, under a new key only where
// the old one can't stand for an email that arrived.
func TestWrittenTriesOnRealMySQL(t *testing.T) {
	r := newWrittenRig(t)
	r.joins("plan_pro", "a@example.com", "b@example.com", "c@example.com", "d@example.com")

	id := r.write(1, "plan_pro", 0, "a@example.com", "b@example.com", "c@example.com", "d@example.com")
	due := r.due(r.at)

	for _, m := range due {
		if ok, err := r.s.TakeWritten(itCtx, m.ID, r.at); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}

	_, err := r.s.WrittenWent(itCtx, due[0].ID, r.at)
	r.must(err)
	r.must(r.s.WrittenWaits(itCtx, due[1].ID, 1, r.at.Add(10*time.Minute), true))
	r.must(r.s.WrittenFails(itCtx, due[2].ID, WrittenRefused, false))

	// The fourth was left by a process that stopped.
	r.must(r.s.WrittenStopped(itCtx, r.at))

	if got := r.due(r.at.Add(time.Minute)); len(got) != 0 {
		t.Fatalf("given back too early: %+v", got)
	}

	r.must(r.s.WrittenStopped(itCtx, r.at.Add(time.Second)))

	later := r.at.Add(11 * time.Minute)

	got := r.due(later)
	if len(got) != 2 || got[0].Email != "b@example.com" || got[0].Tries != 1 || !got[0].Unsure.Equal(r.at) || got[1].Email != "d@example.com" || !got[1].Unsure.Equal(r.at) || got[1].Tries != 0 {
		t.Fatalf("due again = %+v", got)
	}

	if ok, err := r.s.TakeWritten(itCtx, got[0].ID, later); err != nil || !ok {
		t.Fatal(ok, err)
	}

	r.must(r.s.WrittenFails(itCtx, got[0].ID, WrittenUnsure, true))

	// All that surely failed: the refused one alone.
	if n, err := r.s.SendWrittenAgain(itCtx, id, 0, later); err != nil || n != 1 {
		t.Fatalf("sent again: %d %v", n, err)
	}

	// By name the one that may have arrived too: within a day under its key.
	if n, err := r.s.SendWrittenAgain(itCtx, id, got[0].ID, later); err != nil || n != 1 {
		t.Fatalf("sent again: %d %v", n, err)
	}

	rounds := map[string]int{}
	mails, err := r.s.WrittenMails(itCtx, id)
	r.must(err)

	for _, m := range mails {
		rounds[m.Email] = m.Round
	}

	if rounds["a@example.com"] != 1 || rounds["b@example.com"] != 1 || rounds["c@example.com"] != 2 || mails[0].State != WrittenSent {
		t.Fatalf("rounds = %v, %+v", rounds, mails)
	}

	// One that arrived can't be sent again.
	if n, err := r.s.SendWrittenAgain(itCtx, id, due[0].ID, later); err != nil || n != 0 {
		t.Fatalf("one that arrived goes again: %d %v", n, err)
	}

	// Two days on the mail service has forgotten the key: a new one.
	r.must(r.s.WrittenFails(itCtx, got[0].ID, WrittenUnsure, false))

	if n, err := r.s.SendWrittenAgain(itCtx, id, got[0].ID, r.at.Add(48*time.Hour)); err != nil || n != 1 {
		t.Fatalf("sent again: %d %v", n, err)
	}

	if mails, err = r.s.WrittenMails(itCtx, id); err != nil || mails[1].Round != 2 || !mails[1].Unsure.IsZero() || mails[1].Tries != 0 {
		t.Fatalf("a new round = %+v, %v", mails, err)
	}

	w, ok, err := r.s.WrittenByID(itCtx, id)
	if err != nil || !ok || w.People != 4 || w.Sent != 1 || w.Wait != 3 || w.Failed != 0 || w.To != "a@example.com" {
		t.Fatalf("the text = %+v, %v %v", w, ok, err)
	}
}

// An answer is sent once: the message is answered and closed when its email
// went out, not before, and neither two answers at once nor one after another
// are taken.
func TestAnswerOnRealMySQL(t *testing.T) {
	r := newWrittenRig(t)

	for _, i := range []Issue{{Text: "Hello", Email: "ada@example.com"}, {Text: "No address"}, {Text: "Second", Email: "bob@example.com"}} {
		i.At, i.About, i.Direct = r.at, "question", true
		r.must(r.s.SaveIssue(itCtx, i))
	}

	add := func(form int, issue uint64) (uint64, bool, error) {
		return r.s.AddWritten(itCtx, Written{Form: r.form(form), IssueID: issue, Subject: "S", Body: "B"}, []string{"ada@example.com"}, r.at)
	}

	if _, _, err := add(1, 2); !errors.Is(err, ErrIssueGone) {
		t.Errorf("nobody to answer: %v", err)
	}

	if _, _, err := add(1, 99); !errors.Is(err, ErrIssueGone) {
		t.Errorf("no such message: %v", err)
	}

	var (
		wg   sync.WaitGroup
		took atomic.Int32
	)

	for i := range 6 {
		wg.Go(func() {
			switch _, ok, err := add(10+i, 1); {
			case ok && err == nil:
				took.Add(1)
			case !errors.Is(err, ErrAnswerWaits):
				t.Errorf("another answer: %v %v", ok, err)
			}
		})
	}

	wg.Wait()

	if took.Load() != 1 {
		t.Fatalf("%d answers were taken", took.Load())
	}

	due := r.due(r.at)
	if len(due) != 1 || due[0].IssueID != 1 || due[0].ListID != 0 {
		t.Fatalf("due = %+v", due)
	}

	if got, err := r.s.AnswersTo(itCtx, []uint64{1, 2, 3}); err != nil || len(got) != 1 || got[1].State != WrittenWaiting || got[1].Message != due[0].Message {
		t.Fatalf("answers = %+v, %v", got, err)
	}

	if r.count(`SELECT COUNT(*) FROM issue_reports WHERE answered_at IS NOT NULL`) != 0 {
		t.Fatal("answered before it went out")
	}

	if ok, err := r.s.TakeWritten(itCtx, due[0].ID, r.at); err != nil || !ok {
		t.Fatal(ok, err)
	}

	sent := r.at.Add(time.Second)

	if first, err := r.s.WrittenWent(itCtx, due[0].ID, sent); err != nil || !first {
		t.Fatalf("went: %v %v", first, err)
	}

	if first, err := r.s.WrittenWent(itCtx, due[0].ID, sent.Add(time.Hour)); err != nil || first {
		t.Fatalf("went twice: %v %v", first, err)
	}

	if r.count(`SELECT COUNT(*) FROM issue_reports WHERE id = 1 AND answered_at = ? AND closed_at = ?`, T(sent), T(sent)) != 1 {
		t.Error("the message is not answered and closed")
	}

	if _, _, err := add(30, 1); !errors.Is(err, ErrIssueAnswered) {
		t.Errorf("answered twice: %v", err)
	}

	// The same form finds what it sent, also now.
	form := ""
	r.must(r.db.QueryRowContext(itCtx, `SELECT form FROM written_messages`).Scan(&form))

	if id, ok, err := r.s.AddWritten(itCtx, Written{Form: form, IssueID: 1, Subject: "S", Body: "B"}, []string{"ada@example.com"}, r.at); err != nil || ok || id != due[0].Message {
		t.Errorf("the same form: %d %v %v", id, ok, err)
	}

	// An answer that failed does not go again once somebody else answered.
	failed, _, err := add(40, 3)
	r.must(err)
	r.must(r.s.WrittenFails(itCtx, r.due(sent)[0].ID, WrittenRefused, false))

	if _, err := r.s.AnswerIssues(itCtx, IssueFilter{IDs: []uint64{3}}, sent); err != nil {
		t.Fatal(err)
	}

	if w, err := r.s.OperatorWork(itCtx, sent); err != nil || w.WrittenFailed != 0 {
		t.Errorf("an answer that is not needed any more is news: %d %v", w.WrittenFailed, err)
	}

	if n, err := r.s.SendWrittenAgain(itCtx, failed, 0, sent); err != nil || n != 0 {
		t.Errorf("sent again after an answer: %d %v", n, err)
	}

	// Removing a message removes our answer.
	if _, err := r.s.RemoveIssues(itCtx, []uint64{1}); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := r.s.WrittenByID(itCtx, due[0].Message); ok || err != nil || r.count(`SELECT COUNT(*) FROM written_mails WHERE message_id = ?`, due[0].Message) != 0 {
		t.Errorf("the answer is still there: %v %v", ok, err)
	}
}

// Who can be written to: those with no email from the list first, never
// somebody with Pro for free about buying it, and what was written by hand
// leaves the notice that is owed as it is.
func TestWaitlistPeopleOnRealMySQL(t *testing.T) {
	r := newWrittenRig(t)
	ids := r.joins("plan_pro", "old@example.com", "told@example.com", "free@example.com", "new@example.com", "failed@example.com")
	r.joins("api", "new@example.com")
	r.must(r.s.MarkWaitlistNotified(itCtx, ids[1], r.at))

	if _, ok, err := r.s.GiveFreePro(itCtx, "free@example.com", "", "", r.at.AddDate(0, 1, 0), r.at, 5); err != nil || !ok {
		t.Fatal(ok, err)
	}

	names := func(untold bool) (out []string) {
		t.Helper()

		rows, err := r.s.WaitlistPeople(itCtx, "plan_pro", untold, 10)
		r.must(err)

		for _, p := range rows {
			out = append(out, p.Email)
		}

		return out
	}

	same := func(what string, got []string, want ...string) {
		t.Helper()

		if len(got) != len(want) {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}

		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s = %v, want %v", what, got, want)
			}
		}
	}

	same("untold", names(true), "old@example.com", "new@example.com", "failed@example.com")
	same("told", names(false), "told@example.com")

	r.write(1, "plan_pro", 0, "old@example.com", "failed@example.com")

	for _, m := range r.due(r.at) {
		if m.Email == "failed@example.com" {
			r.must(r.s.WrittenFails(itCtx, m.ID, WrittenRefused, false))
		}
	}

	r.went(r.at)

	same("untold after an email", names(true), "new@example.com")
	same("told after an email", names(false), "failed@example.com", "told@example.com", "old@example.com")

	if n, err := r.s.WaitlistUntold(itCtx); err != nil || n["plan_pro"] != 2 || n["api"] != 1 {
		t.Errorf("untold = %v, %v", n, err)
	}

	picked, err := r.s.WaitlistPicked(itCtx, "plan_pro", append(ids, 999))
	if err != nil || len(picked) != 4 {
		t.Errorf("picked = %+v, %v", picked, err)
	}

	to, err := r.s.WrittenToList(itCtx, "plan_pro")
	if err != nil || len(to) != 2 || to["old@example.com"].State != WrittenSent || !to["old@example.com"].At.Equal(r.at) || to["failed@example.com"].State != WrittenFailed {
		t.Errorf("written to = %+v, %v", to, err)
	}

	// The notice is still owed to everybody it was owed to.
	pending, err := r.s.WaitlistPending(itCtx, []string{"plan_pro"}, 0, 10)
	if err != nil || len(pending) != 3 {
		t.Errorf("owed the notice: %+v, %v", pending, err)
	}
}

// Leaving takes the address off every list with what was written to it from
// there; a text that others had stays with them.
func TestN9LeavingAndForgettingOnRealMySQL(t *testing.T) {
	r := newWrittenRig(t)
	r.joins("plan_pro", "ada@example.com", "bob@example.com")
	r.joins("api", "ada@example.com")
	r.must(r.s.SaveIssue(itCtx, Issue{At: r.at, About: "question", Text: "Hi", Email: "ada@example.com", Direct: true}))

	both := r.write(1, "plan_pro", 0, "ada@example.com", "bob@example.com")
	alone := r.write(2, "api", 0, "ada@example.com")
	answer := r.write(3, "", 1, "ada@example.com")
	r.went(r.at)

	if n, err := r.s.WeeklyEmailsSince(itCtx, r.at); err != nil || n != 3 {
		t.Errorf("of the share for bulk %d are counted, %v", n, err)
	}

	if n, err := r.s.AlertEmailsSince(itCtx, r.at); err != nil || n != 4 {
		t.Errorf("%d emails are counted, %v", n, err)
	}

	if n, err := r.s.ListEmailsSince(itCtx, r.at); err != nil || n != 3 {
		t.Errorf("to a list %d are counted, %v", n, err)
	}

	there := func(id uint64) int { return r.count(`SELECT COUNT(*) FROM written_messages WHERE id = ?`, id) }

	if was, err := r.s.LeaveWaitlist(itCtx, "ada@example.com"); err != nil || !was {
		t.Fatalf("left: %v %v", was, err)
	}

	if was, err := r.s.LeaveWaitlist(itCtx, "ada@example.com"); err != nil || was {
		t.Fatalf("left twice: %v %v", was, err)
	}

	if r.count(`SELECT COUNT(*) FROM waitlist`) != 1 || there(both) != 1 || there(alone) != 0 || there(answer) != 1 ||
		r.count(`SELECT COUNT(*) FROM written_mails WHERE message_id = ?`, both) != 1 {
		t.Error("leaving deletes too much or too little")
	}

	// An account that goes takes the rest with it.
	user, _ := itTeam(t, r.s, "ada@example.com", "free")
	r.joins("plan_pro", "ada@example.com")
	last := r.write(4, "plan_pro", 0, "ada@example.com", "bob@example.com")
	own := r.write(5, "plan_pro", 0, "ada@example.com")

	if _, gone, err := r.s.DeleteAccount(itCtx, user, func(Holdings) error { return nil }); err != nil || !gone {
		t.Fatalf("deleted: %v %v", gone, err)
	}

	if r.count(`SELECT COUNT(*) FROM written_mails WHERE email = 'ada@example.com'`) != 0 || there(answer) != 0 || there(own) != 0 || there(last) != 1 {
		t.Error("what was written to a deleted account is still there")
	}

	// A year on, all of it goes.
	if n, err := r.s.PruneWritten(itCtx, r.at); err != nil || n != 0 {
		t.Errorf("pruned too early: %d %v", n, err)
	}

	if n, err := r.s.PruneWritten(itCtx, r.at.Add(time.Second)); err != nil || n != 2 || r.count(`SELECT COUNT(*) FROM written_mails`) != 0 {
		t.Errorf("pruned %d %v", n, err)
	}
}

func TestWrittenListOnRealMySQL(t *testing.T) {
	r := newWrittenRig(t)

	for i := range 5 {
		r.write(i+1, "plan_pro", 0, "p"+strconv.Itoa(i)+"@example.com")
	}

	list, more, err := r.s.WrittenList(itCtx, 0, 3)
	if err != nil || !more || len(list) != 3 || list[0].To != "p4@example.com" || list[0].Wait != 1 {
		t.Fatalf("newest = %+v, %v %v", list, more, err)
	}

	list, more, err = r.s.WrittenList(itCtx, list[2].ID, 3)
	if err != nil || more || len(list) != 2 || list[1].To != "p0@example.com" {
		t.Fatalf("older = %+v, %v %v", list, more, err)
	}

	// Nobody is on the list, so nobody has a link to leave it with.
	if due := r.due(r.at); len(due) != 5 || due[0].ListID != 0 {
		t.Fatalf("due = %+v", due)
	}

	if w, err := r.s.OperatorWork(itCtx, r.at); err != nil || w.WrittenFailed != 0 {
		t.Errorf("failed = %d, %v", w.WrittenFailed, err)
	}

	for i, why := range []string{WrittenRefused, WrittenTired, WrittenUnsure, WrittenLeft, WrittenFree} {
		r.must(r.s.WrittenFails(itCtx, r.due(r.at)[0].ID, why, false))

		if w, err := r.s.OperatorWork(itCtx, r.at); err != nil || w.WrittenFailed != min(i+1, 3) {
			t.Errorf("%s: failed = %d, %v", why, w.WrittenFailed, err)
		}
	}

	if w, err := r.s.OperatorWork(itCtx, r.at.Add(writtenNews+time.Second)); err != nil || w.WrittenFailed != 0 {
		t.Errorf("two weeks on, failed = %d, %v", w.WrittenFailed, err)
	}
}

// Any number of people can leave at the same time, while the text they had is
// still going out: nobody is turned away and nothing of theirs is left.
func TestN9LeavingAllAtOnceOnRealMySQL(t *testing.T) {
	r := newWrittenRig(t)

	var emails []string
	for i := range 40 {
		emails = append(emails, "p"+strconv.Itoa(i)+"@example.com")
	}

	r.joins("plan_pro", emails...)
	r.write(1, "plan_pro", 0, emails...)
	r.write(2, "plan_pro", 0, emails...)

	var (
		wg   sync.WaitGroup
		gate = make(chan struct{}, 8)
	)

	wg.Go(func() {
		for _, m := range r.due(r.at) {
			if ok, err := r.s.TakeWritten(itCtx, m.ID, r.at); err != nil {
				t.Errorf("taken: %v", err)
			} else if ok {
				if _, err := r.s.WrittenWent(itCtx, m.ID, r.at); err != nil {
					t.Errorf("went: %v", err)
				}
			}
		}
	})

	for _, e := range emails {
		wg.Go(func() {
			gate <- struct{}{}
			defer func() { <-gate }()

			if was, err := r.s.LeaveWaitlist(itCtx, e); err != nil || !was {
				t.Errorf("%s: %v %v", e, was, err)
			}
		})
	}

	wg.Wait()

	if a, b, c := r.count(`SELECT COUNT(*) FROM waitlist`), r.count(`SELECT COUNT(*) FROM written_mails`), r.count(`SELECT COUNT(*) FROM written_messages`); a+b+c != 0 {
		t.Errorf("left: %d on the list, %d emails, %d texts", a, b, c)
	}
}

func TestHaltWrittenOnRealMySQL(t *testing.T) {
	r := newWrittenRig(t)
	r.joins("plan_pro", "a@example.com", "b@example.com", "c@example.com")
	id := r.write(1, "plan_pro", 0, "a@example.com", "b@example.com", "c@example.com")

	due := r.due(r.at)
	for _, m := range due[:2] {
		if ok, err := r.s.TakeWritten(itCtx, m.ID, r.at); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}

	r.must(r.s.WrittenWaits(itCtx, due[1].ID, 1, r.at, true))

	if n, err := r.s.HaltWritten(itCtx, id); err != nil || n != 2 {
		t.Fatalf("stopped %d, %v", n, err)
	}

	mails, err := r.s.WrittenMails(itCtx, id)
	if err != nil || mails[0].State != WrittenSending || mails[1].Why != WrittenUnsure || mails[2].Why != WrittenHalted {
		t.Fatalf("= %+v, %v", mails, err)
	}

	// Not with the others, only by name.
	if n, err := r.s.SendWrittenAgain(itCtx, id, 0, r.at); err != nil || n != 0 {
		t.Errorf("sent again: %d %v", n, err)
	}

	if n, err := r.s.SendWrittenAgain(itCtx, id, mails[2].ID, r.at); err != nil || n != 1 {
		t.Errorf("sent again: %d %v", n, err)
	}
}

// Who joined under words that promised one email keeps that promise: they are
// left out of every read /admin/write makes and no email to them is taken,
// until they join again under words that allow news.
func TestN9WhoWasPromisedOneEmailOnRealMySQL(t *testing.T) {
	r := newWrittenRig(t)

	// As the version before wrote a row: it knows no news_ok.
	_, err := r.db.ExecContext(itCtx, `INSERT INTO waitlist (email, feature, source, service, created_at) VALUES ('old@example.com', 'alerts', '/', '', ?)
		ON DUPLICATE KEY UPDATE asks = asks + 1`, T(r.at))
	r.must(err)

	join := func(email, service string, news bool) {
		t.Helper()
		r.must(r.s.InsertWaitlist(itCtx, email, "alerts", "/", service, news, r.at))
	}

	join("same@example.com", "", false)
	join("other@example.com", "", false)
	join("new@example.com", "", true)

	ids := func() (ids []uint64) {
		rows, _, err := r.s.WaitlistList(itCtx, "alerts", 0, 50)
		r.must(err)

		for _, row := range rows {
			ids = append(ids, row.ID)
		}

		return ids
	}

	offered := func() string {
		t.Helper()

		var out []string

		rows, err := r.s.WaitlistPeople(itCtx, "alerts", true, 10)
		r.must(err)

		picked, err := r.s.WaitlistPicked(itCtx, "alerts", ids())
		r.must(err)

		if len(picked) != len(rows) {
			t.Fatalf("%d picked, %d listed", len(picked), len(rows))
		}

		for _, p := range rows {
			if !p.News {
				t.Errorf("%s is listed and not marked", p.Email)
			}

			out = append(out, p.Email)
		}

		return strings.Join(out, " ")
	}

	left := func() int {
		t.Helper()

		n, err := r.s.WaitlistPromised(itCtx)
		r.must(err)

		return n["alerts"]
	}

	if got := offered(); got != "new@example.com" || left() != 3 {
		t.Fatalf("offered %q, %d left out", got, left())
	}

	// Neither a join under the old words nor what else writes the list turns
	// the mark.
	join("old@example.com", "", false)
	join("new@example.com", "", false)
	join("new@example.com", "openai", false)
	r.must(r.s.SettleWaitlist(itCtx, "other@example.com", "alerts", r.at))

	if got := offered(); got != "new@example.com" || left() != 3 {
		t.Fatalf("offered %q, %d left out", got, left())
	}

	// The same form again, and one for another service: each is a yes of the
	// person.
	join("same@example.com", "", true)
	join("old@example.com", "openai", true)

	if got := offered(); got != "old@example.com same@example.com new@example.com" || left() != 1 {
		t.Fatalf("offered %q, %d left out", got, left())
	}

	// An email that waits for somebody who was promised one is not taken.
	r.write(1, "alerts", 0, "new@example.com", "other@example.com")

	for _, m := range r.due(r.at) {
		ok, err := r.s.TakeWritten(itCtx, m.ID, r.at)
		r.must(err)

		if want := m.Email == "new@example.com"; ok != want || m.News != want {
			t.Errorf("%s: taken %v, news %v", m.Email, ok, m.News)
		}
	}

	// The notice that the feature is ready is owed to all of them as before.
	if rows, err := r.s.WaitlistPending(itCtx, []string{"alerts"}, 0, 10); err != nil || len(rows) != 3 {
		t.Errorf("owed the notice: %+v, %v", rows, err)
	}
}
