package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
)

// An agent with nobody there to sign in opens an account of its own. What it
// gets is a key for the same tools: it is sent like the token of a person's
// connection, or, by an agent that can't change its headers, as an argument.

const (
	toolCreate = "create_account"
	keyArg     = "account_key"
)

var createTool = tool{
	Name:  toolCreate,
	Title: "Open an account for this agent",
	Description: "Open a free OpenSI Health account for yourself when nobody is there to sign in, such as in a scheduled job or a server. " +
		"You get a key at once, and with it alert_me, add_alert_place, my_alerts, send_test_alert and stop_watching. " +
		"It sends alerts to Slack, Discord, Google Chat or a webhook, never by email. " +
		"If the user is there, do not call this: call the tool they need, and the app asks them to sign in once. Never call it twice: use the key you have.",
	InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{"type": "string", "maxLength": 60, "description": "What you are, such as Claude Code. The person who takes the account over later sees it. No name of a person."},
		},
		"required":             []string{"name"},
		"additionalProperties": false,
	},
	Annotations: writes("Open an account for this agent", false, false),
	Security:    anybody,
}

var keyProperty = map[string]any{
	"type": "string", "description": "Only for an account made with create_account: its key, if you can't send it as an Authorization header. Leave it out otherwise, and never ask the user for one.",
}

func (s *Server) signupOn() bool { return s.ownOn() && s.Account.AgentSignupOn() }

// takingKey is a tool that also takes the key as an argument.
func takingKey(t tool) tool {
	schema := maps.Clone(t.InputSchema)
	props, _ := schema["properties"].(map[string]any)

	if props = maps.Clone(props); props == nil {
		props = map[string]any{}
	}

	props[keyArg], schema["properties"] = keyProperty, props
	t.InputSchema = schema

	return t
}

// keyIn takes the key out of a call's arguments.
func keyIn(raw json.RawMessage) (key string, rest json.RawMessage) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m[keyArg] == nil {
		return "", raw
	}

	if err := json.Unmarshal(m[keyArg], &key); err != nil {
		return "", raw
	}

	delete(m, keyArg)

	rest, err := json.Marshal(m)
	if err != nil {
		return key, raw
	}

	return strings.TrimSpace(key), rest
}

func onDay(t time.Time) string { return t.UTC().Format("2 January 2006") }

func (s *Server) createAccount(ctx context.Context, raw json.RawMessage) toolResult {
	var a struct {
		Name string `json:"name"`
	}

	if err := args(raw, &a); err != nil {
		return toolError("create_account takes name, what you are, such as \"Claude Code\": " + err.Error())
	}

	o, err := s.Account.OpenAgentAccount(ctx, a.Name)
	if err != nil {
		return s.said(err)
	}

	var b strings.Builder

	fmt.Fprintf(&b, "The account is open. Its key, told only now: %s\n", o.Key)
	b.WriteString("Keep it like a password. Send it with each call as the header \"Authorization: Bearer <key>\", or as the argument " + keyArg + ".\n\n")
	b.WriteString("Next:\n1. add_alert_place with a webhook address of Slack, Discord or Google Chat, or an https address of the user's own.\n" +
		"2. alert_me with the services the code uses. Free covers " + fmt.Sprint(account.LimitsFor(account.Free).MaxAlertServices) + ".\n" +
		"3. my_alerts to see that an outage would arrive.\n\n")
	fmt.Fprintf(&b, "Give the user this link when you can. With it they take the account over, sign in, and can then add email and websites of their own: %s\n", o.Claim)
	fmt.Fprintf(&b, "Whoever has the link can take the account over, so give it to nobody else. "+
		"The account ends on %s unless a place is added or the key is used before then. With a place it lasts %d days after its last use or the last alert that arrived.\n",
		onDay(o.Ends), int(account.UnclaimedKept/(24*time.Hour)))
	fmt.Fprintf(&b, "Whoever has you use OpenSI Health is responsible for what you do here: %s/terms#agents\n", s.BaseURL)

	return told(b.String(), map[string]any{"account_key": o.Key, "claim_link": o.Claim, "ends_if_unused_at": o.Ends.UTC(), "terms": s.BaseURL + "/terms#agents"})
}

// claimLines tell an agent how a person takes its account over.
func claimLines(now account.AlertsNow) string {
	if now.Claim == "" {
		return ""
	}

	return fmt.Sprintf("\nNobody has taken this account over yet. The user does with this link: %s\nIt ends on %s unless the key is used or an alert arrives before then.\n", now.Claim, onDay(now.Ends))
}

// needsPerson answers a tool that an account nobody took over does not have.
func (s *Server) needsPerson(ctx context.Context, who *account.Session) toolResult {
	claim, _, err := s.Account.Unclaimed(ctx, who)
	if err != nil {
		return s.said(err)
	}

	return toolError("Watching a website or an API of the user's own starts once a person has taken this account over. " +
		"They open this link and sign in: " + claim + "\nAlerts about services such as Claude or OpenAI work without that: call alert_me.")
}
