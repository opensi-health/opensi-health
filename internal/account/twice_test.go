package account

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

// marked is the metadata of a checkout the site opened for the rig's team.
func (r *offerRig) marked() map[string]any {
	m := map[string]string{"team_id": fmt.Sprint(r.s.TeamID), "plan": "pro"}
	sale{cents: 1200}.note(m, false, dodoConfig(DodoLive).DodoWebhookSecret)

	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}

	return out
}

func (r *offerRig) holds(t *testing.T, step, id, status string, plan Plan) {
	t.Helper()

	sub, _, err := r.repo.SubscriptionByTeam(context.Background(), r.s.TeamID)
	if err != nil || sub.ExternalID != id || sub.Status != status || r.plan() != plan {
		t.Errorf("%s: the team has %s %s, plan %s, %v; want %s %s, %s", step, sub.ExternalID, sub.Status, r.plan(), err, id, status, plan)
	}
}

// A team that pays twice is reported to the operators, once a day for the two.
func TestTwoPaidSubscriptionsAreReported(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	meta := r.marked()

	r.sold("1", "active", meta, "pdt_monthly")

	before := r.mail.count()
	if err := r.another("2", "active", meta); err != nil {
		t.Fatal(err)
	}

	r.holds(t, "second paid", "sub_2", "active", Pro)

	m := r.mail.last()
	if r.mail.count() != before+1 || !strings.EqualFold(m.To, "root@example.com") {
		t.Fatalf("the operators got %d emails, the last to %s", r.mail.count()-before, m.To)
	}

	for _, want := range []string{"sub_1", "sub_2", "Refund or cancel one of them", "goes to Free until sub_1 is billed again"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("the email does not say %q: %s", want, m.Text)
		}
	}

	// Renewals of either move the row and say nothing new that day.
	r.sold("3", "active", meta, "pdt_monthly")

	if err := r.another("4", "active", meta); err != nil || r.mail.count() != before+1 {
		t.Errorf("renewals: %v, %d emails", err, r.mail.count()-before)
	}

	// The one in the row ends; the other's next charge puts the plan back.
	if err := r.another("5", "cancelled", meta); err != nil {
		t.Fatal(err)
	}

	r.holds(t, "the one in the row ended", "sub_2", "cancelled", Free)
	r.sold("6", "active", meta, "pdt_monthly")
	r.holds(t, "the other was billed", "sub_1", "active", Pro)

	if r.mail.count() != before+1 {
		t.Errorf("%d emails", r.mail.count()-before)
	}
}

// A subscription on hold or paused keeps its place against events of another
// that carry no mark.
func TestASubscriptionOnHoldOrPausedKeepsItsPlace(t *testing.T) {
	for _, held := range []string{"on_hold", "paused"} {
		r := newOfferRig(t, Price{12, 99})
		plain := map[string]any{"team_id": fmt.Sprint(r.s.TeamID), "plan": "pro"}

		r.sold("1", "active", plain, "pdt_monthly")
		r.sold("2", held, plain, "pdt_monthly")

		sub, _, err := r.repo.SubscriptionByTeam(context.Background(), r.s.TeamID)
		if err != nil {
			t.Fatal(err)
		}

		was, plan := sub.Status, r.plan()

		if err := r.another("3", "active", plain); statusOf(err) != 422 {
			t.Errorf("%s: an active one without a mark: %v", held, err)
		}

		for i, status := range []string{"pending", "cancelled"} {
			if err := r.another(fmt.Sprint("x", i), status, plain); err != nil {
				t.Errorf("%s, then %s: %v", held, status, err)
			}

			r.holds(t, held+", then "+status, "sub_1", was, plan)
		}

		// Its own events are matched by its ID, mark or none.
		r.sold("4", "active", plain, "pdt_monthly")
		r.holds(t, held+", paid again", "sub_1", "active", Pro)
	}
}

// A confirmed move of the alert address is told to the sign-in address.
func TestAConfirmedAlertAddressIsToldToTheSignInAddress(t *testing.T) {
	r, _ := githubRig(t)
	ada := r.browser(t)
	ada.signUp("ada@example.com", goodOne)

	taken := 0
	r.h.Profiles.SetTakeNotice(func(context.Context) (func(), bool) { taken++; return func() { taken-- }, true })

	ask := func(address string) string {
		r.clk.add(25 * time.Hour)

		if _, _, err := ada.do(r.h.AlertEmailAsk, url.Values{"csrf": {ada.session().CSRF}, "email": {address}}, nil); err != nil {
			t.Fatal(err)
		}

		return r.alertToken()
	}

	confirm := func(address string) Message {
		t.Helper()

		token := ask(address)
		before := r.mail.count()

		if _, err := r.confirmAlert(token); err != nil {
			t.Fatal(err)
		}

		if r.mail.count() != before+1 {
			t.Fatalf("%s: %d emails", address, r.mail.count()-before)
		}

		return r.mail.last()
	}

	m := confirm("alerts@example.net")

	for _, want := range []string{"went to a***@example.com before. They go to a***@example.net from now on.", "Go back to my sign-in address", "/app/settings#alert-email", forgotPath} {
		if m.To != "ada@example.com" || !strings.Contains(m.Text, want) {
			t.Errorf("told %s, without %q: %s", m.To, want, m.Text)
		}
	}

	if taken != 1 {
		t.Errorf("%d taken from the day", taken)
	}

	// One that is not sent is not counted, and the move stands.
	token := ask("third@example.org")
	r.h.Profiles.mail = failingMail{errors.New("down")}
	taken = 0

	if _, err := r.confirmAlert(token); err != nil || taken != 0 {
		t.Errorf("a failed send: %v, %d taken", err, taken)
	}
}

type failingMail struct{ err error }

func (f failingMail) Send(context.Context, Message) error { return f.err }

// The page that says GitHub will be linked offers no other email that would
// not link it: it sends the visitor through GitHub again, which does.
func TestAnotherEmailOnTheGitHubPathStillLinksIt(t *testing.T) {
	r, g := githubRig(t)
	g.emails = []githubEmail{{"ada@example.com", true, true}}
	r.browser(t).signUp("ada@example.com", goodOne)

	b := r.browser(t)

	for i := range 2 {
		page, _, err := b.github("good", "")
		if err != nil || !strings.Contains(page, "GitHub is then linked") || !strings.Contains(page, `href="/auth/github`) || strings.Contains(page, `name="again"`) {
			t.Fatalf("time %d: %v: %s", i, err, page)
		}
	}

	b.openMail()

	if b.session() == nil || len(r.repo.github) != 1 {
		t.Errorf("signed in: %v, %d GitHub links", b.session() != nil, len(r.repo.github))
	}
}
