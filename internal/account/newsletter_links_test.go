package account

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
)

// I113: opening a link of the weekly email, by GET (and so by HEAD), changes
// nothing; the button's POST acts.
func TestI113OpeningAWeeklyEmailLinkChangesNothing(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	if _, err := r.req(r.h.NewsletterSubscribe, exchange("", url.Values{"email": {"ada@example.com"}}), ""); err != nil {
		t.Fatal(err)
	}

	token := newsToken(t, r.mail, "/newsletter/confirm")

	open := func(h gofr.Handler, token string) (string, int) {
		t.Helper()

		ex := exchange("", nil)
		ex.Query.Set("token", token)

		out, err := r.req(h, ex, "")

		status := http.StatusOK
		if err != nil {
			status = statusOf(err)
		}

		if got := ex.ResponseHeader("Referrer-Policy"); got != "strict-origin" {
			t.Errorf("Referrer-Policy = %q", got)
		}

		if got := ex.ResponseHeader("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q", got)
		}

		if len(ex.ResponseCookies()) != 0 {
			t.Errorf("a cookie was set: %v", ex.ResponseCookies())
		}

		return html(t, out), status
	}

	// press is the button's POST: the token in the form, no session, no cookie.
	press := func(h gofr.Handler, token string) (string, int) {
		t.Helper()

		ex := exchange("", url.Values{"token": {token}})
		ex.Header.Set("Sec-Fetch-Site", "same-origin")

		out, err := r.req(h, ex, "")
		if err != nil {
			return html(t, out), statusOf(err)
		}

		return html(t, out), http.StatusOK
	}

	state := func() fakeNews {
		t.Helper()

		r.repo.mu.Lock()
		defer r.repo.mu.Unlock()

		return *r.repo.news["ada@example.com"]
	}

	unchanged := func(name string, h gofr.Handler, button string) {
		t.Helper()

		before := state()

		for range 2 {
			body, status := open(h, token)
			if status != http.StatusOK || !strings.Contains(body, `name="token" value="`+token+`"`) ||
				!strings.Contains(body, button) || strings.Count(body, "<button") != 1 || strings.Contains(body, "ada@example.com") {
				t.Fatalf("%s: HTTP %d, %q", name, status, body)
			}
		}

		if state() != before {
			t.Fatalf("%s: opening the link changed %+v to %+v", name, before, state())
		}
	}

	unchanged("confirm, pending", r.h.NewsletterConfirmPage, "Confirm my address")
	unchanged("unsubscribe, pending", r.h.NewsletterUnsubscribePage, "Unsubscribe")

	for range 2 {
		if body, status := press(r.h.NewsletterConfirm, token); status != http.StatusOK || !strings.Contains(body, "You are subscribed") {
			t.Fatalf("confirm: HTTP %d, %q", status, body)
		}

		if s := state(); !s.confirmed || s.unsubscribed {
			t.Fatalf("after confirming: %+v", s)
		}
	}

	unchanged("unsubscribe, subscribed", r.h.NewsletterUnsubscribePage, "Unsubscribe")

	for range 2 {
		if body, status := press(r.h.NewsletterUnsubscribe, token); status != http.StatusOK || !strings.Contains(body, "You are unsubscribed") {
			t.Fatalf("unsubscribe: HTTP %d, %q", status, body)
		}

		if !state().unsubscribed {
			t.Fatal("not unsubscribed")
		}
	}

	// The old confirm link has no button now, and pressing it anyway does nothing.
	if body, status := open(r.h.NewsletterConfirmPage, token); status != http.StatusNotFound || strings.Contains(body, "<button") {
		t.Fatalf("confirm page after unsubscribing: HTTP %d, %q", status, body)
	}

	if _, status := press(r.h.NewsletterConfirm, token); status != http.StatusNotFound || !state().unsubscribed {
		t.Fatalf("confirm after unsubscribing: HTTP %d, %+v", status, state())
	}

	for name, h := range map[string]gofr.Handler{"confirm": r.h.NewsletterConfirmPage, "unsubscribe": r.h.NewsletterUnsubscribePage} {
		for _, bad := range []string{"", "nope"} {
			if body, status := open(h, bad); status != http.StatusNotFound || strings.Contains(body, "<button") {
				t.Errorf("%s page with token %q: HTTP %d, %q", name, bad, status, body)
			}
		}
	}
}

// I113: the token alone is enough for the POST, whatever the browser says of
// where it comes from, and without it nothing is done.
func TestI113TheWeeklyEmailPostNeedsOnlyTheToken(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	for name, headers := range map[string]map[string]string{
		"no header":        {},
		"Origin null":      {"Origin": "null"},
		"null, cross-site": {"Origin": "null", "Sec-Fetch-Site": "cross-site"},
		"cross-site":       {"Sec-Fetch-Site": "cross-site"},
		"another's origin": {"Origin": "https://mail.example", "Sec-Fetch-Site": "cross-site"},
	} {
		sub := &fakeNews{hash: HashToken("good")}
		r.repo.news["ada@example.com"] = sub

		post := func(h gofr.Handler, token string) error {
			ex := exchange("", url.Values{"token": {token}})
			for k, v := range headers {
				ex.Header.Set(k, v)
			}

			_, err := r.req(h, ex, "")

			return err
		}

		for _, bad := range []string{"", "nope"} {
			for _, h := range []gofr.Handler{r.h.NewsletterConfirm, r.h.NewsletterUnsubscribe} {
				if err := post(h, bad); statusOf(err) != http.StatusNotFound {
					t.Errorf("%s, token %q: %v, want 404", name, bad, err)
				}
			}
		}

		if sub.confirmed || sub.unsubscribed {
			t.Fatalf("%s: a bad token changed %+v", name, *sub)
		}

		if err := post(r.h.NewsletterConfirm, "good"); err != nil || !sub.confirmed {
			t.Errorf("%s: confirm: %v, %+v", name, err, *sub)
		}

		if err := post(r.h.NewsletterUnsubscribe, "good"); err != nil || !sub.unsubscribed {
			t.Errorf("%s: unsubscribe: %v, %+v", name, err, *sub)
		}
	}

	// The token may be in the address instead of the form.
	r.repo.news["ada@example.com"] = &fakeNews{hash: HashToken("good")}
	ex := exchange("", url.Values{"List-Unsubscribe": {"One-Click"}})
	ex.Query.Set("token", "good")

	if _, err := r.req(r.h.NewsletterUnsubscribe, ex, ""); err != nil || !r.repo.news["ada@example.com"].unsubscribed {
		t.Fatalf("a POST to the link's address: %v", err)
	}
}

// A link that does not work says so once.
func TestABadWeeklyEmailLinkSaysItOnce(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	for why, h := range map[string]gofr.Handler{
		"This confirmation link is not valid": r.h.NewsletterConfirmPage,
		"This unsubscribe link is not valid":  r.h.NewsletterUnsubscribePage,
	} {
		out, err := r.req(h, exchange("", nil), "")
		if page := html(t, out); statusOf(err) != http.StatusNotFound || strings.Count(page, why) != 1 {
			t.Errorf("%s: %v, %q", why, err, page)
		}
	}
}

// I113: with nothing connected, so that the weekly email is coming soon, the
// links in mail already sent still open their page and its button still acts.
func TestI113TheLinksWorkWhileTheWeeklyEmailIsComingSoon(t *testing.T) {
	r := newLaunchRig(t, nothing)
	r.repo.news["ada@example.com"] = &fakeNews{hash: HashToken("old"), confirmed: true}

	ex := exchange("", nil)
	ex.Query.Set("token", "old")

	out, err := r.req(r.h.NewsletterUnsubscribePage, ex, "")
	if err != nil || !strings.Contains(html(t, out), "<button") {
		t.Fatalf("page: %v, %v", bodyOf(out), err)
	}

	if _, err := r.req(r.h.NewsletterUnsubscribe, exchange("", url.Values{"token": {"old"}}), ""); err != nil {
		t.Fatal(err)
	}

	if !r.repo.news["ada@example.com"].unsubscribed {
		t.Fatal("not unsubscribed")
	}

	// The confirm page does not promise the email a second time.
	r.repo.news["ada@example.com"] = &fakeNews{hash: HashToken("old")}

	out, err = r.req(r.h.NewsletterConfirmPage, ex, "")
	if page := html(t, out); err != nil || !strings.Contains(page, "The weekly email has not started yet.") || strings.Contains(page, "coming soon") {
		t.Fatalf("confirm page: %v, %q", err, page)
	}
}
