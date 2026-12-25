//go:build integration

package main

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
)

const (
	slackRoomA = "https://hooks.slack.com/services/T000/B001/secretroomaaaa"
	slackRoomB = "https://hooks.slack.com/services/T000/B002/secretroombbbb"
)

// id is one ID as a form carries it.
func (j *journey) id(q string, args ...any) string { return strconv.Itoa(j.count(q, args...)) }

// roomsAsked are the Slack rooms a fake Slack was asked to post to, in order
// of their addresses, once each.
func roomsAsked(j *journey) []string {
	out := []string{}

	for _, g := range j.outside.host("hooks.slack.com").all() {
		if !slices.Contains(out, g.Path) {
			out = append(out, g.Path)
		}
	}

	slices.Sort(out)

	return out
}

// Two named Slack rooms, one alert for each and one for both: every message
// goes where its alert was sent to go, also after the choice is changed and
// after a channel is gone.
func TestJourneyEachAlertGoesWhereItIsSent(t *testing.T) {
	j := startJourney(t)
	slack := j.outside.host("hooks.slack.com")

	b := j.signUp("ada@acme.example")

	named := func(name, target string) *browser {
		return b.open("/app/channels").form("/app/channels").fill("kind", "slack").fill("url", target).fill("name", name).press("Add channel")
	}

	named("Payments", slackRoomA).answered(http.StatusOK).sees("Channel added.", "Payments")

	// With one channel there is nothing to choose, so nothing is asked.
	if b.open("/app/alerts").form("/app/alerts", "Cancel").offers("to", "some") {
		t.Error("one channel, and the form asks which")
	}

	named("payments", slackRoomB).answered(http.StatusBadRequest).sees("You already have a channel with that name.")
	named("", slackRoomB).answered(http.StatusOK).sees("Channel added.")

	b.open("/app/channels").follow("Rename the Slack channel").form("/app/channels/"+j.id(`SELECT id FROM alert_channels WHERE name = ''`)).
		fill("name", "On call").press("Save").at("/app/channels").sees("Channel renamed.", "On call")

	onCall := j.id(`SELECT id FROM alert_channels WHERE name = 'On call'`)
	payments := j.id(`SELECT id FROM alert_channels WHERE name = 'Payments'`)

	// One alert for one room, chosen as it is added; one for both.
	b.open("/app/alerts").form("/app/alerts", "Cancel").fill("service", "openai").fill("to", "some").fill("channel", onCall).press("Add alert").
		answered(http.StatusOK)
	j.addAlert(b, "anthropic")

	if row := b.open("/app/alerts").row("OpenAI"); !strings.Contains(row, "On call") || strings.Contains(row, "Every channel") {
		t.Errorf("the OpenAI alert reads %q", row)
	}

	if row := b.row("Anthropic"); !strings.Contains(row, "Every channel") {
		t.Errorf("the Anthropic alert reads %q", row)
	}

	j.outage("openai", "API errors")

	if got := roomsAsked(j); !sameTail(got, "bbbb") {
		t.Errorf("the OpenAI outage went to %v, want On call alone", got)
	}

	slack.forget()
	j.outage("anthropic", "API errors")

	if got := roomsAsked(j); !sameTail(got, "aaaa", "bbbb") {
		t.Errorf("the Anthropic outage went to %v, want both rooms", got)
	}

	// Edited while the outage is on: the recovery goes to the other room.
	slack.forget()

	rule := j.id(`SELECT id FROM alert_rules WHERE JSON_LENGTH(channel_ids) = 1`)
	edit := b.open("/app/alerts").follow("Edit the status alert for OpenAI").form("/app/alerts/" + rule)

	if got := edit.ticked("channel"); !slices.Equal(got, []string{onCall}) {
		t.Errorf("the panel has %v ticked, want %s", got, onCall)
	}

	// Nothing picked is refused, and says why.
	edit.fill("to", "some").fill("channel").press("Save").answered(http.StatusBadRequest).sees("Pick at least one channel")
	b.form("/app/alerts/"+rule).fill("to", "some").fill("channel", payments).fill("min_severity", "major-outage").press("Save").
		at("/app/alerts").sees("Alert changed.")

	if row := b.row("OpenAI"); !strings.Contains(row, "Payments") || !strings.Contains(row, "Major outage only") {
		t.Errorf("after the edit the alert reads %q", row)
	}

	j.recover("openai")

	if got := roomsAsked(j); !sameTail(got, "aaaa") {
		t.Errorf("the recovery went to %v, want Payments alone", got)
	}

	// The only room of an alert goes: the question and the list say so, and
	// nothing is sent anywhere else instead.
	b.open("/app/channels").formOfRow("Payments", "/delete").press("").
		sees("1 alert goes only there: it will be sent nowhere until you choose another channel for it.").confirm().sees("Channel removed.")

	if row := b.open("/app/alerts").row("OpenAI"); !strings.Contains(row, "Nowhere") {
		t.Errorf("an alert with no channel left reads %q", row)
	}

	slack.forget()
	j.wait(2 * time.Hour)
	j.outage("openai", "API errors again")

	if got := roomsAsked(j); len(got) != 0 {
		t.Errorf("an alert with no channel left went to %v", got)
	}
}

// sameTail reports whether the addresses asked end like the ones wanted.
func sameTail(got []string, want ...string) bool {
	return slices.EqualFunc(got, want, func(g, w string) bool { return strings.HasSuffix(g, w) })
}

// A removal is taken back within ten minutes: one alert, several at once, a
// channel with the alerts that chose it. Later, or a second time, it is not.
func TestJourneyARemovalIsTakenBack(t *testing.T) {
	j := startJourney(t)
	b := j.signUp("ada@acme.example")

	j.addChannel(b, "slack", slackRoomA)
	j.addAlert(b, "openai", "anthropic")

	b.open("/app/alerts").formOfRow("OpenAI", "/delete").press("").sees("You can undo this for 10 minutes.").confirm().sees("Alert removed.")

	if b.rowNode("OpenAI") != nil {
		t.Fatal("the alert is still listed")
	}

	removed := b.url.String()

	b.form("/app/alerts/undo").press("Undo").at("/app/alerts").sees("1 alert put back.")

	if row := b.row("OpenAI"); !strings.Contains(row, "Any problem") {
		t.Errorf("the alert is back as %q", row)
	}

	b.open(removed).lacks("Undo")

	// Several at once.
	ids := b.open("/app/alerts").form("/app/alerts/bulk")
	ids.fill("id", j.id(`SELECT MIN(id) FROM alert_rules`), j.id(`SELECT MAX(id) FROM alert_rules`)).press("Remove selected").confirm().sees("2 alerts removed.", "No alerts yet")
	b.form("/app/alerts/undo").press("Undo").sees("2 alerts put back.")

	if n := j.count(`SELECT COUNT(*) FROM alert_rules`); n != 2 {
		t.Fatalf("%d alerts after the undo, want 2", n)
	}

	// A channel, and the alerts reach it again.
	b.open("/app/channels").formOfRow("Slack", "/delete").press("").confirm().sees("Channel removed.")
	b.form("/app/channels/undo").press("Undo").at("/app/channels").sees("Channel put back.")

	j.outage("openai", "API errors")

	if got := roomsAsked(j); !sameTail(got, "aaaa") {
		t.Errorf("the channel that was put back got %v", got)
	}

	// Eleven minutes later it is over, and nothing of it is kept.
	b.open("/app/alerts").formOfRow("OpenAI", "/delete").press("").confirm()

	late := b.form("/app/alerts/undo")

	j.wait(11 * time.Minute)
	late.press("Undo").answered(http.StatusNotFound).sees("That can no longer be undone.")
	j.minute()

	if n := j.count(`SELECT COUNT(*) FROM removed_items`); n != 0 {
		t.Errorf("%d removals kept after their ten minutes", n)
	}
}

// What was sent is listed with how it went. One that failed is sent again
// from there: it arrives, says so, and is then listed as delivered.
func TestJourneyTheHistoryAndSendingAgain(t *testing.T) {
	j := startJourney(t)
	slack := j.outside.host("hooks.slack.com")

	b := j.signUp("ada@acme.example")
	b.open("/app/history").sees("Nothing sent yet")

	j.addAlert(b, "openai") // adds her email
	b.open("/app/channels").form("/app/channels").fill("kind", "slack").fill("url", slackRoomA).fill("name", "Payments").press("Add channel")
	secret := j.addHook(b, hookURLOn(j.outside))

	slack.answers(always(http.StatusInternalServerError, "down"))
	j.outage("openai", "API errors")

	hook := only(t, "the webhook", j.outside.host(hookHost).all())

	row := b.open("/app/history").row("Payments")
	for _, w := range []string{"OpenAI", "Failed", "endpoint answered 500 (hooks.slack.com)", "22 Dec 12:"} {
		if !strings.Contains(row, w) {
			t.Errorf("the failed alert reads %q, without %q", row, w)
		}
	}

	if row := b.row("ada@acme.example"); !strings.Contains(row, "Waiting for the daily email") {
		t.Errorf("Free's email reads %q", row)
	}

	if row := b.row("Webhook"); !strings.Contains(row, "Delivered") || strings.Contains(row, "Send again") {
		t.Errorf("the webhook's alert reads %q", row)
	}

	b.lacks("secretroom")

	// Still down: it says why, and can be tried again.
	b.formOfRow("Payments", "/retry").press("Send again").answered(http.StatusBadRequest).sees("It still did not go through: endpoint answered 500")

	slack.answers(always(http.StatusOK, "ok"))
	slack.forget()

	// Not again within the minute.
	b.open("/app/history").formOfRow("Payments", "/retry").press("Send again").answered(http.StatusTooManyRequests).sees("You sent this alert again less than a minute ago.")

	if n := len(slack.all()); n != 0 {
		t.Errorf("sent %d times within the minute", n)
	}

	j.wait(time.Minute)

	// From the filtered list, which stays filtered.
	b.open("/app/history?result=failed").lacks("Delivered")
	b.formOfRow("Payments", "/retry").press("Send again").at("/app/history").sees("Sent. It should be in your channel now.", "No sent alert matches.")

	if got := only(t, "Slack", slack.all()); !strings.Contains(got.Body, "Sent again. We first tried to send this alert on 22 Dec") || !strings.Contains(got.Body, "Major outage") {
		t.Errorf("the second message reads %s", got.Body)
	}

	if row := b.open("/app/history").row("Payments"); !strings.Contains(row, "Delivered") || strings.Contains(row, "Send again") {
		t.Errorf("after it arrived it reads %q", row)
	}

	if n := j.count(`SELECT COUNT(*) FROM alert_messages`); n != 0 {
		t.Errorf("the text of %d alerts is kept after they arrived", n)
	}

	// A webhook sent again has the body of the first try, signed anew.
	failing := j.outside.host(hookHost)
	failing.answers(always(http.StatusBadRequest, ""))
	failing.forget()
	j.recover("openai")

	first := only(t, "the webhook", failing.all())

	failing.answers(always(http.StatusOK, ""))
	failing.forget()
	j.wait(10 * time.Minute)
	b.open("/app/history?result=failed").formOfRow("Webhook", "/retry").press("Send again").sees("Sent. It should be in your channel now.")

	again := only(t, "the webhook", failing.all())
	if again.Body != first.Body || again.Body == hook.Body {
		t.Errorf("the body changed: %s, then %s", first.Body, again.Body)
	}

	signedBy(t, again, secret, j.clock())

	// Too old: the text is gone, and so is the button.
	slack.answers(always(http.StatusNotFound, ""))
	j.wait(time.Hour)
	j.outage("openai", "API errors again")
	b.open("/app/history?result=failed").sees("Send again")
	j.wait(account.UndoFor + 73*time.Hour)
	j.minute()
	b.open("/app/history?result=failed").sees("Payments").lacks("Send again")
}
