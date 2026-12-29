package account

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

func (r *connectRig) kept() []store.AlertRule {
	list, _ := r.alerts.Rules(context.Background(), r.s.TeamID)

	return list
}

func (r *connectRig) places() []store.AlertChannel {
	list, _ := r.alerts.Channels(context.Background(), r.s.TeamID)

	return list
}

func yes(b bool) *bool { return &b }

// AG1: an app sets alerts by the names people use, says what it does not
// know, and never sets one that could not be sent.
func TestAG1AlertsByName(t *testing.T) {
	r := newConnectRig(t)
	ctx := context.Background()
	a, b := r.refs[0], r.refs[1]

	got, err := r.h.AlertMe(ctx, r.s, []string{a.Slug, strings.ToUpper(b.Name), a.Name, "no such thing"}, nil)
	if err != nil || len(got.Added) != 2 || len(got.Kept) != 0 || !slices.Equal(got.Unknown, []string{"no such thing"}) {
		t.Fatalf("%+v, %v", got, err)
	}

	if list := r.kept(); len(list) != 2 || list[0].MinSeverity != uint8(status.Degraded) {
		t.Fatalf("rules %+v", list)
	}

	// The first alert brings the person's own address, as on the site.
	if list := r.places(); len(list) != 1 || list[0].Kind != ChannelEmail {
		t.Errorf("places %+v", list)
	}

	// Again: nothing is added, and only what is asked for changes.
	if got, err = r.h.AlertMe(ctx, r.s, []string{a.Slug}, nil); err != nil || len(got.Kept) != 1 || len(got.Added) != 0 {
		t.Errorf("again: %+v, %v", got, err)
	}

	if got, err = r.h.AlertMe(ctx, r.s, []string{a.Slug}, yes(true)); err != nil || len(got.Changed) != 1 || len(got.Kept) != 0 || r.kept()[0].MinSeverity != uint8(status.Partial) {
		t.Errorf("only serious: %+v, %v", r.kept(), err)
	}

	if _, err = r.h.AlertMe(ctx, r.s, []string{a.Slug}, nil); err != nil || r.kept()[0].MinSeverity != uint8(status.Partial) {
		t.Errorf("left out, it changed: %+v, %v", r.kept(), err)
	}

	// Past Free's three nothing is added.
	if _, err = r.h.AlertMe(ctx, r.s, []string{r.refs[2].Slug, r.refs[3].Slug}, nil); err == nil || len(r.kept()) != 2 {
		t.Errorf("past the plan: %v, %d rules", err, len(r.kept()))
	}

	if got, err = r.h.AlertMe(ctx, r.s, []string{"nothing", " "}, nil); err != nil || len(got.Unknown) != 1 {
		t.Errorf("only unknown: %+v, %v", got, err)
	}

	if _, err = r.h.AlertMe(ctx, r.s, make([]string, alertNames+1), nil); err == nil {
		t.Error("no limit on names")
	}

	if _, err = r.h.AddPlace(ctx, r.s, "ops@example.com", "", ""); err == nil || !strings.Contains(err.Error(), "by email are set up by a person") {
		t.Errorf("an email address as a place: %v", err)
	}

	now, err := r.h.MyAlerts(ctx, r.s)
	if err != nil || !now.Reaches || !now.Alerts[0].OnlyMail || !now.Daily || now.Covered != 2 || now.Limit != 3 || len(now.Alerts) != 2 {
		t.Errorf("my alerts: %+v, %v", now, err)
	}
}

// AG2: what an app stops is paused. It stays, the site shows it with a way
// to start it again, the log says it, and it uses none of the plan.
func TestAgentsPauseAndNothingIsRemoved(t *testing.T) {
	r := newConnectRig(t)
	ctx := context.Background()

	if _, err := r.h.AlertMe(ctx, r.s, []string{r.refs[0].Slug, r.refs[1].Slug}, nil); err != nil {
		t.Fatal(err)
	}

	r.told = nil

	if ref, err := r.h.StopAlertsAbout(ctx, r.s, r.refs[0].Name); err != nil || ref.ID != r.refs[0].ID {
		t.Fatalf("%+v, %v", ref, err)
	}

	id := r.kept()[0].ID

	if list := r.kept(); len(list) != 2 || list[0].Enabled || !list[1].Enabled {
		t.Fatalf("rules %+v", list)
	}

	if now, _ := r.h.MyAlerts(ctx, r.s); now.Covered != 1 || !now.Alerts[0].Paused {
		t.Errorf("%+v", now)
	}

	page := r.view("/app/alerts")
	if !strings.Contains(page, "Alert paused") || !strings.Contains(page, `action="/app/alerts/`+idText(id)+`/resume"`) {
		t.Error("the site does not show the pause, or no way out of it")
	}

	for _, name := range []string{"no such thing", r.refs[4].Slug} {
		if _, err := r.h.StopAlertsAbout(ctx, r.s, name); err == nil {
			t.Errorf("stopped %q", name)
		}
	}

	// The person's own button, with their token.
	press := func(h string, id uint64, csrf string) error {
		ex := exchange(r.cookie, url.Values{"csrf": {csrf}})
		ex.Path = h

		run := r.h.AlertPause
		if strings.HasPrefix(h, "/app/channels") {
			run = r.h.ChannelPause
		}

		_, err := r.req(run, ex, idText(id))

		return err
	}

	if err := press("/app/alerts/x/resume", id, "forged"); err == nil || r.kept()[0].Enabled {
		t.Errorf("resumed with a forged token: %v", err)
	}

	if err := press("/app/alerts/x/resume", id, r.s.CSRF); err != nil || !r.kept()[0].Enabled || !slices.Contains(r.told, r.refs[0].ID) {
		t.Errorf("resume: %v, %+v, told %v", err, r.kept(), r.told)
	}

	if err := press("/app/alerts/x/pause", id, r.s.CSRF); err != nil || r.kept()[0].Enabled {
		t.Errorf("pause: %v", err)
	}

	// Asking for it again starts it again.
	if got, err := r.h.AlertMe(ctx, r.s, []string{r.refs[0].Slug}, nil); err != nil || len(got.Added) != 1 || !r.kept()[0].Enabled || len(r.kept()) != 2 {
		t.Errorf("%+v, %v, %+v", got, err, r.kept())
	}

	// It starts as it was: what the person chose for it is not lost.
	if err := r.h.EditAlert(ctx, r.s, id, status.Major, []uint64{r.places()[0].ID}); err != nil {
		t.Fatal(err)
	}

	if _, err := r.h.StopAlertsAbout(ctx, r.s, r.refs[0].Slug); err != nil {
		t.Fatal(err)
	}

	if _, err := r.h.AlertMe(ctx, r.s, []string{r.refs[0].Slug}, nil); err != nil {
		t.Fatal(err)
	}

	if a := r.kept()[0]; !a.Enabled || a.MinSeverity != uint8(status.Major) || len(a.Channels) != 1 {
		t.Errorf("started again as another alert: %+v", a)
	}

	// The log says that an app did it.
	app := *r.s
	app.App = "Claude"

	if _, err := r.h.StopAlertsAbout(ctx, &app, r.refs[0].Slug); err != nil {
		t.Fatal(err)
	}

	if page := r.pages(r.cookie, "/app/settings?tab=activity"); !strings.Contains(page, "You, through Claude") {
		t.Error("the log does not say which app paused it")
	}

	if _, err := r.h.AlertMe(ctx, r.s, []string{r.refs[0].Slug}, nil); err != nil {
		t.Fatal(err)
	}

	// A place.
	place := r.places()[0]
	if c, err := r.h.StopPlace(ctx, r.s, "email"); err != nil || c != place.Target || r.places()[0].Enabled {
		t.Fatalf("%q, %v", c, err)
	}

	if now, _ := r.h.MyAlerts(ctx, r.s); now.Reaches || !now.Places[0].Paused {
		t.Errorf("with its one place paused: %+v", now)
	}

	if page = r.view("/app/channels"); !strings.Contains(page, ">Paused") || !strings.Contains(page, `action="/app/channels/`+idText(place.ID)+`/resume"`) {
		t.Error("the site does not show the paused place")
	}

	if page = r.view("/app/alerts"); !strings.Contains(page, "Your channels are paused, so no alert is sent.") {
		t.Error("the alerts page does not say that nothing is sent")
	}

	// An alert added now does not bring the email back: somebody paused it.
	if _, err := r.h.AlertMe(ctx, r.s, []string{r.refs[2].Slug}, nil); err != nil || len(r.places()) != 1 {
		t.Errorf("%v, %+v", err, r.places())
	}

	if err := press("/app/channels/x/resume", place.ID, r.s.CSRF); err != nil || !r.places()[0].Enabled {
		t.Errorf("resume: %v", err)
	}

	if _, err := r.h.StopPlace(ctx, r.s, "999"); err == nil {
		t.Error("stopped a place that is not there")
	}

	seen := map[string]bool{}
	for _, row := range r.audit.all() {
		seen[row.Action] = true
	}

	for _, act := range []string{ActAlertPause, ActAlertResume, ActChannelPause, ActChannelResume} {
		if !seen[act] {
			t.Errorf("the log has no %s", act)
		}
	}

	if seen[ActAlertDelete] || seen[ActChannelDelete] {
		t.Error("something was removed")
	}
}

// AG3: an address of one's own is added only once the code sent there comes
// back, within its minutes and tries, to the account that asked.
func TestAG3AnOwnPlaceIsProven(t *testing.T) {
	r := newConnectRig(t)
	ctx := context.Background()

	add := func(code string) (PlaceAdded, error) { return r.h.AddPlace(ctx, r.s, ownHook, "Ops", code) }

	got, err := add("")
	if err != nil || !got.Waiting || got.ID != 0 || len(r.places()) != 0 || len(r.g.codes) != 1 {
		t.Fatalf("%+v, %v, %+v", got, err, r.places())
	}

	if strings.Contains(got.Shown, "abcdefgh") {
		t.Errorf("the answer shows the address: %q", got.Shown)
	}

	// Another account cannot use it.
	_, bob := r.signIn("bob@example.com")
	if _, err := r.h.AddPlace(ctx, bob, ownHook, "", r.g.codes[0]); err == nil {
		t.Error("another account used the code")
	}

	for range codeTries {
		if _, err := add("000000"); err == nil {
			t.Fatal("a wrong code was taken")
		}
	}

	if _, err := add(r.g.codes[0]); err == nil || len(r.places()) != 0 {
		t.Fatal("the code works after too many wrong ones")
	}

	if _, err := add(""); err != nil {
		t.Fatal(err)
	}

	code := r.g.codes[1]
	if got, err = add(" " + code[:3] + " " + code[3:]); err != nil || got.Waiting || got.Secret == "" || got.ID == 0 || len(r.places()) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}

	if got, err = add(""); err != nil || !got.Had || got.Resumed || got.Secret != "" || len(r.g.codes) != 2 {
		t.Errorf("again: %+v, %v", got, err)
	}

	// Paused, it is started again without a new code: it was proven.
	if _, err := r.h.StopPlace(ctx, r.s, idText(r.places()[0].ID)); err != nil {
		t.Fatal(err)
	}

	if got, err = add(""); err != nil || !got.Resumed || !r.places()[0].Enabled {
		t.Errorf("resumed: %+v, %v", got, err)
	}

	// After its minutes a code is gone.
	clock := time.Now()
	r.h.connect.waiting.now = func() time.Time { return clock }
	other := ownHook + "-another"

	if _, err := r.h.AddPlace(ctx, r.s, other, "", ""); err != nil {
		t.Fatal(err)
	}

	clock = clock.Add(codeTTL + time.Second)

	if _, err := r.h.AddPlace(ctx, r.s, other, "", r.g.codes[2]); err == nil {
		t.Error("an old code was taken")
	}
}

// AG3: Slack, Discord and Google Chat addresses are secrets of their channel:
// ready once a message arrived, and not stored when it did not.
func TestAG3AChannelsAddressTakesAMessage(t *testing.T) {
	r := newConnectRig(t)
	ctx := context.Background()

	r.g.failure = httpx.BadRequest("The test did not arrive: hooks.slack.com answered 404. Nothing was saved.")

	if _, err := r.h.AddPlace(ctx, r.s, slackHook, "", ""); err == nil || len(r.places()) != 0 {
		t.Fatalf("%v, %+v", err, r.places())
	}

	r.g.failure = nil

	if got, err := r.h.AddPlace(ctx, r.s, slackHook, "", ""); err != nil || got.Waiting || got.ID == 0 || len(r.g.greeted) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}

	for _, bad := range []string{"", "http://alerts.example.com/x", "https://alerts.example.com:8443/x", "https://a.example/" + strings.Repeat("x", addressMax)} {
		if _, err := r.h.AddPlace(ctx, r.s, bad, "", ""); err == nil {
			t.Errorf("took %.40q", bad)
		}
	}

	r.h.connect.guests = nil
	if _, err := r.h.AddPlace(ctx, r.s, discordHook, "", ""); err == nil {
		t.Error("added with nothing to send by")
	}
}

// AG4: new places and the codes for them are limited.
func TestAG4PlacesAreBounded(t *testing.T) {
	r := newConnectRig(t)
	ctx := context.Background()

	tried := 0

	for i := range placesPerHour + 3 {
		if _, err := r.h.AddPlace(ctx, r.s, "https://h"+string(rune('a'+i))+".example.com/x", "", ""); err == nil {
			tried++
		}
	}

	if tried != placesPerHour || len(r.g.codes) != placesPerHour {
		t.Errorf("%d tries, %d codes", tried, len(r.g.codes))
	}

	_, bob := r.signIn("bob@example.com")
	n := len(r.g.codes)

	for range 8 {
		_, _ = r.h.AddPlace(ctx, bob, ownHook, "", "")
	}

	if got := len(r.g.codes) - n; got != 5 {
		t.Errorf("one address got %d codes in an hour", got)
	}
}

// AG5: a connection from before alerts covers the person's own projects
// alone, and one allowed now covers both, as its page says.
func TestAG5WhatAnAppWasAllowed(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.signIn("ada@example.com")

	_, reg := r.register("Claude", claudeBack)
	_, ask, _ := r.authorize(askOf(reg["client_id"].(string), claudeBack))

	page, err := r.req(r.h.AppConsentPage, withAsk(exchange(cookie, nil), ask), "")
	if err != nil {
		t.Fatal(err)
	}

	if text := html(t, page); !strings.Contains(text, "set and pause alerts about services") || !strings.Contains(text, "add and pause the places your alerts go to") {
		t.Error("the page does not say what the app may do with alerts")
	}

	_, access, _ := r.connected(cookie)

	s, err := r.h.AppSession(context.Background(), access)
	if err != nil || !s.May(AppScope) || !s.May(AlertScope) || s.May("other") {
		t.Fatalf("%+v, %v", s, err)
	}

	var nobody *Session
	if nobody.May(AppScope) || (&Session{}).May(AlertScope) || (&Session{Scope: AppScope}).May(AlertScope) {
		t.Error("allowed more than was")
	}
}
