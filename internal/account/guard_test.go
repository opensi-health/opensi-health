package account

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// A sign-in link opened in a browser that did not ask for it waits for a
// press, says why, and takes nothing that was typed in that browser along.
func TestALinkFromElsewhereWaitsForAPress(t *testing.T) {
	r := newServicesRig(t)

	page := func(cookies string) string {
		ex := exchange("", nil)
		ex.Header.Set("Cookie", cookies)

		out, err := r.req(r.h.MagicConfirmPage, ex, "")
		if err != nil {
			t.Fatal(err)
		}

		return html(t, out)
	}

	if p := page(linkCookie + "=abc; " + halfCookie + "=def"); !strings.Contains(p, `id="magic-confirm"`) {
		t.Error("in the browser that asked, the page does not go on by itself")
	}

	if p := page(linkCookie + "=abc"); strings.Contains(p, "magic-confirm") || !strings.Contains(p, "Go on only if you asked for it.") {
		t.Error("in another browser the page goes on by itself")
	}

	if err := r.h.Auth.RequestMagicLink(context.Background(), "eve@example.com", "203.0.113.9"); err != nil {
		t.Fatal(err)
	}

	_, token, _ := strings.Cut(r.mail.last().Text, "/auth/magic?token=")
	token, _, _ = strings.Cut(token, "\n")

	ex := exchange("", url.Values{"next": {startPath}})
	ex.Header.Set("Cookie", linkCookie+"="+token+"; "+watchCookie+"="+url.QueryEscape("https://secret-project.example.com"))

	if _, err := r.req(r.h.MagicConfirm, ex, ""); err != nil {
		t.Fatal(err)
	}

	if c := cookieNamed(ex, watchCookie); c == nil || c.MaxAge >= 0 {
		t.Errorf("the address typed here goes to whoever sent the link: %+v", c)
	}
}

// The code and the link of one email are one: with the link used, the code
// signs nobody in.
func TestTheCodeEndsWithTheLink(t *testing.T) {
	r := newServicesRig(t)

	half, err := r.h.Auth.RequestSignIn(context.Background(), "ada@example.com", "203.0.113.9", "")
	if err != nil {
		t.Fatal(err)
	}

	mail := r.mail.last().Text
	_, token, _ := strings.Cut(mail, "/auth/magic?token=")
	token, _, _ = strings.Cut(token, "\n")
	_, code, _ := strings.Cut(mail, "asked for it: ")
	code, _, _ = strings.Cut(code, "\n")

	if _, err := r.h.Auth.FinishMagicLink(context.Background(), token); err != nil {
		t.Fatal(err)
	}

	if _, err := r.h.Auth.FinishCode(context.Background(), half, code, "203.0.113.9"); err == nil {
		t.Error("the code works after the link")
	}
}

// Codes are counted by visitor, whatever cookie comes with them.
func TestCodesAreCountedByVisitor(t *testing.T) {
	r := newServicesRig(t)
	refused := false

	for range 40 {
		_, err := r.h.Auth.FinishCode(context.Background(), httpx.Token(32), "ABC-234", "2001:db8:1:2::"+string(httpx.Token(1)))
		refused = refused || err == ErrTooMany //nolint:errorlint // the value itself
	}

	if !refused {
		t.Error("40 codes from one network were all looked up")
	}
}

// One address gets a few sign-in emails a day, a network of IPv6 counts as
// one visitor, and a day with no mail left says so.
func TestSignInMailHasLimits(t *testing.T) {
	r := newServicesRig(t)
	ctx := context.Background()
	sent := 0

	for i := range 100 {
		if err := r.h.Auth.RequestMagicLink(ctx, "victim@example.com", "198.51.100."+idText(uint64(i))); err == nil {
			sent++
		}

		r.clk.add(MagicLinkTTL / 3)
	}

	if sent > mailsADay {
		t.Errorf("%d emails to one address in %v", sent, 100*MagicLinkTTL/3)
	}

	sent = 0

	for i := range 30 {
		if err := r.h.Auth.RequestMagicLink(ctx, "p"+idText(uint64(i))+"@example.com", "2001:db8:7:7::"+idText(uint64(i+1))); err == nil {
			sent++
		}
	}

	if sent != 10 {
		t.Errorf("one network was sent %d emails at once", sent)
	}

	// Over a day, a network gets no more than its share of the emails, and an
	// address that one network asked for all day still gets one elsewhere.
	one, many := 0, 0

	for i := range 80 {
		if err := r.h.Auth.RequestMagicLink(ctx, "one@example.com", "203.0.113.5"); err == nil {
			one++
		}

		if err := r.h.Auth.RequestMagicLink(ctx, "m"+idText(uint64(i))+"@example.com", "203.0.113.6"); err == nil {
			many++
		}

		r.clk.add(MagicLinkTTL)
	}

	if one != mailsAPair || many != mailsANetwork {
		t.Errorf("in 20 hours one network got %d emails for one address and another %d in all, want %d and %d", one, many, mailsAPair, mailsANetwork)
	}

	if err := r.h.Auth.RequestMagicLink(ctx, "one@example.com", "203.0.113.7"); err != nil {
		t.Errorf("the same address from another network: %v", err)
	}

	// One IPv6 customer can have many /64s: over a day they are one network.
	wide := 0

	for i := range 60 {
		if err := r.h.Auth.RequestMagicLink(ctx, "w"+idText(uint64(i))+"@example.com", "2001:db8:9:"+strconv.Itoa(i)+"::1"); err == nil {
			wide++
		}
	}

	if wide != mailsANetwork {
		t.Errorf("one /48 was sent %d emails in a day, want %d", wide, mailsANetwork)
	}

	r.h.Auth.SetTakeMail(func(context.Context) bool { return false })

	if err := r.h.Auth.RequestMagicLink(ctx, "new@example.com", "192.0.2.77"); statusOf(err) != http.StatusTooManyRequests || !strings.Contains(err.Error(), "today") {
		t.Errorf("with the day's mail used up: %v", err)
	}
}

// Anybody can register an app, so a request that is wrong sends the browser
// to no address we do not know.
func TestAWrongRequestLeadsNowhere(t *testing.T) {
	r := newServicesRig(t)

	for back, away := range map[string]bool{"https://evil.example.net/phish": false, claudeBack: true, "http://127.0.0.1:3118/callback": true} {
		_, reg := r.register("App", back)
		client, _ := reg["client_id"].(string)

		to, _, err := r.authorize(askOf(client, back, "response_type", "x"))
		if gone := strings.HasPrefix(to, back); gone != away || !away && statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s: %.80q, %v", back, to, err)
		}
	}
}

func TestARedirectHostIsPlain(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://claude.ai%E3%80%82evil.com/": false, "https://claude.ai%2eevil.com/": false, "https://evil.example.com/cb": true, "http://[::1]:99/cb": true, "http://localhost:1/cb": true,
	} {
		if got := goodRedirect(raw); got != want {
			t.Errorf("%s: %v", raw, got)
		}
	}
}

// A path with a semicolon comes back from the sign-in as it was typed.
func TestTheTypedAddressIsKeptWhole(t *testing.T) {
	r := newServicesRig(t)
	_, _, set := r.watchForm("", "https://a.example.com/x;y=1")

	cookie, _ := r.teamOn("ada@example.com", "free")
	if _, err := r.req(r.h.WatchStart, withAsk(exchange(cookie, nil), set), ""); err != nil {
		t.Fatal(err)
	}

	for _, v := range r.repo.Rows {
		if v.Address != "https://a.example.com/x;y=1" {
			t.Errorf("watched: %s", v.Address)
		}
	}
}

// The confirm emails of the weekly email have limits as well: a network and an
// address get a few a day, and each that goes out is one of the site's.
func TestConfirmMailHasLimits(t *testing.T) {
	repo, mail, clk := newFakeRepo(), &fakeMailer{}, newClock()
	ctx := context.Background()
	n := NewNewsletter(repo, mail, "https://health.example", "s3cret", clk.now)
	taken, room := 0, true
	n.Budget = func(context.Context) (func(), bool) {
		if room {
			taken++
		}

		return func() { taken-- }, room
	}

	count := func(times int, email, ip func(i int) string) int {
		sent := 0

		for i := range times {
			if n.Subscribe(ctx, email(i), ip(i)) == nil {
				sent++
			}

			clk.add(20 * time.Minute)
		}

		return sent
	}

	one := count(60, func(i int) string { return "n" + strconv.Itoa(i) + "@example.com" }, func(i int) string { return "2001:db8:4:" + strconv.Itoa(i) + "::1" })
	same := count(60, func(int) string { return "same@example.com" }, func(i int) string { return "198.51.100." + strconv.Itoa(i+1) })

	if one != 10 || same != 3 || taken != one+same {
		t.Errorf("in 20 hours: %d to one network, %d to one address, %d of the site's emails", one, same, taken)
	}

	room = false

	if err := n.Subscribe(ctx, "late@example.com", "192.0.2.9"); statusOf(err) != http.StatusTooManyRequests || !strings.Contains(err.Error(), "00:00 UTC") {
		t.Errorf("with the day's mail used up: %v", err)
	}

	// Somebody who is on the list already gets no mail and uses none up.
	room, taken = true, 0

	if ok, err := n.Confirm(ctx, n.token("same@example.com")); err != nil || !ok {
		t.Fatalf("confirm: %v %v", ok, err)
	}

	clk.add(24 * time.Hour)

	if err := n.Subscribe(ctx, "same@example.com", "192.0.2.10"); err != nil || taken != 0 {
		t.Errorf("an address on the list: %v, %d emails", err, taken)
	}
}
