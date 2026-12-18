package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Events of a customer's own check, as webhooks and the delivery log name
// them.
const (
	CheckFailing   = "check.failing"
	CheckRecovered = "check.recovered"
)

// privateTexts are the alerts about a customer's own checks. They say what
// the check saw and nothing about the key: no part of it is ever in an alert.
var privateTexts = template.Must(template.New("private").Parse(`
{{- define "failing.subject"}}Your check "{{.Name}}" is failing{{end}}
{{- define "failing.body"}}Your own check "{{.Name}}"{{if .Model}} on {{.Model}}{{end}} failed {{.Count}} times in a row.

Last result: {{.Reason}}
First failed check: {{.Since}}

Is it the provider, or only your key? The official status of each provider, next to our own checks: {{.Status}}
{{end}}

{{- define "recovered.subject"}}Recovered: your check "{{.Name}}"{{end}}
{{- define "recovered.body"}}Your own check "{{.Name}}"{{if .Model}} on {{.Model}}{{end}} passes again.

It was failing for {{.Lasted}}, from {{.Since}}.
{{end}}

{{- define "footer"}}
You get this because you added this check. Your checks and alert channels: {{.Manage}}
{{end}}
`))

type privateView struct {
	Name, Model, Reason, Since, Lasted, Status, Manage string
	Count                                              int
}

// reasons says in plain words what a failed check saw.
var reasons = map[probe.ErrClass]string{
	probe.Timeout:     "no answer in time",
	probe.RateLimited: "the provider limited your key's requests (HTTP 429)",
	probe.ServerError: "the provider answered with a server error",
	probe.AuthError:   "the provider refused your key: it may be revoked, out of credit, or not allowed this model",
	probe.BadResponse: "the provider's answer could not be read",
	probe.Network:     "the provider could not be reached",
}

func reason(c probe.ErrClass) string {
	if r, ok := reasons[c]; ok {
		return r
	}

	return "the call failed"
}

// CheckPayload describes a customer's own check to a webhook receiver.
type CheckPayload struct {
	ID           string     `json:"id"` // a string, like an incident's
	Name         string     `json:"name"`
	Kind         string     `json:"kind"`
	Model        string     `json:"model,omitempty"`
	Result       string     `json:"result"` // the last check's outcome: ok, timeout, auth_error, ...
	FailingSince time.Time  `json:"failing_since"`
	RecoveredAt  *time.Time `json:"recovered_at"`
	URL          string     `json:"url"`
}

func privateMessage(a account.PrivateAlert, baseURL string, now time.Time) (Message, error) {
	kind := "failing"
	if !a.Failing {
		kind = "recovered"
	}

	v := privateView{
		Name: oneLine(a.Name), Model: oneLine(a.Model), Reason: reason(a.Class), Since: a.Since.UTC().Format(stamp),
		Lasted: Span(a.At.Sub(a.Since)), Status: baseURL + "/", Manage: baseURL + "/app/checks", Count: account.FailAlertAfter,
	}

	text := func(name string) (string, error) {
		var sb strings.Builder

		err := privateTexts.ExecuteTemplate(&sb, name, v)

		return sb.String(), err
	}

	subject, err := text(kind + ".subject")
	if err != nil {
		return Message{}, err
	}

	body, err := text(kind + ".body")
	if err != nil {
		return Message{}, err
	}

	footer, err := text("footer")
	if err != nil {
		return Message{}, err
	}

	p := &CheckPayload{
		ID: strconv.FormatUint(a.TargetID, 10), Name: a.Name, Kind: a.Kind, Model: a.Model, Result: a.Class.String(),
		FailingSince: a.Since.UTC(), URL: v.Manage,
	}

	if !a.Failing {
		at := a.At.UTC()
		p.RecoveredAt = &at
	}

	raw, err := json.Marshal(Payload{Event: "check." + kind, SentAt: now.UTC(), Check: p})
	if err != nil {
		return Message{}, err
	}

	subject = oneLine(subject)

	return Message{
		Subject: subject,
		Text:    body + footer,
		Slack:   "*" + slackEscape(subject) + "*\n" + slackEscape(strings.TrimSpace(body)),
		Discord: discordText(subject, body),
		Payload: raw,
		Link:    v.Manage,
	}, nil
}

// HandlePrivate tells a team that one of its own checks started failing, or
// passes again, on each enabled channel its plan includes. Each channel
// hears about one streak once, however often the event is replayed.
func (d *Dispatcher) HandlePrivate(ctx context.Context, a account.PrivateAlert) {
	msg, err := privateMessage(a, d.o.BaseURL, d.o.Now())
	if err != nil {
		d.o.Logger.Errorf("notify: check %d: %v", a.TargetID, err)

		return
	}

	channels, err := d.repo.EnabledChannels(ctx, a.TeamID)
	if err != nil {
		d.o.Logger.Errorf("notify: channels of team %d: %v", a.TeamID, err)

		return
	}

	event := CheckFailing
	if !a.Failing {
		event = CheckRecovered
	}

	// The streak is named by when it started, so a later streak of the same
	// check alerts again.
	since := fmt.Sprint(a.Since.UTC().UnixMilli())

	for _, c := range channels {
		if account.CanUseChannel(a.Plan, c.Kind) != nil {
			continue
		}

		d.deliver(ctx, job{match: store.RuleMatch{TeamID: a.TeamID, Plan: string(a.Plan)}, channel: c}, msg, a.TargetID, event, []string{since})
	}
}
