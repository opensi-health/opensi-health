package account

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Connecting an app: Claude, or a coding tool, asks to watch a person's
// projects for them. It is OAuth 2.1 as the Model Context Protocol asks for
// it: the app registers itself, sends the person here, the person signs in
// and allows it, and the app trades a code for tokens of its own. Only what
// the MCP server offers under a token can be done with them: no page and no
// API route takes one.

const (
	oauthPath     = "/oauth"
	authorizePath = oauthPath + "/authorize"
	consentPath   = oauthPath + "/consent"
	tokenPath     = oauthPath + "/token"
	revokePath    = oauthPath + "/revoke"
	// RegisterPath takes a JSON body, so the middleware keeps it raw.
	RegisterPath = oauthPath + "/register"

	resourceMeta = "/.well-known/oauth-protected-resource"
	serverMeta   = "/.well-known/oauth-authorization-server"

	// mcpPath is the one thing the tokens open.
	mcpPath = "/mcp"
	// What an app may be allowed: the person's own projects, and their alerts
	// about the services we track with the places those go to. The page asks
	// for both at once. A connection from before alerts has the first alone.
	AppScope   = "projects"
	AlertScope = "alerts"
	AllScopes  = AppScope + " " + AlertScope

	pageConsent   = "app_consent"
	pageConnected = "app_connected"

	// askCookie holds what the app asked for while the person signs in.
	askCookie = "opensi_ask"
	askTTL    = 30 * time.Minute
	askMax    = 3500

	codeLife    = 5 * time.Minute
	accessLife  = time.Hour
	refreshLife = 90 * 24 * time.Hour
	// refreshAgain is how long a refresh token still works after it was
	// used: an app that lost our answer asks again. After that a second use
	// means that somebody else has it, and the connection ends.
	refreshAgain = time.Minute

	// grantsKept is how many connections one person keeps.
	grantsKept = 20

	appNameMax   = 60
	redirectsMax = 5
	redirectMax  = 300
)

// AppRepo is the storage of the connections. *store.Store implements it.
type AppRepo interface {
	CreateAppGrant(ctx context.Context, g store.AppGrant, t store.AppToken, keep int, now time.Time) (uint64, error)
	AddAppTokens(ctx context.Context, list []store.AppToken, now time.Time) error
	AppTokenByHash(ctx context.Context, hash string, now time.Time) (store.AppCaller, bool, error)
	SpendAppToken(ctx context.Context, hash string, now time.Time) (bool, error)
	TouchAppGrant(ctx context.Context, id uint64, now time.Time) error
	AppGrants(ctx context.Context, userID uint64, now time.Time) ([]store.AppGrant, error)
	DeleteAppGrant(ctx context.Context, userID, id uint64) (bool, error)
	SweepApps(ctx context.Context, now time.Time) error
}

// appLimits bound what costs us something and needs no sign-in.
//
// renew is by connection: an app renews its token once an hour or so.
type appLimits struct{ register, token, renew *httpx.Limiter }

// renewsADay is how often one connection gets a new token in a day.
const renewsADay = 200

func newAppLimits(now func() time.Time) *appLimits {
	l := &appLimits{register: httpx.NewLimiter(30, time.Hour), token: httpx.NewLimiter(60, time.Minute), renew: httpx.NewLimiter(renewsADay, 24*time.Hour)}
	l.register.SetClock(now)
	l.token.SetClock(now)
	l.renew.SetClock(now)

	return l
}

// AppsOn reports whether apps can be connected: there is something for them
// to do, a way to sign in, and a secret to sign with.
func (h *Handlers) AppsOn() bool {
	return h.d.My != nil && h.d.SessionSecret != "" && h.caps.Live(FeatureSignin)
}

func (h *Handlers) registerApps(app *gofr.App) {
	if !h.AppsOn() {
		return
	}

	app.GET(resourceMeta, h.ResourceMeta)
	app.GET(resourceMeta+mcpPath, h.ResourceMeta)
	app.GET(serverMeta, h.ServerMeta)
	app.POST(RegisterPath, h.AppRegister)
	app.GET(authorizePath, h.AppAuthorize)
	app.GET(consentPath, h.AppConsentPage)
	app.POST(consentPath, h.AppConsent)
	app.POST(tokenPath, h.AppToken)
	app.POST(revokePath, h.AppRevoke)
	app.POST("/app/services/apps/{id}/disconnect", h.AppDisconnect)
}

func (h *Handlers) base() string { return strings.TrimRight(h.d.BaseURL, "/") }

// ---- what an app reads first ----

func jsonAnswer(ctx *gofr.Context, code int, v any) (any, error) {
	ex := httpx.From(ctx)
	ex.SetStatus(code)
	ex.SetHeader("Cache-Control", "no-store")

	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}

	return httpx.Bytes("application/json", b), nil
}

// ResourceMeta says who gives the tokens for /mcp (RFC 9728).
func (h *Handlers) ResourceMeta(ctx *gofr.Context) (any, error) {
	return jsonAnswer(ctx, http.StatusOK, map[string]any{
		"resource": h.base() + mcpPath, "authorization_servers": []string{h.base()}, "scopes_supported": []string{AppScope, AlertScope},
		"bearer_methods_supported": []string{"header"}, "resource_name": "OpenSI Health", "resource_documentation": h.base() + "/guides/mcp",
	})
}

// ServerMeta says how to get one (RFC 8414).
func (h *Handlers) ServerMeta(ctx *gofr.Context) (any, error) {
	b := h.base()

	return jsonAnswer(ctx, http.StatusOK, map[string]any{
		"issuer": b, "authorization_endpoint": b + authorizePath, "token_endpoint": b + tokenPath,
		"registration_endpoint": b + RegisterPath, "revocation_endpoint": b + revokePath,
		"response_types_supported": []string{"code"}, "response_modes_supported": []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"scopes_supported":                               []string{AppScope, AlertScope},
		"authorization_response_iss_parameter_supported": true,
		"service_documentation":                          b + "/guides/mcp",
	})
}

// ---- registration ----

// appClient is an app as it registered. Nothing of it is stored: the client
// ID holds it, signed, so registering costs us no row.
type appClient struct {
	Name      string   `json:"n"`
	Redirects []string `json:"r"`
	At        int64    `json:"t"`
}

func (h *Handlers) appSign(kind, payload string) string {
	return hmacHex(h.d.SessionSecret, "opensi "+kind+"|"+payload)
}

func (h *Handlers) appSeal(kind string, v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}

	p := base64.RawURLEncoding.EncodeToString(b)

	return p + "." + h.appSign(kind, p), nil
}

func (h *Handlers) appUnseal(kind, raw string, into any) bool {
	p, mac, ok := strings.Cut(raw, ".")
	if !ok || !httpx.Equal(mac, h.appSign(kind, p)) {
		return false
	}

	b, err := base64.RawURLEncoding.DecodeString(p)

	return err == nil && json.Unmarshal(b, into) == nil
}

// appSchemes are the address schemes of coding tools that take the person
// back to an app on their computer. Any other scheme is refused: a browser
// would hand it to whatever program claims it.
var appSchemes = []string{"cursor", "vscode", "vscode-insiders", "windsurf"}

// goodRedirect reports whether an app may be sent a code at an address: https
// on a named host, this computer, or a coding tool's own scheme.
func goodRedirect(raw string) bool {
	if len(raw) > redirectMax || strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune(`"'<>\`, r) }) {
		return false
	}

	u, err := url.Parse(raw)
	if err != nil || strings.ContainsFunc(u.Host, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789.-_:[]", unicode.ToLower(r))
	}) {
		return false
	}

	if u.User != nil || u.Fragment != "" || strings.HasSuffix(raw, "#") || u.Host == "" {
		return false
	}

	switch {
	case u.Scheme == "https":
		return strings.Contains(u.Hostname(), ".") && net.ParseIP(u.Hostname()) == nil
	case u.Scheme == "http":
		return loopback(u)
	}

	return slices.Contains(appSchemes, u.Scheme)
}

func loopback(u *url.URL) bool {
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return true
	}

	return false
}

// takes reports whether an app registered an address. One on this computer
// may name another port each time (RFC 8252, section 7.3).
func (c appClient) takes(raw string) bool {
	if !goodRedirect(raw) {
		return false
	}

	if slices.Contains(c.Redirects, raw) {
		return true
	}

	u, _ := url.Parse(raw)
	if u.Scheme != "http" {
		return false
	}

	return slices.ContainsFunc(c.Redirects, func(r string) bool {
		x, err := url.Parse(r)

		return err == nil && x.Scheme == "http" && x.Hostname() == u.Hostname() && x.EscapedPath() == u.EscapedPath() && x.RawQuery == u.RawQuery
	})
}

func appError(ctx *gofr.Context, code int, kind, text string) (any, error) {
	return jsonAnswer(ctx, code, map[string]string{"error": kind, "error_description": text})
}

// AppRegister is POST /oauth/register (RFC 7591).
func (h *Handlers) AppRegister(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !h.apps.register.AllowFrom(ex.IP) {
		return appError(ctx, http.StatusTooManyRequests, "temporarily_unavailable", "too many registrations from this address; try again in an hour")
	}

	var in struct {
		Name      string   `json:"client_name"`
		Redirects []string `json:"redirect_uris"`
	}

	if err := json.Unmarshal(bytes.TrimSpace(ex.Body), &in); err != nil {
		return appError(ctx, http.StatusBadRequest, "invalid_client_metadata", "the body is not a JSON object with redirect_uris")
	}

	if len(in.Redirects) == 0 || len(in.Redirects) > redirectsMax || slices.ContainsFunc(in.Redirects, func(r string) bool { return !goodRedirect(r) }) {
		return appError(ctx, http.StatusBadRequest, "invalid_redirect_uri", "send 1 to 5 redirect_uris: https, or http on localhost")
	}

	c := appClient{Name: appName(in.Name), Redirects: in.Redirects, At: h.d.Now().Unix()}

	id, err := h.appSeal("app", c)
	if err != nil {
		return nil, err
	}

	return jsonAnswer(ctx, http.StatusCreated, map[string]any{
		"client_id": id, "client_id_issued_at": c.At, "client_name": c.Name, "redirect_uris": c.Redirects,
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
		"token_endpoint_auth_method": "none", "scope": AllScopes,
	})
}

// appName is what an app calls itself, made fit to show. It is the app's
// word, so a page that shows it also says where the person will be sent.
func appName(raw string) string {
	raw = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}

		return r
	}, strings.ToValidUTF8(raw, ""))

	raw = strings.Join(strings.Fields(raw), " ")
	if utf8.RuneCountInString(raw) > appNameMax {
		raw = string([]rune(raw)[:appNameMax])
	}

	if raw == "" {
		return "An app"
	}

	return raw
}

func (h *Handlers) client(id string) (appClient, bool) {
	var c appClient

	return c, h.appUnseal("app", id, &c)
}

// ---- the person allows it ----

// appAsk is what an app asked for. It waits in a signed cookie while the
// person signs in, so nothing is stored for an app that nobody allowed.
type appAsk struct {
	Client    string `json:"c"` // SHA-256 of the client ID
	Name      string `json:"n"`
	Redirect  string `json:"r"`
	State     string `json:"s,omitempty"`
	Challenge string `json:"p"`
	Until     int64  `json:"u"`
	// Scope is what the app may be allowed, as asked for: AppScope alone, or
	// "" for everything there is.
	Scope string `json:"a,omitempty"`
}

// askedScope is AppScope for an app that asked for the projects and not for
// the alerts, and "" otherwise.
func askedScope(raw string) string {
	if f := strings.Fields(raw); slices.Contains(f, AppScope) && !slices.Contains(f, AlertScope) {
		return AppScope
	}

	return ""
}

// Host is where the app takes the person back to, as the pages say it.
func (a appAsk) Host() string {
	u, err := url.Parse(a.Redirect)
	if err != nil {
		return ""
	}

	if u.Scheme != "https" {
		return ""
	}

	return u.Hostname()
}

// known are the hosts of the apps we have read about. A person sent to any
// other is told so.
var knownApps = []string{"claude.ai", "claude.com", "chatgpt.com", "vscode.dev", "insiders.vscode.dev", "cursor.com", "www.cursor.com",
	"antigravity.google", "www.perplexity.ai", "enterprise.perplexity.ai"}

func (h *Handlers) appAsked(ctx *gofr.Context) (appAsk, string, bool) {
	raw := httpx.From(ctx).Cookie(askCookie)

	var a appAsk
	if raw == "" || !h.appUnseal("ask", raw, &a) || h.d.Now().Unix() > a.Until {
		return appAsk{}, "", false
	}

	return a, HashToken(raw), true
}

// back is where the browser goes with an answer for the app.
func (h *Handlers) back(a appAsk, answer url.Values) string {
	u, err := url.Parse(a.Redirect)
	if err != nil {
		return ""
	}

	q := u.Query()
	for k, v := range answer {
		q[k] = v
	}

	if a.State != "" {
		q.Set("state", a.State)
	}

	q.Set("iss", h.base())
	u.RawQuery = q.Encode()

	return u.String()
}

func (h *Handlers) refuseApp(ctx *gofr.Context, a appAsk, kind, text string) (any, error) {
	httpx.From(ctx).SetHeader("Cache-Control", "no-store")

	// Anybody can register an app, so an address is no more trusted for being
	// registered. Without a person's press the browser goes only to apps we
	// know and to this computer.
	if u, err := url.Parse(a.Redirect); err != nil || u.Scheme == "https" && !slices.Contains(knownApps, u.Hostname()) {
		return h.appPage(ctx, nil, "This app can't be connected", "Remove the connection in the app and add it again.", httpx.BadRequest("The app's request is not right: "+text+"."))
	}

	return redirect(h.back(a, url.Values{"error": {kind}, "error_description": {text}}))
}

// ourResource reports whether an app asked for a token for /mcp, or left it
// out. Some apps write it with a slash at the end, or name the site alone.
func (h *Handlers) ourResource(raw string) bool {
	raw = strings.TrimRight(raw, "/")

	return raw == "" || raw == h.base()+mcpPath || raw == h.base()
}

// AppAuthorize is GET /oauth/authorize: it checks the request, keeps it, and
// goes on to the page that asks the person.
func (h *Handlers) AppAuthorize(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	q := ex.Query

	// Until the app and its address are known to be right, nobody is sent
	// anywhere: the page says what is wrong.
	c, ok := h.client(q.Get("client_id"))
	if !ok {
		return h.appPage(ctx, nil, "This app is not registered here", "Remove the connection in the app and add it again.", httpx.BadRequest("The app sent a client ID we did not give."))
	}

	a := appAsk{Client: HashToken(q.Get("client_id")), Name: c.Name, Redirect: q.Get("redirect_uri"), State: q.Get("state"), Challenge: q.Get("code_challenge"), Scope: askedScope(q.Get("scope"))}

	if a.Redirect == "" && len(c.Redirects) == 1 {
		a.Redirect = c.Redirects[0]
	}

	if !c.takes(a.Redirect) {
		return h.appPage(ctx, nil, "This app can't be connected", "Remove the connection in the app and add it again.", httpx.BadRequest("The app asked to be answered at an address it did not register."))
	}

	switch {
	case q.Get("response_type") != "code":
		return h.refuseApp(ctx, a, "unsupported_response_type", "response_type must be code")
	case q.Get("code_challenge_method") != "S256" || !challengeOK(a.Challenge):
		return h.refuseApp(ctx, a, "invalid_request", "PKCE with S256 is required")
	case !h.ourResource(q.Get("resource")):
		return h.refuseApp(ctx, a, "invalid_target", "the resource is not "+h.base()+mcpPath)
	}

	a.Until = h.d.Now().Add(askTTL).Unix()

	raw, err := h.appSeal("ask", a)
	if err != nil {
		return nil, err
	}

	if len(raw) > askMax {
		return h.refuseApp(ctx, appAsk{Redirect: a.Redirect}, "invalid_request", "state is too long")
	}

	ex.SetCookie(&http.Cookie{
		Name: askCookie, Value: raw, Path: "/", HttpOnly: true, Secure: h.secure, SameSite: http.SameSiteLaxMode, MaxAge: int(askTTL / time.Second),
	})
	ex.SetHeader("Cache-Control", "no-store")

	return redirect(consentPath)
}

// challengeOK reports whether a code challenge is the SHA-256 it has to be.
func challengeOK(s string) bool {
	b, err := base64.RawURLEncoding.DecodeString(s)

	return err == nil && len(b) == sha256.Size
}

// appPage is a page of a connection with a sentence and no form.
func (h *Handlers) appPage(ctx *gofr.Context, s *Session, title, body string, failure error) (any, error) {
	return h.page(ctx, pageConnected, s, map[string]any{"Title": title, "Body": body}, failure)
}

var errAskGone = httpx.BadRequest("We no longer have what the app asked for.")

func (h *Handlers) askGone(ctx *gofr.Context, s *Session) (any, error) {
	return h.appPage(ctx, s, "Go back and press Connect once more",
		"You are signed in now, so it takes one press there. This happens when the sign-in link opens in another browser, or after half an hour.", errAskGone)
}

// AppConsentPage is GET /oauth/consent.
func (h *Handlers) AppConsentPage(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	a, id, ok := h.appAsked(ctx)
	if !ok {
		return h.askGone(ctx, s)
	}

	return h.consentPage(ctx, s, a, id, nil)
}

func (h *Handlers) consentPage(ctx *gofr.Context, s *Session, a appAsk, id string, failure error) (any, error) {
	host := a.Host()

	scope := AllScopes
	if a.Scope == AppScope {
		scope = AppScope
	}

	return h.page(ctx, pageConsent, s, map[string]any{
		"Scopes": scope, "Alerts": scope == AllScopes,
		"Title": "Connect " + a.Name, "App": a.Name, "Host": host, "Unknown": host != "" && !slices.Contains(knownApps, host), "Ask": id,
		"Email": s.Email, "Free": LimitsFor(Free).Services, "Team": s.TeamName, "ShowTeam": !s.Owner(),
	}, failure)
}

// AppConsent is POST /oauth/consent.
func (h *Handlers) AppConsent(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	ex := httpx.From(ctx)

	a, id, ok := h.appAsked(ctx)
	if !ok {
		return h.askGone(ctx, s)
	}

	// Two apps asked at once, in two tabs: what is allowed is what the page
	// showed, never what the cookie holds since.
	if !httpx.Equal(ex.Form.Get("ask"), id) {
		return h.consentPage(ctx, s, a, id, httpx.BadRequest("Another app asked in the meantime. Please look again."))
	}

	h.clearCookie(ctx, askCookie, "/")

	if ex.Form.Get("do") != "allow" {
		return h.leave(ctx, s, a, "Not connected", "Nothing was changed.", url.Values{"error": {"access_denied"}, "error_description": {"the person said no"}})
	}

	now, code := h.d.Now(), httpx.Token(32)

	host := a.Host()
	if host == "" {
		host = "this computer"
	}

	// Nothing is allowed that the page did not name. A page that was opened
	// before it named them showed the projects.
	scope := AppScope
	if a.Scope != AppScope && ex.Form.Get("scopes") == AllScopes {
		scope = AllScopes
	}

	_, err = h.d.Store.CreateAppGrant(ctx,
		store.AppGrant{UserID: s.UserID, TeamID: s.TeamID, Client: a.Client, Name: a.Name, Host: host, Scope: scope},
		store.AppToken{Hash: HashToken(code), Kind: store.AppCode, Redirect: HashToken(a.Redirect), Challenge: a.Challenge, ExpiresAt: now.Add(codeLife)},
		grantsKept, now)

	h.audit(ctx, s, ActAppConnect, targetApp, 0, a.Name, err)

	if err != nil {
		return h.appPage(ctx, s, "That did not work", "Go back to the app and press Connect again.", err)
	}

	h.track(s, "app_connected", map[string]any{"app": h.appKind(a)})

	return h.leave(ctx, s, a, "Connected", "You can close this tab once "+a.Name+" says so.", url.Values{"code": {code}})
}

// appKind is an app as our counts name it: a host we know, or a word. What a
// person's own tool calls itself is not counted.
func (h *Handlers) appKind(a appAsk) string {
	switch host := a.Host(); {
	case host == "":
		return "on a computer"
	case slices.Contains(knownApps, host):
		return host
	}

	return "other"
}

// leave takes the browser back to the app with an answer. It is a page that
// goes on by itself, and not a redirect of the form: a browser does not let a
// form of ours lead to another site, and an app on the person's own computer
// may take the answer without showing a page.
func (h *Handlers) leave(ctx *gofr.Context, s *Session, a appAsk, title, body string, answer url.Values) (any, error) {
	to := h.back(a, answer)

	ex := httpx.From(ctx)
	ex.SetHeader("Refresh", "0; url="+to)
	ex.SetHeader("Referrer-Policy", "no-referrer")

	return h.page(ctx, pageConnected, s, map[string]any{
		// goodRedirect let the address through, and with it its scheme.
		"Title": title, "Body": body, "To": template.URL(to), "App": a.Name, //nolint:gosec // see above
	}, nil)
}

// ---- tokens ----

// AppToken is POST /oauth/token.
func (h *Handlers) AppToken(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !h.apps.token.AllowFrom(ex.IP) {
		return appError(ctx, http.StatusTooManyRequests, "temporarily_unavailable", "too many requests; try again in a minute")
	}

	if !h.ourResource(ex.Form.Get("resource")) {
		return appError(ctx, http.StatusBadRequest, "invalid_target", "the resource is not "+h.base()+mcpPath)
	}

	switch ex.Form.Get("grant_type") {
	case "authorization_code":
		return h.tradeCode(ctx, ex.Form)
	case "refresh_token":
		return h.refresh(ctx, ex.Form)
	}

	return appError(ctx, http.StatusBadRequest, "unsupported_grant_type", "grant_type must be authorization_code or refresh_token")
}

func invalidGrant(ctx *gofr.Context, text string) (any, error) {
	return appError(ctx, http.StatusBadRequest, "invalid_grant", text)
}

func (h *Handlers) appFailed(ctx *gofr.Context, err error) (any, error) {
	h.d.Logger.Errorf("account: an app's token: %v", err)

	return appError(ctx, http.StatusInternalServerError, "server_error", "something went wrong on our side; try again")
}

func (h *Handlers) tradeCode(ctx *gofr.Context, form url.Values) (any, error) {
	now, hash := h.d.Now(), HashToken(form.Get("code"))

	c, ok, err := h.d.Store.AppTokenByHash(ctx, hash, now)
	if err != nil {
		return h.appFailed(ctx, err)
	}

	proof := sha256.Sum256([]byte(form.Get("code_verifier")))

	switch {
	case !ok || c.Token.Kind != store.AppCode:
		return invalidGrant(ctx, "the code is unknown or has expired")
	case !httpx.Equal(c.Grant.Client, HashToken(form.Get("client_id"))):
		return invalidGrant(ctx, "the code belongs to another client")
	case !httpx.Equal(c.Token.Redirect, HashToken(form.Get("redirect_uri"))):
		return invalidGrant(ctx, "redirect_uri is not the one the code was sent to")
	case !httpx.Equal(c.Token.Challenge, base64.RawURLEncoding.EncodeToString(proof[:])):
		return invalidGrant(ctx, "code_verifier does not match")
	}

	spent, err := h.d.Store.SpendAppToken(ctx, hash, now)
	if err != nil {
		return h.appFailed(ctx, err)
	}

	if !spent {
		// A code used twice was read by somebody else.
		return h.endGrant(ctx, c.Grant, "the code was already used")
	}

	return h.giveTokens(ctx, c.Grant, now)
}

func (h *Handlers) endGrant(ctx *gofr.Context, g store.AppGrant, text string) (any, error) {
	if _, err := h.d.Store.DeleteAppGrant(ctx, g.UserID, g.ID); err != nil {
		return h.appFailed(ctx, err)
	}

	return invalidGrant(ctx, text)
}

func (h *Handlers) refresh(ctx *gofr.Context, form url.Values) (any, error) {
	now, hash := h.d.Now(), HashToken(form.Get("refresh_token"))

	c, ok, err := h.d.Store.AppTokenByHash(ctx, hash, now)
	if err != nil {
		return h.appFailed(ctx, err)
	}

	switch {
	case !ok || c.Token.Kind != store.AppRefresh:
		return invalidGrant(ctx, "the refresh token is unknown or has expired")
	case !httpx.Equal(c.Grant.Client, HashToken(form.Get("client_id"))):
		return invalidGrant(ctx, "the refresh token belongs to another client")
	case !c.Token.SpentAt.IsZero() && now.Sub(c.Token.SpentAt) > refreshAgain:
		return h.endGrant(ctx, c.Grant, "the refresh token was already used")
	}

	if !h.apps.renew.Allow(strconv.FormatUint(c.Grant.ID, 10)) {
		return appError(ctx, http.StatusTooManyRequests, "temporarily_unavailable", "this connection has renewed its token too often today")
	}

	if _, err := h.d.Store.SpendAppToken(ctx, hash, now); err != nil {
		return h.appFailed(ctx, err)
	}

	return h.giveTokens(ctx, c.Grant, now)
}

func (h *Handlers) giveTokens(ctx *gofr.Context, g store.AppGrant, now time.Time) (any, error) {
	access, refresh := httpx.Token(32), httpx.Token(32)

	err := h.d.Store.AddAppTokens(ctx, []store.AppToken{
		{Hash: HashToken(access), GrantID: g.ID, Kind: store.AppAccess, ExpiresAt: now.Add(accessLife)},
		{Hash: HashToken(refresh), GrantID: g.ID, Kind: store.AppRefresh, ExpiresAt: now.Add(refreshLife)},
	}, now)
	if err != nil {
		return h.appFailed(ctx, err)
	}

	return jsonAnswer(ctx, http.StatusOK, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": int(accessLife / time.Second), "refresh_token": refresh, "scope": g.Scope,
	})
}

// AppRevoke is POST /oauth/revoke (RFC 7009): the app gives up its
// connection. It answers the same whether or not there was one.
func (h *Handlers) AppRevoke(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !h.apps.token.AllowFrom(ex.IP) {
		return appError(ctx, http.StatusTooManyRequests, "temporarily_unavailable", "too many requests; try again in a minute")
	}

	c, ok, err := h.d.Store.AppTokenByHash(ctx, HashToken(ex.Form.Get("token")), h.d.Now())
	if err != nil {
		return h.appFailed(ctx, err)
	}

	if ok && c.Token.Kind != store.AppCode {
		if _, err := h.d.Store.DeleteAppGrant(ctx, c.Grant.UserID, c.Grant.ID); err != nil {
			return h.appFailed(ctx, err)
		}
	}

	return jsonAnswer(ctx, http.StatusOK, struct{}{})
}

// ErrNoApp is a call with a token that opens nothing.
var ErrNoApp = errors.New("the connection has ended or its token has expired")

// AppSession is whoever an app's token acts for, in the team they allowed it
// in, with the plan as it is now. A person who left the team, or whose seat
// the plan no longer includes, has no connection any more.
func (h *Handlers) AppSession(ctx context.Context, token string) (*Session, error) {
	if !h.AppsOn() || token == "" {
		return nil, ErrNoApp
	}

	now := h.d.Now()

	c, ok, err := h.d.Store.AppTokenByHash(ctx, HashToken(token), now)
	if err != nil {
		return nil, err
	}

	if !ok || c.Token.Kind != store.AppAccess && c.Token.Kind != store.AppKey {
		return nil, ErrNoApp
	}

	teams, err := h.d.Store.Memberships(ctx, c.Grant.UserID)
	if err != nil {
		return nil, err
	}

	i := slices.IndexFunc(teams, func(m store.Membership) bool { return m.TeamID == c.Grant.TeamID })
	if i < 0 || !SeatActive(ParsePlan(teams[i].Plan), teams[i].Role, teams[i].Seat) {
		return nil, ErrNoApp
	}

	if now.Sub(c.Grant.UsedAt) > time.Minute {
		if err := h.d.Store.TouchAppGrant(ctx, c.Grant.ID, now); err != nil {
			h.d.Logger.Errorf("account: noting that an app was used: %v", err)
		}
	}

	h.keepKey(ctx, c.Token, now)

	s := &Session{
		UserID: c.Grant.UserID, TeamID: c.Grant.TeamID, Email: c.Email, Name: c.Name, TeamName: teams[i].Name,
		Plan: ParsePlan(teams[i].Plan), Role: teams[i].Role, Seat: teams[i].Seat, Scope: c.Grant.Scope, App: c.Grant.Name,
	}

	// Alone in its account, the agent is who did it, not what they went through.
	if s.Unclaimed = c.Unclaimed; s.Unclaimed {
		s.App = ""
		s.claim = h.claimURL(claimToken(token))
	}

	return s, nil
}

// May reports whether the person allowed the app behind this session a scope.
func (s *Session) May(scope string) bool {
	return s != nil && slices.Contains(strings.Fields(s.Scope), scope)
}

// SweepApps drops what has expired. Call it with Auth.Sweep.
func (h *Handlers) SweepApps(ctx context.Context) error { return h.d.Store.SweepApps(ctx, h.d.Now()) }

// ---- the person's connections ----

// appView is one connection on the My services page.
type appView struct {
	ID              uint64
	Name, Host      string
	Connected, Used string
}

func (h *Handlers) appViews(ctx context.Context, s *Session) ([]appView, error) {
	if !h.AppsOn() {
		return nil, nil
	}

	list, err := h.d.Store.AppGrants(ctx, s.UserID, h.d.Now())
	if err != nil {
		return nil, err
	}

	out := make([]appView, 0, len(list))

	for _, g := range list {
		if g.TeamID != s.TeamID {
			continue
		}

		v := appView{ID: g.ID, Name: g.Name, Host: g.Host, Connected: s.Day(g.CreatedAt), Used: "Not yet"}
		if !g.UsedAt.IsZero() {
			v.Used = ago(g.UsedAt, h.d.Now())
		}

		out = append(out, v)
	}

	return out, nil
}

// AppDisconnect is POST /app/services/apps/{id}/disconnect.
func (h *Handlers) AppDisconnect(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	id, err := pathID(ctx)
	if err == nil {
		var ok bool
		if ok, err = h.d.Store.DeleteAppGrant(ctx, s.UserID, id); err == nil && !ok {
			err = httpx.NotFound("That app is no longer connected.")
		}
	}

	h.audit(ctx, s, ActAppDisconnect, targetApp, id, "", err)

	return h.done(ctx, s, "app_disconnected", err)
}
