//go:build integration

package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// An order from its ask to its refund, on the real tables: each step happens
// once, however often and from however many sides it is asked for.
func TestSponsorsOnRealMySQL(t *testing.T) {
	st, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)

	for _, table := range []string{"sponsor_refunds", "sponsor_mails", "sponsor_payments", "sponsor_checkouts", "sponsor_orders"} {
		if _, err := db.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			t.Fatal(err)
		}
	}

	set, err := st.SponsorSettings(ctx)
	if err != nil || set != (SponsorSettings{On: true, Currency: "USD", Week: 29, Month: 99, Secure: 1000}) {
		t.Fatalf("the settings start as %+v, %v", set, err)
	}

	id, err := st.AddSponsorOrder(ctx, SponsorOrder{
		Token: "0123456789abcdef0123456789abcdef01234567", Name: "Zoë & Söhne 株式会社", URL: "https://acme.com", Email: "ann@acme.com", LogoID: "0123456789abcdef01234567",
		Length: "month", Price: 9900, Currency: "USD", CreatedAt: now, ProofKey: "00112233445566778899aabbccddeeff", CheckedAt: now,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	sponsorProofs(ctx, t, st, id, now)

	as := SponsorOrder{ID: id, Name: "Zoë & Söhne 株式会社", LogoID: "0123456789abcdef01234567", Proved: "hand"}

	for i, want := range []bool{true, false} {
		if ok, err := st.AnswerSponsor(ctx, as, SponsorApproved, "", "", now); err != nil || ok != want {
			t.Fatalf("answer %d: %v %v", i+1, ok, err)
		}
	}

	if logo, ok, err := st.SponsorLogo(ctx, "0123456789abcdef01234567"); err != nil || !ok || string(logo) != "\x89PNG logo" {
		t.Fatalf("the logo reads back as %q %v %v", logo, ok, err)
	}

	if err := st.OpenedSponsorCheckout(ctx, SponsorCheckout{SessionID: "cks_1", OrderID: id, Kind: "slot", Price: 9900, Currency: "USD", From: now, To: now.AddDate(0, 0, 30), OpenedAt: now}); err != nil {
		t.Fatal(err)
	}

	if c, ok, err := st.SponsorCheckout(ctx, "cks_1"); err != nil || !ok || c.OrderID != id || c.Price != 9900 || !c.From.Equal(now) || !c.To.Equal(now.AddDate(0, 0, 30)) {
		t.Fatalf("the checkout reads back as %+v %v %v", c, ok, err)
	}

	pay := SponsorPayment{OrderID: id, Kind: "slot", PaymentID: "pay_1", ProductID: "pdt_1", Total: 11781, Currency: "USD", PaidAt: now}

	// A decision that fails leaves nothing behind, so that the provider's next
	// attempt counts.
	if _, err := st.ChangeSponsors(ctx, id, &pay, now, func(SponsorBook) (SponsorChange, error) { return SponsorChange{}, errors.New("no") }); err == nil {
		t.Fatal("a failure was swallowed")
	}

	// The same payment, told eight times at once: it counts once.
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		fresh int
	)

	for range 8 {
		wg.Go(func() {
			ok, err := st.ChangeSponsors(ctx, id, &pay, now, func(b SponsorBook) (SponsorChange, error) {
				o, p := b.Orders[len(b.Orders)-1], b.Payments[0]
				o.StartsAt, o.EndsAt = now, now.AddDate(0, 0, 30)
				p.From, p.To = o.StartsAt, o.EndsAt

				return SponsorChange{Orders: []SponsorOrder{o}, Payments: []SponsorPayment{p}, Mails: []SponsorMail{{OrderID: id, Kind: "paid"}}}, nil
			})

			mu.Lock()
			defer mu.Unlock()

			if err != nil {
				t.Error(err)
			}

			if ok {
				fresh++
			}
		})
	}

	wg.Wait()

	if fresh != 1 {
		t.Fatalf("one payment counted %d times", fresh)
	}

	up, err := st.SponsorsToCome(ctx, false, now)
	if err != nil || len(up) != 1 || !up[0].StartsAt.Equal(now) || !up[0].EndsAt.Equal(now.AddDate(0, 0, 30)) || up[0].Name != "Zoë & Söhne 株式会社" {
		t.Fatalf("up is %+v, %v", up, err)
	}

	if test, err := st.SponsorsToCome(ctx, true, now); err != nil || len(test) != 0 {
		t.Fatalf("test mode has %+v, %v", test, err)
	}

	// It is replaced, and what is owed is pressed from eight sides.
	cut := now.AddDate(0, 0, 10)

	if _, err := st.ChangeSponsors(ctx, id, nil, cut, func(b SponsorBook) (SponsorChange, error) {
		o := b.Orders[0]
		o.CutAt, o.CutWhy = cut, "replaced"

		return SponsorChange{
			Orders: []SponsorOrder{o}, Mails: []SponsorMail{{OrderID: id, Kind: "replaced"}},
			Refunds: []SponsorRefund{{Payment: b.Payments[0].ID, OrderID: id, Why: "replaced", Unused: 20, Of: 30, Amount: 7854, Currency: "USD", NextAt: cut.Add(time.Hour)}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}

	// One that is owed can be dropped, and one that is on its way undoes the
	// change that drops it.
	drop := func(state string) error {
		if _, err := db.ExecContext(ctx, `UPDATE sponsor_refunds SET state = ?`, state); err != nil {
			t.Fatal(err)
		}

		_, err := st.ChangeSponsors(ctx, id, nil, cut, func(b SponsorBook) (SponsorChange, error) {
			o := b.Orders[0]
			o.CutAt, o.CutWhy = time.Time{}, ""

			return SponsorChange{Orders: []SponsorOrder{o}, Dropped: []uint64{b.Refunds[0].ID}}, nil
		})

		return err
	}

	if err := drop(RefundAsked); err == nil {
		t.Fatal("a refund that is on its way was dropped")
	}

	if o, _, err := st.SponsorOrder(ctx, id); err != nil || !o.CutAt.Equal(cut) {
		t.Fatalf("the sign stays though its money went back: %+v, %v", o, err)
	}

	if err := drop(RefundOwed); err != nil {
		t.Fatal(err)
	}

	if o, _, err := st.SponsorOrder(ctx, id); err != nil || !o.CutAt.IsZero() {
		t.Fatalf("the sign does not stay: %+v, %v", o, err)
	}

	if _, err := st.ChangeSponsors(ctx, id, nil, cut, func(b SponsorBook) (SponsorChange, error) {
		o := b.Orders[0]
		o.CutAt, o.CutWhy = cut, "replaced"

		return SponsorChange{
			Orders:  []SponsorOrder{o},
			Refunds: []SponsorRefund{{Payment: b.Payments[0].ID, OrderID: id, Why: "replaced", Unused: 20, Of: 30, Amount: 7854, Currency: "USD", NextAt: cut.Add(time.Hour)}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}

	owed, err := st.OpenSponsorRefunds(ctx)
	if err != nil || len(owed) != 1 || owed[0].State != RefundOwed || owed[0].Amount != 7854 || owed[0].Unused != 20 || !owed[0].NextAt.Equal(cut.Add(time.Hour)) {
		t.Fatalf("owed is %+v, %v", owed, err)
	}

	presses := 0

	for range 8 {
		wg.Go(func() {
			ok, err := st.PressSponsorRefund(ctx, owed[0].ID, cut)

			mu.Lock()
			defer mu.Unlock()

			if err != nil {
				t.Error(err)
			}

			if ok {
				presses++
			}
		})
	}

	wg.Wait()

	if presses != 1 {
		t.Fatalf("%d presses went through", presses)
	}

	r, p, ok, err := st.SponsorRefund(ctx, owed[0].ID)
	if err != nil || !ok || r.State != RefundAsked || p.PaymentID != "pay_1" || p.Total != 11781 {
		t.Fatalf("the refund reads back as %+v of %+v, %v %v", r, p, ok, err)
	}

	// It could not be sent, and is tried again later.
	r.State, r.Tries, r.NextAt = RefundOwed, 1, cut.Add(time.Hour)
	if ok, err := st.MoveSponsorRefund(ctx, r, []string{RefundAsked, RefundSent}, "", cut); err != nil || !ok {
		t.Fatal(ok, err)
	}

	if open, err := st.OpenSponsorRefunds(ctx); err != nil || len(open) != 1 || open[0].Tries != 1 || !open[0].NextAt.Equal(cut.Add(time.Hour)) {
		t.Fatalf("%+v, %v", open, err)
	}

	if ok, err := st.PressSponsorRefund(ctx, r.ID, cut); err != nil || !ok {
		t.Fatal(ok, err)
	}

	r.State, r.RefundID, r.DoneAt = RefundDone, "ref_1", cut
	for i, want := range []bool{true, false} {
		if ok, err := st.MoveSponsorRefund(ctx, r, []string{RefundAsked, RefundSent}, "refunded", cut); err != nil || ok != want {
			t.Fatalf("done, time %d: %v %v", i+1, ok, err)
		}
	}

	if left, err := st.OpenSponsorRefunds(ctx); err != nil || len(left) != 0 {
		t.Fatalf("still owed: %+v, %v", left, err)
	}

	for range 2 {
		if err := st.OwedSponsorMail(ctx, id, "lit", cut); err != nil {
			t.Fatal(err)
		}
	}

	mails, err := st.SponsorMailsDue(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}

	kinds := ""
	for _, m := range mails {
		kinds += m.Kind + " "
	}

	if kinds != "closed paid replaced refunded lit " {
		t.Fatalf("emails owed: %s", kinds)
	}

	// An ask that nobody paid for is deleted in time; a sale never is.
	if _, err := st.AddSponsorOrder(ctx, SponsorOrder{
		Token: "1123456789abcdef0123456789abcdef01234567", Name: "Later", URL: "https://later.dev", Email: "b@later.dev", LogoID: "1123456789abcdef01234567", Length: "week", Price: 2900, Currency: "USD", CreatedAt: now,
	}, []byte("x")); err != nil {
		t.Fatal(err)
	}

	// One that was asked long ago and approved just now can still be paid.
	if ok, err := st.AnswerSponsor(ctx, SponsorOrder{ID: id + 1, Name: "Later", LogoID: "1123456789abcdef01234567"}, SponsorApproved, "", "approved", now.AddDate(1, 0, 0)); err != nil || !ok {
		t.Fatal(ok, err)
	}

	if n, err := st.PruneSponsors(ctx, now.AddDate(1, 0, 0)); err != nil || n != 0 {
		t.Fatalf("pruned %d that can still be paid, %v", n, err)
	}

	if n, err := st.PruneSponsors(ctx, now.AddDate(1, 0, 1)); err != nil || n != 1 {
		t.Fatalf("pruned %d, %v", n, err)
	}

	if all, err := st.SponsorOrders(ctx, 10); err != nil || len(all) != 1 || all[0].ID != id {
		t.Fatalf("left are %+v, %v", all, err)
	}
}

// sponsorProofs walks an ask through its code, its logo and the looks at its
// website.
func sponsorProofs(ctx context.Context, t *testing.T, st *Store, id uint64, now time.Time) {
	t.Helper()

	read := func() SponsorOrder {
		o, ok, err := st.SponsorOrder(ctx, id)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}

		return o
	}

	if o := read(); o.ProofKey != "00112233445566778899aabbccddeeff" || !o.CheckedAt.Equal(now) || o.Proved != "" {
		t.Fatalf("it starts as %+v", o)
	}

	// Two codes are all it gets here, and the second takes the place of the first.
	for i, want := range []bool{true, true, false} {
		ok, err := st.NewSponsorCode(ctx, id, "bob@acme.com", "sum"+string(rune('1'+i)), now.Add(time.Hour), now, 10, 2)
		if err != nil || ok != want {
			t.Fatalf("code %d: %v %v", i+1, ok, err)
		}
	}

	if o := read(); o.Code != "sum2" || o.Email != "bob@acme.com" || !o.CodeUntil.Equal(now.Add(time.Hour)) {
		t.Fatalf("%+v", o)
	}

	// The tries are counted, from however many sides.
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		good int
	)

	for range 12 {
		wg.Go(func() {
			ok, err := st.TrySponsorCode(ctx, id, 5)

			mu.Lock()
			defer mu.Unlock()

			if err != nil {
				t.Error(err)
			}

			if ok {
				good++
			}
		})
	}

	wg.Wait()

	if good != 5 {
		t.Fatalf("%d tries", good)
	}

	// A code whose email failed is taken back, and counts for nothing when it
	// surely did.
	if err := st.DropSponsorCode(ctx, id, "another", true); err != nil || read().Code != "sum2" {
		t.Fatalf("another code than the one it has: %v", err)
	}

	if err := st.DropSponsorCode(ctx, id, "sum2", true); err != nil || read().Code != "" || !read().CodeUntil.IsZero() {
		t.Fatalf("dropped: %v", err)
	}

	if ok, err := st.NewSponsorCode(ctx, id, "bob@acme.com", "sum3", now.Add(time.Hour), now, 10, 2); err != nil || !ok {
		t.Fatalf("the code after one that did not go out: %v %v", ok, err)
	}

	// Saved twice with nothing new in it, which MySQL counts as no row. An
	// address and a proof are not saved this way.
	o := read()
	o.Proved, o.LogoID, o.URL, o.Email = "email", "0123456789abcdef01234567", "https://victim.example", "x@victim.example"

	for i := range 2 {
		if ok, err := st.SaveSponsorAsk(ctx, o, []byte("\x89PNG logo")); err != nil || !ok {
			t.Fatalf("save %d: %v %v", i+1, ok, err)
		}
	}

	if got := read(); got.URL == o.URL || got.Email == o.Email || got.Proved != "" || got.LogoID != o.LogoID {
		t.Fatalf("what did not pass was saved: %+v", got)
	}

	// It is approved once, with what was checked, and only with the logo that was.
	o = read()
	o.Proved, o.LogoID = "email", "another"

	if ok, err := st.ApproveSponsorAsk(ctx, o, nil, now); err != nil || ok {
		t.Fatalf("approved with a logo that nobody checked: %v %v", ok, err)
	}

	o.LogoID = read().LogoID

	for i, want := range []bool{true, false} {
		if ok, err := st.ApproveSponsorAsk(ctx, o, nil, now); err != nil || ok != want {
			t.Fatalf("approve %d: %v %v", i+1, ok, err)
		}
	}

	if _, err := st.DB.ExecContext(ctx, `UPDATE sponsor_orders SET state = ?, answered_at = NULL WHERE id = ?`, SponsorAsked, id); err != nil {
		t.Fatal(err)
	}

	was := o.CheckedAt
	o.CheckedAt, o.FailedAt, o.FailedWhy, o.DarkAt, o.Unsure = now.Add(time.Hour), now, "It doesn’t open.", now, 3

	for i, want := range []bool{true, false} {
		if ok, err := st.SaveSponsorCheck(ctx, o, was, ""); err != nil || ok != want {
			t.Fatalf("check %d: %v %v", i+1, ok, err)
		}
	}

	// A website that is closed is told of once from when it failed.
	for i, since := range []time.Time{now, now, now.Add(9 * time.Hour)} {
		was, o.CheckedAt, o.FailedAt = o.CheckedAt, now.Add(time.Duration(10+i)*time.Hour), since
		if ok, err := st.SaveSponsorCheck(ctx, o, was, "closed"); err != nil || !ok {
			t.Fatalf("closed %d: %v %v", i+1, ok, err)
		}
	}

	var told int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sponsor_mails WHERE order_id = ? AND kind = 'closed'`, id).Scan(&told); err != nil || told != 1 {
		t.Fatalf("%d emails that it is closed, %v", told, err)
	}

	was, o.CheckedAt, o.FailedAt = o.CheckedAt, now.Add(20*time.Hour), now
	if _, err := st.SaveSponsorCheck(ctx, o, was, ""); err != nil {
		t.Fatal(err)
	}

	if got := read(); got.FailedWhy != o.FailedWhy || !got.DarkAt.Equal(now) || !got.FailedAt.Equal(now) || got.Proved != "email" || got.Unsure != 3 {
		t.Fatalf("%+v", got)
	}
}

// What the sponsor's sign sends takes from the day's emails, also in a count
// made after a restart.
func TestSponsorEmailsAreCountedInTheDayOnRealMySQL(t *testing.T) {
	st, db := itStore(t)
	ctx := context.Background()
	today := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)

	for _, taken := range []any{T(today.Add(time.Hour)), T(today.Add(2 * time.Hour)), T(today.Add(-time.Hour)), nil} {
		if _, err := db.ExecContext(ctx, `INSERT INTO sponsor_mails (order_id, kind, made_at, taken_at) VALUES (1, 'paid', ?, ?)`, T(today), taken); err != nil {
			t.Fatal(err)
		}
	}

	if n, err := st.AlertEmailsSince(ctx, today); err != nil || n != 2 {
		t.Fatalf("%d emails are counted, %v; want the 2 sent today", n, err)
	}
}
