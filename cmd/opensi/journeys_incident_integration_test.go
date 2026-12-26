//go:build integration

package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
)

const (
	slackURL   = "https://hooks.slack.com/services/T000/B000/slacksecret"
	discordURL = "https://discord.com/api/webhooks/42/discordsecret"
	chatURL    = "https://chat.googleapis.com/v1/spaces/AAAA/messages?key=k&token=chatsecret"
	hookHost   = "hooks.acme.example"
	hookURL    = "https://" + hookHost + "/opensi"
)

// signedBy checks a webhook against the rule on /docs/api, computed here and
// not with the app's own code: sha256= and the hex HMAC-SHA256, under the
// secret the page showed, of the timestamp, a dot and the body.
func signedBy(t *testing.T, g got, secret string, now time.Time) {
	t.Helper()

	ts := g.Header.Get("X-OpenSI-Timestamp")
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "." + g.Body))

	if want := "sha256=" + hex.EncodeToString(m.Sum(nil)); g.Header.Get("X-OpenSI-Signature") != want {
		t.Errorf("signature %q, want %q", g.Header.Get("X-OpenSI-Signature"), want)
	}

	if sec, err := strconv.ParseInt(ts, 10, 64); err != nil || now.Sub(time.Unix(sec, 0)).Abs() > 5*time.Minute {
		t.Errorf("timestamp %q is not about %s", ts, now)
	}
}

// addHook adds a signed webhook and returns the secret the page shows once.
func (j *journey) addHook(b *browser, target string) string {
	j.t.Helper()

	j.addChannel(b, "webhook", target).sees("Webhook signing secret. Copy it now: it is not shown again.")

	secret := b.part("reveal-value")
	if len(secret) < 32 {
		j.t.Fatalf("the signing secret is %q", secret)
	}

	b.open("/app/channels").lacks(secret)

	return secret
}

// only is the one request a fake received.
func only(t *testing.T, name string, all []got) got {
	t.Helper()

	if len(all) != 1 {
		t.Fatalf("%s got %d requests, want 1: %+v", name, len(all), all)
	}

	return all[0]
}

// An outage reaches every kind of channel of a Free team and of a Pro team,
// each in the form its receiver reads, once; so does the recovery. Free's
// email waits for the day's digest, Pro's goes out at once.
func TestJourneyAnIncidentReachesEveryChannel(t *testing.T) {
	j := startJourney(t)
	o := j.outside
	o.host(hookHost)

	free := j.signUp("free@acme.example")
	j.addAlert(free, "openai")
	j.addChannel(free, "slack", slackURL)
	j.addChannel(free, "discord", discordURL)
	j.addChannel(free, "webhook", chatURL)
	secret := j.addHook(free, hookURL)

	pro := j.signUp("pro@acme.example")
	j.setPlan("pro@acme.example", account.Pro)
	j.addAlert(pro, "openai").sees("We email you when a service you pick has a problem, and again when it is over.")

	// Someone who watches something else hears nothing.
	other := j.signUp("other@acme.example")
	j.setPlan("other@acme.example", account.Pro)
	j.addAlert(other, "anthropic")

	mails := func(to string) []letter {
		var out []letter
		for _, m := range o.mail(to) {
			if !strings.Contains(m.Subject, "sign-in link") {
				out = append(out, m)
			}
		}

		return out
	}

	const title = "Elevated error rates on the API"

	j.outage("openai", title)

	page := j.base + "/incidents/"

	slack := only(t, "Slack", o.host("hooks.slack.com").all())
	if text, _ := slack.JSON(t)["text"].(string); !strings.Contains(text, "*OpenAI: Major outage*") || !strings.Contains(text, title) || !strings.Contains(text, page) {
		t.Errorf("Slack reads %q", text)
	}

	discord := only(t, "Discord", o.host("discord.com").all())
	if text, _ := discord.JSON(t)["content"].(string); !strings.Contains(text, "**OpenAI: Major outage**") || !strings.Contains(text, title) || !strings.Contains(text, page) {
		t.Errorf("Discord reads %q", text)
	}

	if discord.JSON(t)["allowed_mentions"] == nil {
		t.Error("a Discord message could ping people")
	}

	chat := only(t, "Google Chat", o.host("chat.googleapis.com").all())
	if text, _ := chat.JSON(t)["text"].(string); !strings.Contains(text, "OpenAI: Major outage") || !strings.Contains(text, page) {
		t.Errorf("Google Chat reads %q", text)
	}

	if chat.Header.Get("X-OpenSI-Signature") != "" {
		t.Error("Google Chat was sent a signature it cannot use")
	}

	hook := only(t, "the webhook", o.host(hookHost).all())
	signedBy(t, hook, secret, j.clock())

	ev := hook.JSON(t)
	inc, _ := ev["incident"].(map[string]any)

	if ev["event"] != "incident.opened" || inc["service"] != "openai" || inc["severity"] == nil || inc["resolved_at"] != nil {
		t.Errorf("the webhook reads %s", hook.Body)
	}

	// The page the alert links to is there and says the same.
	id, _ := inc["id"].(string)
	pro.open("/incidents/"+id).answered(http.StatusOK).sees("OpenAI", title)

	if got := mails("pro@acme.example"); len(got) != 1 || got[0].Subject != "OpenAI: Major outage" ||
		!strings.Contains(got[0].Text, title) || !strings.Contains(got[0].Text, page+id) || !strings.Contains(got[0].HTML, page+id) {
		t.Errorf("Pro's email = %+v", got)
	}

	if got := mails("free@acme.example"); len(got) != 0 {
		t.Errorf("Free was mailed at once: %+v", got)
	}

	free.open("/app/channels")
	if row := free.row("free@acme.example"); !strings.Contains(row, "Waiting for the daily email") {
		t.Errorf("Free's email channel reads %q", row)
	}

	for _, kind := range []string{"Slack", "Discord", "Google Chat", "Webhook"} {
		if row := free.row(kind); !strings.Contains(row, "Delivered 22 Dec 12:") {
			t.Errorf("the %s channel reads %q", kind, row)
		}
	}

	free.open("/app").sees("With a problem now 1 of 1")

	// More readings of the same outage are not more alerts.
	j.reads("openai", "major", title, 3)

	if n := len(o.host("hooks.slack.com").all()); n != 1 {
		t.Errorf("Slack got %d messages for one outage", n)
	}

	for _, h := range []string{"hooks.slack.com", "discord.com", "chat.googleapis.com", hookHost} {
		o.host(h).forget()
	}

	j.recover("openai")

	for h, want := range map[string]string{
		"hooks.slack.com": "Resolved: OpenAI", "discord.com": "Resolved: OpenAI", "chat.googleapis.com": "Resolved: OpenAI", hookHost: `"event":"incident.resolved"`,
	} {
		if g := only(t, h, o.host(h).all()); !strings.Contains(g.Body, want) {
			t.Errorf("%s got %s on the recovery, want %q", h, g.Body, want)
		}
	}

	closed := o.host(hookHost).all()[0]
	signedBy(t, closed, secret, j.clock())

	if inc, _ := closed.JSON(t)["incident"].(map[string]any); inc["id"] != id || inc["resolved_at"] == nil {
		t.Errorf("the recovery's webhook reads %s, want incident %s with its end", closed.Body, id)
	}

	if got := mails("pro@acme.example"); len(got) != 2 || !strings.HasPrefix(got[1].Subject, "Resolved: OpenAI") || !strings.Contains(got[1].Text, "OpenAI’s status page no longer lists the incident “"+title+"” as open.") {
		t.Errorf("Pro's emails after the recovery = %+v", got)
	}

	// The day's digest: both in one mail, once.
	j.dailyEmail()
	j.dailyEmail()

	got := mails("free@acme.example")
	if len(got) != 1 || got[0].Subject != "2 new alerts: OpenAI" ||
		!strings.Contains(got[0].Text, "OpenAI: Major outage") || !strings.Contains(got[0].Text, "Resolved: OpenAI") || !strings.Contains(got[0].Text, page+id) {
		t.Fatalf("Free's digest = %+v", got)
	}

	if n := len(mails("pro@acme.example")); n != 2 {
		t.Errorf("Pro has %d alert mails after the digest, want 2", n)
	}

	if got := mails("other@acme.example"); len(got) != 0 {
		t.Errorf("a team that watches Anthropic was told of OpenAI: %+v", got)
	}

	free.open("/app/channels")
	if row := free.row("free@acme.example"); !strings.Contains(row, "Delivered 22 Dec 12:") {
		t.Errorf("after the digest Free's email channel reads %q", row)
	}
}

// A receiver that fails is tried twice, shown as failed with the reason, and
// does not keep the others from hearing it. One that refuses the message is
// not asked again.
func TestJourneyAReceiverThatFails(t *testing.T) {
	j := startJourney(t)
	o := j.outside

	b := j.signUp("ada@acme.example")
	j.addAlert(b, "openai")
	j.addHook(b, hookURLOn(o))
	j.addChannel(b, "slack", slackURL)
	j.addChannel(b, "discord", discordURL)

	hook, slack, discord := o.host(hookHost), o.host("hooks.slack.com"), o.host("discord.com")

	hook.answers(always(http.StatusServiceUnavailable, "try later"))
	slack.answers(always(http.StatusNotFound, "no_service"))

	j.outage("openai", "API errors")

	if n := len(hook.all()); n != 2 {
		t.Errorf("a receiver that answers 503 was asked %d times, want 2", n)
	}

	if n := len(slack.all()); n != 1 {
		t.Errorf("a Slack hook that is gone was asked %d times, want 1", n)
	}

	if n := len(discord.all()); n != 1 {
		t.Errorf("Discord got %d messages beside the failing ones, want 1", n)
	}

	b.open("/app/channels")

	for kind, why := range map[string]string{"Webhook": hookHost + " answered with an error (503).", "Slack": "hooks.slack.com no longer knows this address (404). Add the channel again."} {
		if row := b.row(kind); !strings.Contains(row, "Failed 22 Dec 12:") || !strings.Contains(row, why) {
			t.Errorf("the %s channel reads %q, want Failed and %q", kind, row, why)
		}
	}

	b.lacks("slacksecret")

	// Back in order: a host that refuses the connection once and then takes
	// it gets the recovery, on the second try.
	hook.forget()

	tries := 0
	hook.answers(func(got) (int, string) {
		if tries++; tries == 1 {
			return http.StatusBadGateway, ""
		}

		return http.StatusOK, ""
	})
	slack.refuse(true)

	j.recover("openai")

	if all := hook.all(); len(all) != 2 || all[0].Body != all[1].Body || !strings.Contains(all[1].Body, `"event":"incident.resolved"`) {
		t.Errorf("the second try of the recovery = %+v", all)
	}

	b.open("/app/channels")

	if row := b.row("Webhook"); !strings.Contains(row, "Delivered") || strings.Contains(row, "503") {
		t.Errorf("after the recovery the webhook reads %q", row)
	}

	if row := b.row("Slack"); !strings.Contains(row, "Failed") || !strings.Contains(row, "hooks.slack.com refused the connection") {
		t.Errorf("a Slack that refuses connections reads %q", row)
	}
}

func hookURLOn(o *outside) string {
	o.host(hookHost)

	return hookURL
}

// An alert added while the service is already down tells the team now.
func TestJourneyAnAlertAddedDuringAnOutage(t *testing.T) {
	j := startJourney(t)
	b := j.signUp("ada@acme.example")
	j.addChannel(b, "slack", slackURL)

	j.outage("openai", "API errors")

	if n := len(j.outside.host("hooks.slack.com").all()); n != 0 {
		t.Fatalf("Slack got %d messages before there was an alert", n)
	}

	j.addAlert(b, "openai")

	g := only(t, "Slack", j.outside.host("hooks.slack.com").all())
	if !strings.Contains(g.Body, "OpenAI: Major outage, already in progress") {
		t.Errorf("Slack reads %s", g.Body)
	}

	j.outside.host("hooks.slack.com").forget()
	j.recover("openai")

	if g := only(t, "Slack", j.outside.host("hooks.slack.com").all()); !strings.Contains(g.Body, "Resolved: OpenAI") {
		t.Errorf("Slack reads %s on the recovery", g.Body)
	}
}

// An alert that is put back, or that now tells of more, during an outage
// tells the channels that have not heard of it, and none of them twice.
func TestJourneyAnAlertChangedDuringAnOutage(t *testing.T) {
	j := startJourney(t)
	slack, discord := j.outside.host("hooks.slack.com"), j.outside.host("discord.com")

	b := j.signUp("ada@acme.example")
	j.addChannel(b, "slack", slackURL)
	j.addAlert(b, "openai")

	edit := func() *form {
		b.open("/app/alerts?edit=" + j.id(`SELECT id FROM alert_rules`))

		return b.form("/app/alerts/" + j.id(`SELECT id FROM alert_rules`))
	}

	put := func() {
		b.open("/app/alerts").formOfRow("OpenAI", "/delete").press("").confirm()
		b.form("/app/alerts/undo").press("Undo").sees("1 alert put back.")
		j.settle()
	}

	// Told as it opened: putting the alert back is no news.
	j.outage("openai", "API errors")
	only(t, "Slack", slack.all())
	put()
	only(t, "Slack", slack.all())

	// Discord is added to the team, and hears of it once the alert is put
	// back; again, it does not.
	j.addChannel(b, "discord", discordURL)
	put()
	put()

	if g := only(t, "Discord", discord.all()); !strings.Contains(g.Body, "already in progress") {
		t.Errorf("Discord reads %s", g.Body)
	}

	only(t, "Slack", slack.all())
	j.recover("openai")

	// Removed while a second outage opens, and put back: both hear of it.
	slack.forget()
	discord.forget()
	b.open("/app/alerts").formOfRow("OpenAI", "/delete").press("").confirm()

	undo := b.form("/app/alerts/undo")

	j.outage("openai", "API errors again")

	if n := len(slack.all()) + len(discord.all()); n != 0 {
		t.Fatalf("%d messages with no alert", n)
	}

	undo.press("Undo")
	j.settle()
	only(t, "Slack", slack.all())
	only(t, "Discord", discord.all())

	// Changing it back and forth says nothing more.
	edit().fill("min_severity", "major-outage").press("Save")
	edit().fill("min_severity", "degraded").press("Save")
	j.settle()
	only(t, "Slack", slack.all())
	only(t, "Discord", discord.all())
}
