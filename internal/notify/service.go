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
	"github.com/opensi-health/opensi-health/internal/netguard"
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
const oneServer = "We check from one server, so a problem on the way from there can look the same."

// serviceTexts are the alerts about a team's own service. They name it and
// leave its address out: an alert is read in places its team does not own.
var serviceTexts = template.Must(template.New("service").Parse(`
{{- define "failing.subject"}}{{if .NoPing}}No ping from {{.Name}} when one was due{{else if .Ping}}{{.Name}}: its last ping said that something failed{{else}}{{.Name}} is failing our checks{{end}}{{end}}
{{- define "failing.body"}}{{.What}}

{{.Failed}}
{{template "uses" .}}{{with .OneServer}}
{{.}}
{{end}}{{end}}

{{- define "uses"}}{{if .Uses}}
{{.UsesHead}}:
{{range .Uses}}- {{.}}
{{end}}{{.UsesNote}}
{{end}}{{end}}

{{- define "recovered.subject"}}Recovered: {{.Name}}, after {{if gt .Times 1}}failing {{.Times}} times in {{end}}{{.Lasted}}{{end}}
{{- define "recovered.body"}}{{.Back}}
{{end}}

{{- define "paused.subject"}}We stopped {{if .Ping}}watching{{else}}checking{{end}} {{.Name}}{{end}}
{{- define "paused.body"}}{{.Stopped}}

{{.What}}

When it is back, press Resume on its page: {{.Page}}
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
	// Ping: the service reports to us, and we make no checks of it. NoPing:
	// the failure is a ping that did not come.
	Ping, NoPing bool
}

// serviceExtra is what an alert says beside the outage itself.
type serviceExtra struct {
	// uses is a line for each AI service it uses, with what that service
	// reports: "OpenAI’s status page reports a problem".
	uses  []string
	times int
	last  string
}

// What, Failed, Back and Stopped are the sentences both parts of an email say.
func (v serviceView) What() string { return strings.TrimSuffix(capital(v.Why), ".") + "." }

// Failed: see What.
func (v serviceView) Failed() string {
	if v.Ping {
		return "We noticed on " + v.Since + "."
	}

	if v.Count == 1 {
		return "1 check failed, on " + v.Since + "."
	}

	return strconv.Itoa(v.Count) + " checks in a row failed, the first on " + v.Since + "."
}

// Back: see What.
func (v serviceView) Back() string {
	if v.Ping {
		if v.Times > 1 {
			return "A ping says it is well again. It failed " + strconv.Itoa(v.Times) + " times in " + v.Lasted + ", first on " + v.Since + "."
		}

		return "A ping says it is well again, after " + v.Lasted + ". The trouble began on " + v.Since + "."
	}

	if v.Times > 1 {
		return "It passes our checks again. It failed " + strconv.Itoa(v.Times) + " times in " + v.Lasted + ", first on " + v.Since + "."
	}

	return "It passes our checks again, after " + v.Lasted + ". It had failed them since " + v.Since + "."
}

// Stopped: see What.
func (v serviceView) Stopped() string {
	if v.Ping {
		return "No ping has said it is well since " + v.Since + ", so we stopped watching it. You get no more alerts about it."
	}

	return "It has failed our checks since " + v.Since + ", so we stopped checking it. You get no more alerts about it."
}

// UsesHead and UsesNote are for the templates.
func (serviceView) UsesHead() string { return usesHead }

// UsesNote: see UsesHead.
func (serviceView) UsesNote() string { return usesNote }

// usesHead and usesNote stand around those reports.
const (
	usesHead = "The services it uses, right now"
	usesNote = "We don’t know whether that is the reason."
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
		Name: oneLine(a.Name), Why: oneLine(a.Why), Since: clock(a.Since, now), Lasted: Span(a.At.Sub(a.Since)),
		Ping: a.Ping, NoPing: a.Ping && netguard.Reason(a.Reason) == myservices.NoPing, Page: baseURL + ownPage + id, Manage: baseURL + "/app/services", Count: a.Count,
		Times: x.times, Last: x.last,
	}

	if !a.Ping {
		v.OneServer = oneServer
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
		HTML:    mailtpl.Part(serviceEmail(a.Event, v)),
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
func serviceEmail(event myservices.Event, v serviceView) mailtpl.Email {
	e := mailtpl.Email{
		Button: mailtpl.Link{Label: "See what we saw", URL: v.Page},
		Why:    "You get this because your team added this service on OpenSI Health.",
		Manage: mailtpl.Link{Label: "Your services and where their alerts go", URL: v.Manage},
	}

	switch event {
	case myservices.Recovered:
		e.Chip = mailtpl.Chip{Label: "Recovered", Slug: "operational"}
		e.Heading = v.Name + " is back"
		e.Preheader = v.Back()
		e.Lead = []string{v.Back()}
	case myservices.GaveUp:
		e.Chip = mailtpl.Chip{Label: "Paused", Slug: "degraded"}
		e.Heading = "Is " + v.Name + " still running?"
		e.Preheader = v.Stopped()
		e.Lead = []string{v.Stopped(), v.What(), "When it is back, press Resume on its page."}
		e.Button.Label = "Open its page"
	default:
		e.Chip = mailtpl.Chip{Label: "Failing", Slug: "major-outage"}
		e.Heading = v.Name + " needs a look"
		e.Preheader = v.What()
		e.Lead = []string{v.What(), v.Failed()}
		e.Note = v.OneServer

		// The subject has said what, so the inbox line says when.
		if v.Ping {
			e.Preheader = v.Failed()
		}

		if len(v.Uses) > 0 {
			e.Sections = []mailtpl.Section{{Title: usesHead, Lines: append(sentences(v.Uses), usesNote)}}
		}
	}

	if v.Last != "" {
		line, add := splitLink(v.Last)
		e.Note = strings.TrimSpace(e.Note + "\n\n" + line)
		e.Secondary = add
	}

	return e
}

// sentences gives each line its full stop.
func sentences(lines []string) []string {
	out := slices.Clone(lines)
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, ".") + "."
	}

	return out
}

// splitLink takes the address off the end of a line: an email shows it as a
// link with words of its own.
func splitLink(line string) (string, mailtpl.Link) {
	i := strings.LastIndex(line, ": http")
	if i < 0 {
		return line, mailtpl.Link{}
	}

	return line[:i] + ".", mailtpl.Link{Label: "Connect another channel", URL: line[i+2:]}
}
