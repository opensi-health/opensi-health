package account

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

const (
	claudeBack = "https://claude.ai/api/mcp/auth_callback"
	verifier   = "a-verifier-long-enough-to-be-one-0123456789abcdef"
)

func challengeFor(v string) string {
	sum := sha256.Sum256([]byte(v))

	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// call runs a handler of an app and reads its JSON.
func (r *servicesRig) call(h gofr.Handler, ex *httpx.Exchange) (int, map[string]any) {
	r.t.Helper()

	out, err := r.req(h, ex, "")
	if err != nil {
		r.t.Fatal(err)
	}

	var v map[string]any
	if err := json.Unmarshal(out.(response.File).Content, &v); err != nil {
		r.t.Fatalf("%v: %s", err, out.(response.File).Content)
	}

	return ex.Status(), v
}

func (r *servicesRig) register(name string, back ...string) (int, map[string]any) {
	body, _ := json.Marshal(map[string]any{"client_name": name, "redirect_uris": back, "token_endpoint_auth_method": "none"})
	ex := exchange("", nil)
	ex.Body = body

	return r.call(r.h.AppRegister, ex)
}

func askOf(client, back string, more ...string) url.Values {
	q := url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {back}, "state": {"st&1"}, "scope": {AllScopes},
		"code_challenge": {challengeFor(verifier)}, "code_challenge_method": {"S256"}, "resource": {"https://health.example/mcp"}}
	for i := 0; i+1 < len(more); i += 2 {
		q.Set(more[i], more[i+1])
	}

	return q
}

// authorize opens the app's address and returns where it leads and the
// cookie that waits for the sign-in.
func (r *servicesRig) authorize(q url.Values) (string, *http.Cookie, error) {
	r.t.Helper()

	ex := exchange("", nil)
	ex.Query = q

	out, err := r.req(r.h.AppAuthorize, ex, "")
	if to, ok := out.(response.Redirect); ok {
		return to.URL, cookieNamed(ex, askCookie), err
	}

	return html(r.t, out), cookieNamed(ex, askCookie), err
}

func withAsk(ex *httpx.Exchange, ask *http.Cookie) *httpx.Exchange {
	if ask != nil {
		ex.Header.Set("Cookie", ex.Header.Get("Cookie")+"; "+ask.Name+"="+ask.Value)
	}

	return ex
}

// allow presses a button of the consent page and returns where the browser
// goes next.
func (r *servicesRig) allow(cookie string, ask *http.Cookie, do string) (*url.URL, string) {
	r.t.Helper()

	ex := withAsk(exchange(cookie, url.Values{"csrf": {r.look(cookie).CSRF}, "ask": {HashToken(ask.Value)}, "do": {do}, "scopes": {AllScopes}}), ask)

	out, err := r.req(r.h.AppConsent, ex, "")
	if err != nil {
		r.t.Fatal(err)
	}

	raw, ok := strings.CutPrefix(ex.ResponseHeader("Refresh"), "0; url=")
	if !ok {
		r.t.Fatal("the page after the button goes nowhere")
	}

	u, err := url.Parse(raw)
	if err != nil {
		r.t.Fatal(err)
	}

	return u, html(r.t, out)
}

func (r *servicesRig) token(form url.Values) (int, map[string]any) {
	return r.call(r.h.AppToken, exchange("", form))
}

func tradeForm(client, code string) url.Values {
	return url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client}, "redirect_uri": {claudeBack}, "code_verifier": {verifier}}
}

func refreshForm(client, token string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}, "client_id": {client}}
}

// connected takes a person through the whole of it.
func (r *servicesRig) connected(cookie string) (client, access, refresh string) {
	r.t.Helper()

	_, reg := r.register("Claude", claudeBack)
	client = reg["client_id"].(string)
	_, ask, _ := r.authorize(askOf(client, claudeBack))
	to, _ := r.allow(cookie, ask, "allow")

	code, got := r.token(tradeForm(client, to.Query().Get("code")))
	if code != http.StatusOK {
		r.t.Fatalf("trading the code: %d %v", code, got)
	}

	return client, got["access_token"].(string), got["refresh_token"].(string)
}

// Claude reads who gives the tokens, registers, sends the person to sign in
// and allow it, and gets tokens that act for that person.
func TestConnectClaude(t *testing.T) {
	r := newServicesRig(t)

	_, meta := r.call(r.h.ResourceMeta, exchange("", nil))
	if meta["resource"] != "https://health.example/mcp" || meta["authorization_servers"].([]any)[0] != "https://health.example" {
		t.Errorf("the resource: %v", meta)
	}

	_, server := r.call(r.h.ServerMeta, exchange("", nil))
	for k, want := range map[string]string{
		"issuer": "https://health.example", "authorization_endpoint": "https://health.example/oauth/authorize",
		"token_endpoint": "https://health.example/oauth/token", "registration_endpoint": "https://health.example/oauth/register",
	} {
		if server[k] != want {
			t.Errorf("%s is %v, want %s", k, server[k], want)
		}
	}

	status, reg := r.register("Claude", claudeBack)
	if status != http.StatusCreated || reg["token_endpoint_auth_method"] != "none" || reg["client_secret"] != nil {
		t.Fatalf("register: %d %v", status, reg)
	}

	client := reg["client_id"].(string)

	to, ask, err := r.authorize(askOf(client, claudeBack))
	if err != nil || to != consentPath || ask == nil || !ask.HttpOnly || !ask.Secure {
		t.Fatalf("authorize: %q %v %v", to, ask, err)
	}

	// Signed out, the consent page leads to the sign-in and comes back.
	ex := withAsk(exchange("", nil), ask)
	ex.Path, ex.Method = consentPath, http.MethodGet

	out, _ := r.req(r.h.AppConsentPage, ex, "")
	if got := location(t, out); got != "/signin?next=%2Foauth%2Fconsent" {
		t.Fatalf("signed out: %s", got)
	}

	ex = withAsk(exchange("", nil), ask)
	ex.Query.Set("next", consentPath)
	out, _ = r.req(r.h.SigninPage, ex, "")
	r.must("the sign-in page", html(t, out), "Connect Claude", "where we tell you when a project of yours stops answering")

	cookie, s := r.teamOn("ada@example.com", "free")

	out, err = r.req(r.h.AppConsentPage, withAsk(exchange(cookie, nil), ask), "")
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	r.must("the consent page", page, "Connect Claude", "ada@example.com", "You go back to claude.ai next", ">Allow<", ">Cancel<", "It can’t remove anything")

	if strings.Contains(page, "We do not know") {
		t.Error("claude.ai is said to be unknown")
	}

	back, after := r.allow(cookie, ask, "allow")
	r.must("the page after", after, "Connected", "Back to Claude")

	if back.Host != "claude.ai" || back.Path != "/api/mcp/auth_callback" || back.Query().Get("state") != "st&1" || back.Query().Get("iss") != "https://health.example" {
		t.Errorf("back to %s", back)
	}

	status, got := r.token(tradeForm(client, back.Query().Get("code")))
	if status != http.StatusOK || got["token_type"] != "Bearer" || got["expires_in"].(float64) != 3600 {
		t.Fatalf("token: %d %v", status, got)
	}

	who, err := r.h.AppSession(context.Background(), got["access_token"].(string))
	if err != nil || who.UserID != s.UserID || who.TeamID != s.TeamID || who.Email != "ada@example.com" || who.Plan != Free {
		t.Fatalf("the token acts for %+v, %v", who, err)
	}

	// Nothing the app was given is stored as it is.
	for hash := range r.auditRig.repo.app.tokens {
		for _, secret := range []string{back.Query().Get("code"), got["access_token"].(string), got["refresh_token"].(string)} {
			if strings.Contains(hash, secret) {
				t.Error("a token is stored in the clear")
			}
		}
	}

	// The person sees it, and ends it.
	r.must("My services", r.pages(cookie, "/app/services"), "Claude", "claude.ai", "Disconnect")

	var id uint64
	for id = range r.auditRig.repo.app.grants {
	}

	other, _ := r.teamOn("eve@example.com", "free")
	if _, err := r.post(r.h.AppDisconnect, other, "/app/services/apps/1/disconnect", nil, idText(id)); statusOf(err) != http.StatusNotFound {
		t.Errorf("another person ended it: %v", err)
	}

	if out, err := r.post(r.h.AppDisconnect, cookie, "/app/services/apps/1/disconnect", nil, idText(id)); err != nil || location(t, out) != "/app/services?msg=app_disconnected" {
		t.Errorf("disconnect: %v %v", out, err)
	}

	if _, err := r.h.AppSession(context.Background(), got["access_token"].(string)); err == nil {
		t.Error("the token works after Disconnect")
	}

	seen := map[string]int{}
	for _, row := range r.audit.all() {
		seen[row.Action+" "+row.Outcome]++
	}

	if seen["app.connect ok"] != 1 || seen["app.disconnect ok"] != 1 || seen["app.disconnect refused"] != 1 {
		t.Errorf("the audit log holds %v", seen)
	}
}

// An app is sent nowhere until its ID and its address are right.
func TestAuthorizeSendsNobodyToAStranger(t *testing.T) {
	r := newServicesRig(t)
	_, reg := r.register("Claude", claudeBack)
	client := reg["client_id"].(string)

	for name, q := range map[string]url.Values{
		"no client":          askOf("", claudeBack),
		"a made-up client":   askOf("eyJuIjoiQ2xhdWRlIn0.00", claudeBack),
		"another address":    askOf(client, "https://evil.example/cb"),
		"the same, longer":   askOf(client, claudeBack+"/more"),
		"the same, a query":  askOf(client, claudeBack+"?x=1"),
		"the host's cousin":  askOf(client, "https://claude.ai.evil.example/api/mcp/auth_callback"),
		"a script":           askOf(client, "javascript:alert(1)"),
		"this computer":      askOf(client, "http://localhost:3000/callback"),
		"a user in the host": askOf(client, "https://claude.ai@evil.example/api/mcp/auth_callback"),
	} {
		to, ask, err := r.authorize(q)
		if statusOf(err) != http.StatusBadRequest || ask != nil || strings.HasPrefix(to, "http") {
			t.Errorf("%s: %v, %.60q, %v", name, err, to, ask)
		}
	}

	// What is wrong with the rest of the request is told to the app.
	for name, c := range map[string]struct{ key, value, want string }{
		"no code":         {"response_type", "token", "unsupported_response_type"},
		"no PKCE":         {"code_challenge", "", "invalid_request"},
		"plain PKCE":      {"code_challenge_method", "plain", "invalid_request"},
		"short challenge": {"code_challenge", "abc", "invalid_request"},
		"another server":  {"resource", "https://other.example/mcp", "invalid_target"},
		"a huge state":    {"state", strings.Repeat("s", 4000), "invalid_request"},
	} {
		to, ask, err := r.authorize(askOf(client, claudeBack, c.key, c.value))

		u, perr := url.Parse(to)
		if err != nil || perr != nil || ask != nil || u.Host != "claude.ai" || u.Query().Get("error") != c.want {
			t.Errorf("%s: %q %v", name, to, err)
		}
	}
}

func TestRedirectsTaken(t *testing.T) {
	r := newServicesRig(t)

	for _, bad := range []string{
		"", "http://example.com/cb", "https://10.0.0.1/cb", "https://localhost/cb", "javascript:alert(1)", "data:text/html,x", "file:///etc/passwd",
		"https://a.example/cb#frag", "https://u:p@a.example/cb", "myapp://cb", "https://a.example/\ncb", "https://" + strings.Repeat("a", 300) + ".example/", "//a.example/cb",
	} {
		if status, got := r.register("X", bad); status != http.StatusBadRequest || got["error"] != "invalid_redirect_uri" {
			t.Errorf("%q was taken: %d %v", bad, status, got)
		}
	}

	r = newServicesRig(t)

	for _, good := range []string{claudeBack, "http://localhost:3118/callback", "http://127.0.0.1/callback", "http://[::1]:9/cb", "cursor://anysphere.cursor-mcp/oauth/callback"} {
		if status, got := r.register("X", good); status != http.StatusCreated {
			t.Errorf("%q was refused: %d %v", good, status, got)
		}
	}

	// A tool on this computer picks its port when it starts.
	_, reg := r.register("Claude Code (opensi)", "http://localhost:3118/callback")
	if to, ask, err := r.authorize(askOf(reg["client_id"].(string), "http://localhost:51999/callback")); err != nil || to != consentPath || ask == nil {
		t.Errorf("another port: %q %v", to, err)
	}

	for _, bad := range []string{"http://localhost:51999/other", "http://127.0.0.1:3118/callback", "https://localhost:3118/callback"} {
		if _, _, err := r.authorize(askOf(reg["client_id"].(string), bad)); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
}

// What an app calls itself is shown as text, short, and never as proof.
func TestAStrangeAppIsNamedAsOne(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")

	_, reg := r.register("Claude\u202e <b>"+strings.Repeat("x", 90), "https://tools.example/cb")
	_, ask, _ := r.authorize(askOf(reg["client_id"].(string), "https://tools.example/cb"))

	out, err := r.req(r.h.AppConsentPage, withAsk(exchange(cookie, nil), ask), "")
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	r.must("the page", page, "We do not know tools.example", "Allow this only if you started it yourself")

	if strings.Contains(page, "\u202e") || strings.Contains(page, "<b>x") || strings.Contains(page, strings.Repeat("x", 61)) {
		t.Error("the name is shown as it came")
	}
}

func TestConsentNeedsTheFormOfThePage(t *testing.T) {
	r := newServicesRig(t)
	cookie, s := r.teamOn("ada@example.com", "free")
	_, reg := r.register("Claude", claudeBack)
	_, ask, _ := r.authorize(askOf(reg["client_id"].(string), claudeBack))
	_, second, _ := r.authorize(askOf(reg["client_id"].(string), claudeBack, "state", "two"))

	form := func(csrf, id string) url.Values { return url.Values{"csrf": {csrf}, "ask": {id}, "do": {"allow"}} }

	for name, c := range map[string]struct {
		form url.Values
		ask  *http.Cookie
		want int
	}{
		"no CSRF token":        {form("", HashToken(ask.Value)), ask, http.StatusForbidden},
		"another app's page":   {form(s.CSRF, HashToken(ask.Value)), second, http.StatusBadRequest},
		"no request":           {form(s.CSRF, HashToken(ask.Value)), nil, http.StatusBadRequest},
		"a cookie of its own":  {form(s.CSRF, HashToken("x.y")), &http.Cookie{Name: askCookie, Value: "x.y"}, http.StatusBadRequest},
		"a client ID as a one": {form(s.CSRF, HashToken(reg["client_id"].(string))), &http.Cookie{Name: askCookie, Value: reg["client_id"].(string)}, http.StatusBadRequest},
	} {
		ex := withAsk(exchange(cookie, c.form), c.ask)
		if _, err := r.req(r.h.AppConsent, ex, ""); statusOf(err) != c.want || ex.ResponseHeader("Refresh") != "" {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Half an hour later the request is gone, and the page says what to do.
	r.clk.add(askTTL + time.Second)

	out, err := r.req(r.h.AppConsentPage, withAsk(exchange(cookie, nil), ask), "")
	if statusOf(err) != http.StatusBadRequest {
		t.Errorf("an old request: %v", err)
	}

	r.must("the page", html(t, out), "Go back and press Connect once more")

	if n := len(r.auditRig.repo.app.grants); n != 0 {
		t.Errorf("%d connections were made", n)
	}

	// "Cancel" goes back with a no.
	_, ask, _ = r.authorize(askOf(reg["client_id"].(string), claudeBack))
	if to, _ := r.allow(cookie, ask, "no"); to.Query().Get("error") != "access_denied" || to.Query().Get("code") != "" {
		t.Errorf("Cancel went to %s", to)
	}
}

func TestACodeIsTradedOnceByItsOwnApp(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")
	_, reg := r.register("Claude", claudeBack)
	_, other := r.register("Other", claudeBack)
	client := reg["client_id"].(string)

	fresh := func() string {
		_, ask, _ := r.authorize(askOf(client, claudeBack))
		to, _ := r.allow(cookie, ask, "allow")

		return to.Query().Get("code")
	}

	code := fresh()

	for name, change := range map[string]url.Values{
		"another app":      {"client_id": {other["client_id"].(string)}},
		"another verifier": {"code_verifier": {"something-else-something-else-something-else"}},
		"no verifier":      {"code_verifier": {""}},
		"another address":  {"redirect_uri": {"https://claude.ai/other"}},
		"no such code":     {"code": {"nope"}},
	} {
		form := tradeForm(client, code)
		for k, v := range change {
			form[k] = v
		}

		if status, got := r.token(form); status != http.StatusBadRequest || got["error"] != "invalid_grant" {
			t.Errorf("%s: %d %v", name, status, got)
		}
	}

	status, got := r.token(tradeForm(client, code))
	if status != http.StatusOK {
		t.Fatalf("the code: %d %v", status, got)
	}

	// Used again, it ends what it gave.
	if status, _ := r.token(tradeForm(client, code)); status != http.StatusBadRequest {
		t.Errorf("a used code: %d", status)
	}

	if _, err := r.h.AppSession(context.Background(), got["access_token"].(string)); err == nil {
		t.Error("the tokens of a code used twice still work")
	}

	code = fresh()

	r.clk.add(codeLife + time.Second)

	if status, _ := r.token(tradeForm(client, code)); status != http.StatusBadRequest {
		t.Errorf("an old code: %d", status)
	}
}

func TestARefreshTokenIsReplacedEachTime(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")
	client, access, refresh := r.connected(cookie)
	works := func(token string) bool { _, err := r.h.AppSession(context.Background(), token); return err == nil }

	r.clk.add(accessLife + time.Second)

	if works(access) {
		t.Fatal("the access token works after an hour")
	}

	status, got := r.token(refreshForm(client, refresh))
	if status != http.StatusOK || !works(got["access_token"].(string)) || got["refresh_token"] == refresh {
		t.Fatalf("refresh: %d %v", status, got)
	}

	// The answer was lost: the app asks again at once, and gets one.
	r.clk.add(20 * time.Second)

	if status, again := r.token(refreshForm(client, refresh)); status != http.StatusOK || !works(again["access_token"].(string)) || !works(got["access_token"].(string)) {
		t.Errorf("asked again within a minute: %d", status)
	}

	// Another app has no use of it, and neither token stands for the other.
	_, other := r.register("Other", claudeBack)
	if status, _ := r.token(refreshForm(other["client_id"].(string), got["refresh_token"].(string))); status != http.StatusBadRequest {
		t.Errorf("another app's refresh: %d", status)
	}

	if status, _ := r.token(refreshForm(client, got["access_token"].(string))); status != http.StatusBadRequest || works(got["refresh_token"].(string)) {
		t.Errorf("an access token refreshed, or a refresh token opened something: %d", status)
	}

	// Long after, the old one in use means somebody else has it.
	r.clk.add(refreshAgain)

	if status, _ := r.token(refreshForm(client, refresh)); status != http.StatusBadRequest || works(got["access_token"].(string)) {
		t.Errorf("a refresh token used again later: %d", status)
	}
}

// An app that asks for a new token again and again fills no table.
func TestAConnectionRenewsSoOftenADay(t *testing.T) {
	r := newServicesRig(t)
	cookie, _ := r.teamOn("ada@example.com", "free")
	client, _, refresh := r.connected(cookie)

	for i := range renewsADay {
		r.clk.add(2 * time.Second)

		status, got := r.token(refreshForm(client, refresh))
		if status != http.StatusOK {
			t.Fatalf("renewal %d: %d %v", i+1, status, got)
		}

		refresh = got["refresh_token"].(string)
	}

	if status, _ := r.token(refreshForm(client, refresh)); status != http.StatusTooManyRequests {
		t.Errorf("one more: %d", status)
	}

	// The token is not spent by the refusal.
	r.clk.add(24 * time.Hour)

	if status, _ := r.token(refreshForm(client, refresh)); status != http.StatusOK {
		t.Errorf("the next day: %d", status)
	}
}

// A token is worth what the person may do now, not what they could when they
// allowed it.
func TestATokenFollowsThePerson(t *testing.T) {
	r := newServicesRig(t)
	cookie, s := r.teamOn("ada@example.com", "free")
	client, access, _ := r.connected(cookie)

	r.auditRig.repo.teams[s.TeamID] = teamRow(s.TeamID, "pro")

	if who, err := r.h.AppSession(context.Background(), access); err != nil || who.Plan != Pro {
		t.Errorf("after an upgrade: %+v, %v", who, err)
	}

	members := r.auditRig.repo.members
	r.auditRig.repo.members = nil

	if _, err := r.h.AppSession(context.Background(), access); err == nil {
		t.Error("a person who left the team still has the connection")
	}

	r.auditRig.repo.members = members

	for _, token := range []string{"", "x", access + "x"} {
		if _, err := r.h.AppSession(context.Background(), token); err == nil {
			t.Errorf("%q opened a session", token)
		}
	}

	// The app gives it up.
	if status, _ := r.call(r.h.AppRevoke, exchange("", url.Values{"token": {access}, "client_id": {client}})); status != http.StatusOK {
		t.Errorf("revoke: %d", status)
	}

	if _, err := r.h.AppSession(context.Background(), access); err == nil {
		t.Error("the token works after it was given up")
	}
}

func TestAppLimitsKnowClaudesServers(t *testing.T) {
	l := httpx.NewLimiter(2, time.Hour)
	count := func(ip string) (n int) {
		for range 100 {
			if l.AllowFrom(ip) {
				n++
			}
		}

		return n
	}

	if n := count("203.0.113.9"); n != 2 {
		t.Errorf("a visitor had %d", n)
	}

	if n := count("160.79.106.35"); n != 2*httpx.SharedShare {
		t.Errorf("the shared range had %d", n)
	}

	if l.AllowFrom("160.79.104.1") {
		t.Error("another address of the range has a share of its own")
	}
}

// While My services is off nothing here is on.
func TestNoAppsWithoutServices(t *testing.T) {
	r := newServicesRig(t)
	r.h.d.My = nil

	if r.h.AppsOn() {
		t.Error("apps can be connected with nothing for them to do")
	}

	r = newServicesRig(t)
	r.h.d.SessionSecret = ""

	if r.h.AppsOn() {
		t.Error("apps can be connected with no secret to sign with")
	}

	var _ store.AppGrant
}

// The code of the sign-in email works in the browser that asked, once, and a
// few wrong ones end it.
func TestSignInWithTheCode(t *testing.T) {
	r := newServicesRig(t)

	ask := func() (half, code string) {
		ex := exchange("", url.Values{"email": {"ada@example.com"}, "next": {consentPath}})

		out, err := r.req(r.h.SigninPost, ex, "")
		if err != nil {
			t.Fatal(err)
		}

		r.must("the page", html(t, out), "Code from the email", `value="/oauth/consent"`)

		_, rest, _ := strings.Cut(r.mail.last().Text, "asked for it: ")
		code, _, _ = strings.Cut(rest, "\n")

		return cookieNamed(ex, halfCookie).Value, code
	}

	type answer struct {
		to  string
		err error
	}

	try := func(half, code string) answer {
		ex := exchange("", url.Values{"code": {code}, "email": {"ada@example.com"}, "next": {consentPath}})
		ex.Header.Set("Cookie", halfCookie+"="+half)

		out, err := r.req(r.h.SigninCode, ex, "")
		if to, ok := out.(response.Redirect); ok {
			if cookieNamed(ex, SessionCookie) == nil {
				t.Error("no session was opened")
			}

			return answer{to.URL, err}
		}

		return answer{"", err}
	}

	half, code := ask()

	if a := try("another", code); a.err == nil {
		t.Error("the code worked in another browser")
	}

	if a := try(half, strings.ToLower(strings.ReplaceAll(code, "-", " "))); a.err != nil || a.to != consentPath {
		t.Errorf("the code, typed by hand: %+v", a)
	}

	if a := try(half, code); a.err == nil {
		t.Error("the code worked twice")
	}

	half, code = ask()

	for range signinTries {
		if a := try(half, "AAAAAA"); statusOf(a.err) != http.StatusBadRequest {
			t.Errorf("a wrong code: %+v", a)
		}
	}

	if a := try(half, code); statusOf(a.err) != http.StatusTooManyRequests {
		t.Errorf("the right code after five wrong ones: %+v", a)
	}

	half, code = ask()

	r.clk.add(MagicLinkTTL + time.Second)

	if a := try(half, code); a.err == nil {
		t.Error("the code worked after it expired")
	}
}
