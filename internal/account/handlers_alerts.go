package account

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The forms and pages of alert_jobs.go: editing an alert, naming a channel,
// taking back a removal, and the history of what was sent.

// pickChannel is one channel in a "Send to" choice.
type pickChannel struct {
	ID   uint64
	Name string
	// Hint tells two channels apart: what it is and where it leads.
	Hint string
	On   bool
}

// sendTo is the "Send to" choice of a form: every channel, or some.
type sendTo struct {
	All      bool
	Channels []pickChannel
}

func sendToView(chans []store.AlertChannel, ids []uint64) sendTo {
	v := sendTo{All: ids == nil}

	for _, c := range chans {
		p := pickChannel{ID: c.ID, Name: pausedName(c), Hint: c.Target, On: slices.Contains(ids, c.ID)}
		if c.Name != "" {
			p.Hint = ChannelLabel(c.Kind, c.Target) + ", " + c.Target
		}

		if c.Left {
			p.Hint += ", left the team"
		} else if !c.Enabled {
			p.Hint += ", paused"
		}

		v.Channels = append(v.Channels, p)
	}

	return v
}

// channelsOf reads a "Send to" choice: nil for every channel, which is also
// what a form without the choice means.
func channelsOf(form url.Values) []uint64 {
	if form.Get("to") != "some" {
		return nil
	}

	ids := []uint64{}

	for _, v := range form["channel"] {
		if id, err := strconv.ParseUint(v, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}

	return ids
}

// editAlert is the panel that edits one alert.
type editAlert struct {
	ID         uint64
	Service    string
	Kind       string
	Severities []option
	To         sendTo
	Paused     bool
}

// alertEditor fills the panel for the alert the address or the form names,
// nil when it is not one of the team's.
func alertEditor(id uint64, views []alertView, rules []store.AlertRule, chans []store.AlertChannel, form url.Values) *editAlert {
	at := slices.IndexFunc(rules, func(r store.AlertRule) bool { return r.ID == id })
	view := slices.IndexFunc(views, func(v alertView) bool { return v.ID == id })

	if at < 0 || view < 0 {
		return nil
	}

	sev, ids := status.Status(rules[at].MinSeverity), rules[at].Channels

	// After a refusal the form keeps what was chosen.
	if form.Get("min_severity") != "" {
		sev, ids = status.Parse(form.Get("min_severity")), channelsOf(form)
	}

	e := &editAlert{ID: id, Service: views[view].Service, Kind: rules[at].Kind, To: sendToView(chans, ids), Paused: !rules[at].Enabled}
	e.Severities = severities(sev)

	return e
}

// AlertEdit is POST /app/alerts/{id}.
func (h *Handlers) AlertEdit(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	form := httpx.From(ctx).Form

	id, err := pathID(ctx)
	if err == nil {
		err = h.EditAlert(ctx, s, id, status.Parse(form.Get("min_severity")), channelsOf(form))
	}

	if err != nil {
		return h.dashboard(ctx, s, map[string]any{"EditID": id}, err)
	}

	return h.done(ctx, s, "alert_changed", nil)
}

// ChannelEdit is POST /app/channels/{id}: its name.
func (h *Handlers) ChannelEdit(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	id, err := pathID(ctx)
	if err == nil {
		err = h.RenameChannel(ctx, s, id, httpx.From(ctx).Form.Get("name"))
	}

	if err != nil {
		return h.dashboard(ctx, s, map[string]any{"EditID": id}, err)
	}

	return h.done(ctx, s, "channel_changed", nil)
}

// undoNotice is a notice with the way to take the removal back.
func undoNotice(notice string, undo uint64) string {
	if undo == 0 {
		return notice
	}

	return notice + "&undo=" + strconv.FormatUint(undo, 10)
}

// UndoRemoval is POST /app/alerts/undo and POST /app/channels/undo.
func (h *Handlers) UndoRemoval(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	id, _ := strconv.ParseUint(httpx.From(ctx).Form.Get("undo"), 10, 64)

	r, err := h.Undo(ctx, s, id)
	if err != nil {
		return h.done(ctx, s, "", err)
	}

	if r.Channel != nil {
		return h.done(ctx, s, "channel_back", nil)
	}

	return h.done(ctx, s, "alerts_back&n="+strconv.Itoa(len(r.Rules)), nil)
}

// SetAlertRetry sets what sends an alert that did not arrive again. The
// dispatcher is built after the handlers, as for SetChannelTest.
func (h *Handlers) SetAlertRetry(f func(ctx context.Context, teamID, deliveryID uint64) (daily bool, err error)) {
	h.alertRetry = f
}

// AlertRetry is POST /app/history/{id}/retry.
func (h *Handlers) AlertRetry(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	daily := false

	id, err := pathID(ctx)
	if err == nil {
		daily, err = h.RetryAlert(ctx, s, id)
	}

	if daily {
		return h.done(ctx, s, "alert_daily", err)
	}

	return h.done(ctx, s, "alert_resent", err)
}

// ---- the history ----

// sentView is one line of the history.
type sentView struct {
	ID      uint64
	When    string
	Subject string
	URL     string // the incident's page, "" for an alert about none
	Service string
	Channel string
	Target  string
	Result  string
	Pill    string
	Why     string
	Retry   bool
}

// eventWords name an alert sent before its heading was kept.
var eventWords = map[string]string{
	"opened": "A problem started", "updated": "A problem changed", "resolved": "Recovered", "ongoing": "A problem that was already open",
	"drift": "A model’s answers changed", "test": "Test alert", "check.failing": "Your own check is failing", "check.recovered": "Your own check passes again",
	"service.failing": "Your own service stopped answering", "service.recovered": "Your own service answers again", "service.paused": "We stopped checking your own service",
}

// ofIncident reports whether an event's subject is an incident with a page.
func ofIncident(event string) bool {
	return event == "opened" || event == "updated" || event == "resolved" || event == "ongoing"
}

// sendingFor is how long a send can take. One that has been "sending" for
// longer was cut off by a restart, and nothing says how it ended.
const sendingFor = 5 * time.Minute

const (
	inDailyEmail    = "In the daily email"
	waitingForDaily = "Waiting for the daily email"
)

// sentResult words how a delivery went.
func sentResult(s *Session, a store.SentAlert, now time.Time) (text, pill string) {
	switch a.Status {
	case store.DeliverySent:
		return "Delivered", "pill-ok"
	case store.DeliveryDigested:
		if strings.HasPrefix(a.Event, "service.") {
			return "In one email with others", "pill-ok"
		}

		return inDailyEmail + " of " + s.Day(a.SentAt), "pill-ok"
	case store.DeliveryDigest:
		if a.Kind == "" {
			return "Not sent: you removed the channel", "pill-degraded"
		}

		return waitingForDaily, "pill-nodata"
	case store.DeliveryFailed:
		return "Failed", "pill-major"
	case store.DeliveryCapped:
		if a.Error == store.CappedKept {
			return "Not sent: " + strings.ToLower(keptEmails[:1]) + strings.TrimSuffix(keptEmails[1:], "."), "pill-degraded"
		}

		if a.Error == store.CappedPaid {
			return "Not sent: " + strings.ToLower(paidEmails[:1]) + paidEmails[1:] + " " + strings.TrimSuffix(otherWays, "."), "pill-degraded"
		}

		return "Not sent: over the day’s email limit", "pill-degraded"
	case store.DeliveryLeft:
		return "Not sent: this person left the team", "pill-degraded"
	case store.DeliveryPaused:
		return "Not sent: paused", "pill-degraded"
	}

	if now.Sub(a.CreatedAt) > sendingFor {
		return "Not known: we stopped while sending it", "pill-degraded"
	}

	return "Sending", "pill-nodata"
}

// keptEmails is why an update was not emailed while emails were left.
const keptEmails = "The day’s last emails are kept for new and resolved incidents."

// paidEmails is the same for an alert to a team that has Pro for free. What
// follows the full stop is what it can do.
const (
	paidEmails = "The day’s last emails are kept for accounts that pay."
	otherWays  = "Alerts to Slack, Discord, Google Chat and webhooks have no such limit."
)

// sentQuery is what the address of the history asks for.
type sentQuery struct {
	store.SentFilter
	Before uint64
}

// sentQueryOf reads it. A value that means nothing is left out.
func sentQueryOf(q url.Values) sentQuery {
	s := sentQuery{SentFilter: store.SentFilter{Failed: q.Get("result") == "failed"}}
	s.Channel, _ = strconv.ParseUint(q.Get("channel"), 10, 64)
	s.Before, _ = strconv.ParseUint(q.Get("before"), 10, 64)

	return s
}

func (q sentQuery) encode() string {
	v := url.Values{}
	if q.Failed {
		v.Set("result", "failed")
	}

	if q.Channel != 0 {
		v.Set("channel", strconv.FormatUint(q.Channel, 10))
	}

	if q.Before != 0 {
		v.Set("before", strconv.FormatUint(q.Before, 10))
	}

	return v.Encode()
}

// history fills the page of sent alerts.
func (h *Handlers) history(ctx *gofr.Context, s *Session, data map[string]any, note func(error)) {
	if h.d.Alerts == nil {
		return
	}

	q := sentQueryOf(httpx.From(ctx).Query)

	list, more, err := h.SentAlerts(ctx, s, q.SentFilter, q.Before)
	note(err)

	names, _ := h.serviceNames()
	now := h.d.Now()
	views := make([]sentView, 0, len(list))

	for _, a := range list {
		v := sentView{ID: a.ID, When: s.When(a.CreatedAt), Subject: a.Subject, Service: names[a.ServiceID], Channel: a.Channel, Target: a.Target, Retry: a.CanRetry}
		v.Result, v.Pill = sentResult(s, a, now)
		v.Why = undelivered(a.Error)

		if a.Status == store.DeliveryCapped {
			v.Why = "" // the result says it
		}

		// The pill stays short: what it was about goes under it.
		if short, reason, ok := strings.Cut(v.Result, ": "); ok {
			v.Result, v.Why = short, capital(reason)+"."
		} else if v.Result == waitingForDaily {
			v.Result, v.Why = "Waiting", "For the daily email."
		} else if day, ok := strings.CutPrefix(v.Result, inDailyEmail+" of "); ok {
			v.Result, v.Why = inDailyEmail, "Sent "+day+"."
		}

		if v.Subject == "" {
			if v.Subject = eventWords[a.Event]; v.Subject == "" {
				v.Subject = "Alert"
			}
		}

		if ofIncident(a.Event) && a.IncidentID != 0 {
			v.URL = "/incidents/" + strconv.FormatUint(a.IncidentID, 10)
		}

		switch {
		case a.Kind != "":
			v.Channel = ChannelName(store.AlertChannel{Kind: a.Kind, Name: a.Name, Target: a.Target})
		case v.Channel == "":
			v.Channel = "A channel"
		}

		if a.Kind == "" {
			v.Channel += " (removed)"
		}

		views = append(views, v)
	}

	at := func(before uint64) string {
		p := q
		p.Before = before

		if e := p.encode(); e != "" {
			return "?" + e
		}

		return ""
	}

	data["Sent"], data["SentFailed"], data["SentChannel"] = views, q.Failed, q.Channel
	data["SentFiltered"] = q.SentFilter != (store.SentFilter{})
	data["SentQuery"] = at(q.Before)
	data["CanResend"] = h.alertRetry != nil

	if more {
		data["SentOlder"] = "/app/history" + at(list[len(list)-1].ID)
	}

	if q.Before != 0 {
		data["SentNewest"] = "/app/history" + at(0)
	}
}

// alertPanels adds the panels of the alerts and channels pages that are open
// or can be: the choice of channels, the alert or channel being edited, and
// the way to take back a removal.
func (h *Handlers) alertPanels(ctx *gofr.Context, s *Session, section string, data, extra map[string]any,
	views []alertView, rules []store.AlertRule, chans []store.AlertChannel, note func(error)) {
	ex := httpx.From(ctx)

	// A new alert goes to every channel. After a refusal the choice stays.
	var picked []uint64
	if extra["PickOpen"] == true {
		picked = channelsOf(ex.Form)
	}

	data["PickTo"] = sendToView(chans, picked)

	id, _ := strconv.ParseUint(ex.Query.Get("edit"), 10, 64)
	if v, ok := extra["EditID"].(uint64); ok {
		id = v
	}

	if id != 0 {
		switch section {
		case "alerts":
			if e := alertEditor(id, views, rules, chans, ex.Form); e != nil {
				data["Edit"] = e
			}
		case "channels":
			for _, c := range data["Channels"].([]channelView) {
				if c.ID == id {
					if _, refused := extra["EditID"]; refused {
						c.Called = ex.Form.Get("name")
					}

					data["Edit"] = c
				}
			}
		}
	}

	// Offered only while it would work: a page that is opened again later
	// does not offer what is over.
	if undo, _ := strconv.ParseUint(ex.Query.Get("undo"), 10, 64); undo != 0 && (section == "alerts" || section == "channels") {
		ok, err := h.d.Alerts.CanUndo(ctx, s.TeamID, undo)
		note(err)

		if ok {
			data["Undo"] = undo
		}
	}
}

// answeredWith is what a delivery notes when the other side refused it.
var answeredWith = regexp.MustCompile(`^endpoint answered (\d{3}) \(([^()\s]+)\)$`)

// undelivered says why an alert did not arrive, as its reader needs it: an
// address that is gone has to be added again.
func undelivered(why string) string {
	m := answeredWith.FindStringSubmatch(why)
	if m == nil {
		// A host keeps its small letter.
		if first, _, _ := strings.Cut(why, " "); strings.Contains(first, ".") {
			return why
		}

		return capital(why)
	}

	if m[1] == "404" || m[1] == "410" {
		return m[2] + " no longer knows this address (" + m[1] + "). Add the channel again."
	}

	return m[2] + " answered with an error (" + m[1] + ")."
}
