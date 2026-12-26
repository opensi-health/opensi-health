package sponsor

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

var t0 = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)

func at(days float64) time.Time { return t0.Add(time.Duration(days * float64(day))) }

// book is a small ledger: it keeps what the store would keep.
type book struct {
	t *testing.T
	store.SponsorBook
	mails []string
}

func newBook(t *testing.T) *book {
	return &book{t: t, SponsorBook: store.SponsorBook{Settings: store.SponsorSettings{On: true, Currency: "USD", Week: 29, Month: 99, Secure: 1000}}}
}

func (b *book) order(length string) uint64 {
	id := uint64(len(b.Orders) + 1)
	b.Orders = append(b.Orders, store.SponsorOrder{ID: id, Length: length, State: store.SponsorApproved})

	return id
}

func (b *book) keep(c store.SponsorChange) {
	for _, o := range c.Orders {
		b.Orders[o.ID-1] = o
	}

	for _, p := range c.Payments {
		b.Payments[p.ID-1] = p
	}

	b.Refunds = append(b.Refunds, c.Refunds...)

	for _, m := range c.Mails {
		b.mails = append(b.mails, fmt.Sprintf("%d %s", m.OrderID, m.Kind))
	}
}

// pay pays what the page says at that moment.
func (b *book) pay(id uint64, kind string, total int, now time.Time) {
	b.paid(id, kind, total, b.page(id, kind, now), now)
}

func (b *book) page(id uint64, kind string, now time.Time) store.SponsorCheckout {
	c := store.SponsorCheckout{OrderID: id, Kind: kind, Currency: "USD", From: now}

	if kind == KindSecure {
		c.To, _ = CanSecure(b.Orders, id, now)
	} else {
		c.From = Free(b.Orders, b.Orders[id-1].Length, now)
	}

	return c
}

func (b *book) paid(id uint64, kind string, total int, told store.SponsorCheckout, now time.Time) {
	p := store.SponsorPayment{ID: uint64(len(b.Payments) + 1), OrderID: id, Kind: kind, Total: total, Currency: "USD", PaidAt: now}
	b.Payments = append(b.Payments, p)
	b.keep(Pay(b.SponsorBook, p, told, now))
	b.sound()
}

// sound: at no time are two signs up, and a secured one is never cut short.
func (b *book) sound() {
	b.t.Helper()

	for i, o := range b.Orders {
		if !o.Paid() || !o.End().After(o.StartsAt) {
			continue
		}

		if !o.SecuredTo.IsZero() && o.CutWhy == Replaced && o.CutAt.Before(o.SecuredTo) {
			b.t.Errorf("order %d is replaced at %v, secured to %v", o.ID, o.CutAt, o.SecuredTo)
		}

		for _, p := range b.Orders[i+1:] {
			if p.Paid() && p.End().After(p.StartsAt) && o.StartsAt.Before(p.End()) && p.StartsAt.Before(o.End()) {
				b.t.Errorf("orders %d and %d are up at once: %v to %v, %v to %v", o.ID, p.ID, o.StartsAt, o.End(), p.StartsAt, p.End())
			}
		}
	}
}

func (b *book) is(id uint64, from, to time.Time) {
	b.t.Helper()

	if o := b.Orders[id-1]; !o.StartsAt.Equal(from) || !o.End().Equal(to) {
		b.t.Errorf("order %d is up %v to %v, want %v to %v", id, o.StartsAt, o.End(), from, to)
	}
}

func (b *book) owed(want ...string) {
	b.t.Helper()

	var got []string
	for _, r := range b.Refunds {
		got = append(got, fmt.Sprintf("%d %s %d/%d %d", r.OrderID, r.Why, r.Unused, r.Of, r.Amount))
	}

	if fmt.Sprint(got) != fmt.Sprint(want) {
		b.t.Errorf("owed %q, want %q", got, want)
	}
}

func (b *book) told(want ...string) {
	b.t.Helper()

	if fmt.Sprint(b.mails) != fmt.Sprint(want) {
		b.t.Errorf("mails %q, want %q", b.mails, want)
	}
}

// One at a time, in the order paid, and each ends on its date.
func TestOrdinarySignsWaitForEachOther(t *testing.T) {
	b := newBook(t)
	month, week, late := b.order(Month), b.order(Week), b.order(Month)

	b.pay(week, KindSlot, 2900, t0)
	b.pay(month, KindSlot, 9900, at(1))
	b.pay(late, KindSlot, 9900, at(50))
	b.is(week, t0, at(7))
	b.is(month, at(7), at(37))
	b.is(late, at(50), at(80))
	b.owed()

	for _, c := range []struct {
		now  time.Time
		want uint64
	}{{at(-1), 0}, {t0, week}, {at(6.99), week}, {at(7), month}, {at(36.99), month}, {at(37), 0}, {at(50), late}, {at(80), 0}} {
		if o, _ := Up(b.Orders, c.now); o.ID != c.want {
			t.Errorf("at %v order %d is up, want %d", c.now, o.ID, c.want)
		}
	}
}

// A secured week takes the place of a sign that is not secured, at once. The
// unused days are owed back, a begun one counts as unused.
func TestASecuredWeekTakesTheSlot(t *testing.T) {
	b := newBook(t)
	month, rich := b.order(Month), b.order(Secured)

	b.pay(month, KindSlot, 11781, t0) // $99 and 19% tax
	b.pay(rich, KindSlot, 102900, at(10.5))
	b.is(month, t0, at(10.5))
	b.is(rich, at(10.5), at(17.5))
	b.owed("1 replaced 20/30 7854")
	b.told("1 paid", "1 replaced", "1 owed", "2 paid")

	if o := b.Orders[1]; !IsSecured(o, at(17.4)) || IsSecured(o, at(17.5)) {
		t.Error("it is secured for its seven days and no longer")
	}

	if got := Free(b.Orders, Week, at(11)); !got.Equal(at(17.5)) {
		t.Errorf("the next one starts %v", got)
	}
}

// Of two that pay for a secured week the second waits for the first one's end.
func TestOneSecuredWeekAtATime(t *testing.T) {
	b := newBook(t)
	one, two, three := b.order(Secured), b.order(Secured), b.order(Week)

	b.pay(one, KindSlot, 102900, t0)

	if got := Free(b.Orders, Secured, at(2)); !got.Equal(at(7)) {
		t.Errorf("the page says %v", got)
	}

	b.pay(two, KindSlot, 102900, at(2))
	b.pay(three, KindSlot, 2900, at(3))
	b.is(one, t0, at(7))
	b.is(two, at(7), at(14))
	b.is(three, at(14), at(21))
	b.owed()
}

// Whoever secured a part of their time is replaced only after it.
func TestASignSecuredLaterIsReplacedAfterItsWeek(t *testing.T) {
	b := newBook(t)
	month, rich := b.order(Month), b.order(Secured)

	b.pay(month, KindSlot, 9900, t0)

	if to, ok := CanSecure(b.Orders, month, at(5)); !ok || !to.Equal(at(12)) {
		t.Errorf("it can be secured to %v, %v", to, ok)
	}

	b.pay(month, KindSecure, 100000, at(5))

	if _, ok := CanSecure(b.Orders, month, at(6)); ok {
		t.Error("it can be secured twice")
	}

	b.pay(rich, KindSlot, 102900, at(6))
	b.is(month, t0, at(12))
	b.is(rich, at(12), at(19))
	// The secured days were all used: only the month is owed back in part.
	b.owed("1 replaced 18/30 5940")

	if _, ok := CanSecure(b.Orders, month, at(12)); ok {
		t.Error("a sign that is replaced can be secured")
	}
}

// Securing covers what is left of the time, and no more.
func TestSecuringCoversWhatIsLeft(t *testing.T) {
	b := newBook(t)
	week, next := b.order(Week), b.order(Week)

	b.pay(week, KindSlot, 2900, t0)
	b.pay(next, KindSlot, 2900, t0)

	if to, ok := CanSecure(b.Orders, week, at(4)); !ok || !to.Equal(at(7)) {
		t.Errorf("to %v, %v", to, ok)
	}

	if _, ok := CanSecure(b.Orders, next, at(4)); ok {
		t.Error("a sign that is not up yet can be secured")
	}

	b.pay(week, KindSecure, 100000, at(4))
	b.is(week, t0, at(7))

	// Paid once more, after the page was left open: all of it goes back.
	b.pay(week, KindSecure, 100000, at(4.1))
	b.pay(next, KindSecure, 100000, at(4.2))
	b.owed("1 late 1/1 100000", "2 late 1/1 100000")
}

// A replaced sign that ended meanwhile, and one that comes back.
func TestSecuringAfterItsEndBuysNothing(t *testing.T) {
	b := newBook(t)
	week := b.order(Week)

	b.pay(week, KindSlot, 2900, t0)
	b.pay(week, KindSecure, 100000, at(7))
	b.owed("1 late 1/1 100000")
}

// An order that waits for its date loses no day to a secured week, and keeps
// its place in the line.
func TestWaitingOrdersMove(t *testing.T) {
	b := newBook(t)
	up, a, c, rich := b.order(Week), b.order(Week), b.order(Month), b.order(Secured)

	b.pay(up, KindSlot, 2900, t0)
	b.pay(a, KindSlot, 2900, t0)
	b.pay(c, KindSlot, 9900, t0)
	b.pay(rich, KindSlot, 102900, at(2))
	b.is(up, t0, at(2))
	b.is(rich, at(2), at(9))
	b.is(a, at(9), at(16)) // was 7 to 14
	b.is(c, at(16), at(46))
	b.owed("1 replaced 5/7 2071")
	b.told("1 paid", "2 paid", "3 paid", "1 replaced", "1 owed", "2 moved", "3 moved", "4 paid")

	if p := b.Payments[1]; !p.From.Equal(at(9)) || !p.To.Equal(at(16)) {
		t.Errorf("the payment is for %v to %v", p.From, p.To)
	}

	// Taken down before it starts, all of it is owed.
	b.keep(Stop(b.SponsorBook, a, true, at(3)))
	b.owed("1 replaced 5/7 2071", "2 stopped 7/7 2900")
	b.sound()
}

// The same days paid twice, an order nobody approved, and a payment after the
// feature was switched off: all of it is owed back, and no sign changes.
func TestAPaymentThatBuysNothingIsOwedBack(t *testing.T) {
	b := newBook(t)
	week, asked, off := b.order(Week), b.order(Week), b.order(Secured)
	b.Orders[asked-1].State = store.SponsorAsked

	b.pay(week, KindSlot, 2900, t0)
	b.pay(week, KindSlot, 3451, at(1))
	b.pay(asked, KindSlot, 2900, at(1))
	b.Settings.On = false
	b.pay(off, KindSlot, 102900, at(1))
	b.is(week, t0, at(7))
	b.owed("1 twice 1/1 3451", "2 late 1/1 2900", "3 late 1/1 102900")
	b.told("1 paid", "1 twice", "1 owed", "2 late", "2 owed", "3 late", "3 owed")
}

// A sign that is taken down for a reason of ours pays back what is unused of
// both payments, one that broke the rules nothing.
func TestTakingASignDown(t *testing.T) {
	for _, back := range []bool{true, false} {
		b := newBook(t)
		month := b.order(Month)

		b.pay(month, KindSlot, 9900, t0)
		b.pay(month, KindSecure, 100000, at(1))
		b.keep(Stop(b.SponsorBook, month, back, at(3)))

		if back {
			b.owed("1 stopped 27/30 8910", "1 stopped 5/7 71429")
		} else {
			b.owed()
		}

		if _, ok := Up(b.Orders, at(3)); ok {
			t.Error("the sign is still up")
		}

		if c := Stop(b.SponsorBook, month, back, at(4)); len(c.Orders)+len(c.Refunds) != 0 {
			t.Error("it is taken down twice")
		}

		// The slot is open at once, also for a secured week.
		if got := Free(b.Orders, Secured, at(3)); !got.Equal(at(3)) {
			t.Errorf("free %v", got)
		}
	}
}

// Never more is owed than was paid.
func TestNoMoreIsOwedThanWasPaid(t *testing.T) {
	b := newBook(t)
	week := b.order(Week)

	b.pay(week, KindSlot, 1, t0)
	b.Refunds = append(b.Refunds, store.SponsorRefund{Payment: 1, OrderID: 1, Amount: 1})

	if c := Stop(b.SponsorBook, week, true, at(1)); len(c.Refunds) != 0 {
		t.Errorf("owed %+v", c.Refunds)
	}
}

// Whatever is bought in whatever order, no two signs are up at once.
func TestManyOrdersNeverOverlap(t *testing.T) {
	lengths := []string{Week, Secured, Month, Secured, Week, Month, Secured}

	for seed := range 200 {
		b := newBook(t)
		now := t0
		n := seed

		for range 12 {
			n = (n*1103515245 + 12345) & 0x7fffffff
			id := b.order(lengths[n>>8%len(lengths)%len(lengths)])
			b.pay(id, KindSlot, 1000, now)

			if up, ok := Up(b.Orders, now); ok && n>>4%3 == 0 {
				b.pay(up.ID, KindSecure, 1000, now)
			}

			if n>>5%7 == 0 {
				b.keep(Stop(b.SponsorBook, id, true, now))
				b.sound()
			}

			now = now.Add(time.Duration(n>>9%200) * time.Hour)
		}

		if t.Failed() {
			t.Fatalf("seed %d", seed)
		}
	}
}

func TestPricesAndLengths(t *testing.T) {
	c := newBook(t).Settings

	for length, want := range map[string][2]int{Week: {29, 7}, Month: {99, 30}, Secured: {1029, 7}, "quarter": {0, 0}} {
		if Price(c, length) != want[0] || Days(length) != want[1] {
			t.Errorf("%s: %d for %d days", length, Price(c, length), Days(length))
		}
	}
}

// A payment of another sum or in another currency than the checkout asked is
// owed back whole, and gives no day. Tax on top is no other sum.
func TestAnotherSumBuysNothing(t *testing.T) {
	for _, bad := range []struct {
		total int
		coin  string
	}{{2899, "USD"}, {290000, "INR"}} {
		b := newBook(t)
		id := b.order(Week)

		told := b.page(id, KindSlot, t0)
		told.Price, told.Currency = 2900, "USD"
		b.Payments = append(b.Payments, store.SponsorPayment{ID: 1, OrderID: id, Kind: KindSlot, Total: bad.total, Currency: bad.coin})
		b.keep(Pay(b.SponsorBook, b.Payments[0], told, t0))

		if b.Orders[0].Paid() || len(b.Refunds) != 1 || b.Refunds[0].Why != Short || b.Refunds[0].Amount != bad.total || b.Refunds[0].Currency != bad.coin {
			t.Errorf("%d %s: %+v, owed %+v", bad.total, bad.coin, b.Orders[0], b.Refunds)
		}
	}
}

// Two checkouts for the same days are open: the second one paid starts later
// than its page said, and its email says so.
func TestALaterStartThanThePageSaidIsTold(t *testing.T) {
	b := newBook(t)
	one, two := b.order(Secured), b.order(Secured)
	said := b.page(two, KindSlot, t0)

	b.pay(one, KindSlot, 102900, t0)
	b.paid(two, KindSlot, 102900, said, at(0.01))

	b.is(two, at(7), at(14))
	b.told("1 paid", "2 paid_later")
}

// Securing pays for what the page said, or nearly: a payment that comes a day
// late buys nothing, and in the last day there is no such offer.
func TestSecuringPaidLate(t *testing.T) {
	b := newBook(t)
	id := b.order(Week)
	b.pay(id, KindSlot, 2900, t0)

	said := b.page(id, KindSecure, at(3))
	b.paid(id, KindSecure, 100000, said, at(4.1))

	if len(b.Refunds) != 1 || b.Refunds[0].Why != Late || b.Refunds[0].Amount != 100000 || IsSecured(b.Orders[0], at(4.2)) {
		t.Fatalf("a day late: %+v", b.Refunds)
	}

	b.paid(id, KindSecure, 100000, b.page(id, KindSecure, at(4)), at(4.5))

	if !IsSecured(b.Orders[0], at(5)) {
		t.Error("half a day later it buys the rest")
	}

	c := newBook(t)
	id = c.order(Week)
	c.pay(id, KindSlot, 2900, t0)

	if _, ok := CanSecure(c.Orders, id, at(6.1)); ok {
		t.Error("the last hours can be secured")
	}
}

// A sign that is to be replaced, and is taken down before that: only the days
// between are owed then, on top of what was owed already.
func TestTakenDownBeforeItIsReplaced(t *testing.T) {
	b := newBook(t)
	a, week := b.order(Month), b.order(Secured)
	b.pay(a, KindSlot, 3000, t0)
	b.pay(a, KindSecure, 100000, t0)
	b.pay(week, KindSlot, 102900, at(1))
	b.keep(Stop(b.SponsorBook, a, true, at(3)))

	owed := 0
	for _, r := range b.Refunds {
		if r.Payment == 1 {
			owed += r.Amount
		}
	}

	if owed != 2700 {
		t.Errorf("owed %d of 3000 for 27 of 30 days: %+v", owed, b.Refunds)
	}
}

// Days that come free go to whoever pays next, ahead of those who wait: after
// a secured week, and after a sign is taken down. Nobody is moved up.
func TestALaterBuyerCanGoUpFirst(t *testing.T) {
	b := newBook(t)
	up, two, rich, late := b.order(Month), b.order(Month), b.order(Secured), b.order(Week)

	b.pay(up, KindSlot, 9900, t0)
	b.pay(two, KindSlot, 9900, t0)
	b.pay(rich, KindSlot, 102900, at(10))
	b.pay(late, KindSlot, 2900, at(11))
	b.is(rich, at(10), at(17))
	b.is(two, at(30), at(60))
	b.is(late, at(17), at(24))

	b = newBook(t)
	up, two, late = b.order(Month), b.order(Month), b.order(Week)

	b.pay(up, KindSlot, 9900, t0)
	b.pay(two, KindSlot, 9900, t0)
	b.keep(Stop(b.SponsorBook, up, true, at(10)))
	b.pay(late, KindSlot, 2900, at(11))
	b.is(two, at(30), at(60))
	b.is(late, at(11), at(18))
}

// Whatever is bought or taken down, only a secured week makes the dates of a
// sign later than they were.
func TestOnlyASecuredWeekMakesDatesLater(t *testing.T) {
	lengths := []string{Week, Secured, Month, Week, Month}

	for seed := range 300 {
		b := newBook(t)
		now := t0
		n := seed

		for range 14 {
			n = (n*1103515245 + 12345) & 0x7fffffff
			before := slices.Clone(b.Orders)
			id := b.order(lengths[n>>8%len(lengths)])
			secured := b.Orders[id-1].Length == Secured

			if n>>5%4 == 0 && len(before) > 0 {
				b.keep(Stop(b.SponsorBook, before[n>>11%len(before)].ID, true, now))
				secured = false
			} else {
				b.pay(id, KindSlot, 1000, now)
			}

			if up, ok := Up(b.Orders, now); ok && n>>4%3 == 0 {
				b.pay(up.ID, KindSecure, 1000, now)
			}

			b.sound()

			for _, was := range before {
				if o := b.Orders[was.ID-1]; !secured && o.StartsAt.After(was.StartsAt) {
					t.Fatalf("seed %d: order %d moved from %v to %v", seed, o.ID, was.StartsAt, o.StartsAt)
				}
			}

			now = now.Add(time.Duration(n>>9%200) * time.Hour)
		}
	}
}
