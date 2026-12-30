package smoke

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

const sessionCookie = "opensi_session"

// rows is the text of each body row of the table in a dashboard section.
func (p *tab) rows(section string) []string {
	p.t.Helper()

	return p.texts(section, "tbody tr")
}

// ops is the text of each line of an operators' list.
func (p *tab) ops(section string) []string {
	p.t.Helper()

	return p.texts(section, ".op")
}

func (p *tab) texts(section, line string) []string {
	p.t.Helper()

	raw := p.str(`JSON.stringify([...document.querySelectorAll(` + q(section+" "+line) + `)].map(r => r.innerText.replace(/\s+/g, " ").trim()))`)

	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		fatalf(p.t, "read the rows of %s: %v", section, err)
	}

	return out
}

// notice is the toast a finished action leaves. It fades out after a few
// seconds, so it is read from the page, not from what is still on screen.
func (p *tab) notice() string {
	// A notice with an Undo has its words in a span of their own.
	return strings.TrimSpace(p.strSafe(`(document.querySelector('main [role="status"] > span') || document.querySelector('main [role="status"]') || {}).textContent || ""`))
}

func (p *tab) alert() string { return p.text(`main [role="alert"]`) }

// sections is the heading of each signed-in page, by the path a form posts
// to or a page is at.
var sections = []struct{ prefix, heading string }{
	{"/app/alerts", "Alerts"}, {"/app/channels", "Channels"}, {"/app/history", "Sent alerts"}, {"/app/checks", "Your own calls"},
	{"/app/probes", "Your own calls"}, {"/app/keys", "API keys"}, {"/app/billing", "Billing"},
	{"/app/settings", "Settings"}, {"/app/team", "Settings"}, {"/admin/free-pro", "Free Pro"}, {"/app", "Overview"},
}

// heading is the <h1> of the dashboard page a path belongs to.
func heading(path string) string {
	path, _, _ = strings.Cut(path, "?")

	for _, s := range sections {
		if path == s.prefix || strings.HasPrefix(path, s.prefix+"/") {
			return s.heading
		}
	}

	return ""
}

// submit clicks a dashboard button and expects a dashboard page back: the
// page of the section the form belongs to, under its own heading.
func (p *tab) submit(where, sel string, wantStatus int) {
	p.t.Helper()

	st := p.clickThrough(where, sel)
	if want := heading(p.landed()); st != wantStatus || want == "" || p.h1() != want || !p.is(`document.body.classList.contains("app")`) {
		fatalf(p.t, "%s: HTTP %d at %s with heading %q (alert %q), want %d and that section's page", where, st, p.location(), p.h1(), p.alert(), wantStatus)
	}

	p.shot(where)
}

// refused posts a dashboard form with the session's own token and expects a
// refusal shown on the dashboard.
func (p *tab) refused(where, path string, form url.Values, want string) {
	p.t.Helper()

	form.Set("csrf", p.csrf())

	r := p.post(path, form)
	if r.Status < 400 || r.Status > 499 || !strings.Contains(r.Alert, want) {
		failf(p.t, "%s: HTTP %d with alert %q, want a 4xx saying %q", where, r.Status, r.Alert, want)
	}

	if want := heading(path); r.Title != want {
		failf(p.t, "%s: the refusal is shown on %q, want the %q page", where, r.Title, want)
	}

	p.clean(where, fmt.Sprintf("HTTP %d", r.Status))
}

// TestSignInAndOneTimeLink signs in through the page and tries the link twice.
func TestSignInAndOneTimeLink(t *testing.T) {
	discover(t)
	p := open(t)
	addr := email("signin")

	// Nobody signed in: the app sends you to the sign-in page.
	p.see("/app signed out", p.goTo("/app"), 200, "Sign in")

	if p.location() != "/signin" {
		failf(t, "/app signed out: at %s, want /signin", p.location())
	}

	// Empty and malformed addresses.
	p.click("/signin, empty", `form[action="/signin/password"] button[type="submit"]`)

	if !p.is(`document.querySelector("#signin-email").validity.valueMissing`) || p.h1() != "Sign in" {
		failf(t, "/signin, empty address: the browser did not hold the form back (heading %q)", p.h1())
	}

	if r := p.post("/signin", url.Values{"email": {"not-an-address"}}); r.Status != 400 || !strings.Contains(r.Alert, "does not look like an email address") || r.Title != "Sign in by email" {
		failf(t, "POST /signin with \"not-an-address\": HTTP %d, heading %q, alert %q; want 400 on the sign-in page", r.Status, r.Title, r.Alert)
	}

	p.clean("/signin refusals", "HTTP 400")

	link := p.requestLink(addr)

	// A work mail system fetches every link in a message before the person
	// does. Its fetch must sign nobody in and leave the link working.
	openLink(t, addr, link)

	p.useLink(addr, link)
	p.clean("sign in")

	if me, team := p.text(".side .me"), p.text(".side .ws"); !strings.Contains(me, addr) || !strings.Contains(team, "Free plan") {
		failf(t, "/app: the sidebar names %q in team %q, want %s on the Free plan", me, team, addr)
	}

	if _, ok := p.cookies()[sessionCookie]; !ok {
		failf(t, "/app: no %s cookie after signing in", sessionCookie)
	}

	if p.is(`document.cookie.includes("` + sessionCookie + `")`) {
		failf(t, "/app: the session cookie is readable by scripts; it must be HttpOnly")
	}

	// Signed in, the sign-in page has nothing to offer.
	p.see("/signin signed in", p.goTo("/signin"), 200, "Overview")

	// Public pages now carry the signed-in header.
	p.goTo("/")

	if !p.has(`header form[action="/signout"] button`) || !p.has(`header a[href="/app"]`) || p.has(`header a[href="/signin"]`) {
		failf(t, "/ signed in: the header should offer \"Your alerts\" and \"Sign out\", not \"Sign in\"")
	}

	if p.has(`header a[href="/admin"]`) {
		failf(t, "/ signed in as %s: the header offers Admin to someone who is not one", addr)
	}

	p.see("header link Your alerts", p.clickThrough("header link Your alerts", `header a[href="/app"]`), 200, "Overview")
	p.clean("signed-in header")

	// The same link a second time, in a browser that has no session.
	other := open(t)

	st := other.goTo(link)
	other.shot("magic link opened a second time is refused")
	if st != 400 || other.h1() != "This link no longer works" || !strings.Contains(other.alert(), "expired or was already used") {
		failf(t, "magic link opened a second time: HTTP %d, heading %q, alert %q; want the page that says the link was already used", st, other.h1(), other.alert())
	}

	other.goTo("/app")

	if other.location() != "/signin" {
		failf(t, "magic link opened a second time: it signed the second browser in (at %s)", other.location())
	}

	for _, path := range []string{"/auth/magic", "/auth/magic?token=", "/auth/magic?token=0000000000000000"} {
		if st := other.goTo(path); st != 400 || !strings.Contains(other.alert(), "expired or was already used") {
			failf(t, "%s: HTTP %d, alert %q; want the invalid-link message", path, st, other.alert())
		}
	}

	// The confirm page without having opened a link offers no button.
	if st := other.goTo("/auth/magic/confirm"); st != 400 || other.has(`form[action="/auth/magic/confirm"]`) ||
		!strings.Contains(other.alert(), "Open the sign-in link from your email again") {
		failf(t, "/auth/magic/confirm without a link: HTTP %d, alert %q; want 400 asking to open the link again", st, other.alert())
	}

	other.clean("invalid sign-in links", "HTTP 400")

	// The "check your inbox" page lets you ask again; the fourth link for
	// one address inside the window is refused.
	again := email("again")

	other.goTo("/signin/link")
	other.fill("/signin/link", "#signin-email", again)
	other.clickThrough("/signin", `form[action="/signin"] button[type="submit"]`)
	other.see("check-your-inbox link Send another link", other.clickThrough("Send another link", `main form[action="/signin"] button[name="again"]`), 200, "Sign in by email")
	if got := other.str(`document.querySelector("#signin-email").value`); got != again {
		failf(t, "Send another email: the field holds %q, want the address that was typed", got)
	}

	for i := 2; i <= 4; i++ {
		other.goTo("/signin/link")
		other.fill("/signin/link", "#signin-email", again)

		st := other.clickThrough("/signin", `form[action="/signin"] button[type="submit"]`)

		switch {
		case i < 4 && (st != 200 || other.h1() != "Check your inbox"):
			failf(t, "/signin: request %d for one address gave HTTP %d %q, want \"Check your inbox\"", i, st, other.h1())
		case i == 4 && (st != 429 || !strings.Contains(other.alert(), "Too many attempts")):
			failf(t, "/signin: request 4 for one address gave HTTP %d, alert %q; want 429 \"Too many attempts\"", st, other.alert())
		}
	}

	if n := mailCount(again); n != 3 {
		failf(t, "/signin: %d links were mailed to one address in a row, want 3", n)
	}

	other.clean("sign-in limit", "HTTP 429")
}

// TestFreePlanDashboard: alerts and channels work, and everything a paid
// plan adds says so.
func TestFreePlanDashboard(t *testing.T) {
	s := discover(t)
	p := open(t)
	addr := email("free")

	p.signIn(addr)

	// Free has one seat: Settings has no Team tab and does not talk of a
	// team or seats, and the Team tab's address shows the profile.
	p.goTo("/app/settings?tab=team")

	if p.has("#team") || p.has(`a[href="/app/settings?tab=team"]`) || !p.has("#profile") ||
		strings.Contains(p.text("main"), "seat") || strings.Contains(p.text(".side .ws"), "team") {
		failf(t, "/app/settings on Free: shows a team: %q", firstLine(p.text("main")))
	}

	// --- alerts: add, listed, duplicate, limit, delete ---
	// add opens the Add alert panel, ticks each service and sends the form.
	add := func(wantStatus int, slugs ...string) {
		t.Helper()
		p.goTo("/app/alerts#add-alert")

		for _, slug := range slugs {
			p.click("/app/alerts Add alert: pick "+slug, `#add-alert label.popt:has(input[name="service"][value="`+slug+`"])`)
		}

		p.click("/app/alerts Add alert: Only serious problems", `#add-alert label.tgl:has(input[name="serious"])`)
		p.submit("/app/alerts Add alert ("+strings.Join(slugs, ", ")+")", `#alert-form button[type="submit"]`, wantStatus)
	}

	p.goTo("/app/alerts")

	if got := p.text("main"); !strings.Contains(got, "No alerts yet") || !strings.Contains(got, "Free covers 3 services") {
		failf(t, "/app/alerts: a new account should have no alerts and room for 3: %q", firstLine(got))
	}

	name := p.str(`document.querySelector('#add-alert input[name="service"][value="` + s.slug + `"]').closest(".popt").querySelector(".svc").lastChild.textContent.trim()`)

	add(200, s.slug)

	if p.landed() != "/app/alerts" || p.notice() != "Alert added." {
		failf(t, "/app/alerts Add alert: at %s with notice %q, want /app/alerts and \"Alert added.\"", p.location(), p.notice())
	}

	if got := p.rows("#alerts"); len(got) != 1 || !strings.HasPrefix(got[0], name+" ") || !strings.HasSuffix(got[0], " Partial outage or worse Edit") {
		failf(t, "/app/alerts Add alert: the alerts are %q, want one row for %s from a partial outage", got, name)
	}

	p.clean("/app/alerts Add alert")

	// The first alert adds the email channel, as the page promises.
	p.goTo("/app/channels")

	if got := p.rows("#channels"); len(got) != 1 || got[0] != "Email "+addr+" Nothing sent yet Send test Edit" {
		failf(t, "/app/channels after the first alert: the channels are %q, want the visitor's own address", got)
	}

	// A service that has its alert leaves the list for one folded "Already
	// alerting" line, and the form sent anyway is refused.
	p.goTo("/app/alerts#add-alert")

	if p.has(`#add-alert input[name="service"][value="`+s.slug+`"]`) || !strings.Contains(p.text(`#add-alert details.already summary`), "Already alerting: 1") {
		failf(t, "/app/alerts Add alert: %s, which has its alert, is still in the list or not folded into the Already alerting line", s.slug)
	}

	p.refused("/app/alerts Add alert, same again", "/app/alerts", url.Values{"service": {s.slug}, "min_severity": {"major-outage"}}, "You already have that alert")

	var more []string

	for _, slug := range s.slugs {
		if slug != s.slug && len(more) < 3 {
			more = append(more, slug)
		}
	}

	// Three more would make four: the pick is refused whole.
	p.refused("/app/alerts Add alert, three more on Free", "/app/alerts", url.Values{"service": more, "min_severity": {"major-outage"}},
		"Free covers alerts for 3 services. You can add 2 more services.")

	p.goTo("/app/alerts")

	if got := p.rows("#alerts"); len(got) != 1 {
		failf(t, "/app/alerts after a refused pick of three: %d rows, want the one alert", len(got))
	}

	// Two at once fill the plan.
	add(200, more[0], more[1])

	if p.notice() != "Alerts added." || len(p.rows("#alerts")) != 3 {
		failf(t, "/app/alerts Add alert, two at once: notice %q with %d rows, want \"Alerts added.\" and three rows", p.notice(), len(p.rows("#alerts")))
	}

	// Full, the picker says so and offers nothing more to tick.
	p.goTo("/app/alerts#add-alert")

	if got := p.text("#add-alert"); !strings.Contains(got, "You use all of them") || p.has(`#add-alert input[name="service"]`) {
		failf(t, "/app/alerts Add alert on a full Free plan: says %q, and a service can still be ticked", got)
	}

	p.refused("/app/alerts Add alert, fourth service", "/app/alerts", url.Values{"service": {more[2]}, "min_severity": {"major-outage"}}, "Free covers alerts for 3 services")
	p.clean("/app/alerts alert limit", "HTTP 400", "HTTP 403")

	p.goTo("/app/alerts")
	p.submit("/app/alerts alert row: Remove", `#alerts tbody tr form button[aria-label$=`+q("for "+name)+`]`, 200)
	p.submit("/app/alerts alert row: Remove, confirmed", `#ask button[type="submit"]`, 200)

	if p.landed() != "/app/alerts" || p.notice() != "Alert removed." || len(p.rows("#alerts")) != 2 {
		failf(t, "/app/alerts Remove alert: at %s, notice %q, %d rows; want /app/alerts, \"Alert removed.\", 2 rows", p.location(), p.notice(), len(p.rows("#alerts")))
	}

	for _, r := range p.rows("#alerts") {
		if strings.Contains(r, " "+name+" ") {
			failf(t, "/app/alerts Remove alert: the removed alert for %s is still listed", name)
		}
	}

	if p.has(`#drift-box`) {
		failf(t, "/app/alerts Add alert: drift alerts should be offered only on Pro")
	}

	p.refused("/app drift alert on Free", "/app/alerts", url.Values{"service": {s.slug}, "kind": {"drift"}, "min_severity": {"degraded"}}, "are part of Pro, not of Free")
	p.refused("/app alert for an unknown service", "/app/alerts", url.Values{"service": {"no-such-service"}}, "Pick a service")

	// --- channels: delete, add, duplicate ---
	p.goTo("/app/channels")

	if got := p.text(`#channels tbody tr:first-child td[data-l="Last alert"]`); !strings.Contains(got, "Nothing sent yet") {
		failf(t, "/app/channels channel row: last alert %q, want Nothing sent yet", got)
	}

	// A test goes out at once and the row says it was delivered. The smoke
	// server sends no mail: its mailer only writes to the log.
	p.submit("/app/channels channel row: Send test", `#channels tbody tr:first-child form[action$="/test"] button`, 200)

	if p.landed() != "/app/channels" || p.notice() != "Sent. Look in your channel." ||
		!strings.Contains(p.text(`#channels tbody tr:first-child td[data-l="Last alert"]`), "Delivered") {
		failf(t, "/app/channels Send test: at %s, notice %q, row %q", p.location(), p.notice(), p.rows("#channels"))
	}

	p.submit("/app/channels channel row: Remove", `#channels tbody tr:first-child form[action$="/delete"] button[type="submit"]`, 200)
	p.submit("/app/channels channel row: Remove, confirmed", `#ask button[type="submit"]`, 200)

	if p.landed() != "/app/channels" || p.notice() != "Channel removed." || len(p.rows("#channels")) != 0 || !strings.Contains(p.text("#channels"), "No channel, so no alert is sent") {
		failf(t, "/app/channels Remove channel: at %s, notice %q, rows %q", p.location(), p.notice(), p.rows("#channels"))
	}

	if got := p.str(`[...document.querySelectorAll('#add-channel input[name="kind"]')].map(o => o.value).join(",")`); got != "email,slack,discord,webhook" {
		failf(t, "/app/channels form on Free: offers %q, want email,slack,discord,webhook", got)
	}

	if got := p.text("main .ph"); !strings.Contains(got, "email comes once a day") {
		failf(t, "/app/channels on Free: %q; want it to say email alerts come once a day", got)
	}

	p.goTo("/app/channels#add-channel")
	p.submit("/app/channels Add channel", `#add-channel button[type="submit"]`, 200)

	if p.landed() != "/app/channels" || p.notice() != "Channel added." {
		failf(t, "/app/channels Add channel: at %s with notice %q", p.location(), p.notice())
	}

	if got := p.rows("#channels"); len(got) != 1 || got[0] != "Email "+addr+" Nothing sent yet Send test Edit" {
		failf(t, "/app/channels Add channel: the channels are %q, want email to %s", got, addr)
	}

	p.goTo("/app/channels#add-channel")
	p.submit("/app/channels Add channel, same again", `#add-channel button[type="submit"]`, 400)

	if !strings.Contains(p.alert(), "You already have that channel") {
		failf(t, "/app/channels Add channel, same again: alert %q", p.alert())
	}

	p.clean("/app/channels", "HTTP 400")

	// Free may post to Slack, Discord and webhooks, never to a private address.
	p.refused("/app webhook channel on Free", "/app/channels", url.Values{"kind": {"webhook"}, "url": {"https://127.0.0.1/hook"}}, "on a private network")
	p.refused("/app discord channel on Free", "/app/channels", url.Values{"kind": {"discord"}, "url": {"https://127.0.0.1/api/webhooks/1/x"}}, "on a private network")

	// --- what Free does not have ---
	for _, gate := range []struct{ path, section, want string }{
		{"/app/checks", "#probes", "You run a small script, or give us a key"},
		{"/app/keys", "#keys", "Create and revoke keys any time."},
		{"/app/billing", "main", "Paid plans can’t be bought here."},
	} {
		p.goTo(gate.path)

		if !strings.Contains(p.text(gate.section), gate.want) {
			failf(t, "%s on Free: does not say %q", gate.path, gate.want)
		}

		// The "Get started" card's own forms are on every plan.
		if p.has(`main form:not([action$="/delete"]):not([action="/signout"]):not([action="/app/start/close"]):not([action="/app/start/test"])`) {
			failf(t, "%s on Free: shows a form the plan cannot use", gate.path)
		}
	}

	if p.goTo("/app"); p.has("#sla") {
		failf(t, "/app on Free: shows the SLA reports, which Free does not include")
	}

	p.refused("/app API key on Free", "/app/keys", url.Values{"name": {"ci"}}, "API keys are part of Pro")
	p.refused("/app private probe on Free", "/app/probes", url.Values{"name": {"p"}, "kind": {"http"}, "base_url": {"https://127.0.0.1/"}}, "Checks of your own calls are part of Pro")
	p.refused("/app team invite on Free", "/app/team/invite", url.Values{"email": {email("invitee")}}, "The Free plan has a single seat. Contact us for more seats.")

	if p.goTo("/app/keys"); len(p.rows("#keys")) != 0 {
		failf(t, "/app/keys: refused requests left API keys behind: %q", p.rows("#keys"))
	}

	p.goTo("/app")
	p.page("the overview on the Free plan")
	p.clean("/app Free plan")
}

// TestCheckoutWithBillingUnconfigured: the plan buttons, signed out and in.
func TestCheckoutWithBillingUnconfigured(t *testing.T) {
	discover(t)
	p := open(t)

	p.see("/pricing", p.goTo("/pricing"), 200, "Pricing")

	got := p.str(`[...document.querySelectorAll("main .plan > a")].map(a => a.textContent.trim() + "=" + a.getAttribute("href")).join(" | ")`)
	if want := "Start free=/signup | Choose Pro=/app/billing/checkout?plan=pro&price=900 | Choose Pro=/app/billing/checkout?plan=pro&period=year&price=7900"; got != want {
		failf(t, "/pricing: the plan buttons are %q, want %q", got, want)
	}

	// The page opens on the monthly price: its button shows, the yearly one
	// waits behind the switch, and the switch shows it.
	shown := `[...document.querySelectorAll("main [data-period]")].filter(e => e.offsetParent !== null).map(e => e.dataset.period + ":" + e.textContent.trim()).join(" | ")`
	if got := p.str(shown); got != "month:$9 /mo | month:Choose Pro" {
		failf(t, "/pricing opens on %q, want the monthly price and its button", got)
	}

	if !strings.Contains(p.text(".periods"), "Save 27%") || !strings.Contains(p.body(), "14-day free trial") {
		failf(t, "/pricing: the switch does not say what a year saves, or the card does not name the trial")
	}

	p.click("/pricing Yearly", `label[for="period-year"]`)

	if got := p.str(shown); got != "year:$79 /yr | year:Choose Pro" {
		failf(t, "/pricing after Yearly shows %q, want the yearly price and its button", got)
	}

	p.shot("/pricing yearly")

	// The Pro card lists what works on this instance, the own calls first.
	pro := p.str(`[...document.querySelectorAll("main .plan h2")].filter(s => s.textContent.trim() === "Pro").map(s => [...s.closest(".plan").querySelectorAll("li")].map(li => li.textContent.trim()).join(" | ")).join("")`)
	if !strings.Contains(pro, "5 checks of your own calls") || !strings.Contains(pro, "Alerts for unlimited services (Free: 3)") || !strings.Contains(pro, "Drift alerts") || !strings.Contains(pro, "10,000 API calls a month") {
		failf(t, "/pricing: the Pro card reads %q", pro)
	}

	for _, old := range []string{"private probe", "coming soon"} {
		if strings.Contains(strings.ToLower(pro), old) {
			failf(t, "/pricing: the Pro card still offers %q: %q", old, pro)
		}
	}

	// Free and Pro are the plans on sale: no Team, no Enterprise.
	if main := p.text("main"); strings.Contains(main, "Team") || strings.Contains(main, "Enterprise") {
		failf(t, "/pricing still offers a Team or Enterprise plan")
	}

	// Signed out, a plan button asks you to sign in first.
	for _, href := range []string{"/app/billing/checkout?plan=pro&price=900", "/app/billing/checkout?plan=pro&period=year&price=7900"} {
		p.goTo("/pricing")

		if strings.Contains(href, "period=year") {
			p.click("/pricing Yearly", `label[for="period-year"]`)
		}

		p.see("/pricing "+href+", signed out", p.clickThrough("/pricing "+href, `main a[href="`+href+`"]`), 200, "Sign in")
	}

	p.goTo("/pricing")
	p.see("/pricing Start free", p.clickThrough("/pricing Start free", `main .plan > a[href="/signup"]`), 200, "Create your account")
	p.clean("/pricing signed out")

	// The home page leaves the plans to /pricing, and links to it.
	p.goTo("/")

	if p.has("#pricing") || p.has(`a[href^="/app/billing/checkout?plan="]`) {
		failf(t, "/: the home page still carries the plans")
	}

	// The home page's answer about your own API keys speaks of Pro and your
	// key, not of private probes against your keys and endpoints (#36).
	if home := p.str(`document.body.textContent`); strings.Contains(home, "private probes against your own keys and endpoints") {
		failf(t, "/: the answer about your own API keys still offers private probes against your endpoints")
	}

	p.see("/ link Pricing", p.clickThrough("/ link Pricing", `header a[href="/pricing"]`), 200, "Pricing")

	// Signed in: no provider is configured, and the page says so.
	p.signIn(email("buyer"))

	for _, path := range []string{"/pricing"} {
		p.goTo(path)

		st := p.clickThrough(path+" Choose Pro, signed in", `a[href="/app/billing/checkout?plan=pro&price=900"]`)
		p.shot(path + " choose pro with billing unconfigured")
		if st != 400 || p.h1() != "Billing" || !strings.HasPrefix(p.alert(), "Pro is not on sale yet.") {
			failf(t, "%s Choose Pro, signed in: HTTP %d, heading %q, alert %q; want the billing page saying that Pro is not on sale yet", path, st, p.h1(), p.alert())
		}

		p.clean(path+" checkout", "HTTP 400")
	}

	for _, query := range []string{"plan=team&provider=stripe", "plan=pro&provider=razorpay", "plan=enterprise", ""} {
		if st := p.goTo("/app/billing/checkout?" + query); st != 400 || p.alert() == "" || p.h1() != "Billing" {
			failf(t, "/app/billing/checkout?%s: HTTP %d, alert %q; want a refusal on the billing page", query, st, p.alert())
		}
	}

	p.clean("/app/billing/checkout", "HTTP 400")

	p.goTo("/app/billing")

	if got := p.text("main"); !strings.Contains(got, "You are on the Free plan") || strings.Contains(got, "Pay ") || strings.Contains(got, "Team") {
		failf(t, "/app/billing: %q; want the Free plan, no pay button and no Team plan", firstLine(got))
	}
}

// TestProPlanKeysAndRefusals: API keys end to end, and the refusal paths of
// everything that would otherwise call out to an address a visitor names.
func TestProPlanKeysAndRefusals(t *testing.T) {
	s := discover(t)
	p := open(t)
	addr := email("pro")

	p.signIn(addr)
	promote(t, addr, "pro")
	p.goTo("/app")

	if !strings.Contains(p.text(".side .ws"), "Pro plan") {
		fatalf(t, "/app: the team was promoted but the sidebar does not say Pro")
	}

	// --- API keys ---
	keyed := func(path, key string) answer {
		return call(t, "GET", path, nil, map[string]string{"X-API-Key": key})
	}

	p.goTo("/app/keys")

	if !strings.Contains(p.text("#keys"), "No API keys") {
		failf(t, "/app/keys on Pro with no key: %q, want the empty state", firstLine(p.text("#keys")))
	}

	p.click("/app/keys Create API key", `main .ph a[href="#add-key"]`)
	p.fill("/app/keys key form", "#key-name", "CI pipeline")
	p.submit("/app/keys key form: Create key", `#add-key button[type="submit"]`, 200)

	secret := p.text("#reveal pre")
	if n := p.num(`document.querySelectorAll("main pre").length`); n != 1 || len(secret) < 24 {
		fatalf(t, "/app Create API key: %v secrets shown (%d characters), want exactly one", n, len(secret))
	}

	reveal := p.text("#reveal")
	if p.notice() != "API key created." || !strings.Contains(reveal, "Copy it now") || !strings.Contains(reveal, "We show it only now.") {
		failf(t, "/app Create API key: notice %q; want \"API key created.\" and the copy-it-now warning", p.notice())
	}

	keys := p.rows("#keys")
	if len(keys) != 1 || !strings.HasPrefix(keys[0], "CI pipeline ") || !strings.HasSuffix(keys[0], "Never Revoke") {
		fatalf(t, "/app Create API key: the keys are %q, want one \"CI pipeline\" never used", keys)
	}

	prefix := strings.TrimSuffix(strings.Fields(strings.TrimPrefix(keys[0], "CI pipeline "))[0], "…")
	if prefix == "" || !strings.HasPrefix(secret, prefix) || len(prefix) >= len(secret)/2 {
		failf(t, "/app Create API key: the listed prefix %q should be a short start of the secret", prefix)
	}

	if n := strings.Count(p.str(`document.documentElement.outerHTML`), secret); n != 1 {
		failf(t, "/app Create API key: the secret appears %d times in the page, want once", n)
	}

	p.clean("/app Create API key")

	p.goTo("/app/keys")

	p.shot("api key after a reload, the secret is gone")
	if p.has("main pre") || strings.Contains(p.str(`document.documentElement.outerHTML`), secret) {
		failf(t, "/app after a reload: the API key secret is still on the page; it must be shown once")
	}

	if got := p.rows("#keys"); len(got) != 1 || !strings.HasPrefix(got[0], "CI pipeline "+prefix) {
		failf(t, "/app after a reload: the keys are %q, want the one just made", got)
	}

	var svc struct {
		Data struct {
			Slug   string `json:"slug"`
			Models []struct {
				ID uint32 `json:"monitor_id"`
			} `json:"models"`
		} `json:"data"`
	}

	a := keyed("/api/v1/services/"+s.slug, secret)
	if err := json.Unmarshal([]byte(a.Body), &svc); a.Status != 200 || err != nil || svc.Data.Slug != s.slug {
		fatalf(t, "GET /api/v1/services/%s with the new key: HTTP %d %s", s.slug, a.Status, firstLine(a.Body))
	}

	calls := 1

	paths := []string{"/api/v1/incidents"}
	if len(svc.Data.Models) > 0 {
		paths = append(paths, fmt.Sprintf("/api/v1/monitors/%d/metrics", svc.Data.Models[0].ID))
	}

	for _, path := range paths {
		if a := keyed(path, secret); a.Status != 200 || !strings.HasPrefix(a.Type, "application/json") {
			failf(t, "GET %s with the new key: HTTP %d %s", path, a.Status, firstLine(a.Body))
		}

		calls++
	}

	if a := keyed("/api/v1/services/no-such-service", secret); a.Status != 404 {
		failf(t, "GET /api/v1/services/no-such-service with the new key: HTTP %d, want 404", a.Status)
	}

	if a := keyed("/api/v1/services/"+s.slug, secret+"x"); a.Status != 401 {
		failf(t, "GET /api/v1/services/%s with a wrong key: HTTP %d, want 401", s.slug, a.Status)
	}

	p.goTo("/app/keys")

	if got := p.text("#usage"); !strings.Contains(got, "of 10,000") {
		failf(t, "/app keys on Pro: %q, want the 10,000-call quota", got)
	} else if used := p.text("#usage b"); used == "0" {
		failf(t, "/app keys: %d calls were just made with the key and the page still says 0", calls)
	}

	// "Last used" is written by the one-minute cron, so it is polled for.
	used := false

	for deadline := time.Now().Add(80 * time.Second); time.Now().Before(deadline) && !used; {
		p.goTo("/app/keys")

		if got := p.rows("#keys"); len(got) == 1 && !strings.Contains(got[0], " never Revoke") {
			used = true
		} else {
			time.Sleep(2 * time.Second)
		}
	}

	if !used {
		failf(t, "/app keys: 80s after %d calls the key still reads as never used: %q", calls, p.rows("#keys"))
	}

	p.submit("/app key row: Revoke", `#keys tbody form[action$="/revoke"] button[type="submit"]`, 200)
	p.submit("/app key row: Revoke, confirmed", `#ask button[type="submit"]`, 200)

	if p.landed() != "/app/keys" || p.notice() != "API key revoked." {
		failf(t, "/app Revoke: at %s with notice %q", p.location(), p.notice())
	}

	if got := p.rows("#keys"); len(got) != 1 || !strings.HasSuffix(got[0], "Revoked") || p.has(`#keys form[action$="/revoke"]`) {
		failf(t, "/app Revoke: the keys are %q, want the key marked Revoked with no button", got)
	}

	if a := keyed("/api/v1/services/"+s.slug, secret); a.Status != 401 {
		failf(t, "GET /api/v1/services/%s with the revoked key: HTTP %d, want 401", s.slug, a.Status)
	}

	p.clean("/app keys")

	// --- drift alerts come with Pro ---
	p.goTo("/app/alerts#add-alert")

	if p.has("#pick-count") {
		failf(t, "/app/alerts Add alert on Pro: the picker shows a limit: %q", p.text("#pick-count"))
	}

	// The drift box shows once a service drift checks run on is picked.
	if p.is(`!document.getElementById("drift-box").hidden`) {
		failf(t, "/app/alerts Add alert on Pro: the drift box shows before a service is picked")
	}

	p.click("/app/alerts Add alert: pick "+s.slug, `#add-alert label.popt:has(input[name="service"][value="`+s.slug+`"])`)
	p.click("/app/alerts Add alert: Also tell me when a model's answers change", `#drift-box`)
	p.submit("/app/alerts Add alert with drift", `#alert-form button[type="submit"]`, 200)

	got := p.rows("#alerts")
	drifts, statuses := 0, 0

	for _, r := range got {
		switch {
		case strings.HasSuffix(r, " Model drift Edit"):
			drifts++
		case strings.HasSuffix(r, " Status changes Edit"):
			statuses++
		}
	}

	if drifts != 1 || statuses < 1 {
		failf(t, "/app/alerts Add alert with drift on Pro: the alerts are %q, want a status alert and a drift alert", got)
	}

	// --- webhook and Slack channels: only the refusals. A channel that was
	// accepted would be called when an incident opens. ---
	p.goTo("/app/channels#add-channel")

	if got := p.str(`[...document.querySelectorAll('#add-channel input[name="kind"]')].map(o => o.value).join(",")`); got != "email,slack,discord,webhook" {
		failf(t, "/app/channels form on Pro: offers %q, want email,slack,discord,webhook", got)
	}

	p.click("/app/channels form: Webhook", `#add-channel label.ropt:has(input[name="kind"][value="webhook"])`)
	p.fill("/app/channels form", "#channel-url", "https://127.0.0.1/hook")
	p.submit("/app/channels form: Add webhook to 127.0.0.1", `#add-channel button[type="submit"]`, 400)

	if p.alert() != "We can’t reach that address: it is on a private network." {
		failf(t, "/app webhook to https://127.0.0.1/hook: alert %q, want the private-address refusal", p.alert())
	}

	p.clean("/app webhook refusal", "HTTP 400")

	for target, want := range map[string]string{
		"https://10.0.0.5/hook":              "on a private network",
		"https://192.168.1.10/hook":          "on a private network",
		"https://169.254.169.254/latest":     "on a private network",
		"https://[::1]/hook":                 "on a private network",
		"https://0.0.0.0/hook":               "on a private network",
		"http://203.0.113.9/hook":            "has to start with https://",
		"https://user:pass@203.0.113.9/hook": "Take the username and password out of the address.",
		"":                                   "",
	} {
		for _, kind := range []string{"webhook", "slack"} {
			r := p.post("/app/channels", url.Values{"csrf": {p.csrf()}, "kind": {kind}, "url": {target}})
			if r.Status < 400 || r.Status > 499 || !strings.Contains(r.Alert, want) || r.Alert == "" {
				failf(t, "/app %s channel to %q: HTTP %d, alert %q; want a refusal mentioning %q", kind, target, r.Status, r.Alert, want)
			}
		}
	}

	p.clean("/app channel refusals", "HTTP 4")
	p.goTo("/app/channels")

	for _, r := range p.rows("#channels") {
		if !strings.HasPrefix(r, "Email ") {
			failf(t, "/app channels: a refused webhook was stored: %q", r)
		}
	}

	// --- private probes: only the refusals. A stored probe would call the
	// address it was given. ---
	p.goTo("/app/checks")

	if !strings.Contains(p.text("main .ph"), "Your plan includes 5") || !p.has(`form[action="/app/probes"]`) || p.has("#probes") {
		fatalf(t, "/app/checks on Pro: want the empty state, the forms and a limit of 5")
	}

	// Key mode sits under the way that keeps the key with the customer: a
	// link below the list opens its panel.
	p.click("/app/checks key mode", `main a[href="#add-probe"]`)

	kind := p.str(`document.querySelector("#probe-kind").value`)

	p.click("/app/checks probe form, empty", `#add-probe button[type="submit"]`)

	if !p.is(`document.querySelector("#probe-name").validity.valueMissing`) || p.location() != "/app/checks#add-probe" {
		failf(t, "/app/checks probe form, empty name: the browser did not hold the form back (at %s)", p.location())
	}

	p.fill("/app probe form", "#probe-name", "Smoke probe")
	p.fill("/app probe form", "#probe-model", "smoke-model")
	p.fill("/app probe form", "#probe-url", "https://127.0.0.1/")
	p.fill("/app probe form", "#probe-key", "sk-smoke-not-a-key")
	p.submit("/app/checks probe form: Add check on 127.0.0.1", `#add-probe button[type="submit"]`, 400)

	if p.alert() != "We can’t reach that address: it is on a private network." {
		failf(t, "/app private probe to https://127.0.0.1/: alert %q, want the private-address refusal", p.alert())
	}

	p.clean("/app probe refusal", "HTTP 400")

	private := "https://127.0.0.1/"

	for what, c := range map[string]struct {
		form url.Values
		want string
	}{
		"no name":            {url.Values{"kind": {kind}, "model": {"m"}, "base_url": {private}}, "Give the check a name"},
		"a blank name":       {url.Values{"name": {"   "}, "kind": {kind}, "model": {"m"}, "base_url": {private}}, "Give the check a name"},
		"an unknown kind":    {url.Values{"name": {"p"}, "kind": {"no-such-kind"}, "model": {"m"}, "base_url": {private}}, "Pick what to check"},
		"no model":           {url.Values{"name": {"p"}, "kind": {kind}, "base_url": {private}}, ""},
		"http kind, no URL":  {url.Values{"name": {"p"}, "kind": {"http"}}, ""},
		"a plain-http URL":   {url.Values{"name": {"p"}, "kind": {kind}, "model": {"m"}, "base_url": {"http://203.0.113.9/"}}, "has to start with https://"},
		"a metadata address": {url.Values{"name": {"p"}, "kind": {kind}, "model": {"m"}, "base_url": {"https://169.254.169.254/"}}, "on a private network"},
		"a word as interval": {url.Values{"name": {"p"}, "kind": {kind}, "model": {"m"}, "base_url": {private}, "every_s": {"soon"}}, "Pick how often to check"},
	} {
		c.form.Set("csrf", p.csrf())

		r := p.post("/app/probes", c.form)
		if r.Status < 400 || r.Status > 499 || r.Alert == "" || !strings.Contains(r.Alert, c.want) {
			failf(t, "/app private probe with %s: HTTP %d, alert %q; want a refusal mentioning %q", what, r.Status, r.Alert, c.want)
		}
	}

	p.clean("/app probe refusals", "HTTP 4")
	p.goTo("/app/checks")

	if got := p.rows("#probes"); len(got) != 0 {
		failf(t, "/app/checks: a refused probe was stored: %q", got)
	}

	// --- a check you run: the key never reaches us. Adding one shows a
	// report token once and the setup; a report sent with it shows in the
	// row, and nothing on the page holds the token again. ---
	p.click("/app/checks Add check", `#choice-self a[href="#add-check"]`)
	p.fill("/app/checks check form", "#check-name", "Smoke check")
	p.fill("/app/checks check form", "#check-model", "smoke-model")
	p.submit("/app/checks check form: Add check", `#add-check button[type="submit"]`, 200)

	if !strings.HasPrefix(p.notice(), "“Smoke check” is added.") {
		failf(t, "/app/checks Add check: notice %q, want it to say that the check is added", p.notice())
	}

	token := p.text("#reveal pre")
	if !strings.HasPrefix(token, "opensi_report_") {
		fatalf(t, "/app/checks Add check: the token shown is %q", token)
	}

	setup := p.strSafe(`[...document.querySelectorAll('[id^="setup-"]')].map(e => e.textContent).join(" ")`)
	if got := p.text("#probes"); !strings.Contains(got, "You run it") || !strings.Contains(setup, "OPENSI_REPORT_TOKEN") || strings.Contains(got+setup, token) {
		failf(t, "/app/checks Add check: the row reads %q and its setup %q", firstLine(got), firstLine(setup))
	}

	sent, err := eval[float64](p, `fetch("/api/v1/checks/results", {method: "POST", headers: {"Authorization": "Bearer " + `+q(token)+`, "Content-Type": "application/json"}, body: JSON.stringify({status: 200, latency_ms: 321, error: ""})}).then(r => r.status)`)
	if err != nil || sent != 202 {
		failf(t, "POST /api/v1/checks/results with the new token: HTTP %v (%v), want 202", sent, err)
	}

	p.goTo("/app/checks")

	if got := p.text("#probes"); !strings.Contains(got, "321 ms") || strings.Contains(got, token) {
		failf(t, "/app after a report: the check reads %q, want its 321 ms", firstLine(got))
	}

	p.clean("/app check you run")

	// Pro is still one seat.
	p.refused("/app team invite on Pro", "/app/team/invite", url.Values{"email": {email("invitee")}}, "single seat")
}

// TestTeamPlanInvite: the invite form only a Team plan shows.
func TestTeamPlanInvite(t *testing.T) {
	discover(t)
	p := open(t)
	owner, guest := email("owner"), email("guest")

	p.signIn(owner)
	promote(t, owner, "team")

	// A team already on the Team plan keeps what it has: the SLA reports on
	// the overview, and its seats.
	if p.goTo("/app"); !p.has("#sla") {
		failf(t, "/app on the Team plan: no SLA reports")
	}

	p.goTo("/app/settings?tab=team")

	if !strings.Contains(p.text("#team"), "Your plan includes 10 seats") || !p.has(`form[action="/app/team/invite"]`) {
		fatalf(t, "/app/settings team on the Team plan: want 10 seats and the invite form: %q", firstLine(p.text("#team")))
	}

	p.click("/app invite form, empty", `form[action="/app/team/invite"] button[type="submit"]`)

	if !p.is(`document.querySelector("#invite-email").validity.valueMissing`) {
		failf(t, "/app invite form, empty: the browser did not hold the form back")
	}

	p.fill("/app invite form", "#invite-email", guest)
	p.submit("/app invite form: Invite", `form[action="/app/team/invite"] button[type="submit"]`, 200)

	if p.landed() != "/app/settings?tab=team" || !strings.HasPrefix(p.notice(), "Added to the team.") {
		failf(t, "/app Invite: at %s with notice %q, want the Team tab of Settings", p.location(), p.notice())
	}

	// The third cell of each row is the seat control: "You" for the owner,
	// "Remove" for a member the owner can take a seat back from.
	if got := p.rows("#team"); len(got) != 2 || got[0] != owner+" owner You" || got[1] != guest+" member Remove" {
		failf(t, "/app Invite: the members are %q, want the owner and %s as member", got, guest)
	}

	if l := mail(t, guest, "/signin"); l != baseURL+"/signin" {
		failf(t, "/app Invite: the invitation mailed to %s links to %q, want %s/signin", guest, l, baseURL)
	}

	p.clean("/app Invite")

	p.fill("/app invite form", "#invite-email", guest)
	p.submit("/app invite form: Invite the same person", `form[action="/app/team/invite"] button[type="submit"]`, 400)

	if !strings.Contains(p.alert(), "already on the team") {
		failf(t, "/app Invite the same person: alert %q", p.alert())
	}

	p.clean("/app Invite twice", "HTTP 400")
	p.refused("/app invite of a non-address", "/app/team/invite", url.Values{"email": {"not-an-address"}}, "does not look like an email address")

	// The guest signs in and lands in the owner's team, without the owner's powers.
	g := open(t)
	g.signIn(guest)
	g.goTo("/app/settings?tab=team")

	if got := g.rows("#team"); len(got) != 2 || got[0] != owner+" owner —" || got[1] != guest+" member Leave" {
		failf(t, "/app as the invited member: the team is %q, want the owner's team of two", got)
	}

	if !strings.Contains(g.text("main"), "Only the team owner can invite people") || g.has(`form[action="/app/team/invite"]`) {
		failf(t, "/app as the invited member: a member is offered the invite form")
	}

	g.refused("/app invite by a member", "/app/team/invite", url.Values{"email": {email("third")}}, "Only the team owner can invite people")
}

// TestFormsNeedTheirToken: every signed-in POST without the CSRF token of
// its own session is refused, and changes nothing.
func TestFormsNeedTheirToken(t *testing.T) {
	s := discover(t)
	p := open(t)

	self := email("csrf")
	p.signIn(self)

	stranger := open(t)
	stranger.signIn(email("csrf-other"))
	foreign := stranger.csrf()

	invitee := email("csrf-invitee")
	forms := map[string]url.Values{
		"/app/alerts":               {"service": {s.slug}, "kind": {"status"}, "min_severity": {"degraded"}},
		"/app/alerts/1/delete":      {},
		"/app/channels":             {"kind": {"email"}},
		"/app/channels/1/delete":    {},
		"/app/checks":               {"name": {"c"}, "service": {s.slug}, "model": {"m"}},
		"/app/keys":                 {"name": {"ci"}},
		"/app/keys/1/revoke":        {},
		"/app/probes":               {"name": {"p"}, "kind": {"http"}, "base_url": {"https://127.0.0.1/"}},
		"/app/probes/1/delete":      {},
		"/app/team/invite":          {"email": {invitee}},
		"/app/weekly":               {"weekly": {"on"}},
		"/app/alerts/weekly":        {"weekly": {"on"}},
		"/app/settings/weekly":      {"weekly": {"on"}},
		"/app/settings/time-zone":   {"zone": {"Europe/Paris"}},
		"/app/settings/alert-email": {"email": {invitee}},
		"/app/settings/delete":      {},
		"/signout":                  {},
		"/app/start/services":       {"service": {s.slug}},
		"/app/start/test":           {"at": {"/app"}},
		"/app/start/began":          {"step": {"services"}},
		"/app/start/close":          {"at": {"/app"}, "step": {"services"}},
	}

	// The list above holds every form on the dashboard's pages.
	for _, page := range []string{"/app", "/app/alerts", "/app/channels", "/app/history", "/app/checks", "/app/keys", "/app/billing", "/app/settings", "/app/settings?tab=team", "/app/settings?tab=activity"} {
		p.goTo(page)

		onPage := strings.Fields(p.str(`[...new Set([...document.querySelectorAll('form[method="post"]')].map(f => f.getAttribute("action").replace(/\/[0-9]+\//, "/1/")))].join(" ")`))
		for _, action := range onPage {
			if _, ok := forms[action]; !ok {
				failf(t, "%s: the form %s is not in this test's list", page, action)
			}
		}

		if n := p.num(`[...document.querySelectorAll('form[method="post"]')].filter(f => !f.querySelector('input[name="csrf"]')).length`); n != 0 {
			failf(t, "%s: %v forms carry no CSRF token", page, n)
		}
	}

	for path, form := range forms {
		for what, token := range map[string]string{"no token": "", "a made-up token": "0123456789abcdef0123456789abcdef", "another session's token": foreign} {
			f := url.Values{}
			for k, v := range form {
				f[k] = v
			}

			if token != "" {
				f.Set("csrf", token)
			}

			r := p.post(path, f)

			// The script's own call is answered in JSON, with no page.
			if path == "/app/start/began" {
				if r.Status != 403 {
					failf(t, "POST %s with %s: HTTP %d, want 403", path, what, r.Status)
				}

				continue
			}

			if r.Status != 403 || r.Title != "That form has expired" || !strings.Contains(r.Alert, "That form has expired") {
				failf(t, "POST %s with %s: HTTP %d, heading %q, alert %q; want the 403 \"That form has expired\" page", path, what, r.Status, r.Title, r.Alert)
			}
		}
	}

	p.clean("POSTs without a token", "HTTP 403")

	// Nothing happened: still signed in, nothing created.
	p.see("/app after the refused POSTs", p.goTo("/app"), 200, "Overview")

	// The card is neither closed nor made small.
	if !p.has(`#guide:not(.small) .gw-step`) {
		failf(t, "/app after the refused POSTs: the Get started card is gone or small")
	}

	created := 0
	for page, section := range map[string]string{"/app/alerts": "#alerts", "/app/channels": "#channels", "/app/keys": "#keys", "/app/checks": "#kept-checks"} {
		p.goTo(page)
		created += len(p.rows(section))
	}

	if created != 0 {
		failf(t, "/app after the refused POSTs: %d alerts, channels, keys or checks were created", created)
	}

	// Free has no Team tab to look at: an invite that got through would be
	// a user for the invited address, so that is looked for where it is kept.
	if n := smokeSQL(t, `SELECT COUNT(*) FROM users WHERE email = '`+invitee+`'`); n != "0" {
		failf(t, "/app after the refused POSTs: the invite created %s users", n)
	}

	if n := smokeSQL(t, `SELECT COUNT(*) FROM newsletter_subscribers WHERE email = '`+self+`'`); n != "0" {
		failf(t, "/app after the refused POSTs: the weekly email was turned on")
	}

	// The same through the page: the token is taken out of a form, the button is clicked.
	p.goTo("/app/alerts#add-alert")
	p.run("remove the token", waitFor, script(`document.querySelector('form[action="/app/alerts"] input[name="csrf"]').remove()`))

	if st := p.clickThrough("/app alert form without its token", `form[action="/app/alerts"] button[type="submit"]`); st != 403 || p.h1() != "That form has expired" {
		failf(t, "/app alert form without its token: HTTP %d, heading %q; want the refusal page", st, p.h1())
	}

	p.shot("form without its token is refused")
	if !strings.Contains(p.body(), "Go back to the dashboard and try again") {
		failf(t, "refusal page: does not say what to do next")
	}

	p.see("refusal page link Go to Overview", p.clickThrough("refusal page link Go to Overview", `main a[href="/app"]`), 200, "Overview")
	p.clean("form without a token", "HTTP 403")

	// Signed out, a POST to the app goes to the sign-in page.
	out := open(t)
	out.goTo("/about")

	if r := out.post("/app/alerts", forms["/app/alerts"]); r.URL != "/signin" || r.Title != "Sign in" {
		failf(t, "POST /app/alerts signed out: ended at %s %q, want the sign-in page", r.URL, r.Title)
	}
}

// TestAdmin: the allow-listed address gets the page and its button; anyone
// else gets a 404, and nobody signed in gets the sign-in page.
func TestAdmin(t *testing.T) {
	discover(t)

	if adminEmail == "" {
		t.Skip("SMOKE_ADMIN_EMAIL is not set; run.sh sets it to the server's ADMIN_EMAILS")
	}

	// Signed out.
	out := open(t)
	out.see("/admin signed out", out.goTo("/admin"), 200, "Sign in")

	out.shot("admin signed out goes to sign in")
	if out.location() != "/signin?next=%2Fadmin" {
		failf(t, "/admin signed out: at %s, want /signin?next=%%2Fadmin", out.location())
	}

	if r := out.post("/admin/reload", url.Values{}); r.URL != "/signin" {
		failf(t, "POST /admin/reload signed out: ended at %s, want /signin", r.URL)
	}

	// Signed in, not an admin.
	guest := open(t)
	guest.signIn(email("not-admin"))

	if st := guest.goTo("/admin"); st != 404 || guest.h1() != "That page isn’t here" {
		failf(t, "/admin as a non-admin: HTTP %d, heading %q; want the 404 page", st, guest.h1())
	}

	if r := guest.post("/admin/reload", url.Values{"csrf": {"x"}}); r.Status != 404 {
		failf(t, "POST /admin/reload as a non-admin: HTTP %d, want 404", r.Status)
	}

	guest.shot("admin as a non-admin is the 404 page")
	guest.goTo("/app")

	if guest.has(".sides") || guest.has(`a[href^="/admin"]`) {
		failf(t, "/app as a non-admin: the page speaks of the admin's side")
	}

	guest.goTo("/admin")
	guest.clean("/admin as a non-admin", "HTTP 404")
	menuRows(t, guest, "an ordinary person", "Sign out")

	// The admin.
	p := open(t)
	p.signIn(adminEmail)

	// The sidebar carries the switch to the admin pages and Sign out; the
	// overview does not repeat them.
	if p.has(`main a[href="/admin"]`) || p.has(`main form[action="/signout"]`) {
		failf(t, "/app: the overview repeats the sidebar's Admin or Sign out")
	}

	links := `[...document.querySelectorAll('.side .nav[href^="/a"]')].map(a => a.getAttribute("href")).join(" ")`
	if got := p.str(links); strings.Contains(got, "/admin") || !strings.HasPrefix(got, "/app /app/alerts ") {
		failf(t, "/app: the menu of an admin's own pages links %q", got)
	}

	if p.has("#test-mode") {
		failf(t, "/app: the test-mode bar shows on a server with no payment provider")
	}

	menuRows(t, p, "an admin", "Admin", "Sign out")
	p.goTo("/app")
	p.see("the switch to Admin", p.clickThrough("the switch to Admin", `.side .sides a[href="/admin"]`), 200, "Operations")

	if got := p.str(links); got != "/admin /admin/usage /admin/issues /admin/waitlist /admin/owners /admin/write /admin/digest /admin/free-pro /admin/offers /admin/sponsors /admin/spend /admin/config /admin/audit" {
		failf(t, "/admin: the menu links %q", got)
	}

	p.see("the switch to User", p.clickThrough("the switch to User", `.side .sides a[href="/app"]`), 200, "Overview")

	// On a phone the switch is in the top bar, and the bar below changes.
	for _, w := range []int64{320, 390} {
		resize(p, w)
		p.goTo("/app")
		p.see("the phone's switch to Admin", p.clickThrough("the phone's switch to Admin", `.topbar .sides a[href="/admin"]`), 200, "Operations")

		if got := p.str(`[...document.querySelectorAll('.bbar a')].map(a => a.getAttribute("href")).join(" ")`); !strings.HasPrefix(got, "/admin /admin/issues /admin/waitlist ") || !strings.HasSuffix(got, " #menu") {
			failf(t, "/admin at %dpx: the bar links %q", w, got)
		}

		if !p.is(`document.documentElement.scrollWidth <= innerWidth && [...document.querySelectorAll('.topbar .sides a')].every(a => a.getBoundingClientRect().height >= 44) && (function(){ var a = [...document.querySelectorAll('.bbar a')].map(function (e) { var r = document.createRange(); r.selectNodeContents(e.lastChild); return r.getBoundingClientRect(); }); return a.every(function (x, i) { return !i || x.left - a[i - 1].right >= 6; }); })()`) {
			failf(t, "/admin at %dpx: the switch is small, the page is wider than the screen, or names of the bar touch", w)
		}

		p.shot(fmt.Sprintf("admin side at %dpx", w))
		p.see("the phone's switch to User", p.clickThrough("the phone's switch to User", `.topbar .sides a[href="/app"]`), 200, "Overview")
	}

	resize(p, 1440)
	p.goTo("/")
	// Signed in, Admin and Sign out are in the header's "More" menu.
	p.click("header More", `header details.more summary`)
	p.see("header link Admin", p.clickThrough("header link Admin", `header a[href="/admin"]`), 200, "Operations")

	for path, wants := range map[string][]string{
		"/admin": {
			"Calls to models today", // nothing real ran
			"Last checks", "Revenue a month", "Going on now",
		},
		"/admin/spend":  {"Nothing spent", "No call in the last 7 days cost anything."},
		"/admin/config": {"Checks without a key are made up", "This config", "Posts by the site itself"}, // simulation is on
	} {
		p.see(path, p.goTo(path), 200, "")
		p.page("the admin page " + path)

		// The figures for looking into a problem are folded away.
		if path == "/admin" {
			p.click("/admin: Inside the monitor", `#inside > summary`)
		}

		body := p.body()

		for _, want := range wants {
			if !strings.Contains(body, want) {
				failf(t, "%s: the page does not say %q", path, want)
			}
		}

		if path == "/admin" && (strings.Contains(body, "Monitoring degraded") || !strings.Contains(body, "On time")) {
			failf(t, "/admin: the checks do not run on time")
		}

		p.clean(path)
	}

	if r := p.post("/admin/reload", url.Values{}); r.Status != 403 || r.Title != "Not allowed" || !strings.Contains(r.Text, "This form has expired") {
		failf(t, "POST /admin/reload without the token: HTTP %d, heading %q; want the 403 page", r.Status, r.Title)
	}

	p.clean("/admin reload without a token", "HTTP 403")

	p.goTo("/admin/config")
	p.see("/admin/config Reload config", p.clickThrough("/admin/config Reload config", `form[action="/admin/reload"] button[type="submit"]`), 200, "Config")

	p.shot("admin, config reloaded")
	if p.location() != "/admin/config?reloaded=ok" {
		failf(t, "/admin/config Reload config: landed on %s, want /admin/config?reloaded=ok", p.location())
	}

	if got := p.notice(); !strings.HasPrefix(got, "Done. The new config") {
		failf(t, "/admin Reload config: the page says %q, want \"Done. The new config …\"", got)
	}

	if !strings.Contains(p.body(), "Last read again") {
		failf(t, "/admin Reload config: the running-config table has no \"Last read again\" row")
	}

	p.clean("/admin reload")

	// An amount of money is not cut in two on a narrow stat card.
	resize(p, 900)
	p.goTo("/admin")

	if cut := p.str(`[...document.querySelectorAll(".stat .v")].filter(e => getComputedStyle(e).overflowWrap !== "normal").map(e => e.innerText).join(" | ")`); cut != "" {
		failf(t, "/admin at 900px: these figures may be broken inside a word: %s", cut)
	}
}

// TestSignOut: both buttons, and what the old cookie is worth afterwards.
func TestSignOut(t *testing.T) {
	discover(t)

	replay := func(cookie string) answer {
		return call(t, "GET", "/app", nil, map[string]string{"Cookie": sessionCookie + "=" + cookie})
	}

	for _, c := range []struct{ from, button string }{
		{"/", `header form[action="/signout"] button[type="submit"]`},
		{"/app", `.side form[action="/signout"] button[type="submit"]`},
		{"/app/settings", `main form[action="/signout"] button[type="submit"]`},
	} {
		where := c.from + " button Sign out"
		p := open(t)

		p.signIn(email("signout"))

		old := p.cookies()[sessionCookie]
		if a := replay(old); old == "" || a.Status != 200 {
			fatalf(t, "%s: the session cookie replayed outside the browser gives HTTP %d before signing out, want 200", where, a.Status)
		}

		p.goTo(c.from)

		if c.from == "/" { // in the header's "More" menu
			p.click(where+": More", `header details.more summary`)
		}

		p.see(where, p.clickThrough(where, c.button), 200, "See which AI services are down")

		p.shot(where + ", signed out")
		if p.location() != "/" || !p.has(`header a[href="/signin"]`) || p.has(`header form[action="/signout"]`) {
			failf(t, "%s: at %s; want the home page with the signed-out header", where, p.location())
		}

		if v, ok := p.cookies()[sessionCookie]; ok && v != "" {
			failf(t, "%s: the browser still holds the session cookie", where)
		}

		p.goTo("/app")

		if p.location() != "/signin" {
			failf(t, "%s: /app afterwards is at %s, want /signin", where, p.location())
		}

		if a := replay(old); a.Status != 302 || a.Location != "/signin" {
			failf(t, "%s: the old session cookie still opens /app (HTTP %d %s); it must be dead on the server", where, a.Status, a.Location)
		}

		p.clean(where)
	}
}

// TestPassword: an account with a password in a real browser. The buttons
// show it and make a random one, and what is made is what signs in.
func TestPassword(t *testing.T) {
	discover(t)
	p, addr := open(t), email("password")

	p.see("/signup", p.goTo("/signup"), 200, "Create your account")
	p.fill("/signup", "#signin-email", addr)
	p.click("/signup Make a strong one", `[data-pw-make]`)

	made := p.str(`document.querySelector("#signin-password").value`)
	if !regexp.MustCompile(`^([a-z2-9]{5}-){3}[a-z2-9]{5}$`).MatchString(made) || !p.is(`document.querySelector("#signin-password").type === "text"`) {
		failf(t, "/signup: \"Make a strong one\" made %q, or did not show it", made)
	}

	p.click("/signup Hide", `[data-pw-show]`)

	if !p.is(`document.querySelector("#signin-password").type === "password"`) {
		failf(t, "/signup: Hide does not hide the password")
	}

	if st := p.clickThrough("/signup Create account", `form[action="/signup"] button[type="submit"]`); st != 200 || !strings.Contains(p.h1(), "Check your inbox") {
		fatalf(t, "/signup: HTTP %d, heading %q, alert %q", st, p.h1(), p.alert())
	}

	p.useLink(addr, mail(t, addr, "/auth/magic?token="))
	p.clean("sign up with a password")

	other := open(t)

	for i, password := range []string{"not-the-one-at-all", made} {
		other.goTo("/signin")
		other.fill("/signin", "#signin-email", addr)
		other.fill("/signin", "#signin-password", password)
		st := other.clickThrough("/signin with a password", `form[action="/signin/password"] button[type="submit"]`)

		if i == 0 && (st != 400 || !strings.Contains(other.alert(), "don’t match")) || i == 1 && other.location() != "/app" {
			failf(t, "/signin with password %d: HTTP %d at %s, alert %q", i, st, other.location(), other.alert())
		}
	}

	other.see("/app/password", other.goTo("/app/password"), 200, "Change your password")
	other.clean("password pages", "HTTP 400")
}
