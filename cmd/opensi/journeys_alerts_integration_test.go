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

	b.sees("Get set up", "0 of 3 done", "0 of 3")
	b.follow("Add alert").at("/app/alerts").sees("No alerts yet", "Pick up to 3 services you depend on.",
		"Your first alert adds your sign-in email.", "We email you one digest a day")

	b.form("/app/alerts", "Cancel").fill("service", "openai").press("Add alert").
		at("/app/alerts?msg=alert_added").sees("Alert added.", "You can add 2 more on Free.")

	if row := b.row("OpenAI"); !strings.Contains(row, "Any problem") || !strings.Contains(row, "Status changes") {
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

	b.open("/app").sees("1 of 3 done").row("OpenAI")

	// Two more fit. Three do not: nothing is added, and the panel stays open
	// with the picks and the switch as they were.
	pick := []string{"anthropic", "cursor", "openrouter"}

	b.open("/app/alerts").form("/app/alerts", "Cancel").fill("service", pick...).fill("serious", "1").press("Add alert").
		answered(http.StatusForbidden).sees("The Free plan includes alerts for 3 services. You can add 2 more services. Upgrade to Pro for unlimited alerts.")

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
		sees("Alerts added.", "Your alerts cover 3 of 3 services.", "That is the Free limit.")

	if row := b.row("Cursor"); !strings.Contains(row, "Partial outage or worse") {
		t.Errorf("an alert for serious problems reads %q", row)
	}

	b.form("/app/alerts", "Cancel").fill("service", "openrouter").press("Add alert").answered(http.StatusForbidden).
		sees("The Free plan includes alerts for 3 services. Upgrade to Pro for unlimited alerts.")

	// Nothing picked is refused in words too, and adds no second channel.
	b.open("/app/alerts").form("/app/alerts", "Cancel").press("Add alert").answered(http.StatusBadRequest).sees("Pick a service to be alerted about.")

	if n := j.count(`SELECT COUNT(*) FROM alert_channels`); n != 1 {
		t.Errorf("%d channels, want the one email channel", n)
	}

	// Removing one asks first, and gives its place back.
	b.open("/app/alerts").formOfRow("Cursor", "/delete").press("").sees("Remove the alert", "You will not be told about it any more.")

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
		{"webhook", "https://inside.acme.example/hook", "The URL was refused: address is not on the public internet."},
		{"webhook", "https://169.254.169.254/latest", "The URL was refused: address is not on the public internet."},
		{"webhook", "http://hooks.acme.example/hook", "the URL must start with https://"},
		{"webhook", "https://nowhere.acme.example/hook", "does not resolve"},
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
	if len(sent) != 1 || sent[0].Path != "/services/T000/B000/secretpartabcd" || !strings.Contains(sent[0].JSON(t)["text"].(string), "Test alert from OpenSI Health") {
		t.Fatalf("Slack got %+v", sent)
	}

	if row := b.row("Slack"); !strings.Contains(row, "Delivered 22 Dec 12:00 UTC") {
		t.Errorf("after the test the channel reads %q", row)
	}

	// A second test in the same minute is not sent.
	b.formOfRow("Slack", "/test").press("Send test").answered(http.StatusTooManyRequests).sees("Wait a minute and try again.")

	b.open("/app/channels").formOfRow("Slack", "/delete").press("").sees("Alerts stop going there.").confirm().
		sees("Channel removed.", "No channels yet")
}
