package account

import (
	"context"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Deleting an account. It is reached from a signed-in browser session only:
// an API key belongs to a team and never to a person, so no key leads here.

// stillPaying reports whether a team's subscription keeps its owner's
// account from being deleted: the provider would go on charging for a team
// that is gone. One on hold or paused counts too, since Dodo can still charge
// it. One set to end at the end of its period does not, unless a payment is
// still owed: nothing more is charged for it.
func stillPaying(sub store.Subscription) bool {
	switch sub.Status {
	case "past_due", "pending":
		return true
	case "halted", "paused":
		return sub.Provider == Dodo
	}

	return paying(sub.Status) && !sub.CancelAtPeriodEnd
}

// unconfirmedFor is how long a checkout that Dodo calls pending holds up a
// deletion. Its payment can still go through, and Dodo then says
// subscription.active, or subscription.failed, which ends the wait at once.
// For a checkout that was left, no later event is promised, and the row is
// never removed here, so the wait has an end of its own: a day after the last
// event.
const unconfirmedFor = 24 * time.Hour

// unconfirmed reports whether a Dodo payment may still go through.
func unconfirmed(sub store.Subscription, now time.Time) bool {
	return sub.Provider == Dodo && sub.Status == "incomplete" && now.Sub(sub.UpdatedAt) < unconfirmedFor
}

// mayDelete says why an account cannot be deleted yet and what to do about
// it, or nil. It is asked before the question is shown, and again inside the
// transaction that deletes.
func mayDelete(h store.Holdings, now time.Time) error {
	for _, t := range h.Owned {
		if t.Others > 0 {
			return httpx.BadRequest("“" + t.Name + "” is your team and has " + quantity(t.Others, "other member", "other members") +
				". Remove them first, under Settings, then Team. They keep their own accounts. Nothing was deleted.")
		}
	}

	for _, t := range h.Owned {
		if t.HasSub && stillPaying(t.Sub) && len(h.Owned) == 1 && len(h.Member) == 0 {
			return httpx.BadRequest("You have a paid plan that can still be charged. Cancel it on the Billing page first, then delete your account. Nothing was deleted.")
		}

		if t.HasSub && stillPaying(t.Sub) {
			return httpx.BadRequest("“" + t.Name + "” has a paid plan that can still be charged. Cancel it first, on the Billing page. " +
				"You can delete the account as soon as it is cancelled. Nothing was deleted.")
		}

		if t.HasSub && unconfirmed(t.Sub, now) {
			return httpx.BadRequest("“" + t.Name + "” has a payment that is not confirmed yet, so it could still be charged. " +
				"Once it is confirmed, the Billing page shows the plan and you can cancel it there. If you left the checkout " +
				"without paying, you can delete the account 24 hours after that try. Nothing was deleted.")
		}
	}

	return nil
}

// confirmPlans brings the plans of the teams a person owns up to date with a
// cancellation the provider knows of and we do not. It comes before the rows
// are read, and locked, for the deletion.
func (p *Profiles) confirmPlans(ctx context.Context, userID uint64) {
	if p.confirmCancel == nil {
		return
	}

	h, ok, err := p.repo.Holdings(ctx, userID)
	if err != nil || !ok {
		return
	}

	for _, t := range h.Owned {
		if t.HasSub {
			p.confirmCancel(ctx, t.Sub)
		}
	}
}

// CheckDelete reads what an account holds and says whether it can be
// deleted now. It changes nothing.
func (p *Profiles) CheckDelete(ctx context.Context, userID uint64) (store.Holdings, error) {
	p.confirmPlans(ctx, userID)

	h, ok, err := p.repo.Holdings(ctx, userID)
	if err != nil {
		return h, err
	}

	if !ok {
		return h, ErrNoSession
	}

	return h, mayDelete(h, p.now())
}

// DeleteAccount deletes a person's account and what is theirs, once typed is
// the address they sign in with. It is for the handler of the dashboard
// alone: never call it for a request that carries an API key. told is true
// when the email that says so was sent.
func (p *Profiles) DeleteAccount(ctx context.Context, userID uint64, typed string) (told bool, err error) {
	p.confirmPlans(ctx, userID)

	h, ok, err := p.repo.DeleteAccount(ctx, userID, func(h store.Holdings) error {
		if !strings.EqualFold(strings.TrimSpace(typed), h.Email) {
			return ErrTypeYourEmail
		}

		return mayDelete(h, p.now())
	})
	if err != nil {
		return false, err
	}

	if !ok {
		return false, ErrNoSession
	}

	if p.forget != nil {
		ids := make([]uint64, len(h.Owned))
		for i, t := range h.Owned {
			ids[i] = t.ID
		}

		p.forget(ids)
	}

	if h.Claims > 0 && p.unclaimed != nil {
		if err := p.unclaimed(context.WithoutCancel(ctx)); err != nil {
			p.log.Errorf("account: a claim that went with its account is still on a page until the next hourly read: %v", err)
		}
	}

	// The one row that stays says that an account was deleted, not whose.
	p.audit.Record(ctx, Entry{Action: ActAccountDeleted})

	// The account is gone whatever becomes of this mail. The request may end
	// before the mail service answers, which must not stop it.
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()

	// With no room left in the day's emails there is no email, and the page
	// does not say there was one.
	giveBack, fits := take(mctx, p.takeMail)
	if !fits {
		return false, nil
	}

	if err := p.mail.Send(mctx, accountDeletedMail(h.Email, p.baseURL)); err != nil {
		giveBack()
		// A mail service's answer can quote the address, which is not to be
		// kept now, so the error itself is left out.
		p.log.Errorf("account: the email that says an account was deleted was not sent")

		return false, nil
	}

	return true, nil
}

// goes lists what deleting an account removes, one line each, from what it
// holds now.
func goes(h store.Holdings) []string {
	out := []string{"Your account: " + h.Email + ", your settings, and every device you are signed in on."}
	if h.AlertEmail != "" {
		out[0] = "Your account: " + h.Email + ", your alert address " + h.AlertEmail + ", your settings, and every device you are signed in on."
	}

	if h.Apps > 0 {
		out = append(out, "The access of "+quantity(h.Apps, "connected app", "connected apps")+".")
	}

	if h.Claims > 0 {
		out = append(out, "Your "+quantity(h.Claims, "claim to a service", "claims to services")+", with the corrections you sent.")
	}

	if h.Follows > 0 {
		out = append(out, "What you follow for appointments: "+quantity(h.Follows, "doctor or specialty", "doctors and specialties")+".")
	}

	for _, t := range h.Owned {
		var with []string

		for _, c := range []struct {
			n         int
			one, many string
		}{
			{t.Alerts, "alert", "alerts"}, {t.Channels, "channel", "channels"},
			{t.Services, "service of your own", "services of your own"},
			{t.Checks, "check of your own calls", "checks of your own calls"}, {t.Keys, "API key", "API keys"},
		} {
			if c.n > 0 {
				with = append(with, quantity(c.n, c.one, c.many))
			}
		}

		with = append(with, "the activity log, and the record of alerts sent and API calls made.")

		// Somebody who owns one team and is in no other never made a team.
		if len(h.Owned) == 1 && len(h.Member) == 0 {
			out = append(out, "Your plan, "+strings.Join(with, ", "))
		} else {
			out = append(out, "The team “"+t.Name+"”: its plan, "+strings.Join(with, ", "))
		}
	}

	for _, name := range h.Member {
		out = append(out, "Your seat in “"+name+"”, and its alert email to you. The team stays, with whatever else you added to it.")
	}

	return append(out, "Everything else under your address: the weekly email, waitlists, and what you wrote to us and we to you.")
}
