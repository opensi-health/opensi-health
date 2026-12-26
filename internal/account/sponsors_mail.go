package account

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The emails to a sponsor, and those to the operators about one. Each is owed
// once and written when it is sent, from what is true then. Nobody gets one
// before an operator has looked at the ask: until then the address is only
// something that was typed into a form.

const (
	// sponsorMailCap is how many of these go out in a UTC day.
	sponsorMailCap = 30
	// sponsorAskCap is how many of those may tell us of an ask. Anybody can
	// send one, and a sponsor who paid must not wait behind them.
	sponsorAskCap = 15
	sponsorBatch  = 10
)

// Send sends the emails that are owed, and stops at the first that fails or
// when the day's share is used.
func (s *Sponsors) Send(ctx context.Context, stop <-chan struct{}) (sent int, err error) {
	if !s.h.caps.Delivers() || !s.mail.running.TryLock() {
		return 0, nil
	}
	defer s.mail.running.Unlock()

	due, err := s.repo.SponsorMailsDue(ctx, sponsorBatch)
	if err != nil || len(due) == 0 {
		return 0, err
	}

	used, err := s.repo.SponsorMailsSince(ctx, s.now().Truncate(24*time.Hour))
	if err != nil {
		return 0, err
	}

	for _, m := range due {
		if used+sent >= sponsorMailCap || stopped(ctx, stop) {
			break
		}

		// They come last (SponsorMailsDue).
		if m.Kind == "asked" && used+sent >= sponsorAskCap {
			break
		}

		if s.mail.waits(sponsorMailKey(m), s.now()) {
			continue
		}

		ok, err := s.sendOne(ctx, m)
		if err != nil {
			return sent, err
		}

		if ok {
			sent++
		}
	}

	return sent, nil
}

func sponsorMailKey(m store.SponsorMail) string { return "sponsor-" + idText(m.ID) }

// sendOne claims an email, then sends it. One that failed waits for a later
// run, and after its last try it is given up: the sponsor's page says the same.
func (s *Sponsors) sendOne(ctx context.Context, m store.SponsorMail) (bool, error) {
	msg, err := s.letter(ctx, m)
	if err != nil {
		return false, err
	}

	giveBack := func() {}

	if msg.To != "" && s.Budget != nil {
		back, ok := s.Budget(ctx)
		if !ok {
			return false, nil
		}

		giveBack = back
	}

	won, err := s.repo.TakeSponsorMail(ctx, m.ID, s.now())
	if err != nil || !won || msg.To == "" {
		giveBack()

		return false, err
	}

	err = s.h.Mailer.Send(ctx, msg)
	if err == nil {
		return true, nil
	}

	var refused *Refused
	if errors.As(err, &refused) {
		giveBack()
	}

	if !s.mail.fail(msg.Key, s.now()) {
		err = errors.Join(err, s.repo.ReleaseSponsorMail(context.WithoutCancel(ctx), m.ID))
	}

	return false, err
}

func (s *Sponsors) orderURL(o store.SponsorOrder) string {
	return s.h.d.BaseURL + sponsorOrderPath + "?token=" + o.Token
}

const sponsorWhy = "You get this because this address was given for a sponsor's sign on OpenSI Health."

// letter writes one. It has no address when there is nobody to send it to, or
// when it no longer says anything.
func (s *Sponsors) letter(ctx context.Context, m store.SponsorMail) (Message, error) {
	o, ok, err := s.repo.SponsorOrder(ctx, m.OrderID)
	if err != nil || !ok {
		return Message{}, err
	}

	refunds, err := s.repo.SponsorRefunds(ctx, []uint64{o.ID})
	if err != nil {
		return Message{}, err
	}

	if m.Kind == "asked" || m.Kind == "owed" {
		return s.toUs(m, o, refunds), nil
	}

	subject, lead, button := s.words(m, o, refunds)
	if subject == "" {
		return Message{}, nil
	}

	e := mailtpl.Email{Heading: subject, Lead: lead, Button: mailtpl.Link{Label: button, URL: s.orderURL(o)}, Why: sponsorWhy}
	if s.contact != "" {
		e.Note = "Questions? Answer this email."
	}

	if o.Test {
		subject = "Test: " + subject
	}

	return s.message(m, o.Email, s.contact, subject, e), nil
}

func (s *Sponsors) message(m store.SponsorMail, to, reply, subject string, e mailtpl.Email) Message {
	var b strings.Builder

	b.WriteString(strings.Join(e.Lead, "\n\n") + "\n\n")

	for _, f := range e.Facts {
		b.WriteString(f.Key + ": " + f.Value + "\n")
	}

	b.WriteString(e.Button.Label + ": " + e.Button.URL + "\n")

	if e.Note != "" {
		b.WriteString("\n" + e.Note + "\n")
	}

	b.WriteString("\n" + e.Why + "\n")

	return Message{To: to, ReplyTo: reply, Subject: subject, Key: sponsorMailKey(m), Text: b.String(), HTML: mailtpl.Part(e)}
}

// words is what a sponsor reads.
func (s *Sponsors) words(m store.SponsorMail, o store.SponsorOrder, refunds []store.SponsorRefund) (subject string, lead []string, button string) {
	const see = "See your sign's page"

	var (
		city  = "in the city on our home page"
		dates = "It is up from " + moment(o.StartsAt) + " to " + moment(o.EndsAt) + ". It goes dark by itself, and nothing is charged again."
		back  = owedWords(refunds, m.Kind)
	)

	switch m.Kind {
	case "approved":
		return "Your logo can go up: " + o.Name, []string{
			"We looked at your logo and your website, and both are fine. Your sign goes up " + city + " once it is paid.",
			fmt.Sprintf("%s costs %s, before tax. The price holds until %s. If you don't pay, nothing happens.", capital(lengthWords(o.Length)), money(o.Price, o.Currency), longDay(payBy(o))),
		}, "See the dates and pay"
	case "refused":
		return "We can't put up the sign of " + o.Name, []string{"We looked at your logo and your website, and we have to say no. " + o.Reason, "You have paid nothing, and nothing is owed."}, see
	case "paid", "paid_later":
		lead := []string{"Thank you. We got your payment."}

		if o.StartsAt.After(s.now()) {
			lead[0] += " Another sponsor's sign is up until then, so yours waits for its date."
		} else {
			lead[0] += " Your sign is lit " + city + " now."
		}

		if m.Kind == "paid_later" {
			lead = append(lead, "That is later than the page said when you went to pay: another sponsor paid before you. If the date doesn't suit you, tell us before it starts and you get all your money back.")
		}

		lead = append(lead, dates)

		if o.Length == sponsor.Secured {
			lead = append(lead, "Nobody can take the place from you in these seven days.")
		} else {
			lead = append(lead, "Another sponsor can take the place with a secured week. Then you get back what you paid for the days that are left.")
		}

		return "Your sign is paid: " + o.Name, lead, see
	case "secured":
		return "Your sign is secured: " + o.Name, []string{"Thank you. We got your payment. Nobody can take the place from you until " + moment(o.SecuredTo) + ".", dates}, see
	case "moved":
		return "Your sign has a new date: " + o.Name, []string{
			"Another sponsor paid for a secured week, and that goes first. Your sign loses no day, but it starts later.", dates,
			"If the new date doesn't suit you, tell us before it starts and you get all your money back.",
		}, see
	case sponsor.Replaced:
		return "Your sign makes room: " + o.Name, []string{"Another sponsor paid for a secured week, so your sign goes dark on " + moment(o.CutAt) + ".", back}, see
	case sponsor.Stopped:
		return "We took your sign down: " + o.Name, []string{"We took your sign down for a reason of our own.", back}, see
	case sponsor.Broke:
		lead := []string{"Your sign broke the rules that stand on the page about sponsors, so we took it down. The days that were left are not paid back."}

		if slices.ContainsFunc(refunds, func(r store.SponsorRefund) bool { return r.Why == sponsor.Replaced }) {
			lead = append(lead, "What we owed you before that, for the days after another sponsor's start, stays yours.")
		}

		return "We took your sign down: " + o.Name, lead, see
	case sponsor.Twice:
		return "You paid twice for " + o.Name, []string{"We got a second payment for days that you had paid for already.", back}, see
	case sponsor.Short:
		return "Your payment was not the price: " + o.Name, []string{"We got a payment of another sum than the one we asked for, so it bought no days.", back}, see
	case sponsor.Late:
		return "Your payment came too late: " + o.Name, []string{"We got your payment, but by then there was nothing left that it could pay for.", back}, see
	case "refunded":
		for _, r := range refunds {
			if r.ID == m.Ref {
				return "We paid back " + money(r.Amount, r.Currency) + ": " + o.Name, []string{
					"We paid back " + money(r.Amount, r.Currency) + " for your sponsor's sign. Banks can take up to ten days to show it.",
				}, see
			}
		}
	}

	return "", nil, ""
}

// owedWords says what is owed back for one reason.
func owedWords(refunds []store.SponsorRefund, why string) string {
	total, currency, days := 0, "", 0

	for _, r := range refunds {
		if r.Why == why {
			total, currency, days = total+r.Amount, r.Currency, max(days, r.Unused)
		}
	}

	switch {
	case total == 0:
		return "All the days you paid for were used, so nothing is owed back."
	case sponsor.BoughtNothing(why):
		return "You get all of it back: " + money(total, currency) + ". We send it to the card or account you paid with, and email you then."
	}

	return fmt.Sprintf("You get back %s for the %s that you didn't use. We send it to the card or account you paid with, and email you then.",
		money(total, currency), quantity(days, "day", "days"))
}

// moment writes a time in a sentence: "12 January 2027, 14:05 UTC".
func moment(t time.Time) string { return t.UTC().Format("2 January 2006, 15:04 UTC") }

func lengthWords(key string) string {
	n := sponsorLength(key)
	if key == sponsor.Secured {
		return "a secured week"
	}

	return n
}

// toUs tells the operators of an ask, and of money that is owed back. Nothing
// a visitor typed can be pressed in it.
func (s *Sponsors) toUs(m store.SponsorMail, o store.SponsorOrder, refunds []store.SponsorRefund) Message {
	e := mailtpl.Email{
		Facts:  []mailtpl.Fact{{Key: "Name", Value: noLinks(o.Name)}, {Key: "Website", Value: noLinks(o.URL)}, {Key: "Length", Value: sponsorLength(o.Length)}, {Key: "Price", Value: money(o.Price, o.Currency)}},
		Button: mailtpl.Link{Label: "Open the sponsors", URL: s.h.d.BaseURL + sponsorsAdminPath}, Why: letterWhy,
	}

	switch m.Kind {
	case "asked":
		if o.State != store.SponsorAsked {
			return Message{}
		}

		e.Heading, e.Lead = "A company asks to sponsor the city", []string{"Look at the logo and the website, then approve it or turn it down. They pay only after that."}
	default:
		owed := 0

		for _, r := range refunds {
			if r.State == store.RefundOwed {
				owed += r.Amount
				e.Facts = append(e.Facts, mailtpl.Fact{Key: "Owed back", Value: money(r.Amount, r.Currency)})
			}
		}

		if owed == 0 {
			return Message{}
		}

		e.Heading, e.Lead = "A sponsor is owed money back", []string{"Nothing is sent by itself. Press the refund on the page about sponsors. Dodo Payments takes one for 30 days after the payment."}
	}

	subject := e.Heading + " (#" + idText(o.ID) + ")"
	if o.Test {
		subject = "Test: " + subject
	}

	return s.message(m, s.contact, "", subject, e)
}
