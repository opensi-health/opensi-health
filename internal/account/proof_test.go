package account

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// A session by itself adds no way in: not GitHub, and so no sign-in with it
// that would count as a proof, no password and no passkey.
func TestASessionAloneAddsNoWayIn(t *testing.T) {
	r, g := githubRig(t)
	g.emails = []githubEmail{{"other@example.net", true, true}}

	ada := r.browser(t)
	ada.signUp("ada@example.com", goodOne)

	b := r.browser(t)
	b.jar[SessionCookie] = ada.jar[SessionCookie]

	if to := b.linkFromSettings(); to != githubManage || len(r.repo.github) != 0 || b.jar[githubLinkCookie] != "" {
		t.Fatalf("linked without a proof: to %s, %d links", to, len(r.repo.github))
	}

	page, _, err := b.do(r.h.GitHubPage, nil, nil)
	if err != nil || !strings.Contains(page, githubManage+"/prove") || strings.Contains(page, githubManage+`/link"`) {
		t.Errorf("the page does not ask who it is first: %v", err)
	}

	// The way to GitHub without a mark, or with a made one, links nothing to
	// the account.
	for _, mark := range []string{"", "9999999999.0000"} {
		c := r.browser(t)
		c.jar[SessionCookie] = ada.jar[SessionCookie]

		_, away, _ := c.do(r.h.GitHubStart, nil, nil)
		u, _ := url.Parse(away)

		if mark != "" {
			c.jar[githubLinkCookie] = mark
		}

		if _, _, err := c.do(r.h.GitHubCallback, nil, url.Values{"code": {"good"}, "state": {u.Query().Get("state")}}); err != nil {
			t.Fatal(err)
		}

		if links, _ := r.repo.GitHubLinks(context.Background(), ada.session().UserID); len(links) != 0 {
			t.Fatalf("mark %q: ada has %d links", mark, len(links))
		}
	}

	own := r.browser(t)
	if _, _, err := own.github("good", ""); err != nil {
		t.Fatal(err)
	}

	if s := own.session(); s == nil || s.Email == "ada@example.com" {
		t.Errorf("GitHub signs in as %+v", s)
	}

	// Nor does the session by itself set a password or add a passkey.
	_, _, _ = b.do(r.h.PasswordPost, url.Values{"csrf": {b.session().CSRF}, "password": {"another long pass phrase 77"}}, nil)

	if _, err := r.h.Auth.PasskeyAskNew(context.Background(), b.session(), r.h.Auth.IsProved(b.session(), b.jar[provedCookie])); !errors.Is(err, ErrProveFirst) {
		t.Errorf("a new passkey: %v", err)
	}

	if err := r.browser(t).enter("ada@example.com", goodOne); err != nil {
		t.Errorf("the password changed: %v", err)
	}
}

// The mark of a way to GitHub ends.
func TestTheMarkOfAWayToGitHubEnds(t *testing.T) {
	r, _ := githubRig(t)
	ada := r.browser(t)
	ada.signUp("ada@example.com", goodOne)

	s := ada.session()
	mark := r.h.Auth.githubLinkMark("state", s)

	if !r.h.Auth.githubLinkMarked(mark, "state", s) || r.h.Auth.githubLinkMarked(mark, "other", s) {
		t.Fatal("the mark is not this way's")
	}

	r.clk.add(oauthTTL + time.Second)

	if r.h.Auth.githubLinkMarked(mark, "state", s) {
		t.Error("the mark still counts")
	}
}

func TestRemovingGitHubTakesAProofAndIsTold(t *testing.T) {
	r, g := githubRig(t)
	g.emails = []githubEmail{{"ada@example.com", true, true}}

	ada := r.browser(t)
	ada.signUp("ada@example.com", goodOne)
	ada.linkFromSettings()

	proof := ada.jar[provedCookie]
	delete(ada.jar, provedCookie)

	remove := func() string {
		_, to, err := ada.do(r.h.GitHubRemove, url.Values{"csrf": {ada.session().CSRF}, "id": {"42"}}, nil)
		if err != nil {
			t.Fatal(err)
		}

		return to
	}

	mails := r.mail.count()

	if to := remove(); to != githubManage || len(r.repo.github) != 1 || r.mail.count() != mails {
		t.Fatalf("removed without a proof: %s", to)
	}

	// The password of now is one, and leads back to the page.
	if _, to, err := ada.do(r.h.GitHubProve, url.Values{"csrf": {ada.session().CSRF}, "current": {goodOne}}, nil); err != nil || to != githubManage {
		t.Fatalf("prove: %s %v", to, err)
	}

	if ada.jar[provedCookie] == "" || proof == "" {
		t.Fatal("no mark of the proof")
	}

	if page, _, _ := ada.do(r.h.GitHubPage, nil, nil); !strings.Contains(page, githubManage+"/remove") {
		t.Error("the page offers no removal after the proof")
	}

	if to := remove(); to != "/app/settings?msg=github_removed" || len(r.repo.github) != 0 {
		t.Fatalf("removed: %s", to)
	}

	if m := r.mail.last(); r.mail.count() != mails+1 || m.To != "ada@example.com" || m.Subject != "GitHub was removed from your OpenSI Health account" {
		t.Errorf("the email about it: %+v", m.Subject)
	}

	if err := r.h.Auth.UnlinkGitHub(context.Background(), ada.session(), 42, false); !errors.Is(err, ErrProveFirst) {
		t.Errorf("without a proof: %v", err)
	}
}

func TestADiscountCodeFitsDodo(t *testing.T) {
	for _, name := range []string{"", "Launch offer", "Black Friday 2026 sale", "Ünï", strings.Repeat("x", 40)} {
		if code := discountCode(name); len(code) < 10 || len(code) > 16 || !regexp.MustCompile(`^[A-Z0-9]+$`).MatchString(code) {
			t.Errorf("%q: %q", name, code)
		}
	}
}

// A price counts from the metadata only when the site's own checkout wrote
// it, and a checkout with a code is open for an hour.
func TestThePriceComesOnlyFromOurCheckout(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})

	if _, err := r.buy("price", "1200"); err != nil {
		t.Fatal(err)
	}

	if _, ok := r.dodo.last["session_expires_in_minutes"]; ok {
		t.Error("a checkout without a code has a shorter life")
	}

	if why := r.turnOn(r.draft("Launch offer", "2026-10-04", "2026-10-25")); why != "" {
		t.Fatal(why)
	}

	if _, err := r.buy("price", "900"); err != nil {
		t.Fatal(err)
	}

	if got := r.dodo.last["session_expires_in_minutes"]; got != 60.0 {
		t.Errorf("a checkout with a code lives %v minutes", got)
	}

	ours := r.dodo.last["metadata"].(map[string]any)
	changed := map[string]any{}

	for k, v := range ours {
		changed[k] = v
	}

	changed["usd"] = "1"

	for name, meta := range map[string]map[string]any{
		"typed":   {"team_id": ours["team_id"], "plan": "pro", "period": "month", "usd": "1", "offer_id": "1"},
		"changed": changed,
	} {
		r.sold(name, "active", meta, "pdt_monthly")

		if len(r.repo.sold) != 0 {
			t.Errorf("%s: kept %+v", name, r.repo.sold)
		}

		page := r.pages(r.cookie, "/app/billing")
		if !strings.Contains(page, `id="pays-unknown"`) || strings.Contains(page, `id="pays"`) {
			t.Errorf("%s: Billing names a price", name)
		}
	}

	r.sold("ours", "active", ours, "pdt_monthly")

	if p := r.repo.sold["sub_1"]; p.USD != 9 || p.OfferID == 0 {
		t.Errorf("ours: kept %+v", p)
	}
}

// /admin asks for the prices it lacks all at once, and waits a few seconds in
// all.
func TestReadingPricesDoesNotHoldAdmin(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})

	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		_, _ = io.ReadAll(req.Body)
		select {
		case <-req.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)

	r.h.Billing.dodoAPI = srv.URL

	for i := range priceReads {
		id := "sub_" + strconv.Itoa(i)
		r.repo.subs[uint64(100+i)] = store.Subscription{TeamID: uint64(100 + i), Provider: Dodo, ExternalID: id, Plan: "pro", Status: "active"}
	}

	start := time.Now()
	r.h.Billing.ReadUnpriced(context.Background())

	if took := time.Since(start); took > priceWait+time.Second {
		t.Errorf("waited %s", took)
	}
}
