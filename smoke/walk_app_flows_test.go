package smoke

// What each kind of signed-in person can do. See walk_app_test.go.

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// walkALong is an address as long as a real one can get without being silly.
func walkALong(who string) string {
	return unique("walk-"+who) + ".firstname.middlename.lastname@engineering.platform-reliability.example.test"
}

var walkAName = "ProductionChatCompletionsEuropeWest1PrimaryFallbackPipeline" + strings.Repeat("X", 40)

const walkAKeyName = "github-actions/nightly-evaluation-pipeline_for_the_europe_region-2026"

// walkAFree is a new account on Free: every page empty, then filled.
func walkAFree(t *testing.T, v walkAView) {
	s := discover(t)
	p := walkAOpen(t, v)
	addr := walkALong("free")

	p.signIn(addr)
	p.ws = "Free plan"
	p.look("free overview empty")

	// The links that name a service tick it in the Add alert panel.
	for _, path := range []string{"/app/alerts?service=" + s.slug, "/alerts?service=" + s.slug} {
		p.visit("free alerts for one service "+path[:strings.Index(path, "?")], path)

		if !p.has(`#add-alert input[value="` + s.slug + `"]:checked`) {
			failf(t, "%s: %s does not tick %s in the Add alert panel", v, path, s.slug)
		}
	}

	for _, pg := range [][2]string{
		{"free alerts empty", "/app/alerts"},
		{"free channels empty", "/app/channels"},
		{"free checks locked", "/app/checks"},
		{"free keys locked", "/app/keys"},
		{"free billing", "/app/billing"},
		{"free settings profile", "/app/settings"},
		{"free settings team address", "/app/settings?tab=team"},
		{"free settings activity", "/app/settings?tab=activity"},
		{"free signed in home", "/"},
		{"free signed in pricing", "/pricing"},
		{"free signed in status page", "/status/" + s.slug},
		{"free alias alerts", "/alerts"},
		{"free alias account", "/account"},
	} {
		p.visit(pg[0], pg[1])
	}

	// Nothing is "coming soon" in MODE=dev, so the waitlist page sends a
	// signed-in person on to the feature.
	p.visit("free signed in waitlist address", "/waitlist?feature=plan_pro")

	p.visit("free admin is not here", "/admin", "HTTP 404")

	// The waitlist, from the locked pages.
	// In MODE=dev every feature is on and there is nothing to join.
	join := func(state, sel string) {
		t.Helper()

		if !p.has(sel) {
			walkANotCovered(t, v, state+": no such button (every feature is on in MODE=dev)")

			return
		}

		p.press(state, sel)
	}

	p.goTo("/app/checks")
	join("free checks join waitlist", `#probes form[action="/app/waitlist"] button`)
	p.goTo("/app/keys")
	join("free keys join waitlist", `#keys form[action="/app/waitlist"] button`)
	p.visit("free billing again", "/app/billing")
	join("free billing join waitlist", `#plans-soon form button`)

	p.visit("free checkout refused", "/app/billing/checkout?plan=pro&period=year", "HTTP 400")

	// Add alerts.
	p.goTo("/app/alerts")
	p.reveal("free add alert panel", `main .blank a[href$="#add-alert"]`, "#add-alert .drawer")

	for _, slug := range []string{s.slug, s.other} {
		p.click("pick "+slug, `#add-alert label.popt:has(input[value="`+slug+`"])`)
	}

	p.press("free alerts added", `#alert-form button[type="submit"]`)
	p.noticed("free alerts added", "Alerts added.")
	p.visit("free overview filled", "/app")
	p.visit("free alerts filled", "/app/alerts")
	p.visit("free add alert panel with room", "/app/alerts#add-alert")

	for _, slug := range s.slugs {
		if slug != s.slug && slug != s.other {
			p.click("pick "+slug, `#add-alert label.popt:has(input[value="`+slug+`"])`)

			break
		}
	}

	p.press("free alerts full", `#alert-form button[type="submit"]`)
	p.visit("free add alert panel at the limit", "/app/alerts#add-alert")

	// Search, filter and the bulk actions.
	p.goTo("/app/alerts")
	held := len(p.rows("#alerts"))

	if held < 3 {
		fatalf(t, "%s: the Free account holds %d alerts, want 3", v, held)
	}

	p.fill("search", "#alert-q", "no-such-service-anywhere")
	p.press("free alerts search no match", `form.filters button[type="submit"]`)

	if got := p.rows("#alerts"); len(got) != 0 {
		failf(t, "%s: a search that matches nothing lists %q", v, got)
	}

	p.says("free alerts search no match", "No alert matches")
	p.clickThrough("Clear", `.blank a[href="/app/alerts"]`)

	if got := len(p.rows("#alerts")); got != held {
		failf(t, "%s: after Clear there are %d alerts, want %d", v, got, held)
	}

	first := func() string {
		t.Helper()

		return p.str(`document.querySelector("#alerts tbody tr:first-child td.ck input").value`)
	}
	row := func(id string) string { return `#alerts tbody tr:has(input[value="` + id + `"])` }

	id := first()
	p.click("tick the first", row(id)+` td.ck input`)
	p.pick("severity", "#bulk-sev", "major-outage")
	p.look("free alerts one picked")
	p.press("free alerts severity changed", `#bulk-form button[value="severity"]`)
	p.noticed("free alerts severity changed", "“Alert me from” changed for 1 alert.")

	if got := p.str(`document.querySelector(` + q(row(id)+` td[data-l="Alert me from"]`) + `).textContent`); !strings.HasPrefix(got, "Major outage") {
		failf(t, "%s: after changing it the alert is from %q, want a major outage", v, got)
	}

	// gone checks that one alert left the list, and only that one.
	gone := func(state, id, notice string) {
		t.Helper()
		p.noticed(state, notice)

		held--

		if got := len(p.rows("#alerts")); got != held || p.has(row(id)) {
			failf(t, "%s %s: %d alerts are listed (the removed one among them: %v), want %d", v, state, got, p.has(row(id)), held)
		}
	}

	id = first()
	p.click("tick the first", row(id)+` td.ck input`)
	p.press("free alerts bulk remove, are you sure", `#bulk-form button[value="remove"]`)

	if !p.has("#confirm-remove") {
		fatalf(t, "%s: bulk Remove asked nothing", v)
	}

	p.clickThrough("bulk Cancel", `#confirm-remove .df a`)

	if got := len(p.rows("#alerts")); got != held {
		failf(t, "%s: after Cancel there are %d alerts, want %d", v, got, held)
	}

	p.click("tick the first", row(id)+` td.ck input`)
	p.clickThrough("bulk Remove", `#bulk-form button[value="remove"]`)
	p.press("free alerts bulk removed", `#confirm-remove button[type="submit"]`)
	gone("free alerts bulk removed", id, "1 alert removed.")

	id = first()
	p.ask("free remove alert", row(id)+` td.r button`)
	gone("free remove alert", id, "Alert removed.")

	// Channels: the long address.
	p.visit("free channels filled", "/app/channels")
	if n := walkAMailed(addr, walkATestSubject); n != 0 {
		failf(t, "%s: %d test alerts were mailed before Send test", v, n)
	}

	p.press("free channel test sent", `#channels tbody tr form[action$="/test"] button`)
	p.noticed("free channel test sent", "Sent. Look in your channel.")

	for deadline := time.Now().Add(waitFor); walkAMailed(addr, walkATestSubject) != 1; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			failf(t, "%s: Send test mailed %d test alerts to the channel, want 1", v, walkAMailed(addr, walkATestSubject))

			break
		}
	}
	p.click("open signing", `#signing summary`)
	p.look("free channels signing help")
	channels := len(p.rows("#channels"))
	p.ask("free remove channel", `#channels tbody tr form[action$="/delete"] button`)
	p.noticed("free remove channel", "Channel removed.")

	if got := len(p.rows("#channels")); channels == 0 || got != channels-1 {
		failf(t, "%s: after removing one of %d channels there are %d", v, channels, got)
	}
	p.reveal("free add channel panel", `main .blank a[href="#add-channel"]`, "#add-channel .drawer")
	p.clear("free add channel panel", "#add-channel .ropt small")
	p.press("free channel added", `#add-channel button[type="submit"]`)
	p.noticed("free channel added", "Channel added.")
	p.goTo("/app/channels#add-channel")
	p.press("free channel already there", `#add-channel button[type="submit"]`, "HTTP 400")
	p.goTo("/app/channels#add-channel")
	p.click("kind webhook", `#add-channel label.ropt:has(input[value="webhook"])`)
	p.fill("url", "#channel-url", "https://127.0.0.1/services/"+strings.Repeat("T0123456789", 12))
	p.press("free webhook refused", `#add-channel button[type="submit"]`, "HTTP 400")
	p.visit("free activity after tasks", "/app/settings?tab=activity")

	// A form that has lost its token.
	p.goTo("/app/channels#add-channel")
	p.run("remove the token", waitFor, script(`document.querySelector('#add-channel input[name="csrf"]').remove()`))
	p.press("free form expired", `#add-channel button[type="submit"]`, "HTTP 403")

	// Sign out, by the sidebar and then by Settings: the session is over, not
	// only forgotten by this browser.
	signOut := func(state, sel string) {
		t.Helper()

		cookie := sessionCookie + "=" + p.cookies()[sessionCookie]
		asked := func() answer { return call(t, "GET", "/app", nil, map[string]string{"Cookie": cookie}) }

		if a := asked(); a.Status != 200 {
			fatalf(t, "%s %s: /app with the session answered %d before signing out", v, state, a.Status)
		}

		p.press(state, sel)

		if a := asked(); !strings.HasPrefix(a.Location, "/signin") {
			failf(t, "%s %s: the old session still gets HTTP %d from /app", v, state, a.Status)
		}

		p.goTo("/app")

		if p.at() != "/signin" {
			failf(t, "%s %s: /app shows %s to the signed-out browser", v, state, p.at())
		}
	}

	p.goTo("/app")
	p.sidebar()
	signOut("free signed out by the sidebar", `.side form[action="/signout"] button`)
	p.signIn(addr)
	p.goTo("/app/settings")
	signOut("free signed out by settings", `main form[action="/signout"] button`)
}

// walkAPro has everything Pro adds, with many alerts and long names.
func walkAPro(t *testing.T, v walkAView) {
	discover(t)
	p := walkAOpen(t, v)
	addr := walkALong("pro")

	p.signIn(addr)
	promote(t, addr, "pro")
	p.ws = "Pro plan"

	for _, pg := range [][2]string{
		{"pro overview empty", "/app"},
		{"pro alerts empty", "/app/alerts"},
		{"pro checks empty", "/app/checks"},
		{"pro keys empty", "/app/keys"},
		{"pro billing", "/app/billing"},
	} {
		p.visit(pg[0], pg[1])
	}

	p.click("Monthly", `label[for="per-month"]`)
	p.look("pro billing monthly")

	// API keys.
	p.goTo("/app/keys")
	p.reveal("pro create key panel", `main .ph a[href="#add-key"]`, "#add-key .drawer")
	p.fill("key name", "#key-name", walkAKeyName)
	p.press("pro key shown once", `#add-key button[type="submit"]`)
	secret := p.text("#reveal-value")

	p.clickThrough("Done", `#reveal .df a`)
	p.look("pro keys filled")

	if secret == "" || strings.Contains(p.body(), secret) {
		failf(t, "%s: after Done the key is still on the page", v)
	}

	p.goTo("/app/keys#add-key")
	p.press("pro second key without a name", `#add-key button[type="submit"]`)
	p.visit("pro keys two", "/app/keys")

	revoked := func() int {
		t.Helper()

		return int(p.num(`[...document.querySelectorAll("#keys tbody tr")].filter(r => r.innerText.includes("Revoked")).length`))
	}

	keys, before := len(p.rows("#keys")), revoked()
	if keys != 2 || before != 0 {
		fatalf(t, "%s: %d keys, %d of them revoked, want 2 and none", v, keys, before)
	}

	action := p.str(`document.querySelector('#keys tbody tr:first-child form[action$="/revoke"]').getAttribute("action")`)
	p.ask("pro revoke key", `#keys form[action="`+action+`"] button`)
	p.noticed("pro revoke key", "API key revoked.")

	if got := revoked(); got != 1 || p.has(`#keys form[action="`+action+`"]`) {
		failf(t, "%s: after Revoke %d keys say Revoked, want 1 without its button", v, got)
	}

	// Checks.
	p.goTo("/app/checks")
	p.reveal("pro add check panel", `#choice-self a[href="#add-check"]`, "#add-check .drawer")
	p.stress = fmt.Sprintf("the check's name is an unbroken stress string of %d characters", len(walkAName))
	p.fill("check name", "#check-name", walkAName)
	p.fill("check model", "#check-model", "accounts/fireworks/models/"+strings.Repeat("llama-v3p3-70b-instruct-", 4))
	p.press("pro report token shown once", `#add-check button[type="submit"]`)
	p.clear("pro report token shown once", "#reveal .db p, #reveal .dh h2")

	token := p.text("#reveal pre")
	p.clickThrough("Done", `#reveal .df a`)
	p.look("pro check never reported")
	p.clear("pro check never reported", "#probes .svc, #probes button, #probes a.bt")
	p.visit("pro check setup panel", "/app/checks")

	if !p.has(`#probes a[href^="#setup-"]`) {
		fatalf(t, "%s: a check that never reported offers no Set up", v)
	}

	p.reveal("pro check setup panel open", `#probes a[href^="#setup-"]`, ".panel:target .drawer")

	sent, err := eval[float64](p.tab, `fetch("/api/v1/checks/results", {method: "POST", headers: {"Authorization": "Bearer " + `+q(token)+`, "Content-Type": "application/json"}, body: JSON.stringify({status: 503, latency_ms: 123456, error: ""})}).then(r => r.status)`)
	if err != nil || sent != 202 {
		failf(t, "%s: the report answered %v (%v), want 202", v, sent, err)
	}

	p.visit("pro check reported a failure", "/app/checks")
	p.visit("pro overview with a check", "/app")
	p.goTo("/app/checks")
	p.reveal("pro we run it panel", `#choice-managed a[href="#add-probe"]`, "#add-probe .drawer")
	p.fill("probe name", "#probe-name", "Private")
	p.fill("probe model", "#probe-model", "some-model")
	p.fill("probe url", "#probe-url", "https://127.0.0.1/")
	p.fill("probe key", "#probe-key", "sk-not-a-key")
	p.press("pro private probe refused", `#add-probe button[type="submit"]`, "HTTP 400")
	p.goTo("/app/checks")
	checks := len(p.rows("#probes"))
	p.ask("pro remove check", `#probes tbody tr:first-child form[action$="/delete"] button`)
	p.noticed("pro remove check", "Check removed.")

	if got := len(p.rows("#probes")); checks != 1 || got != 0 {
		failf(t, "%s: after removing the only check, %d of %d are listed", v, got, checks)
	}

	p.stress = ""

	// Every service at once: two pages of alerts.
	p.goTo("/app/alerts#add-alert")
	p.click("Select all", `#pick-all`)
	p.click("drift", `#drift-box`)
	p.look("pro add alert all picked")
	p.press("pro all alerts added", `#alert-form button[type="submit"]`)
	p.visit("pro overview full", "/app")

	// A status alert and a drift alert of one service must be told apart.
	seen := map[string]bool{}

	for _, r := range p.rows(`section[aria-labelledby="services-title"]`) {
		if seen[r] {
			p.defect("services rows", "pro overview full", fmt.Sprintf("two rows of Your alerts read the same: %q", r))

			break
		}

		seen[r] = true
	}

	p.visit("pro alerts page 1", "/app/alerts")

	if p.has(`nav.pages a[rel="next"]`) {
		p.press("pro alerts page 2", `nav.pages a[rel="next"]`)
	} else {
		failf(t, "%s: %d services picked and no second page", v, len(p.rows("#alerts")))
	}

	p.visit("pro alerts filtered", "/app/alerts?status=operational")

	filtered := p.rows("#alerts")
	for _, r := range filtered {
		if !strings.Contains(r, "Operational") {
			failf(t, "%s: the alerts filtered to operational list %q", v, r)

			break
		}
	}

	if len(filtered) == 0 {
		walkANotCovered(t, v, "alerts status filter: no operational service to show")
	}

	p.goTo("/app/alerts")
	p.click("tick the page", `#bulk-page`)
	p.look("pro alerts page picked")
	p.click("Select all matching", `#bulk-all`)
	p.press("pro bulk remove all, are you sure", `#bulk-form button[value="remove"]`)
	p.press("pro bulk removed all", `#confirm-remove button[type="submit"]`)

	if got, note := p.rows("#alerts"), p.notice(); len(got) != 0 || !strings.HasSuffix(note, "alerts removed.") {
		failf(t, "%s: after removing all alerts %d are listed and the notice is %q", v, len(got), note)
	}
	p.visit("pro activity", "/app/settings?tab=activity")

	if p.has(`#activity a[href*="before="]`) {
		p.press("pro activity older", `#activity a[href*="before="]`)
	} else {
		walkANotCovered(t, v, "activity Older: one page of rows")
	}
}

// walkATeam is an owner and a member, who also has a team of their own.
func walkATeam(t *testing.T, v walkAView) {
	discover(t)

	owner, member := walkAOpen(t, v), walkAOpen(t, v)
	boss, guest := walkALong("owner"), walkALong("member")

	member.signIn(guest)
	owner.signIn(boss)
	promote(t, boss, "team")

	// Their own team is named by their address while it is their only one,
	// and "…'s team" once there are two: both hold the part before the @.
	mine, _, _ := strings.Cut(guest, "@")
	owner.ws, member.ws = "Team plan", mine

	owner.visit("owner overview", "/app")
	theirs := owner.workspace()
	owner.visit("owner billing", "/app/billing")
	owner.visit("owner team alone", "/app/settings?tab=team")

	invite := func() {
		t.Helper()
		owner.goTo("/app/settings?tab=team")
		owner.fill("invite", "#invite-email", guest)
		owner.press("owner invited", `form[action="/app/team/invite"] button[type="submit"]`)
		owner.noticed("owner invited", "Added to the team.")

		if !strings.Contains(strings.Join(owner.rows("#team"), "\n"), guest) {
			failf(t, "%s: the invited member is not listed", v)
		}
	}

	invite()
	owner.fill("invite", "#invite-email", guest)
	owner.press("owner invited twice", `form[action="/app/team/invite"] button[type="submit"]`, "HTTP 400")
	owner.goTo("/app/settings?tab=team")
	owner.clear("owner team members", "#team td, #team button")
	owner.visit("owner settings profile", "/app/settings")
	owner.visit("owner activity", "/app/settings?tab=activity")

	// The member switches in.
	member.visit("member own team tab", "/app/settings?tab=team")
	member.clear("member own team tab", "#teams td, #teams button, #team td")

	switchIn := func() {
		t.Helper()
		member.ws = mine
		member.goTo("/app/settings?tab=team")
		member.press("member switched", `#teams form[action="/app/team/switch"] button`)
		member.noticed("member switched", "Team switched.")

		member.ws = theirs
		if got := member.workspace(); got != theirs {
			failf(t, "%s: after switching the member is in %q, want %q", v, got, theirs)
		}
	}

	switchIn()

	for _, pg := range [][2]string{
		{"member overview", "/app"},
		{"member alerts", "/app/alerts"},
		{"member channels", "/app/channels"},
		{"member checks", "/app/checks"},
		{"member keys", "/app/keys"},
		{"member billing", "/app/billing"},
		{"member team tab", "/app/settings?tab=team"},
		{"member profile", "/app/settings"},
		{"member activity", "/app/settings?tab=activity"},
	} {
		member.visit(pg[0], pg[1])
	}

	// Over the seat limit: the owner's team is now on a plan of one seat.
	promote(t, boss, "pro")

	owner.ws, member.ws = "Pro plan", mine
	owner.visit("owner over seats", "/app/settings?tab=team")
	owner.says("owner over seats", "over the seat limit")
	member.visit("member over seats overview", "/app")
	member.visit("member over seats team", "/app/settings?tab=team")
	promote(t, boss, "team")

	owner.ws = "Team plan"

	// Leave, then be invited again and removed.
	listed := func() bool {
		t.Helper()
		owner.goTo("/app/settings?tab=team")

		return strings.Contains(strings.Join(owner.rows("#team"), "\n"), guest)
	}

	switchIn()
	member.goTo("/app/settings?tab=team")

	member.ws = mine
	member.ask("member leaves", `#team form[action="/app/team/leave"] button`)
	member.noticed("member leaves", "You left that team.")

	if got := member.workspace(); !strings.Contains(got, mine) || listed() {
		failf(t, "%s: after Leave the member is in %q and the owner lists them: %v", v, got, listed())
	}

	invite()
	owner.goTo("/app/settings?tab=team")
	owner.ask("owner removes member", `#team form[action="/app/team/remove"] button`)
	owner.noticed("owner removes member", "Removed from the team.")

	if listed() {
		failf(t, "%s: after Remove the member is still listed", v)
	}

	member.visit("member after removal", "/app")
}

const walkATestSubject = "Test alert from OpenSI Health"

// walkAMailed counts the messages with a subject the log mailer wrote for to.
func walkAMailed(to, subject string) int {
	b, err := os.ReadFile(logPath)
	if err != nil {
		return -1
	}

	n := 0

	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "email not sent") && strings.Contains(l, "to="+to+" ") && strings.Contains(l, subject) {
			n++
		}
	}

	return n
}
