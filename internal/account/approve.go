package account

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// Slack and Discord can hand over a webhook themselves: the person picks a
// channel on their page and presses Allow. That needs an app of ours in each,
// so the two are off until their client ID and secret are set, and pasting an
// address works all the same.

// ApprovalApp is our app at Slack or at Discord.
type ApprovalApp struct {
	ClientID, Secret string
	Scope            string
	// AuthURL is their page, TokenURL where its code is exchanged.
	AuthURL, TokenURL string
}

// approvalApps reads the two from the configuration. One without both values
// is left out.
func approvalApps(cfg Getter) map[string]*ApprovalApp {
	out := map[string]*ApprovalApp{}

	for kind, a := range map[string]ApprovalApp{
		ChannelSlack: {ClientID: cfg.Get("SLACK_CLIENT_ID"), Secret: cfg.Get("SLACK_CLIENT_SECRET"), Scope: "incoming-webhook",
			AuthURL: "https://slack.com/oauth/v2/authorize", TokenURL: "https://slack.com/api/oauth.v2.access"},
		ChannelDiscord: {ClientID: cfg.Get("DISCORD_CLIENT_ID"), Secret: cfg.Get("DISCORD_CLIENT_SECRET"), Scope: "webhook.incoming",
			AuthURL: "https://discord.com/oauth2/authorize", TokenURL: "https://discord.com/api/oauth2/token"},
	} {
		if a.ClientID = strings.TrimSpace(a.ClientID); a.ClientID == "" {
			continue
		}

		if a.Secret = strings.TrimSpace(a.Secret); a.Secret == "" {
			continue
		}

		out[kind] = &a
	}

	return out
}

// ApprovalHosts are the sites a form of the setup page may lead to. A browser
// holds a form to the policy through every redirect, and Slack sends people
// on to their workspace's own address.
func ApprovalHosts(cfg Getter) []string {
	var out []string

	apps := approvalApps(cfg)

	if apps[ChannelSlack] != nil {
		out = append(out, "https://slack.com", "https://*.slack.com")
	}

	if apps[ChannelDiscord] != nil {
		out = append(out, "https://discord.com")
	}

	return out
}

// approval is our app of a kind, or nil when it is not set up here.
func (h *Handlers) approval(kind string) *ApprovalApp {
	if h.connect == nil || !h.guestsOn() {
		return nil
	}

	return h.connect.apps[kind]
}

const (
	stateCookie = "opensi_connect"
	// stateTTL is how long an approval may take. Slack's code lives as long.
	stateTTL = 10 * time.Minute
	// answerMax bounds the answer read from Slack or Discord.
	answerMax = 64 << 10
)

// approvalState is what was picked before the person left for the other
// site. It waits in a sealed cookie; only its State travels.
type approvalState struct {
	State, Kind string
	Services    []string
	Serious     bool
	// Team is the signed-in team that asked, 0 for nobody.
	Team  uint64
	Until time.Time
}

func (h *Handlers) callbackURL(kind string) string {
	return h.d.BaseURL + "/connect/" + kind + "/callback"
}

func (h *Handlers) startApproval(ctx *gofr.Context, st approvalState) (any, error) {
	app := h.approval(st.Kind)
	st.State, st.Until = httpx.Token(32), h.d.Now().Add(stateTTL)

	sealed, err := h.seal(st)
	if err != nil {
		return nil, err
	}

	httpx.From(ctx).SetCookie(&http.Cookie{
		Name: stateCookie, Value: sealed, Path: "/connect", HttpOnly: true, Secure: h.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(stateTTL / time.Second),
	})

	return redirect(app.AuthURL + "?" + url.Values{
		"client_id": {app.ClientID}, "scope": {app.Scope}, "response_type": {"code"},
		"redirect_uri": {h.callbackURL(st.Kind)}, "state": {st.State},
	}.Encode())
}

// Approve is GET /connect/{kind}: "Add to Slack" on the dashboard.
func (h *Handlers) Approve(ctx *gofr.Context) (any, error) {
	kind := ctx.PathParam("kind")
	if h.approval(kind) == nil {
		return nil, httpx.NotFound("Not found.")
	}

	s, _ := h.Session(ctx)
	if s == nil {
		return redirect(SetupPath)
	}

	return h.startApproval(ctx, approvalState{Kind: kind, Team: s.TeamID})
}

// Approved is GET /connect/{kind}/callback: Slack or Discord sent the person
// back, with a code or with a no.
func (h *Handlers) Approved(ctx *gofr.Context) (any, error) {
	kind := ctx.PathParam("kind")

	app := h.approval(kind)
	if app == nil {
		return nil, httpx.NotFound("Not found.")
	}

	ex := httpx.From(ctx)
	sealed := ex.Cookie(stateCookie)

	// The address holds the code: no link on the page passes it on.
	ex.SetHeader("Referrer-Policy", "strict-origin")

	// The state is single use whatever happens next.
	h.clearCookie(ctx, stateCookie, "/connect")

	var st approvalState

	known := h.open(sealed, &st) && st.Kind == kind && !h.d.Now().After(st.Until)
	name := ChannelLabel(kind, "")

	fail := func(err error) (any, error) {
		if known && st.Team != 0 {
			if s, _ := h.Session(ctx); s != nil {
				return h.dashboard(ctx, s, nil, err)
			}
		}

		return h.setupPage(ctx, h.asked(st.Services), st.Serious, nil, err)
	}

	// Pressing Cancel comes back without a state from Slack, so it is read
	// before the state is checked. It changes nothing.
	if ex.Query.Get("error") != "" {
		kept := ""
		if known && len(st.Services) != 0 {
			kept = " Your picks are still here."
		}

		return fail(httpx.BadRequest("Nothing was connected: " + name + " says it was cancelled or not allowed." + kept))
	}

	if !known || subtle.ConstantTimeCompare([]byte(ex.Query.Get("state")), []byte(st.State)) != 1 {
		return fail(httpx.BadRequest("That took too long, or it began in another browser. Nothing was connected. Press " + name + " again."))
	}

	if st.Team == 0 {
		if !h.connect.perVisitor.Allow(network(ex.IP)) {
			return fail(errSetups)
		}

		if !h.connect.perInstance.Allow("all") {
			return fail(errBusy)
		}
	}

	in, err := h.exchange(ctx, app, kind, ex.Query.Get("code"))
	if err != nil {
		h.d.Logger.Errorf("account: %s approval: %v", kind, err)

		return fail(httpx.BadRequest(name + " did not hand over a channel. Nothing was connected. Try again in a minute."))
	}

	// The webhook exists by now. When it is not kept, it is deleted.
	drop := func(err error) (any, error) {
		if in.Ours {
			h.connect.guests.DropWebhook(ctx, in.URL)
		}

		return fail(err)
	}

	if st.Team != 0 {
		return h.approvedForTeam(ctx, st.Team, in, drop)
	}

	in.Services, in.Serious = h.asked(st.Services), st.Serious

	return h.connected(ctx, in, drop)
}

// approvedForTeam adds the channel to the signed-in team that asked for it,
// and sends it a test.
func (h *Handlers) approvedForTeam(ctx *gofr.Context, team uint64, in GuestInput, fail func(error) (any, error)) (any, error) {
	s, _ := h.Session(ctx)
	if s == nil || s.TeamID != team || h.d.Alerts == nil {
		return fail(httpx.BadRequest("You signed out, or changed team, on the way. Nothing was connected."))
	}

	had := map[uint64]bool{}

	before, err := h.d.Alerts.Channels(ctx, s.TeamID)
	if err != nil {
		return fail(err)
	}

	for _, c := range before {
		had[c.ID] = true
	}

	if _, err = h.d.Alerts.AddChannel(ctx, ChannelInput{TeamID: s.TeamID, Plan: s.Plan, Kind: in.Kind, URL: in.URL, Place: in.Place, Key: in.Key}); err != nil {
		h.audit(ctx, s, ActChannelAdd, targetChannel, 0, "", err)

		return fail(err)
	}

	chanID, hint := h.newChannel(ctx, s, had)
	h.audit(ctx, s, ActChannelAdd, targetChannel, chanID, hint, nil)
	h.track(s, "alert_channel_added", nil)

	// The test is what shows it works. A failed one is on the list, beside
	// the channel, with its reason.
	msg := "channel_untested"

	if after, err := h.d.Alerts.Channels(ctx, s.TeamID); err == nil && h.channelTest != nil {
		for _, c := range after {
			if !had[c.ID] && h.channelTest(ctx, s.TeamID, c.ID, s.Plan) == nil {
				msg = "channel_connected"
			}
		}
	}

	return redirect("/app/channels?msg=" + msg)
}

// approvalAnswer is the part of either site's answer that is read. Slack
// answers 200 with ok false for a refusal.
type approvalAnswer struct {
	OK    *bool  `json:"ok"`
	Error string `json:"error"`
	Team  struct {
		ID string `json:"id"`
	} `json:"team"`
	Slack struct {
		Channel   string `json:"channel"`
		ChannelID string `json:"channel_id"`
		URL       string `json:"url"`
	} `json:"incoming_webhook"`
	Discord struct {
		URL       string `json:"url"`
		ChannelID string `json:"channel_id"`
	} `json:"webhook"`
}

// exchange trades the code for the webhook. The access token that comes with
// it is not kept: nothing here needs it.
func (h *Handlers) exchange(ctx context.Context, app *ApprovalApp, kind, code string) (GuestInput, error) {
	in := GuestInput{Kind: kind}

	if code == "" {
		return in, errors.New("no code came back")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, app.TokenURL, strings.NewReader(url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {h.callbackURL(kind)},
	}.Encode()))
	if err != nil {
		return in, err
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(url.QueryEscape(app.ClientID), url.QueryEscape(app.Secret))

	resp, err := h.connect.http.Do(req)
	if err != nil {
		return in, err
	}
	defer resp.Body.Close()

	var a approvalAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, answerMax)).Decode(&a); err != nil {
		// The body can hold a token, so it is never quoted.
		return in, fmt.Errorf("answered %d with a body that does not read", resp.StatusCode)
	}

	if resp.StatusCode != http.StatusOK || a.Error != "" || (a.OK != nil && !*a.OK) {
		return in, fmt.Errorf("answered %d, %q", resp.StatusCode, shortWord(a.Error))
	}

	switch kind {
	case ChannelSlack:
		in.URL, in.Place = a.Slack.URL, placeName(a.Slack.Channel)
		if a.Team.ID != "" && a.Slack.ChannelID != "" {
			in.Key = "slack " + a.Team.ID + " " + a.Slack.ChannelID
		}
	case ChannelDiscord:
		in.URL, in.Ours = a.Discord.URL, true
		// Discord gives the channel's number and not its name.
		if n := len(a.Discord.ChannelID); n > 4 {
			in.Place = "Discord channel ••••" + a.Discord.ChannelID[n-4:]
			in.Key = "discord " + a.Discord.ChannelID
		}
	}

	if in.URL == "" {
		return in, errors.New("the answer holds no webhook")
	}

	return in, nil
}

// placeName is a channel's name as a page shows it: one line, not too long.
func placeName(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > 80 {
		r = append(r[:79], '…')
	}

	return string(r)
}

// shortWord keeps an error code and nothing longer for the log.
func shortWord(s string) string {
	if len(s) > 64 || strings.ContainsAny(s, " \r\n\t") {
		return "an error"
	}

	return s
}
