package account

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
	rule "github.com/opensi-health/opensi-health/internal/wording"
)

// The emails to a sponsor, and those to the operators about one. Each is owed
// once and written when it is sent, from what is true then. Until something is
// paid or an operator has answered, the one email is that with a code, and it
// has nothing in it that somebody typed but the name of the website.

const (
	// sponsorMailCap is how many of these go out in a UTC day.
	sponsorMailCap = 30
	sponsorBatch   = 10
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
	return s.h.d.BaseURL + SponsorOrderPath + "?token=" + o.Token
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

	switch m.Kind {
	case "lit", "sold", "stuck", "unsure":
		return s.toUs(m, o, refunds), nil
	}

	w := s.words(m, o, refunds)
	if w.subject == "" {
		return Message{}, nil
	}

	button := cmp.Or(w.button, "Open your sign's page")
	e := mailtpl.Email{
		Preheader: w.line, Heading: w.heading, Lead: w.lead, Button: mailtpl.Link{Label: button, URL: s.orderURL(o)}, WriteLink: true, Calm: !w.act, Why: sponsorWhy,
	}

	if s.contact != "" {
		e.Note = "Questions? Answer this email."
	}

	return s.message(m, o.Email, s.contact, subjectOf(w.subject, o), e), nil
}

// sponsorWords is what a sponsor reads: the news in the subject, a line after it
// in an inbox, and a few in the email.
type sponsorWords struct {
	subject, line, heading string
	lead                   []string
	button                 string // "" for that of the sign's page
	act                    bool   // there is something to do
}

// subjectOf adds whose sign it is, where a phone still shows it.
func subjectOf(subject string, o store.SponsorOrder) string {
	if o.Test {
		subject = "Test: " + subject
	}

	if with := subject + ": " + o.Name; o.Name != "" && utf8.RuneCountInString(with) <= rule.SubjectMax {
		return with
	}

	return subject
}

// codeLetter carries the code that shows whose a website is. Whoever gets it may
// never have asked, so it says what to do then.
func (s *Sponsors) codeLetter(o store.SponsorOrder, email, code string, now time.Time) Message {
	host := sponsorHost(o.URL)
	e := mailtpl.Email{
		Preheader: "Good for 30 minutes. It shows us that the website is yours.",
		Heading:   "Is " + host + " yours?",
		Lead: []string{
			"Somebody asked for a sponsor's sign for it on OpenSI Health. If it was you, type this code on the page you have open.",
		},
		Code:   mailtpl.Fact{Key: "Your code, good for 30 minutes", Value: code[:3] + "-" + code[3:]},
		Button: mailtpl.Link{Label: "Open that page again", URL: s.orderURL(o)}, WriteLink: true,
		Note: "You didn't ask for it? Do nothing, and give the code to nobody. Without it no sign goes up.",
		Why:  sponsorWhy,
	}

	subject := "Your code for " + host
	if utf8.RuneCountInString(subject) > rule.SubjectMax {
		subject = "Your code for your website"
	}

	return Message{
		To: email, ReplyTo: s.contact, Subject: subject, Key: "sponsor-code-" + idText(o.ID) + "-" + idText(uint64(now.UnixMilli())),
		Text: e.Lead[0] + "\n\n" + e.Code.Key + ": " + e.Code.Value + "\n\n" + e.Button.Label + ": " + e.Button.URL + "\n\n" + e.Note + "\n\n" + e.Why + "\n",
		HTML: mailtpl.Part(e),
	}
}

func (s *Sponsors) message(m store.SponsorMail, to, reply, subject string, e mailtpl.Email) Message {
	var b strings.Builder

	b.WriteString(e.Heading + "\n\n" + strings.Join(e.Lead, "\n\n") + "\n\n")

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
func (s *Sponsors) words(m store.SponsorMail, o store.SponsorOrder, refunds []store.SponsorRefund) sponsorWords {
	var (
		up, dark = clockOf(o.StartsAt), clockOf(o.End())
		waits    = o.StartsAt.After(s.now())
		back     = owedWords(refunds, m.Kind)
	)

	const (
		takeBack = "If that doesn't suit you, take it back on its page before then, and you get all your money back."
		whole    = "All of it goes back to you."
	)

	switch m.Kind {
	case "approved":
		return sponsorWords{subject: "Your logo can go up", line: "Your logo and your website are fine. You haven't paid yet.", heading: "Your sign can go up", lead: []string{
			"We looked at your logo and your website, and both are fine.",
			fmt.Sprintf("%s is %s before tax. The price holds until %s. If you don't pay, nothing happens.", capital(lengthWords(o.Length)), money(o.Price, o.Currency), longDay(payBy(o))),
		}, button: "See the dates and pay", act: true}
	case "refused":
		return sponsorWords{subject: "We can't put up your sign", line: "You have paid nothing.", heading: "We have to say no", lead: []string{
			"We looked at your logo and your website. " + o.Reason, "You have paid nothing, and nothing is owed. You can ask again with another logo or website.",
		}, act: true}
	case "paid", "paid_later":
		return s.paidWords(m, o)
	case "secured":
		return sponsorWords{subject: "Your sign is secured", line: "Nobody can take your place until " + clockOf(o.SecuredTo) + ".", heading: "Your place is safe", lead: []string{
			"Thank you. Nobody can take your place until " + clockOf(o.SecuredTo) + ". Your sign is up until " + clockOf(o.EndsAt) + ", as before.",
		}}
	case "moved":
		return sponsorWords{subject: "A new date for your sign", line: "It goes up on " + up + ". You lose no day.", heading: "Your sign goes up later", lead: []string{
			"Another sponsor paid for a secured week, and that goes first. Your sign now goes up on " + up + " and goes dark on " + dark + ". You lose no day.", takeBack,
		}, act: true}
	case sponsor.Replaced:
		goes := "goes"
		if !o.CutAt.After(s.now()) {
			goes = "went"
		}

		return sponsorWords{subject: "Your sign ends early", line: "A secured week takes its place. You get your unused days back.", heading: "Another sponsor takes your place", lead: []string{
			"They paid for a secured week, so your sign " + goes + " dark on " + clockOf(o.CutAt) + ".", back,
		}}
	case "kept":
		return sponsorWords{subject: "Your sign stays", line: "Nobody needs your place any more.", heading: "You keep your place", lead: []string{
			"The other sponsor doesn't need your place any more, so your sign is up until " + clockOf(o.EndsAt) + ", as before. The money we said we'd pay back is not owed now.",
		}}
	case sponsor.Stopped:
		return sponsorWords{subject: "We took your sign down", line: "You get your unused days back.", heading: "Your sign is off", lead: []string{"We took it down for a reason of our own.", back}}
	case "closed":
		return sponsorWords{subject: "We can't open your website", line: "Your sign goes dark if that stays so.", heading: "Please look at your website", lead: []string{
			o.FailedWhy, "We look again every hour. If it isn't right by " + clockOf(o.FailedAt.Add(sponsor.Patience)) + ", your sign goes dark until it is. Its days run on.",
		}, act: true}
	case "dark":
		if o.DarkAt.IsZero() {
			return sponsorWords{}
		}

		w := sponsorWords{subject: "Your sign is dark for now", line: "It lights up by itself once your website passes our check.", heading: "Please look at your website", act: true}
		if waits {
			w.subject, w.line = "Your sign can't go up yet", "It goes up on its date if your website passes our check by then."
		}

		over, unchecked := clockOf(o.DarkAt.Add(sponsor.Darkness)), o.Unsure >= sponsor.UnsureDark

		if o.FailedAt.IsZero() {
			w.line, w.heading, w.act = "We could not check your website, which may be our fault.", "We could not check your website", false

			then := "Your sign lights up by itself once a look passes. Its days run on."
			if waits {
				then = "Your sign goes up on its date if a look has passed by then."
			}

			w.lead = []string{
				"Our last looks ended with no answer, which may be our fault. So your sign is dark for now.",
				"We look again every hour. " + then + " If no look has passed by " + over +
					", the sign is over and you get back what you paid for the days that are left, the dark ones included.",
			}

			return w
		}

		last := "."
		if unchecked {
			last = ", the dark ones included."
		}

		w.lead = []string{
			"Our check of it did not pass. " + o.FailedWhy,
			"We look again every hour, and the days of your sign run on. If it still doesn't pass on " + over +
				", the sign is over and you get back what you paid for the days that are left" + last,
		}

		return w
	case "back":
		if waits {
			return sponsorWords{subject: "Your sign can go up", line: "Your website passes our check again.", heading: "All is well again", lead: []string{"Your sign goes up on " + up + " and goes dark on " + dark + "."}}
		}

		return sponsorWords{subject: "Your sign is lit again", line: "Your website passes our check.", heading: "You're back in the city", lead: []string{"Your sign is up until " + dark + "."}}
	case sponsor.Unfit:
		why := cmp.Or(o.FailedWhy, "We could not check your website, which may be our fault.")

		return sponsorWords{subject: "Your sign is over", line: "It was dark for three days.", heading: "We have ended it", lead: []string{
			"Your sign was dark for three days. " + why, back,
		}}
	case sponsor.Undone:
		return sponsorWords{subject: "You took your sign back", line: whole, heading: "You get your money back", lead: []string{"Your sign never went up. " + back}}
	case sponsor.Broke:
		w := sponsorWords{subject: "We took your sign down", line: "It broke the rules for sponsors.", heading: "Your sign broke the rules", lead: []string{
			"The rules stand on the page about sponsors. The days that were left are not paid back.",
		}}

		if slices.ContainsFunc(refunds, func(r store.SponsorRefund) bool { return r.Why == sponsor.Replaced }) {
			w.lead = append(w.lead, "What we owed you before that, for the days after another sponsor's start, stays yours.")
		}

		return w
	case sponsor.Twice:
		return sponsorWords{subject: "You paid twice", line: "The second payment goes back to you.", heading: "Once was enough", lead: []string{"We got a second payment for days that you had paid for already.", back}}
	case sponsor.Short:
		return sponsorWords{subject: "Your payment didn't match the price", line: whole, heading: "It bought no days", lead: []string{"We got another sum than the one on the page.", back}}
	case sponsor.Late:
		return sponsorWords{subject: "Your payment came too late", line: whole, heading: "Nothing was left to pay for", lead: []string{"By the time we got it, there was nothing left that it could pay for.", back}}
	case "refunded":
		for _, r := range refunds {
			if r.ID == m.Ref {
				sum := money(r.Amount, r.Currency)

				return sponsorWords{subject: "We paid back " + sum, line: "Banks can take 3 to 15 business days to show it.", heading: "Your money is on its way", lead: []string{
					"It is " + sum + " for your sponsor's sign. Your bank can take 3 to 15 business days to show it.",
				}}
			}
		}
	}

	return sponsorWords{}
}

// paidWords is what a sponsor reads who has just paid.
func (s *Sponsors) paidWords(m store.SponsorMail, o store.SponsorOrder) sponsorWords {
	up, dark := clockOf(o.StartsAt), clockOf(o.EndsAt)

	if !o.StartsAt.After(s.now()) {
		w := sponsorWords{subject: "Your sign is lit", line: "It is in the city on our home page until " + dark + ".", heading: "You're in the city", lead: []string{
			"Thank you. Your sign is lit on our home page until " + dark + ". It goes dark by itself, and nothing is charged again.",
		}}

		if o.Length == sponsor.Secured {
			w.lead = append(w.lead, "Nobody can take the place from you in these seven days.")
		} else {
			w.lead = append(w.lead, "It can be replaced only while all three places are taken or booked: a secured week then takes that of the sign with the fewest days left that isn't secured. "+
				"You get back what you paid for every day you lose.")
		}

		return w
	}

	w := sponsorWords{subject: "Your sign is paid", line: "It goes up on " + up + ".", heading: "Your sign has its date", lead: []string{
		"Thank you. Your sign goes up on " + up + " and goes dark on " + dark + ". Nothing is charged again.",
	}}

	why := "No place is free for all of your days before that."

	switch _, live := s.book(); {
	case sponsor.FollowsOwn(live, o):
		why = "These days start after the ones you had already."
	case m.Kind == "paid_later":
		why = "That is later than the page said when you went to pay: another sponsor paid before you."
	}

	w.lead = append(w.lead, why+" Until it goes up you can take it back on its page, and you get all your money back.")

	if o.Length != sponsor.Secured {
		w.lead = append(w.lead, "A sponsor with a secured week can still move your date. You lose no day then.")
	}

	return w
}

// owedWords says what is owed back for one reason.
func owedWords(refunds []store.SponsorRefund, why string) string {
	total, currency, days := 0, "", 0
	unused := map[uint64]int{} // by payment: two payments can be for the same days

	for _, r := range refunds {
		if r.Why == why {
			unused[r.Payment] += r.Unused
			total, currency, days = total+r.Amount, r.Currency, max(days, unused[r.Payment])
		}
	}

	switch {
	case total == 0:
		return "All the days you paid for were used, so nothing is owed back."
	case sponsor.BoughtNothing(why):
		return "You get all of it back: " + money(total, currency) + ". It goes to the card or account you paid with, and we email you then."
	}

	return fmt.Sprintf("You get back %s for the %s you didn't use. It goes to the card or account you paid with, "+
		"or another way if the payment is over 30 days old by then. We email you when it is paid.",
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

// toUs tells the operators of a sign that nobody looked at, and of a refund that
// did not go through. Nothing a visitor typed can be pressed in it.
func (s *Sponsors) toUs(m store.SponsorMail, o store.SponsorOrder, refunds []store.SponsorRefund) Message {
	e := mailtpl.Email{
		Facts: []mailtpl.Fact{
			{Key: "Name", Value: noLinks(o.Name)}, {Key: "Website", Value: noLinks(o.URL)}, {Key: "Email", Value: noLinks(o.Email)},
			{Key: "Bought", Value: sponsorLength(o.Length)}, {Key: "Price", Value: money(o.Price, o.Currency)},
		},
		Why: letterWhy,
	}
	subject := ""
	down := mailtpl.Link{Label: "Take it down", URL: s.h.d.BaseURL + sponsorsAdminPath + "?do=stop&id=" + idText(o.ID)}

	switch m.Kind {
	case "lit", "sold":
		if !o.End().After(s.now()) {
			return Message{}
		}

		subject, e.Button = "A sponsor's sign is lit", down
		e.Preheader, e.Heading = "It passed our checks and was paid.", "Have a look at the new sign"
		e.Lead = []string{"It went up by itself. A check can't judge every picture, so look at it on the home page. If it shouldn't be there, one press takes it down."}

		if o.StartsAt.After(s.now()) {
			subject, e.Preheader, e.Heading = "A sponsor paid for a later date", "It goes up on "+clockOf(o.StartsAt)+".", "A new sign is on its way"
			e.Lead = []string{"It passed our checks and goes up by itself on " + clockOf(o.StartsAt) + ". You can look at its logo on the page about sponsors, and take it off before then."}
		}
	case "unsure":
		if o.Unsure < sponsor.UnsureTell {
			return Message{}
		}

		subject, e.Button = "We could not check a sponsor's website", mailtpl.Link{Label: "Open the sponsors", URL: s.h.d.BaseURL + sponsorsAdminPath}
		e.Preheader, e.Heading = "Its sign goes dark if that stays so.", "We could not check it"
		e.Lead = []string{fmt.Sprintf("%d looks in a row could not tell whether it passes. At %d its sign goes dark until a look passes. After three dark days it is over, "+
			"and the unused days are paid back, the dark ones too. The log says what did not answer.", sponsor.UnsureTell, sponsor.UnsureDark)}
	default:
		for _, r := range refunds {
			if r.ID == m.Ref && r.State == store.RefundFailed {
				subject, e.Preheader = "A sponsor's refund did not go through", "It waits for you on the page about sponsors."
				e.Heading = money(r.Amount, r.Currency) + " is still owed"
				e.Lead = []string{"We tried to pay it back, and it did not work. " + r.Note}
				e.Button = mailtpl.Link{Label: "Open the sponsors", URL: s.h.d.BaseURL + sponsorsAdminPath}
			}
		}

		if subject == "" {
			return Message{}
		}
	}

	subject += " (#" + idText(o.ID) + ")"
	if o.Test {
		subject = "Test: " + subject
	}

	return s.message(m, s.contact, "", subject, e)
}
