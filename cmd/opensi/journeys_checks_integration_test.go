//go:build integration

package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
)

// what a customer's provider answers a check with.
const modelAnswer = "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"OK\"}}]}\n\n" +
	"data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"

// A check we run with the customer's key: the key reaches their provider and
// nobody else, three failures in a row are one alert, and so is the recovery.
func TestJourneyACheckWeRun(t *testing.T) {
	j := startJourney(t)
	o := j.outside

	// An auth error from before the release that began to make these calls was
	// never a real call's (keyChecksSince).
	j.wait(7 * 24 * time.Hour)

	b := j.signUp("ada@acme.example")
	j.setPlan("ada@acme.example", account.Pro)
	j.addChannel(b, "slack", slackURL)

	provider, slack := o.host("llm.acme.example"), o.host("hooks.slack.com")
	provider.answers(always(http.StatusOK, modelAnswer))
	o.private("inside.acme.example", "192.168.1.4")

	add := func(base string) *browser {
		return b.open("/app/checks").form("/app/probes").fill("name", "Chat in production").fill("kind", "llm.openai").fill("model", "acme-small").
			fill("base_url", base).fill("key", "sk-acme-secret").fill("every_s", "60").press("Add check")
	}

	add("https://inside.acme.example/v1").answered(http.StatusBadRequest).sees("The URL was refused: address is not on the public internet.").lacks("sk-acme-secret")
	add("https://llm.acme.example/v1").sees("Check added.").row("Chat in production", "Not checked yet")

	j.minute()

	g := only(t, "the provider", provider.all())
	if g.Path != "/v1/chat/completions" || g.Header.Get("Authorization") != "Bearer sk-acme-secret" || !strings.Contains(g.Body, `"model":"acme-small"`) {
		t.Errorf("the provider was called with %+v", g)
	}

	b.open("/app/checks").lacks("sk-acme-secret").row("Chat in production", "Operational")

	// The key is revoked at the provider.
	provider.answers(always(http.StatusUnauthorized, `{"error":{"message":"Incorrect API key provided"}}`))

	for n, want := range []int{0, 0, 1, 1} {
		j.minute()

		if got := len(slack.all()); got != want {
			t.Fatalf("after %d failures Slack has %d messages, want %d", n+1, got, want)
		}
	}

	if text := slack.all()[0].Body; !strings.Contains(text, "Your check \\\"Chat in production\\\" is failing") || !strings.Contains(text, "the provider refused your key") || strings.Contains(text, "sk-acme") {
		t.Errorf("Slack reads %s", text)
	}

	b.open("/app/checks").row("Chat in production", "auth error")
	slack.forget()
	provider.answers(always(http.StatusOK, modelAnswer))
	j.minute()
	j.minute()

	if text := only(t, "Slack", slack.all()).Body; !strings.Contains(text, "Recovered: your check") {
		t.Errorf("Slack reads %s", text)
	}

	// Removed, it is not run again.
	b.open("/app/checks").formOfRow("Chat in production", "/delete").press("").confirm().sees("Check removed.").lacks("Chat in production")
	provider.forget()
	j.minute()

	if n := len(provider.all()); n != 0 {
		t.Errorf("a removed check ran %d times", n)
	}
}
