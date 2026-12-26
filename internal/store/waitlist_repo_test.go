package store

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

var waitlistRowCols = []string{"id", "email", "feature", "source", "service", "asks", "created_at", "claimed_at", "notified_at", "news"}

const waitlistSelect = `SELECT id, email, feature, source, service, asks, created_at, claimed_at, notified_at, ` +
	`EXISTS (SELECT 1 FROM waitlist n WHERE n.email = w.email AND n.feature = w.feature AND n.news_ok = 1) FROM waitlist w`

const waitlistInsert = `INSERT INTO waitlist (email, feature, source, service, news_ok, created_at) VALUES (?, ?, ?, ?, ?, ?) ` +
	`ON DUPLICATE KEY UPDATE asks = asks + 1, news_ok = GREATEST(news_ok, VALUES(news_ok))`

// A join stores the address, the feature, the page, the service asked about
// and the time, and nothing about the visitor. A repeat is the same
// statement: INSERT IGNORE, so the first row stays as it is.
func TestInsertWaitlistStoresSixValues(t *testing.T) {
	s, m := mock(t)

	m.ExpectExec(exact(waitlistInsert)).
		WithArgs("ada@example.com", "alerts", "/status/{id}", "openai", true, atSQL).WillReturnResult(sqlmock.NewResult(1, 1))

	if err := s.InsertWaitlist(context.Background(), "ada@example.com", "alerts", "/status/{id}", "openai", true, at); err != nil {
		t.Fatal(err)
	}

	// No service: the column holds "".
	m.ExpectExec(exact(waitlistInsert)).
		WithArgs("bob@example.com", "signin", "/signin", "", false, atSQL).WillReturnResult(sqlmock.NewResult(2, 1))

	if err := s.InsertWaitlist(context.Background(), "bob@example.com", "signin", "/signin", "", false, at); err != nil {
		t.Fatal(err)
	}

	// A duplicate changes no row and is not an error.
	m.ExpectExec(`INSERT INTO waitlist`).WillReturnResult(sqlmock.NewResult(0, 0))

	if err := s.InsertWaitlist(context.Background(), "ada@example.com", "signin", "/signin", "", true, at); err != nil {
		t.Fatalf("a repeat was an error: %v", err)
	}

	m.ExpectExec(`INSERT INTO waitlist`).WillReturnError(errors.New("database is down"))

	if err := s.InsertWaitlist(context.Background(), "ada@example.com", "signin", "/signin", "", true, at); err == nil {
		t.Fatal("a failed insert was reported as stored")
	}
}

func TestWaitlistCounts(t *testing.T) {
	s, m := mock(t)

	m.ExpectQuery(exact(`SELECT feature, COUNT(*), COALESCE(SUM(notified_at IS NULL), 0), ` +
		`COALESCE(SUM(notified_at IS NULL AND claimed_at IS NOT NULL), 0) FROM waitlist w WHERE NOT EXISTS (SELECT 1 FROM waitlist o WHERE o.email = w.email AND o.feature = w.feature AND o.id < w.id) GROUP BY feature ORDER BY feature`)).
		WillReturnRows(sqlmock.NewRows([]string{"feature", "total", "waiting", "stuck"}).
			AddRow("plan_pro", 5, 2, 1).AddRow("signin", 3, 3, 0))

	got, err := s.WaitlistCounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	want := []WaitlistCount{{"plan_pro", 5, 2, 1}, {"signin", 3, 3, 0}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("counts = %+v, want %+v", got, want)
	}
}

// The operators' list asks for one row more than the page and cuts it off.
func TestWaitlistListPagesByID(t *testing.T) {
	ctx := context.Background()

	page := func(first uint64, n int) *sqlmock.Rows {
		rows := sqlmock.NewRows(waitlistRowCols)
		for i := 0; i < n; i++ {
			rows.AddRow(first-uint64(i), "a@example.com", "signin", "/signin", "", 1, []byte(atSQL), nil, nil, 1)
		}

		return rows
	}

	s, m := mock(t)
	m.ExpectQuery(exact(waitlistSelect + ` ORDER BY id DESC LIMIT ?`)).WithArgs(51).WillReturnRows(page(100, 51))

	rows, more, err := s.WaitlistList(ctx, "", 0, 50)
	if err != nil || len(rows) != 50 || !more || rows[0].ID != 100 || rows[49].ID != 51 {
		t.Fatalf("first page: %d rows, more=%v, err=%v", len(rows), more, err)
	}

	if !rows[0].CreatedAt.Equal(at) || !rows[0].NotifiedAt.IsZero() || !rows[0].ClaimedAt.IsZero() {
		t.Fatalf("row times: %+v", rows[0])
	}

	// The filter and the cursor are both in the statement.
	m.ExpectQuery(exact(waitlistSelect+` WHERE feature = ? AND id < ? ORDER BY id DESC LIMIT ?`)).
		WithArgs("signin", uint64(51), 51).WillReturnRows(page(50, 3))

	rows, more, err = s.WaitlistList(ctx, "signin", 51, 50)
	if err != nil || len(rows) != 3 || more {
		t.Fatalf("last page: %d rows, more=%v, err=%v", len(rows), more, err)
	}

	m.ExpectQuery(`FROM waitlist`).WillReturnError(errors.New("database is down"))

	if _, _, err := s.WaitlistList(ctx, "", 0, 50); err == nil {
		t.Fatal("a failed read was reported as an empty list")
	}
}

func TestWaitlistPendingSkipsNotifiedAndClaimed(t *testing.T) {
	s, m := mock(t)

	m.ExpectQuery(exact(waitlistSelect+` WHERE id > ? AND notified_at IS NULL AND claimed_at IS NULL AND feature IN (?, ?) `+
		`AND NOT EXISTS (SELECT 1 FROM waitlist o WHERE o.email = w.email AND o.feature = w.feature AND o.id < w.id) `+
		`AND NOT (feature = 'plan_pro' AND EXISTS (SELECT 1 FROM free_pro f WHERE f.open_email = w.email)) ORDER BY id LIMIT ?`)).
		WithArgs(uint64(3), "signin", "alerts", 20).
		WillReturnRows(sqlmock.NewRows(waitlistRowCols).AddRow(4, "a@example.com", "alerts", "/status/{id}", "openai", 3, []byte(atSQL), nil, nil, 1))

	rows, err := s.WaitlistPending(context.Background(), []string{"signin", "alerts"}, 3, 20)
	if err != nil || len(rows) != 1 || rows[0].ID != 4 || rows[0].Source != "/status/{id}" || rows[0].Service != "openai" {
		t.Fatalf("pending = %+v, %v", rows, err)
	}

	// No feature is live: no statement at all.
	if rows, err := s.WaitlistPending(context.Background(), nil, 0, 20); err != nil || rows != nil {
		t.Fatalf("pending with no feature = %+v, %v", rows, err)
	}
}

// The claim is one UPDATE that needs both columns to be NULL: the loser of a
// race changes no row.
func TestWaitlistClaimReleaseNotify(t *testing.T) {
	ctx := context.Background()
	s, m := mock(t)

	claim := exact(`UPDATE waitlist SET claimed_at = ? WHERE id = ? AND claimed_at IS NULL AND notified_at IS NULL`)

	m.ExpectExec(claim).WithArgs(atSQL, uint64(7)).WillReturnResult(sqlmock.NewResult(0, 1))

	if won, err := s.ClaimWaitlist(ctx, 7, at); err != nil || !won {
		t.Fatalf("first claim: %v, %v", won, err)
	}

	m.ExpectExec(claim).WithArgs(atSQL, uint64(7)).WillReturnResult(sqlmock.NewResult(0, 0))

	if won, err := s.ClaimWaitlist(ctx, 7, at); err != nil || won {
		t.Fatalf("second claim: %v, %v", won, err)
	}

	// A release can never undo a notice.
	m.ExpectExec(exact(`UPDATE waitlist SET claimed_at = NULL WHERE id = ? AND notified_at IS NULL`)).
		WithArgs(uint64(7)).WillReturnResult(sqlmock.NewResult(0, 1))

	if err := s.ReleaseWaitlist(ctx, 7); err != nil {
		t.Fatal(err)
	}

	m.ExpectExec(exact(`UPDATE waitlist w JOIN (SELECT email, feature FROM waitlist WHERE id = ?) k `+
		`ON w.email = k.email AND w.feature = k.feature SET w.notified_at = ? WHERE w.notified_at IS NULL`)).
		WithArgs(uint64(7), atSQL).WillReturnResult(sqlmock.NewResult(0, 1))

	if err := s.MarkWaitlistNotified(ctx, 7, at); err != nil {
		t.Fatal(err)
	}
}

// The weekly email: who is still owed this week's, and the claim.
func TestDigestStatements(t *testing.T) {
	ctx := context.Background()
	s, m := mock(t)

	m.ExpectQuery(exact(`SELECT n.id, n.email FROM newsletter_subscribers n `+
		`LEFT JOIN digest_sends d ON d.subscriber_id = n.id AND d.week = ? `+
		`WHERE n.id > ? AND n.confirmed_at IS NOT NULL AND n.unsubscribed_at IS NULL AND d.subscriber_id IS NULL `+
		`ORDER BY n.id LIMIT ?`)).WithArgs("2026-W41", uint64(2), 50).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email"}).AddRow(3, "ada@example.com"))

	rs, err := s.DigestRecipients(ctx, "2026-W41", 2, 50)
	if err != nil || len(rs) != 1 || rs[0] != (DigestRecipient{3, "ada@example.com"}) {
		t.Fatalf("recipients = %+v, %v", rs, err)
	}

	claim := exact(`INSERT IGNORE INTO digest_sends (subscriber_id, week, claimed_at) SELECT id, ?, ? FROM newsletter_subscribers ` +
		`WHERE id = ? AND confirmed_at IS NOT NULL AND unsubscribed_at IS NULL`)

	m.ExpectExec(claim).WithArgs("2026-W41", atSQL, uint64(3)).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec(claim).WithArgs("2026-W41", atSQL, uint64(3)).WillReturnResult(sqlmock.NewResult(0, 0))

	first, _ := s.ClaimDigest(ctx, 3, "2026-W41", at)
	second, _ := s.ClaimDigest(ctx, 3, "2026-W41", at)

	if !first || second {
		t.Fatalf("claims = %v, %v; want the first only", first, second)
	}

	// A release removes only a claim that was never sent.
	m.ExpectExec(exact(`DELETE FROM digest_sends WHERE subscriber_id = ? AND week = ? AND sent_at IS NULL`)).
		WithArgs(uint64(3), "2026-W41").WillReturnResult(sqlmock.NewResult(0, 1))

	if err := s.ReleaseDigest(ctx, 3, "2026-W41"); err != nil {
		t.Fatal(err)
	}

	m.ExpectExec(exact(`UPDATE digest_sends SET sent_at = ? WHERE subscriber_id = ? AND week = ? AND sent_at IS NULL`)).
		WithArgs(atSQL, uint64(3), "2026-W41").WillReturnResult(sqlmock.NewResult(0, 1))

	if err := s.MarkDigestSent(ctx, 3, "2026-W41", at); err != nil {
		t.Fatal(err)
	}

	m.ExpectQuery(exact(`SELECT COUNT(*) FROM newsletter_subscribers WHERE confirmed_at IS NOT NULL AND unsubscribed_at IS NULL`)).
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(12))
	m.ExpectQuery(exact(`SELECT COUNT(*), COUNT(sent_at) FROM digest_sends WHERE week = ?`)).WithArgs("2026-W41").
		WillReturnRows(sqlmock.NewRows([]string{"c", "s"}).AddRow(9, 8))
	m.ExpectQuery(exact(`SELECT MAX(sent_at) FROM digest_sends`)).
		WillReturnRows(sqlmock.NewRows([]string{"m"}).AddRow([]byte(atSQL)))
	m.ExpectQuery(exact(`SELECT failed, note FROM digest_weeks WHERE week = ?`)).WithArgs("2026-W41").
		WillReturnRows(sqlmock.NewRows([]string{"f", "n"}).AddRow(2, "why"))

	p, err := s.DigestStatus(ctx, "2026-W41")
	if err != nil || p.Recipients != 12 || p.Claimed != 9 || p.Sent != 8 || p.Failed != 2 || p.Note != "why" || !p.LastSent.Equal(at) {
		t.Fatalf("status = %+v, %v", p, err)
	}

	// Nothing was ever sent: MAX is NULL and the time stays zero.
	m.ExpectQuery(`FROM newsletter_subscribers`).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(0))
	m.ExpectQuery(`FROM digest_sends WHERE week`).WillReturnRows(sqlmock.NewRows([]string{"c", "s"}).AddRow(0, 0))
	m.ExpectQuery(`SELECT MAX`).WillReturnRows(sqlmock.NewRows([]string{"m"}).AddRow(nil))
	m.ExpectQuery(`FROM digest_weeks`).WillReturnRows(sqlmock.NewRows([]string{"f", "n"}))

	if p, err := s.DigestStatus(ctx, "2026-W41"); err != nil || !p.LastSent.IsZero() {
		t.Fatalf("empty status = %+v, %v", p, err)
	}
}
