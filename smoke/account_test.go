package smoke

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

const sessionCookie = "opensi_session"

// rows is the text of each body row of the table in a dashboard section.
func (p *tab) rows(section string) []string {
	p.t.Helper()

	raw := p.str(`JSON.stringify([...document.querySelectorAll(` + q(section+" tbody tr") + `)].map(r => r.innerText.replace(/\s+/g, " ").trim()))`)

	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		fatalf(p.t, "read the rows of %s: %v", section, err)
	}

	return out
}

func (p *tab) notice() string { return p.text(`main [role="status"]`) }
func (p *tab) alert() string  { return p.text(`main [role="alert"]`) }

// submit clicks a dashboard button and expects the dashboard back.
func (p *tab) submit(where, sel string, wantStatus int) {
	p.t.Helper()

	if st := p.clickThrough(where, sel); st != wantStatus || p.h1() != "Dashboard" {
		fatalf(p.t, "%s: HTTP %d and heading %q (alert %q), want %d and the dashboard", where, st, p.h1(), p.alert(), wantStatus)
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

	if r.Title != "Dashboard" {
		failf(p.t, "%s: the refusal is shown on %q, want the dashboard", where, r.Title)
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
	p.click("/signin, empty", `form[action="/signin"] button[type="submit"]`)

	if !p.is(`document.querySelector("#signin-email").validity.valueMissing`) || p.h1() != "Sign in" {
		failf(t, "/signin, empty address: the browser did not hold the form back (heading %q)", p.h1())
	}

	if r := p.post("/signin", url.Values{"email": {"not-an-address"}}); r.Status != 400 || !strings.Contains(r.Alert, "does not look like an email address") || r.Title != "Sign in" {
		failf(t, "POST /signin with \"not-an-address\": HTTP %d, heading %q, alert %q; want 400 on the sign-in page", r.Status, r.Title, r.Alert)
	}

	p.clean("/signin refusals", "HTTP 400")

	link := p.requestLink(addr)

	// A work mail system opens every link in a message before the person
	// does. Its visit, in a browser of its own, must leave the link working.
	scanner := open(t)
	scanner.openLink(addr, link)
	scanner.goTo("/app")

	if scanner.location() != "/signin" {
		failf(t, "magic link opened by a mail scanner: it signed the scanner in (at %s)", scanner.location())
	}

	p.useLink(addr, link)
	p.clean("sign in")

	if got := p.body(); !strings.Contains(got, "Signed in as "+addr) || !strings.Contains(got, "Free plan") {
		failf(t, "/app: the dashboard does not say \"Signed in as %s\" on the Free plan", addr)
	}

	if _, ok := p.cookies()[sessionCookie]; !ok {
		failf(t, "/app: no %s cookie after signing in", sessionCookie)
	}

	if p.is(`document.cookie.includes("` + sessionCookie + `")`) {
		failf(t, "/app: the session cookie is readable by scripts; it must be HttpOnly")
	}

	// Signed in, the sign-in page has nothing to offer.
	p.see("/signin signed in", p.goTo("/signin"), 200, "Dashboard")

	// Public pages now carry the signed-in header.
	p.goTo("/")

	if !p.has(`header form[action="/signout"] button`) || !p.has(`header a[href="/app"]`) || p.has(`header a[href="/signin"]`) {
		failf(t, "/ signed in: the header should offer \"Your alerts\" and \"Sign out\", not \"Sign in\"")
	}

	if p.has(`header a[href="/admin"]`) {
		failf(t, "/ signed in as %s: the header offers Admin to someone who is not one", addr)
	}

	p.see("header link Your alerts", p.clickThrough("header link Your alerts", `header a[href="/app"]`), 200, "Dashboard")
	p.clean("signed-in header")

	// The same link a second time, in a browser that has no session.
	other := open(t)

	st := other.goTo(link)
	other.shot("magic link opened a second time is refused")
	if st != 400 || other.h1() != "Sign in" || !strings.Contains(other.alert(), "expired or was already used") {
		failf(t, "magic link opened a second time: HTTP %d, heading %q, alert %q; want the sign-in page saying the link was already used", st, other.h1(), other.alert())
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

	other.goTo("/signin")
	other.fill("/signin", "#signin-email", again)
	other.clickThrough("/signin", `form[action="/signin"] button[type="submit"]`)
	other.see("check-your-inbox link Send another link", other.clickThrough("Send another link", `main a[href="/signin"]`), 200, "Sign in")

	for i := 2; i <= 4; i++ {
		other.goTo("/signin")
		other.fill("/signin", "#signin-email", again)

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

	// The owner's seat is neither given up nor taken away, so its cell in
	// the seat column is empty.
	if got := p.rows("#team"); len(got) != 1 || got[0] != addr+" owner —" {
		failf(t, "/app team: the members are %q, want only %q as owner", got, addr)
	}

	// --- alerts: add, listed, duplicate, limit, delete ---
	add := func(slug string, wantStatus int) {
		t.Helper()
		p.pick("/app alert form", "#alert-service", slug)
		p.pick("/app alert form", "#alert-severity", "major-outage")
		p.submit("/app alert form: Add alert ("+slug+")", `form[action="/app/alerts"] button[type="submit"]`, wantStatus)
	}

	if got := p.text("#alerts"); !strings.Contains(got, "No alerts yet") || !strings.Contains(got, "Your plan covers 3 services") {
		failf(t, "/app alerts: a new account should have no alerts and room for 3: %q", firstLine(got))
	}

	name := p.str(`document.querySelector('#alert-service option[value="` + s.slug + `"]').textContent`)

	add(s.slug, 200)

	if p.location() != "/app?msg=alert_added" || p.notice() != "Alert added." {
		failf(t, "/app Add alert: at %s with notice %q, want /app?msg=alert_added and \"Alert added.\"", p.location(), p.notice())
	}

	if got := p.rows("#alerts"); len(got) != 1 || got[0] != name+" status Major outage Remove" {
		failf(t, "/app Add alert: the alerts are %q, want one row %q", got, name+" status Major outage Remove")
	}

	// The first alert adds the email channel, as the page promises.
	if got := p.rows("#channels"); len(got) != 1 || got[0] != "email "+addr+" Remove" {
		failf(t, "/app Add alert: the channels are %q, want the visitor's own address", got)
	}

	p.clean("/app Add alert")

	add(s.slug, 400)

	if !strings.Contains(p.alert(), "You already have that alert") || len(p.rows("#alerts")) != 1 {
		failf(t, "/app Add alert, same again: alert %q with %d rows, want a refusal and one row", p.alert(), len(p.rows("#alerts")))
	}

	p.clean("/app duplicate alert", "HTTP 400")

	var more []string

	for _, slug := range s.slugs {
		if slug != s.slug && len(more) < 3 {
			more = append(more, slug)
		}
	}

	add(more[0], 200)
	add(more[1], 200)
	add(more[2], 403)

	if !strings.Contains(p.alert(), "The Free plan includes alerts for 3 services") || len(p.rows("#alerts")) != 3 {
		failf(t, "/app Add alert, fourth service: alert %q with %d rows, want the plan limit and three rows", p.alert(), len(p.rows("#alerts")))
	}

	p.clean("/app alert limit", "HTTP 403")

	p.goTo("/app")
	p.submit("/app alert row: Remove", `#alerts tbody tr:first-child form button[type="submit"]`, 200)

	if p.location() != "/app?msg=alert_deleted" || p.notice() != "Alert removed." || len(p.rows("#alerts")) != 2 {
		failf(t, "/app Remove alert: at %s, notice %q, %d rows; want /app?msg=alert_deleted, \"Alert removed.\", 2 rows", p.location(), p.notice(), len(p.rows("#alerts")))
	}

	for _, r := range p.rows("#alerts") {
		if strings.HasPrefix(r, name+" ") {
			failf(t, "/app Remove alert: the removed alert for %s is still listed", name)
		}
	}

	if p.has(`#alert-kind option[value="drift"]`) || !strings.Contains(p.text("#alerts"), "Drift alerts are part of Pro") {
		failf(t, "/app alert form: drift alerts should be offered only on Pro")
	}

	p.refused("/app drift alert on Free", "/app/alerts", url.Values{"service": {s.slug}, "kind": {"drift"}, "min_severity": {"degraded"}}, "does not include drift alerts")
	p.refused("/app alert for an unknown service", "/app/alerts", url.Values{"service": {"no-such-service"}}, "Pick a service")

	// --- channels: delete, add, duplicate ---
	p.goTo("/app")
	p.submit("/app channel row: Remove", `#channels tbody tr:first-child form button[type="submit"]`, 200)

	if p.location() != "/app?msg=channel_deleted" || p.notice() != "Channel removed." || len(p.rows("#channels")) != 0 {
		failf(t, "/app Remove channel: at %s, notice %q, rows %q", p.location(), p.notice(), p.rows("#channels"))
	}

	if got := p.str(`[...document.querySelectorAll("#channel-kind option")].map(o => o.value).join(",")`); got != "email,slack,discord,webhook" {
		failf(t, "/app channel form on Free: offers %q, want email,slack,discord,webhook", got)
	}

	if got := p.text("#channels"); !strings.Contains(got, "email alerts come as one digest a day") {
		failf(t, "/app channels on Free: %q; want it to say email alerts come once a day", firstLine(got))
	}

	p.submit("/app channel form: Add channel", `form[action="/app/channels"] button[type="submit"]`, 200)

	if p.location() != "/app?msg=channel_added" || p.notice() != "Channel added." {
		failf(t, "/app Add channel: at %s with notice %q", p.location(), p.notice())
	}

	if got := p.rows("#channels"); len(got) != 1 || got[0] != "email "+addr+" Remove" {
		failf(t, "/app Add channel: the channels are %q, want email to %s", got, addr)
	}

	p.submit("/app channel form: Add channel, same again", `form[action="/app/channels"] button[type="submit"]`, 400)

	if !strings.Contains(p.alert(), "You already have that channel") {
		failf(t, "/app Add channel, same again: alert %q", p.alert())
	}

	p.clean("/app channels", "HTTP 400")

	// Free may post to Slack, Discord and webhooks, never to a private address.
	p.refused("/app webhook channel on Free", "/app/channels", url.Values{"kind": {"webhook"}, "url": {"https://127.0.0.1/hook"}}, "not on the public internet")
	p.refused("/app discord channel on Free", "/app/channels", url.Values{"kind": {"discord"}, "url": {"https://127.0.0.1/api/webhooks/1/x"}}, "not on the public internet")

	// --- what Free does not have ---
	p.goTo("/app")

	for section, want := range map[string]string{
		"#probes":  "Checks of your own calls are part of Pro (5).",
		"#keys":    "API keys are part of Pro (10,000 calls a month).",
		"#sla":     "SLA reports are part of Team.",
		"#team":    "More seats are part of Team (10 seats).",
		"#billing": "Billing is not configured",
	} {
		if !strings.Contains(p.text(section), want) {
			failf(t, "/app %s on Free: does not say %q", section, want)
		}

		if section != "#billing" && p.has(section+" form:not([action$=\"/delete\"])") {
			failf(t, "/app %s on Free: shows a form the plan cannot use", section)
		}
	}

	p.refused("/app API key on Free", "/app/keys", url.Values{"name": {"ci"}}, "does not include API keys")
	p.refused("/app private probe on Free", "/app/probes", url.Values{"name": {"p"}, "kind": {"http"}, "base_url": {"https://127.0.0.1/"}}, "does not include private probes")
	p.refused("/app team invite on Free", "/app/team/invite", url.Values{"email": {email("invitee")}}, "The Free plan has a single seat. Contact us for more seats.")

	if got := p.text("#team"); strings.Contains(got, "1 seats") {
		p.run("show the team section", waitFor, script(`document.querySelector("#team").scrollIntoView()`))
		bug(t, "/app team section on the Free and Pro plans reads \"Your plan includes 1 seats.\"; one seat is singular")
	}

	if got := p.rows("#keys"); len(got) != 0 {
		failf(t, "/app: refused requests left API keys behind: %q", got)
	}

	p.page("the dashboard on the Free plan, with its plan gates")
	p.clean("/app Free plan")
}

// TestCheckoutWithBillingUnconfigured: the plan buttons, signed out and in.
func TestCheckoutWithBillingUnconfigured(t *testing.T) {
	discover(t)
	p := open(t)

	p.see("/pricing", p.goTo("/pricing"), 200, "Simple plans")

	got := p.str(`[...document.querySelectorAll("main a.mt-auto")].map(a => a.textContent.trim() + "=" + a.getAttribute("href")).join(" | ")`)
	if want := "Start free=/signin | Choose Pro=/app/billing/checkout?plan=pro | Choose Pro=/app/billing/checkout?plan=pro&period=year | Choose Team=/app/billing/checkout?plan=team"; got != want {
		failf(t, "/pricing: the plan buttons are %q, want %q", got, want)
	}

	// The page opens on the yearly price: its button shows, the monthly one
	// waits behind the switch, and the switch shows it.
	shown := `[...document.querySelectorAll("main [data-period]")].filter(e => e.offsetParent !== null).map(e => e.dataset.period + ":" + e.textContent.trim()).join(" | ")`
	if got := p.str(shown); got != "year:$79 /yr | year:Choose Pro" {
		failf(t, "/pricing opens on %q, want the yearly price and its button", got)
	}

	if !strings.Contains(p.text(".period-pick"), "Save 27%") || !strings.Contains(p.body(), "14-day free trial") {
		failf(t, "/pricing: the switch does not say what a year saves, or the card does not name the trial")
	}

	p.click("/pricing Monthly", `label[for="period-month"]`)

	if got := p.str(shown); got != "month:$9 /mo | month:Choose Pro" {
		failf(t, "/pricing after Monthly shows %q, want the monthly price and its button", got)
	}

	p.shot("/pricing monthly")

	// The Pro card lists what works on this instance, and no private checks.
	pro := p.str(`[...document.querySelectorAll("main span")].filter(s => s.textContent.trim() === "Pro").map(s => [...s.closest("div.rounded-3xl").querySelectorAll("li")].map(li => li.textContent.trim()).join(" | ")).join("")`)
	if !strings.Contains(pro, "Alerts for unlimited services (Free: 3)") || !strings.Contains(pro, "Drift alerts") || !strings.Contains(pro, "10,000 API calls a month") {
		failf(t, "/pricing: the Pro card reads %q", pro)
	}

	for _, old := range []string{"private probe", "coming soon", "your own calls"} {
		if strings.Contains(strings.ToLower(pro), old) {
			failf(t, "/pricing: the Pro card still offers %q: %q", old, pro)
		}
	}

	// Enterprise is sold by contact: its button leads to a page of the site, not to a checkout.
	ent := p.str(`[...document.querySelectorAll("main section > a")].map(a => a.getAttribute("href")).join(" ")`)
	if !strings.HasPrefix(ent, "/") || strings.Contains(ent, "checkout") {
		failf(t, "/pricing: the Enterprise button goes to %q, want a contact page of this site", ent)
	} else {
		p.see("/pricing Enterprise button", p.clickThrough("/pricing Enterprise button", `main section > a`), 200, "")
		p.goTo("/pricing")
	}

	// Signed out, a plan button asks you to sign in first.
	for _, href := range []string{"/app/billing/checkout?plan=pro&period=year", "/app/billing/checkout?plan=team"} {
		p.goTo("/pricing")
		p.see("/pricing "+href+", signed out", p.clickThrough("/pricing "+href, `main a[href="`+href+`"]`), 200, "Sign in")
	}

	p.goTo("/pricing")
	p.see("/pricing Start free", p.clickThrough("/pricing Start free", `main a.mt-auto[href="/signin"]`), 200, "Sign in")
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

	p.see("/ link See Pro plans", p.clickThrough("/ link See Pro plans", `#weekly a[href="/pricing"]`), 200, "Simple plans")

	// Signed in: no provider is configured, and the page says so.
	p.signIn(email("buyer"))

	for _, path := range []string{"/pricing"} {
		p.goTo(path)

		st := p.clickThrough(path+" Choose Pro, signed in", `a[href="/app/billing/checkout?plan=pro&period=year"]`)
		p.shot(path + " choose pro with billing unconfigured")
		if st != 400 || p.h1() != "Dashboard" || p.alert() != "Billing is not configured" {
			failf(t, "%s Choose Pro, signed in: HTTP %d, heading %q, alert %q; want the dashboard saying \"Billing is not configured\"", path, st, p.h1(), p.alert())
		}

		p.clean(path+" checkout", "HTTP 400")
	}

	for _, query := range []string{"plan=team&provider=stripe", "plan=pro&provider=razorpay", "plan=enterprise", ""} {
		if st := p.goTo("/app/billing/checkout?" + query); st != 400 || p.alert() == "" || p.h1() != "Dashboard" {
			failf(t, "/app/billing/checkout?%s: HTTP %d, alert %q; want a refusal on the dashboard", query, st, p.alert())
		}
	}

	p.clean("/app/billing/checkout", "HTTP 400")

	if got := p.text("#billing"); !strings.Contains(got, "You are on the Free plan") || strings.Contains(got, "Pay ") {
		failf(t, "/app billing: %q; want the Free plan and no pay button", firstLine(got))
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

	if !strings.Contains(p.body(), "Pro plan") {
		fatalf(t, "/app: the team was promoted but the dashboard does not say Pro")
	}

	// --- API keys ---
	keyed := func(path, key string) answer {
		return call(t, "GET", path, nil, map[string]string{"X-API-Key": key})
	}

	p.fill("/app key form", "#key-name", "CI pipeline")
	p.submit("/app key form: Create API key", `form[action="/app/keys"] button[type="submit"]`, 200)

	secret := p.text("main pre")
	if n := p.num(`document.querySelectorAll("main pre").length`); n != 1 || len(secret) < 24 {
		fatalf(t, "/app Create API key: %v secrets shown (%d characters), want exactly one", n, len(secret))
	}

	if p.notice() != "API key created." || !strings.Contains(p.body(), "Copy it now: it is not shown again") {
		failf(t, "/app Create API key: notice %q; want \"API key created.\" and the copy-it-now warning", p.notice())
	}

	keys := p.rows("#keys")
	if len(keys) != 1 || !strings.HasPrefix(keys[0], "CI pipeline ") || !strings.HasSuffix(keys[0], "never Revoke") {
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

	p.goTo("/app")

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

	p.goTo("/app")

	if got := p.text("#keys p"); !strings.Contains(got, "of 10000 calls this month") && !strings.Contains(got, "of 10,000 calls this month") {
		failf(t, "/app keys on Pro: %q, want the 10,000-call quota", got)
	} else if used := strings.Fields(strings.TrimPrefix(got, "Used "))[0]; used == "0" {
		failf(t, "/app keys: %d calls were just made with the key and the page still says \"Used 0\"", calls)
	}

	// "Last used" is written by the one-minute cron, so it is polled for.
	used := false

	for deadline := time.Now().Add(80 * time.Second); time.Now().Before(deadline) && !used; {
		p.goTo("/app")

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

	if p.location() != "/app?msg=key_revoked" || p.notice() != "API key revoked." {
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
	p.pick("/app alert form", "#alert-service", s.slug)
	p.pick("/app alert form", "#alert-kind", "drift")
	p.submit("/app alert form: Add drift alert", `form[action="/app/alerts"] button[type="submit"]`, 200)

	if got := p.rows("#alerts"); len(got) != 1 || !strings.Contains(got[0], " drift ") {
		failf(t, "/app Add drift alert on Pro: the alerts are %q", got)
	}

	// --- webhook and Slack channels: only the refusals. A channel that was
	// accepted would be called when an incident opens. ---
	if got := p.str(`[...document.querySelectorAll("#channel-kind option")].map(o => o.value).join(",")`); got != "email,slack,discord,webhook" {
		failf(t, "/app channel form on Pro: offers %q, want email,slack,discord,webhook", got)
	}

	p.pick("/app channel form", "#channel-kind", "webhook")
	p.fill("/app channel form", "#channel-url", "https://127.0.0.1/hook")
	p.submit("/app channel form: Add webhook to 127.0.0.1", `form[action="/app/channels"] button[type="submit"]`, 400)

	if p.alert() != "The URL was refused: address is not on the public internet." {
		failf(t, "/app webhook to https://127.0.0.1/hook: alert %q, want the private-address refusal", p.alert())
	}

	p.clean("/app webhook refusal", "HTTP 400")

	for target, want := range map[string]string{
		"https://10.0.0.5/hook":              "not on the public internet",
		"https://192.168.1.10/hook":          "not on the public internet",
		"https://169.254.169.254/latest":     "not on the public internet",
		"https://[::1]/hook":                 "not on the public internet",
		"https://0.0.0.0/hook":               "not on the public internet",
		"http://203.0.113.9/hook":            "must start with https://",
		"https://user:pass@203.0.113.9/hook": "must not contain a username or password",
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
	p.goTo("/app")

	for _, r := range p.rows("#channels") {
		if !strings.HasPrefix(r, "email ") {
			failf(t, "/app channels: a refused webhook was stored: %q", r)
		}
	}

	// --- private probes: only the refusals. A stored probe would call the
	// address it was given. ---
	if !strings.Contains(p.text("#probes"), "Your plan includes 5") || !p.has(`form[action="/app/probes"]`) {
		fatalf(t, "/app probes on Pro: want the form and a limit of 5")
	}

	// Key mode sits under the way that keeps the key with the customer, in a
	// closed <details>: open it the way a visitor would.
	p.click("/app key mode", "#key-mode > summary")

	kind := p.str(`document.querySelector("#probe-kind").value`)

	p.click("/app probe form, empty", `form[action="/app/probes"] button[type="submit"]`)

	if !p.is(`document.querySelector("#probe-name").validity.valueMissing`) || p.location() != "/app" {
		failf(t, "/app probe form, empty name: the browser did not hold the form back")
	}

	p.fill("/app probe form", "#probe-name", "Smoke probe")
	p.fill("/app probe form", "#probe-model", "smoke-model")
	p.fill("/app probe form", "#probe-url", "https://127.0.0.1/")
	p.fill("/app probe form", "#probe-key", "sk-smoke-not-a-key")
	p.submit("/app probe form: Add private probe to 127.0.0.1", `form[action="/app/probes"] button[type="submit"]`, 400)

	if p.alert() != "The URL was refused: address is not on the public internet." {
		failf(t, "/app private probe to https://127.0.0.1/: alert %q, want the private-address refusal", p.alert())
	}

	p.clean("/app probe refusal", "HTTP 400")

	private := "https://127.0.0.1/"

	for what, c := range map[string]struct {
		form url.Values
		want string
	}{
		"no name":            {url.Values{"kind": {kind}, "model": {"m"}, "base_url": {private}}, "Give the probe a name"},
		"a blank name":       {url.Values{"name": {"   "}, "kind": {kind}, "model": {"m"}, "base_url": {private}}, "Give the probe a name"},
		"an unknown kind":    {url.Values{"name": {"p"}, "kind": {"no-such-kind"}, "model": {"m"}, "base_url": {private}}, "Unknown probe kind"},
		"no model":           {url.Values{"name": {"p"}, "kind": {kind}, "base_url": {private}}, ""},
		"http kind, no URL":  {url.Values{"name": {"p"}, "kind": {"http"}}, ""},
		"a plain-http URL":   {url.Values{"name": {"p"}, "kind": {kind}, "model": {"m"}, "base_url": {"http://203.0.113.9/"}}, "must start with https://"},
		"a metadata address": {url.Values{"name": {"p"}, "kind": {kind}, "model": {"m"}, "base_url": {"https://169.254.169.254/"}}, "not on the public internet"},
		"a word as interval": {url.Values{"name": {"p"}, "kind": {kind}, "model": {"m"}, "base_url": {private}, "every_s": {"soon"}}, "The interval must be a number of seconds"},
	} {
		c.form.Set("csrf", p.csrf())

		r := p.post("/app/probes", c.form)
		if r.Status < 400 || r.Status > 499 || r.Alert == "" || !strings.Contains(r.Alert, c.want) {
			failf(t, "/app private probe with %s: HTTP %d, alert %q; want a refusal mentioning %q", what, r.Status, r.Alert, c.want)
		}
	}

	p.clean("/app probe refusals", "HTTP 4")
	p.goTo("/app")

	if got := p.rows("#probes"); len(got) != 0 {
		failf(t, "/app probes: a refused probe was stored: %q", got)
	}

	// --- a check you run: the key never reaches us. Adding one shows a
	// report token once and the setup; a report sent with it shows in the
	// row, and nothing on the page holds the token again. ---
	p.fill("/app check form", "#check-name", "Smoke check")
	p.fill("/app check form", "#check-model", "smoke-model")
	p.submit("/app check form: Add check", `form[action="/app/checks"] button[type="submit"]`, 200)

	if !strings.HasPrefix(p.notice(), "Check added.") {
		failf(t, "/app Add check: notice %q, want \"Check added.\"", p.notice())
	}

	token := p.text(".card-tint pre.code")
	if !strings.HasPrefix(token, "opensi_report_") {
		fatalf(t, "/app Add check: the token shown is %q", token)
	}

	if got := p.text("#probes"); !strings.Contains(got, "You run it") || !strings.Contains(got, "OPENSI_REPORT_TOKEN") || strings.Contains(got, token) {
		failf(t, "/app Add check: the row and its setup read %q", firstLine(got))
	}

	sent, err := eval[float64](p, `fetch("/api/v1/checks/results", {method: "POST", headers: {"Authorization": "Bearer " + `+q(token)+`, "Content-Type": "application/json"}, body: JSON.stringify({status: 200, latency_ms: 321, error: ""})}).then(r => r.status)`)
	if err != nil || sent != 202 {
		failf(t, "POST /api/v1/checks/results with the new token: HTTP %v (%v), want 202", sent, err)
	}

	p.goTo("/app")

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
	p.goTo("/app")

	if !strings.Contains(p.text("#team"), "Your plan includes 10 seats") || !p.has(`form[action="/app/team/invite"]`) {
		fatalf(t, "/app team on the Team plan: want 10 seats and the invite form: %q", firstLine(p.text("#team")))
	}

	if got := p.text("#sla"); strings.Contains(got, "part of Team") {
		failf(t, "/app SLA reports on the Team plan: still says %q", got)
	}

	p.click("/app invite form, empty", `form[action="/app/team/invite"] button[type="submit"]`)

	if !p.is(`document.querySelector("#invite-email").validity.valueMissing`) {
		failf(t, "/app invite form, empty: the browser did not hold the form back")
	}

	p.fill("/app invite form", "#invite-email", guest)
	p.submit("/app invite form: Invite", `form[action="/app/team/invite"] button[type="submit"]`, 200)

	if p.location() != "/app?msg=invited" || !strings.HasPrefix(p.notice(), "Added to the team.") {
		failf(t, "/app Invite: at %s with notice %q", p.location(), p.notice())
	}

	// The third cell of each row is the seat control: nothing for the owner,
	// "Remove" for a member the owner can take a seat back from.
	if got := p.rows("#team"); len(got) != 2 || got[0] != owner+" owner —" || got[1] != guest+" member Remove" {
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

	if got := g.rows("#team"); len(got) != 2 {
		failf(t, "/app as the invited member: the team is %q, want the owner's team of two", got)
	}

	if !strings.Contains(g.text("#team"), "Only the team owner can invite people") || g.has(`form[action="/app/team/invite"]`) {
		failf(t, "/app as the invited member: a member is offered the invite form")
	}

	g.refused("/app invite by a member", "/app/team/invite", url.Values{"email": {email("third")}}, "Only the team owner can invite people")
}

// TestFormsNeedTheirToken: every signed-in POST without the CSRF token of
// its own session is refused, and changes nothing.
func TestFormsNeedTheirToken(t *testing.T) {
	s := discover(t)
	p := open(t)

	p.signIn(email("csrf"))

	stranger := open(t)
	stranger.signIn(email("csrf-other"))
	foreign := stranger.csrf()

	forms := map[string]url.Values{
		"/app/alerts":            {"service": {s.slug}, "kind": {"status"}, "min_severity": {"degraded"}},
		"/app/alerts/1/delete":   {},
		"/app/channels":          {"kind": {"email"}},
		"/app/channels/1/delete": {},
		"/app/keys":              {"name": {"ci"}},
		"/app/keys/1/revoke":     {},
		"/app/probes":            {"name": {"p"}, "kind": {"http"}, "base_url": {"https://127.0.0.1/"}},
		"/app/probes/1/delete":   {},
		"/app/team/invite":       {"email": {email("csrf-invitee")}},
		"/signout":               {},
	}

	// The list above is every form on the dashboard.
	onPage := strings.Fields(p.str(`[...new Set([...document.querySelectorAll('form[method="post"]')].map(f => f.getAttribute("action").replace(/\/[0-9]+\//, "/1/")))].join(" ")`))
	for _, action := range onPage {
		if _, ok := forms[action]; !ok {
			failf(t, "/app: the form %s is not in this test's list", action)
		}
	}

	if n := p.num(`[...document.querySelectorAll('form[method="post"]')].filter(f => !f.querySelector('input[name="csrf"]')).length`); n != 0 {
		failf(t, "/app: %v forms carry no CSRF token", n)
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
			if r.Status != 403 || r.Title != "That form has expired" || !strings.Contains(r.Alert, "That form has expired") {
				failf(t, "POST %s with %s: HTTP %d, heading %q, alert %q; want the 403 \"That form has expired\" page", path, what, r.Status, r.Title, r.Alert)
			}
		}
	}

	p.clean("POSTs without a token", "HTTP 403")

	// Nothing happened: still signed in, nothing created.
	p.see("/app after the refused POSTs", p.goTo("/app"), 200, "Dashboard")

	if len(p.rows("#alerts"))+len(p.rows("#channels"))+len(p.rows("#keys"))+len(p.rows("#probes")) != 0 || len(p.rows("#team")) != 1 {
		failf(t, "/app after the refused POSTs: something was created: alerts %q channels %q team %q", p.rows("#alerts"), p.rows("#channels"), p.rows("#team"))
	}

	// The same through the page: the token is taken out of a form, the button is clicked.
	p.run("remove the token", waitFor, script(`document.querySelector('form[action="/app/alerts"] input[name="csrf"]').remove()`))

	if st := p.clickThrough("/app alert form without its token", `form[action="/app/alerts"] button[type="submit"]`); st != 403 || p.h1() != "That form has expired" {
		failf(t, "/app alert form without its token: HTTP %d, heading %q; want the refusal page", st, p.h1())
	}

	p.shot("form without its token is refused")
	if !strings.Contains(p.body(), "Go back to the dashboard and try again") {
		failf(t, "refusal page: does not say what to do next")
	}

	p.see("refusal page link Back to the dashboard", p.clickThrough("refusal page link Back to the dashboard", `main a[href="/app"]`), 200, "Dashboard")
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
	if out.location() != "/signin" {
		failf(t, "/admin signed out: at %s, want /signin", out.location())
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
	guest.clean("/admin as a non-admin", "HTTP 404")

	// The admin.
	p := open(t)
	p.signIn(adminEmail)

	// The header carries Admin and Sign out; the dashboard does not repeat them.
	if p.has(`main a[href="/admin"]`) || p.has(`main form[action="/signout"]`) {
		failf(t, "/app: the dashboard repeats the header's Admin or Sign out")
	}

	p.see("dashboard header link Admin", p.clickThrough("dashboard header link Admin", `header a[href="/admin"]`), 200, "Admin")
	p.goTo("/")
	p.see("header link Admin", p.clickThrough("header link Admin", `header a[href="/admin"]`), 200, "Admin")

	p.page("the admin page")
	body := p.body()

	for _, want := range []string{
		"on: monitors without a key are generated",              // simulation is on
		"No real calls today. Simulated probes are not counted", // and nothing real ran
		"No spend recorded in the last 7 days",
		"Dispatch heartbeat", "Running config", "social posting false",
	} {
		if !strings.Contains(body, want) {
			failf(t, "/admin: the page does not say %q", want)
		}
	}

	if strings.Contains(body, "Monitoring degraded") || !strings.Contains(body, "Healthy") {
		failf(t, "/admin: the dispatch heartbeat is not healthy")
	}

	p.clean("/admin")

	if r := p.post("/admin/reload", url.Values{}); r.Status != 403 || r.Title != "Not allowed" || !strings.Contains(r.Text, "This form has expired") {
		failf(t, "POST /admin/reload without the token: HTTP %d, heading %q; want the 403 page", r.Status, r.Title)
	}

	p.clean("/admin reload without a token", "HTTP 403")

	p.see("/admin Reload config", p.clickThrough("/admin Reload config", `form[action="/admin/reload"] button[type="submit"]`), 200, "Admin")

	p.shot("admin, config reloaded")
	if p.location() != "/admin?reloaded=ok" {
		failf(t, "/admin Reload config: landed on %s, want /admin?reloaded=ok", p.location())
	}

	if got := p.text(`main [role="status"]`); !strings.HasPrefix(got, "Config reloaded.") {
		failf(t, "/admin Reload config: the page says %q, want \"Config reloaded.\"", got)
	}

	if !strings.Contains(p.body(), "Last reload tried") {
		failf(t, "/admin Reload config: the running-config table has no \"Last reload tried\" row")
	}

	p.clean("/admin reload")
}

// TestSignOut: both buttons, and what the old cookie is worth afterwards.
func TestSignOut(t *testing.T) {
	discover(t)

	replay := func(cookie string) answer {
		return call(t, "GET", "/app", nil, map[string]string{"Cookie": sessionCookie + "=" + cookie})
	}

	for _, c := range []struct{ from, button string }{
		{"/", `header form[action="/signout"] button[type="submit"]`},
		{"/app", `header form[action="/signout"] button[type="submit"]`},
	} {
		where := c.from + " button Sign out"
		p := open(t)

		p.signIn(email("signout"))

		old := p.cookies()[sessionCookie]
		if a := replay(old); old == "" || a.Status != 200 {
			fatalf(t, "%s: the session cookie replayed outside the browser gives HTTP %d before signing out, want 200", where, a.Status)
		}

		p.goTo(c.from)
		p.see(where, p.clickThrough(where, c.button), 200, "Is ChatGPT, Claude or Cursor down?")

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
