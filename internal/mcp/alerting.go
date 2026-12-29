package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
)

// The tools of alerts about the services we track, and of the places alerts
// go to. They act for an account like those in mine.go.

const (
	toolAlertMe = "alert_me"
	toolPlace   = "add_alert_place"
	toolAlerts  = "my_alerts"
)

var alerting = []tool{
	{
		Name:  toolAlertMe,
		Title: "Alert me about a service",
		Description: "Tell the user when a service we track has a problem, and when it is over: Claude, OpenAI, OpenRouter, Cursor and the others in list_services. " +
			"Use it for \"tell me when Claude is down\". For a website of their own use watch. Calling it again starts an alert that was paused. " +
			"The answer says where the alerts go.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"services": map[string]any{
					"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 50,
					"description": "Slugs from list_services or names, such as claude, openai, vercel. Only what the user said or the code uses.",
				},
				"only_serious": map[string]any{"type": "boolean", "description": "true: only outages, partial ones included. false: any problem, slow or degraded service too. Left out, a new alert is about any problem and one that is there stays as it is."},
			},
			"required":             []string{"services"},
			"additionalProperties": false,
		},
		Annotations: writes("Alert me about a service", true, false),
		Security:    needsAlerts,
	},
	{
		Name:  toolPlace,
		Title: "Add a place alerts go to",
		Description: "Send the alerts to Slack, Discord, Google Chat or a webhook: give the incoming webhook address from that app, or an https address of the user's own. " +
			"Slack, Discord and Google Chat get a test message and are ready at once. Any other address is posted a JSON message with a six-digit \"code\": " +
			"read it there and call this again with the same address and the code, within 15 minutes. Alerts then go there and to the places there were. " +
			"A paused email place is not started by this: the user resumes it on the site.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"address": map[string]any{"type": "string", "description": "The whole address, starting with https://. Only one that belongs to the user."},
				"code":    map[string]any{"type": "string", "description": "The six digits we posted to that address."},
				"name":    map[string]any{"type": "string", "maxLength": 40, "description": "What to call it, such as Payments team. Optional."},
			},
			"required":             []string{"address"},
			"additionalProperties": false,
		},
		Annotations: writes("Add a place alerts go to", false, true),
		Security:    needsAlerts,
	},
	{
		Name:  toolAlerts,
		Title: "What are my alerts?",
		Description: "The services the user gets alerts about, the places the alerts go to with how the last message there went, " +
			"and whether an outage would reach them now. Call it to check that a setup works.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Annotations: reads("What are my alerts?"),
		Security:    needsAlerts,
	},
}

// Alert is an alert about a service in structured content.
type Alert struct {
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	About  string `json:"about"`
	State  string `json:"state"`
	GoesTo string `json:"goes_to"`
	URL    string `json:"url"`
}

// Place is where alerts go, in structured content.
type Place struct {
	ID     string     `json:"id"`
	Kind   string     `json:"kind"`
	Name   string     `json:"name,omitempty"`
	Target string     `json:"target"`
	State  string     `json:"state"`
	Last   string     `json:"last_message"`
	Why    string     `json:"last_error,omitempty"`
	LastAt *time.Time `json:"last_message_at,omitempty"`
}

func (s *Server) alertsNow(ctx context.Context, who *account.Session) (account.AlertsNow, map[string]any, error) {
	now, err := s.Account.MyAlerts(ctx, who)
	if err != nil {
		return now, nil, err
	}

	alerts, places := make([]Alert, 0, len(now.Alerts)), make([]Place, 0, len(now.Places))

	for _, a := range now.Alerts {
		out := Alert{Slug: a.Service.Slug, Name: a.Service.Known(), About: a.From, State: "on", GoesTo: a.To, URL: s.BaseURL + "/status/" + a.Service.Slug}

		switch {
		case a.Paused:
			out.State = "paused"
		case a.Quiet:
			out.State = "not sent: the plan does not cover it"
		case a.Nowhere:
			out.State = "not sent: no working place"
		}

		alerts = append(alerts, out)
	}

	for _, p := range now.Places {
		out := Place{ID: strconv.FormatUint(p.ID, 10), Kind: p.Kind, Name: p.Name, Target: p.Shown, State: "ready", Last: p.Last, Why: p.Why}

		switch {
		case p.Left:
			out.State = "not used: this person left the team"
		case p.Paused:
			out.State = "paused"
		}

		if !p.LastAt.IsZero() {
			out.LastAt = ptr(p.LastAt.UTC())
		}

		places = append(places, out)
	}

	data := map[string]any{"alerts": alerts, "places": places, "would_reach_the_user": now.Reaches, "plan": now.Plan, "services_used": now.Covered}
	if now.Limit != account.Unlimited {
		data["services_limit"] = now.Limit
	}

	if now.Claim != "" {
		data["claim_link"], data["ends_if_unused_at"] = now.Claim, now.Ends.UTC()
	}

	return now, data, nil
}

// reach says which of the alerts would arrive and which would not, and why:
// those about the asked services, or all of them when none is named.
func (s *Server) reach(now account.AlertsNow, asked ...account.ServiceRef) string {
	working := 0

	for _, p := range now.Places {
		if !p.Paused && !p.Left {
			working++
		}
	}

	sent, unsent := split(now, asked)

	var b strings.Builder

	add := "Call add_alert_place."
	if now.Claim == "" {
		add = "Call add_alert_place, or the user adds one at " + s.BaseURL + "/app/channels."
	}

	switch {
	case len(sent)+len(unsent) == 0 && now.Websites > 0:
		b.WriteString("No alert about a service is set. Call alert_me with the services.")
	case len(sent)+len(unsent) == 0:
		b.WriteString("No alert is set, so nothing would be sent. Call alert_me with the services.")
	case working == 0:
		b.WriteString("Nothing would arrive: there is no working place. " + add)
	case len(sent) == 0:
		b.WriteString("Nothing would arrive.")
	default:
		b.WriteString(arrives(now, sent))
	}

	if len(unsent) > 0 {
		b.WriteString("\nNot sent:")

		for _, a := range unsent {
			why := "no place it goes to is working. " + add

			switch {
			case a.Paused:
				why = "it is paused. alert_me starts it again."
			case a.Quiet:
				why = fmt.Sprintf("the plan does not cover it: %s covers alerts about %d services.", now.Plan, now.Limit)
			}

			fmt.Fprintf(&b, "\n- %s: %s", a.Service.Known(), why)
		}
	}

	if working == 0 && len(now.Places) > 0 && now.Claim == "" && now.Websites > 0 {
		b.WriteString("\nAlerts about websites and APIs of the user's own are not sent either until a place works again.")
	}

	return b.String()
}

// split parts the alerts asked about into those that are sent and those that
// are not.
func split(now account.AlertsNow, asked []account.ServiceRef) (sent, unsent []account.AlertAbout) {
	for _, a := range now.Alerts {
		switch {
		case len(asked) > 0 && !slices.ContainsFunc(asked, func(r account.ServiceRef) bool { return r.ID == a.Service.ID }):
		case a.Paused || a.Quiet || a.Nowhere:
			unsent = append(unsent, a)
		default:
			sent = append(sent, a)
		}
	}

	return sent, unsent
}

// arrives says when the alerts that are sent would be there.
func arrives(now account.AlertsNow, sent []account.AlertAbout) string {
	var (
		atOnce, daily []string
		byMail        bool
	)

	for _, a := range sent {
		if now.Daily && a.OnlyMail {
			daily = append(daily, a.Service.Known())

			continue
		}

		atOnce = append(atOnce, a.Service.Known())
		byMail = byMail || a.Mail
	}

	var out []string

	if len(atOnce) > 0 {
		line := "Alerts about " + strings.Join(atOnce, ", ") + " would reach the user as soon as we are sure of the problem."
		if now.Daily && byMail {
			line += " On " + now.Plan + ", email about these services comes once a day."
		}

		out = append(out, line)
	}

	if len(daily) > 0 {
		out = append(out, "A problem with "+strings.Join(daily, ", ")+" would reach the user by email once a day, as "+now.Plan+
			" sends email about these services in one daily email. To hear at once, add Slack, Discord, Google Chat or a webhook with add_alert_place.")
	}

	return strings.Join(out, "\n")
}

func names(refs []account.ServiceRef) string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.Known()
	}

	return strings.Join(out, ", ")
}

func (s *Server) alertMe(ctx context.Context, who *account.Session, raw json.RawMessage) toolResult {
	var a struct {
		Services []string `json:"services"`
		Serious  *bool    `json:"only_serious"`
	}

	if err := args(raw, &a); err != nil {
		return toolError("alert_me takes services (a list of names) and only_serious (true or false): " + err.Error())
	}

	if len(a.Services) == 0 {
		return toolError("alert_me needs services, a list of names such as [\"claude\", \"openai\"]")
	}

	set, err := s.Account.AlertMe(ctx, who, a.Services, a.Serious)

	// An app removes nothing, but what it pauses makes room.
	var full account.Refusal
	if errors.As(err, &full) {
		return toolError(strings.Replace(full.Message, "Remove one to add another.", "Pause one with stop_watching to add another.", 1))
	}

	if err != nil {
		return s.said(err)
	}

	unknown := ""
	if len(set.Unknown) > 0 {
		unknown = "We have no status for: " + strings.Join(set.Unknown, ", ") + "." + s.didYouMean(set.Unknown) + " list_services has every name we know. For a website of the user's own, use watch."
	}

	if len(set.Added)+len(set.Kept)+len(set.Changed) == 0 {
		return toolError("Nothing was set. " + unknown)
	}

	now, data, err := s.alertsNow(ctx, who)
	if err != nil {
		return s.said(err)
	}

	var b strings.Builder

	asked := slices.Concat(set.Added, set.Changed, set.Kept)
	sent, unsent := split(now, asked)
	data["would_reach_the_user"] = len(sent) > 0 && len(unsent) == 0

	on, off := []account.ServiceRef{}, []account.ServiceRef{}

	for _, ref := range set.Added {
		if slices.ContainsFunc(unsent, func(a account.AlertAbout) bool { return a.Service.ID == ref.ID }) {
			off = append(off, ref)
		} else {
			on = append(on, ref)
		}
	}

	if len(on) > 0 {
		fmt.Fprintf(&b, "Alerts are on for %s.\n", names(on))
	}

	if len(off) > 0 {
		fmt.Fprintf(&b, "An alert is set for %s, and is not sent: see below.\n", names(off))
	}

	if len(set.Changed) > 0 {
		about := "any problem"
		if *a.Serious {
			about = "outages only, partial ones included"
		}

		fmt.Fprintf(&b, "The alerts for %s are now about %s.\n", names(set.Changed), about)
	}

	if len(set.Kept) > 0 {
		fmt.Fprintf(&b, "There was an alert already for %s.\n", names(set.Kept))
	}

	b.WriteString(s.reach(now, asked...) + "\n")

	if unknown != "" {
		b.WriteString("\n" + unknown + "\n")
	}

	data["unknown_services"] = set.Unknown

	return told(b.String(), data)
}

func (s *Server) addPlace(ctx context.Context, who *account.Session, raw json.RawMessage) toolResult {
	var a struct {
		Address string `json:"address"`
		Code    string `json:"code"`
		Name    string `json:"name"`
	}

	if err := args(raw, &a); err != nil {
		return toolError("add_alert_place takes address, code and name, each as text: " + err.Error())
	}

	if strings.TrimSpace(a.Address) == "" {
		return toolError("add_alert_place needs address. The user finds it in Slack, Discord or Google Chat under incoming webhooks: " + s.BaseURL + "/guides/channels")
	}

	p, err := s.Account.AddPlace(ctx, who, a.Address, a.Name, a.Code)
	if err != nil {
		return s.said(err)
	}

	if p.Waiting {
		return told("Not added yet. We posted a JSON message with a six-digit \"code\" to that address. Read it there, then call add_alert_place again "+
			"with the same address and the code. It works for 15 minutes.", map[string]any{"state": "waiting for the code", "target": p.Shown})
	}

	now, data, err := s.alertsNow(ctx, who)
	if err != nil {
		return s.said(err)
	}

	var b strings.Builder

	switch {
	case p.Resumed:
		fmt.Fprintf(&b, "Alerts go to %s again.\n", p.Shown)
	case p.Had:
		fmt.Fprintf(&b, "%s was a place already.\n", p.Shown)
	case p.Secret != "":
		fmt.Fprintf(&b, "Added %s. Each message there is signed with this secret, told only now: %s\nHow to check a signature: %s/docs/api#webhooks\n", p.Shown, p.Secret, s.BaseURL)

		data["signing_secret"] = p.Secret
	default:
		fmt.Fprintf(&b, "Added %s. A test message arrived there.\n", p.Shown)
	}

	b.WriteString(s.reach(now) + "\n")

	if p.Resumed && !who.Unclaimed {
		list, err := s.Account.WatchList(ctx, who)
		if err != nil {
			return s.said(err)
		}

		var down []string

		for _, w := range list.Projects {
			if w.View.Shown() == "down" && (len(w.View.Channels) == 0 || slices.Contains(w.View.Channels, p.ID)) {
				down = append(down, w.View.Name)
			}
		}

		if len(down) > 0 {
			fmt.Fprintf(&b, "%s: not answering now. This place is not told of what happened to a website while it was paused.\n", strings.Join(down, ", "))
			data["websites_down"] = down
		}
	}

	data["place"] = strconv.FormatUint(p.ID, 10)

	return told(b.String(), data)
}

func (s *Server) myAlerts(ctx context.Context, who *account.Session, raw json.RawMessage) toolResult {
	if err := args(raw, &struct{}{}); err != nil {
		return toolError("my_alerts takes no arguments")
	}

	now, data, err := s.alertsNow(ctx, who)
	if err != nil {
		return s.said(err)
	}

	var b strings.Builder

	b.WriteString(s.reach(now) + "\n")

	if alerts := data["alerts"].([]Alert); len(alerts) > 0 {
		b.WriteString("\nAlerts:\n")

		for _, a := range alerts {
			fmt.Fprintf(&b, "- %s: %s, %s, to %s\n", a.Name, lower(a.About), a.State, lower(a.GoesTo))
		}
	}

	if places := data["places"].([]Place); len(places) > 0 {
		b.WriteString("\nPlaces:\n")

		for _, p := range places {
			name := p.Kind
			if p.Name != "" {
				name = p.Name + ", " + p.Kind
			}

			fmt.Fprintf(&b, "- number %s, %s, %s: %s. Last message: %s", p.ID, name, p.Target, p.State, lower(p.Last))

			if p.Why != "" {
				b.WriteString(". " + strings.TrimSuffix(p.Why, "."))
			}

			b.WriteString("\n")
		}
	}

	if now.Limit != account.Unlimited {
		fmt.Fprintf(&b, "\n%s covers alerts about %d services; %d used. What is paused does not count. Own websites are in my_services and count apart.\n", now.Plan, now.Limit, now.Covered)
	}

	b.WriteString(claimLines(now))

	return told(b.String(), data)
}

// stopAlerts pauses the alerts about a service, or a place.
func (s *Server) stopAlerts(ctx context.Context, who *account.Session, service, place string) toolResult {
	if !who.May(account.AlertScope) {
		return toolError("This connection may not use alerts yet. Ask the user to connect OpenSI Health again in this app, and to press Allow.")
	}

	var b strings.Builder

	stopped := ""

	if service != "" {
		ref, err := s.Account.StopAlertsAbout(ctx, who, service)
		if err != nil {
			return s.said(err)
		}

		fmt.Fprintf(&b, "Paused the alerts about %s. alert_me starts them again.\n", ref.Known())
	} else {
		target, err := s.Account.StopPlace(ctx, who, place)
		if err != nil {
			return s.said(err)
		}

		stopped = target
	}

	now, data, err := s.alertsNow(ctx, who)
	if err != nil {
		return s.said(err)
	}

	if stopped != "" {
		how := "add_alert_place with the same address starts it again."
		// A paused email place is resumed on the site.
		if slices.ContainsFunc(now.Places, func(p account.AlertPlace) bool {
			return p.Shown == stopped && p.Paused && p.Kind == account.ChannelLabel(account.ChannelEmail, "")
		}) {
			how = "The user resumes it at " + s.BaseURL + "/app/channels."
		}

		fmt.Fprintf(&b, "Paused %s. %s\n", stopped, how)
	}

	b.WriteString(s.reach(now) + "\n")

	if !who.Unclaimed {
		list, err := s.Account.WatchList(ctx, who)
		if err != nil {
			return s.said(err)
		}

		var alone []string

		for _, w := range list.Projects {
			if w.View.PausedAt.IsZero() && len(w.Places.Channels) == 0 {
				alone = append(alone, w.View.Name)
			}
		}

		if len(alone) > 0 {
			fmt.Fprintf(&b, "Nothing is sent now about these websites and APIs of the user's own: %s.\n", strings.Join(alone, ", "))
			data["websites_not_told"] = alone
		}
	}

	return told(b.String(), data)
}
