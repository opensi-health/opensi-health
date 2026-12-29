package account

import (
	"cmp"
	"html/template"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
)

// /admin/sponsors: answering an ask, the signs that are up or to come, money
// that is owed back, and the prices and the switch. Whatever can't be taken
// back asks first.

var sponsorsDone = map[string]string{
	"approved": "Approved. They get an email with the price and a link to pay.",
	"refused":  "Turned down. They get an email with your reason.",
	"stopped":  "The sign is down. What is owed back is sent within a minute or two.",
	"broke":    "The sign is down.",
	"prices":   "Changed. New asks pay the new prices. Who asked before keeps the price they saw.",
	"on":       "It is on.",
	"off":      "It is off. The city is as it was, and nobody can ask or pay.",
	"refund":   "Sent to Dodo Payments. The list says what became of it.",
	"looked":   "Looked at Dodo Payments again.",
	"byhand":   "Noted. They get an email that says it was paid back.",
}

// sponsorRow is an order as the operators see it.
type sponsorRow struct {
	ID                               uint64
	Place                            int // from 1
	Name, URL, Email, Length, Price  string
	Asked, State, Days, Note, Listed string
	Logo                             template.URL
	Test, Up, Secured, Paid, Stops   bool
	Dark                             bool
	Takes                            bool // its week, still to come, may end another sign
}

// sponsorRefundRow is money that is owed back, as the operators see it.
type sponsorRefundRow struct {
	ID                                      uint64
	Name, Why, Unused, Amount, State, Until string
	Note, PaymentID, Of                     string
	Send, Look, ByHand, Late                bool
}

var sponsorSteps = map[string]string{
	store.SponsorAsked: "Not finished", store.SponsorRefused: "Turned down", "approved": "Approved, not paid", "lapsed": "Never paid",
	"waits": "Paid, waits for its date", "up": "Up", "cut": "Over early", "over": "Over",
}

func (s *Sponsors) row(ctx *gofr.Context, o store.SponsorOrder) sponsorRow {
	now := s.now()
	step := orderStep(o, now)
	r := sponsorRow{
		ID: o.ID, Place: o.Seat + 1, Name: o.Name, URL: o.URL, Email: o.Email, Length: sponsorLength(o.Length), Price: money(o.Price, o.Currency), Asked: shortDay(o.CreatedAt),
		State: sponsorSteps[step], Days: "None yet", Test: o.Test, Up: step == "up", Secured: sponsor.IsSecured(o, now), Takes: o.Length == sponsor.Secured && o.StartsAt.After(now), Paid: o.Paid(),
		Stops: step == "up" || step == "waits",
	}

	if o.Paid() {
		r.Days = shortDay(o.StartsAt) + " to " + shortDay(o.End())
	}

	switch o.CutWhy {
	case sponsor.Replaced:
		r.Note = "Makes room for a secured week"
	case sponsor.Stopped:
		r.Note = "Taken down by us"
	case sponsor.Broke:
		r.Note = "Taken down: broke the rules"
	case sponsor.Undone:
		r.Note = "Taken back by its sponsor before it went up"
	case sponsor.Unfit:
		r.Note = "Over: three days dark. " + cmp.Or(o.FailedWhy, "We could not check its website.")
	}

	if r.Stops && !o.FailedAt.IsZero() {
		r.Note, r.Dark = o.FailedWhy, sponsor.IsDark(o)
	}

	if r.Stops && o.FailedAt.IsZero() && o.Unsure >= sponsor.UnsureDark {
		r.Note, r.Dark = "We could not check its website.", true
	}

	if o.State == store.SponsorRefused {
		r.Note = o.Reason
	}

	if name, ok := s.tracked(o.URL); ok {
		r.Listed = name
	}

	return r
}

var refundWhys = map[string]string{
	sponsor.Replaced: "Replaced by a secured week", sponsor.Stopped: "Taken down by us", sponsor.Unfit: "Its sign was dark for three days", sponsor.Undone: "Taken back by its sponsor", sponsor.Twice: "Paid twice", sponsor.Late: "Paid too late", sponsor.Short: "Not the price we asked",
}

var refundStates = map[string]string{
	store.RefundOwed: "Goes out by itself", store.RefundAsked: "Sent, no answer yet", store.RefundSent: "On its way", store.RefundDone: "Paid back",
	store.RefundFailed: "Did not go through", store.RefundByHand: "Paid back another way",
}

func refundRow(r store.SponsorRefund, p store.SponsorPayment, name string, now time.Time) sponsorRefundRow {
	end, state := p.PaidAt.Add(sponsorRefundIn), refundStates[r.State]

	if r.State == store.RefundOwed && r.NextAt.After(now) {
		state += " on " + shortDay(r.NextAt)
	}

	return sponsorRefundRow{
		ID: r.ID, Name: name, Why: refundWhys[r.Why], Unused: quantity(r.Unused, "day", "days"), Of: strconv.Itoa(r.Of), Amount: money(r.Amount, r.Currency),
		State: state, Until: shortDay(end), Note: r.Note, PaymentID: p.PaymentID, Late: now.After(end),
		Send: r.State == store.RefundFailed && !now.After(end), Look: r.State == store.RefundAsked || r.State == store.RefundSent,
		ByHand: r.State == store.RefundFailed,
	}
}

func (s *Sponsors) guard(ctx *gofr.Context, posted bool) (*Session, any, error) {
	in := s.h.signedIn
	if posted {
		in = s.h.posted
	}

	who, out, err := in(ctx)
	if who == nil {
		return nil, out, err
	}

	if !s.h.IsAdmin(who) {
		out, err := s.h.notHere(ctx)

		return nil, out, err
	}

	return who, nil, nil
}

// AdminPage is GET /admin/sponsors. Opening it changes nothing.
func (s *Sponsors) AdminPage(ctx *gofr.Context) (any, error) {
	who, out, err := s.guard(ctx, false)
	if who == nil {
		return out, err
	}

	q := httpx.From(ctx).Query

	return s.admin(ctx, who, map[string]any{"Done": sponsorsDone[q.Get("done")], "Do": q.Get("do"), "ID": q.Get("id")}, nil)
}

func (s *Sponsors) admin(ctx *gofr.Context, who *Session, data map[string]any, failure error) (any, error) {
	fail := func(err error) (any, error) { return s.h.page(ctx, pageSponsorsAdmin, who, data, err) }
	set, err := s.repo.SponsorSettings(ctx)
	data["Title"] = "Sponsors"

	if err != nil {
		return fail(err)
	}

	data["Set"], data["Currencies"], data["ReasonMax"], data["Mail"] = set, sponsorCurrencies, sponsorReasonMax, s.h.caps.Mail
	data["Week"], data["Month"] = money(100*set.Week, set.Currency), money(100*set.Month, set.Currency)
	data["Secure"], data["Secured"] = money(100*set.Secure, set.Currency), money(100*(set.Week+set.Secure), set.Currency)
	data["Product"], data["Tests"] = s.product() != "", s.testing()

	orders, err := s.repo.SponsorOrders(ctx, sponsorList)
	if err != nil {
		return fail(err)
	}

	// Money that is owed never drops off the end of the list.
	open, err := s.repo.OpenSponsorRefunds(ctx)
	if err != nil {
		return fail(err)
	}

	for _, r := range open {
		if slices.ContainsFunc(orders, func(o store.SponsorOrder) bool { return o.ID == r.OrderID }) {
			continue
		}

		o, ok, err := s.repo.SponsorOrder(ctx, r.OrderID)
		if err != nil {
			return fail(err)
		}

		if ok {
			orders = append(orders, o)
		}
	}

	var (
		asked, signs, rest []sponsorRow
		ids                = make([]uint64, 0, len(orders))
		names              = map[uint64]string{}
	)

	for _, o := range orders {
		ids, names[o.ID] = append(ids, o.ID), o.Name
		r := s.row(ctx, o)

		// Only those that somebody has to look at bring their picture along.
		if o.State == store.SponsorAsked || r.Stops {
			logo, _, err := s.repo.SponsorLogo(ctx, o.LogoID)
			if err != nil {
				return fail(err)
			}

			if len(logo) > 0 {
				r.Logo = dataURL(logo)
			}
		}

		switch {
		case o.State == store.SponsorAsked:
			asked = append(asked, r)
		case r.Stops:
			signs = append(signs, r)
		default:
			rest = append(rest, r)
		}

		if data["ID"] == idText(o.ID) {
			data["One"] = r
		}
	}

	data["Asked"], data["Signs"], data["Rest"] = asked, signs, rest

	if err := s.adminRefunds(ctx, data, ids, names); err != nil {
		return fail(err)
	}

	return s.h.page(ctx, pageSponsorsAdmin, who, data, failure)
}

func (s *Sponsors) adminRefunds(ctx *gofr.Context, data map[string]any, ids []uint64, names map[uint64]string) error {
	refunds, err := s.repo.SponsorRefunds(ctx, ids)
	if err != nil {
		return err
	}

	payments, err := s.repo.SponsorPayments(ctx, ids)
	if err != nil {
		return err
	}

	paid := map[uint64]store.SponsorPayment{}
	for _, p := range payments {
		paid[p.ID] = p
	}

	var open, closed []sponsorRefundRow

	owed := map[string]int{}

	for _, r := range refunds {
		row := refundRow(r, paid[r.Payment], names[r.OrderID], s.now())

		if r.State == store.RefundDone || r.State == store.RefundByHand {
			closed = append(closed, row)
		} else {
			open = append(open, row)
			owed[r.Currency] += r.Amount
		}

		if data["ID"] == idText(r.ID) {
			data["Refund"] = row
		}
	}

	var sums []string

	for _, c := range sponsorCurrencies {
		if n := owed[c.Code]; n > 0 {
			sums = append(sums, money(n, c.Code))
		}
	}

	data["Open"], data["Closed"], data["Owed"] = open, closed, strings.Join(sums, " and ")

	return nil
}

// AdminPost is POST /admin/sponsors, the operators' presses.
func (s *Sponsors) AdminPost(ctx *gofr.Context) (any, error) {
	who, out, err := s.guard(ctx, true)
	if who == nil {
		return out, err
	}

	form := httpx.From(ctx).Form
	id, _ := strconv.ParseUint(form.Get("id"), 10, 64)
	do := form.Get("do")

	done, err := s.press(ctx, who, do, id)
	if err != nil {
		return s.admin(ctx, who, map[string]any{"Do": map[string]string{"prices": "settings", "refuse": "refuse"}[do], "ID": idText(id)}, err)
	}

	return redirect(sponsorsAdminPath + "?done=" + done)
}

// press does one of them, and writes it into the audit log whatever came of it.
func (s *Sponsors) press(ctx *gofr.Context, who *Session, do string, id uint64) (done string, err error) {
	form := httpx.From(ctx).Form
	note := func(action, name string) { s.h.audit(ctx, who, action, targetSponsor, id, name, err) }

	switch do {
	case "approve", "refuse":
		o, ok, err := s.repo.SponsorOrder(ctx, id)
		if err != nil {
			return "", err
		}

		if !ok {
			return "", errSponsorGone
		}

		return s.answer(ctx, who, o, do == "approve", strings.Join(strings.Fields(form.Get("reason")), " "))
	case "stop", "broke":
		o, _, _ := s.repo.SponsorOrder(ctx, id)
		err = s.stop(ctx, id, map[string]string{"stop": sponsor.Stopped, "broke": sponsor.Broke}[do])
		note(ActSponsorStopped, o.Name)

		return map[string]string{"stop": "stopped", "broke": "broke"}[do], err
	case "refund", "byhand", "look":
		r, _, _, _ := s.repo.SponsorRefund(ctx, id)
		o, _, _ := s.repo.SponsorOrder(ctx, r.OrderID)

		switch do {
		case "look":
			return "looked", s.lookAtRefund(ctx, id)
		case "refund":
			err = s.pressRefund(ctx, id)
			note(ActSponsorRefunded, o.Name)

			return "refund", err
		}

		err = s.byHand(ctx, id)
		note(ActSponsorPaidBack, o.Name)

		return "byhand", err
	case "on", "off":
		set, err := s.repo.SponsorSettings(ctx)
		if err == nil {
			set.On = do == "on"
			err = s.repo.ChangeSponsorSettings(ctx, set, s.now())
		}

		s.h.audit(ctx, who, ActSponsorSwitched, targetSponsor, 0, do, err)
		s.changed(ctx)

		return do, err
	case "prices":
		return "prices", s.prices(ctx, who)
	}

	return "", httpx.BadRequest("That is not something this page can do.")
}

func (s *Sponsors) answer(ctx *gofr.Context, who *Session, o store.SponsorOrder, yes bool, reason string) (done string, err error) {
	state, action, mail := store.SponsorApproved, ActSponsorApproved, "approved"

	if !yes {
		state, action, mail = store.SponsorRefused, ActSponsorRefused, "refused"

		if n := utf8.RuneCountInString(reason); n == 0 || n > sponsorReasonMax {
			return "", errSponsorReason
		}
	} else {
		reason = ""

		// Nobody whose status we show can pay us, whoever says yes.
		if p := s.lookAgain(ctx, store.SponsorOrder{URL: o.URL, Proved: byHandProof}, s.check.Look); p != nil {
			return "", errSponsorSite(p)
		}

		if o.LogoID == "" || o.Name == "" {
			return "", errSponsorBare
		}

		o.Proved = byHandProof
	}

	ok, err := s.repo.AnswerSponsor(ctx, o, state, reason, mail, s.now())
	if err == nil && !ok {
		err = errSponsorAnswer
	}

	s.h.audit(ctx, who, action, targetSponsor, o.ID, o.Name, err)

	return mail, err
}

func (s *Sponsors) prices(ctx *gofr.Context, who *Session) error {
	form := httpx.From(ctx).Form

	set, err := s.repo.SponsorSettings(ctx)
	if err != nil {
		return err
	}

	for name, to := range map[string]*int{"week": &set.Week, "month": &set.Month, "secure": &set.Secure} {
		n, err := strconv.Atoi(strings.ReplaceAll(strings.TrimSpace(form.Get(name)), ",", ""))
		if err != nil || n < 1 || n > sponsorPriceMax {
			return errSponsorPrice
		}

		*to = n
	}

	set.Currency = ""

	for _, c := range sponsorCurrencies {
		if c.Code == form.Get("currency") {
			set.Currency = c.Code
		}
	}

	if set.Currency == "" {
		return errSponsorCoin
	}

	err = s.repo.ChangeSponsorSettings(ctx, set, s.now())
	s.h.audit(ctx, who, ActSponsorPrices, targetSponsor, 0, "to "+money(100*set.Week, set.Currency)+", "+money(100*set.Month, set.Currency)+" and "+
		money(100*set.Secure, set.Currency)+" for a secured week", err)
	s.changed(ctx)

	return err
}
