package account

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

func teamRow(id uint64, plan string) store.Team {
	return store.Team{ID: id, Name: "team", OwnerID: 1, Plan: plan}
}

// tmplRenderer renders the real content templates, without the site layout.
type tmplRenderer struct {
	t *template.Template
}

func newRenderer(t *testing.T) tmplRenderer {
	t.Helper()

	// The functions the site gives these templates (internal/web funcs.go),
	// as far as the tests need them: icons draw nothing here.
	fm := template.FuncMap{
		"theName":  func(n string) string { return n },
		"icon":     func(string) template.HTML { return "" },
		"dot":      func(string) template.HTML { return "" },
		"floor":    func(catalog.Category) string { return "" },
		"asset":    func(name string) string { return "/static/" + name },
		"kindName": func(k string) string { return k },
		"lower":    strings.ToLower,
		"count":    countWord,
		"join":     strings.Join,
		"logo":     func(string) string { return "" },
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[kv[i].(string)] = kv[i+1]
			}

			return m
		},
	}

	tm, err := template.New("app").Funcs(fm).ParseGlob("../../web/templates/app_*.html")
	if err != nil {
		t.Fatalf("content templates do not parse: %v", err)
	}

	// What the site shares between its pages (internal/web New).
	if tm, err = tm.ParseFiles("../../web/templates/services_parts.html"); err != nil {
		t.Fatalf("the parts of My services do not parse: %v", err)
	}

	return tmplRenderer{tm}
}

func (r tmplRenderer) Page(_ *gofr.Context, name string, data map[string]any) (any, error) {
	var buf bytes.Buffer
	if err := r.t.ExecuteTemplate(&buf, name, data); err != nil {
		return nil, err
	}

	return httpx.HTML(buf.Bytes()), nil
}

// fakeAlerts is an in-memory account.Alerts with the same team scoping.
type fakeAlerts struct {
	next     uint64
	rules    []store.AlertRule
	channels []store.AlertChannel
	// How often the rules and channels were read, and each batch added.
	ruleReads, channelReads int
	batches                 []int
	// removed are the removals that can be taken back, by what Undo takes.
	removed map[uint64]store.Removed
	sent    []store.SentAlert
	// paused are the rules that are paused, by ID: a rule a test writes down
	// is on.
	// pausedChannels is the same of channels.
	paused, pausedChannels map[uint64]bool
}

func (f *fakeAlerts) Rules(_ context.Context, teamID uint64) ([]store.AlertRule, error) {
	f.ruleReads++

	var out []store.AlertRule

	for _, r := range f.rules {
		if r.TeamID == teamID {
			r.Enabled = !f.paused[r.ID]
			out = append(out, r)
		}
	}

	return out, nil
}

func (f *fakeAlerts) AddRule(_ context.Context, in RuleInput) error {
	for _, r := range f.rules {
		if r.TeamID == in.TeamID && r.ServiceID == in.ServiceID && f.paused[r.ID] {
			delete(f.paused, r.ID)

			return nil
		}
	}

	if err := CanAddAlert(in.Plan, len(f.rules)-len(f.paused)); err != nil {
		return err
	}

	f.next++
	kind := in.Kind
	if kind == "" {
		kind = store.RuleStatus
	}

	f.rules = append(f.rules, store.AlertRule{
		ID: f.next, TeamID: in.TeamID, ServiceID: in.ServiceID, Kind: kind, MinSeverity: uint8(in.MinSeverity), Channels: in.Channels,
	})

	return nil
}

// AddRules mirrors notify.Manager: a pick past the plan is refused whole, and
// a service that has the alert is left as it is.
func (f *fakeAlerts) AddRules(_ context.Context, in []RuleInput) ([]store.AlertRule, error) {
	f.batches = append(f.batches, len(in))

	covered, have := map[uint32]bool{}, map[string]bool{}

	for _, r := range f.rules {
		if r.TeamID == in[0].TeamID {
			covered[r.ServiceID] = true
			have[fmt.Sprintf("%d/%s", r.ServiceID, r.Kind)] = true
		}
	}

	adding := 0

	for _, r := range in {
		if !covered[r.ServiceID] {
			adding++
		}
	}

	if err := CanAddAlerts(in[0].Plan, len(covered), adding); err != nil {
		return nil, err
	}

	var out []store.AlertRule

	for _, r := range in {
		kind := r.Kind
		if kind == "" {
			kind = store.RuleStatus
		}

		if have[fmt.Sprintf("%d/%s", r.ServiceID, kind)] {
			continue
		}

		f.next++
		rule := store.AlertRule{ID: f.next, TeamID: r.TeamID, ServiceID: r.ServiceID, Kind: kind, MinSeverity: uint8(r.MinSeverity), Channels: r.Channels}
		f.rules = append(f.rules, rule)
		out = append(out, rule)
	}

	return out, nil
}

func (f *fakeAlerts) DeleteRules(_ context.Context, teamID uint64, ids []uint64) (int, error) {
	n := len(f.rules)
	f.rules = slices.DeleteFunc(f.rules, func(r store.AlertRule) bool { return r.TeamID == teamID && slices.Contains(ids, r.ID) })

	return n - len(f.rules), nil
}

func (f *fakeAlerts) SetRuleSeverity(_ context.Context, teamID uint64, ids []uint64, sev status.Status) (int, error) {
	n := 0

	for i, r := range f.rules {
		if r.TeamID == teamID && slices.Contains(ids, r.ID) {
			f.rules[i].MinSeverity = uint8(sev)
			n++
		}
	}

	return n, nil
}

func (f *fakeAlerts) Channels(_ context.Context, teamID uint64) ([]store.AlertChannel, error) {
	f.channelReads++

	var out []store.AlertChannel

	for _, c := range f.channels {
		if c.TeamID == teamID {
			c.Enabled = !f.pausedChannels[c.ID]
			out = append(out, c)
		}
	}

	return out, nil
}

func (f *fakeAlerts) AddChannel(_ context.Context, in ChannelInput) (string, error) {
	if err := CanUseChannel(in.Plan, in.Kind); err != nil {
		return "", err
	}

	f.next++
	c := store.AlertChannel{ID: f.next, TeamID: in.TeamID, Kind: in.Kind, Name: in.Name, Target: in.Email, Enabled: true}

	secret := ""

	switch in.Kind {
	case ChannelSlack, ChannelDiscord:
		c.Target = PlaceOf(in.URL)
	case ChannelWebhook:
		c.Target, secret = "hooks.example.com "+Mask(in.URL), "generated-signing-secret"
	}

	f.channels = append(f.channels, c)

	return secret, nil
}

type fakeReq struct {
	ctx context.Context
	id  string
}

func (r fakeReq) Context() context.Context { return r.ctx }
func (fakeReq) Param(string) string        { return "" }
func (r fakeReq) PathParam(string) string  { return r.id }
func (fakeReq) Bind(any) error             { return nil }
func (fakeReq) HostName() string           { return "health.example" }
func (fakeReq) Params(string) []string     { return nil }

type handlerRig struct {
	t      *testing.T
	repo   *fakeRepo
	mail   *fakeMailer
	clk    *clock
	alerts *fakeAlerts
	h      *Handlers
}

func newHandlerRig(t *testing.T, baseURL string) *handlerRig {
	t.Helper()

	r := &handlerRig{t: t, repo: newFakeRepo(), mail: &fakeMailer{}, clk: newClock(), alerts: &fakeAlerts{}}
	r.repo.alerts = r.alerts
	r.h = NewHandlers(Deps{
		Store: r.repo, Alerts: r.alerts, Renderer: newRenderer(t), Mailer: r.mail, Cipher: testCipher(t), Now: r.clk.now,
		BaseURL: baseURL, SessionSecret: "s3cret", AdminEmails: []string{"Root@Example.com"},
		Services: func(slug string) (uint32, string, bool) {
			if slug == "openai" {
				return 7, "OpenAI", true
			}

			return 0, "", false
		},
		ServiceList: func() []ServiceRef {
			return []ServiceRef{
				{ID: 7, Slug: "openai", Name: "OpenAI", Kind: "llm.openai", BaseURL: "https://api.openai.com/v1", Model: "gpt-6-luna"},
				{ID: 8, Slug: "status-only", Name: "Status Only"},
			}
		},
		Official: func(id uint32) (status.Status, bool) { return status.Degraded, id == 7 },
		Billing: BillingConfig{
			StripeSecretKey: "sk", StripeWebhookSecret: whStripe, StripePricePro: "price_pro", StripePriceTeam: "price_team",
		},
	})
	r.h.Probes.resolver = fakeResolver{"api.example.com": {"93.184.216.34"}}
	// The prober registry is empty in this test binary; give it one kind.
	r.h.Probes.SetProbers(map[string]probe.Prober{
		catalog.KindHTTP: &fakeProber{getenv: r.h.Probes.getenv}, "llm.openai": &fakeProber{getenv: r.h.Probes.getenv},
	})

	return r
}

// req runs a handler against a test exchange.
func (r *handlerRig) req(h gofr.Handler, ex *httpx.Exchange, pathID string) (any, error) {
	ctx := httpx.With(context.Background(), ex)

	out, err := h(&gofr.Context{Context: ctx, Request: fakeReq{ctx: ctx, id: pathID}})

	return out, err
}

// page renders a page of the dashboard: path is its address, /app/keys.
func (r *handlerRig) page(path, cookie string) (any, error) {
	ex := exchange(cookie, nil)
	path, query, _ := strings.Cut(path, "?")
	ex.Path = path
	ex.Query, _ = url.ParseQuery(query)

	return r.req(r.h.Dashboard, ex, "")
}

// pages renders pages of the dashboard and joins them.
func (r *handlerRig) pages(cookie string, paths ...string) string {
	r.t.Helper()

	var b strings.Builder

	for _, p := range paths {
		out, err := r.page(p, cookie)
		if err != nil {
			r.t.Fatalf("%s: %v", p, err)
		}

		b.WriteString(html(r.t, out))
	}

	return b.String()
}

// signIn creates an account and returns its cookie and session.
func (r *handlerRig) signIn(email string) (string, *Session) {
	r.t.Helper()

	cookie, err := r.h.Auth.signIn(context.Background(), email, "", "")
	if err != nil {
		r.t.Fatal(err)
	}

	s, err := r.h.Auth.Lookup(context.Background(), cookie)
	if err != nil {
		r.t.Fatal(err)
	}

	return cookie, s
}

func exchange(cookie string, form url.Values) *httpx.Exchange {
	ex := &httpx.Exchange{Header: http.Header{}, Form: form, Query: url.Values{}, IP: "203.0.113.9", Host: "health.example"}
	if cookie != "" {
		ex.Header.Set("Cookie", SessionCookie+"="+cookie)
	}

	return ex
}

func html(t *testing.T, out any) string {
	t.Helper()

	f, ok := out.(response.File)
	if !ok {
		t.Fatalf("response is %T, want an HTML page", out)
	}

	return string(f.Content)
}

func location(t *testing.T, out any) string {
	t.Helper()

	r, ok := out.(response.Redirect)
	if !ok {
		t.Fatalf("response is %T, want a redirect", out)
	}

	return r.URL
}

func TestAppRequiresSignIn(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	gets := map[string]gofr.Handler{"/app": r.h.Dashboard, "/app/billing/checkout": r.h.Checkout}
	posts := map[string]gofr.Handler{
		"/app/alerts": r.h.AlertAdd, "/app/alerts/1/delete": r.h.AlertDelete, "/app/channels": r.h.ChannelAdd,
		"/app/channels/1/delete": r.h.ChannelDelete, "/app/channels/1/test": r.h.ChannelTest, "/app/keys": r.h.KeyAdd, "/app/keys/1/revoke": r.h.KeyRevoke,
		"/app/probes": r.h.ProbeAdd, "/app/probes/1/delete": r.h.ProbeDelete, "/app/team/invite": r.h.TeamInvite,
		"/app/team/switch": r.h.TeamSwitch, "/signout": r.h.Signout,
	}

	for _, set := range []map[string]gofr.Handler{gets, posts} {
		for path, h := range set {
			for _, cookie := range []string{"", "forged-cookie"} {
				out, err := r.req(h, exchange(cookie, url.Values{"name": {"x"}}), "1")
				if err != nil || location(t, out) != "/signin" {
					t.Errorf("%s with cookie %q: %v, %v; want a redirect to /signin", path, cookie, out, err)
				}
			}
		}
	}

	if len(r.repo.keys) != 0 || len(r.repo.targets) != 0 {
		t.Fatal("an unauthenticated request created something")
	}
}

func TestSignedInPostNeedsCSRF(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")
	r.repo.teams[s.TeamID] = teamRow(s.TeamID, "pro")

	for _, token := range []string{"", "wrong", s.CSRF + "0"} {
		out, err := r.req(r.h.KeyAdd, exchange(cookie, url.Values{"name": {"ci"}, "csrf": {token}}), "")
		if statusOf(err) != http.StatusForbidden {
			t.Fatalf("csrf %q: err %v, want 403", token, err)
		}

		if !strings.Contains(html(t, out), "expired") {
			t.Fatalf("csrf %q: page does not explain", token)
		}
	}

	if len(r.repo.keys) != 0 {
		t.Fatal("a key was created without a valid CSRF token")
	}

	// Sign-out is a POST like any other: no token, no sign-out.
	if _, err := r.req(r.h.Signout, exchange(cookie, url.Values{}), ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("sign-out without CSRF: %v", err)
	}

	if len(r.repo.sessions) != 1 {
		t.Fatal("a forged sign-out ended the session")
	}

	out, err := r.req(r.h.KeyAdd, exchange(cookie, url.Values{"name": {"ci"}, "csrf": {s.CSRF}}), "")
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)

	at := strings.Index(page, KeyPrefix)
	if at < 0 || len(r.repo.keys) != 1 {
		t.Fatalf("the new key is not on the page (%d keys stored)", len(r.repo.keys))
	}

	raw := page[at : at+len(KeyPrefix)+48]

	// It is shown once: the next page load has only the prefix.
	out, err = r.page("/app/keys", cookie)
	if err != nil {
		t.Fatal(err)
	}

	if page := html(t, out); strings.Contains(page, raw) || !strings.Contains(page, raw[:12]) {
		t.Fatal("the dashboard should show the key's prefix and never the key")
	}
}

func TestSessionCookieAttributes(t *testing.T) {
	for base, secure := range map[string]bool{"https://health.example": true, "http://localhost:8000": false} {
		r := newHandlerRig(t, base)

		if err := r.h.Auth.RequestMagicLink(context.Background(), "ada@example.com", "203.0.113.9"); err != nil {
			t.Fatal(err)
		}

		_, token, _ := strings.Cut(r.mail.last().Text, "token=")
		token, _, _ = strings.Cut(token, "\n")

		ex, out, err := r.redeem(token, "")
		if err != nil || location(t, out) != "/app" {
			t.Fatalf("magic link: %v, %v", out, err)
		}

		c := cookieNamed(ex, SessionCookie)
		if c == nil {
			t.Fatal("no session cookie set")
		}

		if c.Name != SessionCookie || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure != secure || c.Path != "/" {
			t.Errorf("%s: cookie %+v, want HttpOnly, SameSite=Lax, Secure=%v", base, c, secure)
		}

		if c.MaxAge != 30*24*3600 {
			t.Errorf("cookie lives %ds, want 30 days", c.MaxAge)
		}

		if _, ok := r.repo.sessions[HashToken(c.Value)]; !ok {
			t.Error("the cookie value does not hash to the stored session")
		}

		// The same link a second time signs nobody in.
		ex, out, err = r.open(token, "")
		if statusOf(err) != http.StatusBadRequest || len(ex.ResponseCookies()) != 0 {
			t.Fatalf("replayed link: %v, %d cookies", err, len(ex.ResponseCookies()))
		}

		if !strings.Contains(html(t, out), "already used") {
			t.Error("replayed link: the page does not say why")
		}
	}
}

func TestSignout(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")

	ex := exchange(cookie, url.Values{"csrf": {s.CSRF}})

	out, err := r.req(r.h.Signout, ex, "")
	if err != nil || location(t, out) != "/" {
		t.Fatalf("sign-out: %v, %v", out, err)
	}

	if len(r.repo.sessions) != 0 {
		t.Fatal("the session row survived")
	}

	if c := ex.ResponseCookies(); len(c) != 1 || c[0].MaxAge >= 0 || c[0].Value != "" {
		t.Fatalf("the cookie was not cleared: %+v", c)
	}

	if out, _ := r.req(r.h.Dashboard, exchange(cookie, nil), ""); location(t, out) != "/signin" {
		t.Fatal("the old cookie still opens the dashboard")
	}
}

func TestSigninPost(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	out, err := r.req(r.h.SigninPost, exchange("", url.Values{"email": {"ada@example.com"}}), "")
	if err != nil || !strings.Contains(html(t, out), "Check your inbox") || r.mail.count() != 1 {
		t.Fatalf("sign-in: %v, %d emails", err, r.mail.count())
	}

	// A form posted from another site is refused before any email goes out.
	ex := exchange("", url.Values{"email": {"victim@example.com"}})
	ex.Header.Set("Origin", "https://evil.example")

	if _, err := r.req(r.h.SigninPost, ex, ""); statusOf(err) != http.StatusForbidden || r.mail.count() != 1 {
		t.Fatalf("cross-site sign-in: %v, %d emails", err, r.mail.count())
	}

	out, err = r.req(r.h.SigninPost, exchange("", url.Values{"email": {"nope"}}), "")
	if statusOf(err) != http.StatusBadRequest || !strings.Contains(html(t, out), "email address") {
		t.Fatalf("bad email: %v", err)
	}

	// No Google button without Google credentials.
	out, _ = r.req(r.h.SigninPage, exchange("", nil), "")
	if strings.Contains(html(t, out), "/auth/google") {
		t.Fatal("the Google button is shown without GOOGLE_CLIENT_ID")
	}

	if _, err := r.req(r.h.GoogleStart, exchange("", nil), ""); statusOf(err) != http.StatusNotFound {
		t.Fatalf("/auth/google without credentials: %v", err)
	}
}

func TestDashboardRendersEverySection(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")
	r.repo.teams[s.TeamID] = teamRow(s.TeamID, "team")

	post := func(h gofr.Handler, form url.Values, id string) (any, error) {
		form.Set("csrf", s.CSRF)

		out, err := r.req(h, exchange(cookie, form), id)

		return out, err
	}

	if out, err := post(r.h.AlertAdd, url.Values{"service": {"openai"}, "min_severity": {"major-outage"}}, ""); err != nil ||
		location(t, out) != "/app?msg=alert_added" {
		t.Fatalf("add alert: %v, %v", out, err)
	}

	// The first alert brought an email channel to the visitor's own address.
	if len(r.alerts.channels) != 1 || r.alerts.channels[0].Target != "ada@example.com" {
		t.Fatalf("channels after the first alert: %+v", r.alerts.channels)
	}

	out, err := post(r.h.ChannelAdd, url.Values{"kind": {"webhook"}, "url": {"https://hooks.example.com/in/SECRETPATH9"}}, "")
	if err != nil || !strings.Contains(html(t, out), "generated-signing-secret") {
		t.Fatalf("add webhook: %v", err)
	}

	if out, err := post(r.h.ProbeAdd, url.Values{
		"name": {"prod"}, "kind": {"http"}, "base_url": {"https://api.example.com/health"}, "key": {"sk-customer-secret"},
	}, ""); err != nil || location(t, out) != "/app?msg=probe_added" {
		t.Fatalf("add probe: %v, %v", out, err)
	}

	page := r.pages(cookie, "/app", "/app/alerts", "/app/channels", "/app/checks", "/app/keys", "/app/billing", "/app/settings")

	for _, want := range []string{
		"Alerts", "Channels", "Your own calls", "API keys", "SLA reports", "Billing", "Settings",
		"OpenAI", "Major outage", "ada@example.com", `<span class="v">Team</span>`, `name="csrf" value="` + s.CSRF + `"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("dashboard lacks %q", want)
		}
	}

	// Credentials are write-only: neither the webhook URL, nor its secret,
	// nor a probe key is ever rendered again.
	for _, secret := range []string{"SECRETPATH9", "generated-signing-secret", "sk-customer-secret"} {
		if strings.Contains(page, secret) {
			t.Errorf("dashboard shows the secret %q", secret)
		}
	}

	// A notice comes from a code, never from text in the URL.
	ex := exchange(cookie, nil)
	ex.Query.Set("msg", "<b>pwned</b>")

	out, _ = r.req(r.h.Dashboard, ex, "")
	if strings.Contains(html(t, out), "pwned") {
		t.Fatal("the msg parameter is reflected into the page")
	}
}

func TestEntitlementRefusalIsShownAs403(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")

	// Free: no API keys, no private probes, one seat.
	cases := map[string]struct {
		h    gofr.Handler
		form url.Values
	}{
		"api key": {r.h.KeyAdd, url.Values{"name": {"x"}}},
		"probe":   {r.h.ProbeAdd, url.Values{"name": {"p"}, "kind": {"http"}, "base_url": {"https://api.example.com"}}},
		"invite":  {r.h.TeamInvite, url.Values{"email": {"bob@example.com"}}},
	}

	for name, c := range cases {
		c.form.Set("csrf", s.CSRF)

		out, err := r.req(c.h, exchange(cookie, c.form), "")
		if statusOf(err) != http.StatusForbidden {
			t.Errorf("%s on Free: err %v, want 403", name, err)
			continue
		}

		if body := html(t, out); !strings.Contains(body, "part of Pro") && !strings.Contains(body, "Contact us") {
			t.Errorf("%s on Free: the page does not say what lifts the limit", name)
		}
	}

	if len(r.repo.keys)+len(r.repo.targets)+len(r.alerts.channels) != 0 || len(r.repo.members) != 1 {
		t.Fatal("a refused request changed state")
	}
}

// Team B, signed in, cannot touch team A's rows by guessing their IDs.
func TestHandlersCannotReachAnotherTeam(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	cookieA, a := r.signIn("ada@example.com")
	cookieB, b := r.signIn("bob@example.com")

	r.repo.teams[a.TeamID] = teamRow(a.TeamID, "team")
	r.repo.teams[b.TeamID] = teamRow(b.TeamID, "team")

	raw, _ := r.h.Keys.Create(context.Background(), a.TeamID, Team, "ada-key")
	_ = r.h.Probes.Create(context.Background(), a.TeamID, Team, ProbeInput{Name: "ada-probe", Kind: "http", BaseURL: "https://api.example.com/x"})
	_ = r.alerts.AddRule(context.Background(), RuleInput{TeamID: a.TeamID, Plan: Team, ServiceID: 7})

	keys, _ := r.h.Keys.List(context.Background(), a.TeamID)
	probes, _ := r.h.Probes.List(context.Background(), a.TeamID)

	if len(keys) != 1 || len(probes) != 1 {
		t.Fatalf("setup: %d keys, %d probes", len(keys), len(probes))
	}

	attempts := map[string]struct {
		h  gofr.Handler
		id uint64
	}{
		"revoke key":   {r.h.KeyRevoke, keys[0].ID},
		"delete probe": {r.h.ProbeDelete, probes[0].ID},
		"delete alert": {r.h.AlertDelete, r.alerts.rules[0].ID},
	}

	for name, c := range attempts {
		out, err := r.req(c.h, exchange(cookieB, url.Values{"csrf": {b.CSRF}}), uintString(c.id))
		if statusOf(err) != http.StatusNotFound {
			t.Errorf("%s across teams: err %v, want 404", name, err)
		}

		if page := html(t, out); strings.Contains(page, "ada-key") || strings.Contains(page, "ada-probe") {
			t.Errorf("%s: team A's rows are on team B's page", name)
		}
	}

	if _, _, err := r.h.Keys.Authenticate(context.Background(), raw); err != nil {
		t.Fatal("team B revoked team A's key")
	}

	if left, _ := r.h.Probes.List(context.Background(), a.TeamID); len(left) != 1 || len(r.alerts.rules) != 1 {
		t.Fatal("team B deleted team A's rows")
	}

	// And the owner can.
	if out, err := r.req(r.h.KeyRevoke, exchange(cookieA, url.Values{"csrf": {a.CSRF}}), uintString(keys[0].ID)); err != nil ||
		location(t, out) != "/app?msg=key_revoked" {
		t.Fatalf("owner revoking: %v, %v", out, err)
	}
}

func uintString(n uint64) string {
	b, _ := json.Marshal(n)

	return string(b)
}

func TestTeamInvite(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")
	r.repo.teams[s.TeamID] = teamRow(s.TeamID, "team")

	out, err := r.req(r.h.TeamInvite, exchange(cookie, url.Values{"csrf": {s.CSRF}, "email": {"Bob@Example.com"}}), "")
	if err != nil || location(t, out) != "/app?msg=invited" {
		t.Fatalf("invite: %v, %v", out, err)
	}

	if !strings.Contains(r.mail.last().Text, "/signin") || r.mail.last().To != "bob@example.com" {
		t.Fatalf("invitation email: %+v", r.mail.last())
	}

	// Bob signs in and lands on Ada's team, as a member, with no team of
	// his own created.
	_, bob := r.signIn("bob@example.com")
	if bob.TeamID != s.TeamID || bob.Role != store.RoleMember || bob.Owner() || len(r.repo.teams) != 1 {
		t.Fatalf("bob's session = %+v (%d teams)", bob, len(r.repo.teams))
	}

	// A member cannot invite.
	cookieB, sb := r.signIn("bob@example.com")
	if _, err := r.req(r.h.TeamInvite, exchange(cookieB, url.Values{"csrf": {sb.CSRF}, "email": {"eve@example.com"}}), ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a member invited someone: %v", err)
	}

	// Inviting the same person twice is refused.
	if _, err := r.req(r.h.TeamInvite, exchange(cookie, url.Values{"csrf": {s.CSRF}, "email": {"bob@example.com"}}), ""); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("a duplicate invite: %v", err)
	}
}

func TestStripeWebhookHandler(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	_, s := r.signIn("ada@example.com")

	payload, _ := json.Marshal(map[string]any{
		"id": "evt_1", "type": "customer.subscription.created",
		"data": map[string]any{"object": map[string]any{
			"id": "sub_1", "customer": "cus_1", "status": "active",
			"metadata": map[string]string{"team_id": uintString(s.TeamID)},
			"items":    map[string]any{"data": []any{map[string]any{"price": map[string]string{"id": "price_pro"}}}},
		}},
	})

	send := func(sig string, body []byte) (any, error) {
		ex := exchange("", nil)
		ex.Body = body
		ex.Header.Set("Stripe-Signature", sig)

		out, err := r.req(r.h.StripeWebhook, ex, "")

		return out, err
	}

	// Bad signature: 400, and nothing changes.
	for name, sig := range map[string]string{
		"forged": stripeHeader(payload, "whsec_forged", r.clk.now()), "missing": "", "stale": stripeHeader(payload, whStripe, r.clk.now().Add(-6*time.Minute)),
	} {
		if _, err := send(sig, payload); statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s signature: err %v, want 400", name, err)
		}
	}

	// A valid signature over a different body is a bad signature too.
	if _, err := send(stripeHeader(payload, whStripe, r.clk.now()), append([]byte(" "), payload...)); statusOf(err) != http.StatusBadRequest {
		t.Errorf("tampered body: %v", err)
	}

	// A missing raw body (middleware not configured for the path) fails closed.
	if _, err := send(stripeHeader(payload, whStripe, r.clk.now()), nil); statusOf(err) != http.StatusBadRequest {
		t.Errorf("no raw body: %v", err)
	}

	if r.repo.plan(s.TeamID) != "free" || len(r.repo.events) != 0 {
		t.Fatal("a refused webhook changed state")
	}

	for i := 0; i < 2; i++ {
		out, err := send(stripeHeader(payload, whStripe, r.clk.now()), payload)
		if err != nil || out == nil {
			t.Fatalf("delivery %d: %v, %v", i+1, out, err)
		}
	}

	if r.repo.plan(s.TeamID) != "pro" || r.repo.planSets != 1 {
		t.Fatalf("plan %q after %d writes; want pro after exactly 1", r.repo.plan(s.TeamID), r.repo.planSets)
	}
}

func TestBillingSectionWithoutKeys(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.Billing = NewBilling(r.repo, BillingConfig{}, "https://health.example", r.clk.now, nil)

	cookie, _ := r.signIn("ada@example.com")

	out, _ := r.page("/app/billing", cookie)
	if page := html(t, out); !strings.Contains(page, "Paid plans can’t be bought here.") || strings.Contains(page, "/app/billing/checkout") {
		t.Fatal("without keys the billing section should say so and offer no checkout")
	}

	ex := exchange(cookie, nil)
	ex.Query = url.Values{"plan": {"pro"}, "provider": {"stripe"}}

	out, err := r.req(r.h.Checkout, ex, "")
	if statusOf(err) != http.StatusBadRequest || !strings.Contains(html(t, out), "Pro is not on sale yet.") {
		t.Fatalf("checkout without keys: %v", err)
	}

	// Whatever comes of it, the account is marked before anything is asked of
	// a payment provider, so that it is not removed while it may be paid for.
	if team := r.repo.sessions[HashToken(cookie)].TeamID; r.repo.agent.checkouts[team].IsZero() {
		t.Error("a payment page may open for an account, and nothing says so")
	}
}

func TestNewsletterHandlers(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	ex := exchange("", url.Values{"email": {"ada@example.com"}})
	ex.Header.Set("Sec-Fetch-Site", "cross-site")

	if _, err := r.req(r.h.NewsletterSubscribe, ex, ""); statusOf(err) != http.StatusForbidden || r.mail.count() != 0 {
		t.Fatalf("cross-site signup: %v, %d emails", err, r.mail.count())
	}

	out, err := r.req(r.h.NewsletterSubscribe, exchange("", url.Values{"email": {"ada@example.com"}}), "")
	if err != nil || !strings.Contains(html(t, out), "Check your inbox") {
		t.Fatalf("signup: %v", err)
	}

	token := newsToken(t, r.mail, "/newsletter/confirm")

	ex = exchange("", nil)
	ex.Query.Set("token", token)

	// The link opens a page; its button confirms.
	out, err = r.req(r.h.NewsletterConfirmPage, ex, "")
	if err != nil || !strings.Contains(html(t, out), "Confirm my address") || r.repo.news["ada@example.com"].confirmed {
		t.Fatalf("confirm page: %v", err)
	}

	out, err = r.req(r.h.NewsletterConfirm, ex, "")
	if err != nil || !strings.Contains(html(t, out), "You are subscribed") {
		t.Fatalf("confirm: %v", err)
	}

	ex = exchange("", nil)
	ex.Query.Set("token", "bogus")

	if _, err := r.req(r.h.NewsletterUnsubscribe, ex, ""); statusOf(err) != http.StatusNotFound {
		t.Fatalf("bogus unsubscribe: %v", err)
	}

	ex.Query.Set("token", token)

	out, err = r.req(r.h.NewsletterUnsubscribePage, ex, "")
	if err != nil || !strings.Contains(html(t, out), "Unsubscribe") || r.repo.news["ada@example.com"].unsubscribed {
		t.Fatalf("unsubscribe page: %v", err)
	}

	out, err = r.req(r.h.NewsletterUnsubscribe, ex, "")
	if err != nil || !strings.Contains(html(t, out), "unsubscribed") {
		t.Fatalf("unsubscribe: %v", err)
	}
}

func TestIsAdmin(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	if !r.h.IsAdmin(&Session{Email: "root@example.com"}) {
		t.Error("an allow-listed address is not admin (the list is case-insensitive)")
	}

	for _, s := range []*Session{nil, {}, {Email: "ada@example.com"}, {Email: "root@example.com.evil.example"}} {
		if r.h.IsAdmin(s) {
			t.Errorf("%+v is admin", s)
		}
	}

	// With no list, nobody is.
	none := NewHandlers(Deps{Store: r.repo, Renderer: newRenderer(t)})
	if none.IsAdmin(&Session{Email: ""}) || none.IsAdmin(&Session{Email: "root@example.com"}) {
		t.Error("someone is admin with an empty ADMIN_EMAILS")
	}
}

type mapGetter map[string]string

func (m mapGetter) Get(k string) string { return m[k] }

func TestConfigFrom(t *testing.T) {
	d := ConfigFrom(mapGetter{
		"BASE_URL": "https://health.example/", "ENCRYPTION_KEY": testKeyHex, "ADMIN_EMAILS": " Root@Example.com, ,bad",
		"STRIPE_PRICE_PRO": "price_pro", "RAZORPAY_PLAN_TEAM": "plan_team", "SESSION_SECRET": "s",
	}, nil)

	if d.BaseURL != "https://health.example" || !d.Cipher.Enabled() || d.Billing.StripePricePro != "price_pro" ||
		d.Billing.RazorpayPlanTeam != "plan_team" || len(d.AdminEmails) != 1 || d.AdminEmails[0] != "root@example.com" {
		t.Fatalf("Deps = %+v", d)
	}

	// Nothing set: no crash, no key, no default key.
	d = ConfigFrom(mapGetter{}, nil)
	if d.Cipher.Enabled() || d.BaseURL == "" {
		t.Fatalf("empty config: %+v", d)
	}

	// A malformed key disables the feature instead of crashing.
	if d := ConfigFrom(mapGetter{"ENCRYPTION_KEY": "too-short"}, nil); d.Cipher.Enabled() {
		t.Fatal("a malformed ENCRYPTION_KEY enabled encryption")
	}

	// A long passphrase, as a password manager makes on a phone, turns key
	// storage on; a short one is logged and leaves it off.
	if d := ConfigFrom(mapGetter{"ENCRYPTION_KEY": "Tq7#vL2!mZp9@xR4wK8$nB3^hF6&dJ1*"}, nil); !d.Cipher.Enabled() {
		t.Fatal("a 32-character passphrase did not enable encryption")
	}

	if d := ConfigFrom(mapGetter{"ENCRYPTION_KEY": "Tq7#vL2!mZp9@xR4wK8$nB3^hF6&dJ1"}, nil); d.Cipher.Enabled() {
		t.Fatal("a 31-character passphrase enabled encryption")
	}
}

// A product event is recorded for a request that did the thing, not for one
// that was sent to the sign-in page or refused.
func TestTrackedRecordsOnlyWhatHappened(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	var events []string

	r.h.d.Track = func(id, event string, props map[string]any) {
		events = append(events, fmt.Sprintf("%s %s %v", id, event, props["plan"]))
	}

	keyAdd := r.h.tracked("api_key_created", r.h.KeyAdd)

	out, err := r.req(keyAdd, exchange("", url.Values{}), "")
	if err != nil || location(t, out) != "/signin" {
		t.Fatalf("signed out: %v, %v", out, err)
	}

	if len(events) != 0 {
		t.Fatalf("a request that was sent to /signin was recorded: %v", events)
	}

	cookie, s := r.signIn("ada@example.com")
	events = nil // the sign-up of the account the test signs in with

	// Free has no API keys: refused, so nothing happened.
	if _, err := r.req(keyAdd, exchange(cookie, url.Values{"csrf": {s.CSRF}}), ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("Free creating a key: %v", err)
	}

	if _, err := r.req(keyAdd, exchange(cookie, url.Values{"csrf": {"forged"}}), ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("forged CSRF: %v", err)
	}

	if len(events) != 0 {
		t.Fatalf("a refused request was recorded: %v", events)
	}

	_ = r.repo.SetTeamPlan(context.Background(), s.TeamID, "pro")

	if _, err := r.req(keyAdd, exchange(cookie, url.Values{"csrf": {s.CSRF}}), ""); err != nil {
		t.Fatal(err)
	}

	if want := []string{DistinctID(s) + " api_key_created pro"}; !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}

	// A visitor who is not signed in can subscribe; that is an event with no
	// identity.
	events = nil

	subscribe := r.h.tracked("newsletter_subscribed", r.h.NewsletterSubscribe)
	if _, err := r.req(subscribe, exchange("", url.Values{"email": {"bob@example.com"}}), ""); err != nil {
		t.Fatal(err)
	}

	if want := []string{" newsletter_subscribed <nil>"}; !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func cookieNamed(ex *httpx.Exchange, name string) *http.Cookie {
	var found *http.Cookie

	for _, c := range ex.ResponseCookies() {
		if c.Name == name {
			found = c
		}
	}

	return found
}

// The whole sign-in life of one browser, through the handlers: link request,
// redemption, the signed-in app, sign-out, and what the old cookie is worth.
func TestSignInLifecycle(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	if _, err := r.req(r.h.SigninPost, exchange("", url.Values{"email": {"  Ada@Example.COM "}}), ""); err != nil {
		t.Fatal(err)
	}

	if to := r.mail.last().To; to != "ada@example.com" {
		t.Fatalf("the link went to %q", to)
	}

	_, token, _ := strings.Cut(r.mail.last().Text, "https://health.example/auth/magic?token=")
	token, _, _ = strings.Cut(token, "\n")

	magic := func(token string) (*httpx.Exchange, any, error) {
		return r.redeem(token, "")
	}

	for name, bad := range map[string]string{
		"empty": "", "longer": token + "0", "shorter": token[:len(token)-1], "upper case": strings.ToUpper(token),
		"leading space": " " + token, "its hash": HashToken(token),
	} {
		ex, _, err := magic(bad)
		if statusOf(err) != http.StatusBadRequest || cookieNamed(ex, SessionCookie) != nil {
			t.Errorf("%s token: err %v, cookie %v", name, err, cookieNamed(ex, SessionCookie))
		}
	}

	ex, out, err := magic(token)
	if err != nil || location(t, out) != "/app" {
		t.Fatalf("redeeming the link: %v, %v", out, err)
	}

	c := cookieNamed(ex, SessionCookie)
	if c == nil || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" ||
		c.MaxAge != int(SessionTTL/time.Second) || !c.Expires.Equal(r.clk.now().Add(SessionTTL)) {
		t.Fatalf("session cookie = %+v", c)
	}

	// The garbled attempts above did not spend the link; redeeming it did.
	if ex, _, err := magic(token); statusOf(err) != http.StatusBadRequest || cookieNamed(ex, SessionCookie) != nil {
		t.Fatalf("the link worked twice: %v", err)
	}

	s, err := r.h.Auth.Lookup(context.Background(), c.Value)
	if err != nil || s.Email != "ada@example.com" || !s.Owner() || s.Plan != Free {
		t.Fatalf("session = %+v, %v", s, err)
	}

	out, err = r.page("/app/settings", c.Value)
	if err != nil || !strings.Contains(html(t, out), "ada@example.com") {
		t.Fatalf("dashboard: %v", err)
	}

	// A second sign-in is a second session with its own cookie and CSRF
	// token, on the same account and team.
	other, s2 := r.signIn("ada@example.com")
	if other == c.Value || s2.CSRF == s.CSRF || s2.UserID != s.UserID || s2.TeamID != s.TeamID || len(r.repo.teams) != 1 {
		t.Fatalf("second session = %+v beside %+v", s2, s)
	}

	// One session's CSRF token is not accepted with the other's cookie.
	if _, err := r.req(r.h.Signout, exchange(c.Value, url.Values{"csrf": {s2.CSRF}}), ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("another session's CSRF token was accepted: %v", err)
	}

	ex = exchange(c.Value, url.Values{"csrf": {s.CSRF}})

	out, err = r.req(r.h.Signout, ex, "")
	if err != nil || location(t, out) != "/" {
		t.Fatalf("signout: %v, %v", out, err)
	}

	if gone := cookieNamed(ex, SessionCookie); gone == nil || gone.Value != "" || gone.MaxAge >= 0 {
		t.Fatalf("signout did not clear the cookie: %+v", gone)
	}

	for name, h := range map[string]gofr.Handler{"GET /app": r.h.Dashboard, "POST /app/keys": r.h.KeyAdd, "POST /signout": r.h.Signout} {
		out, err := r.req(h, exchange(c.Value, url.Values{"csrf": {s.CSRF}}), "")
		if err != nil || location(t, out) != "/signin" {
			t.Errorf("%s with a signed-out cookie: %v, %v", name, out, err)
		}
	}

	// Signing out one session leaves the other, until it expires.
	if _, err := r.h.Auth.Lookup(context.Background(), other); err != nil {
		t.Fatalf("the other session ended too: %v", err)
	}

	r.clk.add(SessionTTL)

	if out, err := r.req(r.h.Dashboard, exchange(other, nil), ""); err != nil || location(t, out) != "/signin" {
		t.Fatalf("an expired session reached the dashboard: %v, %v", out, err)
	}

	// The daily sweep removes what expired.
	if err := r.h.Auth.Sweep(context.Background()); err != nil || len(r.repo.sessions) != 0 {
		t.Fatalf("after the sweep: %v, %d sessions", err, len(r.repo.sessions))
	}
}

func TestGoogleHandlers(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	for name, h := range map[string]gofr.Handler{"start": r.h.GoogleStart, "callback": r.h.GoogleCallback} {
		if _, err := r.req(h, exchange("", nil), ""); statusOf(err) != http.StatusNotFound {
			t.Errorf("%s without Google credentials: %v", name, err)
		}
	}

	var (
		claims = goodClaims(r.clk)
		seen   []url.Values
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_ = req.ParseForm()
		seen = append(seen, req.PostForm)

		_ = json.NewEncoder(w).Encode(map[string]string{"id_token": idToken(claims)})
	}))
	defer srv.Close()

	r.h.Auth = NewAuth(r.repo, r.mail, "https://health.example", "client-1", "secret-1", r.clk.now, nil)
	r.h.Auth.googleTokenURL = srv.URL

	start := func() (state, cookie string) {
		ex := exchange("", nil)

		out, err := r.req(r.h.GoogleStart, ex, "")
		if err != nil {
			t.Fatal(err)
		}

		to, err := url.Parse(location(t, out))
		if err != nil || to.Scheme != "https" || to.Host != "accounts.google.com" {
			t.Fatalf("Google start redirects to %q", location(t, out))
		}

		c := cookieNamed(ex, oauthCookie)
		if c == nil || !c.HttpOnly || !c.Secure || c.Path != "/auth" || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 600 {
			t.Fatalf("oauth cookie = %+v", c)
		}

		q := to.Query()
		_, verifier, _ := strings.Cut(c.Value, ".")
		sum := sha256.Sum256([]byte(verifier))

		if q.Get("redirect_uri") != "https://health.example/auth/google/callback" || q.Get("code_challenge_method") != "S256" ||
			q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(sum[:]) || strings.Contains(to.RawQuery, verifier) {
			t.Fatalf("authorization request = %v", q)
		}

		return q.Get("state"), c.Value
	}

	callback := func(cookie string, q url.Values) (*httpx.Exchange, any, error) {
		ex := exchange("", nil)
		ex.Query = q

		if cookie != "" {
			ex.Header.Set("Cookie", oauthCookie+"="+cookie)
		}

		out, err := r.req(r.h.GoogleCallback, ex, "")

		return ex, out, err
	}

	state, cookie := start()
	if otherState, _ := start(); otherState == state {
		t.Fatal("two starts share a state")
	}

	refused := map[string]struct {
		cookie string
		q      url.Values
	}{
		"no cookie":      {"", url.Values{"code": {"c"}, "state": {state}}},
		"wrong state":    {cookie, url.Values{"code": {"c"}, "state": {"0000"}}},
		"no state":       {cookie, url.Values{"code": {"c"}}},
		"no code":        {cookie, url.Values{"state": {state}}},
		"denied":         {cookie, url.Values{"error": {"access_denied"}, "state": {state}}},
		"cookie no dot":  {state, url.Values{"code": {"c"}, "state": {state}}},
		"empty state":    {".verifier", url.Values{"code": {"c"}, "state": {""}}},
		"state is whole": {cookie, url.Values{"code": {"c"}, "state": {cookie}}},
	}

	for name, c := range refused {
		ex, _, err := callback(c.cookie, c.q)
		if statusOf(err) != http.StatusBadRequest || cookieNamed(ex, SessionCookie) != nil {
			t.Errorf("%s: err %v, session cookie %v", name, err, cookieNamed(ex, SessionCookie))
		}

		// The state is single use whatever happened.
		if gone := cookieNamed(ex, oauthCookie); gone == nil || gone.MaxAge >= 0 || gone.Path != "/auth" {
			t.Errorf("%s: the oauth cookie was not cleared: %+v", name, gone)
		}
	}

	if len(seen) != 0 || len(r.repo.users) != 0 {
		t.Fatalf("a refused callback reached Google %d times and made %d users", len(seen), len(r.repo.users))
	}

	// A return parameter cannot steer the redirect.
	ex, out, err := callback(cookie, url.Values{
		"code": {"the-code"}, "state": {state}, "next": {"https://evil.example"}, "return_to": {"//evil.example"},
	})
	if err != nil || location(t, out) != "/app" {
		t.Fatalf("callback: %v, %v", out, err)
	}

	_, verifier, _ := strings.Cut(cookie, ".")
	if len(seen) != 1 || seen[0].Get("code") != "the-code" || seen[0].Get("code_verifier") != verifier ||
		seen[0].Get("client_secret") != "secret-1" || seen[0].Get("redirect_uri") != "https://health.example/auth/google/callback" {
		t.Fatalf("token request = %v", seen)
	}

	c := cookieNamed(ex, SessionCookie)
	if c == nil || !c.HttpOnly || !c.Secure {
		t.Fatalf("session cookie = %+v", c)
	}

	s, err := r.h.Auth.Lookup(context.Background(), c.Value)
	if err != nil || s.Email != "ada@example.com" || s.Name != "Ada" {
		t.Fatalf("session = %+v, %v", s, err)
	}

	// An address Google has not verified signs nobody in.
	claims["email_verified"], claims["email"], claims["sub"] = false, "mallory@example.com", "g-999"

	state, cookie = start()
	if ex, _, err := callback(cookie, url.Values{"code": {"c"}, "state": {state}}); statusOf(err) != http.StatusBadRequest ||
		cookieNamed(ex, SessionCookie) != nil || len(r.repo.users) != 1 {
		t.Fatalf("unverified email: %v, %d users", err, len(r.repo.users))
	}
}

func TestRazorpayWebhookHandler(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	_, s := r.signIn("ada@example.com")

	event := func(kind, status string) []byte {
		b, _ := json.Marshal(map[string]any{"event": kind, "payload": map[string]any{"subscription": map[string]any{
			"entity": map[string]any{
				"id": "sub_rzp", "plan_id": "plan_pro", "status": status, "notes": map[string]string{"team_id": uintString(s.TeamID)},
			},
		}}})

		return b
	}

	send := func(body []byte, sig, id string) (any, error) {
		ex := exchange("", nil)
		ex.Body = body
		ex.Header.Set("X-Razorpay-Signature", sig)
		ex.Header.Set("X-Razorpay-Event-Id", id)

		return r.req(r.h.RazorpayWebhook, ex, "")
	}

	signed := func(body []byte) string { return hex.EncodeToString(sign(whRazorpay, body)) }
	active := event("subscription.activated", "active")

	// The rig has no Razorpay webhook secret: everything is refused, even a
	// signature made with the empty key.
	if _, err := send(active, hex.EncodeToString(sign("", active)), "evt_1"); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("no secret configured: %v", err)
	}

	r.h.Billing = NewBilling(r.repo, BillingConfig{RazorpayWebhookSecret: whRazorpay, RazorpayPlanPro: "plan_pro"},
		"https://health.example", r.clk.now, nil)

	for name, sig := range map[string]string{
		"missing": "", "forged": hex.EncodeToString(sign("whsec_forged", active)), "of another body": signed(event("subscription.charged", "active")),
	} {
		if _, err := send(active, sig, "evt_1"); statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s signature: %v", name, err)
		}
	}

	if r.repo.plan(s.TeamID) != "free" || len(r.repo.events) != 0 {
		t.Fatal("a refused webhook changed state")
	}

	// Signed, but nothing we act on: acknowledged, no effect.
	for name, body := range map[string][]byte{
		"another event":   []byte(`{"event":"payment.captured","payload":{}}`),
		"no subscription": []byte(`{"event":"subscription.activated","payload":{}}`),
	} {
		if out, err := send(body, signed(body), ""); err != nil || out == nil {
			t.Errorf("%s: %v, %v", name, out, err)
		}
	}

	// Signed garbage is the sender's mistake, and stays retryable.
	garbage := []byte(`{"event":`)
	if _, err := send(garbage, signed(garbage), "evt_bad"); statusOf(err) != http.StatusBadRequest || len(r.repo.events) != 2 {
		t.Fatalf("malformed body: %v, %d events recorded", err, len(r.repo.events))
	}

	if r.repo.plan(s.TeamID) != "free" {
		t.Fatal("an event without effect changed the plan")
	}

	// Our own failure is a 500 that says nothing about its cause, and the
	// redelivery is processed.
	r.repo.failPlan = true

	_, err := send(active, signed(active), "evt_1")
	if statusOf(err) != http.StatusInternalServerError || strings.Contains(err.Error(), "database") {
		t.Fatalf("failed apply: %v", err)
	}

	r.repo.failPlan = false

	for i := range 2 {
		out, err := send(active, signed(active), "evt_1")
		if err != nil || !reflect.DeepEqual(out, map[string]bool{"received": true}) {
			t.Fatalf("delivery %d: %v, %v", i+1, out, err)
		}
	}

	if r.repo.plan(s.TeamID) != "pro" || r.repo.planSets != 1 {
		t.Fatalf("plan %q after %d writes; want pro after exactly 1", r.repo.plan(s.TeamID), r.repo.planSets)
	}

	halted := event("subscription.halted", "halted")
	if _, err := send(halted, signed(halted), "evt_2"); err != nil || r.repo.plan(s.TeamID) != "free" {
		t.Fatalf("payment given up: %v, plan %q", err, r.repo.plan(s.TeamID))
	}
}

func TestStripeWebhookHandlerIgnoresWhatItDoesNotKnow(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	_, s := r.signIn("ada@example.com")

	send := func(body []byte) (any, error) {
		ex := exchange("", nil)
		ex.Body = body
		ex.Header.Set("Stripe-Signature", stripeHeader(body, whStripe, r.clk.now()))

		return r.req(r.h.StripeWebhook, ex, "")
	}

	for name, body := range map[string]string{
		"unknown type":     `{"id":"evt_1","type":"invoice.paid","data":{"object":{"id":"in_1"}}}`,
		"one-off payment":  `{"id":"evt_2","type":"checkout.session.completed","data":{"object":{"payment_status":"paid","metadata":{"team_id":"` + uintString(s.TeamID) + `","plan":"team"}}}}`,
		"no team":          `{"id":"evt_3","type":"customer.subscription.created","data":{"object":{"id":"sub_1","status":"active","items":{"data":[{"price":{"id":"price_pro"}}]}}}}`,
		"team is not a id": `{"id":"evt_4","type":"customer.subscription.created","data":{"object":{"id":"sub_1","status":"active","metadata":{"team_id":"0 OR 1=1"},"items":{"data":[{"price":{"id":"price_pro"}}]}}}}`,
	} {
		if out, err := send([]byte(body)); err != nil || out == nil {
			t.Errorf("%s: %v, %v", name, out, err)
		}
	}

	for name, body := range map[string]string{
		"not JSON": `{"id":`, "no event id": `{"type":"customer.subscription.created"}`,
		"subscription without id": `{"id":"evt_5","type":"customer.subscription.updated","data":{"object":{"status":"active"}}}`,
	} {
		if _, err := send([]byte(body)); statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s: %v, want 400", name, err)
		}
	}

	if r.repo.plan(s.TeamID) != "free" || len(r.repo.subs) != 0 {
		t.Fatalf("plan %q, %d subscriptions after events without effect", r.repo.plan(s.TeamID), len(r.repo.subs))
	}
}

func TestTeamInviteRefusals(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	ctx := context.Background()
	cookie, s := r.signIn("ada@example.com")

	invite := func(email string) error {
		_, err := r.req(r.h.TeamInvite, exchange(cookie, url.Values{"csrf": {s.CSRF}, "email": {email}}), "")

		return err
	}

	seats := func() int {
		n, _ := r.repo.CountMembers(ctx, s.TeamID)

		return n
	}

	// A plan with one seat cannot invite, and the refusal creates nobody.
	for _, plan := range []string{"free", "pro", "not-a-plan"} {
		_ = r.repo.SetTeamPlan(ctx, s.TeamID, plan)

		if err := invite("bob@example.com"); statusOf(err) != http.StatusForbidden {
			t.Errorf("%s invited someone: %v", plan, err)
		} else if msg := err.Error(); !strings.Contains(msg, "Contact us for more seats") || strings.Contains(msg, "Team") {
			// Only Pro is sold: the refusal offers no plan that is not.
			t.Errorf("%s: the refusal does not say how to get more seats, or offers Team: %v", plan, err)
		}
	}

	if seats() != 1 || len(r.repo.users) != 1 || r.mail.count() != 0 {
		t.Fatalf("after refused invites: %d seats, %d users, %d emails", seats(), len(r.repo.users), r.mail.count())
	}

	_ = r.repo.SetTeamPlan(ctx, s.TeamID, "team")

	for _, bad := range []string{"", "nope", "Bob <bob@example.com>", "bob@example.com, eve@example.com", "bob@example.com\nBcc: eve@example.com"} {
		if err := invite(bad); statusOf(err) != http.StatusBadRequest {
			t.Errorf("address %q: %v", bad, err)
		}
	}

	// The owner is already on the team.
	if err := invite("ADA@example.com"); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("the owner invited themselves: %v", err)
	}

	if seats() != 1 || r.mail.count() != 0 {
		t.Fatalf("after bad invites: %d seats, %d emails", seats(), r.mail.count())
	}

	// Someone who already has an account and a team of their own.
	_, carolBefore := r.signIn("carol@example.com")

	if err := invite("carol@example.com"); err != nil {
		t.Fatal(err)
	}

	if len(r.repo.users) != 2 {
		t.Fatalf("inviting an existing account made a second one: %d users", len(r.repo.users))
	}

	// She keeps landing in her own team: an invitation never takes anyone
	// away from it. The invited team is one switch away.
	_, carolAfter := r.signIn("carol@example.com")
	if carolAfter.UserID != carolBefore.UserID || carolAfter.TeamID != carolBefore.TeamID || !carolAfter.Owner() || carolAfter.Plan != Free {
		t.Fatalf("carol after the invitation = %+v", carolAfter)
	}

	// Team has ten seats: eight more fit, the eleventh person does not.
	for i := seats(); i < 10; i++ {
		if err := invite(fmt.Sprintf("member%d@example.com", i)); err != nil {
			t.Fatalf("seat %d: %v", i+1, err)
		}
	}

	users, sent := len(r.repo.users), r.mail.count()

	if err := invite("eleventh@example.com"); statusOf(err) != http.StatusForbidden {
		t.Fatalf("an eleventh seat on Team: %v", err)
	}

	if seats() != 10 || len(r.repo.users) != users || r.mail.count() != sent {
		t.Fatalf("after the refused eleventh: %d seats, %d new users, %d new emails", seats(), len(r.repo.users)-users, r.mail.count()-sent)
	}

	// The dashboard of a member lists the team but offers no checkout.
	cookieC, carol := r.signIn("carol@example.com")

	if out, err := r.req(r.h.TeamSwitch, exchange(cookieC, url.Values{"csrf": {carol.CSRF}, "team": {uintString(s.TeamID)}}), ""); err != nil ||
		location(t, out) != "/app?msg=switched" {
		t.Fatalf("carol switching to the team she was invited to: %v, %v", out, err)
	}

	ex := exchange(cookieC, nil)
	ex.Path, ex.Query = "/app/settings", url.Values{"tab": {"team"}}

	out, err := r.req(r.h.Dashboard, ex, "")
	if err != nil || !strings.Contains(html(t, out), "ada@example.com") {
		t.Fatalf("member dashboard: %v", err)
	}

	if strings.Contains(r.pages(cookieC, "/app/billing"), "/app/billing/checkout") {
		t.Fatal("a member is offered checkout")
	}
}

var rawKeyPattern = regexp.MustCompile(`opensi_[0-9a-f]{48}`)

// Upgrade, use what the plan gives, lose the plan, get it back: rows are kept
// throughout and only what the current plan covers keeps working.
func TestPlanChangesThroughTheWholeApp(t *testing.T) {
	// The story needs a smaller paid plan than the three probes made on
	// Team: Pro is pinned at two here, whatever it sells with.
	old := limits[Pro]
	pinned := old
	pinned.PrivateProbes = 2
	limits[Pro] = pinned

	t.Cleanup(func() { limits[Pro] = old })

	r := newHandlerRig(t, "https://health.example")
	ctx := context.Background()
	cookie, s := r.signIn("ada@example.com")

	prober := &fakeProber{getenv: r.h.Probes.getenv, res: probe.Result{Class: probe.OK, TTFT: 120 * time.Millisecond}}
	r.h.Probes.SetProbers(map[string]probe.Prober{catalog.KindHTTP: prober})

	n := 0
	subscription := func(sub, kind, status, price string) {
		t.Helper()

		n++

		payload, _ := json.Marshal(map[string]any{
			"id": fmt.Sprintf("evt_%d", n), "type": kind,
			"data": map[string]any{"object": map[string]any{
				"id": sub, "customer": "cus_1", "status": status, "metadata": map[string]string{"team_id": uintString(s.TeamID)},
				"items": map[string]any{"data": []any{map[string]any{"price": map[string]string{"id": price}}}},
			}},
		})

		ex := exchange("", nil)
		ex.Body = payload
		ex.Header.Set("Stripe-Signature", stripeHeader(payload, whStripe, r.clk.now()))

		if _, err := r.req(r.h.StripeWebhook, ex, ""); err != nil {
			t.Fatalf("%s %s: %v", kind, status, err)
		}
	}

	post := func(h gofr.Handler, form url.Values, id string) (any, error) {
		form.Set("csrf", s.CSRF)

		return r.req(h, exchange(cookie, form), id)
	}

	probeForm := func(name string) url.Values {
		return url.Values{"name": {name}, "kind": {catalog.KindHTTP}, "base_url": {"https://api.example.com/health"}, "key": {"sk-customer-secret"}}
	}

	dashboard := func() string {
		t.Helper()

		return r.pages(cookie, "/app/keys", "/app/checks")
	}

	// Both ways a check can run are offered side by side, as equals.
	choices := func(page string, locked bool) {
		t.Helper()

		// Locked, one card says what it does; open, each way has its button.
		for _, part := range []string{`id="choice-self"`, "Run it yourself", `id="choice-managed"`, "We run it with your key"} {
			if strings.Contains(page, part) == locked {
				t.Errorf("checks page with %q: %v, want %v", part, locked, !locked)
			}
		}

		if locked && !strings.Contains(page, "You run a small script, or give us a key") {
			t.Error("the locked card does not say how a check runs")
		}

		if has := strings.Contains(page, `href="#add-check"`) && strings.Contains(page, `href="#add-probe"`); has == locked {
			t.Errorf("the choices open the add forms: %v, want %v", has, !locked)
		}
	}

	choices(dashboard(), true)

	// Free: neither a key nor a probe.
	if _, err := post(r.h.KeyAdd, url.Values{"name": {"ci"}}, ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("Free created a key: %v", err)
	}

	if _, err := post(r.h.ProbeAdd, probeForm("p0"), ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("Free added a probe: %v", err)
	}

	subscription("sub_1", "customer.subscription.created", "active", "price_team")

	// The plan is read with the session, so the open session sees it at once.
	if now, _ := r.h.Session(&gofr.Context{Context: httpx.With(ctx, exchange(cookie, nil))}); now == nil || now.Plan != Team {
		t.Fatalf("the open session is on %+v after the upgrade", now)
	}

	choices(dashboard(), false)

	out, err := post(r.h.KeyAdd, url.Values{"name": {"ci"}}, "")
	if err != nil {
		t.Fatal(err)
	}

	raw := rawKeyPattern.FindString(html(t, out))
	if raw == "" {
		t.Fatal("the new key is not on the answering page")
	}

	for i := range 3 {
		if out, err := post(r.h.ProbeAdd, probeForm(fmt.Sprintf("p%d", i+1)), ""); err != nil || location(t, out) != "/app?msg=probe_added" {
			t.Fatalf("probe %d: %v, %v", i+1, out, err)
		}
	}

	// Neither secret is ever shown again.
	if page := dashboard(); strings.Contains(page, raw) || strings.Contains(page, "sk-customer-secret") || !strings.Contains(page, raw[:12]) {
		t.Fatal("the dashboard shows a secret, or not the key's prefix")
	}

	usable := func() bool {
		team, plan, err := r.h.Keys.Authenticate(ctx, raw)

		return err == nil && team == s.TeamID && r.h.Keys.Allow(team, plan)
	}

	run := func() []string {
		t.Helper()

		r.clk.add(10 * time.Minute)

		before := len(prober.mons)

		ran, err := r.h.Probes.RunDue(ctx, r.clk.now())
		if err != nil || ran != len(prober.mons)-before {
			t.Fatalf("RunDue = %d, %v; %d probes made", ran, err, len(prober.mons)-before)
		}

		var names []string
		for _, m := range prober.mons[before:] {
			names = append(names, m.Name)
		}

		sort.Strings(names)

		return names
	}

	if !usable() {
		t.Fatal("the key does not work on Team")
	}

	if got := run(); !reflect.DeepEqual(got, []string{"p1", "p2", "p3"}) {
		t.Fatalf("on Team ran %v", got)
	}

	if !slices.Contains(prober.keys, "sk-customer-secret") {
		t.Fatal("the prober did not get the customer's key")
	}

	// A late payment keeps everything.
	subscription("sub_1", "customer.subscription.updated", "past_due", "price_team")

	if !usable() || len(run()) != 3 {
		t.Fatal("past_due took the plan away")
	}

	// The provider gives up: Free again.
	subscription("sub_1", "customer.subscription.updated", "unpaid", "price_team")

	if usable() {
		t.Fatal("the key still makes calls on Free")
	}

	if got := run(); len(got) != 0 {
		t.Fatalf("on Free ran %v", got)
	}

	for name, call := range map[string]func() (any, error){
		"key":   func() (any, error) { return post(r.h.KeyAdd, url.Values{"name": {"again"}}, "") },
		"probe": func() (any, error) { return post(r.h.ProbeAdd, probeForm("p4"), "") },
	} {
		if _, err := call(); statusOf(err) != http.StatusForbidden {
			t.Errorf("Free added a %s after the downgrade: %v", name, err)
		}
	}

	// Nothing was deleted.
	keys, _ := r.h.Keys.List(ctx, s.TeamID)
	targets, _ := r.h.Probes.List(ctx, s.TeamID)

	if len(keys) != 1 || !keys[0].RevokedAt.IsZero() || len(targets) != 3 {
		t.Fatalf("after the downgrade: keys %+v, %d probes", keys, len(targets))
	}

	// A new, smaller plan: Pro covers the two oldest probes.
	subscription("sub_2", "customer.subscription.created", "active", "price_pro")

	if !usable() {
		t.Fatal("the key does not work again on Pro")
	}

	if got := run(); !reflect.DeepEqual(got, []string{"p1", "p2"}) {
		t.Fatalf("on Pro ran %v, want the two oldest", got)
	}

	// Deleting one makes room for the third.
	if out, err := post(r.h.ProbeDelete, url.Values{}, uintString(targets[0].ID)); err != nil || location(t, out) != "/app?msg=probe_deleted" {
		t.Fatalf("delete: %v, %v", out, err)
	}

	if got := run(); !reflect.DeepEqual(got, []string{"p2", "p3"}) {
		t.Fatalf("after deleting the oldest ran %v", got)
	}

	if out, err := post(r.h.KeyRevoke, url.Values{}, uintString(keys[0].ID)); err != nil || location(t, out) != "/app?msg=key_revoked" {
		t.Fatalf("revoke: %v, %v", out, err)
	}

	if _, _, err := r.h.Keys.Authenticate(ctx, raw); !errors.Is(err, ErrAPIKey) {
		t.Fatalf("a revoked key authenticates: %v", err)
	}

	if _, err := post(r.h.KeyRevoke, url.Values{}, uintString(keys[0].ID)); statusOf(err) != http.StatusNotFound {
		t.Fatalf("revoking twice: %v", err)
	}
}

func TestPathIDsThatAreNotIDs(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")

	for name, h := range map[string]gofr.Handler{"key": r.h.KeyRevoke, "probe": r.h.ProbeDelete} {
		for _, id := range []string{"", "0", "-1", "abc", "1 OR 1=1", "18446744073709551616", "1.0"} {
			if _, err := r.req(h, exchange(cookie, url.Values{"csrf": {s.CSRF}}), id); statusOf(err) != http.StatusNotFound {
				t.Errorf("%s %q: %v, want 404", name, id, err)
			}
		}
	}
}

func TestProbeAddInterval(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")
	_ = r.repo.SetTeamPlan(context.Background(), s.TeamID, "team")

	add := func(every string) (any, error) {
		return r.req(r.h.ProbeAdd, exchange(cookie, url.Values{
			"csrf": {s.CSRF}, "name": {"p"}, "kind": {catalog.KindHTTP}, "base_url": {"https://api.example.com/health"}, "every_s": {every},
		}), "")
	}

	for _, bad := range []string{"0", "-60", "soon", "59", "86401", "1e3", "99999999999999999999"} {
		if _, err := add(bad); statusOf(err) != http.StatusBadRequest {
			t.Errorf("every_s=%q: %v, want 400", bad, err)
		}
	}

	for _, good := range []string{"", "60", "86400"} {
		if out, err := add(good); err != nil || location(t, out) != "/app?msg=probe_added" {
			t.Errorf("every_s=%q: %v, %v", good, out, err)
		}
	}

	var stored []uint32

	list, _ := r.h.Probes.List(context.Background(), s.TeamID)
	for _, target := range list {
		stored = append(stored, target.EveryS)
	}

	slices.Sort(stored)

	if !reflect.DeepEqual(stored, []uint32{60, 300, 86400}) {
		t.Fatalf("stored intervals = %v", stored)
	}
}

func TestCheckoutHandler(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	log := &captureLog{}
	r.h.d.Logger = log

	var (
		calls  int
		answer = `{"url":"https://checkout.stripe.com/c/pay/cs_test_1"}`
		status = http.StatusOK
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++

		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()

	r.h.Billing.stripeAPI = srv.URL

	checkout := func(cookie, plan, provider string) (any, error) {
		ex := exchange(cookie, nil)
		ex.Query = url.Values{"plan": {plan}, "provider": {provider}}

		return r.req(r.h.Checkout, ex, "")
	}

	if out, err := checkout("", "pro", Stripe); err != nil || location(t, out) != "/signin" {
		t.Fatalf("signed out: %v, %v", out, err)
	}

	cookie, s := r.signIn("ada@example.com")

	for name, c := range map[string][2]string{
		"enterprise": {"enterprise", Stripe}, "free": {"free", Stripe}, "unknown plan": {"platinum", Stripe}, "no plan": {"", Stripe},
		"provider without keys": {"pro", Razorpay}, "unknown provider": {"pro", "paypal"},
	} {
		if _, err := checkout(cookie, c[0], c[1]); statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s: %v, want 400", name, err)
		}
	}

	if calls != 0 {
		t.Fatalf("a refused checkout reached the provider %d times", calls)
	}

	out, err := checkout(cookie, "pro", Stripe)
	if err != nil || location(t, out) != "https://checkout.stripe.com/c/pay/cs_test_1" || calls != 1 {
		t.Fatalf("checkout: %v, %v, %d calls", out, err, calls)
	}

	// Starting a checkout changes nothing by itself.
	if r.repo.plan(s.TeamID) != "free" || len(r.repo.subs) != 0 {
		t.Fatal("a started checkout changed the plan")
	}

	// Whatever the provider answers, the visitor is only ever sent to https.
	for name, body := range map[string]string{
		"http": `{"url":"http://checkout.stripe.com/x"}`, "script": `{"url":"javascript:alert(1)"}`, "relative": `{"url":"/app"}`,
		"scheme-relative": `{"url":"//evil.example/x"}`, "none": `{}`, "not JSON": `<html>`,
	} {
		answer = body

		_, err := checkout(cookie, "pro", Stripe)
		if statusOf(err) != http.StatusBadGateway {
			t.Errorf("%s answer: %v, want 502", name, err)
		}
	}

	answer, status = `{"error":{"message":"No such price: price_pro for ada@example.com"}}`, http.StatusBadRequest

	_, err = checkout(cookie, "pro", Stripe)
	if statusOf(err) != http.StatusBadGateway || strings.Contains(err.Error(), "price_pro") {
		t.Fatalf("provider error: %v", err)
	}

	// The provider's words can name the customer; the log gets the status only.
	if strings.Contains(log.text(), "ada@example.com") || !strings.Contains(log.text(), "400") {
		t.Fatalf("log = %q", log.text())
	}

	// A member cannot check out, and neither can a team that already pays.
	_ = r.repo.SetTeamPlan(context.Background(), s.TeamID, "team")

	if _, err := r.req(r.h.TeamInvite, exchange(cookie, url.Values{"csrf": {s.CSRF}, "email": {"bob@example.com"}}), ""); err != nil {
		t.Fatal(err)
	}

	bob, _ := r.signIn("bob@example.com")
	calls, answer, status = 0, `{"url":"https://checkout.stripe.com/c/pay/cs_test_2"}`, http.StatusOK

	if _, err := checkout(bob, "pro", Stripe); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a member checked out: %v", err)
	}

	for st, want := range map[string]int{
		"active": http.StatusBadRequest, "trialing": http.StatusBadRequest, "past_due": http.StatusBadRequest,
		"canceled": 0, "incomplete": 0, "incomplete_expired": 0,
	} {
		r.repo.subs[s.TeamID] = store.Subscription{TeamID: s.TeamID, Provider: Stripe, ExternalID: "sub_1", Plan: "pro", Status: st}

		_, err := checkout(cookie, "team", Stripe)
		if (want == 0 && err != nil) || (want != 0 && statusOf(err) != want) {
			t.Errorf("subscription %s: %v", st, err)
		}
	}

	if calls != 3 {
		t.Fatalf("the provider was called %d times, want 3 (once per status that is not paying)", calls)
	}
}

func TestSmallViewHelpers(t *testing.T) {
	for class, want := range map[int][2]string{
		-1:                      {"pill-nodata", "Not checked yet"},
		int(probe.OK):           {"pill-ok", "Operational"},
		int(probe.AuthError):    {"pill-degraded", "Key refused"},
		int(probe.RateLimited):  {"pill-degraded", "Over your rate limit"},
		int(probe.Inconclusive): {"pill-degraded", "Could not tell"},
		int(probe.Timeout):      {"pill-major", "No answer in time"},
		int(probe.ServerError):  {"pill-major", "Provider error"},
		int(probe.Network):      {"pill-major", "Could not connect"},
		int(probe.BadResponse):  {"pill-major", "Unexpected answer"},
	} {
		if pill, label := probeStatus(store.PrivateTarget{LastClass: class}); pill != want[0] || label != want[1] {
			t.Errorf("class %d: %q, %q; want %v", class, pill, label, want)
		}
	}

	if DistinctID(nil) != "" || DistinctID(&Session{UserID: 42, Email: "ada@example.com"}) != "user_42" {
		t.Error("DistinctID must be empty for nobody and opaque for a user")
	}

	utc := &Session{}
	if utc.Day(time.Time{}) != "never" || utc.Day(time.Date(2026, 10, 4, 23, 30, 0, 0, time.FixedZone("x", -5*3600))) != "5 Oct 2026" {
		t.Errorf("Day = %q, %q", utc.Day(time.Time{}), utc.Day(time.Date(2026, 10, 4, 23, 30, 0, 0, time.FixedZone("x", -5*3600))))
	}

	if count(Unlimited) != "unlimited" || count(0) != "0" || count(15) != "15" {
		t.Error("count")
	}

	if got := channelKinds(Free); !reflect.DeepEqual(got, ChannelKinds) {
		t.Errorf("Free channels = %v", got)
	}

	if got := channelKinds(Pro); !reflect.DeepEqual(got, []string{ChannelEmail, ChannelSlack, ChannelDiscord, ChannelWebhook}) {
		t.Errorf("Pro channels = %v", got)
	}

	err := CanAddSeat(Pro, 1)
	if err == nil || err.Error() == "" || statusOf(err) != http.StatusForbidden || statusOf(fmt.Errorf("wrapped: %w", err)) != http.StatusForbidden {
		t.Errorf("a refusal = %v", err)
	}

	if statusOf(errors.New("plain")) != http.StatusInternalServerError || statusOf(httpx.TooMany("slow down")) != http.StatusTooManyRequests {
		t.Error("statusOf")
	}
}

// What a visitor sees for an error we did not write for them is one fixed
// sentence; the cause goes to the log.
func TestInternalErrorsAreNotShown(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	log := &captureLog{}
	r.h.d.Logger = log

	cookie, s := r.signIn("ada@example.com")
	cause := errors.New("dial tcp 10.0.0.9:3306: connection refused")

	out, err := r.h.dashboard(&gofr.Context{Context: httpx.With(context.Background(), exchange(cookie, nil))}, s, nil, cause)
	if statusOf(err) != http.StatusInternalServerError || strings.Contains(err.Error(), "10.0.0.9") || strings.Contains(html(t, out), "10.0.0.9") {
		t.Fatalf("an internal error reached the visitor: %v", err)
	}

	if !strings.Contains(log.text(), "10.0.0.9") {
		t.Fatal("the cause was not logged")
	}

	// GoFr takes the status from the error's own type, not from one it wraps.
	wrapped := fmt.Errorf("adding a seat: %w", CanAddSeat(Pro, 1))

	_, err = r.h.dashboard(&gofr.Context{Context: httpx.With(context.Background(), exchange(cookie, nil))}, s, nil, wrapped)
	if sc, ok := err.(interface{ StatusCode() int }); !ok || sc.StatusCode() != http.StatusForbidden {
		t.Fatalf("a wrapped refusal is answered with %v", err)
	}
}

// The pricing page links to /app/billing/checkout?plan=pro and names no
// provider. That link starts a checkout with the first provider that sells
// the plan, Stripe before Razorpay.
func TestCheckoutWithoutAProvider(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, _ := r.signIn("ada@example.com")

	server := func(body string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
		t.Cleanup(srv.Close)

		return srv
	}

	r.h.Billing = NewBilling(r.repo, BillingConfig{
		StripeSecretKey: "sk", StripePricePro: "price_pro",
		RazorpayKeyID: "id", RazorpayKeySecret: "secret", RazorpayPlanPro: "plan_pro", RazorpayPlanTeam: "plan_team",
	}, "https://health.example", r.clk.now, nil)
	r.h.Billing.stripeAPI = server(`{"url":"https://checkout.stripe.com/c/pay/cs_1"}`).URL
	r.h.Billing.razorpayAPI = server(`{"short_url":"https://rzp.io/i/abc"}`).URL

	for plan, want := range map[string]string{"pro": "https://checkout.stripe.com/c/pay/cs_1", "team": "https://rzp.io/i/abc"} {
		ex := exchange(cookie, nil)
		ex.Query = url.Values{"plan": {plan}}

		out, err := r.req(r.h.Checkout, ex, "")
		if err != nil {
			t.Errorf("plan=%s with no provider: %v; want a redirect to %s", plan, err, want)
		} else if got := location(t, out); got != want {
			t.Errorf("plan=%s with no provider went to %s, want %s", plan, got, want)
		}
	}

	// A plan nobody sells is still refused, and so is a provider that was
	// named but does not sell it.
	for _, q := range []url.Values{{"plan": {"enterprise"}}, {"plan": {"team"}, "provider": {Stripe}}} {
		ex := exchange(cookie, nil)
		ex.Query = q

		if _, err := r.req(r.h.Checkout, ex, ""); statusOf(err) != http.StatusBadRequest {
			t.Errorf("%v: %v, want 400", q, err)
		}
	}
}

func TestPublicFormsAndLinks(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	var events []string

	r.h.d.Track = func(id, event string, props map[string]any) {
		events = append(events, fmt.Sprintf("%s %s %v", id, event, props["method"]))
	}

	crossSite := func(form url.Values) *httpx.Exchange {
		ex := exchange("", form)
		ex.Header.Set("Sec-Fetch-Site", "cross-site")

		return ex
	}

	// A form on another site can make us email nobody.
	for name, h := range map[string]gofr.Handler{"signin": r.h.SigninPost, "newsletter": r.h.NewsletterSubscribe} {
		if _, err := r.req(h, crossSite(url.Values{"email": {"victim@example.com"}}), ""); statusOf(err) != http.StatusForbidden {
			t.Errorf("cross-site %s: %v, want 403", name, err)
		}
	}

	otherOrigin := exchange("", url.Values{"email": {"victim@example.com"}})
	otherOrigin.Header.Set("Origin", "https://evil.example")

	if _, err := r.req(r.h.SigninPost, otherOrigin, ""); statusOf(err) != http.StatusForbidden {
		t.Errorf("signin from another origin: %v, want 403", err)
	}

	if r.mail.count() != 0 || len(r.repo.links) != 0 || len(r.repo.news) != 0 {
		t.Fatalf("a cross-site form sent %d emails, made %d links and %d subscribers", r.mail.count(), len(r.repo.links), len(r.repo.news))
	}

	for name, h := range map[string]gofr.Handler{
		"confirm": r.h.NewsletterConfirm, "unsubscribe": r.h.NewsletterUnsubscribe,
		"confirm page": r.h.NewsletterConfirmPage, "unsubscribe page": r.h.NewsletterUnsubscribePage,
	} {
		for _, token := range []string{"", "nope", strings.Repeat("0", 64)} {
			ex := exchange("", nil)
			ex.Query.Set("token", token)

			if _, err := r.req(h, ex, ""); statusOf(err) != http.StatusNotFound {
				t.Errorf("%s with token %q: %v, want 404", name, token, err)
			}
		}
	}

	// The sign-in page is for visitors; a signed-in one is sent on.
	if out, err := r.req(r.h.SigninPage, exchange("", nil), ""); err != nil || !strings.Contains(html(t, out), "email") {
		t.Fatalf("sign-in page: %v", err)
	}

	if _, err := r.req(r.h.SigninPost, exchange("", url.Values{"email": {"ada@example.com"}}), ""); err != nil {
		t.Fatal(err)
	}

	_, token, _ := strings.Cut(r.mail.last().Text, "/auth/magic?token=")
	token, _, _ = strings.Cut(token, "\n")

	ex, _, err := r.redeem(token, "")
	if err != nil {
		t.Fatal(err)
	}

	cookie := cookieNamed(ex, SessionCookie).Value

	s, err := r.h.Auth.Lookup(context.Background(), cookie)
	if err != nil {
		t.Fatal(err)
	}

	// The first sign-in made the account: it is counted once as a sign-up,
	// then as a sign-in.
	if want := []string{DistinctID(s) + " user_signed_up magic_link", DistinctID(s) + " user_signed_in magic_link"}; !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}

	// Signing in again makes no account and is no sign-up.
	if _, err := r.req(r.h.SigninPost, exchange("", url.Values{"email": {"ada@example.com"}}), ""); err != nil {
		t.Fatal(err)
	}

	if _, _, err := r.redeem(r.mailedToken(), ""); err != nil {
		t.Fatal(err)
	}

	if want := DistinctID(s) + " user_signed_in magic_link"; len(events) != 3 || events[2] != want {
		t.Fatalf("events after a second sign-in = %v, want one more %q", events, want)
	}

	if out, err := r.req(r.h.SigninPage, exchange(cookie, nil), ""); err != nil || location(t, out) != "/app" {
		t.Fatalf("sign-in page when signed in: %v, %v", out, err)
	}

	// The link is never in a tracked property.
	if strings.Contains(strings.Join(events, " "), token) || strings.Contains(strings.Join(events, " "), "ada@example.com") {
		t.Fatalf("an event carries the token or the address: %v", events)
	}
}

type brokenTeam struct {
	Repo
	fail string
}

func (b brokenTeam) CountMembers(ctx context.Context, teamID uint64) (int, error) {
	if b.fail == "CountMembers" {
		return 0, errDown
	}

	return b.Repo.CountMembers(ctx, teamID)
}

func (b brokenTeam) UserByEmail(ctx context.Context, email string) (store.User, bool, error) {
	if b.fail == "UserByEmail" {
		return store.User{}, false, errDown
	}

	return b.Repo.UserByEmail(ctx, email)
}

func (b brokenTeam) CreateUser(ctx context.Context, email, name, sub string, now time.Time) (uint64, error) {
	if b.fail == "CreateUser" {
		return 0, errDown
	}

	return b.Repo.CreateUser(ctx, email, name, sub, now)
}

func (b brokenTeam) AddMember(ctx context.Context, teamID, userID uint64, role string, now time.Time) (bool, error) {
	if b.fail == "AddMember" {
		return false, errDown
	}

	return b.Repo.AddMember(ctx, teamID, userID, role, now)
}

// An invitation that could not be stored sends no email.
func TestInvitePassesStorageErrorsOn(t *testing.T) {
	for _, fail := range []string{"CountMembers", "UserByEmail", "CreateUser", "AddMember"} {
		r := newHandlerRig(t, "https://health.example")
		_, s := r.signIn("ada@example.com")
		s.Plan = Team

		r.h.d.Store = brokenTeam{r.repo, fail}

		if _, err := r.h.invite(context.Background(), s, "bob@example.com"); !errors.Is(err, errDown) {
			t.Errorf("%s fails: %v", fail, err)
		}

		if n, _ := r.repo.CountMembers(context.Background(), s.TeamID); n != 1 || r.mail.count() != 0 {
			t.Errorf("%s fails: %d seats, %d emails", fail, n, r.mail.count())
		}
	}
}

// ---- alerts and channels ----

// scopedAlerts is fakeAlerts with what notify.Manager adds: a channel is
// removed only by its own team, and any call can be made to fail.
type scopedAlerts struct {
	*fakeAlerts

	fail map[string]error
}

func (a scopedAlerts) Rules(ctx context.Context, teamID uint64) ([]store.AlertRule, error) {
	if err := a.fail["rules"]; err != nil {
		return nil, err
	}

	return a.fakeAlerts.Rules(ctx, teamID)
}

func (a scopedAlerts) Channels(ctx context.Context, teamID uint64) ([]store.AlertChannel, error) {
	if err := a.fail["channels"]; err != nil {
		return nil, err
	}

	return a.fakeAlerts.Channels(ctx, teamID)
}

func (a scopedAlerts) AddChannel(ctx context.Context, in ChannelInput) (string, error) {
	if err := a.fail["add channel"]; err != nil {
		return "", err
	}

	return a.fakeAlerts.AddChannel(ctx, in)
}

func (a scopedAlerts) RemoveChannel(ctx context.Context, teamID, id uint64) (uint64, error) {
	if err := a.fail["remove channel"]; err != nil {
		return 0, err
	}

	return a.fakeAlerts.RemoveChannel(ctx, teamID, id)
}

// The visitor is told the alert could not be added, so it must not have
// been: a rule left behind would answer the retry with "You already have
// that alert" and alert nobody.
func TestAlertAddThatFailsLeavesNoRule(t *testing.T) {
	down := errors.New("database is down")

	for _, step := range []string{"channels", "add channel"} {
		t.Run(step+" fails", func(t *testing.T) {
			r := newHandlerRig(t, "https://health.example")
			cookie, s := r.signIn("ada@example.com")

			fail := map[string]error{step: down}
			r.h.d.Alerts = scopedAlerts{fakeAlerts: r.alerts, fail: fail}

			form := url.Values{"csrf": {s.CSRF}, "service": {"openai"}}

			out, err := r.req(r.h.AlertAdd, exchange(cookie, form), "")
			if statusOf(err) != http.StatusInternalServerError {
				t.Fatalf("add alert while %s fails: %v, %v", step, out, err)
			}

			if len(r.alerts.rules) != 0 || len(r.alerts.channels) != 0 {
				t.Fatalf("the failed add left %d rules and %d channels behind", len(r.alerts.rules), len(r.alerts.channels))
			}

			// Trying again once storage is back works, and is whole.
			delete(fail, step)

			out, err = r.req(r.h.AlertAdd, exchange(cookie, form), "")
			if err != nil || location(t, out) != "/app?msg=alert_added" {
				t.Fatalf("retry: %v, %v", out, err)
			}

			if len(r.alerts.rules) != 1 || len(r.alerts.channels) != 1 || r.alerts.channels[0].Target != "ada@example.com" {
				t.Fatalf("after the retry: %d rules, channels %+v", len(r.alerts.rules), r.alerts.channels)
			}
		})
	}
}

func TestAlertAndChannelHandlers(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.d.Alerts = scopedAlerts{fakeAlerts: r.alerts}

	cookie, s := r.signIn("ada@example.com")
	cookieB, b := r.signIn("bob@example.com")

	post := func(h gofr.Handler, form url.Values, id string) (any, error) {
		form.Set("csrf", s.CSRF)

		return r.req(h, exchange(cookie, form), id)
	}

	// A service that is not in the catalog cannot be alerted on.
	for _, slug := range []string{"", "no-such-service", " "} {
		if _, err := post(r.h.AlertAdd, url.Values{"service": {slug}}, ""); statusOf(err) != http.StatusBadRequest {
			t.Errorf("alert on %q: %v, want 400", slug, err)
		}
	}

	if len(r.alerts.rules)+len(r.alerts.channels) != 0 {
		t.Fatalf("a refused alert stored %d rules and %d channels", len(r.alerts.rules), len(r.alerts.channels))
	}

	// The first alert: the slug is trimmed, the severity parsed, and an
	// email channel to the visitor comes with it.
	if out, err := post(r.h.AlertAdd, url.Values{"service": {" openai "}, "min_severity": {"partial-outage"}}, ""); err != nil ||
		location(t, out) != "/app?msg=alert_added" {
		t.Fatalf("first alert: %v, %v", out, err)
	}

	rule := r.alerts.rules[0]
	if rule.TeamID != s.TeamID || rule.ServiceID != 7 || rule.MinSeverity != uint8(status.Partial) {
		t.Fatalf("stored rule = %+v", rule)
	}

	if len(r.alerts.channels) != 1 || r.alerts.channels[0].Kind != ChannelEmail || r.alerts.channels[0].TeamID != s.TeamID {
		t.Fatalf("channels = %+v", r.alerts.channels)
	}

	// A second alert does not add a second channel.
	if _, err := post(r.h.AlertAdd, url.Values{"service": {"openai"}}, ""); err != nil || len(r.alerts.channels) != 1 {
		t.Fatalf("second alert: %v, %d channels", err, len(r.alerts.channels))
	}

	// An email channel goes to the signed-in address, whatever is posted.
	if _, err := r.h.d.Alerts.RemoveChannel(context.Background(), s.TeamID, r.alerts.channels[0].ID); err != nil {
		t.Fatal(err)
	}

	if out, err := post(r.h.ChannelAdd, url.Values{"kind": {"email"}, "email": {"stranger@example.org"}}, ""); err != nil ||
		location(t, out) != "/app?msg=channel_added" {
		t.Fatalf("email channel: %v, %v", out, err)
	}

	if got := r.alerts.channels[0].Target; got != "ada@example.com" {
		t.Fatalf("email channel goes to %q", got)
	}

	// A kind that is not known is refused, and nothing is stored.
	for _, kind := range []string{"sms", ""} {
		out, err := post(r.h.ChannelAdd, url.Values{"kind": {kind}, "url": {"https://hooks.example.com/in/SECRETPATH9"}}, "")
		if statusOf(err) != http.StatusForbidden || strings.Contains(html(t, out), "SECRETPATH9") {
			t.Errorf("%q channel on Free: %v", kind, err)
		}
	}

	if len(r.alerts.channels) != 1 {
		t.Fatalf("%d channels after the refusals", len(r.alerts.channels))
	}

	// On Team, a webhook's secret is on the answering page once; the URL and
	// the surrounding spaces of what was typed are not.
	r.repo.teams[s.TeamID] = teamRow(s.TeamID, "team")

	out, err := post(r.h.ChannelAdd, url.Values{"kind": {"webhook"}, "url": {"  https://hooks.example.com/in/SECRETPATH9 "}}, "")
	if err != nil {
		t.Fatal(err)
	}

	if page := html(t, out); !strings.Contains(page, "generated-signing-secret") || strings.Contains(page, "SECRETPATH9") ||
		!strings.Contains(page, "Channel added.") {
		t.Fatal("the page after adding a webhook does not show the secret once, or shows the URL")
	}

	hook := r.alerts.channels[1]
	if hook.Target != "hooks.example.com ••••ATH9" {
		t.Fatalf("webhook target = %q; the URL was not trimmed", hook.Target)
	}

	// Another team can neither delete the channel nor the rule, by ID.
	for name, h := range map[string]gofr.Handler{"channel": r.h.ChannelDelete, "alert": r.h.AlertDelete} {
		id := hook.ID
		if name == "alert" {
			id = rule.ID
		}

		out, err := r.req(h, exchange(cookieB, url.Values{"csrf": {b.CSRF}}), uintString(id))
		if statusOf(err) != http.StatusNotFound {
			t.Errorf("team B deleting team A's %s: %v, want 404", name, err)
		}

		if strings.Contains(html(t, out), "hooks.example.com") {
			t.Errorf("team A's channel is on team B's page")
		}
	}

	if len(r.alerts.channels) != 2 || len(r.alerts.rules) != 2 {
		t.Fatalf("team B deleted something: %d channels, %d rules", len(r.alerts.channels), len(r.alerts.rules))
	}

	// IDs that are not IDs.
	for _, id := range []string{"", "0", "-1", "abc", "1 OR 1=1", "18446744073709551616"} {
		for name, h := range map[string]gofr.Handler{"channel": r.h.ChannelDelete, "alert": r.h.AlertDelete} {
			if _, err := post(h, url.Values{}, id); statusOf(err) != http.StatusNotFound {
				t.Errorf("delete %s %q: %v, want 404", name, id, err)
			}
		}
	}

	// The owner deletes both; a second delete finds nothing.
	if out, err := post(r.h.ChannelDelete, url.Values{}, uintString(hook.ID)); err != nil || !strings.HasPrefix(location(t, out), "/app?msg=channel_deleted&undo=") {
		t.Fatalf("delete channel: %v, %v", out, err)
	}

	if _, err := post(r.h.ChannelDelete, url.Values{}, uintString(hook.ID)); statusOf(err) != http.StatusNotFound {
		t.Fatalf("delete channel twice: %v", err)
	}

	if out, err := post(r.h.AlertDelete, url.Values{}, uintString(rule.ID)); err != nil || !strings.HasPrefix(location(t, out), "/app?msg=alert_deleted&undo=") {
		t.Fatalf("delete alert: %v, %v", out, err)
	}

	if _, err := post(r.h.AlertDelete, url.Values{}, uintString(rule.ID)); statusOf(err) != http.StatusNotFound {
		t.Fatalf("delete alert twice: %v", err)
	}

	if len(r.alerts.channels) != 1 || len(r.alerts.rules) != 1 {
		t.Fatalf("left: %d channels, %d rules", len(r.alerts.channels), len(r.alerts.rules))
	}
}

// A rule outlives its service leaving the catalog: it is still listed, under
// a name that says what it was, and can still be removed.
func TestAlertForAServiceThatLeftTheCatalog(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")

	_ = r.alerts.AddRule(context.Background(), RuleInput{TeamID: s.TeamID, Plan: Free, ServiceID: 99, MinSeverity: status.Major})

	out, err := r.page("/app/alerts", cookie)
	if err != nil {
		t.Fatal(err)
	}

	if page := html(t, out); !strings.Contains(page, "Service 99") || !strings.Contains(page, "Major outage") {
		t.Fatal("the rule for a service that left the catalog is not on the dashboard")
	}

	out, err = r.req(r.h.AlertDelete, exchange(cookie, url.Values{"csrf": {s.CSRF}}), uintString(r.alerts.rules[0].ID))
	if err != nil || !strings.HasPrefix(location(t, out), "/app?msg=alert_deleted&undo=") || len(r.alerts.rules) != 0 {
		t.Fatalf("delete: %v, %v", out, err)
	}
}

func TestAlertHandlersWithoutAlerts(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")

	r.h.d.Alerts = nil

	for name, h := range map[string]gofr.Handler{
		"add alert": r.h.AlertAdd, "delete alert": r.h.AlertDelete, "add channel": r.h.ChannelAdd, "delete channel": r.h.ChannelDelete,
	} {
		_, err := r.req(h, exchange(cookie, url.Values{"csrf": {s.CSRF}, "service": {"openai"}, "kind": {"email"}}), "1")
		if statusOf(err) != http.StatusNotFound {
			t.Errorf("%s with alerts off: %v, want 404", name, err)
		}
	}

	// With alerts on and no catalog, an alert cannot be added either.
	r.h.d.Alerts, r.h.d.Services = r.alerts, nil

	if _, err := r.req(r.h.AlertAdd, exchange(cookie, url.Values{"csrf": {s.CSRF}, "service": {"openai"}}), ""); statusOf(err) != http.StatusNotFound ||
		len(r.alerts.rules) != 0 {
		t.Fatalf("add alert with no catalog: %v", err)
	}
}

// Dodo's test mode is open to operators on ADMIN_EMAILS only; everyone else
// is told the plan cannot be bought, and nothing reaches Dodo.
func TestDodoTestCheckoutIsForOperators(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	hits := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/checkouts/preview" {
			_, _ = io.WriteString(w, `{"currency":"USD","recurring_breakup":{"subtotal":7900,"discount":0}}`)

			return
		}

		hits++

		_, _ = io.WriteString(w, `{"session_id":"cks_1","checkout_url":"https://test.checkout.dodopayments.com/session/cks_1"}`)
	}))
	defer srv.Close()

	r.h.Billing = NewBilling(r.repo, dodoConfig(DodoTest), "https://health.example", r.clk.now, nil)
	r.h.Billing.dodoAPI = srv.URL

	checkout := func(email string) (any, error) {
		cookie, _ := r.signIn(email)
		ex := exchange(cookie, nil)
		ex.Query = url.Values{"plan": {"pro"}, "provider": {"dodo"}, "period": {"year"}}

		return r.req(r.h.Checkout, ex, "")
	}

	if _, err := checkout("ada@example.com"); err == nil || hits != 0 {
		t.Fatalf("a visitor opened the test checkout: %v, %d calls", err, hits)
	}

	out, err := checkout("root@example.com")
	if err != nil || hits != 1 || location(t, out) != "https://test.checkout.dodopayments.com/session/cks_1" {
		t.Fatalf("the operator's test checkout: %v, %d calls", err, hits)
	}
}

// In Dodo's test mode an operator's billing section is a test card, with a
// monthly and a yearly test checkout and a bar that says no money moves.
// Anyone else sees no card, no bar and no checkout link.
func TestOperatorsSeeTheTestModeBillingCard(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.Billing = NewBilling(r.repo, dodoConfig(DodoTest), "https://health.example", r.clk.now, nil)

	page := func(email string) string {
		cookie, _ := r.signIn(email)

		out, err := r.page("/app/billing", cookie)
		if err != nil {
			t.Fatal(err)
		}

		return html(t, out)
	}

	// The bar that says so is the shell's (internal/web), over every page.
	admin := page("root@example.com")
	for _, want := range []string{
		`id="test-billing"`, "no money moves", "Test: $9 a month", "Test: $79 a year", "14-day free trial",
		`href="/app/billing/checkout?plan=pro&amp;provider=dodo&amp;price=900"`, `href="/app/billing/checkout?plan=pro&amp;provider=dodo&amp;period=year&amp;price=7900"`,
	} {
		if !strings.Contains(admin, want) {
			t.Errorf("the operator's dashboard lacks %q", want)
		}
	}

	visitor := page("ada@example.com")
	for _, never := range []string{`id="test-mode"`, `id="test-billing"`, "/app/billing/checkout"} {
		if strings.Contains(visitor, never) {
			t.Errorf("a visitor's dashboard has %q", never)
		}
	}
}

// Billing opens on the monthly price, with the yearly one second and what it
// saves beside it. A link that names the year opens on the year, as does a
// checkout for a year that comes back to this page.
func TestBillingOpensOnTheMonthlyPrice(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.Billing = NewBilling(r.repo, dodoConfig(DodoTest), "https://health.example", r.clk.now, nil)

	cookie, _ := r.signIn("root@example.com")

	const month, year = `id="per-month"`, `id="per-year"`

	for path, want := range map[string][]string{
		"/app/billing": {month + " checked>", ">Monthly</label>", year + ">", ">Yearly, save 27%</label>",
			`<span class="month">$9 <small>a month`, `<span class="year">$79 <small>a year`, "Test: $9 a month", "Test: $79 a year"},
		"/app/billing?period=year": {month + ">", year + " checked>"},
	} {
		body, at := r.pages(cookie, path), 0

		for _, p := range want {
			i := strings.Index(body[at:], p)
			if i < 0 {
				t.Errorf("%s: %q is missing, or not after what comes before it in %q", path, p, want)

				break
			}

			at += i + len(p)
		}
	}
}

// A release walk drives a headless browser through the live site, and may
// sign up and join a waitlist like a visitor. It is not one: none of its
// product events are sent. A person's browser is counted as before.
func TestAnAutomatedBrowserSendsNoProductEvents(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")

	var events []string

	r.h.d.Track = func(id, event string, _ map[string]any) { events = append(events, id+" "+event) }

	as := func(ua string) (context.Context, *httpx.Exchange) {
		ex := &httpx.Exchange{Header: http.Header{"User-Agent": {ua}}}

		return httpx.With(context.Background(), ex), ex
	}

	walk, walkEx := as("Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/143.0.0.0 Safari/537.36")
	r.h.signedUp(walk, 7, "magic_link")
	r.h.trackVisitor(walkEx, "waitlist_joined", nil)

	if len(events) != 0 {
		t.Fatalf("a headless browser's events were sent: %v", events)
	}

	person, personEx := as("Mozilla/5.0 (iPhone; CPU iPhone OS 19_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/19.1 Mobile/15E148 Safari/604.1")
	r.h.signedUp(person, 7, "magic_link")
	r.h.trackVisitor(personEx, "waitlist_joined", nil)

	if want := []string{"user_7 user_signed_up", " waitlist_joined"}; !reflect.DeepEqual(events, want) {
		t.Fatalf("a person's events = %q, want %q", events, want)
	}
}

// Every address that leads to a page of the dashboard names a page the
// dashboard has, and the template has a part for every page.
func TestAppAliasesLeadToSectionsThatExist(t *testing.T) {
	page, err := os.ReadFile("../../web/templates/app_dashboard.html")
	if err != nil {
		t.Fatal(err)
	}

	paths := map[string]bool{}
	for _, sec := range sections {
		paths[sec.Path] = true

		if !strings.Contains(string(page), `{{if eq .Section "`+sec.Key+`"}}`) {
			t.Errorf("the dashboard template has no part for %s", sec.Key)
		}
	}

	for path, to := range appAliases {
		if !paths[to] {
			t.Errorf("%s leads to %s, which is no page of the dashboard", path, to)
		}
	}
}

// A form is answered on the page it is on.
func TestSectionOf(t *testing.T) {
	for path, want := range map[string]string{
		"": "/app", "/app": "/app", "/app/alerts": "/app/alerts", "/app/alerts/7/delete": "/app/alerts",
		"/app/channels/3/delete": "/app/channels", "/app/probes": "/app/checks", "/app/probes/2/delete": "/app/checks",
		"/app/checks": "/app/checks", "/app/keys/1/revoke": "/app/keys", "/app/team/invite": "/app/settings",
		"/app/billing/checkout": "/app/billing", "/app/settingsx": "/app",
	} {
		if got := sectionOf(path).Path; got != want {
			t.Errorf("sectionOf(%q) = %q, want %q", path, got, want)
		}
	}
}

// The Add alert dialog: any problem by default, "Only serious problems" for
// partial outages and worse, a drift box only for services drift checks run
// on, and services already alerted folded into one line.
func TestAddAlertDialog(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.d.ServiceList = func() []ServiceRef {
		return []ServiceRef{{ID: 7, Slug: "openai", Name: "OpenAI", Drift: true}, {ID: 8, Slug: "status-only", Name: "Status Only"}}
	}
	r.h.d.Services = func(slug string) (uint32, string, bool) {
		switch slug {
		case "openai":
			return 7, "OpenAI", true
		case "status-only":
			return 8, "Status Only", true
		}

		return 0, "", false
	}

	cookie, s := r.signIn("ada@example.com")
	_ = r.repo.SetTeamPlan(context.Background(), s.TeamID, "pro")

	// With no drift score there is nothing to alert on, on Pro too.
	if page := r.pages(cookie, "/app/alerts"); strings.Contains(page, `id="drift-box"`) {
		t.Error("the drift box shows while no model has a drift score")
	}

	r.h.d.DriftScored = func() bool { return true }

	page := r.pages(cookie, "/app/alerts")
	for _, gone := range []string{`name="min_severity"`, `name="kind"`, "Pick any number", "Alert me about"} {
		if strings.Contains(page, gone) {
			t.Errorf("the dialog still has %q", gone)
		}
	}

	if !strings.Contains(page, `name="serious"`) || !strings.Contains(page, "Only serious problems") ||
		!strings.Contains(page, `id="drift-box"`) || strings.Contains(page, "Already alerting") {
		t.Fatal("the dialog lacks the serious toggle or the drift box, or shows an empty already line")
	}

	post := func(form url.Values) {
		t.Helper()
		form.Set("csrf", s.CSRF)

		if _, err := r.req(r.h.AlertAdd, exchange(cookie, form), ""); err != nil {
			t.Fatal(err)
		}
	}

	// Any problem, by default; the drift box adds a drift alert only where
	// drift checks run.
	post(url.Values{"service": {"openai", "status-only"}, "drift": {"1"}})

	got := map[string]uint8{}
	for _, rule := range r.alerts.rules {
		got[fmt.Sprintf("%d/%s", rule.ServiceID, rule.Kind)] = rule.MinSeverity
	}

	want := map[string]uint8{"7/status": uint8(status.Degraded), "8/status": uint8(status.Degraded), "7/drift": uint8(status.Degraded)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rules = %v, want %v", got, want)
	}

	// Picked services leave the list and fold into one line.
	page = r.pages(cookie, "/app/alerts")
	if strings.Contains(page, `name="service" value="openai"`) || !strings.Contains(page, "Already alerting: 2") {
		t.Error("services already alerted are still in the list, or not folded into one line")
	}

	// Only serious problems: partial outage and worse.
	r.alerts.rules = nil
	post(url.Values{"service": {"status-only"}, "serious": {"1"}})

	if len(r.alerts.rules) != 1 || r.alerts.rules[0].MinSeverity != uint8(status.Partial) || r.alerts.rules[0].Kind != store.RuleStatus {
		t.Fatalf("serious: rules = %+v", r.alerts.rules)
	}

	// Free has no drift alerts: no box, and a posted box adds none.
	_ = r.repo.SetTeamPlan(context.Background(), s.TeamID, "free")
	r.alerts.rules = nil

	if page := r.pages(cookie, "/app/alerts"); strings.Contains(page, `id="drift-box"`) {
		t.Error("Free sees the drift box")
	}

	post(url.Values{"service": {"openai"}, "drift": {"1"}})

	if len(r.alerts.rules) != 1 || r.alerts.rules[0].Kind != store.RuleStatus {
		t.Fatalf("Free with the drift box: rules = %+v", r.alerts.rules)
	}
}

// Each channel shows how its last alert went, and a test can be sent to it
// from the page: success says so, a failure says why.
func TestChannelTestAndLastDelivery(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	r.h.d.Alerts = scopedAlerts{fakeAlerts: r.alerts}

	cookie, s := r.signIn("ada@example.com")
	at := time.Date(2026, 12, 18, 11, 22, 0, 0, time.UTC)
	r.alerts.channels = []store.AlertChannel{
		{ID: 1, TeamID: s.TeamID, Kind: ChannelEmail, Target: "ada@example.com"},
		{ID: 2, TeamID: s.TeamID, Kind: ChannelWebhook, Target: "hooks.example.com ••••wxyz",
			LastStatus: store.DeliveryFailed, LastError: "endpoint answered 404 (hooks.slack.com)", LastAt: at},
		{ID: 3, TeamID: s.TeamID, Kind: ChannelSlack, Target: "hooks.slack.com ••••abcd", LastStatus: store.DeliverySent, LastAt: at},
	}

	// No sender: no button.
	if page := r.pages(cookie, "/app/channels"); strings.Contains(page, "Send test") {
		t.Fatal("a Send test button without anything to send it")
	}

	var tested []uint64

	r.h.SetChannelTest(func(_ context.Context, team, id uint64, _ Plan) error {
		if team != s.TeamID {
			t.Errorf("test for team %d", team)
		}

		tested = append(tested, id)

		switch id {
		case 2:
			return errors.New("endpoint answered 404")
		case 1:
			return httpx.TooMany("Wait a minute and try again.")
		}

		return nil
	})

	page := r.pages(cookie, "/app/channels")
	page += "\n" + strings.Join(strings.Fields(tagsRe.ReplaceAllString(page, " ")), " ") // and its words alone

	for _, want := range []string{
		"Last alert", "Nothing sent yet", "Failed 18 Dec 11:22 UTC", "hooks.slack.com no longer knows this address (404). Add the channel again.", "Delivered 18 Dec 11:22 UTC",
		`action="/app/channels/2/test"`, "Send test",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("channels page lacks %q", want)
		}
	}

	post := func(id string) (any, error) {
		ex := exchange(cookie, url.Values{"csrf": {s.CSRF}})
		ex.Path = "/app/channels/" + id + "/test"

		return r.req(r.h.ChannelTest, ex, id)
	}

	if out, err := post("3"); err != nil || location(t, out) != "/app/channels?msg=channel_tested" {
		t.Fatalf("test to Slack: %v, %v", out, err)
	}

	out, err := post("2")
	if statusOf(err) != http.StatusBadRequest || !strings.Contains(html(t, out), "The test did not go through: endpoint answered 404.") {
		t.Fatalf("failed test: %v", err)
	}

	// A refusal is shown as it is worded.
	out, err = post("1")
	if statusOf(err) != http.StatusTooManyRequests || !strings.Contains(html(t, out), "Wait a minute and try again.") ||
		strings.Contains(html(t, out), "did not go through") {
		t.Fatalf("refused test: %v", err)
	}

	if _, err := post("abc"); statusOf(err) != http.StatusNotFound {
		t.Fatalf("bad id: %v", err)
	}

	if !slices.Equal(tested, []uint64{3, 2, 1}) {
		t.Fatalf("tested %v", tested)
	}

	if notices["channel_tested"] == "" {
		t.Fatal("no notice for a sent test")
	}
}

func TestAddingAStatusAlertReportsIt(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")

	fail := map[string]error{}
	r.h.d.Alerts = scopedAlerts{fakeAlerts: r.alerts, fail: fail}

	type added struct {
		team    uint64
		service uint32
	}

	var got []added

	r.h.SetStatusAlertAdded(func(_ context.Context, team uint64, service uint32) {
		got = append(got, added{team, service})
	})

	// An add that fails is not reported.
	fail["add channel"] = errors.New("database is down")

	form := url.Values{"csrf": {s.CSRF}, "service": {"openai"}}
	if _, err := r.req(r.h.AlertAdd, exchange(cookie, form), ""); err == nil || len(got) != 0 {
		t.Fatalf("failed add: %v, reported %v", err, got)
	}

	delete(fail, "add channel")

	if out, err := r.req(r.h.AlertAdd, exchange(cookie, form), ""); err != nil || location(t, out) != "/app?msg=alert_added" {
		t.Fatalf("add: %v, %v", out, err)
	}

	if len(got) != 1 || got[0].team != s.TeamID || got[0].service != r.alerts.rules[0].ServiceID {
		t.Fatalf("reported %v, want one for team %d and the alert's service", got, s.TeamID)
	}

	// A drift alert is not about an outage.
	form.Set("kind", store.RuleDrift)
	_, _ = r.req(r.h.AlertAdd, exchange(cookie, form), "")

	if len(got) != 1 {
		t.Fatalf("a drift alert was reported: %v", got)
	}
}

// "Alert me about X" on a status page signs in with next set to the alerts
// page for X: the sign-in may come back there, and X is already ticked.
func TestAlertMeComesBackWithTheServicePicked(t *testing.T) {
	const next = "/app/alerts?service=openai"
	if got := SafeNext(next); got != next {
		t.Fatalf("SafeNext(%q) = %q: the sign-in would not come back", next, got)
	}

	r := newHandlerRig(t, "https://health.example")
	r.h.d.ServiceList = func() []ServiceRef {
		return []ServiceRef{{ID: 7, Slug: "openai", Name: "OpenAI"}, {ID: 8, Slug: "status-only", Name: "Status Only"}}
	}

	cookie, _ := r.signIn("ada@example.com")

	page := r.pages(cookie, next)
	if !strings.Contains(page, `name="service" value="openai" checked`) {
		t.Error("the service named in the link is not ticked")
	}

	if strings.Contains(page, `value="status-only" checked`) {
		t.Error("a service the link does not name is ticked")
	}

	if strings.Contains(r.pages(cookie, "/app/alerts"), `value="openai" checked`) {
		t.Error("a service is ticked with none named in the link")
	}
}

// The free trial stands beside a plan that can be bought, and not beside one
// that is coming soon.
func TestTheTrialIsNamedOnlyWithAPlanThatCanBeBought(t *testing.T) {
	for _, sold := range []bool{true, false} {
		r := newHandlerRig(t, "https://health.example")
		r.h.caps.buy = map[Plan]bool{Pro: sold}
		cookie, _ := r.signIn("ada@example.com")

		page := r.pages(cookie, "/app/billing")
		if strings.Contains(page, Trial()) != sold || strings.Contains(page, "Paid plans are coming soon.") == sold {
			t.Errorf("sold %v: names the trial %v, coming soon %v", sold, strings.Contains(page, Trial()), strings.Contains(page, "Paid plans are coming soon."))
		}
	}
}

// Billing names a payment provider as its customers know it.
func TestBillingNamesTheProvider(t *testing.T) {
	r := newHandlerRig(t, "https://health.example")
	cookie, s := r.signIn("ada@example.com")
	r.repo.subs[s.TeamID] = store.Subscription{TeamID: s.TeamID, Provider: Dodo, ExternalID: "sub_1", Plan: "pro", Status: "active"}

	if page := r.pages(cookie, "/app/billing"); !strings.Contains(page, "<dt>Payments by</dt><dd>Dodo Payments</dd>") {
		t.Error("Billing does not name Dodo Payments")
	}

	for _, p := range Providers {
		if providerName(p) == p {
			t.Errorf("%s has no name", p)
		}
	}
}
