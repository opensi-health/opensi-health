//go:build integration

package store

// The waitlist and the weekly email's send record against a real MySQL 8, on
// a throwaway database of this package's helpers (opensi_it_<pid>_<n>,
// created and dropped by itStore).

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gofr.dev/pkg/gofr/migration"

	"github.com/opensi-health/opensi-health/migrations"
)

// The new migration applies on top of the four older ones and creates what
// the decisions document says: both tables, the unique pair, no column for an
// address of the visitor.
func TestWaitlistMigrationOnRealMySQL(t *testing.T) {
	_, db := itStore(t)

	cols := map[string]string{}

	rows, err := db.Query(`SELECT COLUMN_NAME, COLUMN_TYPE FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'waitlist'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			t.Fatal(err)
		}

		cols[name] = typ
	}

	want := map[string]string{
		"id": "bigint unsigned", "email": "varchar(255)", "feature": "varchar(24)", "source": "varchar(64)", "service": "varchar(64)",
		"asks": "int unsigned", "created_at": "datetime(3)", "claimed_at": "datetime(3)", "notified_at": "datetime(3)",
		"news_ok": "tinyint(1)",
	}
	if len(cols) != len(want) {
		t.Fatalf("waitlist has columns %v, want exactly %v", cols, want)
	}

	for name, typ := range want {
		if cols[name] != typ {
			t.Errorf("waitlist.%s is %q, want %q", name, cols[name], typ)
		}
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = DATABASE()
		AND TABLE_NAME = 'waitlist' AND INDEX_NAME = 'uq_waitlist_email_feature_service' AND NON_UNIQUE = 0`); n != 3 {
		t.Errorf("uq_waitlist_email_feature_service covers %d columns as a unique key, want 3", n)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE()
		AND TABLE_NAME = 'digest_sends'`); n != 4 {
		t.Errorf("digest_sends has %d columns, want 4", n)
	}

	// Applying it a second time changes nothing and fails nothing: every
	// statement is CREATE TABLE IF NOT EXISTS.
	if err := migrations.All()[20261006120002].UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatalf("the migration cannot be applied twice: %v", err)
	}
}

func TestWaitlistInsertCountsAndPagingOnRealMySQL(t *testing.T) {
	s, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)

	for i := 0; i < 120; i++ {
		feature := "signin"
		if i%3 == 0 {
			feature = "plan_pro"
		}

		if err := s.InsertWaitlist(ctx, fmt.Sprintf("p%03d@example.com", i), feature, "/pricing", "", true, now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}

	// The same pair again: no error, no second row. The same address for
	// another feature is a row of its own.
	if err := s.InsertWaitlist(ctx, "p001@example.com", "signin", "/signin", "", true, now); err != nil {
		t.Fatalf("a repeat was an error: %v", err)
	}

	if err := s.InsertWaitlist(ctx, "p001@example.com", "alerts", "/status/{id}", "openai", true, now); err != nil {
		t.Fatal(err)
	}

	// Which lists one address is on.
	on, err := s.WaitlistFeatures(ctx, "p001@example.com", []string{"signin", "alerts", "plan_pro", "api"})
	if err != nil || len(on) != 2 || !on["signin"] || !on["alerts"] {
		t.Fatalf("WaitlistFeatures: %v, %v; want signin and alerts", on, err)
	}

	if on, err := s.WaitlistFeatures(ctx, "p001@example.com", nil); err != nil || len(on) != 0 {
		t.Fatalf("WaitlistFeatures of no features: %v, %v", on, err)
	}

	// The same address asks about another service: no error, and each
	// service has a row of its own. Before 20261008120002 the second was
	// dropped, and a person who asked about Anthropic was on record for
	// OpenAI only.
	if err := s.InsertWaitlist(ctx, "p001@example.com", "alerts", "/status/{id}", "anthropic", true, now); err != nil {
		t.Fatalf("a join for a second service was an error: %v", err)
	}

	if got := itText(t, db, `SELECT GROUP_CONCAT(service ORDER BY id) FROM waitlist WHERE email = 'p001@example.com' AND feature = 'alerts'`); got != "openai,anthropic" {
		t.Fatalf("the services of the address are %q, want openai,anthropic", got)
	}

	if got := itText(t, db, `SELECT service FROM waitlist WHERE email = 'p001@example.com' AND feature = 'signin'`); got != "" {
		t.Fatalf("a row with no service holds %q", got)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM waitlist`); n != 122 {
		t.Fatalf("%d rows, want 122", n)
	}

	if got := itText(t, db, `SELECT source FROM waitlist WHERE email = 'p001@example.com' AND feature = 'signin'`); got != "/pricing" {
		t.Fatalf("the repeat changed the row: source is %q", got)
	}

	counts, err := s.WaitlistCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}

	byFeature := map[string]WaitlistCount{}
	for _, c := range counts {
		byFeature[c.Feature] = c
	}

	if c := byFeature["plan_pro"]; c.Total != 40 || c.Waiting != 40 || c.Stuck != 0 {
		t.Fatalf("plan_pro = %+v, want 40 waiting", c)
	}

	if c := byFeature["signin"]; c.Total != 80 || byFeature["alerts"].Total != 1 {
		t.Fatalf("counts = %+v", counts)
	}

	// Newest first, 50 a page, no row twice, every row once.
	seen := map[uint64]bool{}
	before, pages := uint64(0), 0

	for {
		rows, more, err := s.WaitlistList(ctx, "", before, 50)
		if err != nil {
			t.Fatal(err)
		}

		pages++

		for i, r := range rows {
			if seen[r.ID] || (i > 0 && rows[i-1].ID <= r.ID) {
				t.Fatalf("page %d: row %d out of order or repeated", pages, r.ID)
			}

			seen[r.ID] = true
		}

		if !more {
			break
		}

		before = rows[len(rows)-1].ID
	}

	if len(seen) != 122 || pages != 3 {
		t.Fatalf("%d rows over %d pages, want 122 over 3", len(seen), pages)
	}

	rows, more, err := s.WaitlistList(ctx, "plan_pro", 0, 50)
	if err != nil || len(rows) != 40 || more {
		t.Fatalf("filtered: %d rows, more=%v, err=%v", len(rows), more, err)
	}

	if !rows[0].CreatedAt.Equal(now.Add(117*time.Second)) || rows[0].Source != "/pricing" {
		t.Fatalf("newest plan_pro row = %+v", rows[0])
	}
}

// Twenty runs want the same row at once: one wins. A release makes it
// claimable again; a notice makes it final.
func TestWaitlistClaimIsWonOnceOnRealMySQL(t *testing.T) {
	s, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)

	if err := s.InsertWaitlist(ctx, "ada@example.com", "signin", "/signin", "", true, now); err != nil {
		t.Fatal(err)
	}

	pending, err := s.WaitlistPending(ctx, []string{"signin", "alerts"}, 0, 20)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}

	id := pending[0].ID

	race := func() int {
		var (
			wins  atomic.Int32
			wg    sync.WaitGroup
			start = make(chan struct{})
		)

		for i := 0; i < 20; i++ {
			wg.Add(1)

			go func() {
				defer wg.Done()
				<-start

				won, err := s.ClaimWaitlist(ctx, id, now)
				if err != nil {
					t.Error(err)
				}

				if won {
					wins.Add(1)
				}
			}()
		}

		close(start)
		wg.Wait()

		return int(wins.Load())
	}

	if n := race(); n != 1 {
		t.Fatalf("%d of 20 claimers won, want exactly 1", n)
	}

	// Claimed: not pending for anyone, and counted as stuck until it is sent.
	if pending, _ := s.WaitlistPending(ctx, []string{"signin"}, 0, 20); len(pending) != 0 {
		t.Fatalf("a claimed row is still pending: %+v", pending)
	}

	if c, _ := s.WaitlistCounts(ctx); len(c) != 1 || c[0].Waiting != 1 || c[0].Stuck != 1 {
		t.Fatalf("counts while claimed = %+v", c)
	}

	// The send failed: released, and one of the next twenty wins again.
	if err := s.ReleaseWaitlist(ctx, id); err != nil {
		t.Fatal(err)
	}

	if n := race(); n != 1 {
		t.Fatalf("after a release %d of 20 claimers won, want exactly 1", n)
	}

	if err := s.MarkWaitlistNotified(ctx, id, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Notified is final: a release changes nothing, nobody can claim it.
	if err := s.ReleaseWaitlist(ctx, id); err != nil {
		t.Fatal(err)
	}

	if n := race(); n != 0 {
		t.Fatalf("%d claimers won a row that was already notified", n)
	}

	if got := itText(t, db, `SELECT DATE_FORMAT(notified_at, '%Y-%m-%d %H:%i:%s') FROM waitlist WHERE id = ?`, id); got != "2026-10-06 09:01:00" {
		t.Fatalf("notified_at = %q", got)
	}

	if c, _ := s.WaitlistCounts(ctx); len(c) != 1 || c[0].Waiting != 0 || c[0].Total != 1 {
		t.Fatalf("counts after the notice = %+v", c)
	}
}

// The weekly claim: once per subscriber and ISO week, whoever asks.
func TestDigestClaimPerWeekOnRealMySQL(t *testing.T) {
	s, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)

	// Three subscribers: confirmed, never confirmed, unsubscribed.
	for i, e := range []string{"yes@example.com", "pending@example.com", "left@example.com"} {
		if err := s.InsertNewsletter(ctx, e, fmt.Sprintf("%064d", i), now); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := db.Exec(`UPDATE newsletter_subscribers SET confirmed_at = ? WHERE email <> 'pending@example.com'`, T(now)); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`UPDATE newsletter_subscribers SET unsubscribed_at = ? WHERE email = 'left@example.com'`, T(now)); err != nil {
		t.Fatal(err)
	}

	const week, next = "2026-W41", "2026-W42"

	rs, err := s.DigestRecipients(ctx, week, 0, 50)
	if err != nil || len(rs) != 1 || rs[0].Email != "yes@example.com" {
		t.Fatalf("recipients = %+v, %v; want the confirmed one only", rs, err)
	}

	id := rs[0].ID

	var (
		wins atomic.Int32
		wg   sync.WaitGroup
	)

	for i := 0; i < 20; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if won, err := s.ClaimDigest(ctx, id, week, now); err != nil {
				t.Error(err)
			} else if won {
				wins.Add(1)
			}
		}()
	}

	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("%d of 20 claimers won the week, want exactly 1", wins.Load())
	}

	// Claimed: nobody is owed this week any more.
	if rs, _ := s.DigestRecipients(ctx, week, 0, 50); len(rs) != 0 {
		t.Fatalf("a claimed subscriber is still a recipient: %+v", rs)
	}

	// A failed send gives the claim back.
	if err := s.ReleaseDigest(ctx, id, week); err != nil {
		t.Fatal(err)
	}

	if rs, _ := s.DigestRecipients(ctx, week, 0, 50); len(rs) != 1 {
		t.Fatal("a released claim did not make the subscriber a recipient again")
	}

	if won, _ := s.ClaimDigest(ctx, id, week, now); !won {
		t.Fatal("a released claim could not be taken again")
	}

	if err := s.MarkDigestSent(ctx, id, week, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Sent is final for the week, and the next week is a new claim.
	if err := s.ReleaseDigest(ctx, id, week); err != nil {
		t.Fatal(err)
	}

	if won, _ := s.ClaimDigest(ctx, id, week, now); won {
		t.Fatal("the same week was claimed again after it was sent")
	}

	if won, _ := s.ClaimDigest(ctx, id, next, now.Add(7*24*time.Hour)); !won {
		t.Fatal("the next week could not be claimed")
	}

	p, err := s.DigestStatus(ctx, week)
	if err != nil || p.Recipients != 1 || p.Claimed != 1 || p.Sent != 1 || !p.LastSent.Equal(now.Add(time.Minute)) {
		t.Fatalf("status = %+v, %v", p, err)
	}

	if p, _ := s.DigestStatus(ctx, next); p.Claimed != 1 || p.Sent != 0 {
		t.Fatalf("next week's status = %+v", p)
	}
}

// The switch, the form and the unsubscribe link are one row; a claim is
// refused to one who left after the list was read; a note is new once.
func TestWeeklySwitchAndNotesOnRealMySQL(t *testing.T) {
	s, _ := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	token := strings.Repeat("a", 64)

	const mail, week = "ada@example.com", "2026-W41"

	recipients := func() []DigestRecipient {
		t.Helper()

		rs, err := s.DigestRecipients(ctx, week, 0, 50)
		if err != nil {
			t.Fatal(err)
		}

		return rs
	}

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}

	// Off for an address that is not listed adds no row.
	must(s.LeaveNewsletter(ctx, mail, now))

	if _, listed, _ := s.NewsletterByEmail(ctx, mail); listed {
		t.Fatal("a no added a row")
	}

	must(s.JoinNewsletter(ctx, mail, token, now))
	must(s.JoinNewsletter(ctx, mail, token, now.Add(time.Hour)))

	rs := recipients()
	if len(rs) != 1 || rs[0].Email != mail {
		t.Fatalf("recipients after turning it on twice = %+v", rs)
	}

	// The unsubscribe link, between the reading of the list and the claim.
	if ok, err := s.UnsubscribeNewsletter(ctx, token, now); err != nil || !ok {
		t.Fatalf("unsubscribe = %v, %v", ok, err)
	}

	if won, err := s.ClaimDigest(ctx, rs[0].ID, week, now); err != nil || won {
		t.Fatalf("a claim for one who left = %v, %v; want false", won, err)
	}

	// On again keeps the row, and so the record of what was sent.
	must(s.JoinNewsletter(ctx, mail, token, now))

	if again := recipients(); len(again) != 1 || again[0].ID != rs[0].ID {
		t.Fatalf("on again = %+v, want the same row", again)
	}

	// A form that was never confirmed is confirmed by the switch.
	must(s.InsertNewsletter(ctx, "bob@example.com", strings.Repeat("b", 64), now))
	must(s.JoinNewsletter(ctx, "bob@example.com", strings.Repeat("b", 64), now))
	must(s.LeaveNewsletter(ctx, mail, now))

	if rs := recipients(); len(rs) != 1 || rs[0].Email != "bob@example.com" {
		t.Fatalf("recipients = %+v, want bob only", rs)
	}

	// The offer.
	id, err := s.CreateUser(ctx, mail, "", "", now)
	must(err)

	if asked, err := s.WeeklyAsked(ctx, id); err != nil || asked {
		t.Fatalf("a new user was asked: %v, %v", asked, err)
	}

	must(s.MarkWeeklyAsked(ctx, id, now))

	if asked, _ := s.WeeklyAsked(ctx, id); !asked {
		t.Fatal("the answer was not kept")
	}

	// Notes and failures.
	for i, c := range []struct {
		note  string
		fresh bool
	}{{"nobody", true}, {"nobody", false}, {"limit", true}, {"", true}, {"", false}, {"limit", true}} {
		if fresh, err := s.NoteDigest(ctx, week, c.note, now); err != nil || fresh != c.fresh {
			t.Fatalf("note %d %q: new %v, %v; want %v", i, c.note, fresh, err, c.fresh)
		}
	}

	must(s.CountDigestFailure(ctx, week, now))
	must(s.CountDigestFailure(ctx, week, now))
	must(s.CountDigestFailure(ctx, "2026-W42", now))

	if p, err := s.DigestStatus(ctx, week); err != nil || p.Failed != 2 || p.Note != "limit" {
		t.Fatalf("status = %+v, %v", p, err)
	}

	if p, err := s.DigestStatus(ctx, "2026-W50"); err != nil || p.Failed != 0 || p.Note != "" {
		t.Fatalf("status of a week with no record = %+v, %v", p, err)
	}
}

// A start cut off between the weekly migration's statements and the record of
// it runs the migration again, over a column and a table that are there.
func TestITTheWeeklyMigrationRunsAgain(t *testing.T) {
	_, db := itStore(t)

	if err := migrations.All()[20261223000001].UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatalf("the second run: %v", err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'users' AND COLUMN_NAME = 'weekly_asked_at'`); n != 1 {
		t.Fatalf("%d weekly_asked_at columns", n)
	}
}
