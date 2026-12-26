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
		Length: "month", Price: 9900, Currency: "USD", CreatedAt: now,
	}, []byte("\x89PNG logo"), "asked")
	if err != nil {
		t.Fatal(err)
	}

	for i, want := range []bool{true, false} {
		if ok, err := st.AnswerSponsor(ctx, id, SponsorApproved, "", "approved", now); err != nil || ok != want {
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
			Refunds: []SponsorRefund{{Payment: b.Payments[0].ID, OrderID: id, Why: "replaced", Unused: 20, Of: 30, Amount: 7854, Currency: "USD"}},
		}, nil
	}); err != nil {
		t.Fatal(err)
	}

	owed, err := st.OpenSponsorRefunds(ctx)
	if err != nil || len(owed) != 1 || owed[0].State != RefundOwed || owed[0].Amount != 7854 || owed[0].Unused != 20 {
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

	r.State, r.RefundID, r.DoneAt = RefundDone, "ref_1", cut
	for i, want := range []bool{true, false} {
		if ok, err := st.MoveSponsorRefund(ctx, r, []string{RefundAsked, RefundSent}, "refunded", cut); err != nil || ok != want {
			t.Fatalf("done, time %d: %v %v", i+1, ok, err)
		}
	}

	if left, err := st.OpenSponsorRefunds(ctx); err != nil || len(left) != 0 {
		t.Fatalf("still owed: %+v, %v", left, err)
	}

	mails, err := st.SponsorMailsDue(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}

	kinds := ""
	for _, m := range mails {
		kinds += m.Kind + " "
	}

	if kinds != "approved paid replaced refunded asked " {
		t.Fatalf("emails owed: %s", kinds)
	}

	// An ask that nobody paid for is deleted in time; a sale never is.
	if _, err := st.AddSponsorOrder(ctx, SponsorOrder{
		Token: "1123456789abcdef0123456789abcdef01234567", Name: "Later", URL: "https://later.dev", Email: "b@later.dev", LogoID: "1123456789abcdef01234567", Length: "week", Price: 2900, Currency: "USD", CreatedAt: now,
	}, []byte("x"), "asked"); err != nil {
		t.Fatal(err)
	}

	// One that was asked long ago and approved just now can still be paid.
	if ok, err := st.AnswerSponsor(ctx, id+1, SponsorApproved, "", "approved", now.AddDate(1, 0, 0)); err != nil || !ok {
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
