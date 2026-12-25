package notify

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/notify/mailtpl"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Events of a team's own service, as webhooks and the delivery log name them.
const (
	ServiceFailing   = "service.failing"
	ServiceRecovered = "service.recovered"
	ServicePaused    = "service.paused"
)

var serviceEvents = map[myservices.Event]string{
	myservices.Failing: ServiceFailing, myservices.Recovered: ServiceRecovered, myservices.GaveUp: ServicePaused,
}

// ownPage starts the address of the page of one of a team's own services.
const ownPage = "/app/services/"

// oneServer is said in each alert that a service does not answer: what one
// server cannot tell.
const oneServer = "We check from one server, so a problem between that server and yours can look like this too."

// serviceTexts are the alerts about a team's own service. They name it and
// leave its address out: an alert is read in places its team does not own.
var serviceTexts = template.Must(template.New("service").Parse(`
{{- define "failing.subject"}}"{{.Name}}" is not answering{{end}}
{{- define "failing.body"}}Your service "{{.Name}}" failed {{.Count}} checks in a row.

Last check: {{.Why}}
First failed check: {{.Since}}
{{template "uses" .}}
{{.OneServer}}
{{end}}

{{- define "uses"}}{{if .Uses}}
{{.UsesHead}}:
{{range .Uses}}- {{.}}
{{end}}{{.UsesNote}}
{{end}}{{end}}

{{- define "recovered.subject"}}Recovered: "{{.Name}}"{{end}}
{{- define "recovered.body"}}Your service "{{.Name}}" is answering again.

{{if gt .Times 1}}It stopped answering {{.Times}} times in {{.Lasted}}, from {{.Since}}.{{else}}It did not answer for {{.Lasted}}, from {{.Since}}.{{end}}
{{end}}

{{- define "paused.subject"}}We paused the checks of "{{.Name}}"{{end}}
{{- define "paused.body"}}Your service "{{.Name}}" has not answered since {{.Since}}, so we stopped checking it.

Last check: {{.Why}}
Resume it on its page when it is back: {{.Page}}
{{end}}

{{- define "footer"}}{{with .Last}}
{{.}}
{{end}}
You get this because your team added this service. Your services and where their alerts go: {{.Manage}}
{{end}}
`))

type serviceView struct {
	Name, Why, Since, Lasted, OneServer, Page, Manage, Last string
	Count, Times                                            int
	Uses                                                    []string
}

// serviceExtra is what an alert says beside the outage itself.
type serviceExtra struct {
	// uses is a line for each AI service it uses, with what that service
	// reports: "OpenAI’s status page reports a problem".
	uses  []string
	times int
	last  string
}

// UsesHead and UsesNote are for the templates.
func (serviceView) UsesHead() string { return usesHead }

// UsesNote: see UsesHead.
func (serviceView) UsesNote() string { return usesNote }

// usesHead and usesNote stand around those reports.
const (
	usesHead = "What the services it uses report right now"
	usesNote = "We don't know whether that has anything to do with it."
)

// ServicePayload describes a team's own service to a webhook receiver.
type ServicePayload struct {
	ID           string     `json:"id"` // a string, like an incident's
	Name         string     `json:"name"`
	Reason       string     `json:"reason,omitempty"`
	FailingSince time.Time  `json:"failing_since"`
	RecoveredAt  *time.Time `json:"recovered_at"`
	URL          string     `json:"url"`
}

func serviceMessage(a myservices.Alert, x serviceExtra, baseURL string, now time.Time) (Message, error) {
	event := serviceEvents[a.Event]
	kind := strings.TrimPrefix(event, "service.")
	id := strconv.FormatUint(a.ServiceID, 10)

	v := serviceView{
		Name: oneLine(a.Name), Why: oneLine(a.Why), Since: a.Since.UTC().Format(stamp), Lasted: Span(a.At.Sub(a.Since)),
		OneServer: oneServer, Page: baseURL + ownPage + id, Manage: baseURL + "/app/services", Count: a.Count,
		Times: x.times, Last: x.last,
	}

	for _, u := range x.uses {
		v.Uses = append(v.Uses, oneLine(u))
	}

	var texts [3]string

	for i, name := range []string{kind + ".subject", kind + ".body", "footer"} {
		var sb strings.Builder
		if err := serviceTexts.ExecuteTemplate(&sb, name, v); err != nil {
			return Message{}, err
		}

		texts[i] = sb.String()
	}

	subject, body := oneLine(texts[0]), texts[1]
	p := &ServicePayload{ID: id, Name: a.Name, Reason: v.Why, FailingSince: a.Since.UTC(), URL: v.Page}

	if a.Event == myservices.Recovered {
		at := a.At.UTC()
		p.RecoveredAt, p.Reason = &at, ""
	}

	raw, err := json.Marshal(Payload{Event: event, SentAt: now.UTC(), OwnService: p})
	if err != nil {
		return Message{}, err
	}

	return Message{
		Subject: subject,
		Text:    body + texts[2],
		HTML:    mailtpl.Part(serviceEmail(a.Event, subject, v)),
		Slack:   "*" + slackEscape(subject) + "*\n" + slackEscape(strings.TrimSpace(body)),
		Discord: discordText(subject, body),
		Chat:    chatText(subject, body),
		Payload: raw,
		Link:    v.Page,
	}, nil
}

// which channels an alert goes to now.
type which uint8

const (
	everyChannel which = iota
	notEmail
	onlyEmail
)

// HandleService tells a team that one of its own services stopped answering,
// answers again, or is no longer checked, on the channels picked for it.
// Each channel hears about one failure once, however often it is told. By
// email, an end waits a little for the service to fail again (JoinWithin).
// An error says that the team was not told: tell it again.
func (d *Dispatcher) HandleService(ctx context.Context, a myservices.Alert) error {
	to := everyChannel

	switch a.Event {
	case myservices.Failing:
		// Never after its end.
		if d.hasEnded(ctx, a) {
			return nil
		}

		same, err := d.again(ctx, a)
		if err != nil {
			return &myservices.Untold{Alerts: []myservices.Alert{a}, Err: err}
		}

		if same {
			to = notEmail
		}
	case myservices.Recovered:
		// An end whose email is in the delivery log does not wait: it was
		// decided that it is one.
		if wait := d.joinWait(); wait >= 0 && (d.ends.holds(a) || d.endStatus(ctx, a) == "") {
			d.over(a, wait)

			to = notEmail
		} else {
			d.ends.forget(a.ServiceID)
		}
	case myservices.GaveUp:
		d.ends.forget(a.ServiceID)
	}

	mailed, waiting, err := d.sendService(ctx, a, a.Since, 1, to)
	if a.Event == myservices.Recovered && to != notEmail && mailed {
		d.told(ctx, a)
	}

	if waiting {
		return &myservices.Untold{Alerts: []myservices.Alert{a}, Err: cmp.Or(err, errUntold)}
	}

	return err
}

// hasEnded reports whether the end of this failure is waiting to be mailed or
// is in the delivery log, on any channel.
func (d *Dispatcher) hasEnded(ctx context.Context, a myservices.Alert) bool {
	if d.ends.holds(a) {
		return true
	}

	channels, err := d.repo.EnabledChannels(ctx, a.TeamID)
	if err != nil {
		return false // the send reads them again, and says so
	}

	for _, c := range channels {
		status, err := d.repo.DeliveryStatus(ctx, serviceKey(c.ID, a, ServiceRecovered))
		if err != nil {
			d.o.Logger.Errorf("notify: reading a delivery of service %d: %v", a.ServiceID, err)
		} else if status != "" {
			return true
		}
	}

	return false
}

// sendService sends one alert to the channels picked for its service. The
// message counts from first, and is recorded under the alert's own start.
// mailed says that nothing is left to do by email, and waiting that a channel
// is to be tried again. An error says that the channels could not be read, or
// a delivery not claimed.
func (d *Dispatcher) sendService(ctx context.Context, a myservices.Alert, first time.Time, times int,
	to which) (mailed, waiting bool, err error) {
	event, plan := serviceEvents[a.Event], account.ParsePlan(a.Plan)

	channels, err := d.repo.EnabledChannels(ctx, a.TeamID)
	if err != nil {
		d.o.Logger.Errorf("notify: channels of team %d: %v", a.TeamID, err)

		return false, true, fmt.Errorf("notify: channels of team %d: %w", a.TeamID, err)
	}

	// Picks that cannot be read reach every channel: an alert in one place
	// too many beats none.
	picks, err := d.repo.ServicePicks(ctx, a.ServiceID)
	if err != nil {
		d.o.Logger.Errorf("notify: channels picked for service %d: %v", a.ServiceID, err)
	}

	channels = slices.DeleteFunc(channels, func(c store.AlertChannel) bool {
		return account.CanUseChannel(plan, c.Kind) != nil || len(picks) > 0 && !slices.Contains(picks, c.ID)
	})

	var others []string

	for _, c := range channels {
		if n := account.ChannelLabel(c.Kind, c.Target); c.Kind != account.ChannelEmail && !slices.Contains(others, n) {
			others = append(others, n)
		}
	}

	// What the services it uses report is read once, as the alert is written.
	var uses []string
	if d.o.Uses != nil && a.Event == myservices.Failing {
		uses = d.o.Uses(ctx, a.ServiceID)
	}

	said := a
	said.Since = first

	message := func(last string) (Message, error) {
		return serviceMessage(said, serviceExtra{uses: uses, times: times, last: last}, d.o.BaseURL, d.o.Now())
	}

	msg, err := message("")
	if err != nil {
		d.o.Logger.Errorf("notify: service %d: %v", a.ServiceID, err)

		return true, false, nil // it never will be written
	}

	var broken error

	mailed = true

	for _, c := range channels {
		email := c.Kind == account.ChannelEmail
		if email && to == notEmail || !email && to == onlyEmail {
			continue
		}

		j := job{match: store.RuleMatch{TeamID: a.TeamID, Plan: a.Plan}, channel: c}
		key := serviceKey(c.ID, a, event)

		var (
			f   fate
			err error
		)

		if email {
			f, err = d.mailService(ctx, j, plan, a.ServiceID, event, key, msg, func(limit int) Message {
				m, err := message(lastEmail(limit, joinAnd(others), d.o.BaseURL))
				if err != nil {
					return msg
				}

				return m
			})
			mailed = mailed && f != owed
		} else {
			f, err = d.postService(ctx, j, a.ServiceID, event, key, msg)
		}

		waiting = waiting || f == owed
		broken = cmp.Or(broken, err)
	}

	return mailed, waiting, broken
}

// postService sends an alert about a team's own service to a channel that is
// not email.
func (d *Dispatcher) postService(ctx context.Context, j job, id uint64, event, key string, msg Message) (fate, error) {
	j.msg = &msg

	delivery, f, err := d.claimOwn(ctx, j, id, event, key)
	if f != ours {
		return f, err
	}

	rec, cancel := recording(ctx)
	defer cancel()

	if j.channel.Left {
		d.skipLeft(rec, delivery)

		return lost, nil
	}

	return d.ended(rec, j, delivery, event, key, d.attemptOwn(ctx, j.channel, msg)), nil
}

// mailService sends an email about a team's own service, within the day's
// allowance. Past it the alert is kept for the daily email; the one before
// said so (lastEmail), and so do the page of the service and its answers.
func (d *Dispatcher) mailService(ctx context.Context, j job, plan account.Plan, id uint64, event, key string, msg Message,
	last func(limit int) Message) (fate, error) {
	plain := msg // what is sent again later: without the line about today's last email
	j.msg = &plain

	delivery, f, err := d.claimOwn(ctx, j, id, event, key)
	if f != ours {
		return f, err
	}

	rec, cancel := recording(ctx)
	defer cancel()

	if j.channel.Left {
		d.skipLeft(rec, delivery)

		return lost, nil
	}

	n, giveBack, ok := d.takeOwn(ctx, j.match.TeamID, plan)
	if !ok {
		if err := d.repo.HoldForDigest(rec, delivery, digestLine(msg, d.o.Now())); err != nil {
			d.o.Logger.Errorf("notify: keeping delivery %d for the digest: %v", delivery, err)

			return owed, err
		}

		return had, nil
	}

	if limit := account.LimitsFor(plan).OwnEmails; n == limit {
		msg = last(limit)
	}

	msg.Key = key

	err = d.attemptOwn(ctx, j.channel, msg)
	if later(err) {
		giveBack()
	}

	return d.ended(rec, j, delivery, event, key, err), nil
}

// serviceEmail is the HTML part of an alert about a team's own service.
func serviceEmail(event myservices.Event, subject string, v serviceView) mailtpl.Email {
	e := mailtpl.Email{
		Heading: subject,
		Button:  mailtpl.Link{Label: "Open this service", URL: v.Page},
		Why:     "You get this because your team added this service on OpenSI Health.",
		Manage:  mailtpl.Link{Label: "Your services and where their alerts go", URL: v.Manage},
	}

	switch event {
	case myservices.Recovered:
		e.Chip = mailtpl.Chip{Label: "Recovered", Slug: "operational"}
		e.Preheader = "It did not answer for " + v.Lasted + "."
		e.Lead = []string{"Your service “" + v.Name + "” is answering again."}
		e.Facts = []mailtpl.Fact{{Key: "Did not answer for", Value: v.Lasted}, {Key: "From", Value: v.Since}}

		if v.Times > 1 {
			e.Preheader = "It stopped answering " + strconv.Itoa(v.Times) + " times in " + v.Lasted + "."
			e.Facts = []mailtpl.Fact{{Key: "Stopped answering", Value: strconv.Itoa(v.Times) + " times in " + v.Lasted}, {Key: "From", Value: v.Since}}
		}
	case myservices.GaveUp:
		e.Chip = mailtpl.Chip{Label: "Paused", Slug: "degraded"}
		e.Preheader = "It has not answered since " + v.Since + "."
		e.Lead = []string{"Your service “" + v.Name + "” has not answered since " + v.Since + ", so we stopped checking it.", "Resume it on its page when it is back."}
		e.Facts = []mailtpl.Fact{{Key: "Last check", Value: capital(v.Why)}}
	default:
		e.Chip = mailtpl.Chip{Label: "Not answering", Slug: "major-outage"}
		e.Preheader = "Last check: " + v.Why
		e.Lead = []string{"Your service “" + v.Name + "” failed " + strconv.Itoa(v.Count) + " checks in a row."}
		e.Facts = []mailtpl.Fact{{Key: "Last check", Value: capital(v.Why)}, {Key: "First failed", Value: v.Since}}
		e.Note = oneServer

		if len(v.Uses) > 0 {
			e.Sections = []mailtpl.Section{{Title: usesHead, Lines: append(slices.Clone(v.Uses), usesNote)}}
		}
	}

	if v.Last != "" {
		e.Sections = append(e.Sections, mailtpl.Section{Title: "Today's alert emails", Lines: []string{v.Last}})
	}

	return e
}
