package smoke

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// comingSoon is set by `bash smoke/run.sh --coming-soon`: the server runs
// without MODE=dev and without any mail, sign-in or payment setting, so every
// feature that needs one is "coming soon".
var comingSoon = os.Getenv("SMOKE_COMING_SOON") == "1"

// smokeSQL runs one statement on the smoke database run.sh created, and on
// nothing else.
func smokeSQL(t *testing.T, stmt string) string {
	t.Helper()

	name := os.Getenv("SMOKE_DB_NAME")
	if !regexp.MustCompile(`^opensi_smoke_[0-9]+$`).MatchString(name) {
		t.Skipf("SMOKE_DB_NAME is %q, not a smoke database: this check needs run.sh", name)
	}

	cmd := exec.Command("mysql", "--protocol=TCP", "-N", "-B",
		"-h", os.Getenv("SMOKE_DB_HOST"), "-P", os.Getenv("SMOKE_DB_PORT"), "-u", os.Getenv("SMOKE_DB_USER"), "-D", name, "-e", stmt)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v: %s", stmt, err, out)
	}

	return strings.TrimSpace(string(out))
}

// waitlistRows counts the rows of one address.
func waitlistRows(t *testing.T, addr, feature string) string {
	t.Helper()

	if !regexp.MustCompile(`^[a-z0-9@.\-]+$`).MatchString(addr) || !regexp.MustCompile(`^[a-z_]+$`).MatchString(feature) {
		t.Fatalf("refusing to build SQL from %q / %q", addr, feature)
	}

	return smokeSQL(t, fmt.Sprintf(`SELECT CONCAT(COUNT(*), ' ', COALESCE(MAX(source), '')) FROM waitlist WHERE email = '%s' AND feature = '%s'`, addr, feature))
}

// waitlistService reads which service the alerts row of an address is about,
// and the page it came from: "1 openai /status/{id}".
func waitlistService(t *testing.T, addr string) string {
	t.Helper()

	if !regexp.MustCompile(`^[a-z0-9@.\-]+$`).MatchString(addr) {
		t.Fatalf("refusing to build SQL from %q", addr)
	}

	return smokeSQL(t, fmt.Sprintf(`SELECT CONCAT(COUNT(*), ' ', COALESCE(MAX(service), ''), ' ', COALESCE(MAX(source), '')) FROM waitlist WHERE email = '%s' AND feature = 'alerts'`, addr))
}

// TestComingSoon: with nothing connected, every entry point is there, says
// "coming soon" or leads to a page that does, and takes an address.
func TestComingSoon(t *testing.T) {
	if !comingSoon {
		t.Skip("this server has its capabilities on; `bash smoke/run.sh --coming-soon` runs this test")
	}

	s := discover(t)
	p := open(t)

	// --- the header: the alerts waitlist and Pricing, and no Sign in -------------------
	// The button says "Alerts waitlist" and stays in the header at every width.
	// Nothing says "Get alerts", since alerts cannot be had yet.
	p.see("/", p.goTo("/"), 200, "")

	nav := p.str(`[...document.querySelectorAll("header a")].map(a => a.textContent.trim() + "=" + a.getAttribute("href")).join(" | ")`)
	if strings.Contains(nav, "Get alerts") {
		failf(t, "/ header: %q offers alerts that cannot be had yet", nav)
	}

	for width, tab := range map[string]*tab{"1280": p, "390": open(t, phone())} {
		tab.goTo("/")

		if !tab.is(`[...document.querySelectorAll("header a[data-alerts]")].some(a => a.checkVisibility() && a.textContent.trim() === "Alerts waitlist")`) {
			failf(t, "/ header at %s: no \"Alerts waitlist\" button shows", width)
		}
	}

	for _, want := range []string{"Alerts waitlist=/#hero-alerts", "Pricing=/pricing"} {
		if !strings.Contains(nav, want) {
			failf(t, "/ header: %q, want it to carry %q", nav, want)
		}
	}

	// A sign-in that cannot complete is not offered. Its page still answers.
	if strings.Contains(nav, "Sign in") || p.has(`header a[href="/signin"]`) {
		failf(t, "/ header: %q offers a sign-in that cannot complete", nav)
	}

	// The box about the weekly email is not on the page, and nothing leads to
	// it. The footer's Weekly email says it is coming soon and leads to its
	// own waitlist.
	if p.has("#weekly") || p.has(`a[href^="/alerts"]`) || p.has(`nav[aria-label^="Footer"] a[href="/#hero-alerts"]`) ||
		p.str(`(document.querySelector('nav[aria-label^="Footer"] a[href="/waitlist?feature=weekly_email"]') || {textContent: ""}).textContent.trim()`) != "Weekly email (coming soon)" {
		failf(t, "/: the #alerts box is shown, or a link still leads to it, or the footer's Weekly email is not marked coming soon with its own waitlist")
	}

	p.see("/signin", p.goTo("/signin"), 200, "Sign-in is coming soon")

	if !p.has(`main form[action="/waitlist"] input[name="feature"][value="signin"]`) || p.has(`form[action="/signin"]`) {
		failf(t, "/signin: want the waitlist form for signin and no sign-in form")
	}

	p.shot("coming soon: /signin at 1280")
	p.clean("/signin coming soon")

	// "Alerts waitlist" leads to the hero's form from any page, and the
	// form is on screen when the visitor lands.
	p.goTo("/tools")
	p.see("header Alerts waitlist", p.clickThrough("header Alerts waitlist", `header a[data-alerts][href="/#hero-alerts"]`), 200, "")
	p.until("header Alerts waitlist: the hero's form is on screen",
		`location.pathname === "/" && location.hash === "#hero-alerts" && (function(){ var r = document.querySelector('#waitlist-alerts input[name="email"]').getBoundingClientRect(); return r.top >= 0 && r.bottom <= innerHeight; })()`)

	// The feature's own page is still there for a link that names it.
	p.see("/waitlist?feature=alerts", p.goTo("/waitlist?feature=alerts"), 200, "Alerts are coming soon")
	p.shot("coming soon: alerts at 1280")

	// --- the hero: the alerts form, joined with HTMX ------------------------------------
	p.goTo("/")

	// The one filled button of the card takes the address; search and
	// report are outlines.
	paint := func(sel string) string {
		return p.str(`getComputedStyle(document.querySelector(` + q(sel) + `)).backgroundColor`)
	}

	const send, search = `#waitlist-alerts button[type="submit"]`, `form[role="search"] button[type="submit"]`

	// A dark panel has a fill of its own for its one main button.
	fill := p.str(`(function(){ var e = document.createElement("i"); e.style.color = "var(--btn)"; document.getElementById("hero-alerts").append(e); var c = getComputedStyle(e).color; e.remove(); return c; })()`)

	if got, quiet := paint(send), paint(search); got != fill || quiet == got {
		failf(t, "/: \"Email me when it is down\" is %s and \"Check status\" is %s; want the first filled in %s and the second an outline", got, quiet, fill)
	}

	if got := p.text(send); got != "Email me when it is down" {
		failf(t, "/ hero: the form's button reads %q", got)
	}

	if block := p.text("#hero-alerts"); !strings.Contains(block, "Hear when a service you use has trouble") || !strings.Contains(block, "Alerts are being built now; people on this list get them first.") {
		failf(t, "/ hero: the alerts row reads %q", firstLine(block))
	}

	// The first screen answers the headline: the status chips, the answer
	// and the search. The alerts form asks once the visitor has seen the
	// board: it comes after the most-watched providers.
	fold := p.num(`innerHeight`)
	for name, sel := range map[string]string{"the status chips": "ul.hero-chips", "the search box": "#provider-search", "Check status": search} {
		if got := p.bottom(sel); got < 0 || got > fold {
			failf(t, "/ at 1280: %s ends at %vpx, below the first screen (%vpx)", name, got, fold)
		}
	}

	if !p.is(alertsAfterBoard) || !p.has("#hero-alerts #waitlist-alerts form") {
		failf(t, "/: the alerts form does not come after the board of the most-watched providers")
	}

	weekly := email("hero")
	born := p.born()

	// What is under the form stays where it is when the answer arrives.
	const below = `document.querySelector("footer").getBoundingClientRect().top + scrollY`
	before := p.num(below)

	p.fill("/ hero alerts form", `#waitlist-alerts input[name="email"]`, weekly)
	p.shot("coming soon: hero alerts form at 1280")
	p.click("/ hero Email me when it is down", send)
	p.until("/ hero Email me when it is down: the thanks state replaces the form",
		`document.querySelector('#waitlist-alerts [role="status"]') && !document.querySelector('#waitlist-alerts form')`)

	thanks := p.text(`#waitlist-alerts [role="status"]`)
	if !strings.Contains(thanks, "You are on the list") || p.born() != born || p.location() != "/" {
		failf(t, "/ hero Email me when it is down: %q at %s; want the thanks in place, without a page load", thanks, p.location())
	}

	if after := p.num(below); after != before {
		failf(t, "/ hero Email me when it is down: what comes after the alerts row moved by %vpx when the answer arrived", after-before)
	}

	p.shot("thanks: hero after joining with HTMX")
	p.clean("/ hero alerts form")

	if got := waitlistRows(t, weekly, "alerts"); got != "1 /" {
		failf(t, "waitlist rows of %s for alerts: %q, want one from /", weekly, got)
	}

	// The same address again, from a fresh page: the same words, no second row.
	p.goTo("/")
	p.fill("/ hero alerts form again", `#waitlist-alerts input[name="email"]`, weekly)
	p.click("/ hero Email me when it is down again", send)
	p.until("/ hero Email me when it is down again: thanks", `document.querySelector('#waitlist-alerts [role="status"]')`)

	if again := p.text(`#waitlist-alerts [role="status"]`); again != thanks {
		failf(t, "/ hero repeat join: %q, want exactly the first answer %q", again, thanks)
	}

	if got := waitlistRows(t, weekly, "alerts"); got != "1 /" {
		failf(t, "waitlist rows of %s after a repeat: %q, want still one", weekly, got)
	}

	// A wrong address: the refusal appears in the form, which stays.
	p.goTo("/")
	p.run("/ hero: make the field take any text", waitFor, script(`document.querySelector('#waitlist-alerts input[name="email"]').type = "text"`))
	p.fill("/ hero alerts form, not an address", `#waitlist-alerts input[name="email"]`, "not-an-address")
	p.click("/ hero Email me when it is down, not an address", send)
	p.until("/ hero not an address: the refusal shows", `document.querySelector('#waitlist-alerts-answer [role="alert"]')`)

	if got := p.text(`#waitlist-alerts-answer [role="alert"]`); !strings.Contains(got, "does not look like an email address") || !p.has(`#waitlist-alerts form`) {
		failf(t, "/ hero not an address: %q; want the refusal and the form still there", got)
	}

	p.clean("/ hero alerts refusal")

	// --- alerts on the status, is-it-down and incident pages ----------------------------
	// A service's own pages carry the service to the waitlist page, which
	// then names it: the header's "Alerts waitlist" on both, and the step on the
	// "is it down" page. The status page's own button leads to its form.
	about := "Get an email the next time"

	p.see("/status/"+s.slug, p.goTo("/status/"+s.slug), 200, "")

	if got := p.str(`document.querySelector('main a.btn[href^="#waitlist-alerts-"]')?.getAttribute("href") || ""`); got != "#waitlist-alerts-"+s.slug || !p.has("#waitlist-alerts-"+s.slug) {
		failf(t, "/status/%s: the Alert me button leads to %q, want the page's own form", s.slug, got)
	}

	for name, c := range map[string][3]string{
		"/status/" + s.slug:       {`header a[data-alerts][href="/waitlist?feature=alerts&service=` + s.slug + `"]`, "Alerts waitlist", about},
		"/is-" + s.slug + "-down": {`main ol a[href="/waitlist?feature=alerts&service=` + s.slug + `"]`, "Join the waitlist", about},
	} {
		p.see(name, p.goTo(name), 200, "")

		if got := p.text(c[0]); !strings.Contains(got, c[1]) {
			failf(t, "%s: the alerts link reads %q, want %q", name, got, c[1])
			continue
		}

		if p.has(`main a[href="/signin"]`) || p.has(`main a[href^="/alerts"]`) {
			failf(t, "%s: still links to a sign-in or a newsletter form that cannot work", name)
		}

		p.see(name+" alerts link", p.clickThrough(name+" alerts link", c[0]), 200, c[2])

		if got := p.str(`document.querySelector('input[name="source"]').value`); got == "" || got == "/waitlist" {
			failf(t, "%s alerts link: the form's source is %q, want the page it came from as a route", name, got)
		}

		if c[2] == about {
			if got := p.strSafe(`document.querySelector('main input[name="service"]')?.value || ""`); got != s.slug || !strings.Contains(p.body(), "Alerts are coming soon.") {
				failf(t, "%s alerts link: the form's service is %q, want %q, on a page that says alerts are coming soon", name, got, s.slug)
			}
		}

		p.clean(name + " alerts")
	}

	// --- the alerts form of one service, joined with HTMX -------------------------------
	for _, path := range []string{"/is-" + s.slug + "-down", "/status/" + s.slug} {
		p.see(path, p.goTo(path), 200, "")

		wrap := "#waitlist-alerts-" + s.slug
		if n := p.num(`document.querySelectorAll(` + q(wrap) + `).length`); n != 1 {
			failf(t, "%s: %v elements with the id of the alerts form, want 1", path, n)
			continue
		}

		// What is under the form stays where it is when the answer arrives.
		below := `document.querySelector('.service-alerts').nextElementSibling.getBoundingClientRect().top + scrollY`
		before, born, addr := p.num(below), p.born(), email("about"+strings.Trim(strings.ReplaceAll(path, "/", "-"), "-"))

		p.fill(path+" alerts form", wrap+` input[name="email"]`, addr)
		p.shot("coming soon: alerts form on " + path)
		p.click(path+" Alert me", wrap+` button[type="submit"]`)
		p.until(path+" Alert me: the thanks state replaces the form",
			`document.querySelector('`+wrap+` [role="status"]') && !document.querySelector('`+wrap+` form')`)

		if thanks := p.text(wrap + ` [role="status"]`); !strings.Contains(thanks, "You are on the list for ") || !strings.Contains(thanks, " alerts. We will send one email when it is ready") || p.born() != born || p.location() != path {
			failf(t, "%s Alert me: %q at %s; want the thanks in place, naming the service, without a page load", path, thanks, p.location())
		}

		// The answer offers what works today: the badge and the feed.
		if !p.has(wrap+` a[href="/status/`+s.slug+`#badge"]`) || !p.has(wrap+` a[href="/rss/incidents.xml"]`) {
			failf(t, "%s Alert me: the answer does not offer the README badge and the incident feed", path)
		}

		if after := p.num(below); after != before {
			failf(t, "%s Alert me: what is under the form moved by %vpx when the answer arrived", path, after-before)
		}

		p.shot("thanks: alerts form on " + path)
		p.clean(path + " alerts form")

		if got := waitlistService(t, addr); !strings.HasPrefix(got, "1 "+s.slug+" /") {
			failf(t, "waitlist rows of %s for alerts: %q, want one about %s", addr, got, s.slug)
		}
	}

	// The badge link of the answer lands on the README block of the status
	// page. A tab of its own from here on: the form allows one visitor ten
	// joins an hour, and the walk above has used some of them.
	f := open(t)

	f.goTo("/status/" + s.slug)
	f.fill("/status alerts form, for the badge link", "#waitlist-alerts-"+s.slug+` input[name="email"]`, email("badge"))
	f.click("/status Alert me, for the badge link", "#waitlist-alerts-"+s.slug+` button[type="submit"]`)
	f.until("/status Alert me: the answer", `document.querySelector('#waitlist-alerts-`+s.slug+` [role="status"] a[href$="#badge"]')`)
	f.click("/status answer: the badge link", "#waitlist-alerts-"+s.slug+` a[href$="#badge"]`)
	f.until("/status answer: the badge block is on screen", `location.hash === "#badge" && (function(){ var r = document.getElementById("badge").getBoundingClientRect(); return r.top >= 0 && r.top < innerHeight; })()`)

	var aboutIncident string

	// --- the incident pages, the monthly report and the "not here" page ------------------
	// Each takes an address in place: alerts on the incident pages and the
	// 404 page, the weekly email's list on a report.
	for _, c := range []struct {
		path           string
		code           int
		wrap, feature  string
		source, button string
	}{
		{"/incidents", 200, "#waitlist-alerts", "alerts", "/incidents", "Tell me when alerts start"},
		{"/incidents/" + s.incident, 200, `.service-alerts [hx-preserve]`, "alerts", "/incidents/{id}", "Tell me when alerts start"},
		{"/reports/" + s.month, 200, "#waitlist-weekly_email", "weekly_email", "/reports/{id}", "Send me the weekly email"},
		{"/status/no-such-service", 404, "#waitlist-alerts", "alerts", "/status/{id}", "Tell me when alerts start"},
	} {
		p := f

		p.see(c.path, p.goTo(c.path), c.code, "")

		if n := p.num(`document.querySelectorAll(` + q(c.wrap) + `).length`); n != 1 {
			failf(t, "%s: %v waitlist forms at %s, want 1", c.path, n, c.wrap)
			continue
		}

		if got := p.text(c.wrap + ` button[type="submit"]`); !strings.Contains(got, c.button) {
			failf(t, "%s: the form's button reads %q, want %q", c.path, got, c.button)
		}

		// An alerts form says plainly that it is a waitlist.
		if c.feature == "alerts" && !strings.Contains(p.text(".service-alerts"), "Alerts aren\u2019t live yet.") {
			failf(t, "%s: the alerts bar reads %q, want it to say alerts aren\u2019t live yet", c.path, p.text(".service-alerts"))
		}

		if p.has(`main a[href="/signin"]`) || p.has(`a[href^="/alerts"]`) || p.has(`a[href="/waitlist?feature=alerts"]`) {
			failf(t, "%s: a link leads to a sign-in, to a box that is not there, or to the alerts waitlist without its service", c.path)
		}

		// A bar ends where it ended when the answer arrives, so nothing
		// under it moves. The report's form is the last thing on its page.
		const under = `(function(){ var b = document.querySelector('.service-alerts'); return b ? Math.round(b.getBoundingClientRect().bottom + scrollY) : -1; })()`

		before, born, addr := p.num(under), p.born(), email("foot"+strings.ReplaceAll(c.feature, "_", ""))

		if strings.HasPrefix(c.path, "/incidents/") {
			aboutIncident = addr
		}

		p.fill(c.path+" form", c.wrap+` input[name="email"]`, addr)
		p.shot("coming soon: form on " + c.path)
		p.click(c.path+" "+c.button, c.wrap+` button[type="submit"]`)
		p.until(c.path+": the thanks state replaces the form", `document.querySelector(`+q(c.wrap+` [role="status"]`)+`) && !document.querySelector(`+q(c.wrap+` form`)+`)`)

		if thanks := p.text(c.wrap + ` [role="status"]`); !strings.Contains(thanks, "You are on the list") || p.born() != born {
			failf(t, "%s: %q; want the thanks in place, without a page load", c.path, thanks)
		}

		if after := p.num(under); after != before {
			failf(t, "%s: what is under the form moved by %vpx when the answer arrived", c.path, after-before)
		}

		p.shot("thanks: form on " + c.path)

		if c.code == 200 {
			p.clean(c.path + " form")
		}

		if got := waitlistRows(t, addr, c.feature); got != "1 "+c.source {
			failf(t, "waitlist rows of %s for %s: %q, want one from %s", addr, c.feature, got, c.source)
		}
	}

	if got := waitlistService(t, aboutIncident); !strings.HasPrefix(got, "1 ") || strings.HasPrefix(got, "1  ") {
		failf(t, "the alerts row from the incident's page names no service: %q", got)
	}

	// --- pricing: every plan button ------------------------------------------------------
	// While no paid plan can be bought, /pricing shows the Free plan and one
	// waitlist line for the paid ones, not cards without a price.
	p.see("/pricing", p.goTo("/pricing"), 200, "Pricing")

	const soon = "Coming soon — join the waitlist"

	got := p.str(`[...document.querySelectorAll("main .plan > a, main #paid-soon a")].map(a => a.textContent.trim() + "=" + a.getAttribute("href")).join(" | ")`)
	if want := soon + "=/waitlist?feature=signin | Join the waitlist=/waitlist?feature=plan_pro"; got != want {
		failf(t, "/pricing: the plan buttons are %q, want %q", got, want)
	}

	if p.has(`main .plan:not(#paid-soon) > a[href^="/waitlist?feature=plan_"]`) || p.has(`main a[href^="/app/billing/checkout"]`) {
		failf(t, "/pricing: a card for a paid plan is still offered although none can be bought")
	}

	// The answer sits in a closed <details>, so it is read from the document.
	if strings.Contains(p.strSafe(`[...document.querySelectorAll("main .plan")].map(c => c.textContent).join(" ")`), "Weekly email") || !strings.Contains(p.strSafe(`document.body.textContent`), "The weekly email is coming soon.") {
		failf(t, "/pricing: the Free card should leave out the weekly email, and the first question should say it is coming soon")
	}

	p.shot("coming soon: /pricing at 1280")

	for feature, c := range map[string][2]string{
		"signin":   {`main .plan > a[href="/waitlist?feature=signin"]`, "Sign-in is coming soon"},
		"plan_pro": {`main #paid-soon a[href="/waitlist?feature=plan_pro"]`, "The Pro plan is coming soon"},
	} {
		p.goTo("/pricing")
		p.see("/pricing button "+feature, p.clickThrough("/pricing button "+feature, c[0]), 200, c[1])
	}

	// The Team plan's own waitlist page is still there for a link that names it.
	p.see("/waitlist?feature=plan_team", p.goTo("/waitlist?feature=plan_team"), 200, "The Team plan is coming soon")

	p.goTo("/")

	// The plans are on /pricing alone.
	if p.has("#pricing") || p.has(`main a[href^="/waitlist?feature=plan_"]`) {
		failf(t, "/: the home page still carries the plans")
	}

	if p.has(`a[href^="/app/billing/checkout"]`) {
		failf(t, "/: a checkout link is offered although nothing can be bought")
	}

	// --- the data API key and private probes ---------------------------------------------
	p.see("/docs/api", p.goTo("/docs/api"), 200, "Data API")

	if !strings.Contains(p.body(), "API keys are coming soon.") || p.has(`main a[href^="/app"]`) {
		failf(t, "/docs/api: want \"API keys are coming soon.\" and no link to the dashboard")
	}

	p.see("/docs/api Join the waitlist", p.clickThrough("/docs/api Join the waitlist", `main a[href="/waitlist?feature=api"]`), 200, "API keys are coming soon")
	p.see("/waitlist?feature=private_probes", p.goTo("/waitlist?feature=private_probes"), 200, "Checking your own calls is coming soon")
	p.clean("api and private probes")

	// --- the plain form, without JavaScript ----------------------------------------------
	plainTab := open(t, noScript())
	signin := email("signin")

	plainTab.see("/signin without JavaScript", plainTab.goTo("/signin"), 200, "Sign-in is coming soon")
	plainTab.fill("/signin waitlist without JavaScript", `main input[name="email"]`, signin)

	if st := plainTab.clickThrough("/signin Join the waitlist without JavaScript", `main form[action="/waitlist"] button[type="submit"]`); st != 200 ||
		plainTab.location() != "/waitlist?joined=signin" || plainTab.h1() != "You are on the list" {
		failf(t, "/signin Join the waitlist without JavaScript: HTTP %d at %s with heading %q; want /waitlist?joined=signin", st, plainTab.location(), plainTab.h1())
	}

	first := plainTab.body()
	plainTab.shot("thanks: after joining without JavaScript")

	if got := waitlistRows(t, signin, "signin"); got != "1 /signin" {
		failf(t, "waitlist rows of %s for signin: %q, want one from /signin", signin, got)
	}

	// Again: the same page, word for word, and still one row.
	plainTab.goTo("/signin")
	plainTab.fill("/signin waitlist again", `main input[name="email"]`, signin)
	plainTab.clickThrough("/signin Join the waitlist again", `main form[action="/waitlist"] button[type="submit"]`)

	if plainTab.location() != "/waitlist?joined=signin" || plainTab.body() != first {
		failf(t, "/signin repeat join without JavaScript: the answer differs from the first one")
	}

	if got := waitlistRows(t, signin, "signin"); got != "1 /signin" {
		failf(t, "waitlist rows of %s after a repeat: %q, want still one", signin, got)
	}

	// --- the forms that used to mail: nothing is mailed, nothing is a dead end -------------
	r := p.post("/signin", url.Values{"email": {email("post")}})
	if r.Status != 200 || r.Title != "Sign-in is coming soon" {
		failf(t, "POST /signin: HTTP %d %q, want the coming-soon page", r.Status, r.Title)
	}

	news := email("news")

	r = p.post("/newsletter", url.Values{"email": {news}})
	if r.Status != 200 || r.Title != "The weekly email is coming soon" {
		failf(t, "POST /newsletter: HTTP %d %q, want the coming-soon page", r.Status, r.Title)
	}

	if got := waitlistRows(t, news, "weekly_email"); !strings.HasPrefix(got, "1") {
		failf(t, "POST /newsletter: %q waitlist rows for %s, want one", got, news)
	}

	// The dashboard asks for a sign-in, which is the coming-soon page.
	p.see("/app signed out", p.goTo("/app"), 200, "Sign-in is coming soon")

	// A cross-site form is refused and stores nothing.
	crossed := email("crossed")

	if a := call(t, "POST", "/waitlist", url.Values{"email": {crossed}, "feature": {"signin"}}, map[string]string{"Origin": "https://evil.example"}); a.Status != 403 {
		failf(t, "cross-site POST /waitlist: HTTP %d, want 403", a.Status)
	}

	if got := waitlistRows(t, crossed, "signin"); !strings.HasPrefix(got, "0") {
		failf(t, "cross-site POST /waitlist stored %q rows", got)
	}

	if a := call(t, "POST", "/waitlist", url.Values{"email": {crossed}, "feature": {"everything"}}, map[string]string{"Origin": baseURL}); a.Status != 400 {
		failf(t, "POST /waitlist for an unknown feature: HTTP %d, want 400", a.Status)
	}

	// No account, no subscriber, and no row holds a visitor address.
	if got := smokeSQL(t, `SELECT CONCAT((SELECT COUNT(*) FROM users), ' ', (SELECT COUNT(*) FROM newsletter_subscribers), ' ', (SELECT COUNT(*) FROM waitlist WHERE notified_at IS NOT NULL OR claimed_at IS NOT NULL))`); got != "0 0 0" {
		failf(t, "users, subscribers, notified waitlist rows = %q, want 0 0 0", got)
	}

	if got := smokeSQL(t, `SELECT GROUP_CONCAT(COLUMN_NAME ORDER BY ORDINAL_POSITION) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'waitlist'`); got != "id,email,feature,source,service,asks,created_at,claimed_at,notified_at" {
		failf(t, "waitlist columns = %q", got)
	}

	// Nothing was mailed, not even to the log.
	if log, err := os.ReadFile(logPath); err != nil {
		failf(t, "read the server log: %v", err)
	} else if strings.Contains(string(log), "email not sent") || strings.Contains(string(log), weekly) || strings.Contains(string(log), signin) {
		failf(t, "the server log shows a mail or a waitlist address")
	}

	// --- a link in a weekly email already sent ----------------------------------------------
	old := email("old-link")
	token := strings.TrimSuffix(old, "@example.test")

	smokeSQL(t, `INSERT INTO newsletter_subscribers (email, token_hash, created_at, confirmed_at) VALUES ('`+old+`', SHA2('`+token+`', 256), UTC_TIMESTAMP(), UTC_TIMESTAMP())`)

	p.see("unsubscribe link", p.goTo("/newsletter/unsubscribe?token="+token), 200, "Unsubscribe from the weekly email")

	if st := p.clickThrough("Unsubscribe", `main form button[type="submit"]`); st != 200 || p.h1() != "You are unsubscribed" {
		failf(t, "Unsubscribe while coming soon: HTTP %d %q", st, p.h1())
	}

	if got := smokeSQL(t, `SELECT unsubscribed_at IS NOT NULL FROM newsletter_subscribers WHERE email = '`+old+`'`); got != "1" {
		failf(t, "Unsubscribe while coming soon: unsubscribed = %q", got)
	}

	p.see("a bad unsubscribe link", p.goTo("/newsletter/unsubscribe?token=nope"), 404, "Link not recognised")
	p.clean("weekly email links while coming soon", "HTTP 404")

	// --- 390 px -----------------------------------------------------------------------------
	m := open(t, phone())

	for _, path := range []string{"/signin", "/pricing", "/", "/waitlist?feature=plan_pro", "/waitlist?joined=signin", "/docs/api"} {
		m.see(path+" at 390px", m.goTo(path), 200, "")

		if over := m.overflow(); over > 0 {
			failf(t, "%s at 390px: the page scrolls sideways by %vpx", path, over)
		}

		m.page("coming soon at 390: " + path)
		m.clean(path + " at 390px")
	}

	// The wording rule holds on the coming-soon site too, at both widths: the
	// public pages and the waitlist page of every feature.
	names := providerNames(t)
	soonPages := []string{
		"/", "/signin", "/pricing", "/docs/api", "/about", "/tools", "/status/" + s.slug, "/waitlist?joined=signin",
		"/waitlist?feature=signin", "/waitlist?feature=alerts", "/waitlist?feature=weekly_email", "/waitlist?feature=plan_pro",
		"/waitlist?feature=plan_team", "/waitlist?feature=api", "/waitlist?feature=private_probes",
	}

	wordingSweep(t, p, "1280, coming soon", soonPages, names)
	wordingSweep(t, m, "390, coming soon", soonPages, names)

	// A phone's first screen holds the status chips, the answer and the
	// search, and the board starts within the second, under the wall of
	// lights. The alerts form follows the board.
	m.see("/ at 390px", m.goTo("/"), 200, "")

	phoneFold := m.num(`innerHeight`)
	for name, sel := range map[string]string{
		"the status chips": "ul.hero-chips", "the live answer": "#live .verdict b", "the search box": "#provider-search",
		"Check status": `form[role="search"] button[type="submit"]`,
	} {
		got := m.bottom(sel)
		if got < 0 || got > phoneFold {
			failf(t, "/ at 390: %s ends at %vpx, below the first screen (%vpx)", name, got, phoneFold)
		}

		t.Logf("/ at 390, coming soon: %s ends at %vpx of %vpx", name, got, phoneFold)
	}

	if got := m.top("#board h2"); got < 0 || got > 1250 {
		failf(t, "/ at 390: \"Problems now\" starts at %vpx, want within 1250px", got)
	}

	// The answer is as high as the form it replaces, on a phone too: what
	// comes after the alerts row holds still.
	const phoneBelow = `document.querySelector("footer").getBoundingClientRect().top + scrollY`
	phoneBefore, heroPhone := m.num(phoneBelow), email("herophone")

	m.fill("/ hero alerts form at 390px", `#waitlist-alerts input[name="email"]`, heroPhone)
	m.click("/ hero Email me when it is down at 390px", `#waitlist-alerts button[type="submit"]`)
	m.until("/ hero at 390px: thanks", `document.querySelector('#waitlist-alerts [role="status"]') && !document.querySelector('#waitlist-alerts form')`)

	if after := m.num(phoneBelow); after != phoneBefore {
		failf(t, "/ hero at 390px: what comes after the alerts row moved by %vpx when the answer arrived", after-phoneBefore)
	}

	m.shot("thanks at 390: hero after joining")

	mobile := email("mobile")

	m.goTo("/waitlist?feature=plan_team")
	m.fill("/waitlist at 390px", `main input[name="email"]`, mobile)
	m.click("/waitlist at 390px: Join the waitlist", `main form[action="/waitlist"] button[type="submit"]`)
	m.until("/waitlist at 390px: thanks", `document.querySelector('main [role="status"]') && !document.querySelector('main form')`)
	m.shot("thanks at 390: after joining the Team waitlist")

	if got := waitlistRows(t, mobile, "plan_team"); !strings.HasPrefix(got, "1") {
		failf(t, "waitlist rows of %s for plan_team: %q, want one", mobile, got)
	}
}

// TestLiveEntryPointsAndOperatorViews: on the default smoke server every
// capability is on (MODE=dev), so the entry points are what they were before
// "coming soon" existed; and an operator sees the capability set, the
// waitlist and the weekly email.
func TestLiveEntryPointsAndOperatorViews(t *testing.T) {
	if comingSoon {
		t.Skip("this server has no capability; the default run covers the live states")
	}

	s := discover(t)
	p := open(t)

	p.see("/", p.goTo("/"), 200, "")

	nav := p.str(`[...document.querySelectorAll("header a")].map(a => a.textContent.trim() + "=" + a.getAttribute("href")).join(" | ")`)
	for _, want := range []string{"Sign in=/signin", "Get alerts=/alerts", "Pricing=/pricing"} {
		if !strings.Contains(nav, want) {
			failf(t, "/ header: %q, want it to carry %q", nav, want)
		}
	}

	if !p.has(`#weekly form[action="/newsletter"]`) || p.has(`form[action="/waitlist"]`) || p.has(`a[href^="/waitlist"]`) ||
		strings.Contains(p.body(), "coming soon") {
		failf(t, "/: want the newsletter form and no waitlist, no \"coming soon\"")
	}

	for path, sel := range map[string]string{
		"/status/" + s.slug:       `main a.btn[href^="/signin?next=%2Fapp%2Falerts%3Fservice%3D"]`,
		"/is-" + s.slug + "-down": `main ol a[href^="/signin?next=%2Fapp%2Falerts%3Fservice%3D"]`,
		"/incidents":              `main a[href="/alerts"]`,
		"/docs/api":               `main a[href="/app/keys"]`,
		"/signin":                 `main form[action="/signin"]`,
	} {
		p.see(path, p.goTo(path), 200, "")

		if !p.has(sel) || p.has(`a[href^="/waitlist"]`) || p.has(`form[action="/waitlist"]`) || strings.Contains(p.body(), "coming soon") {
			failf(t, "%s: want %s and no waitlist, no \"coming soon\"", path, sel)
		}
	}

	p.see("/pricing", p.goTo("/pricing"), 200, "Pricing")

	if strings.Contains(p.body(), "coming soon") || !strings.Contains(p.strSafe(`[...document.querySelectorAll("main .plan")].map(c => c.textContent).join(" ")`), "Weekly email") {
		failf(t, "/pricing: says \"coming soon\" with every capability on")
	}

	// A feature that is live has no waitlist: its page sends the visitor on,
	// and a join stores nothing.
	for feature, heading := range map[string]string{"signin": "Sign in", "plan_pro": "Pricing", "api": "Data API"} {
		p.see("/waitlist?feature="+feature, p.goTo("/waitlist?feature="+feature), 200, heading)
	}

	stray := email("stray")

	if a := call(t, "POST", "/waitlist", url.Values{"email": {stray}, "feature": {"signin"}}, map[string]string{"Origin": baseURL}); (a.Status != 302 && a.Status != 303) || a.Location != "/signin" {
		failf(t, "POST /waitlist for a live feature: HTTP %d to %q, want a redirect to /signin", a.Status, a.Location)
	}

	if got := waitlistRows(t, stray, "signin"); !strings.HasPrefix(got, "0") {
		failf(t, "POST /waitlist for a live feature stored %q rows", got)
	}

	p.clean("live entry points")

	// --- the operators' pages -----------------------------------------------------------
	if adminEmail == "" {
		t.Skip("SMOKE_ADMIN_EMAIL is not set; run.sh sets it to the server's ADMIN_EMAILS")
	}

	// A waitlist as it would be the day before a launch. No page can make it
	// here, because every feature is live on this server.
	tag := unique("wl")

	var values []string

	for i := 0; i < 60; i++ {
		feature := "plan_pro"
		if i%3 == 0 {
			feature = "signin"
		}

		values = append(values, fmt.Sprintf(`('%s-%02d@example.test', '%s', '/pricing', UTC_TIMESTAMP(3))`, tag, i, feature))
	}

	smokeSQL(t, `INSERT INTO waitlist (email, feature, source, created_at) VALUES `+strings.Join(values, ", "))

	a := open(t)
	a.signIn(adminEmail)

	a.see("/admin/config", a.goTo("/admin/config"), 200, "Config")

	caps := a.text("#capabilities")
	for _, want := range []string{"mail: on", "sign-in: on", "payments: off", "dev mode: on"} {
		if !strings.Contains(caps, want) {
			failf(t, "/admin capabilities: %q, want it to carry %q", caps, want)
		}
	}

	if !a.has(`.side a[href="/admin/waitlist"]`) || !a.has(`.side a[href="/admin/audit"]`) || !a.has(`.side a[href="/admin/digest"]`) {
		failf(t, "/admin/config: want the sidebar's links to the waitlist, the audit log and the weekly email")
	}

	if got := a.text("#waitlist"); !strings.Contains(got, "Pro plan") || !strings.Contains(got, "Sign-in") {
		failf(t, "/admin/config waitlist counts: %q", firstLine(got))
	}

	a.run("/admin/config: scroll to the capabilities", waitFor, script(`document.querySelector("#launch").scrollIntoView()`))
	a.shot("admin: capabilities and waitlist counts")

	a.see("/admin Audit log link", a.clickThrough("/admin Audit log link", `.side a[href="/admin/audit"]`), 200, "Audit log")
	a.goTo("/admin/config")
	a.see("/admin/config Pro plan link", a.clickThrough("/admin/config Pro plan link", `#waitlist a[href="/admin/waitlist?feature=plan_pro"]`), 200, "Waitlist")
	a.see("/admin Waitlist link", a.clickThrough("/admin Waitlist link", `.side a[href="/admin/waitlist"]`), 200, "Waitlist")

	// One row per list not open yet: Pro (payments are off here), never
	// Sign-in, which is live. The ?feature= link opened Pro's row.
	if got := a.text("#lists"); !strings.Contains(got, "Pro plan") || strings.Contains(got, "Sign-in") {
		failf(t, "/admin/waitlist lists: %q", firstLine(got))
	}

	a.goTo("/admin/waitlist")

	if a.has("#wl-plan_pro[open]") || a.has("#rows") {
		failf(t, "/admin/waitlist: a list is open with no ?feature=, or the old address table is back")
	}

	a.click("/admin/waitlist Pro plan row", "#wl-plan_pro > summary")

	n := a.num(`document.querySelectorAll("#wl-plan_pro tbody tr").length`)
	if !a.has("#wl-plan_pro[open]") || n < 40 || n > 50 {
		failf(t, "/admin/waitlist Pro plan row: open %v, %v addresses, want the 40 just added at least", a.has("#wl-plan_pro[open]"), n)
	}

	if got := a.text("#wl-plan_pro tbody tr td:nth-child(1)"); !strings.HasPrefix(got, tag+"-59@") {
		failf(t, "/admin/waitlist: the first row is %q, want the newest address in full", got)
	}

	if !a.has(`#wl-plan_pro a[href="/admin/waitlist/export?feature=plan_pro"]`) {
		failf(t, "/admin/waitlist Pro plan row: no export")
	}

	a.shot("admin: waitlist")

	if a.goTo("/admin/waitlist?feature=plan_pro"); !a.has("#wl-plan_pro[open]") {
		failf(t, "/admin/waitlist?feature=plan_pro: the Pro row is not open")
	}

	// The export is a download, so it is fetched as the page's own script
	// would, with the session's cookie.
	got, err := eval[string](a, `fetch("/admin/waitlist/export?feature=plan_pro", {credentials: "same-origin"}).then(async r => r.status + "|" + r.headers.get("Content-Type") + "|" + await r.text())`)
	if err != nil || !strings.HasPrefix(got, "200|text/csv; charset=utf-8|email,joined_utc,") || !strings.Contains(got, tag+"-59@example.test") {
		failf(t, "/admin/waitlist/export: %q, %v", firstLine(got), err)
	}

	a.see("/admin/waitlist?feature=nope", a.goTo("/admin/waitlist?feature=nope"), 400, "Waitlist")
	a.clean("/admin/waitlist", "HTTP 400")

	a.see("/admin/digest", a.goTo("/admin/digest"), 200, "Weekly email")

	if !strings.Contains(a.text("#digest-subject"), "OpenSI Health weekly") || !strings.Contains(a.text("#digest-body"), "Live status: "+baseURL+"/") {
		failf(t, "/admin/digest: subject %q; want the mail as it would be sent", a.text("#digest-subject"))
	}

	if !strings.Contains(a.text("#digest-state"), "MODE=dev") || a.has("main form") || a.has("main button") {
		failf(t, "/admin/digest: want the note that nothing is sent in dev mode, and no send button")
	}

	a.page("admin: weekly email preview")
	a.clean("/admin/digest")

	// Rows of a live feature are not mailed in dev mode: nothing was claimed.
	if got := smokeSQL(t, fmt.Sprintf(`SELECT COUNT(*) FROM waitlist WHERE email LIKE '%s-%%' AND (notified_at IS NOT NULL OR claimed_at IS NOT NULL)`, tag)); got != "0" {
		failf(t, "%s waitlist rows were claimed or notified in dev mode", got)
	}

	// Someone who is signed in but is no operator gets the 404 page.
	u := open(t)
	u.signIn(email("visitor"))

	for _, path := range []string{"/admin/waitlist", "/admin/digest"} {
		if st := u.goTo(path); st != 404 || strings.Contains(u.body(), tag) {
			failf(t, "%s as a non-admin: HTTP %d, want the 404 page", path, st)
		}
	}

	u.clean("/admin pages as a non-admin", "HTTP 404")
}
