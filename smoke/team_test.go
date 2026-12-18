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

// setPlan puts the team owned by addr on a plan, down as well as up. Like
// promote it is a plan change in the smoke database run.sh created, and
// nothing else: billing is unconfigured here, so no page and no webhook can
// change a plan, and the seat rule is about what happens when one does.
func setPlan(t *testing.T, addr, plan string) {
	t.Helper()

	name := os.Getenv("SMOKE_DB_NAME")
	if !regexp.MustCompile(`^opensi_smoke_[0-9]+$`).MatchString(name) {
		t.Skipf("SMOKE_DB_NAME is %q, not a smoke database: the plan-change checks need run.sh", name)
	}

	if !regexp.MustCompile(`^[a-z0-9@.\-]+$`).MatchString(addr) || !regexp.MustCompile(`^(free|pro|team)$`).MatchString(plan) {
		t.Fatalf("refusing to build SQL from %q / %q", addr, plan)
	}

	stmt := fmt.Sprintf(`UPDATE teams t JOIN users u ON u.id = t.owner_id SET t.plan = '%s' WHERE u.email = '%s'; SELECT ROW_COUNT();`, plan, addr)

	cmd := exec.Command("mysql", "--protocol=TCP", "-N", "-B",
		"-h", os.Getenv("SMOKE_DB_HOST"), "-P", os.Getenv("SMOKE_DB_PORT"), "-u", os.Getenv("SMOKE_DB_USER"), "-D", name, "-e", stmt)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("set the plan of %s to %s: %v: %s", addr, plan, err, out)
	}

	if strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("set the plan of %s to %s: changed %q teams, want 1", addr, plan, strings.TrimSpace(string(out)))
	}
}

// teamOf is the name of the personal team of an address.
func teamOf(addr string) string {
	local, _, _ := strings.Cut(addr, "@")

	return local + "'s team"
}

// teamPage is the Team tab of Settings: the members and the team switcher.
const teamPage = "/app/settings?tab=team"

// acting is the team the dashboard says it is showing: the team box at the
// top of the sidebar.
func (p *tab) acting() string {
	p.t.Helper()

	return p.str(`document.querySelector(".side .ws b").textContent.trim()`)
}

// mailSays reports whether a message the log mailer wrote for to contains text.
func mailSays(to, text string) bool {
	b, err := os.ReadFile(logPath)
	if err != nil {
		return false
	}

	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, "to="+to+" ") && strings.Contains(line, text) {
			return true
		}
	}

	return false
}

// TestTeamSwitcherAndSeats: an existing customer is invited to another team,
// keeps landing in their own, switches there and back; the inviting team then
// drops to Free and the member's seat is no longer usable until it is back on
// Team.
func TestTeamSwitcherAndSeats(t *testing.T) {
	s := discover(t)
	owner, member := email("team-owner"), email("team-member")
	ownTeam, theirTeam := teamOf(member), teamOf(owner)

	const switchForm = `#teams form[action="/app/team/switch"]`

	// alerts is how many alerts the team a tab acts in has; it leaves the tab
	// on the Team tab of Settings, where the switcher is.
	alerts := func(p *tab) int {
		p.t.Helper()
		p.goTo("/app/alerts")
		n := len(p.rows("#alerts"))
		p.goTo(teamPage)

		return n
	}

	// The member is a customer already, with a team of their own.
	first := open(t)
	first.signIn(member)
	first.goTo(teamPage)

	if first.has("#teams") || first.has(`form[action="/app/team/switch"]`) {
		failf(t, "/app with one team: a team switcher is shown")
	}

	// The owner has something in their team that the member's team has not.
	o := open(t)
	o.signIn(owner)
	setPlan(t, owner, "team")
	o.goTo(teamPage)

	if o.has("#teams") {
		failf(t, "/app as the owner, with one team: a team switcher is shown")
	}

	o.goTo("/app/alerts#add-alert")
	o.click("/app/alerts Add alert: pick "+s.slug, `#add-alert label.popt:has(input[name="service"][value="`+s.slug+`"])`)
	o.submit("/app/alerts Add alert: the owner adds an alert", `#alert-form button[type="submit"]`, 200)

	o.goTo(teamPage)
	o.fill("/app invite form", "#invite-email", member)
	o.submit("/app invite form: Invite an existing customer", `form[action="/app/team/invite"] button[type="submit"]`, 200)

	if o.landed() != teamPage {
		failf(t, "/app Invite an existing customer: at %s (alert %q)", o.location(), o.alert())
	}

	if l := mail(t, member, "/signin"); l != baseURL+"/signin" {
		failf(t, "the invitation mailed to %s links to %q, want %s/signin", member, l, baseURL)
	}

	// The log line is JSON inside JSON, so the quotation marks around the
	// section's name are escaped twice; the words on either side are not.
	if !mailSays(member, "This does not change the team you already have.") || !mailSays(member, "sign in and choose it under") ||
		!mailSays(member, "Your teams") {
		failf(t, "the invitation mailed to an existing customer does not say where to find the new team")
	}

	o.clean("/app Invite an existing customer")

	// The customer signs in: their own team, and now a switcher.
	m := open(t)
	m.signIn(member)

	if got := m.acting(); got != ownTeam {
		fatalf(t, "/app after being invited: the dashboard shows %q, want the customer's own team %q", got, ownTeam)
	}

	if n := alerts(m); n != 0 {
		failf(t, "/app after being invited: the customer's own team shows %d alerts", n)
	}

	if got := m.rows("#team"); len(got) != 1 || got[0] != member+" owner You" {
		failf(t, "/app after being invited: the members are %q, want only the customer as owner", got)
	}

	want := []string{ownTeam + " owner Free Current", theirTeam + " member Team Switch to " + theirTeam}
	if got := m.rows("#teams"); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		fatalf(t, "/app switcher: the teams are %q, want %q", got, want)
	}

	if got := m.text("#teams"); !strings.Contains(got, "You are acting in "+ownTeam) {
		failf(t, "/app switcher: it does not say which team is current: %q", firstLine(got))
	}

	if h := m.num(`document.querySelector(` + q(switchForm+` button[type="submit"]`) + `).getBoundingClientRect().height`); h < 36 {
		failf(t, "/app switcher: the switch button is %v px tall, want at least 36", h)
	}

	if n := m.num(`document.querySelectorAll(` + q(switchForm+` input[name="csrf"]`) + `).length`); n != 1 {
		failf(t, "/app switcher: the form carries %v CSRF tokens, want 1", n)
	}

	theirID := m.str(`document.querySelector(` + q(switchForm+` input[name="team"]`) + `).value`)

	m.str(`(document.querySelector("#teams").scrollIntoView(), "ok")`)
	m.shot("the switcher, in the customer's own team")
	m.clean("/app switcher")

	// Switch: the inviter's team, its plan, its members and its alert, and a
	// member's powers there.
	m.submit("/app switcher: Switch to the inviter's team", switchForm+` button[type="submit"]`, 200)

	// A switch lands on the overview of the team switched to.
	if m.landed() != "/app" || m.notice() != "Team switched." || m.h1() != "Overview" {
		failf(t, "/app Switch: at %s with notice %q, want the overview and \"Team switched.\"", m.location(), m.notice())
	}

	m.goTo(teamPage)

	if got := m.acting(); got != theirTeam {
		fatalf(t, "/app Switch: the dashboard shows %q, want %q", got, theirTeam)
	}

	// The member sees "Leave" on their own row and nothing on the owner's.
	if got := m.rows("#team"); len(got) != 2 || got[0] != owner+" owner —" || got[1] != member+" member Leave" {
		failf(t, "/app Switch: the members are %q, want the inviter as owner and the customer as member", got)
	}

	if got := m.text("#team"); !strings.Contains(got, "Your plan includes 10 seats") || !strings.Contains(m.text("main"), "Only the team owner can invite people") {
		failf(t, "/app Switch: the Team section is %q, want the Team plan's seats and no invite form", firstLine(got))
	}

	if m.goTo("/app/billing"); !strings.Contains(m.text("main .ph"), "You are on the Team plan") {
		failf(t, "/app Switch: billing says %q", m.text("main .ph"))
	}

	if n := alerts(m); n != 1 {
		failf(t, "/app Switch: %d alerts, want the inviter's one alert", n)
	}

	if got := m.rows("#teams"); len(got) != 2 || got[0] != ownTeam+" owner Free Switch to "+ownTeam || got[1] != theirTeam+" member Team Current" {
		failf(t, "/app Switch: the teams are %q", got)
	}

	m.shot("after the switch, the inviter's team")
	m.clean("/app Switch")

	// The session opened before the invitation did not move.
	first.goTo(teamPage)

	if got := first.acting(); got != ownTeam {
		failf(t, "/app in the customer's other session: it shows %q, want %q: a switch moved another session", got, ownTeam)
	}

	// And back.
	m.submit("/app switcher: Switch back to the own team", switchForm+` button[type="submit"]`, 200)

	if got := m.acting(); got != ownTeam {
		fatalf(t, "/app Switch back: the dashboard shows %q, want %q", got, ownTeam)
	}

	if n := alerts(m); n != 0 {
		failf(t, "/app Switch back: the customer's own team shows %d alerts", n)
	}

	m.clean("/app Switch back")

	// The same switch with JavaScript off: it is a plain form.
	plain := open(t, noScript())
	plain.signIn(member)
	plain.goTo(teamPage)

	if st := plain.clickThrough("/app switcher without JavaScript", switchForm+` button[type="submit"]`); st != 200 || plain.acting() != theirTeam {
		failf(t, "/app Switch without JavaScript: HTTP %d and the dashboard shows %q, want %q", st, plain.acting(), theirTeam)
	}

	// The inviter's team drops to Free while the customer has it open.
	m.submit("/app switcher: Switch to the inviter's team again", switchForm+` button[type="submit"]`, 200)

	if got := m.acting(); got != theirTeam {
		fatalf(t, "/app Switch again: the dashboard shows %q, want %q", got, theirTeam)
	}

	setPlan(t, owner, "free")

	if st := m.goTo(teamPage); st != 200 || m.acting() != ownTeam {
		fatalf(t, "/app after the inviter's team went to Free: HTTP %d and the dashboard shows %q, want the customer's own team %q", st, m.acting(), ownTeam)
	}

	reason := `"` + theirTeam + `" is on the Free plan, which includes 1 seat. Your seat is beyond that, so you cannot act in this team. ` +
		`Nothing was deleted: your access returns as soon as the plan includes your seat.`

	if got := m.text("#teams"); !strings.Contains(got, reason) {
		failf(t, "/app after the downgrade: the switcher does not explain: %q", got)
	}

	if got := m.rows("#teams"); len(got) != 2 || got[1] != theirTeam+" member Free Not available" {
		failf(t, "/app after the downgrade: the teams are %q, want the inviter's team as not available", got)
	}

	if m.has(switchForm) {
		failf(t, "/app after the downgrade: the switcher still offers a switch")
	}

	if n := alerts(m); n != 0 {
		failf(t, "/app after the downgrade: the inviter's %d alerts are still shown", n)
	}

	m.str(`(document.querySelector("#teams").scrollIntoView(), "ok")`)
	m.shot("over the seat limit, back in the own team with the notice")
	m.clean("/app after the downgrade")

	// A forced POST is refused, and nothing moves.
	r := m.post("/app/team/switch", url.Values{"csrf": {m.csrf()}, "team": {theirID}})
	if r.Status != 403 || r.Title != "Team not available" || !strings.Contains(r.Alert, "which includes 1 seat") {
		failf(t, "forced POST /app/team/switch into a team over its seat limit: HTTP %d, heading %q, alert %q; want 403 and the reason", r.Status, r.Title, r.Alert)
	}

	if m.goTo(teamPage); m.acting() != ownTeam {
		failf(t, "/app after the forced POST: the dashboard shows %q, want %q", m.acting(), ownTeam)
	}

	m.clean("/app forced switch", "HTTP 403")

	// A team the customer has nothing to do with, and no team at all.
	for _, id := range []string{"999999999", "0", "x"} {
		r := m.post("/app/team/switch", url.Values{"csrf": {m.csrf()}, "team": {id}})
		if r.Status != 403 || !strings.Contains(r.Alert, "You are not a member of that team.") {
			failf(t, "POST /app/team/switch team=%s: HTTP %d, alert %q; want 403 \"You are not a member of that team.\"", id, r.Status, r.Alert)
		}
	}

	if r := m.post("/app/team/switch", url.Values{"team": {theirID}}); r.Status != 403 || !strings.Contains(r.Title, "expired") {
		failf(t, "POST /app/team/switch without the token: HTTP %d, heading %q; want 403 and the expired-form page", r.Status, r.Title)
	}

	m.clean("/app refused switches", "HTTP 403")

	// The owner still acts in the team and sees who is over the limit, and why.
	if st := o.goTo(teamPage); st != 200 || o.acting() != theirTeam {
		fatalf(t, "/app as the owner on Free: HTTP %d and the dashboard shows %q", st, o.acting())
	}

	// The owner sees "Remove" on the member's row, over the seat limit or not.
	if got := o.rows("#team"); len(got) != 2 || got[0] != owner+" owner You" || got[1] != member+" member over the seat limit Remove" {
		failf(t, "/app as the owner on Free: the members are %q, want the member marked over the seat limit", got)
	}

	explained := "1 member is over the seat limit and cannot act in this team. The Free plan includes 1 seat: the owner first, " +
		"then members in the order they joined. Nothing was removed; they get access back when the plan includes their seat."
	if got := o.text("#team"); !strings.Contains(got, explained) {
		failf(t, "/app as the owner on Free: the Team section does not explain: %q", got)
	}

	o.str(`(document.querySelector("#team").scrollIntoView(), "ok")`)
	o.shot("the owner's Team section with a member over the seat limit")
	o.clean("/app as the owner on Free")

	// Back on Team: the seat is the customer's again. The session does not
	// jump by itself; the switcher offers the team and the switch works.
	setPlan(t, owner, "team")

	if st := m.goTo(teamPage); st != 200 || m.acting() != ownTeam {
		fatalf(t, "/app after the upgrade: HTTP %d and the dashboard shows %q, want still %q", st, m.acting(), ownTeam)
	}

	if got := m.rows("#teams"); len(got) != 2 || got[1] != theirTeam+" member Team Switch to "+theirTeam {
		fatalf(t, "/app after the upgrade: the teams are %q, want the inviter's team on offer again", got)
	}

	m.submit("/app switcher: Switch after the upgrade", switchForm+` button[type="submit"]`, 200)

	if got := m.acting(); got != theirTeam {
		failf(t, "/app Switch after the upgrade: the dashboard shows %q, want %q", got, theirTeam)
	}

	if n := alerts(m); n != 1 {
		failf(t, "/app Switch after the upgrade: %d alerts, want the inviter's one alert", n)
	}

	if got := o.goTo(teamPage); got != 200 || strings.Contains(o.text("#team"), "over the seat limit") {
		failf(t, "/app as the owner back on Team: somebody is still marked over the seat limit")
	}

	m.clean("/app Switch after the upgrade")
}
