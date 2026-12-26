package store

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func issueMock(t *testing.T) (*Store, sqlmock.Sqlmock) {
	t.Helper()

	db, m, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := m.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}

		_ = db.Close()
	})

	return New(db), m
}

func TestIssuesAreFilteredCountedAndPaged(t *testing.T) {
	st, m := issueMock(t)
	where := ` WHERE closed_at IS NULL AND about = ? AND (name LIKE ? OR link LIKE ? OR page LIKE ? OR body LIKE ? OR email LIKE ?) AND id <= ?`
	like := `%50\% \_off%`

	m.ExpectQuery(`SELECT COUNT(*), COALESCE(MAX(id), 0) FROM issue_reports`+where).
		WithArgs("billing", like, like, like, like, like, 9).
		WillReturnRows(sqlmock.NewRows([]string{"n", "id"}).AddRow(26, 8))
	m.ExpectQuery(`SELECT `+issueColumns+` FROM issue_reports`+where+` ORDER BY id DESC LIMIT ? OFFSET ?`).
		WithArgs("billing", like, like, like, like, like, 9, 25, 25).
		WillReturnRows(sqlmock.NewRows([]string{"id", "at", "about", "name", "link", "page", "body", "email", "known", "direct", "closed", "answered"}).
			AddRow(3, at, "billing", "", "", "", "50% _off", "a@b.example", true, true, nil, nil))

	rows, n, err := st.Issues(context.Background(), IssueFilter{State: "open", About: "billing", Query: "50% _off", Upto: 9}, 25, 25)
	if err != nil || n != (IssueCount{26, 8}) || len(rows) != 1 {
		t.Fatalf("%v %+v %v", rows, n, err)
	}

	if r := rows[0]; r.ID != 3 || !r.At.Equal(at) || !r.Known || !r.Direct || !r.Closed.IsZero() || r.Text != "50% _off" {
		t.Errorf("read back as %+v", r)
	}
}

func TestSwitchingReportsTouchesOnlyTheOtherSide(t *testing.T) {
	ctx := context.Background()
	st, m := issueMock(t)

	m.ExpectExec(`UPDATE issue_reports SET closed_at = ? WHERE closed_at IS NULL AND id IN (?,?)`).WithArgs(atSQL, 4, 5).WillReturnResult(sqlmock.NewResult(0, 2))
	m.ExpectExec(`UPDATE issue_reports SET closed_at = NULL, answered_at = NULL WHERE closed_at IS NOT NULL AND id IN (?)`).WithArgs(4).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec(`UPDATE issue_reports SET closed_at = ? WHERE closed_at IS NULL AND about = ? AND id <= ?`).WithArgs(atSQL, "other", 500).WillReturnResult(sqlmock.NewResult(0, 400))
	m.ExpectExec(`UPDATE issue_reports SET closed_at = NULL, answered_at = NULL WHERE closed_at IS NOT NULL AND id <= ?`).WithArgs(500).WillReturnResult(sqlmock.NewResult(0, 7))

	for i, got := range []func() (int, error){
		func() (int, error) { return st.SwitchIssues(ctx, []uint64{4, 5}, true, at) },
		func() (int, error) { return st.SwitchIssues(ctx, []uint64{4}, false, at) },
		func() (int, error) { return st.SwitchMatching(ctx, IssueFilter{About: "other", Upto: 500}, true, at) },
		func() (int, error) { return st.SwitchMatching(ctx, IssueFilter{State: "closed", Upto: 500}, false, at) },
		// Nothing to do, so nothing is asked of the database.
		func() (int, error) { return st.SwitchIssues(ctx, nil, true, at) },
		func() (int, error) { return st.SwitchMatching(ctx, IssueFilter{State: "closed", Upto: 9}, true, at) },
	} {
		n, err := got()
		if want := []int{2, 1, 400, 7, 0, 0}[i]; err != nil || n != want {
			t.Errorf("call %d: %d %v, want %d", i, n, err, want)
		}
	}
}

func TestAnsweredReportsAndTheirMail(t *testing.T) {
	ctx := context.Background()
	st, m := issueMock(t)

	m.ExpectExec(`UPDATE issue_reports SET answered_at = ?, closed_at = COALESCE(closed_at, ?) WHERE id IN (?,?) AND answered_at IS NULL`).
		WithArgs(atSQL, atSQL, 4, 5).WillReturnResult(sqlmock.NewResult(0, 2))
	m.ExpectExec(`UPDATE issue_reports SET closed_at = ? WHERE `+waitingIssue+` AND id <= ?`).WithArgs(atSQL, 9).WillReturnResult(sqlmock.NewResult(0, 3))
	m.ExpectExec(`UPDATE issue_reports SET mailed_at = ? WHERE mailed_at IS NULL AND id IN (?)`).WithArgs(atSQL, 4).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec(`UPDATE issue_reports SET mailed_at = NULL WHERE mailed_at = ? AND id IN (?)`).WithArgs(atSQL, 4).WillReturnResult(sqlmock.NewResult(0, 1))

	// "All" is every open one: what was closed long ago was not answered now.
	m.ExpectExec(`UPDATE issue_reports SET answered_at = ?, closed_at = COALESCE(closed_at, ?) WHERE closed_at IS NULL AND id <= ? AND answered_at IS NULL`).
		WithArgs(atSQL, atSQL, 9).WillReturnResult(sqlmock.NewResult(0, 6))

	for i, got := range []func() (int, error){
		func() (int, error) { return st.AnswerIssues(ctx, IssueFilter{IDs: []uint64{4, 5}}, at) },
		func() (int, error) { return st.SwitchMatching(ctx, IssueFilter{State: "waiting", Upto: 9}, true, at) },
		func() (int, error) { return st.TakeIssueMail(ctx, []uint64{4}, at) },
		func() (int, error) { return 0, st.ReleaseIssueMail(ctx, []uint64{4}, at) },
		func() (int, error) { return st.AnswerIssues(ctx, IssueFilter{Upto: 9}, at) },
		// Nothing named: nothing is asked of the database.
		func() (int, error) { return st.AnswerIssues(ctx, IssueFilter{State: "closed", Upto: 9}, at) },
		func() (int, error) { return st.TakeIssueMail(ctx, nil, at) },
		func() (int, error) { return 0, st.ReleaseIssueMail(ctx, nil, at) },
		func() (int, error) { return st.SwitchMatching(ctx, IssueFilter{State: "waiting", Upto: 9}, false, at) },
	} {
		n, err := got()
		if want := []int{2, 3, 1, 0, 6, 0, 0, 0, 0}[i]; err != nil || n != want {
			t.Errorf("call %d: %d %v, want %d", i, n, err, want)
		}
	}
}

func TestRemovingReportsNamesThem(t *testing.T) {
	ctx := context.Background()
	st, m := issueMock(t)

	m.ExpectExec(`DELETE FROM issue_reports WHERE id IN (?,?)`).WithArgs(4, 5).WillReturnResult(sqlmock.NewResult(0, 2))

	for i, got := range []func() (int, error){
		func() (int, error) { return st.RemoveIssues(ctx, []uint64{4, 5}) },
		// Nothing picked: nothing is asked of the database.
		func() (int, error) { return st.RemoveIssues(ctx, nil) },
	} {
		n, err := got()
		if want := []int{2, 0}[i]; err != nil || n != want {
			t.Errorf("call %d: %d %v, want %d", i, n, err, want)
		}
	}
}

func TestOpenIssuesAreCounted(t *testing.T) {
	st, m := issueMock(t)

	m.ExpectQuery(`SELECT COUNT(*), COALESCE(SUM(` + waitingIssue + `), 0), COALESCE(SUM(email <> ''), 0) FROM issue_reports WHERE closed_at IS NULL`).
		WillReturnRows(sqlmock.NewRows([]string{"a", "b", "c"}).AddRow(12, "2", "3"))

	if n, err := st.OpenIssues(context.Background()); err != nil || n != (IssuesOpen{12, 2, 3}) {
		t.Errorf("%+v %v", n, err)
	}
}

func TestReportsNeedADatabase(t *testing.T) {
	ctx, st := context.Background(), &Store{}

	if err := st.SaveIssue(ctx, Issue{}); err == nil {
		t.Error("a report was taken with nowhere to keep it")
	}

	if _, _, err := st.Issues(ctx, IssueFilter{}, 1, 0); err == nil {
		t.Error("a list came from no database")
	}

	if _, err := st.OpenIssues(ctx); err == nil {
		t.Error("a count came from no database")
	}

	if _, err := st.SwitchIssues(ctx, []uint64{1}, true, at); err == nil {
		t.Error("a report was closed in no database")
	}
}
