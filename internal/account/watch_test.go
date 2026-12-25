package account

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/myservices"
)

// services the rig knows, by slug.
func withCatalog(r *servicesRig) {
	refs := []ServiceRef{{ID: 1, Slug: "openai", Name: "OpenAI API", Label: "OpenAI", Aliases: []string{"chatgpt"}}, {ID: 2, Slug: "vercel", Name: "Vercel"}}
	r.h.d.ServiceList = func() []ServiceRef { return refs }
	r.h.d.Services = func(slug string) (uint32, string, bool) {
		for _, ref := range refs {
			if ref.Slug == slug {
				return ref.ID, ref.Name, true
			}
		}

		return 0, "", false
	}
}

// watchForm posts the page's one field and returns where it leads, the page,
// and the cookie it set.
func (r *servicesRig) watchForm(cookie, address string) (to, page string, set *http.Cookie) {
	r.t.Helper()

	ex := exchange(cookie, url.Values{"address": {address}})
	ex.Header.Set("Origin", "https://health.example")

	out, err := r.req(r.h.WatchPost, ex, "")
	if to, ok := out.(response.Redirect); ok && to.URL == tellPath {
		// The browser goes on to the second step, with its cookie.
		set = cookieNamed(ex, watchCookie)

		if out, err = r.req(r.h.WatchTell, withAsk(exchange(cookie, nil), set), ""); err != nil {
			r.t.Fatal(err)
		}

		return "", html(r.t, out), set
	} else if ok {
		return to.URL, "", cookieNamed(ex, watchCookie)
	}

	if page := html(r.t, out); err != nil {
		return "refused", page, cookieNamed(ex, watchCookie)
	} else {
		return "", page, cookieNamed(ex, watchCookie)
	}
}

// From the page: type the address, sign in, done. The address is never in an
// address of ours.
func TestWatchFromThePage(t *testing.T) {
	r := newServicesRig(t)

	to, first, set := r.watchForm("", "MyApp.example.com")
	r.must("the first check", first, "myapp.example.com answers", "It took 120 ms at our first check.", "Where should we tell you when it stops answering?", `value="/app/services/start?w=`)

	if to != "" || set == nil || !set.HttpOnly || !set.Secure || set.Value != "https%3A%2F%2Fmyapp.example.com|1||200|120" {
		t.Fatalf("signed out: %q, %+v", to, set)
	}

	// The sign-in says what it is for.
	ex := withAsk(exchange("", nil), set)
	ex.Query.Set("next", startPath)
	out, _ := r.req(r.h.SigninPage, ex, "")
	r.must("the sign-in page", html(t, out), "Watch myapp.example.com", "where we email you when it stops answering")

	cookie, _ := r.teamOn("ada@example.com", "free")

	out, err := r.req(r.h.WatchStart, withAsk(exchange(cookie, nil), set), "")
	if err != nil || !strings.HasSuffix(location(t, out), "?msg=service_added") || len(r.repo.Rows) != 1 {
		t.Fatalf("after the sign-in: %v, %v, %d watched", out, err, len(r.repo.Rows))
	}

	for id, v := range r.repo.Rows {
		if v.Name != "myapp.example.com" || v.Address != "https://myapp.example.com" {
			t.Errorf("stored as %+v", v)
		}

		page, _ := r.show(cookie, id)
		r.must("its page", page, "Email to ada@example.com", "Up to 4 emails a day go out at once", "Add Slack or Discord", "Which services does it use?")
	}

	// The same again, signed in: it is known, and there is still one.
	if to, _, _ := r.watchForm(cookie, "https://myapp.example.com/"); !strings.HasSuffix(to, "?msg=service_known") || len(r.repo.Rows) != 1 {
		t.Errorf("a second time: %q, %d watched", to, len(r.repo.Rows))
	}

	// Without the cookie nothing is added by opening the address.
	out, err = r.req(r.h.WatchStart, exchange(cookie, nil), "")
	if err != nil || location(t, out) != "/app/services#add-service" || len(r.repo.Rows) != 1 {
		t.Errorf("opened alone: %v, %v", out, err)
	}

	// A link opened in another browser brings the address, sealed, and waits
	// for a press: who opens it may not be who typed it.
	next := regexp.MustCompile(`name="next" value="([^"]*)"`).FindStringSubmatch(first)[1]
	if strings.Contains(next, "myapp") || SafeNext(next) != next {
		t.Errorf("the link says %q", next)
	}

	bob, _ := r.teamOn("bob@example.com", "free")
	open := func(w string) (string, error) {
		ex := exchange(bob, nil)
		ex.Path = startPath
		ex.Query.Set("w", w)

		out, err := r.req(r.h.WatchStart, ex, "")
		if to, ok := out.(response.Redirect); ok {
			return to.URL, err
		}

		return html(t, out), err
	}

	sealed := strings.TrimPrefix(next, startPath+"?w=")
	page, err := open(sealed)

	if r.must("in another browser", page, "Watch it", `value="https://myapp.example.com"`); err != nil || len(r.repo.Rows) != 1 {
		t.Errorf("in another browser: %v, %d watched", err, len(r.repo.Rows))
	}

	// So it does where another address was typed since.
	_, _, later := r.watchForm("", "later.example.com")
	ex = withAsk(exchange(bob, nil), later)
	ex.Path = startPath
	ex.Query.Set("w", sealed)
	out, err = r.req(r.h.WatchStart, ex, "")

	if r.must("with another one typed", html(t, out), "Watch it", `value="https://myapp.example.com"`); err != nil || len(r.repo.Rows) != 1 {
		t.Errorf("with another one typed: %v, %d watched", err, len(r.repo.Rows))
	}

	other, _ := r.h.d.Cipher.Seal([]byte("https://hooks.example.com/secret"))
	for _, w := range []string{"", "x", sealed[1:], base64.RawURLEncoding.EncodeToString(other)} {
		if to, _ := open(w); to != "/app/services#add-service" {
			t.Errorf("w=%q leads to %.80s", w, to)
		}
	}

	// It ends with the sign-in it was made for.
	r.clk.add(watchTTL + 1e9)

	if to, _ := open(sealed); to != "/app/services#add-service" {
		t.Errorf("an old link leads to %.80s", to)
	}

	// The second step is for the browser that typed the address.
	if out, err := r.req(r.h.WatchTell, exchange("", nil), ""); err != nil || location(t, out) != WatchPath {
		t.Errorf("the second step alone: %v, %v", out, err)
	}

	// A form of another site does nothing.
	ex = exchange(cookie, url.Values{"address": {"other.example.com"}})
	ex.Header.Set("Origin", "https://evil.example")

	if _, err := r.req(r.h.WatchPost, ex, ""); statusOf(err) != http.StatusForbidden || len(r.repo.Rows) != 1 || cookieNamed(ex, watchCookie) != nil {
		t.Errorf("from another site: %v, %d watched", err, len(r.repo.Rows))
	}
}

// What must never be opened from our server is refused the same way on the
// page and from an app, before anybody signs in and after.
var refusedAddresses = []string{
	"", " ", "http://myapp.example.com", "localhost", "127.0.0.1", "10.0.0.8", "192.168.1.1", "169.254.169.254", "https://[::1]/", "https://[fd00::1]/", "0x7f000001",
	"2130706433", "metadata.google.internal", "db.internal", "printer.local", "https://user:pw@myapp.example.com/", "https://myapp.example.com:8443/", "https://myapp.example.com/?token=1", "https://myapp.example.com/#x",
	"file:///etc/passwd", "gopher://myapp.example.com/", "https://health.example/", "https://www.health.example/",
}

func TestWatchRefusesWhatItMustNotOpen(t *testing.T) {
	r := newServicesRig(t)
	cookie, s := r.teamOn("ada@example.com", "free")

	for _, a := range refusedAddresses {
		if _, page, _ := r.watchForm(cookie, a); !strings.Contains(page, `role="alert"`) {
			t.Errorf("the page, signed in, took %q", a)
		}

		if _, err := r.h.Watch(context.Background(), s, WatchInput{Address: a}); statusOf(err) != http.StatusBadRequest {
			t.Errorf("an app watched %q: %v", a, err)
		}

		if strings.Contains(a, "health.example") {
			continue // our own is known only to the runner, after the sign-in
		}

		if _, page, set := r.watchForm("", a); !strings.Contains(page, `role="alert"`) || set != nil {
			t.Errorf("the page, signed out, took %q", a)
		}
	}

	if len(r.repo.Rows) != 0 {
		t.Errorf("%d are watched", len(r.repo.Rows))
	}
}

// From an app: the address alone is enough, saying it again adds nothing,
// and what it uses is kept until it is said anew.
func TestWatchFromAnApp(t *testing.T) {
	r := newServicesRig(t)
	withCatalog(r)

	ctx := context.Background()
	_, s := r.teamOn("ada@example.com", "free")

	w, err := r.h.Watch(ctx, s, WatchInput{Address: "myapp.example.com"})
	if err != nil || !w.Added || w.View.Name != "myapp.example.com" || len(w.Uses) != 0 {
		t.Fatalf("watch: %+v, %v", w, err)
	}

	list, err := r.h.WatchList(ctx, s)
	if err != nil || len(list.Projects) != 1 || list.Limit != 20 || !list.MailOnly || len(list.Emails) != 1 || list.Emails[0] != "ada@example.com" {
		t.Fatalf("the list: %+v, %v", list, err)
	}

	w, err = r.h.Watch(ctx, s, WatchInput{Address: "https://myapp.example.com/", Uses: []string{"ChatGPT", "vercel", "OpenAI", "Nonesuch"}})
	if err != nil || w.Added || len(w.Uses) != 2 || len(w.Unknown) != 1 || w.Unknown[0] != "Nonesuch" {
		t.Fatalf("with what it uses: %+v, %v", w, err)
	}

	if w, err = r.h.Watch(ctx, s, WatchInput{Address: "myapp.example.com"}); err != nil || len(w.Uses) != 2 {
		t.Errorf("what it uses was forgotten: %+v, %v", w.Uses, err)
	}

	// Stopping pauses, and another person's app finds nothing.
	_, eve := r.teamOn("eve@example.com", "free")
	if _, err := r.h.StopWatching(ctx, eve, "myapp.example.com"); statusOf(err) != http.StatusNotFound {
		t.Errorf("another person stopped it: %v", err)
	}

	if l, _ := r.h.WatchList(ctx, eve); len(l.Projects) != 0 {
		t.Errorf("another person sees %+v", l.Projects)
	}

	if _, err := r.h.StopWatching(ctx, s, "MYAPP.example.com"); err != nil {
		t.Fatal(err)
	}

	if l, _ := r.h.WatchList(ctx, s); l.Projects[0].View.Shown() != "paused" {
		t.Errorf("after stopping it is %s", l.Projects[0].View.Shown())
	}

	if w, err = r.h.Watch(ctx, s, WatchInput{Address: "myapp.example.com"}); err != nil || !w.Resumed || w.Added || w.View.Shown() == "paused" || len(r.repo.Rows) != 1 {
		t.Errorf("watched again: %+v, %v", w, err)
	}
}

// The plan's number holds for an app as for the page, and so does the number
// of addresses a team may have us look up in an hour.
func TestWatchKeepsTheLimits(t *testing.T) {
	r := newServicesRig(t)
	_, s := r.teamOn("ada@example.com", "free")

	for i := range LimitsFor(Free).Services {
		if _, err := r.h.Watch(context.Background(), s, WatchInput{Address: "s" + idText(uint64(i)) + ".example.com"}); err != nil {
			t.Fatalf("number %d: %v", i+1, err)
		}
	}

	if _, err := r.h.Watch(context.Background(), s, WatchInput{Address: "more.example.com"}); statusOf(err) != http.StatusForbidden {
		t.Errorf("one too many: %v", err)
	}
}

// The services a project uses are ticked on its page, for its team alone.
func TestServiceUses(t *testing.T) {
	r := newServicesRig(t)
	withCatalog(r)

	cookie, _ := r.teamOn("ada@example.com", "free")
	id := r.add(cookie, "Shop", "https://shop.example.com/")
	path := "/app/services/" + idText(id) + "/uses"

	other, _ := r.teamOn("eve@example.com", "free")
	if out, _ := r.post(r.h.ServiceUses, other, path, url.Values{"uses": {"openai"}}, idText(id)); strings.Contains(html(t, out), "Shop") || len(r.auditRig.repo.serviceUses) != 0 {
		t.Error("another team set it")
	}

	out, err := r.post(r.h.ServiceUses, cookie, path, url.Values{"uses": {"openai", "nonesuch"}}, idText(id))
	if err != nil || location(t, out) != "/app/services/"+idText(id)+"?msg=service_uses" {
		t.Fatalf("%v, %v", out, err)
	}

	page, _ := r.show(cookie, id)
	r.must("its page", page, "Each alert says what OpenAI reports at that moment.", `value="openai" checked`)

	if _, err := r.post(r.h.ServiceUses, cookie, path, nil, idText(id)); err != nil || len(r.auditRig.repo.serviceUses[id]) != 0 {
		t.Errorf("none ticked: %v, %v", err, r.auditRig.repo.serviceUses)
	}
}

// When the day's email is used up, its page says so and what to do.
func TestUsedUpMailIsSaid(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")
	id := r.add(cookie, "Shop", "https://shop.example.com/")

	r.h.SetOwnMail(func(context.Context, uint64, Plan) OwnMail { return OwnMail{Used: 4, Limit: 4, Out: true} })

	page, _ := r.show(cookie, id)
	r.must("its page", page, "Email is used up for today:", "Slack, Discord, Google Chat and webhooks have no daily limit.", "Add Slack or Discord")
}

// The first check is for the person who typed the address: it is stored
// nowhere, says what we saw, and comes out of the room of all checks.
func TestTheFirstCheckBeforeASignIn(t *testing.T) {
	r := newServicesRig(t)
	r.sites.down["https://down.example.com"] = true

	_, page, set := r.watchForm("", "down.example.com")
	r.must("a site that fails", page, "down.example.com did not answer our check", "503", "Where should we tell you")

	if set == nil || len(r.repo.Rows) != 0 {
		t.Errorf("cookie %v, %d stored", set, len(r.repo.Rows))
	}

	// One domain gets as many as from any check, and the journey goes on.
	for range myservices.LooksPerDomain {
		_, page, _ = r.watchForm("", "down.example.com")
	}

	r.must("past the domain's share", page, "Watch down.example.com", "Where should we tell you")

	if strings.Contains(page, "did not answer") {
		t.Error("the domain was checked past its share")
	}

	// So does a visitor's number, whatever the address.
	for i := range looksMax {
		_, page, _ = r.watchForm("", "s"+idText(uint64(i))+".example.org")
	}

	r.must("past the visitor's number", page, "Watch s9.example.org", "Where should we tell you")
}

// The box on the home page asks the same page for JSON: what is wrong with an
// address, what the first check saw, or a page to go to.
func TestTheBoxOnTheHomePage(t *testing.T) {
	r := newServicesRig(t)
	r.sites.down["https://down.example.com"] = true

	ask := func(cookie, address, origin string) (watchAnswer, *http.Cookie) {
		ex := exchange(cookie, url.Values{"address": {address}})
		ex.Header.Set("Origin", origin)
		ex.Header.Set("Accept", "application/json")

		out, err := r.req(r.h.WatchPost, ex, "")
		if err != nil {
			t.Fatal(err)
		}

		var a watchAnswer
		if err := json.Unmarshal([]byte(html(t, out)), &a); err != nil {
			t.Fatal(err)
		}

		return a, cookieNamed(ex, watchCookie)
	}

	const here = "https://health.example"

	up, set := ask("", "MyApp.example.com", here)
	if up.Name != "myapp.example.com" || !up.Up || up.MS != 120 || up.Why != "" || !strings.HasPrefix(up.Next, startPath+"?w=") || strings.Contains(up.Next, "myapp") {
		t.Errorf("an address that answers: %+v", up)
	}

	if set == nil || set.Value != "https%3A%2F%2Fmyapp.example.com|1||200|120" {
		t.Errorf("the address does not wait for the sign-in: %+v", set)
	}

	down, _ := ask("", "down.example.com", here)
	if down.Name != "down.example.com" || down.Up || !strings.Contains(down.Why, "503") || down.Next == "" {
		t.Errorf("an address that fails: %+v", down)
	}

	for name, a := range map[string]watchAnswer{"no address": first(ask("", "not an address", here)), "another site": first(ask("", "myapp.example.com", "https://evil.example"))} {
		if a.Error == "" || a.Name != "" || a.Go != "" {
			t.Errorf("%s: %+v", name, a)
		}
	}

	if len(r.repo.Rows) != 0 {
		t.Errorf("%d stored before anybody signed in", len(r.repo.Rows))
	}

	// Past a visitor's number of checks the page of the second step goes on.
	for range looksMax {
		down, _ = ask("", "myapp.example.com", here)
	}

	if down.Go != tellPath {
		t.Errorf("without a check: %+v", down)
	}

	// Signed in, it is watched at once.
	cookie, _ := r.teamOn("ada@example.com", "free")
	if a, _ := ask(cookie, "myapp.example.com", here); !strings.HasSuffix(a.Go, "?msg=service_added") || len(r.repo.Rows) != 1 {
		t.Errorf("signed in: %+v, %d watched", a, len(r.repo.Rows))
	}
}

func first(a watchAnswer, _ *http.Cookie) watchAnswer { return a }
