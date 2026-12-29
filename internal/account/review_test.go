package account

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/myservices/mstest"
	"github.com/opensi-health/opensi-health/internal/store"
)

// A call that the plan has no room for changes nothing.
func TestAlertMeIsTakenWholeOrNotAtAll(t *testing.T) {
	r := newConnectRig(t)
	ctx := context.Background()
	held := []string{r.refs[0].Slug, r.refs[1].Slug, r.refs[2].Slug}

	if _, err := r.h.AlertMe(ctx, r.s, held, nil); err != nil {
		t.Fatal(err)
	}

	before := r.kept()

	if _, err := r.h.AlertMe(ctx, r.s, []string{r.refs[0].Slug, r.refs[3].Slug}, yes(true)); err == nil {
		t.Fatal("a fourth service on Free")
	}

	if got := r.kept(); len(got) != 3 || got[0].MinSeverity != before[0].MinSeverity {
		t.Errorf("something changed: %+v", got)
	}

	if _, err := r.h.StopAlertsAbout(ctx, r.s, r.refs[2].Slug); err != nil {
		t.Fatal(err)
	}

	if _, err := r.h.AlertMe(ctx, r.s, []string{r.refs[2].Slug, r.refs[3].Slug}, nil); err == nil || r.kept()[2].Enabled || len(r.kept()) != 3 {
		t.Errorf("a paused one started beside a new one there is no room for: %v, %+v", err, r.kept())
	}
}

// What is paused is not said to be sent, wherever the site says who is told.
func TestThePagesSayWhatAPauseStops(t *testing.T) {
	r := newConnectRig(t)
	ctx := context.Background()

	if _, err := r.h.AlertMe(ctx, r.s, []string{r.refs[0].Slug}, nil); err != nil {
		t.Fatal(err)
	}

	place := r.places()[0]

	if _, err := r.h.StopPlace(ctx, r.s, idText(place.ID)); err != nil {
		t.Fatal(err)
	}

	page := r.view("/app/alerts")
	if !strings.Contains(page, "Alert not sent") || !strings.Contains(page, "Your channels are paused") {
		t.Error("the list does not say the alert is not sent")
	}

	chans := r.places()
	views := r.h.alertViews(r.kept(), chans, nil, map[uint32]string{}, nil)

	if !views[0].Nowhere || views[0].To != "Nowhere, paused" {
		t.Errorf("sent to %q", views[0].To)
	}

	if got := channelNames(nil, chans); got != "Nowhere, paused" {
		t.Errorf("a service's alerts go to %q", got)
	}

	if got := pickChannels(chans, nil); !strings.Contains(got[0].Label, "(paused)") {
		t.Errorf("the choice does not say it is paused: %q", got[0].Label)
	}

	r.h.d.My = myservices.NewManager(myservices.NewRunner(myservices.Options{Repo: mstest.New(), Limits: ServiceLimits}))

	list, err := r.h.WatchList(ctx, r.s)
	if err != nil || len(list.Channels) != 0 || !slices.Equal(list.Paused, []string{"Email"}) {
		t.Errorf("%+v, %v", list, err)
	}

	r.h.channelTest = func(context.Context, uint64, uint64, Plan) error { return nil }

	if _, err := r.h.TestAlerts(ctx, r.s); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Errorf("a test with every place paused: %v", err)
	}

	if got := alertDelivery(r.s, chans, false); !strings.Contains(got, "paused") {
		t.Errorf("with no alert yet: %q", got)
	}

	// An alert that is paused is offered again, not listed as alerting.
	if err := r.h.PausePlace(ctx, r.s, place.ID, false); err != nil {
		t.Fatal(err)
	}

	if _, err := r.h.StopAlertsAbout(ctx, r.s, r.refs[0].Slug); err != nil {
		t.Fatal(err)
	}

	if page = r.view("/app/alerts"); strings.Contains(page, "Already alerting") {
		t.Error("a paused alert is said to be alerting")
	}

	if text, _ := sentResult(r.s, store.SentAlert{Status: store.DeliveryPaused, CreatedAt: time.Now()}, time.Now()); text != "Not sent: paused" {
		t.Errorf("the history says %q", text)
	}
}

// One address is one place, however two calls fall.
func TestOneAddressIsOnePlace(t *testing.T) {
	r := newConnectRig(t)
	ctx := context.Background()

	// Another call stores the address while this one is under way.
	r.h.SetGuests(&meanwhile{fakeGuests: r.g, do: func() {
		if _, err := r.h.d.Alerts.AddChannel(ctx, ChannelInput{TeamID: r.s.TeamID, Plan: r.s.Plan, Kind: ChannelSlack, URL: slackHook}); err != nil {
			t.Fatal(err)
		}
	}})

	got, err := r.h.AddPlace(ctx, r.s, slackHook, "", "")
	if err != nil || !got.Had || len(r.places()) != 1 {
		t.Errorf("%+v, %v, %d places", got, err, len(r.places()))
	}

	// The site's form waits for the same lock.
	done := r.h.addingPlace(r.s.TeamID)
	added := make(chan struct{})

	go func() {
		defer close(added)

		_, _ = r.h.AddChannel(ctx, r.s, NewChannel{Kind: ChannelSlack, URL: slackHook + "2"})
	}()

	select {
	case <-added:
		t.Error("the site added a channel past the lock")
	case <-time.After(100 * time.Millisecond):
	}

	done()
	<-added
}

type meanwhile struct {
	*fakeGuests
	do func()
}

func (m *meanwhile) Greet(ctx context.Context, kind, target string) error {
	m.do()

	return m.fakeGuests.Greet(ctx, kind, target)
}

// An app gets what its consent page named, and no more than it asked for.
func TestAG5OnlyWhatThePageNamed(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.signIn("ada@example.com")
	_, reg := r.register("Claude", claudeBack)
	client := reg["client_id"].(string)

	for _, c := range []struct {
		name, asked, shown string
		alerts             bool
	}{
		{"everything", AllScopes, AllScopes, true},
		{"a page from before it named them", AllScopes, "", false},
		{"projects alone", AppScope, AppScope, false},
		{"projects alone, another page's field", AppScope, AllScopes, false},
	} {
		_, ask, _ := r.authorize(askOf(client, claudeBack, "scope", c.asked))

		page, err := r.req(r.h.AppConsentPage, withAsk(exchange(cookie, nil), ask), "")
		if err != nil {
			t.Fatal(err)
		}

		text := html(t, page)
		if said := strings.Contains(text, "set and pause alerts about services"); said != (c.asked == AllScopes) {
			t.Errorf("%s: the page names alerts: %v", c.name, said)
		}

		form := url.Values{"csrf": {r.look(cookie).CSRF}, "ask": {HashToken(ask.Value)}, "do": {"allow"}, "scopes": {c.shown}}
		ex := withAsk(exchange(cookie, form), ask)

		if _, err := r.req(r.h.AppConsent, ex, ""); err != nil {
			t.Fatal(err)
		}

		back, err := url.Parse(strings.TrimPrefix(ex.ResponseHeader("Refresh"), "0; url="))
		if err != nil {
			t.Fatal(err)
		}

		_, got := r.token(tradeForm(client, back.Query().Get("code")))
		scope, _ := got["scope"].(string)

		if strings.Contains(scope, AlertScope) != c.alerts || !strings.Contains(scope, AppScope) {
			t.Errorf("%s: granted %q", c.name, scope)
		}
	}
}

// Where no agent has an account and none can open one, there is no claim page.
func TestAG7NoClaimPageWhereAgentsNeverWere(t *testing.T) {
	r := newAgentRig(t)
	o := r.open("198.51.100.7")

	// Switched off, a link that was given still works.
	r.h.d.AgentSignup = false
	r.hold(o.Claim)

	if !r.h.AgentsHere(context.Background()) {
		t.Error("the account is not seen")
	}

	fresh := newAgentRig(t)
	fresh.h.d.AgentSignup = false

	for _, path := range []string{claimPath + "?token=" + strings.Repeat("a", 64), claimPath} {
		out, ex, err := fresh.claim(path, "", nil, nil)
		if err == nil || statusOf(err) != 404 || cookieNamed(ex, claimCookie) != nil || !strings.Contains(html(t, out), "There is nothing to claim here") {
			t.Errorf("%s: %v, cookie %v", path, err, cookieNamed(ex, claimCookie))
		}
	}
}

// Each website is told by the places it picked, and none picked is all.
func TestAWebsiteIsToldByItsOwnPlaces(t *testing.T) {
	r := newConnectRig(t)
	ctx := context.Background()

	if _, err := r.h.AlertMe(ctx, r.s, []string{r.refs[0].Slug}, nil); err != nil {
		t.Fatal(err)
	}

	mail := r.places()[0].ID

	if _, err := r.h.AddChannel(ctx, r.s, NewChannel{Kind: ChannelSlack, URL: slackHook}); err != nil {
		t.Fatal(err)
	}

	slack := r.places()[1].ID

	if _, err := r.h.StopPlace(ctx, r.s, idText(slack)); err != nil {
		t.Fatal(err)
	}

	repo := mstest.New()
	repo.Rows[1] = &store.Service{ID: 1, TeamID: r.s.TeamID, Name: "a-slack-only", Channels: []uint64{slack}}
	repo.Rows[2] = &store.Service{ID: 2, TeamID: r.s.TeamID, Name: "b-everywhere"}
	repo.Lives[2] = store.ServiceLive{State: uint8(myservices.NotAnswering)}
	r.h.d.My = myservices.NewManager(myservices.NewRunner(myservices.Options{Repo: repo, Limits: ServiceLimits}))

	list, err := r.h.WatchList(ctx, r.s)
	if err != nil || len(list.Projects) != 2 {
		t.Fatalf("%+v, %v", list, err)
	}

	of := map[string]Places{}
	for _, w := range list.Projects {
		of[w.View.Name] = w.Places
	}

	if got := of["a-slack-only"]; len(got.Channels) != 0 || !slices.Equal(got.Paused, []string{"Slack"}) {
		t.Errorf("slack only: %+v", got)
	}

	if got := of["b-everywhere"]; !slices.Equal(got.Channels, []string{"Email"}) || len(got.Emails) != 1 || !got.MailOnly {
		t.Errorf("everywhere: %+v", got)
	}

	now, err := r.h.MyAlerts(ctx, r.s)
	if err != nil || now.Websites != 2 {
		t.Errorf("%d websites, %v", now.Websites, err)
	}

	// Resuming a place while a website is down says it is not told again.
	ex := exchange(r.cookie, url.Values{"csrf": {r.s.CSRF}})
	ex.Path = "/app/channels/x/resume"

	if err := r.h.PausePlace(ctx, r.s, mail, true); err != nil {
		t.Fatal(err)
	}

	out, err := r.req(r.h.ChannelPause, ex, idText(mail))
	if to, ok := out.(response.Redirect); err != nil || !ok || !strings.Contains(to.URL, "channel_resumed_down") {
		t.Errorf("resume: %+v, %v", out, err)
	}
}

// Nobody waits for the lock of another team.
func TestAPlaceLockIsOneTeams(t *testing.T) {
	r := newConnectRig(t)
	done := r.h.addingPlace(1)

	for id := uint64(2); id < 40; id++ {
		r.h.addingPlace(id)()
	}

	done()

	if n := len(r.h.agents.adding.by); n != 0 {
		t.Errorf("%d locks are kept", n)
	}
}
