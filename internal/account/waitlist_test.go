package account

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// launchRig is a handler rig whose configuration a test can change before
// the handlers are built, so that the same page can be asked for with a
// capability on and off. With no change everything is live.
type launchRig struct {
	*handlerRig
	log    *logLines
	events []string
}

func newLaunchRig(t *testing.T, change func(*Deps)) *launchRig {
	t.Helper()

	r := &launchRig{
		handlerRig: &handlerRig{t: t, repo: newFakeRepo(), mail: &fakeMailer{}, clk: newClock(), alerts: &fakeAlerts{}},
		log:        &logLines{},
	}

	d := Deps{
		Store: r.repo, Alerts: r.alerts, Renderer: newRenderer(t), Mailer: r.mail, Cipher: testCipher(t), Now: r.clk.now,
		Logger: r.log, BaseURL: "https://health.example", SessionSecret: "s3cret", AdminEmails: []string{"root@example.com"},
		Billing: BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro", StripePriceTeam: "price_team"},
		Track: func(id, event string, props map[string]any) {
			r.events = append(r.events, fmt.Sprintf("%s|%s|%v", id, event, props))
		},
	}

	if change != nil {
		change(&d)
	}

	r.repo.alerts = r.alerts
	r.h = NewHandlers(d)

	return r
}

// nothing is an instance with no capability at all: no mail, no Google, no
// payments, not dev.
func nothing(d *Deps) {
	d.Mailer, d.Billing, d.SessionSecret, d.Cipher = nil, BillingConfig{}, "", nil
}

// join posts the waitlist form the way a browser does.
func (r *launchRig) join(email, feature, source, ip string, htmx bool) (any, *httpx.Exchange, error) {
	ex := exchange("", url.Values{"email": {email}, "feature": {feature}, "source": {source}})
	ex.Header.Set("Origin", "https://health.example")
	ex.IP = ip

	if htmx {
		ex.Header.Set("HX-Request", "true")
	}

	out, err := r.req(r.h.WaitlistJoin, ex, "")

	return out, ex, err
}

func bodyOf(out any) string {
	switch v := out.(type) {
	case response.File:
		return string(v.Content)
	case response.Redirect:
		return "redirect " + v.URL
	}

	return fmt.Sprintf("%T", out)
}

// A join stores one row and answers with the thanks state: a redirect for a
// plain form, a fragment for HTMX. The repeat is answered byte for byte like
// the first, and stores nothing.
func TestWaitlistJoinStoresOneRowAndAnswersTheSame(t *testing.T) {
	r := newLaunchRig(t, nothing)

	out, _, err := r.join("  Ada@Example.com ", FeatureSignin, "/signin?next=%2Fapp", "203.0.113.9", false)
	if err != nil || bodyOf(out) != "redirect /waitlist?joined=signin" {
		t.Fatalf("plain join: %v, %v; want a redirect to the thanks page", bodyOf(out), err)
	}

	rows := r.repo.waitlist()
	if len(rows) != 1 || rows[0].Email != "ada@example.com" || rows[0].Feature != FeatureSignin || rows[0].Source != "/signin" ||
		!rows[0].CreatedAt.Equal(r.clk.now()) || !rows[0].NotifiedAt.IsZero() {
		t.Fatalf("rows = %+v; want one for ada@example.com, signin, from /signin", rows)
	}

	// The same address again, in another spelling.
	again, _, err := r.join("ADA@example.com", FeatureSignin, "/signin", "203.0.113.9", false)
	if err != nil || !reflect.DeepEqual(again, out) {
		t.Fatalf("repeat: %v, %v; want exactly the first answer %v", bodyOf(again), err, bodyOf(out))
	}

	if n := len(r.repo.waitlist()); n != 1 {
		t.Fatalf("the repeat stored a second row: %d rows", n)
	}

	// HTMX: a fragment, the same for a new and for a known address.
	fresh, ex, err := r.join("bob@example.com", FeatureSignin, "/signin", "203.0.113.9", true)
	if err != nil || !strings.Contains(bodyOf(fresh), "You are on the list") || strings.Contains(bodyOf(fresh), "<html") {
		t.Fatalf("HTMX join: %q, %v", bodyOf(fresh), err)
	}

	known, ex2, err := r.join("bob@example.com", FeatureSignin, "/signin", "203.0.113.9", true)
	if err != nil || bodyOf(known) != bodyOf(fresh) {
		t.Fatalf("HTMX repeat differs from the first answer:\n%q\n%q", bodyOf(known), bodyOf(fresh))
	}

	for _, h := range []string{"HX-Retarget", "HX-Reswap", "Cache-Control"} {
		if ex.ResponseHeader(h) != ex2.ResponseHeader(h) {
			t.Errorf("header %s differs between a new and a known address", h)
		}
	}

	// The same address may wait for another feature: its own row.
	if _, _, err := r.join("ada@example.com", FeaturePlanPro, "/pricing", "203.0.113.9", false); err != nil {
		t.Fatal(err)
	}

	if n := len(r.repo.waitlist()); n != 3 {
		t.Fatalf("%d rows, want 3", n)
	}

	// No account was created, no mail went out, and the analytics event
	// names the feature and no address, once per accepted join.
	if len(r.repo.users) != 0 || r.mail.count() != 0 {
		t.Fatalf("a join created %d users and sent %d mails", len(r.repo.users), r.mail.count())
	}

	if len(r.events) != 5 {
		t.Fatalf("%d events, want 5: %v", len(r.events), r.events)
	}

	for _, e := range r.events {
		if !strings.HasPrefix(e, "|waitlist_joined|map[feature:") || strings.Contains(e, "@") {
			t.Fatalf("event %q; want an anonymous waitlist_joined with the feature only", e)
		}
	}

	if !strings.Contains(r.events[4], "feature:plan_pro") {
		t.Fatalf("last event = %q", r.events[4])
	}
}

func TestWaitlistJoinRefusals(t *testing.T) {
	r := newLaunchRig(t, nothing)

	bad := func(name string, out any, err error, code int) {
		t.Helper()

		if statusOf(err) != code {
			t.Errorf("%s: status %d (%v), want %d", name, statusOf(err), err, code)
		}

		if n := len(r.repo.waitlist()); n != 0 {
			t.Fatalf("%s: %d rows were stored", name, n)
		}

		if len(r.events) != 0 {
			t.Fatalf("%s: an event was recorded for a refused join: %v", name, r.events)
		}

		_ = out
	}

	for _, addr := range []string{"", "not-an-address", "a@b", "Ada <ada@example.com>", "ada@example.com\r\nBcc: x@example.com"} {
		out, _, err := r.join(addr, FeatureSignin, "/signin", "203.0.113.1", false)
		bad("address "+addr, out, err, http.StatusBadRequest)

		if !strings.Contains(bodyOf(out), "does not look like an email address") || !strings.Contains(bodyOf(out), `action="/waitlist"`) {
			t.Errorf("address %q: the page should say so and show the form again", addr)
		}
	}

	for _, feature := range []string{"", "everything", "signin ", "plan_enterprise", "<script>"} {
		out, _, err := r.join("ada@example.com", feature, "/signin", "203.0.113.2", false)
		bad("feature "+feature, out, err, http.StatusBadRequest)

		if strings.Contains(bodyOf(out), "<script>") {
			t.Error("an unknown feature was echoed into the page")
		}
	}

	// Cross-site: another origin, and a browser that says so.
	for name, set := range map[string]func(*httpx.Exchange){
		"origin":         func(ex *httpx.Exchange) { ex.Header.Set("Origin", "https://evil.example") },
		"sec-fetch-site": func(ex *httpx.Exchange) { ex.Header.Set("Sec-Fetch-Site", "cross-site") },
	} {
		ex := exchange("", url.Values{"email": {"ada@example.com"}, "feature": {FeatureSignin}})
		set(ex)

		out, err := r.req(r.h.WaitlistJoin, ex, "")
		bad("cross-site "+name, out, err, http.StatusForbidden)
	}

	// A form far larger than an address and a key.
	big := exchange("", url.Values{"email": {"ada@example.com"}, "feature": {FeatureSignin}, "note": {strings.Repeat("x", 2000)}})
	big.Header.Set("Origin", "https://health.example")

	out, err := r.req(r.h.WaitlistJoin, big, "")
	bad("large form", out, err, http.StatusRequestEntityTooLarge)

	// Storage down: a 500 that says nothing about the address.
	r.repo.launch.failInsert = errStorage

	out, _, err = r.join("ada@example.com", FeatureSignin, "/signin", "203.0.113.3", false)
	bad("storage", out, err, http.StatusInternalServerError)

	if strings.Contains(bodyOf(out), "database is down") || strings.Contains(bodyOf(out), "ada@example.com") {
		t.Errorf("the storage error page leaks: %q", bodyOf(out))
	}

	r.repo.launch.failInsert = nil

	// HTMX gets the refusal as a fragment it will show: 200, aimed at the
	// form's answer slot, the form left in place.
	out, ex, err := r.join("nope", FeaturePlanTeam, "/pricing", "203.0.113.4", true)
	if err != nil || !strings.Contains(bodyOf(out), "does not look like an email address") || strings.Contains(bodyOf(out), "<form") {
		t.Fatalf("HTMX refusal: %q, %v", bodyOf(out), err)
	}

	if ex.ResponseHeader("HX-Retarget") != "#waitlist-plan_team-answer" || ex.ResponseHeader("HX-Reswap") != "innerHTML" {
		t.Fatalf("HTMX refusal is aimed at %q with %q", ex.ResponseHeader("HX-Retarget"), ex.ResponseHeader("HX-Reswap"))
	}
}

// Ten joins an hour per visitor, counted in memory by address and stored
// nowhere; another visitor is not affected; the hour passes.
func TestWaitlistLimits(t *testing.T) {
	r := newLaunchRig(t, nothing)

	for i := 0; i < waitlistPerVisitor; i++ {
		if _, _, err := r.join(fmt.Sprintf("p%d@example.com", i), FeatureSignin, "/signin", "198.51.100.7", false); err != nil {
			t.Fatalf("join %d: %v", i, err)
		}
	}

	out, _, err := r.join("p10@example.com", FeatureSignin, "/signin", "198.51.100.7", false)
	if statusOf(err) != http.StatusTooManyRequests || len(r.repo.waitlist()) != waitlistPerVisitor {
		t.Fatalf("join 11: %v with %d rows; want 429 and 10 rows", err, len(r.repo.waitlist()))
	}

	if !strings.Contains(bodyOf(out), "try again in an hour") {
		t.Errorf("the refusal does not say when to come back: %q", bodyOf(out))
	}

	// A refused address that is already on the list gets the same refusal:
	// the limit is checked before anything is looked up.
	known, _, err2 := r.join("p0@example.com", FeatureSignin, "/signin", "198.51.100.7", false)
	if statusOf(err2) != http.StatusTooManyRequests || bodyOf(known) != bodyOf(out) {
		t.Error("over the limit, a known address is answered differently from a new one")
	}

	if _, _, err := r.join("other@example.com", FeatureSignin, "/signin", "198.51.100.8", false); err != nil {
		t.Fatalf("another visitor was limited too: %v", err)
	}

	r.clk.add(61 * 60 * 1e9)

	if _, _, err := r.join("p10@example.com", FeatureSignin, "/signin", "198.51.100.7", false); err != nil {
		t.Fatalf("after an hour: %v", err)
	}

	// The whole instance: a thousand an hour, whoever sends them.
	r = newLaunchRig(t, nothing)

	for i := 0; i < waitlistPerInstance; i++ {
		if _, _, err := r.join(fmt.Sprintf("p%d@example.com", i), FeatureAlerts, "/", fmt.Sprintf("10.0.%d.%d", i/250, i%250), false); err != nil {
			t.Fatalf("join %d: %v", i, err)
		}
	}

	if _, _, err := r.join("last@example.com", FeatureAlerts, "/", "10.9.9.9", false); statusOf(err) != http.StatusTooManyRequests {
		t.Fatalf("join 1001 of the hour: %v, want 429", err)
	}
}

// What is stored and logged holds no address of the visitor, and outside dev
// mode the log shows an email address masked.
func TestWaitlistKeepsNoVisitorAddress(t *testing.T) {
	r := newLaunchRig(t, nothing)

	const ip = "203.0.113.77"

	ex := exchange("", url.Values{"email": {"carol@example.com"}, "feature": {FeatureAPI}, "source": {"/docs/api"}})
	ex.Header.Set("Origin", "https://health.example")
	ex.Header.Set("User-Agent", "SmokeBrowser/9.9")
	ex.Header.Set("X-Forwarded-For", ip)
	ex.IP = ip

	if _, err := r.req(r.h.WaitlistJoin, ex, ""); err != nil {
		t.Fatal(err)
	}

	r.repo.launch.failInsert = errStorage

	if _, _, err := r.join("dave@example.com", FeatureAPI, "/docs/api", ip, false); err == nil {
		t.Fatal("want the storage error")
	}

	for _, row := range r.repo.waitlist() {
		if s := fmt.Sprintf("%+v", row); strings.Contains(s, ip) || strings.Contains(s, "SmokeBrowser") {
			t.Fatalf("a row holds the visitor: %s", s)
		}
	}

	log := r.log.text()
	if log == "" {
		t.Fatal("the storage error was not logged, so the log check proves nothing")
	}

	for _, leak := range []string{ip, "SmokeBrowser", "dave@example.com", "carol@example.com"} {
		if strings.Contains(log, leak) {
			t.Errorf("the log holds %q:\n%s", leak, log)
		}
	}
}

func TestSourceOfKeepsRoutePatternsOnly(t *testing.T) {
	for in, want := range map[string]string{
		"/":                                   "/",
		"/signin":                             "/signin",
		"/signin?next=/app&token=abc":         "/signin",
		"/pricing#plans":                      "/pricing",
		"/docs/api":                           "/docs/api",
		"/waitlist?feature=signin":            "/waitlist",
		"/status/openai":                      "/status/{id}",
		"/status/openai/gpt-4o":               "/status/{id}/{id}",
		"/is-openai-down":                     "/is-{id}-down",
		"/incidents/4821":                     "/incidents/{id}",
		"/app":                                "/app",
		"https://health.example/pricing":      "",
		"//evil.example/pricing":              "",
		"/free text typed by a visitor":       "",
		"/status/a/b/c/d/e/f":                 "",
		"pricing":                             "",
		"":                                    "",
		"/<script>alert(1)</script>":          "",
		"/status/" + strings.Repeat("x", 300): "/status/{id}",
	} {
		if got := sourceOf(in); got != want {
			t.Errorf("sourceOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// The coming-soon page of every feature: the heading, one form, the right
// key. The same request against an instance where the feature is live leads
// to the feature instead; nothing else differs between the two rigs.
func TestWaitlistPageInBothStates(t *testing.T) {
	off := newLaunchRig(t, nothing)
	on := newLaunchRig(t, nil)

	get := func(r *launchRig, query url.Values, referer string) (any, error) {
		ex := exchange("", nil)
		ex.Query = query

		if referer != "" {
			ex.Header.Set("Referer", referer)
		}

		return r.req(r.h.WaitlistPage, ex, "")
	}

	for _, f := range features {
		out, err := get(off, url.Values{"feature": {f.Key}}, "https://health.example/status/openai?range=7d")
		if err != nil {
			t.Fatalf("%s: %v", f.Key, err)
		}

		page := html(t, out)

		for _, want := range []string{
			">" + f.Soon + "<", `<form method="post" action="/waitlist"`,
			`<input type="hidden" name="feature" value="` + f.Key + `">`,
			`<input type="hidden" name="source" value="/status/{id}">`, `name="email"`, "Join the waitlist",
		} {
			if !strings.Contains(page, want) {
				t.Errorf("%s coming soon: the page lacks %q", f.Key, want)
			}
		}

		if n := strings.Count(page, "<form"); n != 1 {
			t.Errorf("%s coming soon: %d forms, want 1", f.Key, n)
		}

		// Live: no waitlist, the visitor is sent to the feature.
		out, err = get(on, url.Values{"feature": {f.Key}}, "")
		if err != nil || location(t, out) != f.Path {
			t.Errorf("%s live: %v, %v; want a redirect to %s", f.Key, bodyOf(out), err, f.Path)
		}

		// The thanks state names no address and offers no second form.
		out, err = get(off, url.Values{"joined": {f.Key}}, "")
		if err != nil || !strings.Contains(html(t, out), "You are on the list") || strings.Contains(html(t, out), "<form") {
			t.Errorf("%s thanks: %v", f.Key, err)
		}

		// A join to a live feature stores nothing and leads to the feature.
		out, _, err = on.join("ada@example.com", f.Key, "/", "203.0.113.5", false)
		if err != nil || location(t, out) != f.Path || len(on.repo.waitlist()) != 0 || len(on.events) != 0 {
			t.Errorf("%s live join: %v, %v, %d rows", f.Key, bodyOf(out), err, len(on.repo.waitlist()))
		}
	}

	// A referer from another site is not a source of ours.
	out, _ := get(off, url.Values{"feature": {FeatureSignin}}, "https://evil.example/status/openai")
	if !strings.Contains(html(t, out), `name="source" value="/waitlist"`) {
		t.Error("a foreign referer became the source")
	}

	for _, q := range []url.Values{{"feature": {"everything"}}, {"joined": {"everything"}}} {
		if _, err := get(off, q, ""); statusOf(err) != http.StatusNotFound {
			t.Errorf("GET /waitlist?%s: %v, want the 404 page", q.Encode(), err)
		}
	}

	// /waitlist with no feature leads to the pricing page.
	if out, err := get(off, url.Values{}, ""); err != nil || out != (response.Redirect{URL: "/pricing"}) {
		t.Errorf("GET /waitlist = %v, %v; want a redirect to /pricing", out, err)
	}
}

// Who comes to buy Pro while it can't be bought is shown what works today: the
// free alerts, where they can be sent, and nothing where they can't.
func TestTheProWaitlistLeadsToWhatIsFree(t *testing.T) {
	soon := func(r *launchRig, feature string) string {
		ex := exchange("", nil)
		ex.Query = url.Values{"feature": {feature}}

		out, err := r.req(r.h.WaitlistPage, ex, "")
		if err != nil {
			t.Fatal(err)
		}

		return html(t, out)
	}

	const free = `Alerts for 3 services are free and work today. <a href="/alerts">Set them up</a>`

	unsold := newLaunchRig(t, func(d *Deps) { d.Billing = BillingConfig{} })
	if !unsold.h.caps.Live(FeatureAlerts) || unsold.h.caps.Live(FeaturePlanPro) {
		t.Fatal("the test needs alerts live and Pro not on sale")
	}

	if page := soon(unsold, FeaturePlanPro); !strings.Contains(page, free) {
		t.Error("the Pro waitlist does not lead to the free alerts")
	}

	if page := soon(newLaunchRig(t, nothing), FeaturePlanPro); strings.Contains(page, "work today") {
		t.Error("the Pro waitlist promises alerts that are not live")
	}
}

// /signin and POST /signin with sign-in live and not. Live is what it was.
func TestSigninInBothStates(t *testing.T) {
	on := newLaunchRig(t, nil)

	out, err := on.req(on.h.SigninPage, exchange("", nil), "")
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	for _, want := range []string{">Sign in<", `<form method="post" action="/signin/password"`, `href="/signin/forgot"`, `href="/signup"`} {
		if !strings.Contains(page, want) {
			t.Errorf("live /signin lacks %q", want)
		}
	}

	if strings.Contains(page, "coming soon") || strings.Contains(page, `action="/waitlist"`) {
		t.Error("live /signin shows the coming-soon state")
	}

	off := newLaunchRig(t, nothing)

	out, err = off.req(off.h.SigninPage, exchange("", nil), "")
	if err != nil {
		t.Fatal(err)
	}

	page = html(t, out)
	for _, want := range []string{
		">Sign-in is coming soon<", `<form method="post" action="/waitlist"`, `name="feature" value="signin"`, `name="source" value="/signin"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("coming-soon /signin lacks %q", want)
		}
	}

	for _, dead := range []string{`action="/signin"`, `action="/signin/password"`, `href="/signup"`, `href="/auth/google"`, "Email me a sign-in link"} {
		if strings.Contains(page, dead) {
			t.Errorf("coming-soon /signin still offers %q", dead)
		}
	}

	// POST /signin with no mail: the same page, no link stored, nothing sent.
	ex := exchange("", url.Values{"email": {"ada@example.com"}})
	ex.Header.Set("Origin", "https://health.example")

	out, err = off.req(off.h.SigninPost, ex, "")
	if err != nil || !strings.Contains(html(t, out), "Sign-in is coming soon") {
		t.Fatalf("POST /signin without mail: %v, %v", bodyOf(out), err)
	}

	if len(off.repo.links) != 0 || len(off.repo.waitlist()) != 0 || strings.Contains(off.log.text(), "email not sent") {
		t.Fatalf("POST /signin without mail stored %d links, %d waitlist rows; log %q", len(off.repo.links), len(off.repo.waitlist()), off.log.text())
	}

	// Google only: sign-in is live, by Google. The email form would mail
	// nothing, so it is not offered, and a POST sends nothing.
	google := newLaunchRig(t, func(d *Deps) {
		nothing(d)
		d.GoogleClientID, d.GoogleClientSecret = "id", "secret"
	})

	out, _ = google.req(google.h.SigninPage, exchange("", nil), "")
	page = html(t, out)

	if !strings.Contains(page, `href="/auth/google"`) || strings.Contains(page, `action="/signin"`) || strings.Contains(page, "coming soon") {
		t.Error("Google-only /signin should offer Google, no email form, and not say coming soon")
	}

	ex = exchange("", url.Values{"email": {"ada@example.com"}})
	ex.Header.Set("Origin", "https://health.example")

	if out, _ = google.req(google.h.SigninPost, ex, ""); len(google.repo.links) != 0 || !strings.Contains(html(t, out), `href="/auth/google"`) {
		t.Error("Google-only POST /signin stored a link that nothing can mail")
	}
}

// POST /newsletter and the texts that promise the weekly email.
func TestNewsletterInBothStates(t *testing.T) {
	post := func(r *launchRig, email string) (any, error) {
		ex := exchange("", url.Values{"email": {email}})
		ex.Header.Set("Origin", "https://health.example")

		return r.req(r.h.NewsletterSubscribe, ex, "")
	}

	on := newLaunchRig(t, nil)

	out, err := post(on, "ada@example.com")
	if err != nil || !strings.Contains(html(t, out), "Check your inbox") || !strings.Contains(html(t, out), "We send one email a week.") {
		t.Fatalf("live: %v, %v", bodyOf(out), err)
	}

	if on.mail.count() != 1 || len(on.repo.waitlist()) != 0 || !strings.Contains(on.mail.last().Text, "Once a week, one email tells you") {
		t.Fatalf("live: %d mails, %d waitlist rows, mail %q", on.mail.count(), len(on.repo.waitlist()), on.mail.last().Text)
	}

	tok := strings.TrimSpace(strings.SplitN(strings.SplitN(on.mail.last().Text, "token=", 2)[1], "\n", 2)[0])
	ex := exchange("", nil)
	ex.Query = url.Values{"token": {tok}}

	out, err = on.req(on.h.NewsletterConfirm, ex, "") // the button of the page the link opens
	if err != nil || !strings.Contains(html(t, out), "You are subscribed") || !strings.Contains(html(t, out), "We send one email a week.") {
		t.Fatalf("confirm: %v, %v", bodyOf(out), err)
	}

	// Without mail: the address is stored for the day the email starts, no
	// subscriber row is made and nothing is sent to the log.
	off := newLaunchRig(t, nothing)

	out, err = post(off, "Ada@example.com")
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	if !strings.Contains(page, "The weekly email is coming soon") || strings.Contains(page, "Check your inbox") || strings.Contains(page, "one email a week") {
		t.Fatalf("coming soon: %q", page)
	}

	rows := off.repo.waitlist()
	if len(rows) != 1 || rows[0].Email != "ada@example.com" || rows[0].Feature != FeatureWeeklyEmail || len(off.repo.news) != 0 {
		t.Fatalf("coming soon: rows %+v, %d subscribers", rows, len(off.repo.news))
	}

	if strings.Contains(off.log.text(), "email not sent") {
		t.Fatal("coming soon: a confirm mail went to the log")
	}

	// Mail but no session secret: no unsubscribe link can be built, so the
	// weekly email is not promised either.
	noSecret := newLaunchRig(t, func(d *Deps) { d.SessionSecret = "" })

	out, _ = post(noSecret, "ada@example.com")
	if !strings.Contains(html(t, out), "The weekly email is coming soon") || noSecret.mail.count() != 0 {
		t.Fatal("without a session secret the weekly email was promised")
	}
}

// The dashboard's three notices about paid features, with payments and
// without. Signed in, on Free.
func TestDashboardPaidNoticesInBothStates(t *testing.T) {
	render := func(change func(*Deps)) string {
		r := newLaunchRig(t, change)
		cookie, _ := r.signIn("ada@example.com")

		return r.pages(cookie, "/app/checks", "/app/keys", "/app/billing")
	}

	on := render(nil)
	for _, gone := range []string{"/waitlist?feature=", "coming soon"} {
		if strings.Contains(on, gone) {
			t.Errorf("with payments configured the dashboard shows %q", gone)
		}
	}

	if !strings.Contains(on, "/app/billing/checkout?plan=pro") {
		t.Error("with payments configured the dashboard offers no checkout")
	}

	off := render(func(d *Deps) { d.Billing = BillingConfig{} })
	for _, want := range []string{
		`name="feature" value="api"`, `name="feature" value="private_probes"`, `name="feature" value="plan_pro"`,
		`action="/app/waitlist"`, "Paid plans are coming soon.",
	} {
		if !strings.Contains(off, want) {
			t.Errorf("without payments the dashboard lacks %q", want)
		}
	}

	// The app joins in place: no button leaves for the public page.
	if strings.Contains(off, "/waitlist?feature=") {
		t.Error("the dashboard sends a signed-in person to the public waitlist page")
	}

	if strings.Contains(off, "/app/billing/checkout") {
		t.Error("without payments the dashboard links to a checkout")
	}
}

func adminGet(r *launchRig, h gofr.Handler, cookie string, q url.Values) (any, error) {
	ex := exchange(cookie, nil)
	if q != nil {
		ex.Query = q
	}

	return r.req(h, ex, "")
}

// /admin/waitlist: who may read it, one row per feature not open yet (never
// a live one, never the Team plan), its counts, the newest addresses, the
// export and the "Email them" link.
func TestAdminWaitlist(t *testing.T) {
	// Mail is on and nothing can be bought: sign-in and alerts are live, the
	// plans and API keys are not.
	r := newLaunchRig(t, func(d *Deps) { d.Billing = BillingConfig{} })

	if out, err := adminGet(r, r.h.AdminWaitlist, "", nil); err != nil || location(t, out) != "/signin" {
		t.Fatalf("signed out: %v, %v", bodyOf(out), err)
	}

	admin, _ := r.signIn("root@example.com")

	// Nobody yet.
	out, err := adminGet(r, r.h.AdminWaitlist, admin, nil)
	if err != nil || !strings.Contains(html(t, out), "No one is waiting yet") {
		t.Fatalf("empty: %v", err)
	}

	for i := 1; i <= 120; i++ {
		feature := FeatureAPI

		switch i % 4 {
		case 0:
			feature = FeaturePlanPro
		case 1:
			feature = FeatureSignin
		}

		if err := r.repo.InsertWaitlist(context.Background(), fmt.Sprintf("p%03d@example.com", i), feature, "/pricing", "", true, r.clk.now()); err != nil {
			t.Fatal(err)
		}
	}

	_ = r.repo.InsertWaitlist(context.Background(), "team@example.com", FeaturePlanTeam, "/pricing", "", true, r.clk.now())

	// Two of the Pro rows were emailed already.
	_ = r.repo.MarkWaitlistNotified(context.Background(), 4, r.clk.now())
	_ = r.repo.MarkWaitlistNotified(context.Background(), 8, r.clk.now())

	member, _ := r.signIn("ada@example.com")

	out, err = adminGet(r, r.h.AdminWaitlist, member, nil)
	if statusOf(err) != http.StatusNotFound || strings.Contains(bodyOf(out), "p120@example.com") {
		t.Fatalf("a member: %v; want the 404 page and no row", err)
	}

	out, err = adminGet(r, r.h.AdminWaitlist, admin, nil)
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)

	// One row per list, its numbers right-aligned under "Waiting" and "Not
	// emailed yet".
	for _, want := range []string{
		`<b>Pro plan</b>`, `<span class="n" data-l="Waiting">30</span><span class="n" data-l="Not emailed yet">28</span>`,
		`<b>API keys</b>`, `<span class="n" data-l="Waiting">60</span><span class="n" data-l="Not emailed yet">60</span>`,
		`<details class="wl" id="wl-plan_pro">`, "Export CSV", `href="/admin/waitlist/export?feature=plan_pro"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	// Live features and the Team plan are not listed; nor is the old
	// separate list of addresses.
	for _, never := range []string{"<b>Sign-in</b>", "<b>Team plan</b>", "team@example.com", "p001@example.com", `id="rows"`, "Live"} {
		if strings.Contains(page, never) {
			t.Errorf("the page has %q", never)
		}
	}

	// Newest first, 50 at most, with a note that the export has the rest.
	api := page[strings.Index(page, `id="wl-api"`):]
	if n := strings.Count(api, "@example.com</td>"); n != 50 || !strings.Contains(api, "The export has all 60.") {
		t.Errorf("API list: %d rows", n)
	}

	if strings.Index(page, "p119@example.com") > strings.Index(page, "p118@example.com") {
		t.Error("the list is not newest first")
	}

	// "Email them" leads to the page that writes to them, however long the
	// list is, and never to a mail app.
	pro := page[strings.Index(page, `id="wl-plan_pro"`):strings.Index(page, `id="wl-api"`)]
	if !strings.Contains(pro, `href="/admin/write?list=plan_pro">Email them</a>`) || !strings.Contains(api, `href="/admin/write?list=api">Email them</a>`) || strings.Contains(page, "mailto:") {
		t.Error("“Email them” does not lead to the page that writes to them")
	}

	// ?feature= opens that list.
	out, _ = adminGet(r, r.h.AdminWaitlist, admin, url.Values{"feature": {FeatureAPI}})
	if !strings.Contains(html(t, out), `<details class="wl" id="wl-api" open>`) {
		t.Error("?feature=api does not open its list")
	}

	out, err = adminGet(r, r.h.AdminWaitlist, admin, url.Values{"feature": {"everything"}})
	if statusOf(err) != http.StatusBadRequest || strings.Contains(bodyOf(out), "@example.com</td>") {
		t.Errorf("?feature=everything: %v; want 400 and no rows", err)
	}

	r.repo.launch.failRead = errStorage

	if _, err = adminGet(r, r.h.AdminWaitlist, admin, nil); statusOf(err) != http.StatusInternalServerError {
		t.Errorf("storage down: %v, want 500", err)
	}
}

// The export is every address on one list as CSV, and only for operators.
func TestAdminWaitlistExport(t *testing.T) {
	r := newLaunchRig(t, func(d *Deps) { d.Billing = BillingConfig{} })

	for i := 1; i <= 70; i++ {
		_ = r.repo.InsertWaitlist(context.Background(), fmt.Sprintf("e%03d@example.com", i), FeatureAPI, "/docs/api", "", i > 1, r.clk.now())
	}

	// Text people typed never runs as a formula in a spreadsheet.
	_ = r.repo.InsertWaitlist(context.Background(), "x@example.com", FeatureAPI, "=HYPERLINK(\"http://evil\")", "", true, r.clk.now())
	_ = r.repo.MarkWaitlistNotified(context.Background(), 1, r.clk.now())

	member, _ := r.signIn("ada@example.com")
	if _, err := adminGet(r, r.h.AdminWaitlistExport, member, url.Values{"feature": {FeatureAPI}}); statusOf(err) != http.StatusNotFound {
		t.Fatalf("a member: %v, want 404", err)
	}

	admin, _ := r.signIn("root@example.com")

	out, err := adminGet(r, r.h.AdminWaitlistExport, admin, url.Values{"feature": {FeatureAPI}})
	if err != nil {
		t.Fatal(err)
	}

	f, ok := out.(response.File)
	if !ok || f.ContentType != "text/csv; charset=utf-8" {
		t.Fatalf("export is %T %q", out, f.ContentType)
	}

	rows, err := csv.NewReader(strings.NewReader(string(f.Content))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 72 || strings.Join(rows[0], ",") != "email,joined_utc,service,from_page,times_asked,emailed_utc,written_utc,news" {
		t.Fatalf("%d lines, header %q", len(rows), rows[0])
	}

	// x joined under words that allow news, e001 did not.
	if rows[1][7] != "yes" || rows[71][7] != "no" {
		t.Errorf("may be sent news: %q and %q", rows[1], rows[71])
	}

	if rows[1][0] != "x@example.com" || rows[1][3] != `'=HYPERLINK("http://evil")` {
		t.Errorf("newest row = %q: not first, or its page reads as a formula", rows[1])
	}

	if last := rows[71]; last[0] != "e001@example.com" || last[5] == "" {
		t.Errorf("oldest row = %q, want e001 with the time it was emailed", last)
	}

	if _, err := adminGet(r, r.h.AdminWaitlistExport, admin, url.Values{"feature": {"nope"}}); statusOf(err) != http.StatusBadRequest {
		t.Errorf("unknown feature: %v, want 400", err)
	}
}

// A join is counted against the browser's own anonymous id when the site
// can read one, so that "joined a waitlist" can end a funnel that starts at
// a page view. It still carries the feature only, never the address.
func TestWaitlistJoinIsCountedForTheVisitor(t *testing.T) {
	const visitor = "0199f3a2-7c1e-7d4b-9a10-5e2b8c6d4f01"

	r := newLaunchRig(t, func(d *Deps) {
		nothing(d)

		d.Visitor = func(cookie func(string) string) string { return cookie("ph_test") }
	})

	join := func(email, cookie string) {
		ex := exchange("", url.Values{"email": {email}, "feature": {FeatureSignin}, "source": {"/signin"}})
		ex.Header.Set("Origin", "https://health.example")
		ex.IP = "203.0.113.20"

		if cookie != "" {
			ex.Header.Set("Cookie", "ph_test="+cookie)
		}

		if _, err := r.req(r.h.WaitlistJoin, ex, ""); err != nil {
			t.Fatal(err)
		}
	}

	join("ada@example.com", visitor)
	join("bob@example.com", "")

	if len(r.events) != 2 {
		t.Fatalf("%d events, want 2: %v", len(r.events), r.events)
	}

	if want := visitor + "|waitlist_joined|map[feature:" + FeatureSignin + "]"; r.events[0] != want {
		t.Errorf("with the browser's id: %q, want %q", r.events[0], want)
	}

	if !strings.HasPrefix(r.events[1], "|waitlist_joined|") {
		t.Errorf("without one the event is not anonymous: %q", r.events[1])
	}

	for _, e := range r.events {
		if strings.Contains(e, "@") {
			t.Errorf("the event carries an address: %q", e)
		}
	}
}

// The signed-in app's waitlist: one press, the session's address, back to
// the same page with a toast, and "You're on the list" in place of the
// button from then on.
func TestAppWaitlistJoinsInPlace(t *testing.T) {
	r := newLaunchRig(t, func(d *Deps) { d.Billing = BillingConfig{} })
	cookie, s := r.signIn("ada@example.com")

	join := func(form url.Values) (any, error) {
		ex := exchange(cookie, form)
		ex.Path = "/app/waitlist"

		return r.req(r.h.AppWaitlistJoin, ex, "")
	}

	// Without the form's token nothing is added.
	if _, err := join(url.Values{"feature": {FeatureAPI}, "from": {"/app/keys"}}); statusOf(err) != http.StatusForbidden || len(r.repo.launch.rows) != 0 {
		t.Fatalf("no CSRF token: %v, %d rows", err, len(r.repo.launch.rows))
	}

	// A feature with no in-app waitlist is refused.
	if _, err := join(url.Values{"csrf": {s.CSRF}, "feature": {FeatureSignin}, "from": {"/app/keys"}}); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("a feature the app has no button for: %v", err)
	}

	cases := []struct{ feature, from, want, page string }{
		{FeatureAPI, "/app/keys", "/app/keys?msg=waitlist_joined#keys", "/app/keys"},
		{FeatureProbes, "/app/checks", "/app/checks?msg=waitlist_joined#probes", "/app/checks"},
		{FeaturePlanPro, "/app/billing", "/app/billing?msg=waitlist_joined#plans-soon", "/app/billing"},
		// A from that is not a page of the app is the overview.
		{FeatureAPI, "https://evil.example/app/keys", "/app?msg=waitlist_joined#keys", ""},
	}

	for _, c := range cases {
		out, err := join(url.Values{"csrf": {s.CSRF}, "feature": {c.feature}, "from": {c.from}, "email": {"mallory@example.com"}})
		if err != nil || location(t, out) != c.want {
			t.Fatalf("%s from %s: %v, %v; want %s", c.feature, c.from, bodyOf(out), err, c.want)
		}

		if c.page == "" {
			continue
		}

		page := r.pages(cookie, c.page)
		if !strings.Contains(page, "You’re on the list") || strings.Contains(page, `name="feature" value="`+c.feature+`"`) {
			t.Errorf("%s after joining: no \"You’re on the list\", or the button is still there", c.page)
		}
	}

	// The address is the session's, whatever the form says, and a second
	// press adds no row.
	for _, row := range r.repo.launch.rows {
		if row.Email != "ada@example.com" {
			t.Errorf("a row for %s", row.Email)
		}
	}

	if n := len(r.repo.launch.rows); n != 3 {
		t.Errorf("%d rows, want 3 (one per feature)", n)
	}

	// The toast.
	ex := exchange(cookie, nil)
	ex.Path = "/app/keys"
	ex.Query = url.Values{"msg": {"waitlist_joined"}}

	out, err := r.req(r.h.Dashboard, ex, "")
	if err != nil || !strings.Contains(html(t, out), `<div class="toast" id="toast" role="status">You’re on the list.`) {
		t.Fatalf("the toast after joining: %v", err)
	}

	// Signed out, the form sends the visitor to sign in and adds nothing.
	ex = exchange("", url.Values{"feature": {FeatureAPI}})
	ex.Path = "/app/waitlist"

	if out, _ := r.req(r.h.AppWaitlistJoin, ex, ""); !strings.HasPrefix(location(t, out), "/signin") || len(r.repo.launch.rows) != 3 {
		t.Fatal("signed out, the in-app waitlist did not send the visitor to sign in")
	}
}

// A paid team sees no waitlist button for paid plans.
func TestPaidTeamSeesNoPlanWaitlist(t *testing.T) {
	r := newLaunchRig(t, func(d *Deps) { d.Billing = BillingConfig{} })
	cookie, s := r.signIn("ada@example.com")

	if err := r.repo.SetTeamPlan(context.Background(), s.TeamID, string(Pro)); err != nil {
		t.Skip("the fake has no plan setter:", err)
	}

	if page := r.pages(cookie, "/app/billing"); strings.Contains(page, `name="feature" value="plan_pro"`) {
		t.Error("a Pro team is offered the Pro waitlist")
	}
}
