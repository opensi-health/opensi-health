//go:build integration

package itest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/all"
	"github.com/opensi-health/opensi-health/internal/store"
)

// An app connects as Claude does: it is refused, reads where to sign in,
// registers, sends the person to allow it, and trades the code for tokens.
// Everything here goes over HTTP to the binary, and nothing leaves this
// machine: the address the browser is sent back to is read and not opened.

// catalogID is the number of a service in the catalog of the binary.
func catalogID(t *testing.T, slug string) uint32 {
	t.Helper()

	b, err := (&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()}).Load()
	if err != nil {
		t.Fatal(err)
	}

	s := b.Catalog.Service(slug)
	if s == nil {
		t.Fatalf("the catalog has no %s", slug)
	}

	return s.ID
}

// browser is a person's browser: it keeps cookies and follows nothing by
// itself.
type browser struct {
	p *proc
	c *http.Client
}

type answer struct {
	code   int
	header http.Header
	body   string
}

func (p *proc) browser() *browser {
	p.t.Helper()

	jar, err := cookiejar.New(nil)
	if err != nil {
		p.t.Fatal(err)
	}

	return &browser{p: p, c: &http.Client{Jar: jar, Timeout: 30 * time.Second, CheckRedirect: client.CheckRedirect}}
}

func (b *browser) do(method, address string, form url.Values) answer {
	b.p.t.Helper()

	if strings.HasPrefix(address, "/") {
		address = b.p.base + address
	}

	if !strings.HasPrefix(address, b.p.base+"/") {
		b.p.t.Fatalf("%s is not on this server", address)
	}

	req, err := http.NewRequest(method, address, strings.NewReader(form.Encode()))
	if err != nil {
		b.p.t.Fatal(err)
	}

	req.Header.Set("User-Agent", safari)

	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", b.p.base)
	}

	resp, err := b.c.Do(req)
	if err != nil {
		b.p.t.Fatalf("%s: %v", method, err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)

	return answer{resp.StatusCode, resp.Header, string(body)}
}

func (b *browser) get(address string) answer { return b.do(http.MethodGet, address, nil) }

func (b *browser) post(address string, form url.Values) answer {
	return b.do(http.MethodPost, address, form)
}

// goes checks that an answer sends the browser on, and returns where to.
func (a answer) goes(t *testing.T, to string) string {
	t.Helper()

	at := a.header.Get("Location")
	if a.code < 300 || a.code > 399 || !strings.HasPrefix(at, to) {
		t.Fatalf("answered %d to %q, want a redirect to %s", a.code, at, to)
	}

	return at
}

var hidden = regexp.MustCompile(`<input type="hidden" name="([a-z]+)" value="([^"]*)"`)

// field is a hidden field of a page's first form that has it.
func (a answer) field(t *testing.T, name string) string {
	t.Helper()

	for _, m := range hidden.FindAllStringSubmatch(a.body, -1) {
		if m[1] == name {
			return html.UnescapeString(m[2])
		}
	}

	t.Fatalf("the page has no field %s:\n%s", name, tail(a.body, 40))

	return ""
}

var mailedCode = regexp.MustCompile(`to=(\S+) .*type this code on the page where you asked for it: ([A-Z2-9]{3}-[A-Z2-9]{3})`)

// mailed is the code of the newest sign-in email to an address.
func (p *proc) mailed(email string) string {
	p.t.Helper()

	var code string

	eventually(p.t, 5*time.Second, "the sign-in email to "+email, func() bool {
		for _, m := range mailedCode.FindAllStringSubmatch(p.log(), -1) {
			if m[1] == email {
				code = m[2]
			}
		}

		return code != ""
	})

	return code
}

// signIn types an address and the code of the email, and goes on to next.
func (b *browser) signIn(email, next string) {
	t := b.p.t
	t.Helper()

	sent := b.post("/signin", url.Values{"email": {email}, "next": {next}})
	if sent.code != http.StatusOK || !strings.Contains(sent.body, `name="code"`) {
		t.Fatalf("/signin answers %d", sent.code)
	}

	code := b.p.mailed(email)

	// The code is worth nothing in another browser, nor is another code here.
	if a := b.p.browser().post("/signin/code", url.Values{"email": {email}, "code": {code}}); a.code != http.StatusBadRequest {
		t.Fatalf("the code in another browser answers %d", a.code)
	}

	if a := b.post("/signin/code", url.Values{"email": {email}, "code": {"222-222"}}); a.code != http.StatusBadRequest || len(a.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("a wrong code answers %d", a.code)
	}

	// Typed as people type it.
	typed := strings.ToLower(strings.ReplaceAll(code, "-", " "))

	b.post("/signin/code", url.Values{"email": {email}, "code": {typed}, "next": {sent.field(t, "next")}}).goes(t, next)
}

// oneApp is an app with what it registered and what it was told.
type oneApp struct {
	p                        *proc
	name, id, redirect       string
	resource                 string
	authorize, token, revoke string
}

// discover does what an app does that knows nothing but the address of the
// MCP server.
func (p *proc) discover(name, redirect string) *oneApp {
	t := p.t
	t.Helper()

	code, header, body := p.tool("", "watch", map[string]any{"address": "myapp.com"})
	if code != http.StatusUnauthorized {
		t.Fatalf("watch without a token answers %d: %s", code, body)
	}

	m := regexp.MustCompile(`^Bearer .*resource_metadata="([^"]+)"`).FindStringSubmatch(header.Get("WWW-Authenticate"))
	if m == nil {
		t.Fatalf("WWW-Authenticate is %q", header.Get("WWW-Authenticate"))
	}

	read := func(address string, into any) {
		t.Helper()

		a := p.browser().get(address)
		if a.code != http.StatusOK || !strings.HasPrefix(a.header.Get("Content-Type"), "application/json") {
			t.Fatalf("%s answers %d as %s", address, a.code, a.header.Get("Content-Type"))
		}

		if err := json.Unmarshal([]byte(a.body), into); err != nil {
			t.Fatalf("%s: %v", address, err)
		}
	}

	var resource struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
	}

	read(m[1], &resource)

	if resource.Resource != p.base+"/mcp" || len(resource.Servers) != 1 {
		t.Fatalf("the resource is %+v", resource)
	}

	var server struct {
		Issuer    string   `json:"issuer"`
		Authorize string   `json:"authorization_endpoint"`
		Token     string   `json:"token_endpoint"`
		Register  string   `json:"registration_endpoint"`
		Revoke    string   `json:"revocation_endpoint"`
		PKCE      []string `json:"code_challenge_methods_supported"`
	}

	read(resource.Servers[0]+"/.well-known/oauth-authorization-server", &server)

	if server.Issuer != resource.Servers[0] || !slices.Equal(server.PKCE, []string{"S256"}) {
		t.Fatalf("the server is %+v", server)
	}

	raw, _ := json.Marshal(map[string]any{"client_name": name, "redirect_uris": []string{redirect}, "token_endpoint_auth_method": "none"})

	code, out := p.post(strings.TrimPrefix(server.Register, p.base), map[string]string{"Content-Type": "application/json"}, raw)

	var c struct {
		ID string `json:"client_id"`
	}

	if err := json.Unmarshal(out, &c); err != nil || code != http.StatusCreated || c.ID == "" {
		t.Fatalf("registering answers %d: %s", code, out)
	}

	return &oneApp{p: p, name: name, id: c.ID, redirect: redirect, resource: resource.Resource, authorize: server.Authorize, token: server.Token, revoke: server.Revoke}
}

const appState = "qzstate"

// ask sends the browser to the page that asks the person. verifier is the
// app's half of the proof.
func (a *oneApp) ask(b *browser, verifier string) {
	a.p.t.Helper()

	sum := sha256.Sum256([]byte(verifier))

	b.get(a.authorize+"?"+url.Values{
		"response_type": {"code"}, "client_id": {a.id}, "redirect_uri": {a.redirect}, "state": {appState}, "scope": {"projects"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "resource": {a.resource},
	}.Encode()).goes(a.p.t, "/oauth/consent")
}

// press answers that page, and returns what the app is told.
func (a *oneApp) press(b *browser, what string) url.Values {
	t := a.p.t
	t.Helper()

	page := b.get("/oauth/consent")
	if page.code != http.StatusOK || !strings.Contains(page.body, "Connect "+a.name) {
		t.Fatalf("/oauth/consent answers %d", page.code)
	}

	done := b.post("/oauth/consent", url.Values{"csrf": {page.field(t, "csrf")}, "ask": {page.field(t, "ask")}, "scopes": {page.field(t, "scopes")}, "do": {what}})

	to, ok := strings.CutPrefix(done.header.Get("Refresh"), "0; url=")
	if done.code != http.StatusOK || !ok || !strings.HasPrefix(to, a.redirect+"?") {
		t.Fatalf("pressing %s answers %d and goes to %q", what, done.code, to)
	}

	u, err := url.Parse(to)
	if err != nil {
		t.Fatal(err)
	}

	q := u.Query()
	if q.Get("state") != appState || q.Get("iss") != a.p.base {
		t.Fatalf("the app is told %v", q)
	}

	return q
}

type tokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Type    string `json:"token_type"`
	Seconds int    `json:"expires_in"`
	Error   string `json:"error"`
}

func (a *oneApp) grant(form url.Values) (int, tokens) {
	t := a.p.t
	t.Helper()

	form.Set("client_id", a.id)

	// An app has no browser: no cookie and no origin.
	code, out := a.p.post(strings.TrimPrefix(a.token, a.p.base), map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, []byte(form.Encode()))

	var got tokens
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("/oauth/token answers %d: %s", code, out)
	}

	return code, got
}

func (a *oneApp) trade(code, verifier string) (int, tokens) {
	a.p.t.Helper()

	return a.grant(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}, "redirect_uri": {a.redirect}, "resource": {a.resource}})
}

func (a *oneApp) again(refresh string) (int, tokens) {
	a.p.t.Helper()

	return a.grant(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
}

// connect is the whole of it, for a person who is signed in.
func (a *oneApp) connect(b *browser) tokens {
	t := a.p.t
	t.Helper()

	verifier := secret()
	a.ask(b, verifier)

	return a.mustTrade(a.press(b, "allow").Get("code"), verifier)
}

func (a *oneApp) mustTrade(code, verifier string) tokens {
	t := a.p.t
	t.Helper()

	status, got := a.trade(code, verifier)
	if status != http.StatusOK || got.Access == "" || got.Refresh == "" || got.Access == got.Refresh || got.Type != "Bearer" || got.Seconds != 3600 {
		t.Fatalf("trading the code answers %d: %s", status, got.Error)
	}

	return got
}

// told is the result of a tool.
type told struct {
	Failed bool
	Text   string
	Data   map[string]any
}

// call calls a tool that has to answer 200.
func (p *proc) call(token, name string, args map[string]any) told {
	p.t.Helper()

	code, _, body := p.tool(token, name, args)

	var out struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			Data map[string]any `json:"structuredContent"`
		} `json:"result"`
	}

	if err := json.Unmarshal([]byte(body), &out); err != nil || code != http.StatusOK || len(out.Result.Content) == 0 {
		p.t.Fatalf("%s answers %d: %s", name, code, body)
	}

	return told{out.Result.IsError, out.Result.Content[0].Text, out.Result.Data}
}

// refused checks that a token opens none of the person's tools, and says so
// in the way that makes an app offer to sign in.
func (p *proc) refused(what, token string) {
	p.t.Helper()

	code, header, body := p.tool(token, "my_services", nil)
	auth := header.Get("WWW-Authenticate")

	if code != http.StatusUnauthorized || !strings.HasPrefix(auth, "Bearer ") || !strings.Contains(auth, `resource_metadata="`+p.base+`/.well-known/oauth-protected-resource/mcp"`) {
		p.t.Errorf("%s: my_services answers %d with %q: %s", what, code, auth, body)
	}

	if (token != "") != strings.Contains(auth, `error="invalid_token"`) {
		p.t.Errorf("%s: WWW-Authenticate is %q", what, auth)
	}
}

func teamOf(t *testing.T, db *sql.DB, email string) (user, team uint64) {
	t.Helper()

	if err := db.QueryRow(`SELECT u.id, m.team_id FROM users u JOIN team_members m ON m.user_id = u.id WHERE u.email = ?`, email).Scan(&user, &team); err != nil {
		t.Fatalf("%s: %v", email, err)
	}

	return user, team
}

const claudeBack = "https://claude.ai/api/mcp/auth_callback"

func TestAnAppConnectsAndWatches(t *testing.T) {
	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	p := h.start("apps", name, map[string]string{"SITES_PRIVATE": "on"})

	// Each of the person's tools asks for a sign-in; the others need none.
	for _, tool := range ownTools {
		if code, header, _ := p.tool("", tool, map[string]any{"address": "myapp.com", "project": "myapp.com"}); code != http.StatusUnauthorized || header.Get("WWW-Authenticate") == "" {
			t.Errorf("%s without a token answers %d", tool, code)
		}
	}

	p.refused("no token", "")
	p.refused("a made-up token", secret())

	if out := p.call("", "list_services", nil); out.Failed {
		t.Errorf("list_services without a token: %s", out.Text)
	}

	// Ada, from the refusal to the tokens.
	claude := p.discover("Claude", claudeBack)
	ada := p.browser()
	verifier := secret()

	claude.ask(ada, verifier)

	next := ada.get("/oauth/consent").goes(t, "/signin?next=")
	if page := ada.get(next); page.code != http.StatusOK || !strings.Contains(page.body, "Connect Claude") {
		t.Errorf("the sign-in page answers %d and does not say which app asks", page.code)
	}

	ada.signIn("ada@example.com", "/oauth/consent")

	if n := count(t, db, `SELECT COUNT(*) FROM app_grants`); n != 0 {
		t.Errorf("%d connections before she allowed one", n)
	}

	// She says no first: the app is told, and holds nothing.
	if q := claude.press(ada, "no"); q.Get("error") != "access_denied" || q.Get("code") != "" {
		t.Errorf("after a no the app is told %v", q)
	}

	claude.ask(ada, verifier)
	code := claude.press(ada, "allow").Get("code")

	// Nobody trades her code without the app's own half, or as another app.
	if status, got := claude.trade(code, secret()); status != http.StatusBadRequest || got.Error != "invalid_grant" {
		t.Errorf("another verifier answers %d %s", status, got.Error)
	}

	other := p.discover("Tool", claudeBack)
	if status, got := other.trade(code, verifier); status != http.StatusBadRequest || got.Error != "invalid_grant" {
		t.Errorf("another app answers %d %s", status, got.Error)
	}

	adas := claude.mustTrade(code, verifier)
	p.refused("a refresh token", adas.Refresh)
	p.refused("the code", code)

	if out := p.call(adas.Access, "my_services", nil); out.Failed || !strings.Contains(out.Text, "not watching anything yet") {
		t.Errorf("a new person's projects: %s", out.Text)
	}

	// The token opens the MCP server and nothing else.
	for _, path := range []string{"/app/services", "/api/v1/my/services"} {
		if code := p.ask(http.MethodGet, path, map[string]string{"Authorization": "Bearer " + adas.Access}); code == http.StatusOK {
			t.Errorf("the app's token opens %s", path)
		}
	}

	// Addresses that are not a public website, or that hold a secret. Nothing
	// of them is stored.
	for _, c := range []struct{ address, says string }{
		{"localhost", "not the address of a public website"},
		{"https://localhost/admin", "not the address of a public website"},
		{"10.0.0.1", "not the address of a public website"},
		{"https://169.254.169.254/latest/meta-data", "not the address of a public website"},
		{"https://[::1]/", "not the address of a public website"},
		{"https://127.1/", "not the address of a public website"},
		{"https://2130706433/", "not the address of a public website"},
		{"metadata.google.internal", "not the address of a public website"},
		{"http://example.com", "must start with https://"},
		{"https://example.com:8443/", "usual port"},
		{"https://ada:qzhunter2@example.com/", "username or password"},
		{"https://example.com/?key=qzhunter2", "question mark"},
		{"https://example.com/#qzhunter2", "question mark or #"},
		{"file:///etc/passwd", "not the address of a public website"},
		{"", "needs an address"},
	} {
		out := p.call(adas.Access, "watch", map[string]any{"address": c.address, "uses": []string{"openai"}})
		if !out.Failed || !strings.Contains(out.Text, c.says) {
			t.Errorf("watch %q: failed %v: %s", c.address, out.Failed, out.Text)
		}
	}

	for _, table := range []string{"private_targets", "private_live", "private_uses", "alert_channels", "alert_rules"} {
		if n := count(t, db, `SELECT COUNT(*) FROM `+table); n != 0 {
			t.Errorf("%s has %d rows after refused addresses", table, n)
		}
	}

	p.stop(syscall.SIGTERM, 25*time.Second)

	// A mail in the log of this mode holds the sign-in code. No line holds
	// what the app was given, or the secret in an address.
	log := p.log()
	for what, secret := range map[string]string{"the access token": adas.Access, "the refresh token": adas.Refresh, "the app's code": code, "the state": appState, "a password": "qzhunter2"} {
		if strings.Contains(log, secret) {
			t.Errorf("the log holds %s", what)
		}
	}

	// Nor does the database hold a token as it is.
	if n := count(t, db, `SELECT COUNT(*) FROM app_tokens WHERE hash IN (?, ?, ?)`, adas.Access, adas.Refresh, code); n != 0 {
		t.Error("a token is stored as it is")
	}

	if n := count(t, db, `SELECT COUNT(*) FROM audit_log WHERE detail LIKE '%qzhunter2%' OR detail LIKE '%169.254%'`); n != 0 {
		t.Error("the audit log holds a refused address")
	}
}

// Two people, each with their own app: neither sees, stops or ends anything
// of the other.
func TestAnAppSeesOnlyItsOwnPersonsProjects(t *testing.T) {
	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	p := h.start("apps", name, map[string]string{"SITES_PRIVATE": "on"})
	s := store.New(db)

	const email, bobsEmail = "ada@example.com", "bob@example.com"

	claude, tool := p.discover("Claude", claudeBack), p.discover("Tool", "http://localhost:4100/callback")
	ada, bob := p.browser(), p.browser()

	ada.signIn(email, "/app/services")
	bob.signIn(bobsEmail, "/app/services")

	adas, bobs := claude.connect(ada), tool.connect(bob)

	// A public address does not resolve here, so her project is stored
	// beside the server, with a place for its alerts.
	_, team := teamOf(t, db, email)

	channel, err := s.CreateAlertChannel(context.Background(), store.AlertChannel{TeamID: team, Kind: "email", Target: email, Enabled: true}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	id, err := s.CreateService(context.Background(), store.Service{
		TeamID: team, Name: markName, Address: "https://" + markHost + "/" + markPath, EveryS: 300, FailAfter: 3, Channels: []uint64{channel},
	}, 20, true, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}

	number := strconv.FormatUint(id, 10)

	if out := p.call(adas.Access, "my_services", nil); out.Failed || !strings.Contains(out.Text, markName) || !strings.Contains(out.Text, markHost) || !strings.Contains(out.Text, email) {
		t.Fatalf("she does not see her own project: %s", out.Text)
	}

	mine := func(what string, out told) {
		t.Helper()

		raw, _ := json.Marshal(out.Data)
		for _, mark := range []string{markName, markPath, email} {
			if strings.Contains(out.Text+string(raw), mark) {
				t.Errorf("%s shows Bob %q: %s", what, mark, out.Text)
			}
		}
	}

	out := p.call(bobs.Access, "my_services", nil)
	mine("my_services", out)

	if out.Failed || !strings.Contains(out.Text, "not watching anything yet") {
		t.Errorf("Bob's projects: %s", out.Text)
	}

	for _, project := range []string{number, markHost, "https://" + markHost + "/" + markPath, markName} {
		if out := p.call(bobs.Access, "stop_watching", map[string]any{"project": project}); !out.Failed || !strings.Contains(out.Text, "You are not watching that") {
			t.Errorf("Bob stops %s: %s", project, out.Text)
		}
	}

	if out = p.call(bobs.Access, "send_test_alert", nil); !out.Failed {
		t.Errorf("Bob has a place for alerts: %s", out.Text)
	}

	mine("send_test_alert", out)

	// Nor by the forms of the site.
	page := bob.get("/app/services")
	for _, path := range []string{"/app/services/" + number + "/uses", "/app/services/" + number + "/pause", "/app/services/" + number + "/delete"} {
		if a := bob.post(path, url.Values{"csrf": {page.field(t, "csrf")}, "uses": {"openai"}}); a.code != http.StatusNotFound || strings.Contains(a.body, markName) {
			t.Errorf("Bob's POST %s answers %d", path, a.code)
		}
	}

	if n := count(t, db, `SELECT COUNT(*) FROM private_targets WHERE id = ? AND paused_at IS NULL`, id); n != 1 || count(t, db, `SELECT COUNT(*) FROM private_uses`) != 0 {
		t.Error("Bob changed her project")
	}

	// She stops it, and starts it again with what it uses.
	if out := p.call(adas.Access, "stop_watching", map[string]any{"project": markHost}); out.Failed || count(t, db, `SELECT COUNT(*) FROM private_targets WHERE id = ? AND paused_at IS NOT NULL`, id) != 1 {
		t.Errorf("she stops it: %s", out.Text)
	}

	out = p.call(adas.Access, "watch", map[string]any{"address": markHost + "/" + markPath + "/", "uses": []string{"OpenAI", "openai", "qznothing"}})
	if out.Failed || !strings.HasPrefix(out.Text, "Watching again: ") || !strings.Contains(out.Text, "no status for: qznothing") || out.Data["added"] != false {
		t.Errorf("she starts it again: %s", out.Text)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM private_targets WHERE paused_at IS NULL`); n != 1 {
		t.Errorf("%d projects run, want the one", n)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM private_uses WHERE target_id = ? AND services = ?`, id, catalogID(t, "openai")); n != 1 || count(t, db, `SELECT COUNT(*) FROM private_uses`) != 1 {
		t.Error("what it uses is not stored")
	}

	if a := ada.get("/app/services/" + number); !strings.Contains(a.body, `value="openai" checked`) {
		t.Errorf("her page answers %d and does not tick OpenAI", a.code)
	}

	if out := p.call(adas.Access, "send_test_alert", nil); out.Failed || !strings.Contains(out.Text, "("+email+"): sent.") {
		t.Errorf("her test alert: %s", out.Text)
	}

	// His call sent her nothing: the one mail of a test is her own.
	if n := strings.Count(p.log(), "to="+email+" subject=\\\"Your test alert"); n != 1 {
		t.Errorf("%d test mails to her, want 1", n)
	}

	// Her app is on her page and not on his, and he can't end it.
	hers := ada.get("/app/services")

	m := regexp.MustCompile(`action="(/app/services/apps/[0-9]+/disconnect)"`).FindAllStringSubmatch(hers.body, -1)
	if len(m) != 1 || !strings.Contains(hers.body, "claude.ai") {
		t.Fatalf("her page lists %d apps", len(m))
	}

	if a := bob.get("/app/services"); strings.Contains(a.body, "claude.ai</td>") || strings.Contains(a.body, m[0][1]) || !strings.Contains(a.body, "this computer") {
		t.Error("his page lists her app, or not his own")
	}

	if a := bob.post(m[0][1], url.Values{"csrf": {page.field(t, "csrf")}}); a.code != http.StatusNotFound {
		t.Errorf("Bob's disconnect answers %d", a.code)
	}

	if out := p.call(adas.Access, "my_services", nil); out.Failed || !strings.Contains(out.Text, markName) {
		t.Errorf("after Bob's disconnect: %s", out.Text)
	}

	// Without the token of the form she can't either: no other site does it
	// for her.
	if a := ada.post(m[0][1], url.Values{}); a.code != http.StatusForbidden {
		t.Errorf("a disconnect without the form's token answers %d", a.code)
	}

	ada.post(m[0][1], url.Values{"csrf": {hers.field(t, "csrf")}}).goes(t, "/app/services")
	p.refused("after she disconnected it", adas.Access)

	if status, got := claude.again(adas.Refresh); status != http.StatusBadRequest || got.Error != "invalid_grant" {
		t.Errorf("refreshing after the disconnect answers %d %s", status, got.Error)
	}

	if a := ada.get("/app/services"); strings.Contains(a.body, m[0][1]) {
		t.Error("her page still lists the app")
	}

	if out := p.call(bobs.Access, "my_services", nil); out.Failed {
		t.Errorf("her disconnect ended Bob's app: %s", out.Text)
	}
}

func TestTokensRotateAndEnd(t *testing.T) {
	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	p := h.start("apps", name, map[string]string{"SITES_PRIVATE": "on"})
	claude := p.discover("Claude", claudeBack)
	ada := p.browser()
	ada.signIn("ada@example.com", "/app/services")

	works := func(what string, access string) {
		t.Helper()

		if code, _, body := p.tool(access, "my_services", nil); code != http.StatusOK {
			t.Errorf("%s: my_services answers %d: %s", what, code, body)
		}
	}

	ended := func(what string, refresh string) {
		t.Helper()

		if status, got := claude.again(refresh); status != http.StatusBadRequest || got.Error != "invalid_grant" {
			t.Errorf("%s: refreshing answers %d %s", what, status, got.Error)
		}
	}

	// Each refresh gives two new tokens and spends the one it took.
	first := claude.connect(ada)

	status, second := claude.again(first.Refresh)
	if status != http.StatusOK || second.Access == "" || second.Access == first.Access || second.Refresh == "" || second.Refresh == first.Refresh {
		t.Fatalf("refreshing answers %d %s", status, second.Error)
	}

	works("after a refresh", second.Access)

	if n := count(t, db, `SELECT COUNT(*) FROM app_tokens WHERE kind = 'refresh' AND spent_at IS NOT NULL`); n != 1 {
		t.Errorf("%d spent refresh tokens, want 1", n)
	}

	// A hole in the network: asked again at once, it is answered again.
	if status, got := claude.again(first.Refresh); status != http.StatusOK || got.Access == "" {
		t.Errorf("the same refresh token at once answers %d %s", status, got.Error)
	}

	// Two minutes later the same token means that somebody else has it: the
	// whole connection ends.
	if _, err := db.Exec(`UPDATE app_tokens SET spent_at = spent_at - INTERVAL 2 MINUTE WHERE spent_at IS NOT NULL`); err != nil {
		t.Fatal(err)
	}

	ended("a spent refresh token", first.Refresh)
	p.refused("after a refresh token was used twice", second.Access)
	ended("the newer refresh token", second.Refresh)

	// An access token ends when it says.
	third := claude.connect(ada)

	if _, err := db.Exec(`UPDATE app_tokens SET expires_at = expires_at - INTERVAL 61 MINUTE WHERE kind = 'access'`); err != nil {
		t.Fatal(err)
	}

	p.refused("an hour later", third.Access)

	if status, got := claude.again(third.Refresh); status != http.StatusOK {
		t.Errorf("refreshing after an hour answers %d %s", status, got.Error)
	} else {
		works("after an hour and a refresh", got.Access)
	}

	// A code used twice was read by somebody else: what it gave ends.
	verifier := secret()
	claude.ask(ada, verifier)
	code := claude.press(ada, "allow").Get("code")
	fourth := claude.mustTrade(code, verifier)
	works("before the code is used again", fourth.Access)

	if status, got := claude.trade(code, verifier); status != http.StatusBadRequest || got.Error != "invalid_grant" {
		t.Errorf("the code a second time answers %d %s", status, got.Error)
	}

	p.refused("after the code was used twice", fourth.Access)

	// The app gives it up.
	fifth := claude.connect(ada)

	if code, _ := p.post(strings.TrimPrefix(claude.revoke, p.base), map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		[]byte(url.Values{"token": {fifth.Refresh}, "client_id": {claude.id}}.Encode())); code != http.StatusOK {
		t.Errorf("revoking answers %d", code)
	}

	p.refused("after the app gave it up", fifth.Access)
	ended("after the app gave it up", fifth.Refresh)

	// A person whose seat is gone has no app in that team.
	sixth := claude.connect(ada)
	user, team := teamOf(t, db, "ada@example.com")

	if _, err := db.Exec(`DELETE FROM team_members WHERE team_id = ? AND user_id = ?`, team, user); err != nil {
		t.Fatal(err)
	}

	p.refused("after she left the team", sixth.Access)
}

// The page with one field: the address goes through the sign-in in a cookie,
// and a refused one is told before anybody signs in.
func TestTheWatchPageCarriesTheAddressThroughTheSignIn(t *testing.T) {
	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	p := h.start("apps", name, map[string]string{"SITES_PRIVATE": "on"})
	b := p.browser()

	if a := b.get("/watch"); a.code != http.StatusOK || !strings.Contains(a.body, `name="address"`) {
		t.Fatalf("/watch answers %d", a.code)
	}

	for _, address := range []string{"localhost", "10.0.0.1", "https://169.254.169.254/", "http://example.com", "https://example.com:8443", "https://ada:x@example.com", "https://example.com/?key=x"} {
		a := b.post("/watch", url.Values{"address": {address}})
		if a.code != http.StatusBadRequest || !strings.Contains(a.body, `id="watch-error"`) || strings.Contains(fmt.Sprint(a.header.Values("Set-Cookie")), "opensi_watch") {
			t.Errorf("%s answers %d", address, a.code)
		}
	}

	// The first check is made before anybody signs in. This name does not
	// exist, which is said at once. One site gets two such checks a minute from
	// all visitors; after them the page goes on without.
	typed := url.Values{"address": {markHost + "/" + markPath}}

	for i := range 2 {
		if a := b.post("/watch", typed); a.code != http.StatusBadRequest || !strings.Contains(a.body, `id="watch-error"`) {
			t.Fatalf("look %d at a name that does not exist answers %d", i+1, a.code)
		}
	}

	b.post("/watch", typed).goes(t, "/watch/tell")
	seen := b.get("/watch/tell")

	next := regexp.MustCompile(`name="next" value="(/app/services/start\?w=[^"]+)"`).FindStringSubmatch(seen.body)
	if seen.code != http.StatusOK || next == nil || !strings.Contains(seen.body, "Watch "+markHost) {
		t.Fatalf("past the number of looks: %d", seen.code)
	}

	if strings.Contains(next[1], "qzmark") {
		t.Errorf("the address of the project is in %s", next[1])
	}

	if a := b.get("/signin?next=" + url.QueryEscape(next[1])); !strings.Contains(a.body, "Watch "+markHost) {
		t.Errorf("the sign-in page answers %d and does not say what for", a.code)
	}

	b.signIn("ada@example.com", next[1])

	// The name does not exist, so nothing is stored; she gets the form with
	// what she typed.
	a := b.get("/app/services/start")
	if a.code != http.StatusBadRequest || !strings.Contains(a.body, `value="https://`+markHost+"/"+markPath+`"`) {
		t.Errorf("/app/services/start answers %d", a.code)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM private_targets`); n != 0 {
		t.Errorf("%d projects stored", n)
	}

	// The cookie is spent.
	b.get("/app/services/start").goes(t, "/app/services#add-service")

	// The link itself still knows the address, and waits for a press.
	if a := b.get(next[1]); a.code != http.StatusOK || !strings.Contains(a.body, `value="https://`+markHost+"/"+markPath+`"`) || !strings.Contains(a.body, ">Watch it<") {
		t.Errorf("the link without the cookie answers %d", a.code)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM private_targets`); n != 0 {
		t.Errorf("%d projects stored by opening the link", n)
	}

	// Another site's form signs nobody up for anything.
	req, _ := http.NewRequest(http.MethodPost, p.base+"/watch", strings.NewReader(url.Values{"address": {"example.com"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example.com")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusForbidden || len(resp.Header.Values("Set-Cookie")) != 0 {
		t.Errorf("a form of another site answers %d", resp.StatusCode)
	}
}

// With the switch off none of it is there.
func TestNoAppConnectsWhileMyServicesIsOff(t *testing.T) {
	h := setup(t)
	name, _ := h.newDB()
	h.migrate(name)

	p := h.start("apps", name, nil)

	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server", "/oauth/authorize", "/oauth/consent", "/watch"} {
		if code, _ := p.get(path); code != http.StatusNotFound {
			t.Errorf("%s answers %d", path, code)
		}
	}

	_, _, list := p.rpc("", "tools/list", map[string]any{})
	for _, tool := range ownTools {
		if strings.Contains(list, `"name":"`+tool+`"`) {
			t.Errorf("tools/list has %s", tool)
		}
	}
}
