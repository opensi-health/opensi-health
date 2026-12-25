//go:build integration

package main

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
)

// alertMails are the mails to an address that are alerts of incidents.
func (j *journey) alertMails(to, service string) int {
	n := 0

	for _, m := range j.outside.mail(to) {
		if strings.Contains(m.Subject, service+": ") || strings.Contains(m.Subject, "Resolved: "+service) {
			n++
		}
	}

	return n
}

// An owner invites two people. One is new to the site, the other has an
// account of their own. Both work in the team, within what a member may do;
// one is removed, the other leaves, and neither sees the team again.
func TestJourneyATeam(t *testing.T) {
	j := startJourney(t)

	const owner, bob, cleo = "ada@acme.example", "bob@acme.example", "cleo@else.example"

	ada := j.signUp(owner)
	j.setPlan(owner, account.Team)
	j.addAlert(ada, "openai")
	j.addChannel(ada, "slack", slackURL)

	// Cleo has an account, with an alert in it, before the invitation.
	cl := j.signUp(cleo)
	j.addAlert(cl, "anthropic")

	invite := func(email string) *browser {
		return ada.open("/app/settings?tab=team").form("/app/team/invite").fill("email", email).press("Invite")
	}

	invite(bob).at("/app/settings?tab=team&msg=invited").sees("Added to the team. We emailed them to let them know.").row(bob, "member")
	invite(cleo).sees("Added to the team.").row(cleo, "member")
	invite(bob).answered(http.StatusBadRequest).sees("That person is already on the team.")

	// The mail says who, which team and what to do: sign in, or for someone
	// who has a team already, where to find this one.
	const team = "ada's team"

	for to, how := range map[string]string{
		bob:  "Sign in with this email address to see it:",
		cleo: "This does not change the team you already have. To work in \"" + team + "\", sign in and choose it under \"Your teams\"",
	} {
		all := j.outside.mail(to)
		m := all[len(all)-1]

		if m.Subject != "You were added to "+team+" on OpenSI Health" || !strings.Contains(m.Text, owner+" added you to the team") ||
			!strings.Contains(m.Text, how) || !strings.Contains(m.Text, j.base+"/signin") {
			t.Errorf("the invitation to %s = %s", to, m)
		}
	}

	// Bob signs in for the first time and is in the team.
	bo := j.signUp(bob)
	bo.open("/app/alerts").row("OpenAI")
	bo.open("/app/channels").row("Slack")

	// Cleo's own team is where a sign-in lands; the switcher leads over.
	cl.open("/app/alerts").sees("Anthropic").row("Anthropic")
	cl.open("/app/settings?tab=team").form("/app/team/switch", "Switch to "+team).press("").at("/app?msg=switched").sees("Team switched.").row("OpenAI")

	// A member may add an alert and a channel of their own to the team.
	j.addAlert(bo, "anthropic").sees("Alert added.")
	j.addChannel(bo, "email", "").row(bob)
	j.addChannel(cl, "email", "").row(cleo)
	ada.open("/app/channels").row(bob)

	// What is the owner's to do is not offered to a member, and is refused
	// when it is asked for anyway, with the member's own valid token.
	bo.open("/app/settings?tab=team").sees("Only the team owner can invite people.")

	for _, action := range []string{"/app/team/invite", "/app/team/remove"} {
		if first(bo.doc, func(n *node) bool { return n.Data == "form" && attr(n, "action") == action }) != nil {
			t.Errorf("a member is shown a form for %s", action)
		}
	}

	bo.forge("/app/team/invite", url.Values{"email": {"eve@else.example"}}).answered(http.StatusForbidden).sees("Only the team owner can invite people.")
	bo.forge("/app/team/remove", url.Values{"user": {j.userID(cleo)}}).answered(http.StatusForbidden).sees("Only the team owner can remove someone from the team.")
	bo.open("/app/billing/checkout?plan=pro").answered(http.StatusForbidden).sees("Only the team owner can change the plan.")
	ada.forge("/app/team/leave", nil).answered(http.StatusBadRequest).sees("You own this team, so you cannot leave it.")
	ada.forge("/app/team/remove", url.Values{"user": {j.userID(owner)}}).answered(http.StatusBadRequest).sees("You own this team, so you cannot remove yourself from it.")

	// An outage reaches the whole team.
	j.outage("openai", "API errors")

	for _, to := range []string{owner, bob, cleo} {
		if n := j.alertMails(to, "OpenAI"); n != 1 {
			t.Errorf("%s got %d mails of the outage, want 1", to, n)
		}
	}

	// The owner removes Bob: asked first, then at once. His open browser is
	// out, and a new sign-in lands in a team of his own with nothing in it.
	ada.open("/app/settings?tab=team").formOfRow(bob, "/remove").press("").
		sees("Remove " + bob + " from the team?", "They lose access to the team’s alerts, checks and keys at once, and its alert email to them stops.").confirm().
		at("/app/settings?tab=team&msg=removed").sees("Removed from the team.").lacks(bob)

	bo.open("/app/alerts").at("/signin")

	bo = j.signUp(bob)
	bo.open("/app/alerts").sees("No alerts yet")
	bo.open("/app/channels").sees("No channels yet")
	bo.open("/app/settings").lacks(team)
	bo.forge("/app/team/switch", url.Values{"team": {strconv.FormatUint(j.teamOf(owner), 10)}}).answered(http.StatusForbidden).sees("You are not a member of that team.")

	// Cleo leaves and stays signed in, in the team she had.
	cl.open("/app/settings?tab=team").form("/app/team/leave").press("").sees("Leave “" + team + "”?").confirm().
		at("/app?msg=left").sees("You left that team. You are now working in your own.").row("Anthropic")
	cl.open("/app/channels").lacks("hooks.slack.com")
	cl.open("/app/settings").lacks(team)

	ada.open("/app/settings?tab=team").row(owner)
	ada.lacks(bob, cleo)
	ada.open("/app/settings?tab=activity").sees("b***@acme.example", "c***@else.example")

	// What a member added to the team stays with it; their mailbox does not.
	ada.open("/app/alerts").row("Anthropic")

	j.recover("openai")

	if n := j.alertMails(owner, "OpenAI"); n != 2 {
		t.Errorf("the owner got %d mails of the outage and its end, want 2", n)
	}

	for _, to := range []string{bob, cleo} {
		if n := j.alertMails(to, "OpenAI"); n != 1 {
			t.Errorf("%s is out of the team and got its alert: %d mails, want the 1 from before", to, n)
		}
	}

	ada.open("/app/channels").lacks(bob, cleo)
}

// A team that stops paying for seats keeps its members and works with the
// owner alone; it has them back when it pays again.
func TestJourneySeatsAfterADowngrade(t *testing.T) {
	j := startJourney(t)

	const owner, bob = "ada@acme.example", "bob@acme.example"

	ada := j.signUp(owner)
	j.setPlan(owner, account.Team)
	j.addAlert(ada, "openai")
	ada.open("/app/settings?tab=team").form("/app/team/invite").fill("email", bob).press("Invite").sees("Added to the team.")

	bo := j.signUp(bob)
	bo.open("/app/alerts").row("OpenAI")

	j.setPlan(owner, account.Pro)

	// A form Bob had open is not carried out somewhere else.
	bo.form("/app/alerts", "Cancel").fill("service", "anthropic").press("Add alert").answered(http.StatusForbidden).
		sees("You are no longer acting in that team", "Nothing was changed.")
	bo.open("/app/alerts").sees("No alerts yet")
	bo.open("/app/settings?tab=team").sees("Not available")

	ada.open("/app/settings?tab=team").sees("1 member is over the seat limit").row(bob, "over the seat limit")
	ada.open("/app/alerts").row("OpenAI")

	j.setPlan(owner, account.Team)

	bo.open("/app/settings?tab=team").form("/app/team/switch", "Switch to ada's team").press("").sees("Team switched.").row("OpenAI")
}

// Nothing is sent to an email channel of someone who left the team, on Pro or
// in the daily email; the owner sees why and removes it.
func TestJourneyAChannelOfAFormerMember(t *testing.T) {
	j := startJourney(t)

	const owner, bob, ops = "ada@acme.example", "bob@acme.example", "ops@nobody.example"

	ada := j.signUp(owner)
	j.setPlan(owner, account.Team)
	j.addAlert(ada, "openai", "anthropic")
	ada.open("/app/settings?tab=team").form("/app/team/invite").fill("email", bob).press("Invite").sees("Added to the team.")

	bo := j.signUp(bob)
	j.addChannel(bo, "email", "").row(bob)

	// Bob leaves, and a channel to him is there all the same. Ops never had
	// a seat here.
	team := j.teamOf(owner)

	ada.open("/app/settings?tab=team").formOfRow(bob, "/remove").press("").confirm().sees("Removed from the team.")

	for _, to := range []string{bob, ops} {
		j.exec(`INSERT INTO alert_channels (team_id, kind, target, created_at) VALUES (?, 'email', ?, UTC_TIMESTAMP(3))`, team, to)
	}

	ada.open("/app/channels").row(bob, "Not sent", "This person left the team.")

	mails := func(service string, want map[string]int) {
		t.Helper()

		for to, n := range want {
			if got := j.alertMails(to, service); got != n {
				t.Errorf("%s: %s got %d mails, want %d", service, to, got, n)
			}
		}
	}

	j.outage("openai", "API errors")
	mails("OpenAI", map[string]int{owner: 1, ops: 1, bob: 0})
	ada.open("/app/history").row(bob, "Not sent: this person left the team")

	// The same on a plan whose email is the daily one.
	j.setPlan(owner, account.Free)
	j.outage("anthropic", "API errors")

	before := len(j.outside.mail(bob))
	j.dailyEmail()

	if n := len(j.outside.mail(bob)); n != before {
		t.Errorf("the daily email went to someone who left: %d mails, %d before", n, before)
	}

	ada.open("/app/channels").formOfRow(bob, "/delete").press("").confirm().lacks(bob)
	ada.row(ops)
}
