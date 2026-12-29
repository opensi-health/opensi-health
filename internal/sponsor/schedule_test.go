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
	last uint64
	t    *testing.T
	store.SponsorBook
	mails []string
	other []store.SponsorOrder // who has the other places, in a book about one
}

// newBook is about one place: two sponsors have the others, and nobody can take
// those from them. three is about all of them.
func newBook(t *testing.T) *book {
	b := three(t)
	for seat := 1; seat < Seats; seat++ {
		b.other = append(b.other, store.SponsorOrder{ID: uint64(1000 + seat), Length: Secured, State: store.SponsorApproved, Seat: seat,
			StartsAt: at(-1), EndsAt: at(9999), SecuredFrom: at(-1), SecuredTo: at(9999)})
	}

	return b
}

func three(t *testing.T) *book {
	return &book{t: t, SponsorBook: store.SponsorBook{Settings: store.SponsorSettings{On: true, Currency: "USD", Week: 29, Month: 99, Secure: 1000}}}
}

// all is the book as the store reads it.
func (b *book) all() store.SponsorBook {
	out := b.SponsorBook
	out.Orders = append(slices.Clone(b.Orders), b.other...)

	return out
}

func (b *book) free(length string, now time.Time) time.Time { return Free(b.all().Orders, length, now) }

// up is whose sign is up in the first place.
func (b *book) up(now time.Time) store.SponsorOrder {
	for _, o := range Lit(b.Orders, now) {
		if o.Seat == 0 {
			return o
		}
	}

	return store.SponsorOrder{}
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

	b.Refunds = slices.DeleteFunc(b.Refunds, func(r store.SponsorRefund) bool { return slices.Contains(c.Dropped, r.ID) })

	for _, s := range c.Sooner {
		for i := range b.Refunds {
			if b.Refunds[i].ID == s.ID {
				b.Refunds[i].NextAt = s.NextAt
			}
		}
	}

	for _, r := range c.Refunds {
		b.last++
		r.ID, r.State = b.last, store.RefundOwed
		b.Refunds = append(b.Refunds, r)
	}

	for _, m := range c.Mails {
		// What the operators are told goes with each sign that is sold.
		if m.Kind != "lit" && m.Kind != "sold" {
			b.mails = append(b.mails, fmt.Sprintf("%d %s", m.OrderID, m.Kind))
		}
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
		c.From = b.free(b.Orders[id-1].Length, now)
	}

	return c
}

func (b *book) paid(id uint64, kind string, total int, told store.SponsorCheckout, now time.Time) {
	p := store.SponsorPayment{ID: uint64(len(b.Payments) + 1), OrderID: id, Kind: kind, Total: total, Currency: "USD", PaidAt: now}
	b.Payments = append(b.Payments, p)
	b.keep(Pay(b.all(), p, told, now))
	b.sound()
}

// sound: at no time are two signs up in one place, and a secured one is never
// cut short.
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
			if p.Paid() && p.Seat == o.Seat && p.End().After(p.StartsAt) && o.StartsAt.Before(p.End()) && p.StartsAt.Before(o.End()) {
				b.t.Errorf("orders %d and %d are up in one place at once: %v to %v, %v to %v", o.ID, p.ID, o.StartsAt, o.End(), p.StartsAt, p.End())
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

// In one place one at a time, in the order paid, and each ends on its date.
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
		if o := b.up(c.now); o.ID != c.want {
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
	b.told("1 paid", "1 replaced", "2 paid")

	if o := b.Orders[1]; !IsSecured(o, at(17.4)) || IsSecured(o, at(17.5)) {
		t.Error("it is secured for its seven days and no longer")
	}

	if got := b.free(Week, at(11)); !got.Equal(at(17.5)) {
		t.Errorf("the next one starts %v", got)
	}
}

// Of two that pay for a secured week the second waits for the first one's end.
func TestOneSecuredWeekAtATime(t *testing.T) {
	b := newBook(t)
	one, two, three := b.order(Secured), b.order(Secured), b.order(Week)

	b.pay(one, KindSlot, 102900, t0)

	if got := b.free(Secured, at(2)); !got.Equal(at(7)) {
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
	b.told("1 paid", "2 paid", "3 paid", "1 replaced", "2 moved", "3 moved", "4 paid")

	if p := b.Payments[1]; !p.From.Equal(at(9)) || !p.To.Equal(at(16)) {
		t.Errorf("the payment is for %v to %v", p.From, p.To)
	}

	// Taken down before it starts, all of it is owed.
	b.keep(Stop(b.all(), a, Stopped, at(3)))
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
	b.told("1 paid", "1 twice", "2 late", "3 late")
}

// A sign that is taken down for a reason of ours pays back what is unused of
// both payments, one that broke the rules nothing.
func TestTakingASignDown(t *testing.T) {
	for _, why := range []string{Stopped, Broke} {
		b := newBook(t)
		month := b.order(Month)

		b.pay(month, KindSlot, 9900, t0)
		b.pay(month, KindSecure, 100000, at(1))
		b.keep(Stop(b.all(), month, why, at(3)))

		if why == Stopped {
			b.owed("1 stopped 27/30 8910", "1 stopped 5/7 71429")
		} else {
			b.owed()
		}

		if b.up(at(3)).ID != 0 {
			t.Error("the sign is still up")
		}

		if c := Stop(b.all(), month, why, at(4)); len(c.Orders)+len(c.Refunds) != 0 {
			t.Error("it is taken down twice")
		}

		// The slot is open at once, also for a secured week.
		if got := b.free(Secured, at(3)); !got.Equal(at(3)) {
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

	if c := Stop(b.all(), week, Stopped, at(1)); len(c.Refunds) != 0 {
		t.Errorf("owed %+v", c.Refunds)
	}
}

// Whatever is bought in whatever order, no two signs are up at once in a place.
func TestManyOrdersNeverOverlap(t *testing.T) {
	lengths := []string{Week, Secured, Month, Secured, Week, Month, Secured}

	for seed := range 400 {
		b := newBook(t)
		if seed%2 == 1 {
			b = three(t)
		}

		now := t0
		n := seed

		for range 12 {
			n = (n*1103515245 + 12345) & 0x7fffffff
			id := b.order(lengths[n>>8%len(lengths)%len(lengths)])
			b.pay(id, KindSlot, 1000, now)

			if up := b.up(now); up.ID != 0 && n>>4%3 == 0 {
				b.pay(up.ID, KindSecure, 1000, now)
			}

			if n>>5%7 == 0 {
				b.keep(Stop(b.all(), id, Stopped, now))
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
		b.keep(Pay(b.all(), b.Payments[0], told, t0))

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
	b.keep(Stop(b.all(), a, Stopped, at(3)))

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
	b.keep(Stop(b.all(), up, Stopped, at(10)))
	b.pay(late, KindSlot, 2900, at(11))
	b.is(two, at(30), at(60))
	b.is(late, at(11), at(18))
}

// Whatever is bought or taken down, only a secured week makes the dates of a
// sign later than they were.
func TestOnlyASecuredWeekMakesDatesLater(t *testing.T) {
	lengths := []string{Week, Secured, Month, Week, Month}

	for seed := range 600 {
		b := newBook(t)
		if seed%2 == 1 {
			b = three(t)
		}

		now := t0
		n := seed

		for range 14 {
			n = (n*1103515245 + 12345) & 0x7fffffff
			before := slices.Clone(b.Orders)
			id := b.order(lengths[n>>8%len(lengths)])
			secured := b.Orders[id-1].Length == Secured

			if n>>5%4 == 0 && len(before) > 0 {
				b.keep(Stop(b.all(), before[n>>11%len(before)].ID, Stopped, now))
				secured = false
			} else {
				b.pay(id, KindSlot, 1000, now)
			}

			if up := b.up(now); up.ID != 0 && n>>4%3 == 0 {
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

// What a check of the website does to a sign, hour by hour.
func TestWhatAFailedCheckDoes(t *testing.T) {
	closed, refused, unsure := problem(Closed, "closed"), problem(Refused, "refused"), problem(Unsure, "unsure")
	o := store.SponsorOrder{StartsAt: t0, EndsAt: at(30), CheckedAt: t0}

	look := func(hours int, p *Problem, wantMail string, wantOver, wantDark bool) {
		t.Helper()

		var (
			mail string
			over bool
		)

		o, mail, over = Looked(o, p, t0.Add(time.Duration(hours)*time.Hour))
		if mail != wantMail || over != wantOver || !o.DarkAt.IsZero() != wantDark {
			t.Errorf("hour %d: mail %q, over %v, dark %v", hours, mail, over, !o.DarkAt.IsZero())
		}
	}

	look(24, closed, "", false, false)
	look(25, unsure, "", false, false)
	look(26, closed, "closed", false, false)
	look(27, unsure, "", false, false)
	look(28, closed, "closed", false, false) // which the store owes once
	look(48, closed, "dark", false, true)
	look(49, closed, "", false, true)
	look(50, unsure, "", false, true)
	look(51, nil, "back", false, false)
	look(52, nil, "", false, false)
	look(75, refused, "dark", false, true)
	look(76, closed, "", false, true)
	look(75+72, refused, "", true, true)
}

// A secured week that is off before it began ends nobody's sign.
func TestAWeekThatIsOffGivesThePlaceBack(t *testing.T) {
	b := newBook(t)
	up, one, two := b.order(Month), b.order(Secured), b.order(Secured)

	b.pay(up, KindSlot, 9900, t0)
	b.pay(up, KindSecure, 100000, t0)
	b.pay(one, KindSlot, 102900, at(1))
	b.is(one, at(7), at(14))

	if o := b.Orders[up-1]; !o.CutAt.Equal(at(7)) || len(b.Refunds) != 1 || !b.Refunds[0].NextAt.Equal(at(7)) {
		t.Fatalf("it makes room on day 7, and is paid back then: %v, %+v", o.CutAt, b.Refunds)
	}

	b.keep(Stop(b.all(), one, Undone, at(2)))

	if o := b.Orders[up-1]; !o.CutAt.IsZero() || o.CutWhy != "" {
		t.Errorf("it is still to go: %v %q", o.CutAt, o.CutWhy)
	}

	if len(b.Refunds) != 1 || b.Refunds[0].OrderID != one {
		t.Errorf("owed: %+v", b.Refunds)
	}

	// Once the money is on its way it stays as it is.
	b.pay(two, KindSlot, 102900, at(3))

	for i := range b.Refunds {
		b.Refunds[i].State = store.RefundSent
	}

	b.keep(Stop(b.all(), two, Unfit, at(4)))

	if o := b.Orders[up-1]; !o.CutAt.Equal(at(7)) {
		t.Errorf("a sign that was paid back is up again: %v", o.CutAt)
	}
}

func TestWhenAWebsiteIsLookedAt(t *testing.T) {
	for name, c := range map[string]struct {
		o    store.SponsorOrder
		want bool
	}{
		"an hour ago":                {store.SponsorOrder{StartsAt: t0, CheckedAt: at(1).Add(-time.Hour)}, false},
		"a day ago":                  {store.SponsorOrder{StartsAt: t0, CheckedAt: t0}, true},
		"never":                      {store.SponsorOrder{StartsAt: t0}, true},
		"an hour ago, and it failed": {store.SponsorOrder{StartsAt: t0, CheckedAt: at(1).Add(-time.Hour), FailedAt: t0}, true},
		"goes up within the hour":    {store.SponsorOrder{StartsAt: at(1).Add(40 * time.Minute), CheckedAt: at(1).Add(-2 * time.Hour)}, true},
		"goes up later":              {store.SponsorOrder{StartsAt: at(1).Add(3 * time.Hour), CheckedAt: at(1).Add(-2 * time.Hour)}, false},
	} {
		if got := CheckDue(c.o, at(1)); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Looks that could not tell are counted: the operators hear of two in a row, and
// after three the sign is dark until a look passes, and its sponsor hears of it.
// After three dark days it is over.
func TestLooksThatCannotTell(t *testing.T) {
	closed, unsure := problem(Closed, "closed"), problem(Unsure, "unsure")
	o := store.SponsorOrder{StartsAt: t0, EndsAt: at(30), CheckedAt: t0}

	look := func(hours int, p *Problem, wantMail string, wantOver, wantDark bool) {
		t.Helper()

		var (
			mail string
			over bool
		)

		o, mail, over = Looked(o, p, t0.Add(time.Duration(hours)*time.Hour))
		if mail != wantMail || over != wantOver || IsDark(o) != wantDark {
			t.Errorf("hour %d: mail %q, over %v, dark %v", hours, mail, over, IsDark(o))
		}
	}

	look(24, unsure, "", false, false)
	look(25, unsure, "unsure", false, false)
	look(26, nil, "", false, false)
	look(27, unsure, "", false, false)
	look(28, unsure, "unsure", false, false)
	look(29, unsure, "dark", false, true)
	look(30, unsure, "", false, true)
	// An answer that is no pass leaves it dark, and says why it fails.
	look(31, closed, "dark", false, true)
	look(32, closed, "", false, true)
	look(33, nil, "back", false, false)

	look(40, unsure, "", false, false)
	look(41, unsure, "unsure", false, false)
	look(42, unsure, "dark", false, true)
	look(42+71, unsure, "", false, true)
	look(42+72, unsure, "", true, true)

	if o.Unsure != UnsureDark || !CheckDue(store.SponsorOrder{Unsure: 1, CheckedAt: t0}, at(0.1)) {
		t.Errorf("%+v", o)
	}
}

// A sign that is dark for its website is over after three dark days, also when
// the look that comes then could not tell.
func TestADarkSignIsOverWhateverTheLookSays(t *testing.T) {
	o := store.SponsorOrder{StartsAt: t0, EndsAt: at(30), CheckedAt: t0}
	o, _, _ = Looked(o, problem(Refused, "refused"), at(1))

	if _, _, over := Looked(o, problem(Unsure, "unsure"), at(3.9)); over {
		t.Error("over too soon")
	}

	if _, _, over := Looked(o, problem(Unsure, "unsure"), at(4)); !over {
		t.Error("it stays dark for good")
	}
}

// The dark days are paid back when we could not check the website, and not when
// the website failed.
func TestDarkDaysWeCouldNotCheckArePaidBack(t *testing.T) {
	for unsure, want := range map[int]int{UnsureDark: 9900 * 29 / 30, 0: 9900 * 26 / 30} {
		b := newBook(t)
		id := b.order(Month)
		b.pay(id, KindSlot, 9900, t0)
		b.Orders[id-1].DarkAt, b.Orders[id-1].Unsure = at(1), unsure

		b.keep(Stop(b.SponsorBook, id, Unfit, at(4)))

		if len(b.Refunds) != 1 || b.Refunds[0].Amount != want {
			t.Errorf("after %d looks: %+v, want %d", unsure, b.Refunds, want)
		}
	}
}

func (b *book) seats(want ...int) {
	b.t.Helper()

	for i, seat := range want {
		if o := b.Orders[i]; o.Seat != seat {
			b.t.Errorf("order %d has place %d, want %d", o.ID, o.Seat, seat)
		}
	}
}

// Three signs are lit at once, each for its whole time. The fourth starts when
// the first place is free, whoever has it.
func TestThreeSignsAtOnce(t *testing.T) {
	b := three(t)
	one, two, last, next, then := b.order(Month), b.order(Week), b.order(Month), b.order(Week), b.order(Week)

	b.pay(one, KindSlot, 9900, t0)
	b.pay(two, KindSlot, 2900, at(1))

	if got := b.free(Month, at(2)); !got.Equal(at(2)) {
		t.Errorf("with two up the page says %v", got)
	}

	b.pay(last, KindSlot, 9900, at(2))
	b.pay(next, KindSlot, 2900, at(3))
	b.pay(then, KindSlot, 2900, at(3))
	b.is(one, t0, at(30))
	b.is(two, at(1), at(8))
	b.is(last, at(2), at(32))
	b.is(next, at(8), at(15))
	b.is(then, at(15), at(22))
	b.seats(0, 1, 2, 1, 1)
	b.owed()

	if lit := Lit(b.Orders, at(9)); len(lit) != 3 || lit[0].ID != one || lit[1].ID != next || lit[2].ID != last {
		t.Errorf("lit: %+v", lit)
	}
}

// A secured week takes nobody's place while one is free. With all of them taken
// it is that of the sponsor with the fewest days left who isn't secured.
func TestWhomASecuredWeekReplaces(t *testing.T) {
	b := three(t)
	month, short, safe, rich := b.order(Month), b.order(Month), b.order(Week), b.order(Secured)
	last := b.order(Secured)

	b.pay(short, KindSlot, 9900, t0)
	b.pay(month, KindSlot, 9900, at(4))
	b.pay(safe, KindSlot, 2900, at(5))
	b.pay(safe, KindSecure, 100000, at(5)) // the fewest days left, but secured
	b.pay(rich, KindSlot, 102900, at(6))
	b.is(safe, at(5), at(12))
	b.is(month, at(4), at(34))
	b.is(short, t0, at(6))
	b.is(rich, at(6), at(13))
	b.owed("2 replaced 24/30 7920")

	// The next one has the only sign left that isn't secured.
	b.pay(last, KindSlot, 102900, at(7))
	b.is(month, at(4), at(7))
	b.is(last, at(7), at(14))
	b.owed("2 replaced 24/30 7920", "1 replaced 27/30 8910")

	// All three are secured: the next one waits for the first of them, and an
	// ordinary one too.
	for _, length := range []string{Secured, Week} {
		if got := b.free(length, at(8)); !got.Equal(at(12)) {
			t.Errorf("the next %s starts %v", length, got)
		}
	}

	c := three(t)
	month, rich = c.order(Month), c.order(Secured)
	c.pay(month, KindSlot, 9900, t0)
	c.pay(rich, KindSlot, 102900, at(1))
	c.is(month, t0, at(30))
	c.is(rich, at(1), at(8))
	c.owed()
}

// An order that waits goes to another place when a secured week takes its days
// and that is sooner. One that is free on the same day costs it nothing.
func TestAWaitingOrderFindsAnotherPlace(t *testing.T) {
	b := three(t)
	a, c, d, wait, rich := b.order(Week), b.order(Month), b.order(Month), b.order(Week), b.order(Secured)

	b.pay(a, KindSlot, 2900, t0)
	b.pay(c, KindSlot, 9900, t0)
	b.pay(d, KindSlot, 9900, t0)
	b.pay(wait, KindSlot, 2900, at(1))
	b.is(wait, at(7), at(14))
	b.keep(Stop(b.all(), c, Stopped, at(2)))
	b.keep(Stop(b.all(), d, Stopped, at(2)))

	// Two places are free, so the week takes one of those and moves nobody.
	b.pay(rich, KindSlot, 102900, at(3))
	b.is(wait, at(7), at(14))
	b.is(a, t0, at(7))
	b.seats(0, 1, 2, 0, 1)

	b = three(t)
	a, c, d, wait, rich = b.order(Week), b.order(Month), b.order(Month), b.order(Week), b.order(Secured)
	x := b.order(Secured)
	b.pay(a, KindSlot, 2900, t0)
	b.pay(c, KindSlot, 9900, t0)
	b.pay(d, KindSlot, 9900, at(1))
	b.pay(wait, KindSlot, 2900, at(1))
	b.pay(rich, KindSlot, 102900, at(2)) // in the first place, till 9
	b.is(a, t0, at(2))
	b.is(wait, at(9), at(16))
	b.keep(Stop(b.all(), c, Stopped, at(3)))
	b.keep(Stop(b.all(), d, Stopped, at(3)))
	b.pay(x, KindSlot, 102900, at(4))
	b.is(wait, at(9), at(16))
	b.told("1 paid", "2 paid", "3 paid", "4 paid", "1 replaced", "4 moved", "5 paid", "2 stopped", "3 stopped", "6 paid")
}

// Taking one sign down, or back, touches nobody in another place.
func TestStoppingOneSignLeavesTheOthers(t *testing.T) {
	for _, why := range []string{Stopped, Broke, Unfit} {
		b := three(t)
		one, two, last := b.order(Month), b.order(Month), b.order(Month)
		b.pay(one, KindSlot, 9900, t0)
		b.pay(two, KindSlot, 9900, t0)
		b.pay(last, KindSlot, 9900, t0)
		b.keep(Stop(b.all(), two, why, at(10)))
		b.is(one, t0, at(30))
		b.is(last, t0, at(30))
		b.is(two, t0, at(10))
		b.seats(0, 1, 2)

		if got := b.free(Month, at(10)); !got.Equal(at(10)) {
			t.Errorf("%s: its place is free %v", why, got)
		}

		if lit := Lit(b.Orders, at(11)); len(lit) != 2 || lit[0].Seat != 0 || lit[1].Seat != 2 {
			t.Errorf("%s: lit %+v", why, lit)
		}
	}
}

// A secured week that waits is off: only the sign that was to go for it stays,
// whatever another place did at the same moment.
func TestAWeekThatIsOffGivesBackItsOwnPlace(t *testing.T) {
	b := three(t)

	for range Seats {
		id := b.order(Month)
		b.pay(id, KindSlot, 9900, t0)
		b.pay(id, KindSecure, 100000, t0)
	}

	one, two := b.order(Secured), b.order(Secured)
	b.pay(one, KindSlot, 102900, at(1))
	b.pay(two, KindSlot, 102900, at(1))
	b.is(one, at(7), at(14))
	b.is(two, at(7), at(14))

	if b.Orders[one-1].Seat == b.Orders[two-1].Seat {
		t.Fatal("both weeks have one place")
	}

	b.keep(Stop(b.all(), one, Undone, at(2)))

	for _, o := range b.Orders[:Seats] {
		want := at(30)
		if o.Seat == b.Orders[two-1].Seat {
			want = at(7)
		}

		if !o.End().Equal(want) {
			t.Errorf("order %d in place %d ends %v, want %v", o.ID, o.Seat, o.End(), want)
		}
	}

	b.sound()
}

// One website has one place at a time: what is bought again for it starts after
// what is paid for already, though a place is free.
func TestOneWebsiteHasOnePlace(t *testing.T) {
	b := three(t)
	first, other, again, rich := b.order(Week), b.order(Week), b.order(Month), b.order(Secured)
	for id, site := range map[uint64]string{first: "https://acme.co.uk/", other: "https://beta.co.uk", again: "https://shop.acme.co.uk/x", rich: "https://acme.co.uk"} {
		b.Orders[id-1].URL = site
	}

	b.pay(first, KindSlot, 2900, t0)
	b.pay(other, KindSlot, 2900, at(1))

	if got := FreeFor(b.Orders, b.Orders[again-1], at(2)); !got.Equal(at(7)) {
		t.Errorf("its page says %v", got)
	}

	b.pay(again, KindSlot, 9900, at(2))
	b.pay(rich, KindSlot, 102900, at(3))
	b.is(first, t0, at(7))
	b.is(other, at(1), at(8))
	b.is(again, at(7), at(37))
	b.is(rich, at(37), at(44))
	b.owed()

	if !FollowsOwn(b.Orders, b.Orders[again-1]) || FollowsOwn(b.Orders, b.Orders[other-1]) {
		t.Error("which of them follows a sign of its own")
	}
}

// A secured week waits for a place, and one comes free before its date: it goes
// there, and nobody's sign ends for it.
func TestNobodyMakesRoomWhileThereIsSome(t *testing.T) {
	b := three(t)

	for range Seats {
		id := b.order(Month)
		b.pay(id, KindSlot, 9900, t0)
		b.pay(id, KindSecure, 100000, t0)
	}

	rich := b.order(Secured)
	b.pay(rich, KindSlot, 102900, at(1))
	b.is(rich, at(7), at(14))

	victim, free := b.Orders[rich-1].Seat, (b.Orders[rich-1].Seat+1)%Seats
	b.is(uint64(victim+1), t0, at(7))
	b.keep(Stop(b.all(), uint64(free+1), Stopped, at(2)))
	b.sound()
	b.is(uint64(victim+1), t0, at(30))
	b.is(rich, at(7), at(14))

	if got := b.Orders[rich-1].Seat; got != free {
		t.Errorf("the week is in place %d, want %d", got, free)
	}

	for _, r := range b.Refunds {
		if r.Why == Replaced {
			t.Errorf("owed for a sign that stays: %+v", r)
		}
	}

	if n := FreeNow(b.Orders, at(2)); n != 0 {
		t.Errorf("%d places are free for a week, though one is booked from day 7", n)
	}

	if n := FreeNow(b.Orders, at(14)); n != 1 {
		t.Errorf("%d places are free after it, want 1", n)
	}
}

// A sign that waits and is pushed back never lands on the days its website has
// in another place.
func TestAPushedBackSignKeepsToOnePlace(t *testing.T) {
	b := three(t)
	paid := func(site string, seat int, from, to, secured float64) uint64 {
		id := b.order(Week)
		o := &b.Orders[id-1]
		o.URL, o.Seat, o.StartsAt, o.EndsAt = site, seat, at(from), at(to)

		if secured > 0 {
			o.SecuredFrom, o.SecuredTo = at(from), at(secured)
		}

		return id
	}

	paid("https://x.com", 0, -1, 7, 3)
	first := paid("https://a.com", 0, 7, 14, 0)
	paid("https://y.com", 1, -1, 14, 14)
	second := paid("https://a.com", 1, 14, 21, 0)
	paid("https://z.com", 2, -1, 999, 999)

	week := b.order(Secured)
	b.Orders[week-1].URL = "https://d.com"
	b.pay(week, KindSlot, 1000, t0)

	b.is(week, at(3), at(10))
	b.is(second, at(14), at(21))
	b.is(first, at(21), at(28))
}

// A sign that was to make room stays cut when its website has bought the same
// days again meanwhile, so that it never has two places.
func TestASignBoughtAgainDoesNotComeBack(t *testing.T) {
	b := three(t)
	buy := func(site, length string, now time.Time) uint64 {
		id := b.order(length)
		b.Orders[id-1].URL = site
		b.pay(id, KindSlot, 1000, now)

		return id
	}

	a := buy("https://a.com", Month, t0)
	for _, id := range []uint64{a, buy("https://b.com", Month, at(0.1)), buy("https://c.com", Month, at(0.1))} {
		b.pay(id, KindSecure, 1000, at(0.1))
	}

	week := buy("https://d.com", Secured, at(1))
	cut := b.Orders[a-1].CutAt
	again := buy("https://a.com", Secured, at(2))

	if b.Orders[week-1].Seat != b.Orders[a-1].Seat || cut.IsZero() || b.Orders[again-1].Seat == b.Orders[a-1].Seat {
		t.Fatalf("not the case that is meant: %+v", b.Orders)
	}

	b.keep(Stop(b.all(), week, Undone, at(3)))

	if !b.Orders[a-1].CutAt.Equal(cut) {
		t.Errorf("a.com came back beside what it bought: %+v", b.Orders)
	}
}

// Of places that are free at the same time an order takes the one that was empty
// for the shortest time before it, so that the empty one stays whole.
func TestATiedStartLeavesTheEmptyPlaceWhole(t *testing.T) {
	b := three(t)
	buy := func(site, length string, day float64) uint64 {
		id := b.order(length)
		b.Orders[id-1].URL = "https://" + site + ".com"
		b.pay(id, KindSlot, 1000, at(day))

		return id
	}

	buy("b", Week, 0)
	buy("a", Month, 1)
	buy("c", Month, 1)
	again := buy("a", Month, 2)
	last := buy("d", Month, 8)

	b.is(again, at(31), at(61))
	b.is(last, at(8), at(38))
}

// A sign that was to make room on a later day can be cut again for an earlier
// one. The days between are owed too, and what waited for the later day is due
// with them.
func TestASignCutTwiceIsOwedOnceForEachDay(t *testing.T) {
	b := three(t)
	paid := func(site string, seat int, from, to, secured float64) uint64 {
		id := b.order(Month)
		o := &b.Orders[id-1]
		o.URL, o.Seat, o.StartsAt, o.EndsAt = site, seat, at(from), at(to)

		if secured > 0 {
			o.SecuredFrom, o.SecuredTo = at(from), at(secured)
		}

		b.Payments = append(b.Payments, store.SponsorPayment{ID: uint64(len(b.Payments) + 1), OrderID: id, Kind: KindSlot, Total: 3000, Currency: "USD",
			PaidAt: t0, From: at(from), To: at(to)})

		return id
	}
	week := func(site string, now time.Time) uint64 {
		id := b.order(Secured)
		b.Orders[id-1].URL = site
		b.pay(id, KindSlot, 1000, now)

		return id
	}

	cut := paid("https://a.com", 0, 0, 30, 0)
	paid("https://b.com", 1, 0, 30, 9)
	paid("https://c.com", 2, 0, 30, 9)

	b.Orders[cut-1].SecuredFrom, b.Orders[cut-1].SecuredTo = at(0), at(9)
	first := week("https://d.com", t0)
	b.is(first, at(9), at(16))
	b.owed("1 replaced 21/30 2100")

	b.Orders[cut-1].SecuredFrom, b.Orders[cut-1].SecuredTo = time.Time{}, time.Time{}
	second := week("https://e.com", at(1))
	b.is(second, at(1), at(8))
	b.owed("1 replaced 21/30 2100", "1 replaced 8/30 800")

	for _, r := range b.Refunds {
		if r.NextAt.After(at(1)) {
			t.Errorf("a part waits for %v", r.NextAt)
		}
	}
}

// Of two weeks that a sign was to make room for, each gives back what it took
// when it is taken back, whichever goes first.
func TestAWeekThatIsOffGivesBackWhatItTook(t *testing.T) {
	for _, laterFirst := range []bool{true, false} {
		b := three(t)

		for seat, site := range []string{"https://a.com", "https://b.com", "https://c.com"} {
			id := b.order(Month)
			o := &b.Orders[id-1]
			o.URL, o.Seat, o.StartsAt, o.EndsAt, o.SecuredFrom, o.SecuredTo = site, seat, t0, at(30), t0, at(12)
			b.Payments = append(b.Payments, store.SponsorPayment{ID: id, OrderID: id, Kind: KindSlot, Total: 3000, Currency: "USD", PaidAt: t0, From: t0, To: at(30)})
		}

		week := func(site string, now time.Time) uint64 {
			id := b.order(Secured)
			b.Orders[id-1].URL = site
			b.pay(id, KindSlot, 1000, now)

			return id
		}

		first := week("https://d.com", t0)
		cut := slices.IndexFunc(b.Orders, func(o store.SponsorOrder) bool { return o.ID != first && o.Seat == b.Orders[first-1].Seat })
		id := b.Orders[cut].ID

		b.Orders[cut].SecuredTo = at(3)
		second := week("https://e.com", at(1))
		b.is(first, at(12), at(19))
		b.is(second, at(3), at(10))
		b.is(id, t0, at(3))

		if b.sound(); laterFirst {
			b.keep(Stop(b.all(), second, Undone, at(2)))
			b.is(id, t0, at(12))
			b.sound()
			b.keep(Stop(b.all(), first, Undone, at(2)))
		} else {
			b.keep(Stop(b.all(), first, Undone, at(2)))
			b.is(id, t0, at(3))
			b.keep(Stop(b.all(), second, Undone, at(2)))
		}

		b.is(id, t0, at(30))
		b.sound()

		for _, r := range b.Refunds {
			if r.OrderID == id {
				t.Errorf("owed for a sign that stays: %+v", r)
			}
		}
	}
}

// Somebody who asks again, on a server whose clock is behind, takes nothing down
// a second time.
func TestASignIsTakenDownOnce(t *testing.T) {
	b := newBook(t)
	id := b.order(Month)
	b.pay(id, KindSlot, 3000, t0)
	b.keep(Stop(b.all(), id, Stopped, at(3)))

	if c := Stop(b.all(), id, Unfit, at(1)); len(c.Orders)+len(c.Refunds)+len(c.Mails) != 0 {
		t.Errorf("again: %+v", c)
	}
}
