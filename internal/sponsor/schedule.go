// Package sponsor keeps the rules of the one sponsor's sign: who has it when,
// what a payment buys, what is owed back when a sign goes dark early, and what
// becomes of a logo that someone sends.
//
// Nothing here reads a status or changes one.
package sponsor

import (
	"slices"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// The lengths there are. None is longer than the 30 days in which Dodo Payments
// takes a refund.
const (
	Week    = "week"
	Month   = "month"
	Secured = "secured"
)

// What a checkout is for: a length of time, or securing days that are paid for
// already.
const (
	KindSlot   = "slot"
	KindSecure = "secure"
)

// Why a sign goes dark early, and why money is owed back. The last three are a
// payment that bought nothing: a second one for the same days, one that came
// when there was nothing left to pay for, and one of another sum than we asked.
const (
	Replaced = "replaced"
	Stopped  = "stopped"
	Broke    = "broke"
	Twice    = "twice"
	Late     = "late"
	Short    = "short"
)

const day = 24 * time.Hour

// SecuredDays is how long nobody can take a secured sign.
const SecuredDays = 7

// Days is how long a length is. An unknown one has none.
func Days(length string) int {
	switch length {
	case Week:
		return 7
	case Month:
		return 30
	case Secured:
		return SecuredDays
	}

	return 0
}

// Price is what a length costs, in whole units of the currency.
func Price(c store.SponsorSettings, length string) int {
	switch length {
	case Week:
		return c.Week
	case Month:
		return c.Month
	case Secured:
		return c.Week + c.Secure
	}

	return 0
}

// Up is the sponsor whose sign is lit, if there is one.
func Up(orders []store.SponsorOrder, now time.Time) (store.SponsorOrder, bool) {
	for _, o := range orders {
		if o.Paid() && !o.StartsAt.After(now) && o.End().After(now) {
			return o, true
		}
	}

	return store.SponsorOrder{}, false
}

// IsSecured reports whether nobody can take the sign from this sponsor now.
func IsSecured(o store.SponsorOrder, now time.Time) bool {
	return !o.SecuredTo.IsZero() && !o.SecuredFrom.After(now) && o.SecuredTo.After(now) && o.End().After(now)
}

type span struct{ from, to time.Time }

// free is the first time from now on that nothing in taken touches for so many
// days.
func free(taken []span, now time.Time, days int) time.Time {
	slices.SortFunc(taken, func(a, b span) int { return a.from.Compare(b.from) })

	at := now
	for _, s := range taken {
		if !s.to.After(at) || !s.to.After(s.from) {
			continue
		}

		if !s.from.Before(at.Add(time.Duration(days) * day)) {
			break
		}

		at = s.to
	}

	return at
}

// Free is when an order of this length would start if it were paid now. A
// secured week waits only for other secured weeks: it takes the place of
// anyone else.
func Free(orders []store.SponsorOrder, length string, now time.Time) time.Time {
	return freeFor(orders, 0, length, now)
}

func freeFor(orders []store.SponsorOrder, self uint64, length string, now time.Time) time.Time {
	var taken []span

	for _, o := range orders {
		if !o.Paid() || (self != 0 && o.ID == self) {
			continue
		}

		if length != Secured {
			taken = append(taken, span{o.StartsAt, o.End()})
		} else if !o.SecuredTo.IsZero() && o.SecuredFrom.Before(o.End()) {
			taken = append(taken, span{o.SecuredFrom, earlier(o.SecuredTo, o.End())})
		}
	}

	return free(taken, now, Days(length))
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}

	return a
}

// CanSecure says until when a sponsor's own sign would be secured if they paid
// for that now: what is left of their time, a week at most. It is false when
// the sign is not up, is secured already, is to be replaced, or has less than a
// day left.
func CanSecure(orders []store.SponsorOrder, id uint64, now time.Time) (time.Time, bool) {
	up, ok := Up(orders, now)
	if !ok || up.ID != id || !up.CutAt.IsZero() || IsSecured(up, now) || up.EndsAt.Sub(now) < day {
		return time.Time{}, false
	}

	return earlier(up.EndsAt, now.Add(SecuredDays*day)), true
}

// DaysLeft counts days, a begun one as a whole one.
func DaysLeft(from, to time.Time) int {
	if !to.After(from) {
		return 0
	}

	return int((to.Sub(from) + day - 1) / day)
}

// Pay is what a payment does. It is one of the book's own payments. The same
// payment never gets here twice: the store takes each of them once. c is the
// checkout it was made on: what the buyer was told there.
func Pay(b store.SponsorBook, pay store.SponsorPayment, told store.SponsorCheckout, now time.Time) store.SponsorChange {
	c := &change{book: b, now: now}

	i := slices.IndexFunc(b.Orders, func(o store.SponsorOrder) bool { return o.ID == pay.OrderID })
	if i < 0 {
		return store.SponsorChange{}
	}

	o := b.Orders[i]

	switch {
	case pay.Currency != told.Currency || pay.Total < told.Price:
		c.owe(pay, Short, 1, 1)
	case pay.Kind == KindSecure:
		c.secure(o, pay, told)
	case o.Paid():
		c.owe(pay, Twice, 1, 1)
	case o.State != store.SponsorApproved || !b.Settings.On || Days(o.Length) == 0:
		c.owe(pay, Late, 1, 1)
	default:
		c.slot(o, pay, told)
	}

	return c.out
}

// Stop takes a sign down, or an order that has not started. Unused days are
// owed back when back is true: then we stop it for a reason of our own.
func Stop(b store.SponsorBook, id uint64, back bool, now time.Time) store.SponsorChange {
	c := &change{book: b, now: now}

	i := slices.IndexFunc(b.Orders, func(o store.SponsorOrder) bool { return o.ID == id })
	if i < 0 || !b.Orders[i].Paid() || !b.Orders[i].End().After(now) {
		return store.SponsorChange{}
	}

	o, why := b.Orders[i], Broke
	if back {
		why = Stopped
	}

	c.cut(o, now, why, back)

	return c.out
}

type change struct {
	book store.SponsorBook
	now  time.Time
	out  store.SponsorChange
}

func (c *change) mail(order uint64, kind string) {
	c.out.Mails = append(c.out.Mails, store.SponsorMail{OrderID: order, Kind: kind})
}

// owe adds what is owed back of a payment, for so many of its days.
func (c *change) owe(p store.SponsorPayment, why string, unused, of int) {
	if p.Total <= 0 || unused <= 0 {
		return
	}

	// A half is rounded up: to the one who paid.
	amount := (p.Total*unused*2 + of) / (2 * of)

	// What is owed or paid back already was for some of the same days.
	for _, r := range c.book.Refunds {
		if r.Payment == p.ID {
			amount, unused, p.Total = amount-r.Amount, unused-r.Unused, p.Total-r.Amount
		}
	}

	if amount = min(amount, p.Total); amount <= 0 || unused <= 0 {
		return
	}

	c.out.Refunds = append(c.out.Refunds, store.SponsorRefund{
		Payment: p.ID, OrderID: p.OrderID, Why: why, Unused: unused, Of: of, Amount: amount, Currency: p.Currency,
	})

	if BoughtNothing(why) {
		c.mail(p.OrderID, why)
	}

	c.mail(p.OrderID, "owed")
}

// BoughtNothing reports whether a payment is owed back whole, as one that got
// no days for its money.
func BoughtNothing(why string) bool { return why == Twice || why == Late || why == Short }

// slot gives an order its days. Where they begin later than the buyer was told,
// because another payment came first, the email says so.
func (c *change) slot(o store.SponsorOrder, pay store.SponsorPayment, told store.SponsorCheckout) {
	o.StartsAt = freeFor(c.book.Orders, o.ID, o.Length, c.now)
	o.EndsAt = o.StartsAt.Add(time.Duration(Days(o.Length)) * day)

	if o.Length == Secured {
		o.SecuredFrom, o.SecuredTo = o.StartsAt, o.EndsAt
		c.makeRoom(o)
	}

	pay.From, pay.To = o.StartsAt, o.EndsAt
	c.out.Orders = append(c.out.Orders, o)
	c.out.Payments = append(c.out.Payments, pay)

	if o.StartsAt.After(c.now) && o.StartsAt.After(told.From) {
		c.mail(o.ID, "paid_later")
	} else {
		c.mail(o.ID, "paid")
	}
}

// makeRoom clears the days of a secured week. A sign that is up by then goes
// dark when the week starts, and its unused days are owed back. The orders that
// have not started keep all their days and their place in the line, and get a
// later date where they need one.
func (c *change) makeRoom(week store.SponsorOrder) {
	taken := []span{{week.StartsAt, week.EndsAt}}

	var wait []store.SponsorOrder

	for _, o := range c.book.Orders {
		switch {
		case o.ID == week.ID || !o.Paid() || !o.End().After(o.StartsAt):
		case o.StartsAt.After(c.now) && o.SecuredTo.IsZero():
			wait = append(wait, o)
		case o.StartsAt.Before(week.EndsAt) && o.End().After(week.StartsAt):
			c.cut(o, week.StartsAt, Replaced, true)
		default:
			taken = append(taken, span{o.StartsAt, o.End()})
		}
	}

	slices.SortStableFunc(wait, func(a, b store.SponsorOrder) int { return a.StartsAt.Compare(b.StartsAt) })

	for _, o := range wait {
		was, length := o.StartsAt, o.EndsAt.Sub(o.StartsAt)
		o.StartsAt = free(taken, was, int(length/day))
		o.EndsAt = o.StartsAt.Add(length)
		taken = append(taken, span{o.StartsAt, o.EndsAt})

		if o.StartsAt.Equal(was) {
			continue
		}

		c.out.Orders = append(c.out.Orders, o)

		for _, p := range c.book.Payments {
			if p.OrderID == o.ID && p.From.Equal(was) {
				p.From, p.To = o.StartsAt, o.EndsAt
				c.out.Payments = append(c.out.Payments, p)
			}
		}

		c.mail(o.ID, "moved")
	}
}

// cut ends an order early, and counts what is owed back of each of its
// payments.
func (c *change) cut(o store.SponsorOrder, at time.Time, why string, back bool) {
	o.CutAt, o.CutWhy = at, why
	c.out.Orders = append(c.out.Orders, o)
	c.mail(o.ID, why)

	if !back {
		return
	}

	for _, p := range c.book.Payments {
		if p.OrderID != o.ID || p.To.IsZero() {
			continue
		}

		from := p.From
		if at.After(from) {
			from = at
		}

		c.owe(p, why, DaysLeft(from, p.To), max(1, DaysLeft(p.From, p.To)))
	}
}

// secure protects days that are paid for already. A payment that comes so late
// that it would protect a day less than the buyer was told buys nothing.
func (c *change) secure(o store.SponsorOrder, pay store.SponsorPayment, told store.SponsorCheckout) {
	upto, ok := CanSecure(c.book.Orders, o.ID, c.now)
	if !ok || !c.book.Settings.On || upto.Sub(c.now) <= told.To.Sub(told.From)-day {
		c.owe(pay, Late, 1, 1)
		return
	}

	o.SecuredFrom, o.SecuredTo = c.now, upto
	pay.From, pay.To = c.now, upto
	c.out.Orders = append(c.out.Orders, o)
	c.out.Payments = append(c.out.Payments, pay)
	c.mail(o.ID, "secured")
}
