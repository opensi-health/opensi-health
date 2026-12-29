// Package sponsor keeps the rules of the sponsors' signs: who has a place when,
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

// Seats is how many signs can be lit at once. Each has a place of its own, from
// 0, and an order keeps the one it starts in.
const Seats = 3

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

// Lit are the sponsors whose signs are up, by their places.
func Lit(orders []store.SponsorOrder, now time.Time) []store.SponsorOrder {
	var out []store.SponsorOrder

	for _, o := range orders {
		if o.Paid() && !o.StartsAt.After(now) && o.End().After(now) {
			out = append(out, o)
		}
	}

	slices.SortStableFunc(out, func(a, b store.SponsorOrder) int { return a.Seat - b.Seat })

	return out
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

// Free is when an order of this length would start if it were paid now: in the
// first place that is free for all of its days. A secured week waits only for
// other secured weeks. Where every place is taken it takes that of anyone else.
func Free(orders []store.SponsorOrder, length string, now time.Time) time.Time {
	return FreeFor(orders, store.SponsorOrder{Length: length}, now)
}

// FreeFor is Free for an order that is known. One website has one place at a
// time, so it starts after what is paid for that website already.
func FreeFor(orders []store.SponsorOrder, o store.SponsorOrder, now time.Time) time.Time {
	_, from := place(orders, o, now)

	return from
}

// FreeNow counts the places where a week could start now.
func FreeNow(orders []store.SponsorOrder, now time.Time) int {
	n := 0

	for i := range Seats {
		if free(spans(orders, 0, i, Week), now, Days(Week)).Equal(now) {
			n++
		}
	}

	return n
}

// OwnEnd is when the last sign that is paid for an order's website ends, the
// order itself aside. It is zero with none.
func OwnEnd(orders []store.SponsorOrder, o store.SponsorOrder) time.Time {
	var out time.Time

	for _, k := range orders {
		if k.Paid() && k.ID != o.ID && k.End().After(out) && domainOf(k.URL) != "" && domainOf(k.URL) == domainOf(o.URL) {
			out = k.End()
		}
	}

	return out
}

// FollowsOwn reports whether an order starts when another sign of its website
// ends.
func FollowsOwn(orders []store.SponsorOrder, o store.SponsorOrder) bool {
	return slices.ContainsFunc(orders, func(k store.SponsorOrder) bool {
		return k.Paid() && k.ID != o.ID && k.End().Equal(o.StartsAt) && domainOf(k.URL) != "" && domainOf(k.URL) == domainOf(o.URL)
	})
}

// sameSite reports whether two orders are for one website, which has one place
// at a time.
func sameSite(a, b store.SponsorOrder) bool {
	return domainOf(a.URL) != "" && domainOf(a.URL) == domainOf(b.URL)
}

// spans is what an order of this length can't have in a place.
func spans(orders []store.SponsorOrder, self uint64, seat int, length string) []span {
	var taken []span

	for _, o := range orders {
		if !o.Paid() || o.Seat != seat || (self != 0 && o.ID == self) {
			continue
		}

		if length != Secured {
			taken = append(taken, span{o.StartsAt, o.End()})
		} else if !o.SecuredTo.IsZero() && o.SecuredFrom.Before(o.End()) {
			taken = append(taken, span{o.SecuredFrom, earlier(o.SecuredTo, o.End())})
		}
	}

	return taken
}

// place is where and when an order starts. Of the places that are free at the
// same time a secured week gets one where nobody is up. With somebody in all of
// them it is that of the sponsor with the least time left. Of places that are
// still alike it is the one that stood empty for the shortest time before the
// start, so that the others stay whole for the next buyer.
func place(orders []store.SponsorOrder, o store.SponsorOrder, now time.Time) (seat int, from time.Time) {
	// Its own website's days come first.
	after := now
	if own := OwnEnd(orders, o); own.After(after) {
		after = own
	}

	var least, idle time.Duration

	for i := range Seats {
		at := free(spans(orders, o.ID, i, o.Length), after, Days(o.Length))

		var lost time.Duration
		if o.Length == Secured {
			lost = loss(orders, o.ID, i, at)
		}

		gap := emptyFor(orders, o.ID, i, now, at)

		if i == 0 || at.Before(from) || at.Equal(from) && (lost < least || lost == least && gap < idle) {
			seat, from, least, idle = i, at, lost, gap
		}
	}

	return seat, from
}

// emptyFor is how long a place has stood empty, counted from now on, when a
// sign would start in it then.
func emptyFor(orders []store.SponsorOrder, self uint64, seat int, now, at time.Time) time.Duration {
	since := now

	for _, o := range orders {
		if !o.Paid() || o.Seat != seat || o.ID == self || !o.StartsAt.Before(at) || !o.End().After(since) {
			continue
		}

		since = earlier(at, o.End())
	}

	return at.Sub(since)
}

// loss is what a secured week that starts then would take from others in a
// place: the time that is left of the sign that is up. Orders that would only
// get a later date count for less than any sign.
func loss(orders []store.SponsorOrder, self uint64, seat int, at time.Time) time.Duration {
	var out time.Duration

	for _, o := range orders {
		if !o.Paid() || o.Seat != seat || o.ID == self || !o.End().After(at) || !o.StartsAt.Before(at.Add(SecuredDays*day)) {
			continue
		}

		if o.StartsAt.After(at) {
			out = max(out, 1)
		} else {
			out = max(out, o.End().Sub(at)+1)
		}
	}

	return out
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
	for _, up := range Lit(orders, now) {
		if up.ID == id && up.CutAt.IsZero() && !IsSecured(up, now) && up.EndsAt.Sub(now) >= day {
			return earlier(up.EndsAt, now.Add(SecuredDays*day)), true
		}
	}

	return time.Time{}, false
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

	// One that is taken down already stays as it is, whatever the clock of the
	// one who asks again says. Only a sign that was to make room can still go.
	if !o.CutAt.IsZero() && o.CutWhy != Replaced {
		return store.SponsorChange{}
	}

	c.cut(o, now, why, why != Broke)

	if o.Length == Secured && o.StartsAt.After(now) {
		c.keep(o)
	}

	c.spare()

	return c.out
}

// spare looks for signs that nobody has to make room for any more: when a place
// came free, a secured week that waits goes there on its date, and the sign that
// was to end for it stays.
func (c *change) spare() {
	for _, week := range c.book.Orders {
		if week.Length != Secured || !week.StartsAt.After(c.now) || !week.End().After(week.StartsAt) {
			continue
		}

		for seat := range Seats {
			if seat == week.Seat || !free(spans(c.book.Orders, week.ID, seat, Week), week.StartsAt, SecuredDays).Equal(week.StartsAt) {
				continue
			}

			if c.keep(week) {
				week.Seat = seat
				c.order(week)
			}

			break
		}
	}
}

// keep lets a sign that was to make room for a week stay, when that week is off
// before it began: nobody can end another's sign for nothing. It needs that no
// money went back yet, and that nobody was given its days meanwhile.
func (c *change) keep(week store.SponsorOrder) bool {
	kept := false

	for _, o := range c.book.Orders {
		if o.Seat != week.Seat || o.CutWhy != Replaced || !o.CutAt.Equal(week.StartsAt) || !o.EndsAt.After(c.now) {
			continue
		}

		// Its days may be sold by now, or bought again for its website: it then
		// stays up to the first of those.
		var upto time.Time

		for _, k := range c.book.Orders {
			if (k.Seat == o.Seat && k.ID != week.ID || sameSite(k, o)) && k.ID != o.ID && k.Paid() && k.StartsAt.Before(o.EndsAt) && k.End().After(o.CutAt) &&
				(upto.IsZero() || k.StartsAt.Before(upto)) {
				upto = k.StartsAt
			}
		}

		if !upto.IsZero() && !upto.After(o.CutAt) {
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
		c.order(o)
		c.out.Dropped = append(c.out.Dropped, back...)
		c.book.Refunds = slices.DeleteFunc(slices.Clone(c.book.Refunds), func(r store.SponsorRefund) bool { return slices.Contains(back, r.ID) })

		if upto.IsZero() {
			c.mail(o.ID, "kept")
		} else {
			c.cut(o, upto, Replaced, true)
		}

		kept = true
	}

	return kept
}

type change struct {
	book store.SponsorBook
	now  time.Time
	out  store.SponsorChange
}

// order writes an order as it is now. What is decided after it goes by that.
func (c *change) order(o store.SponsorOrder) {
	c.out.Orders = append(c.out.Orders, o)
	c.book.Orders = slices.Clone(c.book.Orders)

	for i := range c.book.Orders {
		if c.book.Orders[i].ID == o.ID {
			c.book.Orders[i] = o
		}
	}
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
	o.Seat, o.StartsAt = place(c.book.Orders, o, c.now)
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

// makeRoom clears the days of a secured week in its place. A sign that is up by
// then goes dark when the week starts, and its unused days are owed back. The
// orders that have not started keep all their days, and get a later date or
// another place where they need one.
func (c *change) makeRoom(week store.SponsorOrder) {
	var (
		taken [Seats][]span
		wait  []store.SponsorOrder
	)

	taken[week.Seat] = []span{{week.StartsAt, week.EndsAt}}

	for _, o := range c.book.Orders {
		switch {
		case o.ID == week.ID || !o.Paid() || !o.End().After(o.StartsAt):
		case o.Seat != week.Seat:
			taken[o.Seat] = append(taken[o.Seat], span{o.StartsAt, o.End()})
		case o.StartsAt.After(c.now) && o.SecuredTo.IsZero():
			wait = append(wait, o)
		case o.StartsAt.Before(week.EndsAt) && o.End().After(week.StartsAt):
			c.cut(o, week.StartsAt, Replaced, true)
		default:
			taken[o.Seat] = append(taken[o.Seat], span{o.StartsAt, o.End()})
		}
	}

	slices.SortStableFunc(wait, func(a, b store.SponsorOrder) int { return a.StartsAt.Compare(b.StartsAt) })

	// set are the orders whose days stand: all but those that wait for theirs.
	set := []store.SponsorOrder{week}

	for _, o := range c.book.Orders {
		if o.ID != week.ID && o.Paid() && !slices.ContainsFunc(wait, func(w store.SponsorOrder) bool { return w.ID == o.ID }) {
			set = append(set, o)
		}
	}

	for _, o := range wait {
		was, seat, length := o.StartsAt, o.Seat, o.EndsAt.Sub(o.StartsAt)
		// Nor can it have the days on which its website is up in another place.
		var own []span

		for _, k := range set {
			if sameSite(k, o) {
				own = append(own, span{k.StartsAt, k.End()})
			}
		}

		open := func(i int) time.Time { return free(slices.Concat(taken[i], own), was, int(length/day)) }
		o.StartsAt = open(seat)

		for i := range Seats {
			if at := open(i); at.Before(o.StartsAt) {
				o.Seat, o.StartsAt = i, at
			}
		}

		o.EndsAt = o.StartsAt.Add(length)
		taken[o.Seat] = append(taken[o.Seat], span{o.StartsAt, o.EndsAt})
		set = append(set, o)

		if o.StartsAt.Equal(was) && o.Seat == seat {
			continue
		}

		c.out.Orders = append(c.out.Orders, o)

		// Another place on the same day is nothing to its sponsor.
		if o.StartsAt.Equal(was) {
			continue
		}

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
	c.order(o)
	c.mail(o.ID, why)

	if !back {
		return
	}

	// What waits for a later day this sign was to go dark is due with this one.
	for _, r := range c.book.Refunds {
		if r.OrderID == o.ID && r.State == store.RefundOwed && r.Tries == 0 && r.NextAt.After(at) {
			r.NextAt = at
			c.out.Sooner = append(c.out.Sooner, r)
		}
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
