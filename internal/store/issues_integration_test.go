//go:build integration

package store

import (
	"strings"
	"testing"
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
		{At: at, About: "billing", Text: "100% _off\nsecond line", Email: "bob@example.com", Known: true},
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

	if open, private, err := s.OpenIssues(itCtx, "billing", "security"); err != nil || open != 3 || private != 1 {
		t.Errorf("open %d, private %d, %v", open, private, err)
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
