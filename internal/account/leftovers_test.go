package account

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// The email that a password was set names every way in there is to check.
func TestThePasswordEmailNamesWhatToCheck(t *testing.T) {
	for github, r := range map[bool]*handlerRig{false: pwRig(t), true: func() *handlerRig { r, _ := githubRig(t); return r }()} {
		b := r.browser(t)
		b.signUp("ada@example.com", goodOne)

		token, err := r.h.Auth.ChangePassword(context.Background(), b.session(), "", "another-fine-one-1", true)
		if err != nil {
			t.Fatal(err)
		}

		b.jar[SessionCookie] = token
		m := r.mail.last()

		page, _, err := b.do(r.h.PasswordPage, nil, nil)
		if err != nil {
			t.Fatal(err)
		}

		for name, text := range map[string]string{"text": m.Text, "html": m.HTML, "page": page} {
			if !strings.Contains(text, "your passkeys,") || strings.Contains(text, "your passkeys, Continue with GitHub,") != github {
				t.Errorf("GitHub %v, %s: %s", github, name, text)
			}
		}
	}
}

// The end of the other sessions failing does not keep the news of a removed
// way in from the person.
func TestARemovedGitHubIsToldWhenTheOtherSessionsStay(t *testing.T) {
	r, g := githubRig(t)
	g.emails = []githubEmail{{"ada@example.com", true, true}}
	b := r.browser(t)

	if _, _, err := b.github("good", ""); err != nil {
		t.Fatal(err)
	}

	links, err := r.h.Auth.GitHubLinks(context.Background(), b.session())
	if err != nil || len(links) != 1 {
		t.Fatal(links, err)
	}

	s := b.session()
	r.h.Auth.repo = keepsSessions{r.h.Auth.repo}
	before := r.mail.count()

	if err := r.h.Auth.UnlinkGitHub(context.Background(), s, 4242, false); !errors.Is(err, ErrProveFirst) {
		t.Fatal(err)
	}

	var id uint64
	for k := range r.repo.github {
		id = k
	}

	if err := r.h.Auth.UnlinkGitHub(context.Background(), s, id, true); !errors.Is(err, errDown) || r.mail.count() != before+1 {
		t.Errorf("%v, %d emails", err, r.mail.count()-before)
	}
}

type keepsSessions struct{ AuthRepo }

func (keepsSessions) DeleteOtherSessions(context.Context, uint64, string) error { return errDown }

// A way to GitHub that was to link it opens no account once its session is
// over.
func TestALinkWhoseSessionEndedOpensNoAccount(t *testing.T) {
	r, g := githubRig(t)
	g.emails = []githubEmail{{"other@example.com", true, true}}
	ada := r.browser(t)
	ada.signUp("ada@example.com", goodOne)

	if _, _, err := ada.do(r.h.GitHubLink, url.Values{"csrf": {ada.session().CSRF}}, nil); err != nil {
		t.Fatal(err)
	}

	delete(ada.jar, SessionCookie)
	state, _, _ := strings.Cut(ada.jar[githubCookie], ".")
	users := len(r.repo.users)

	page, _, err := ada.do(r.h.GitHubCallback, nil, url.Values{"code": {"good"}, "state": {state}})
	if statusOf(err) != 403 || !strings.Contains(page, "link GitHub again") || len(r.repo.users) != users || len(r.repo.github) != 0 || ada.session() != nil {
		t.Errorf("%v, %d new accounts, %d links", err, len(r.repo.users)-users, len(r.repo.github))
	}
}

// An email about a way in that is not sent is on the activity page.
func TestAnUnsentNoticeIsOnTheActivityPage(t *testing.T) {
	r := pwRig(t)
	log := &fakeAuditRepo{users: r.repo}
	r.h.Auth.audit = NewAudit(log, 0, r.clk.now, nil)
	b := r.browser(t)
	b.signUp("ada@example.com", goodOne)

	noted := func(action string) (n int) {
		for _, row := range log.rows {
			if row.Action == action {
				n++
			}
		}

		return n
	}

	// One the service did not confirm may have gone out.
	r.mail.down = errors.New("timeout")
	token, err := r.h.Auth.ChangePassword(context.Background(), b.session(), "", "another-fine-one", true)
	if err != nil {
		t.Fatal(err)
	}

	b.jar[SessionCookie], r.mail.down = token, nil

	if noted(ActNoticeUnsure) != 1 || noted(ActNoticeUnsent) != 0 {
		t.Errorf("a late answer: %d unsure and %d unsent", noted(ActNoticeUnsure), noted(ActNoticeUnsent))
	}

	for i := range toldADay {
		token, err := r.h.Auth.ChangePassword(context.Background(), b.session(), "", "another-fine-one-"+strings.Repeat("x", i+1), true)
		if err != nil {
			t.Fatal(err)
		}

		b.jar[SessionCookie] = token
	}

	if noted(ActNoticeUnsent) != 1 || noted(ActNoticeUnsure) != 1 {
		t.Errorf("%d notes of an unsent email, want 1", noted(ActNoticeUnsent))
	}
}

// The operators' email about a free Pro is one of the day's emails.
func TestTheFreeProEmailCountsInTheDay(t *testing.T) {
	r := newFreeRig(t)
	room := 1
	r.h.Auth.SetTakeMail(func(context.Context) (func(), bool) {
		if room == 0 {
			return nil, false
		}

		room--

		return func() { room++ }, true
	})
	r.mail.down = errors.New("mail is down")

	if to, err := r.press("do", "give-mail", "email", "ada@example.com", "last", "2026-12-31"); err != nil || !strings.HasSuffix(to, "done=unsent") || room != 1 {
		t.Fatalf("a failed send: %q, %v, %d left", to, err, room)
	}

	r.mail.down, room = nil, 0

	page, err := r.press("do", "mail", "id", idText(r.one().ID))
	if statusOf(err) != 429 || !strings.Contains(page, "emails are used up") || len(r.mail.sent) != 0 {
		t.Errorf("no room: %v, %d emails", err, len(r.mail.sent))
	}

	if to, err := r.press("do", "give-mail", "email", "bob@example.com", "last", "2026-12-31"); err != nil || !strings.HasSuffix(to, "done=used") {
		t.Errorf("%q, %v", to, err)
	}

	room = 1

	if _, err := r.press("do", "mail", "id", idText(r.one().ID)); err != nil || len(r.mail.sent) != 1 || room != 0 {
		t.Errorf("%v, %d emails, %d left", err, len(r.mail.sent), room)
	}
}

// The terms speak of offers while one is on or somebody still pays one's price.
func TestTheTermsSpeakOfOffersWhileOneIsOnOrPaid(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	ctx := context.Background()

	terms := func(step string, want bool) {
		t.Helper()

		if err := r.h.Offers.Load(ctx); err != nil {
			t.Fatal(err)
		}

		if got := r.h.Offers.Quote(ctx, "").OfferTerms; got != want {
			t.Errorf("%s: %v, want %v", step, got, want)
		}
	}

	terms("no offer", false)

	id := r.draft("Launch offer", "2026-10-04", "2026-10-25")
	if w := r.turnOn(id); w != "" {
		t.Fatal(w)
	}

	terms("an offer is on", true)

	r.sold("1", "active", r.marked(), "pdt_monthly")

	sub, _, err := r.repo.SubscriptionByTeam(ctx, r.s.TeamID)
	if err != nil {
		t.Fatal(err)
	}

	p, _, _ := r.repo.SoldPriceOf(ctx, Dodo, sub.ExternalID)
	if p.OfferID, err = strconv.ParseUint(id, 10, 64); err != nil {
		t.Fatal(err)
	}

	if p.USD == 0 {
		t.Fatal("no price noted")
	}

	r.repo.sold[sub.ExternalID] = p

	r.clk.add(90 * 24 * 3600e9)
	terms("over, and still paid", true)

	r.sold("2", "cancelled", r.marked(), "pdt_monthly")
	terms("over, and nobody pays it", false)
}

// A yearly subscription whose price is not known is counted as yearly.
func TestAYearlySubscriptionWithoutAPriceIsNotedAsYearly(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	r.sold("1", "active", map[string]any{"team_id": idText(r.s.TeamID), "plan": "pro"}, "pdt_yearly")

	if n, err := r.h.Offers.YearlyUnpriced(context.Background()); err != nil || n != 1 {
		t.Errorf("%d, %v", n, err)
	}
}
