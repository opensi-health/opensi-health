//go:build integration

package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// A new account adds its first alert: the email channel comes with it, and
// the plan's limit is said before, at and past it.
func TestJourneyTheFirstAlert(t *testing.T) {
	j := startJourney(t)
	b := j.signUp("ada@acme.example")

	b.sees("Popular services", "Get your first alert", "0 of 3")
	b.open("/app/alerts").sees("No alerts yet", "Pick the services your app needs, up to 3.",
		"Once a day we email ada@acme.example what happened at the services you pick.")

	b.form("/app/alerts", "Cancel").fill("service", "openai").press("Add alert").
		at("/app/alerts?msg=alert_added").sees("Alert added.", "You can add 2 more on Free.")

	if row := b.row("OpenAI"); !strings.Contains(row, "Any problem") {
		t.Errorf("the alert reads %q", row)
	}

	// The panel offers what has no alert yet.
	if f := b.form("/app/alerts", "Cancel"); f.offers("service", "openai") || !f.offers("service", "anthropic") {
		t.Error("the panel offers OpenAI again, or not Anthropic")
	}

	b.open("/app/channels")
	if row := b.row("ada@acme.example"); !strings.Contains(row, "Email") || !strings.Contains(row, "Nothing sent yet") {
		t.Errorf("the email channel reads %q", row)
	}

	b.open("/app").sees("See an alert arrive", "1 of 3").row("OpenAI")

	// Two more fit. Three do not: nothing is added, and the panel stays open
	// with the picks and the switch as they were.
	pick := []string{"anthropic", "cursor", "openrouter"}

	b.open("/app/alerts").form("/app/alerts", "Cancel").fill("service", pick...).fill("serious", "1").press("Add alert").
		answered(http.StatusForbidden).sees("Free covers alerts for 3 services. You can add 2 more services. Pro has no limit.")

	refused := b.form("/app/alerts", "Cancel")

	got := refused.ticked("service")
	slices.Sort(got)

	if !slices.Equal(got, pick) || len(refused.ticked("serious")) != 1 {
		t.Errorf("after the refusal the panel has %v ticked, serious %v; want %v", got, refused.ticked("serious"), pick)
	}

	if n := j.count(`SELECT COUNT(*) FROM alert_rules`); n != 1 {
		t.Fatalf("%d alerts after a refused pick, want 1", n)
	}

	// One pick fewer, from the same page.
	refused.fill("service", pick[:2]...).press("Add alert").at("/app/alerts?msg=alerts_added").
		sees("Alerts added.", "Your alerts cover 3 of 3 services. Pro has no limit.")

	if row := b.row("Cursor"); !strings.Contains(row, "Partial outage or worse") {
		t.Errorf("an alert for serious problems reads %q", row)
	}

	b.forge("/app/alerts", map[string][]string{"service": {"openrouter"}}).answered(http.StatusForbidden).
		sees("Free covers alerts for 3 services. Remove one to add another. Pro has no limit.")

	// Nothing picked is refused in words too, and adds no second channel.
	b.forge("/app/alerts", nil).answered(http.StatusBadRequest).sees("Pick a service to be alerted about.")

	if n := j.count(`SELECT COUNT(*) FROM alert_channels`); n != 1 {
		t.Errorf("%d channels, want the one email channel", n)
	}

	// Removing one asks first, and gives its place back.
	b.open("/app/alerts").formOfRow("Cursor", "/delete").press("").sees("Remove your alert for Cursor?", "We stop telling you about its problems.")

	if n := j.count(`SELECT COUNT(*) FROM alert_rules`); n != 3 {
		t.Fatalf("asking removed an alert: %d left", n)
	}

	b.confirm().at("/app/alerts").sees("Alert removed.", "You can add 1 more on Free.")
	b.form("/app/alerts", "Cancel").fill("service", "openrouter").press("Add alert").sees("Alert added.").row("OpenRouter")

	// Another account sees none of it.
	other := j.signUp("bob@else.example")
	other.open("/app/alerts").sees("No alerts yet")
	other.open("/app/channels").sees("No channels yet").lacks("ada@acme.example")
}

// What a channel's form refuses, and what it takes: each kind by its own
// address, no address inside our network, and a test that arrives.
func TestJourneyChannels(t *testing.T) {
	j := startJourney(t)
	b := j.signUp("ada@acme.example")

	j.outside.host("hooks.acme.example")
	j.outside.private("inside.acme.example", "10.0.0.7")

	add := func(kind, target string) *browser {
		return b.open("/app/channels").form("/app/channels").fill("kind", kind).fill("url", target).press("Add channel")
	}

	for _, c := range []struct{ kind, url, why string }{
		{"webhook", "https://inside.acme.example/hook", "We can’t reach that address: it is on a private network."},
		{"webhook", "https://169.254.169.254/latest", "We can’t reach that address: it is on a private network."},
		{"webhook", "http://hooks.acme.example/hook", "The address has to start with https://."},
		{"webhook", "https://nowhere.acme.example/hook", "We can’t find nowhere.acme.example."},
		{"slack", "https://hooks.acme.example/T1", "A Slack channel needs an incoming-webhook URL from hooks.slack.com."},
		{"discord", "https://discord.com/channels/1", "A Discord channel needs a webhook URL from discord.com/api/webhooks/."},
	} {
		add(c.kind, c.url).answered(http.StatusBadRequest).at("/app/channels").sees(c.why)
	}

	if n := j.count(`SELECT COUNT(*) FROM alert_channels`); n != 0 {
		t.Fatalf("%d channels stored from refused forms", n)
	}

	const slack = "https://hooks.slack.com/services/T000/B000/secretpartabcd"

	add("slack", slack).answered(http.StatusOK).sees("Channel added.").lacks("secretpart")
	add("slack", slack).answered(http.StatusBadRequest).sees("You already have that channel.")

	b.open("/app/channels").formOfRow("Slack", "/test").press("Send test").at("/app/channels?msg=channel_tested").sees("Sent. Look in your channel.")

	sent := j.outside.host("hooks.slack.com").all()
	if len(sent) != 1 || sent[0].Path != "/services/T000/B000/secretpartabcd" || !strings.Contains(sent[0].JSON(t)["text"].(string), "Your test alert arrived") {
		t.Fatalf("Slack got %+v", sent)
	}

	if row := b.row("Slack"); !strings.Contains(row, "Delivered 22 Dec 12:00 UTC") {
		t.Errorf("after the test the channel reads %q", row)
	}

	// A second test in the same minute is not sent.
	b.formOfRow("Slack", "/test").press("Send test").answered(http.StatusTooManyRequests).sees("Wait a minute and try again.")

	b.open("/app/channels").formOfRow("Slack", "/delete").press("").sees("Stop sending alerts to Slack").confirm().
		sees("Channel removed.", "No channels yet")
}

// "Get started", from a new account to an alert in the inbox: two presses, on
// the pages themselves. Each step is done once the account says so.
func TestJourneyGetStarted(t *testing.T) {
	j := startJourney(t)
	b := j.signUp("ada@acme.example")

	b.at("/app").sees("Popular services", "What an alert looks like", "Get your first alert", "0 of 3")

	b.form("/app/start/services").press("Alert me").at("/app?msg=guide_services").
		sees("Alert on.", "Your alerts", "See an alert arrive", "ada@acme.example", "On Free, email comes once a day", "1 of 3")

	if n := j.count(`SELECT COUNT(*) FROM alert_rules`); n != 1 {
		t.Fatalf("%d alerts, want 1", n)
	}

	b.open("/app/channels").form("/app/start/test").press("Send a test").at("/app/channels?msg=mail_tested").sees("Look in your inbox", "Ask from your AI app or code", "2 of 3")

	tests := 0

	for _, l := range j.outside.mail("ada@acme.example") {
		if strings.Contains(strings.ToLower(l.Subject), "test") {
			tests++
		}
	}

	if tests != 1 {
		t.Errorf("%d test alerts are in the inbox, want 1", tests)
	}

	// Closed, it stays away until it is asked for.
	b.form("/app/start/close", "Close Get started").press("").at("/app/channels").lacks("Ask from your AI app or code").open("/app").lacks("Ask from your AI app or code").
		open("/start").at("/app").sees("Ask from your AI app or code", "2 of 3")
}
