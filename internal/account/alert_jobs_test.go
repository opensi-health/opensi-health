package account

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// alertsRig is a signed-in owner with two alerts and three channels.
type alertsRig struct {
	*auditRig
	cookie string
	s      *Session
}

func newAlertsRig(t *testing.T) *alertsRig {
	t.Helper()

	r := &alertsRig{auditRig: newAuditRig(t, 30)}
	r.cookie, r.s = r.signIn("ada@example.com")

	r.alerts.next = 50
	r.alerts.rules = []store.AlertRule{
		{ID: 1, TeamID: r.s.TeamID, ServiceID: 1, Kind: store.RuleStatus, MinSeverity: uint8(status.Degraded)},
		{ID: 2, TeamID: r.s.TeamID, ServiceID: 2, Kind: store.RuleStatus, MinSeverity: uint8(status.Major), Channels: []uint64{12}},
		{ID: 3, TeamID: r.s.TeamID + 100, ServiceID: 1, Kind: store.RuleStatus, MinSeverity: uint8(status.Degraded)},
	}
	r.alerts.channels = []store.AlertChannel{
		{ID: 11, TeamID: r.s.TeamID, Kind: ChannelEmail, Target: "ada@example.com"},
		{ID: 12, TeamID: r.s.TeamID, Kind: ChannelSlack, Name: "Payments", Target: "hooks.slack.com ••••aaaa"},
		{ID: 13, TeamID: r.s.TeamID, Kind: ChannelSlack, Target: "hooks.slack.com ••••bbbb"},
		{ID: 14, TeamID: r.s.TeamID + 100, Kind: ChannelSlack, Name: "Theirs", Target: "hooks.slack.com ••••cccc"},
	}

	return r
}

// told are the services whose open incident the team would be told of.
func (r *alertsRig) told() *[]uint32 {
	var ids []uint32

	r.h.SetStatusAlertAdded(func(_ context.Context, team uint64, service uint32) {
		if team == r.s.TeamID {
			ids = append(ids, service)
		}
	})

	return &ids
}

func (r *alertsRig) see(path string, query url.Values) string {
	r.t.Helper()

	out, err := r.getAt(r.h.Dashboard, r.cookie, path, query)
	if err != nil {
		r.t.Fatalf("GET %s?%s: %v", path, query.Encode(), err)
	}

	return html(r.t, out)
}

func contains(t *testing.T, page string, want ...string) {
	t.Helper()

	for _, w := range want {
		if !strings.Contains(page, w) {
			t.Errorf("the page does not say %q", w)
		}
	}
}

// INV-I85: an alert is edited in place: what it alerts from and where it
// goes, for the team's own alert only.
func TestI85AnAlertIsEdited(t *testing.T) {
	r := newAlertsRig(t)

	// The panel shows the alert as it is, and only the team's own.
	page := r.see("/app/alerts", url.Values{"edit": {"2"}})
	contains(t, page, `id="edit-alert"`, `action="/app/alerts/2"`, `value="major-outage" selected`,
		`name="channel" value="12" checked`, "Payments", `value="some" class="some" checked`, "Every channel")

	if strings.Contains(page, "Theirs") {
		t.Error("the choice shows another team's channel")
	}

	for _, id := range []string{"3", "999", "x", ""} {
		if strings.Contains(r.see("/app/alerts", url.Values{"edit": {id}}), `id="edit-alert"`) {
			t.Errorf("edit=%s opened a panel", id)
		}
	}

	edit := func(id string, form url.Values) (any, error) {
		return r.post(r.h.AlertEdit, r.cookie, "/app/alerts/"+id, form, id)
	}

	out, err := edit("1", url.Values{"min_severity": {"partial-outage"}, "to": {"some"}, "channel": {"13", "junk"}})
	if err != nil || location(t, out) != "/app/alerts?msg=alert_changed" {
		t.Fatalf("edit: %v, %v", out, err)
	}

	if got := r.alerts.rules[0]; got.MinSeverity != uint8(status.Partial) || !reflect.DeepEqual(got.Channels, []uint64{13}) {
		t.Errorf("the alert is %+v", got)
	}

	// Back to every channel. The channels still ticked are not sent to.
	if _, err := edit("1", url.Values{"min_severity": {"partial-outage"}, "to": {"all"}, "channel": {"13"}}); err != nil {
		t.Fatal(err)
	}

	if got := r.alerts.rules[0].Channels; got != nil {
		t.Errorf("sent to %v, want every channel", got)
	}

	// Another team's alert is not found, and stays as it was.
	theirs := r.alerts.rules[2]
	if _, err := edit("3", url.Values{"min_severity": {"major-outage"}, "to": {"all"}}); statusOf(err) != http.StatusNotFound {
		t.Errorf("another team's alert: %v, want 404", err)
	}

	if !reflect.DeepEqual(r.alerts.rules[2], theirs) {
		t.Error("another team's alert changed")
	}
}

// A refused edit says why in the panel, with what was chosen still chosen.
func TestI85ARefusedEditKeepsTheChoice(t *testing.T) {
	r := newAlertsRig(t)

	out, err := r.post(r.h.AlertEdit, r.cookie, "/app/alerts/1", url.Values{"min_severity": {"major-outage"}, "to": {"some"}}, "1")

	page := refusedPage(t, out, err)
	contains(t, page, `id="edit-alert"`, `id="edit-error"`, "Pick at least one channel", `value="major-outage" selected`, `value="some" class="some" checked`)

	if strings.Contains(page, `id="error"`) {
		t.Error("the reason is said twice")
	}

	if r.alerts.rules[0].MinSeverity != uint8(status.Degraded) {
		t.Error("a refused edit changed the alert")
	}
}

// refusedPage is the page a refused form is answered with.
func refusedPage(t *testing.T, out any, err error) string {
	t.Helper()

	if err == nil || out == nil {
		t.Fatalf("not refused with a page: %v, %v", out, err)
	}

	return html(t, out)
}

// INV-I86: an alert goes to every channel unless some were chosen for it,
// and the list says where each goes, and which goes nowhere.
func TestI86WhereAnAlertGoes(t *testing.T) {
	r := newAlertsRig(t)

	page := r.see("/app/alerts", nil)
	contains(t, page, "Sent to", `data-l="Sent to" class="sub r-w">Every channel<`, `data-l="Sent to" class="sub r-w">Payments<`,
		"Some alerts go only to the channels you chose for them.")

	// Its only channel goes: the question says so first, and the list after.
	out, err := r.post(r.h.asks(r.h.askChannel(), r.h.ChannelDelete), r.cookie, "/app/channels/12/delete", url.Values{"ask": {"1"}}, "12")
	if err != nil {
		t.Fatal(err)
	}

	contains(t, html(t, out), "1 alert goes only there: it will be sent nowhere until you choose another channel for it.")

	if _, err := r.post(r.h.ChannelDelete, r.cookie, "/app/channels/12/delete", nil, "12"); err != nil {
		t.Fatal(err)
	}

	contains(t, r.see("/app/alerts", nil), `<span class="pill pill-degraded">Nowhere</span>`)

	// With one channel and no choice made there is nothing to choose.
	r.alerts.channels, r.alerts.rules = r.alerts.channels[:1], r.alerts.rules[:1]

	page = r.see("/app/alerts", nil)
	for _, no := range []string{"Sent to", `name="to"`, "Some alerts go only"} {
		if strings.Contains(page, no) {
			t.Errorf("one channel, and the page has %q", no)
		}
	}
}

// New alerts take the choice of the form, and a refused pick keeps it.
func TestI86NewAlertsTakeTheChoice(t *testing.T) {
	r := newAlertsRig(t)
	r.alerts.rules = nil

	n, err := r.h.AddAlerts(context.Background(), r.s, AlertPick{Services: []string{"openai"}, Channels: []uint64{12}})
	if err != nil || n != 1 || !reflect.DeepEqual(r.alerts.rules[0].Channels, []uint64{12}) {
		t.Fatalf("added %d, %+v, %v", n, r.alerts.rules, err)
	}

	out, err := r.post(r.h.AlertAdd, r.cookie, "/app/alerts", url.Values{"to": {"some"}, "channel": {"13"}}, "")
	page := refusedPage(t, out, err)
	contains(t, page, `id="pick-error"`, `name="channel" value="13" checked`)
}

// INV-I87: a removal can be taken back for ten minutes, by its team, once.
func TestI87ARemovalIsTakenBack(t *testing.T) {
	r := newAlertsRig(t)
	was := r.alerts.rules[1]

	out, err := r.post(r.h.AlertDelete, r.cookie, "/app/alerts/2/delete", nil, "2")
	if err != nil {
		t.Fatal(err)
	}

	u, err := url.Parse(location(t, out))
	if err != nil || u.Path != "/app/alerts" || u.Query().Get("msg") != "alert_deleted" {
		t.Fatalf("sent to %v, %v", u, err)
	}

	undo := u.Query().Get("undo")
	contains(t, r.see("/app/alerts", u.Query()), "Alert removed.", `action="/app/alerts/undo"`, `name="undo" value="`+undo+`"`)

	// Not another team's to take back, or to be offered.
	bobCookie, _ := r.signIn("bob@example.com")
	if _, err := r.post(r.h.UndoRemoval, bobCookie, "/app/alerts/undo", url.Values{"undo": {undo}}, ""); statusOf(err) != http.StatusNotFound {
		t.Errorf("another team: %v, want 404", err)
	}

	form := url.Values{"undo": {undo}}

	out, err = r.post(r.h.UndoRemoval, r.cookie, "/app/alerts/undo", form, "")
	if err != nil || location(t, out) != "/app/alerts?msg=alerts_back&n=1" {
		t.Fatalf("undo: %v, %v", out, err)
	}

	if got := r.alerts.rules[len(r.alerts.rules)-1]; !reflect.DeepEqual(got, was) {
		t.Errorf("back as %+v, was %+v", got, was)
	}

	contains(t, r.see("/app/alerts", url.Values{"msg": {"alerts_back"}, "n": {"1"}}), "1 alert put back.")

	if _, err := r.post(r.h.UndoRemoval, r.cookie, "/app/alerts/undo", form, ""); statusOf(err) != http.StatusNotFound {
		t.Errorf("a second undo: %v, want 404", err)
	}

	// The page opened again no longer offers it.
	if page := r.see("/app/alerts", u.Query()); strings.Contains(page, `id="undo"`) {
		t.Error("what is over is still offered")
	}
}

func TestI87AChannelIsTakenBack(t *testing.T) {
	r := newAlertsRig(t)

	out, err := r.post(r.h.ChannelDelete, r.cookie, "/app/channels/12/delete", nil, "12")
	if err != nil {
		t.Fatal(err)
	}

	u, _ := url.Parse(location(t, out))
	contains(t, r.see("/app/channels", u.Query()), "Channel removed.", `action="/app/channels/undo"`)

	out, err = r.post(r.h.UndoRemoval, r.cookie, "/app/channels/undo", url.Values{"undo": {u.Query().Get("undo")}}, "")
	if err != nil || location(t, out) != "/app/channels?msg=channel_back" {
		t.Fatalf("undo: %v, %v", out, err)
	}

	contains(t, r.see("/app/alerts", nil), `data-l="Sent to" class="sub r-w">Payments<`)
}

// The panel of an alert and of a channel saves and removes. Enter presses the
// first button of a form, so Save comes before Remove, and Remove asks first.
func TestThePanelsSaveBeforeTheyRemove(t *testing.T) {
	r := newAlertsRig(t)

	for page, id := range map[string]string{"/app/alerts": "2", "/app/channels": "12"} {
		body := r.see(page, url.Values{"edit": {id}})
		_, panel, _ := strings.Cut(body, `<div class="panel open"`)
		save, remove := strings.Index(panel, `type="submit">Save</button>`), strings.Index(panel, `>Remove</button>`)

		if save < 0 || remove < save || strings.Count(panel[:save], "<button") != 1 {
			t.Errorf("%s: Save at %d and Remove at %d, want Save to be the first button", page, save, remove)
		}

		contains(t, panel, `name="ask" value="1" formaction="`+page+"/"+id+`/delete"`)
	}
}

// INV-I88: a channel can be named, and is called that wherever it is listed.
func TestI88AChannelHasAName(t *testing.T) {
	r := newAlertsRig(t)

	contains(t, r.see("/app/channels", url.Values{"edit": {"12"}}), `id="edit-channel"`, `action="/app/channels/12"`, `value="Payments"`)

	if strings.Contains(r.see("/app/channels", url.Values{"edit": {"14"}}), `id="edit-channel"`) {
		t.Error("another team's channel can be opened")
	}

	name := func(id, name string) (any, error) {
		return r.post(r.h.ChannelEdit, r.cookie, "/app/channels/"+id, url.Values{"name": {name}}, id)
	}

	if out, err := name("13", "On call"); err != nil || location(t, out) != "/app/channels?msg=channel_changed" {
		t.Fatalf("rename: %v, %v", out, err)
	}

	contains(t, r.see("/app/channels", nil), "On call", "Payments", "Edit the On call channel")

	out, err := name("13", "Payments")
	contains(t, refusedPage(t, out, err), `id="edit-error"`, "already have a channel with that name", `value="Payments"`)

	if _, err := name("14", "Mine"); statusOf(err) != http.StatusNotFound || r.alerts.channels[3].Name != "Theirs" {
		t.Errorf("another team's channel: %v", err)
	}
}

// INV-I89: the history lists what was sent, says how each went, and offers
// to send again only what did not arrive.
func TestI89TheHistoryOfSentAlerts(t *testing.T) {
	r := newAlertsRig(t)
	r.h.SetAlertRetry(func(context.Context, uint64, uint64) (bool, error) { return false, nil })

	contains(t, r.see("/app/history", nil), "Nothing sent yet")

	now := r.clk.now()
	r.alerts.sent = []store.SentAlert{
		{ID: 9, ChannelID: 12, IncidentID: 4, ServiceID: 1, Event: "opened", Subject: "OpenAI: Partial outage", Channel: "Payments", Kind: ChannelSlack,
			Name: "Payments", Target: "hooks.slack.com ••••aaaa", Status: store.DeliveryFailed, Error: "The endpoint answered 500.", CreatedAt: now, CanRetry: true},
		{ID: 8, ChannelID: 99, ServiceID: 1, Event: "resolved", IncidentID: 4, Channel: "Old room", Status: store.DeliverySent, CreatedAt: now, SentAt: now},
		{ID: 7, ChannelID: 11, Event: "test", Kind: ChannelEmail, Target: "ada@example.com", Status: store.DeliveryDigest, CreatedAt: now},
		{ID: 6, ChannelID: 11, Event: "opened", Kind: ChannelEmail, Target: "ada@example.com", Status: store.DeliveryCapped, Error: "long words", CreatedAt: now},
		{ID: 5, ChannelID: 11, Event: "opened", Kind: ChannelEmail, Target: "ada@example.com", Status: store.DeliveryPending, CreatedAt: now.Add(-time.Hour)},
		{ID: 2, ChannelID: 11, Event: "updated", Kind: ChannelEmail, Target: "ada@example.com", Status: store.DeliveryCapped, Error: store.CappedKept, CreatedAt: now},
		{ID: 3, ChannelID: 11, Event: "opened", Kind: ChannelEmail, Target: "ada@example.com", Status: store.DeliveryCapped, Error: store.CappedPaid, CreatedAt: now},
		{ID: 4, ChannelID: 98, Event: "opened", Channel: "Old address", Status: store.DeliveryDigest, CreatedAt: now},
	}

	page := r.see("/app/history", nil)
	contains(t, page, `href="/incidents/4">OpenAI: Partial outage`, "The endpoint answered 500.", "Old room (removed)", "Delivered", "Waiting</span>", "For the daily email.",
		"Not sent</span>", "Over the day’s email limit.", "The day’s last emails are kept for new and resolved incidents.", "The day’s last emails are kept for accounts that pay. Alerts to Slack, Discord, Google Chat and webhooks have no such limit.", "Old address (removed)", "You removed the channel.", "Not known</span>", "We stopped while sending it.", "Test alert", `action="/app/history/9/retry"`)

	if n := strings.Count(page, "For the daily email."); n != 2 {
		t.Errorf("%d alerts wait for the daily email, want the one whose channel is there, worded for a phone and a wide screen", n)
	}

	if n := strings.Count(page, "/retry"); n != 1 {
		t.Errorf("%d alerts can be sent again, want 1", n)
	}

	page = r.see("/app/history", url.Values{"result": {"failed"}, "channel": {"12"}})
	contains(t, page, "OpenAI: Partial outage", `action="/app/history/9/retry?channel=12&amp;result=failed"`)

	if strings.Contains(page, "Old room") {
		t.Error("the filter let another channel through")
	}

	contains(t, r.see("/app/history", url.Values{"channel": {"13"}}), "No sent alert matches.")
}

func TestI89TheHistoryHasPages(t *testing.T) {
	r := newAlertsRig(t)

	for id := uint64(60); id > 0; id-- {
		r.alerts.sent = append(r.alerts.sent, store.SentAlert{ID: id, ChannelID: 12, Event: "opened", Subject: "No. " + strconv.FormatUint(id, 10) + ".",
			Kind: ChannelSlack, Status: store.DeliverySent, CreatedAt: r.clk.now()})
	}

	page := r.see("/app/history", nil)
	contains(t, page, "No. 60.", "No. 36.", `href="/app/history?before=36" rel="next"`)

	if strings.Contains(page, "No. 35.") || strings.Contains(page, ">Newest<") {
		t.Error("the first page holds more than a page")
	}

	contains(t, r.see("/app/history", url.Values{"before": {"36"}}), "No. 35.", "No. 11.", `?before=11"`, `href="/app/history">Newest`)

	if strings.Contains(r.see("/app/history", url.Values{"before": {"11"}}), ">Older<") {
		t.Error("the last page has an older one")
	}
}

// Sending again says how it went, and keeps the filters.
func TestI89SendingAgain(t *testing.T) {
	r := newAlertsRig(t)

	var (
		asked  [2]uint64
		daily  bool
		failed error
	)

	r.h.SetAlertRetry(func(_ context.Context, team, id uint64) (bool, error) {
		asked = [2]uint64{team, id}

		return daily, failed
	})

	again := func() (any, error) {
		r.clk.add(time.Minute)

		return r.post(r.h.AlertRetry, r.cookie, "/app/history/9/retry", nil, "9")
	}

	if out, err := again(); err != nil || location(t, out) != "/app/history?msg=alert_resent" || asked != [2]uint64{r.s.TeamID, 9} {
		t.Errorf("sent: %v, %v, asked for %v", out, err, asked)
	}

	daily = true
	if out, err := again(); err != nil || location(t, out) != "/app/history?msg=alert_daily" {
		t.Errorf("daily: %v, %v", out, err)
	}

	daily, failed = false, errors.New("The endpoint answered 404.")

	out, err := again()
	contains(t, refusedPage(t, out, err), "It still did not go through: The endpoint answered 404.")

	failed = httpx.NotFound("That alert cannot be sent again.")
	if _, err := again(); statusOf(err) != http.StatusNotFound {
		t.Errorf("one that cannot be: %v, want 404", err)
	}
}

// "Send again" is limited: one alert once a minute, and ten an hour for a
// team, whatever becomes of them.
func TestI89SendingAgainIsLimited(t *testing.T) {
	r := newAlertsRig(t)
	sent := 0

	r.h.SetAlertRetry(func(context.Context, uint64, uint64) (bool, error) {
		sent++

		return false, errors.New("endpoint answered 500")
	})

	again := func(id int) (any, error) {
		return r.post(r.h.AlertRetry, r.cookie, "/app/history/"+strconv.Itoa(id)+"/retry", nil, strconv.Itoa(id))
	}

	limited := func(id int, words string) {
		t.Helper()

		had := sent

		out, err := again(id)
		if statusOf(err) != http.StatusTooManyRequests || sent != had {
			t.Fatalf("alert %d: %v, sent %d times", id, err, sent-had)
		}

		contains(t, html(t, out), words)
	}

	tried := func(id int) {
		t.Helper()

		had := sent
		if _, err := again(id); statusOf(err) != http.StatusBadRequest || sent != had+1 {
			t.Fatalf("alert %d: %v, sent %d times", id, err, sent-had)
		}
	}

	tried(1)
	limited(1, "You sent this alert again less than a minute ago. Wait a minute, then try again.")
	r.clk.add(time.Minute)
	tried(1)

	for id := 2; id < 10; id++ {
		tried(id)
	}

	limited(10, "You can send 10 alerts again in an hour. Try again later.")
	r.clk.add(time.Hour)
	tried(10)
}

// An alert that is put back, or that now tells of more or goes to more
// channels, is told of an incident that is open already, as a new one is. A
// change that takes something away is not, and neither is a drift alert.
func TestI85AChangedAlertIsToldOfAnOpenIncident(t *testing.T) {
	r := newAlertsRig(t)
	told := r.told()

	edit := func(what string, want bool, sev string, channels ...string) {
		t.Helper()

		*told = nil
		form := url.Values{"min_severity": {sev}}

		if len(channels) > 0 {
			form["to"], form["channel"] = []string{"some"}, channels
		}

		if _, err := r.post(r.h.AlertEdit, r.cookie, "/app/alerts/2", form, "2"); err != nil {
			t.Fatalf("%s: %v", what, err)
		}

		if got := len(*told) == 1 && (*told)[0] == 2; got != want || len(*told) > 1 {
			t.Errorf("%s: told of %v, want told %v", what, *told, want)
		}
	}

	edit("nothing changed", false, "major-outage", "12")
	edit("from a lower level", true, "degraded", "12")
	edit("from a higher level", false, "major-outage", "12")
	edit("to one more channel", true, "major-outage", "12", "13")
	edit("to one fewer", false, "major-outage", "13")
	edit("to every channel", true, "major-outage")
	edit("to some again", false, "major-outage", "11")

	// Several at once: only the one that was lowered.
	r.alerts.rules = append(r.alerts.rules, store.AlertRule{ID: 4, TeamID: r.s.TeamID, ServiceID: 2, Kind: store.RuleDrift, MinSeverity: uint8(status.Major)})
	*told = nil

	if _, err := r.post(r.h.AlertBulk, r.cookie, "/app/alerts/bulk",
		url.Values{"action": {"severity"}, "min_severity": {"partial-outage"}, "id": {"1", "2", "4"}}, ""); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(*told, []uint32{2}) {
		t.Errorf("a change of three told of %v, want 2", *told)
	}

	// Removed and put back.
	*told = nil

	_, undo, err := r.h.RemoveAlerts(context.Background(), r.s, []uint64{1, 4})
	if err != nil || len(*told) != 0 {
		t.Fatalf("removing told of %v, %v", *told, err)
	}

	if _, err := r.h.Undo(context.Background(), r.s, undo); err != nil || !reflect.DeepEqual(*told, []uint32{1}) {
		t.Errorf("putting back told of %v, %v; want 1", *told, err)
	}
}

// A channel that is put back is told of what is open on the services of the
// alerts that reach it, as an alert that is put back is.
func TestAChannelPutBackIsToldOfOpenIncidents(t *testing.T) {
	r := newAlertsRig(t)

	for channel, want := range map[uint64][]uint32{12: {1, 2}, 13: {1}} {
		undo, err := r.h.RemoveChannel(r.ctx, r.s, channel)
		if err != nil {
			t.Fatal(err)
		}

		told := r.told()

		if _, err := r.h.Undo(r.ctx, r.s, undo); err != nil {
			t.Fatal(err)
		}

		if !reflect.DeepEqual(*told, want) {
			t.Errorf("channel %d: told of services %v, want %v", channel, *told, want)
		}
	}
}

// An undo is promised only where the plan would take the alerts again.
func TestNoUndoIsPromisedWhereThePlanWouldRefuseIt(t *testing.T) {
	r := newAlertsRig(t)

	limit := LimitsFor(Free).MaxAlertServices
	rules := func(services int) {
		r.alerts.rules = nil
		for i := range services {
			r.alerts.rules = append(r.alerts.rules, store.AlertRule{ID: uint64(i + 1), TeamID: r.s.TeamID, ServiceID: uint32(i + 1), Kind: "status"})
		}
	}

	s := *r.s
	s.Plan = Free

	rules(limit)

	if !r.h.fitsBack(r.ctx, &s, []uint64{1}) {
		t.Error("within the plan, an alert can't be put back")
	}

	// After a downgrade there are more than the plan covers.
	rules(limit + 2)

	if r.h.fitsBack(r.ctx, &s, []uint64{1}) {
		t.Error("over the plan, the removed alert is said to fit again")
	}

	// Another alert keeps the service covered, so nothing is added back.
	r.alerts.rules = append(r.alerts.rules, store.AlertRule{ID: 99, TeamID: r.s.TeamID, ServiceID: 1, Kind: "drift"})

	if !r.h.fitsBack(r.ctx, &s, []uint64{1}) {
		t.Error("an alert for a service that stays covered can't be put back")
	}
}
