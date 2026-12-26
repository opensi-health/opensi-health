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
	Unfit    = "site"   // it was dark for its website, or for looks, for too long
	Undone   = "undone" // its sponsor took it back before it went up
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
// owed back unless an operator says that it broke the rules.
func Stop(b store.SponsorBook, id uint64, why string, now time.Time) store.SponsorChange {
	c := &change{book: b, now: now}

	i := slices.IndexFunc(b.Orders, func(o store.SponsorOrder) bool { return o.ID == id })
	if i < 0 || !b.Orders[i].Paid() || !b.Orders[i].End().After(now) {
		return store.SponsorChange{}
	}

	o := b.Orders[i]
	c.cut(o, now, why, why != Broke)

	if o.Length == Secured && o.StartsAt.After(now) {
		c.keep(o)
	}

	return c.out
}

// keep lets a sign that was to make room for a week stay, when that week is off
// before it began: nobody can end another's sign for nothing. It needs that no
// money went back yet, and that nobody was given its days meanwhile.
func (c *change) keep(week store.SponsorOrder) {
	for _, o := range c.book.Orders {
		if o.CutWhy != Replaced || !o.CutAt.Equal(week.StartsAt) || !o.EndsAt.After(c.now) {
			continue
		}

		if slices.ContainsFunc(c.book.Orders, func(k store.SponsorOrder) bool {
			return k.ID != o.ID && k.ID != week.ID && k.Paid() && k.StartsAt.Before(o.EndsAt) && k.End().After(o.CutAt)
		}) {
			continue
		}

		var back []uint64

		sent := false

		for _, r := range c.book.Refunds {
			if r.OrderID == o.ID && r.Why == Replaced {
				back, sent = append(back, r.ID), sent || r.State != store.RefundOwed || r.Tries > 0
			}
		}

		if sent {
			continue
		}

		o.CutAt, o.CutWhy = time.Time{}, ""
		c.out.Orders = append(c.out.Orders, o)
		c.out.Dropped = append(c.out.Dropped, back...)
		c.mail(o.ID, "kept")
	}
}

type change struct {
	book store.SponsorBook
	now  time.Time
	out  store.SponsorChange
}

func (c *change) mail(order uint64, kind string) {
	c.out.Mails = append(c.out.Mails, store.SponsorMail{OrderID: order, Kind: kind})
}

// RefundBy is how long after a payment its refund goes out at the latest: two
// days before Dodo Payments takes none any more.
const RefundBy = 28 * day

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

	// The operators hear of a sign that nobody has looked at.
	if o.StartsAt.After(c.now) {
		c.mail(o.ID, "sold")
	} else {
		c.mail(o.ID, "lit")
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

		// Days that were dark while we could not check the website are unused.
		since := at
		if why == Unfit && o.Unsure >= UnsureDark && !o.DarkAt.IsZero() {
			since = o.DarkAt
		}

		from := p.From
		if since.After(from) {
			from = since
		}

		n := len(c.out.Refunds)
		c.owe(p, why, DaysLeft(from, p.To), max(1, DaysLeft(p.From, p.To)))

		// The money waits for the day itself: until then the week that ends this
		// sign can still be off.
		if len(c.out.Refunds) > n && at.After(c.now) {
			c.out.Refunds[n].NextAt = earlier(at, p.PaidAt.Add(RefundBy))
		}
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

// How long a sign stays when its website fails our checks. The days run on, and
// what is left at the end is paid back.
const (
	// Patience is how long a website may be closed before its sign goes dark. One
	// that can't have the sign loses its light at once.
	Patience = day
	// Warn is how long it may be closed before its sponsor hears of it.
	Warn = 2 * time.Hour
	// Darkness is how long a sign may be dark for that before it is over.
	Darkness = 3 * day
)

// Looks that end with no answer say nothing of a website. After so many in a row
// the operators hear of it, and after so many the sign is dark until a look
// passes: what can't be checked is not shown. It is over after the same
// Darkness, and as that may be our fault the dark days are paid back too.
const (
	UnsureTell = 2
	UnsureDark = 3
)

// IsDark reports whether the sign of an order is dark for what its website did,
// or for looks that could not tell.
func IsDark(o store.SponsorOrder) bool { return !o.DarkAt.IsZero() || o.Unsure >= UnsureDark }

// Looked is what a check of a sponsor's website does to an order. mail is what
// its sponsor is told, "" for nothing, and over says that the sign is to be
// stopped. p is nil for a check that passed.
func Looked(o store.SponsorOrder, p *Problem, now time.Time) (_ store.SponsorOrder, mail string, over bool) {
	o.CheckedAt = now

	switch {
	case p != nil && p.Fault == Unsure:
		// Nothing is known of the website, so no failure starts.
		if o.Unsure < UnsureDark {
			if o.Unsure++; o.Unsure == UnsureTell {
				mail = "unsure"
			}
		}

		if o.Unsure >= UnsureDark && o.DarkAt.IsZero() {
			o.DarkAt, mail = now, "dark"
		}

		// A sign that is dark already is over in its time, whatever this look says.
		return o, mail, !o.DarkAt.IsZero() && now.Sub(o.DarkAt) >= Darkness
	case p == nil:
		if !o.DarkAt.IsZero() {
			mail = "back"
		}

		o.FailedAt, o.DarkAt, o.FailedWhy, o.Unsure = time.Time{}, time.Time{}, "", 0

		return o, mail, false
	}

	// An answer ends a row of looks without one, but a sign that is dark for them
	// waits for a look that passes.
	if o.Unsure < UnsureDark {
		o.Unsure = 0
	}

	first := o.FailedAt.IsZero()
	if first {
		o.FailedAt = now
	}

	o.FailedWhy = string([]rune(p.Text)[:min(400, len([]rune(p.Text)))])

	switch {
	case !o.DarkAt.IsZero():
		// A sign that was dark for looks that could not tell now hears why its
		// website fails.
		if over = now.Sub(o.DarkAt) >= Darkness; first && !over {
			mail = "dark"
		}

		return o, mail, over
	case p.Fault == Refused || now.Sub(o.FailedAt) >= Patience:
		o.DarkAt = now

		return o, "dark", false
	case now.Sub(o.FailedAt) >= Warn: // the store owes it once per failure
		return o, "closed", false
	}

	return o, "", false
}

// CheckDue reports whether the website of an order that is up or to come is to
// be looked at now: once a day, once more in the hour before it goes up, and
// every hour while it fails or can't be checked.
func CheckDue(o store.SponsorOrder, now time.Time) bool {
	since := now.Sub(o.CheckedAt)

	return since >= day || since >= time.Hour && (!o.FailedAt.IsZero() || o.Unsure > 0 || o.StartsAt.After(now) && o.StartsAt.Sub(now) <= time.Hour)
}
