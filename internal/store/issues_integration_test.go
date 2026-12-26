//go:build integration

package store

import (
	"strings"
	"testing"
	"time"
)

// Reports on a real MySQL: the longest text the form takes, search, paging,
// and the switch.
func TestITIssueReports(t *testing.T) {
	name := itCreate(t)
	db := itOpen(t, name, nil)
	itMigrate(t, db)

	s := New(db)
	long := strings.Repeat("प", IssueText-1) + "🙂"

	for _, i := range []Issue{
		{At: at, About: "website", Name: "Acme 🚀", Link: "https://acme.test"},
		{At: at, About: "status", Page: "/status/openai", Text: long, Email: "ann@example.com"},
		{At: at, About: "billing", Text: "100% _off\nsecond line", Email: "bob@example.com", Known: true, Direct: true},
	} {
		if err := s.SaveIssue(itCtx, i); err != nil {
			t.Fatalf("save %s: %v", i.About, err)
		}
	}

	rows, n, err := s.Issues(itCtx, IssueFilter{State: "open"}, 2, 0)
	if err != nil || n.Total != 3 || len(rows) != 2 || rows[0].About != "billing" || rows[1].Text != long || !rows[0].Known || n.Newest != rows[0].ID {
		t.Fatalf("first page: %+v %+v %v", rows, n, err)
	}

	for q, want := range map[string]int{"100% _off": 1, "0% x": 0, "acme.test": 1, "ANN@": 1, "/status/": 1, "%": 1} {
		if _, n, err := s.Issues(itCtx, IssueFilter{Query: q}, 10, 0); err != nil || n.Total != want {
			t.Errorf("search %q: %d %v, want %d", q, n.Total, err, want)
		}
	}

	if n, err := s.OpenIssues(itCtx); err != nil || n != (IssuesOpen{3, 1, 2}) {
		t.Errorf("open: %+v %v", n, err)
	}

	if n, err := s.SwitchIssues(itCtx, []uint64{rows[0].ID, 999}, true, at); err != nil || n != 1 {
		t.Errorf("closed %d %v, want 1", n, err)
	}

	if n, err := s.SwitchMatching(itCtx, IssueFilter{State: "open", Upto: rows[1].ID}, true, at); err != nil || n != 2 {
		t.Errorf("closed all: %d %v, want 2", n, err)
	}

	closed, _, err := s.Issues(itCtx, IssueFilter{State: "closed"}, 10, 0)
	if err != nil || len(closed) != 3 || !closed[0].Closed.Equal(at) {
		t.Errorf("closed: %+v %v", closed, err)
	}

	if n, err := s.SwitchMatching(itCtx, IssueFilter{State: "closed", Upto: rows[0].ID}, false, at); err != nil || n != 3 {
		t.Errorf("opened again: %d %v, want 3", n, err)
	}

	if named, n, err := s.Issues(itCtx, IssueFilter{IDs: []uint64{rows[1].ID, 999}}, 10, 0); err != nil || n.Total != 1 || named[0].ID != rows[1].ID {
		t.Errorf("by number: %+v %v", named, err)
	}

	if n, err := s.RemoveIssues(itCtx, []uint64{rows[0].ID, 999}); err != nil || n != 1 {
		t.Errorf("removed: %d %v, want 1", n, err)
	}

	if left, n, err := s.Issues(itCtx, IssueFilter{}, 10, 0); err != nil || n.Total != 2 || left[0].About != "status" {
		t.Errorf("left: %+v %v", left, err)
	}
}

// The messages for a person: which wait, which are owed an email, and how
// many emails a day has had.
func TestITMessagesForAPerson(t *testing.T) {
	name := itCreate(t)
	db := itOpen(t, name, nil)
	itMigrate(t, db)

	s := New(db)

	for _, i := range []Issue{
		{At: at, About: "custom", Text: "Forty people", Email: "ann@example.com", Direct: true},
		{At: at, About: "question", Text: "No address", Direct: true},
		{At: at, About: "status", Text: "A report", Email: "bob@example.com"},
		{At: at.Add(-240 * time.Hour), About: "custom", Text: "Long ago", Email: "eve@example.com", Direct: true},
	} {
		if err := s.SaveIssue(itCtx, i); err != nil {
			t.Fatal(err)
		}
	}

	ids := func(rows []Issue) (out []uint64) {
		for _, r := range rows {
			out = append(out, r.ID)
		}

		return out
	}

	waiting, n, err := s.Issues(itCtx, IssueFilter{State: "waiting"}, 10, 0)
	if err != nil || n.Total != 2 || waiting[0].Text != "Long ago" || !waiting[1].Direct {
		t.Fatalf("waiting: %+v %v", waiting, err)
	}

	owed, err := s.IssuesToMail(itCtx, at.Add(-time.Hour), 10)
	if err != nil || len(owed) != 2 || owed[0].Text != "Forty people" {
		t.Fatalf("owed an email: %+v %v", owed, err)
	}

	// Signed-in senders are read first, then billing and security, then older
	// messages of others.
	for _, i := range []Issue{{About: "billing"}, {About: "security"}, {About: "question", Email: "k@example.com", Known: true}} {
		i.At, i.Text, i.Direct = at, "first", true
		if err := s.SaveIssue(itCtx, i); err != nil {
			t.Fatal(err)
		}
	}

	ahead, err := s.IssuesToMail(itCtx, at.Add(-time.Hour), 3)
	if err != nil || len(ahead) != 3 || !ahead[0].Known || ahead[1].About != "billing" || ahead[2].About != "security" {
		t.Fatalf("read first: %+v %v", ahead, err)
	}

	for _, i := range ahead {
		if _, err := db.ExecContext(itCtx, `DELETE FROM issue_reports WHERE id = ?`, i.ID); err != nil {
			t.Fatal(err)
		}
	}

	before, err := s.AlertEmailsSince(itCtx, at)
	if err != nil {
		t.Fatal(err)
	}

	if n, err := s.TakeIssueMail(itCtx, ids(owed), at); err != nil || n != 2 {
		t.Errorf("claimed %d %v", n, err)
	}

	if n, err := s.TakeIssueMail(itCtx, ids(owed), at.Add(time.Second)); err != nil || n != 0 {
		t.Errorf("claimed twice: %d %v", n, err)
	}

	logged, err := s.LogIssueMail(itCtx, at)
	if err != nil {
		t.Fatal(err)
	}

	after, err := s.AlertEmailsSince(itCtx, at)
	if n, err2 := s.IssueMailsSince(itCtx, at); err != nil || err2 != nil || n != 1 || after != before+1 {
		t.Errorf("%d emails, and %d in all after %d: %v %v", n, after, before, err, err2)
	}

	if err := s.UnlogIssueMail(itCtx, logged); err != nil {
		t.Error(err)
	}

	if n, err := s.IssueMailsSince(itCtx, at); err != nil || n != 0 {
		t.Errorf("taken back, %d emails are counted: %v", n, err)
	}

	// Only who claimed a message can give it back.
	for _, when := range []time.Time{at.Add(time.Second), at} {
		if again, err := s.IssuesToMail(itCtx, at.Add(-time.Hour), 10); err != nil || len(again) != 0 {
			t.Errorf("owed while claimed: %+v %v", again, err)
		}

		if err := s.ReleaseIssueMail(itCtx, ids(owed)[:1], when); err != nil {
			t.Error(err)
		}
	}

	if again, err := s.IssuesToMail(itCtx, at.Add(-time.Hour), 10); err != nil || len(again) != 1 || again[0].ID != owed[0].ID {
		t.Errorf("owed again: %+v %v", again, err)
	}

	if n, err := s.AnswerIssues(itCtx, IssueFilter{State: "waiting", Upto: 99}, at); err != nil || n != 2 {
		t.Errorf("answered %d %v", n, err)
	}

	if rows, _, err := s.Issues(itCtx, IssueFilter{IDs: ids(owed)[:1]}, 1, 0); err != nil || !rows[0].Answered.Equal(at) || !rows[0].Closed.Equal(at) {
		t.Errorf("answered: %+v %v", rows, err)
	}

	if n, err := s.SwitchIssues(itCtx, ids(owed)[:1], false, at); err != nil || n != 1 {
		t.Errorf("opened again: %d %v", n, err)
	}

	if n, err := s.OpenIssues(itCtx); err != nil || n != (IssuesOpen{Open: 3, Waiting: 1, Addressed: 2}) {
		t.Errorf("open: %+v %v", n, err)
	}
}
