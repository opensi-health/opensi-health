package smoke

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// The audit log, through the pages: what a team's owner sees after doing
// things, what a member sees, what another team sees (nothing of it), and
// the operators' page.

// who is an address as the Activity section names it: masked.
func masked(addr string) string {
	_, domain, _ := strings.Cut(addr, "@")

	return addr[:1] + "***@" + domain
}

// activity is the Activity section's rows, newest first, as text.
func (p *tab) activity() []string {
	p.t.Helper()

	if !p.has("#activity") {
		return nil
	}

	return p.rows("#activity")
}

// activityPage is where a team's activity is listed.
const activityPage = "/app/settings?tab=activity"

var activityWhen = regexp.MustCompile(`^\d{1,2} [A-Z][a-z]{2} \d{2}:\d{2} UTC `)

func TestAuditLogActivity(t *testing.T) {
	s := discover(t)

	// Each address starts with its own letter, so a masked address still
	// says who it is.
	owner := unique("owner-audit") + "@example.test"
	member := unique("member-audit") + "@example.test"
	stranger := unique("zed-audit") + "@example.test"

	// A name of its own, so the operators' list can tell this run's key apart.
	keyName := unique("Audit smoke key")

	// The member is a customer already, with a team of their own.
	m := open(t)
	m.signIn(member)
	m.goTo(activityPage)

	if got := m.activity(); len(got) != 1 || !strings.HasSuffix(got[0], " You Signed in with a sign-in link. Done") {
		fatalf(t, "/app after the first sign-in: the activity is %q, want the sign-in alone", got)
	}

	// ---- the owner does things ----
	p := open(t)
	p.signIn(owner)
	setPlan(t, owner, "team")
	p.goTo("/app/keys#add-key")

	p.fill("/app/keys key form", "#key-name", keyName)
	p.submit("/app/keys key form: Create key", `#add-key button[type="submit"]`, 200)

	secret := p.text("#reveal pre")
	if len(secret) < 24 {
		fatalf(t, "/app/keys Create API key: no key was shown")
	}

	// The page that shows the key holds it exactly once: in the box.
	if n := strings.Count(p.str(`document.documentElement.outerHTML`), secret); n != 1 {
		failf(t, "/app/keys Create API key: the secret appears %d times in the page, want once", n)
	}

	// The activity lists the action, without the key.
	p.goTo(activityPage)

	if got := p.activity(); len(got) != 2 || !strings.HasSuffix(got[0], ` Created the API key "`+keyName+`". Done`) {
		failf(t, "/app Create API key: the activity is %q, want the new key first", got)
	}

	if got := p.text("#activity"); strings.Contains(got, secret) || strings.Contains(got, secret[:12]) {
		failf(t, "/app Create API key: the Activity section shows the key or its prefix")
	}

	p.goTo("/app/keys")
	p.submit("/app/keys key row: Revoke", `#keys tbody tr:first-child form button[type="submit"]`, 200)
	p.submit("/app/keys key row: Revoke, confirmed", `#ask button[type="submit"]`, 200)

	p.goTo("/app/alerts#add-alert")
	p.click("/app/alerts Add alert: pick "+s.slug, `#add-alert label.popt:has(input[name="service"][value="`+s.slug+`"])`)
	p.click("/app/alerts Add alert: Only serious problems", `#add-alert label.tgl:has(input[name="serious"])`)

	service := p.str(`document.querySelector('#add-alert input[name="service"][value="` + s.slug + `"]').closest(".popt").querySelector(".svc").textContent`)

	p.submit("/app/alerts Add alert", `#alert-form button[type="submit"]`, 200)
	p.submit("/app/alerts alert row: Remove", `#alerts tbody tr:first-child form button[type="submit"]`, 200)
	p.submit("/app/alerts alert row: Remove, confirmed", `#ask button[type="submit"]`, 200)

	p.goTo("/app/settings?tab=team")
	p.fill("/app invite form", "#invite-email", member)
	p.submit("/app invite form: Invite", `form[action="/app/team/invite"] button[type="submit"]`, 200)

	if p.landed() != "/app/settings?tab=team" {
		fatalf(t, "/app Invite: at %s (alert %q)", p.location(), p.alert())
	}

	p.clean("/app after the owner's actions")

	// Two things that are refused: a form with a made-up token, and the ID of
	// a key that is not this team's.
	if r := p.post("/app/keys", url.Values{"csrf": {"made-up-token-value"}, "name": {"x"}}); r.Status != 403 {
		failf(t, "POST /app/keys with a made-up token: HTTP %d, want 403", r.Status)
	}

	if r := p.post("/app/keys/999999999/revoke", url.Values{"csrf": {p.csrf()}}); r.Status != 404 {
		failf(t, "POST /app/keys/999999999/revoke: HTTP %d, want 404", r.Status)
	}

	p.clean("/app refused posts", "HTTP 403", "HTTP 404")

	// ---- the owner's Activity: everything, newest first, in plain words ----
	p.goTo(activityPage)

	want := []string{
		"Tried to revoke an API key. Refused: nothing with that ID belongs to this team. Refused",
		"Sent a form that was not accepted. Refused: the form had expired. Refused",
		"Invited " + masked(member) + " to the team. Done",
		`Removed the alert "` + service + `, status". Done`,
		`Added the channel "email ` + masked(owner) + `". Done`,
		`Added the alert "` + service + `, status". Done`,
		`Revoked the API key "` + keyName + `". Done`,
		`Created the API key "` + keyName + `". Done`,
		"Signed in with a sign-in link. Done",
	}

	got := p.activity()
	if len(got) != len(want) {
		fatalf(t, "/app Activity: %d rows, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}

	for i, row := range got {
		if !activityWhen.MatchString(row) {
			failf(t, "/app Activity row %d does not start with a UTC time: %q", i+1, row)
		}

		// The viewer's own actions read "You", never their own address masked.
		if !strings.HasSuffix(row, " You "+want[i]) {
			failf(t, "/app Activity row %d:\n got %q\nwant it to end %q", i+1, row, "You "+want[i])
		}
	}

	section := p.text("#activity")

	for _, say := range []string{"Activity", "What was done in this team, and what was refused.", "Times are UTC.", "Rows are kept for 365 days."} {
		if !strings.Contains(section, say) {
			failf(t, "/app Activity: the section does not say %q", say)
		}
	}

	// Nothing on screen is a secret, a full address or an action string.
	for name, not := range map[string]string{
		"the API key": secret, "the key's prefix": secret[:12], "the owner's address": owner, "the member's address": member,
		"a URL": "http", "the made-up token": "made-up-token-value", "an action string": "apikey.", "another action string": "csrf.refused",
		"the ID that was tried": "999999999",
	} {
		if strings.Contains(section, not) {
			failf(t, "/app Activity shows %s (%q)", name, not)
		}
	}

	if p.has(`#activity a[href*="before="]`) {
		failf(t, "/app Activity: an Older link with %d rows", len(got))
	}

	p.str(`(document.querySelector("#activity").scrollIntoView(), "ok")`)
	p.shot("the owner's activity, newest first")
	p.page("the dashboard with the activity section")
	p.clean("/app Activity")

	// ---- the member: nothing of it in their own team, their own rows in the owner's ----
	m.goTo(activityPage)

	if got := m.activity(); len(got) != 1 {
		failf(t, "/app as the invited customer, in their own team: the activity is %q, want their sign-in alone", got)
	}

	if strings.Contains(m.body(), keyName) {
		failf(t, "/app as the invited customer, in their own team: the page shows the other team's key")
	}

	m.goTo("/app/settings?tab=team")
	m.submit("/app switcher: Switch to the owner's team", `#teams form[action="/app/team/switch"] button[type="submit"]`, 200)

	if m.acting() != teamOf(owner) {
		fatalf(t, "/app Switch: the dashboard shows %q, want %q", m.acting(), teamOf(owner))
	}

	m.goTo(activityPage)

	mine := m.activity()
	if len(mine) != 1 || !strings.HasSuffix(mine[0], " You Switched to this team. Done") {
		failf(t, "/app as a member of the owner's team: the activity is %q, want the switch alone", mine)
	}

	if got := m.text("#activity"); !strings.Contains(got, "What you did in this team.") || strings.Contains(got, keyName) || strings.Contains(got, masked(owner)) {
		failf(t, "/app as a member: the section shows more than the member's own rows: %q", got)
	}

	m.str(`(document.querySelector("#activity").scrollIntoView(), "ok")`)
	m.shot("a member's activity, their own rows only")

	// Something the member does lands in the team they act in.
	m.goTo("/app/alerts#add-alert")
	m.click("/app/alerts Add alert: pick "+s.slug, `#add-alert label.popt:has(input[name="service"][value="`+s.slug+`"])`)
	m.submit("/app/alerts Add alert: the member adds an alert", `#alert-form button[type="submit"]`, 200)
	m.goTo(activityPage)

	if got := m.activity(); len(got) != 2 || !strings.HasSuffix(got[0], ` Added the alert "`+service+`, status". Done`) {
		failf(t, "/app as a member, after adding an alert: the activity is %q", got)
	}

	m.clean("/app as a member")

	// The owner sees both, by the member.
	p.goTo(activityPage)

	now := p.activity()
	if len(now) != len(want)+2 || !strings.HasSuffix(now[0], " "+masked(member)+` Added the alert "`+service+`, status". Done`) ||
		!strings.HasSuffix(now[1], " "+masked(member)+" Switched to this team. Done") {
		failf(t, "/app as the owner, after the member acted: the first rows are %q", now[:min(2, len(now))])
	}

	p.str(`(document.querySelector("#activity").scrollIntoView(), "ok")`)
	p.shot("the owner sees what the member did")

	// ---- another team sees none of it ----
	z := open(t)
	z.signIn(stranger)

	for _, path := range []string{"/app", activityPage, activityPage + "&before=1", activityPage + "&before=2", activityPage + "&before=999999",
		activityPage + "&before=x", activityPage + "&team=1&before=3", activityPage + "&team_id=1", "/app/alerts?team_id=1"} {
		if st := z.goTo(path); st != 200 {
			failf(t, "%s as another customer: HTTP %d", path, st)
		}

		body := z.body()

		for name, not := range map[string]string{
			"the key's name": keyName, "the owner": masked(owner), "the member": masked(member), "the removed alert": "Removed the alert",
		} {
			if strings.Contains(body, not) {
				failf(t, "%s as another customer: the page shows %s of the other team", path, name)
			}
		}

		for _, row := range z.activity() {
			if !strings.Contains(row, " You ") {
				failf(t, "%s as another customer: a row that is not theirs: %q", path, row)
			}
		}
	}

	z.goTo(activityPage)

	if got := z.activity(); len(got) != 1 {
		failf(t, "/app as another customer: the activity is %q, want their sign-in alone", got)
	}

	z.shot("another team sees only its own activity")
	z.clean("/app as another customer")

	// ---- the operators' page ----
	// Signed out: the sign-in page, which brings the operator back here.
	out := open(t)
	out.see("/admin/audit signed out", out.goTo("/admin/audit"), 200, "Sign in")

	if out.location() != "/signin?next=%2Fadmin%2Faudit" {
		failf(t, "/admin/audit signed out: at %s, want /signin?next=%%2Fadmin%%2Faudit", out.location())
	}

	// Signed in, not an operator, the team's owner included: the 404 page.
	if st := p.goTo("/admin/audit"); st != 404 || p.h1() != "That page isn’t here" || strings.Contains(p.body(), keyName) {
		failf(t, "/admin/audit as a customer: HTTP %d, heading %q; want the 404 page", st, p.h1())
	}

	if got := p.text("main p.lead"); got != "There is nothing here." {
		failf(t, "/admin/audit as a customer: the page says %q, want what /admin says", got)
	}

	p.shot("the audit log as a customer is the 404 page")
	p.clean("/admin/audit as a customer", "HTTP 404")

	if adminEmail == "" {
		t.Skip("SMOKE_ADMIN_EMAIL is not set; run.sh sets it to the server's ADMIN_EMAILS")
	}

	a := open(t)
	a.signIn(adminEmail)

	a.see("/admin/audit", a.goTo("/admin/audit"), 200, "Audit log")

	all := a.rows("#rows")
	if len(all) == 0 {
		fatalf(t, "/admin/audit: no rows")
	}

	if got := a.text("main"); !strings.Contains(got, "Times are UTC.") || !strings.Contains(got, "Rows are kept for 365 days.") ||
		!strings.Contains(got, "no IP address") {
		failf(t, "/admin/audit: the page does not say what it shows: %q", firstLine(got))
	}

	a.page("the audit log, all rows")

	// From a tablet to a laptop the rows fit, with nothing to scroll to.
	for _, w := range []int64{720, 768, 1024, 1280, 1281, 1366, 1400} {
		resize(a, w)
		a.goTo("/admin/audit")

		if in := a.num(`(e => e.scrollWidth - e.clientWidth)(document.querySelector("#rows .tw"))`); in > 0 {
			failf(t, "/admin/audit at %dpx: the table scrolls sideways by %.0fpx", w, in)
		}
	}

	resize(a, 1280)
	a.goTo("/admin/audit")

	// Filter by action: the form, not a typed URL. It is in a side panel.
	a.click("/admin/audit Filter", `main .ph a[href="#filters"]`)
	a.fill("/admin/audit filter", "#audit-action", "apikey.")
	a.see("/admin/audit filter: Apply", a.clickThrough("/admin/audit filter: Apply", `form[action="/admin/audit"] button[type="submit"]`), 200, "Audit log")

	if loc := a.location(); !strings.Contains(loc, "action=apikey.") {
		failf(t, "/admin/audit filter: at %s, want the action in the address", loc)
	}

	if got := a.str(`document.querySelector("#audit-action").value`); got != "apikey." {
		failf(t, "/admin/audit filter: the form shows %q, want the filter that is applied", got)
	}

	filtered := a.rows("#rows")
	ours := 0

	for _, row := range filtered {
		if !strings.Contains(row, " apikey.") {
			failf(t, "/admin/audit?action=apikey.: a row of another action: %q", row)
		}

		if strings.Contains(row, keyName) {
			ours++
		}
	}

	// The key made above: created and revoked, with its owner masked.
	if ours != 2 {
		failf(t, "/admin/audit?action=apikey.: %d rows name %q, want its creation and its revocation", ours, keyName)
	}

	page := a.str(`document.documentElement.outerHTML`)

	for name, not := range map[string]string{"the API key": secret, "the owner's address": owner, "the member's address": member} {
		if strings.Contains(page, not) {
			failf(t, "/admin/audit shows %s", name)
		}
	}

	a.shot("the audit log filtered by action")
	a.clean("/admin/audit filtered")

	// The refusals of this test are there for operators: by outcome.
	a.see("/admin/audit?outcome=refused", a.goTo("/admin/audit?outcome=refused&action=csrf."), 200, "Audit log")

	if got := a.rows("#rows"); len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), "route /app/keys") {
		failf(t, "/admin/audit refused forms: %q, want the refused form with its route", got)
	}

	// A filter that does not parse says how to write it, and lists nothing.
	if st := a.goTo("/admin/audit?team=acme"); st != 400 || !strings.Contains(a.alert(), "The team filter must be a team ID: a whole number such as 42") {
		failf(t, "/admin/audit?team=acme: HTTP %d, alert %q; want a 400 that says what a team filter is", st, a.alert())
	}

	if got := a.rows("#rows"); len(got) != 0 {
		failf(t, "/admin/audit?team=acme: a refused filter listed %d rows", len(got))
	}

	a.shot("the audit log, a filter that does not parse")
	a.clean("/admin/audit bad filter", "HTTP 400")

	if st := a.goTo("/admin/audit?from=2026-13-40"); st != 400 || !strings.Contains(a.alert(), `The "from" date must look like 2026-10-06`) {
		failf(t, "/admin/audit?from=2026-13-40: HTTP %d, alert %q", st, a.alert())
	}

	a.clean("/admin/audit bad date", "HTTP 400")
}
