//go:build integration

package store

import (
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestITHuman(t *testing.T) {
	s, db := itStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	day := now.Format(time.DateOnly)
	user, err := s.CreateUser(ctx, "viewer@example.org", "", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveHumanWatch(ctx, user, "skin", "sat", now); err != nil {
		t.Fatal(err)
	}
	audience := func(n int) {
		t.Helper()
		got, err := s.HumanAudience(ctx, false, now, day)
		if err != nil || len(got) != n {
			t.Fatal("audience", len(got), err)
		}
	}
	audience(1)
	var winners atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			won, err := s.ClaimHumanScan(ctx)
			if err != nil {
				t.Error(err)
			}
			if won {
				winners.Add(1)
			}
		})
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatal("polling replicas", winners.Load())
	}
	if err = s.FinishHumanScan(ctx, []byte("{}"), false, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishHumanScan(ctx, []byte("{}"), true, time.Hour); err != nil {
		t.Fatal(err)
	}
	raw, n, _, err := s.HumanFeed(ctx)
	if err != nil || string(raw) != "{}" || n != 1 {
		t.Fatal("lost last good snapshot", string(raw), n, err)
	}
	if won, err := s.ClaimHumanScan(ctx); err != nil || won {
		t.Fatal("breaker failed", err)
	}
	rules, err := s.HumanWatches(ctx, user)
	if err != nil || len(rules) != 1 || rules[0].Schedule != "sat" || !rules[0].Since.Equal(now) {
		t.Fatal(rules, err)
	}
	claim := func(key byte, bucket string, ordinal int, want bool) {
		t.Helper()
		ok, err := s.ClaimHumanMail(ctx, rules[0], [32]byte{key}, bucket, ordinal, now)
		if err != nil || ok != want {
			t.Fatal("claim", key, bucket, ordinal, ok, err)
		}
	}
	claim(1, "free", 1, true)
	claim(2, "free", 1, false)
	audience(0)
	if err = s.OpenHumanCheckout(ctx, user, false, "cs", "product", now); err != nil {
		t.Fatal(err)
	}
	if err = s.OpenHumanCheckout(ctx, user, false, "cs2", "product", now); err == nil {
		t.Fatal("two live checkouts")
	}
	if err = s.PayHuman(ctx, "cs", "pay", now.Add(336*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err = s.PayHuman(ctx, "cs", "pay", now.Add(672*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if end, err := s.HumanExpiry(ctx, user, false); err != nil || !end.Equal(now.Add(336*time.Hour)) {
		t.Fatal("replay", end, err)
	}
	audience(1)
	claim(1, day, 1, false)
	for i := 1; i <= 10; i++ {
		claim(byte(i+1), day, i, true)
	}
	audience(0)
	if ok, err := s.RevokeHuman(ctx, "pay", false); err != nil || !ok {
		t.Fatal(err)
	}
	if _, err = db.Exec("DELETE FROM users WHERE id=?", user); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"human_deliveries", "human_passes", "human_watches"} {
		if n := itCount(t, db, "SELECT COUNT(*) FROM "+name); n != 0 {
			t.Fatal("personal data remains", name)
		}
	}
}

// What a claim becomes: an email that went, one that failed, and one of a server
// that was killed between the two.
func TestITHumanEmails(t *testing.T) {
	s, db := itStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	day := now.Format(time.DateOnly)
	user, err := s.CreateUser(ctx, "viewer@example.org", "", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveHumanWatch(ctx, user, "a", "any", now); err != nil {
		t.Fatal(err)
	}
	rules, err := s.HumanWatches(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	claim := func(want bool, bucket string, ordinal int, at time.Time, key byte) {
		t.Helper()
		if ok, err := s.ClaimHumanMail(ctx, rules[0], [32]byte{key}, bucket, ordinal, at); err != nil || ok != want {
			t.Fatal("claim", key, ok, err)
		}
	}
	emails := func(want int) {
		t.Helper()
		n, err := s.HumanEmailsSince(ctx, now.Add(-time.Hour))
		all, err2 := s.AlertEmailsSince(ctx, now.Add(-time.Hour))
		if err != nil || err2 != nil || n != want || all != want {
			t.Fatal("emails", n, all, "want", want, err, err2)
		}
	}
	kept := func(want int) {
		t.Helper()
		if n := itCount(t, db, "SELECT COUNT(*) FROM human_deliveries"); n != want {
			t.Fatal("kept", n, "want", want)
		}
	}

	// Three openings in one email count as one email.
	for i := byte(1); i <= 3; i++ {
		claim(true, day, int(i), now, i)
	}
	emails(0)
	if err = s.SentHumanMail(ctx, user, [][32]byte{{1}, {2}, {3}}, now); err != nil {
		t.Fatal(err)
	}
	emails(1)

	// One that failed is taken back; one that was sent is not.
	claim(true, day, 4, now, 4)
	if err = s.ReleaseHumanMail(ctx, user, [][32]byte{{3}, {4}}); err != nil {
		t.Fatal(err)
	}
	kept(3)

	// A server was killed: after ten minutes the free email is there again.
	claim(true, "free", 1, now.Add(-9*time.Minute), 5)
	if err = s.TidyHuman(ctx, now); err != nil {
		t.Fatal(err)
	}
	claim(false, "free", 1, now, 6)
	if err = s.TidyHuman(ctx, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	claim(true, "free", 1, now, 6)
	if err = s.SentHumanMail(ctx, user, [][32]byte{{6}}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	emails(2)

	// The place of a claim that was taken back is free again.
	if used, err := s.HumanUsed(ctx, user, day); err != nil || !slices.Equal(used, []int{1, 2, 3}) {
		t.Fatal("places", used, err)
	}

	// A month later only that there was a free email is remembered.
	if err = s.TidyHuman(ctx, now.AddDate(0, 0, HumanKept+1)); err != nil {
		t.Fatal(err)
	}
	kept(1)
	if n := itCount(t, db, "SELECT COUNT(*) FROM human_deliveries WHERE bucket='free' AND opening=REPEAT(CHAR(0),32)"); n != 1 {
		t.Fatal("what the free email was about is still kept")
	}
	claim(false, "free", 1, now, 9)

	// Stopped, or gone, while the scan ran: nothing is claimed.
	if err = s.SaveHumanWatch(ctx, user, "a", "", now); err != nil {
		t.Fatal(err)
	}
	claim(false, day, 1, now, 7)
	if err = s.SaveHumanWatch(ctx, user, "a", "any", now); err != nil {
		t.Fatal(err)
	}
	if h, ok, err := s.Holdings(ctx, user); err != nil || !ok || h.Follows != 1 {
		t.Fatal("the list before a deletion", h, ok, err)
	}
	if _, ok, err := s.DeleteAccount(ctx, user, func(Holdings) error { return nil }); err != nil || !ok {
		t.Fatal(ok, err)
	}
	claim(false, day, 1, now, 8)
	kept(0)
}

// Accounts are deleted while their emails are claimed: no error that would hold
// up the others, and nothing of theirs is left.
func TestITHumanDeleteDuringAScan(t *testing.T) {
	s, db := itStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	var wg sync.WaitGroup
	for i := range 20 {
		user, err := s.CreateUser(ctx, "p"+strconv.Itoa(i)+"@example.org", "", "", now)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.SaveHumanWatch(ctx, user, "a", "any", now); err != nil {
			t.Fatal(err)
		}
		rules, err := s.HumanWatches(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			for k := range byte(10) {
				// One of the two may have to give way; the next minute tries again.
				_, _ = s.ClaimHumanMail(ctx, rules[0], [32]byte{k}, "2027-01-02", int(k)+1, now)
			}
		})
		wg.Go(func() {
			if _, ok, err := s.DeleteAccount(ctx, user, func(Holdings) error { return nil }); err != nil || !ok {
				t.Error("delete", ok, err)
			}
		})
	}
	wg.Wait()
	for _, table := range []string{"users", "human_watches", "human_deliveries"} {
		if n := itCount(t, db, "SELECT COUNT(*) FROM "+table); n != 0 {
			t.Error(n, "left in", table)
		}
	}
}

// How often the times are read is one row that every copy of the server asks, and
// that a restart finds as it was. The provider's own pause goes before it.
func TestITHumanPace(t *testing.T) {
	s, db := itStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	user, err := s.CreateUser(ctx, "viewer@example.org", "", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveHumanWatch(ctx, user, "a", "any", now); err != nil {
		t.Fatal(err)
	}
	rules, err := s.HumanWatches(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	pace := func(minutes int) {
		t.Helper()
		if err := s.SetHumanMinutes(ctx, minutes); err != nil {
			t.Fatal(err)
		}
	}
	// ago puts the last reading so many seconds back, and the provider's pause so
	// many seconds ahead.
	ago := func(read, pause int) {
		t.Helper()
		if _, err := db.Exec("UPDATE human_feed SET read_at=UTC_TIMESTAMP(3)-INTERVAL ? SECOND,next_at=UTC_TIMESTAMP(3)+INTERVAL ? SECOND WHERE id=1", read, pause); err != nil {
			t.Fatal(err)
		}
	}
	reads := func(what string, want bool) {
		t.Helper()
		if ok, err := s.ClaimHumanScan(ctx); err != nil || ok != want {
			t.Errorf("%s: reads %v, want %v (%v)", what, ok, want, err)
		}
	}
	if r, err := s.HumanReader(ctx); err != nil || r.Minutes != 1 || r.Failures != 0 {
		t.Fatal("not every minute at first", r, err)
	}
	reads("never read", true)
	ago(40, -1)
	reads("40 seconds after the last", false)
	ago(59, -1)
	reads("the next minute", true)

	pace(60)
	ago(30*60, -1)
	reads("every 60 minutes, after 30", false)
	pace(15)
	reads("changed to 15, at the next minute", true)
	pace(1)
	ago(3600, 1800)
	reads("the provider asked for half an hour more", false)

	pace(0)
	ago(3600, -1)
	reads("off", false)
	if err = s.FinishHumanScan(ctx, []byte("{}"), true, time.Hour); err != nil {
		t.Fatal(err)
	}
	// A new server on the same database.
	r, err := New(db).HumanReader(ctx)
	if err != nil || r.Minutes != 0 || r.Failures != 1 || time.Until(r.Next) < 50*time.Minute {
		t.Error("after a restart", r, err)
	}
	// Turned off while a reading was under way: it claims no email.
	mail := func(want bool) {
		t.Helper()
		if ok, err := s.ClaimHumanMail(ctx, rules[0], [32]byte{1}, "free", 1, now); err != nil || ok != want {
			t.Error("claims an email", ok, err)
		}
	}
	mail(false)
	pace(30)
	mail(true)
	if kept, err := s.HumanWatches(ctx, user); err != nil || len(kept) != 1 {
		t.Error("what they follow is gone", kept, err)
	}
}
