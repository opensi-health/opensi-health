//go:build integration

package itest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// What marks the one private service: found anywhere it does not belong, it
// has leaked.
const (
	markName = "Qzmarkname"
	markHost = "qzmarkhost.example.com"
	markPath = "qzmarkpath"
	markText = "qzmarktext"
	markID   = 7340921

	// The app its owner connected has the same number.
	markApp     = "Qzmarkapp"
	markAppHost = "qzmarkappback.example.com"
)

type sweptRoute struct{ method, pattern string }

// computedRoutes are the registrations whose path is worked out when the
// server starts, by the source of their argument, with the addresses they
// stand for. The addresses of the sitemap are swept as well, which adds each
// guide, hub and static page.
var computedRoutes = map[string][]string{
	`k.Path + "/{slug}"`:           {"/guides/{slug}", "/use-cases/{slug}"},
	`"/{path:" + unrouted + "}"`:   {"/" + markHost, "/no-such-page"},
	`"/" + s`:                      {"/methodology", "/pricing", "/about", "/privacy", "/terms", "/refund"},
	`"/" + w.IndexNowKey + ".txt"`: {}, // no key on this instance
	`sec.Path`:                     {"/app/alerts", "/app/channels", "/app/history", "/app/checks", "/app/keys", "/app/billing", "/app/settings"},
	`path`:                         {"/alerts", "/account"},
	`h.Path`:                       {"/llm-api-status"},
	`page + "/weekly"`:             {"/app/weekly", "/app/alerts/weekly", "/app/settings/weekly"},
	`f.Pattern`:                    {"/errors", "/error/{slug}", "/latency", "/latency/{slug}", "/outages", "/uptime"},
}

// routesOf reads every route that the program registers from its source, so
// one added later is swept too. A path it cannot read fails the test.
func routesOf(t *testing.T) []sweptRoute {
	t.Helper()

	var (
		out    []sweptRoute
		consts = map[string]ast.Expr{} // by package and name, as written
		files  []*ast.File
		set    = token.NewFileSet()
	)

	for _, root := range []string{"../internal", "../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}

			f, err := parser.ParseFile(set, path, nil, 0)
			if err == nil {
				files = append(files, f)
			}

			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	key := func(f *ast.File, name string) string { return f.Name.Name + "." + name }

	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			d, ok := n.(*ast.GenDecl)
			if !ok || d.Tok != token.CONST {
				return true
			}

			for _, spec := range d.Specs {
				v := spec.(*ast.ValueSpec)
				for i, name := range v.Names {
					if i < len(v.Values) {
						consts[key(f, name.Name)] = v.Values[i]
					}
				}
			}

			return true
		})
	}

	var read func(f *ast.File, e ast.Expr) (string, bool)

	read = func(f *ast.File, e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			s, err := strconv.Unquote(x.Value)

			return s, err == nil
		case *ast.Ident:
			v, known := consts[key(f, x.Name)]
			if !known {
				return "", false
			}

			s, ok := read(f, v)

			return s, ok && strings.HasPrefix(s, "/")
		case *ast.BinaryExpr:
			a, okA := read(f, x.X)
			b, okB := read(f, x.Y)

			return a + b, okA && okB
		}

		return "", false
	}

	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}

			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}

			x, isApp := sel.X.(*ast.Ident)

			switch sel.Sel.Name {
			case "GET", "POST", "PUT", "PATCH", "DELETE":
			default:
				return true
			}

			if !isApp || x.Name != "app" {
				return true
			}

			if p, ok := read(f, call.Args[0]); ok {
				out = append(out, sweptRoute{sel.Sel.Name, p})

				return true
			}

			var src bytes.Buffer
			_ = printer.Fprint(&src, set, call.Args[0])

			paths, known := computedRoutes[src.String()]
			if !known {
				t.Fatalf("%s: a route at %s: add it to computedRoutes", set.Position(call.Pos()), src.String())
			}

			for _, p := range paths {
				out = append(out, sweptRoute{sel.Sel.Name, p})
			}

			return true
		})
	}

	if len(out) < 90 {
		t.Fatalf("read only %d routes from the source", len(out))
	}

	return out
}

var placeholder = regexp.MustCompile(`\{([a-z_]+)(:[^}]*)?\}`)

// addresses fills a route's parameters: with something public that exists,
// with the private service's number, and with its host.
func (r sweptRoute) addresses() []string {
	if !strings.Contains(r.pattern, "{") {
		return []string{r.pattern}
	}

	var out []string

	for _, v := range []map[string]string{
		{"": "openai", "id": "1", "incident": "1", "monitor_id": "1", "model": "gpt", "a": "openai", "b": "anthropic", "category": "llm-api", "month": "2026-12", "path": "app.css"},
		{"": strconv.Itoa(markID)},
		{"": markHost},
		{"": strings.ReplaceAll(markHost, ".", "-")},
		{"": strings.ToLower(markName)},
	} {
		out = append(out, placeholder.ReplaceAllStringFunc(r.pattern, func(m string) string {
			if s, ok := v[placeholder.FindStringSubmatch(m)[1]]; ok {
				return s
			}

			return v[""]
		}))
	}

	return out
}

// token is that of an app the person connected.
type asker struct {
	name, cookie, csrf, key, token string
}

// askAs makes one request and gives everything that came back, headers too.
func (p *proc) askAs(v asker, method, path string, form url.Values) (int, string) {
	p.t.Helper()

	var body io.Reader

	if method == http.MethodPost {
		form.Set("csrf", v.csrf)
		body = strings.NewReader(form.Encode())
	} else if len(form) > 0 {
		path += "?" + form.Encode()
	}

	req, err := http.NewRequest(method, p.base+path, body)
	if err != nil {
		p.t.Fatal(err)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	if v.cookie != "" {
		req.AddCookie(&http.Cookie{Name: account.SessionCookie, Value: v.cookie})
	}

	if v.key != "" {
		req.Header.Set("X-API-Key", v.key)
	}

	resp, err := client.Do(req)
	if err != nil {
		p.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)

	return resp.StatusCode, fmt.Sprint(resp.Header) + "\n" + string(raw)
}

// person makes an account with a session and an API key.
func person(t *testing.T, s *store.Store, email, plan string) (team uint64, v asker) {
	t.Helper()

	ctx, now := context.Background(), time.Now().UTC()

	user, err := s.CreateUser(ctx, email, "", "", now)
	if err != nil {
		t.Fatal(err)
	}

	if team, err = s.CreateTeam(ctx, email, user, now); err != nil {
		t.Fatal(err)
	}

	if err := s.SetTeamPlan(ctx, team, plan); err != nil {
		t.Fatal(err)
	}

	v = asker{name: email, cookie: secret(), csrf: secret(), key: "opensi_" + secret()}
	if err := s.CreateSession(ctx, account.HashToken(v.cookie), user, team, v.csrf, now, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if _, err := s.CreateAPIKey(ctx, team, "it", account.HashToken(v.key), "opensi_", now); err != nil {
		t.Fatal(err)
	}

	return team, v
}

// seedPrivate stores the marked service with a history: a failure that goes
// on, one that ended, days, picked channels and a line that waits for the
// digest.
func seedPrivate(t *testing.T, db *sql.DB, s *store.Store, team uint64) {
	t.Helper()

	ctx, now := context.Background(), time.Now().UTC()

	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}

	_, err := db.Exec(`ALTER TABLE private_targets AUTO_INCREMENT = ` + strconv.Itoa(markID))
	must(err)

	channel, err := s.CreateAlertChannel(ctx, store.AlertChannel{TeamID: team, Kind: account.ChannelEmail, Target: "ada@example.com", Enabled: true}, now)
	must(err)

	id, err := s.CreateService(ctx, store.Service{
		TeamID: team, Name: markName, Address: "https://" + markHost + "/" + markPath, ExpectText: markText, EveryS: 60, FailAfter: 2, Channels: []uint64{channel},
	}, 20, true, now)
	must(err)

	if id != markID {
		t.Fatalf("the service is number %d, want %d", id, markID)
	}

	must(s.SaveServiceLive(ctx, map[uint64]store.ServiceLive{id: {
		State: 2, Since: now.Add(-time.Hour), Fails: 9, FirstFail: now.Add(-time.Hour), ToldSince: now.Add(-time.Hour), LastAt: now.Add(-time.Minute), Reason: "code", Code: 503,
	}}))
	must(s.SaveServiceDays(ctx, []store.ServiceDay{{ServiceID: id, Day: now.AddDate(0, 0, -1), Checks: 100, Answered: 90, MedianMS: 80}}))
	must(s.OpenServiceOutage(ctx, store.ServiceOutage{ServiceID: id, StartedAt: now.Add(-26 * time.Hour), Reason: "code", Code: 503}))
	must(s.CloseServiceOutage(ctx, id, now.Add(-25*time.Hour), false))
	must(s.OpenServiceOutage(ctx, store.ServiceOutage{ServiceID: id, StartedAt: now.Add(-time.Hour), Reason: "code", Code: 503}))

	line, _, err := s.InsertDelivery(ctx, store.Delivery{TeamID: team, ChannelID: channel, IncidentID: id, Event: "service.failing", DedupeKey: "qz"}, now)
	must(err)
	must(s.HoldForDigest(ctx, line, markName+" is failing our checks"))
}

// uses gives the marked service an AI service that it uses.
func uses(t *testing.T, s *store.Store, team uint64, slug string) uint32 {
	t.Helper()

	id := catalogID(t, slug)
	if err := s.SetServiceUses(context.Background(), team, markID, []uint32{id}); err != nil {
		t.Fatal(err)
	}

	return id
}

// connected gives a person an app, as if they had allowed it, and returns the
// token it holds.
func connected(t *testing.T, s *store.Store, email string, team uint64, name, host string) string {
	t.Helper()

	ctx, now := context.Background(), time.Now().UTC()

	user, ok, err := s.UserByEmail(ctx, email)
	if !ok || err != nil {
		t.Fatal(ok, err)
	}

	token := secret()

	if _, err := s.CreateAppGrant(ctx, store.AppGrant{UserID: user.ID, TeamID: team, Client: account.HashToken(name), Name: name, Host: host, Scope: account.AllScopes},
		store.AppToken{Hash: account.HashToken(token), Kind: store.AppAccess, ExpiresAt: now.Add(time.Hour)}, 20, now); err != nil {
		t.Fatal(err)
	}

	return token
}

// Private means private: one marked service, a running server, and every
// route it registers asked by somebody signed out, by another team and with
// another team's key. The mark is in none of the answers, and never in the
// log, not even after its own team used every page of it.
func TestPrivateServicesAppearNowhereElse(t *testing.T) {
	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	s := store.New(db)
	adas, ada := person(t, s, "ada@example.com", "pro")
	bobs, bob := person(t, s, "bob@example.com", "pro")
	seedPrivate(t, db, s, adas)
	openai := uses(t, s, adas, "openai")

	if _, err := db.Exec(`ALTER TABLE app_grants AUTO_INCREMENT = ` + strconv.Itoa(markID)); err != nil {
		t.Fatal(err)
	}

	ada.token = connected(t, s, "ada@example.com", adas, markApp, markAppHost)
	bob.token = connected(t, s, "bob@example.com", bobs, "Tool", "tool.example.com")

	p := h.start("private", name, map[string]string{"SITES_PRIVATE": "on", "SITES_PUBLIC": "on"})

	// The mark can be found: its own team sees it, on its pages and with its
	// key. Without this the sweep below would prove nothing.
	number := strconv.Itoa(markID)

	for path, want := range map[string][]string{
		"/app/services": {markName, markHost, "Not answering", markApp, markAppHost}, "/app/services/" + number: {markName, markHost, markPath, markText, `value="openai" checked`},
		"/api/v1/my/services": {markName, markHost, "not_answering"},
	} {
		code, body := p.askAs(ada, http.MethodGet, path, nil)
		if code != http.StatusOK {
			t.Fatalf("its own team at %s: %d", path, code)
		}

		body = strings.ReplaceAll(body, "<wbr>", "")

		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("its own team at %s does not see %q", path, w)
			}
		}
	}

	// So does the app they connected.
	if _, _, body := p.tool(ada.token, "my_services", nil); !strings.Contains(body, markName) || !strings.Contains(body, markHost) || !strings.Contains(body, `"slug":"openai"`) {
		t.Errorf("its owner's app does not see it: %s", body)
	}

	seen := func(who, request, sent, body string) {
		t.Helper()

		// A place where an address may break is not a letter of it.
		low, sent := strings.ReplaceAll(strings.ToLower(body), "<wbr>", ""), strings.ToLower(sent)

		for _, mark := range []string{markName, markHost, markPath, markText, number, strings.ReplaceAll(markHost, ".", "-"), markApp, markAppHost} {
			// An answer may repeat what was asked of it.
			if mark = strings.ToLower(mark); strings.Contains(low, mark) && !strings.Contains(sent, mark) {
				t.Errorf("%s: %s shows %q", who, request, mark)
			}
		}
	}

	var sweeps int

	sweep := func(v asker, method, path string, form url.Values) {
		t.Helper()

		sweeps++
		sent := path + " " + form.Encode()

		code, body := p.askAs(v, method, path, form)
		seen(v.name, method+" "+path, sent, body)

		if code >= 500 && code != http.StatusServiceUnavailable {
			t.Errorf("%s: %s %s answers %d", v.name, method, path, code)
		}
	}

	before := len(p.log())
	routes := routesOf(t)
	people := []asker{{name: "signed out"}, bob}

	// Signing out and leaving the team come last: they end the session.
	last := func(r sweptRoute) bool { return r.pattern == "/signout" || strings.HasPrefix(r.pattern, "/app/team/") }

	for _, ends := range []bool{false, true} {
		for _, r := range routes {
			if last(r) != ends {
				continue
			}

			for _, address := range r.addresses() {
				for _, v := range people {
					sweep(v, r.method, address, url.Values{})
					sweep(v, r.method, address, url.Values{
						"id": {number}, "q": {strings.ToLower(markHost)}, "service": {markHost}, "scope": {"all"}, "action": {"pause"}, "email": {"eve@example.com"},
						"address": {"https://" + markHost}, "uses": {"anthropic"}, "do": {"allow"}, "token": {number}, "client_id": {number},
					})
				}
			}
		}
	}

	// Every address that search engines and coding agents are given.
	_, sitemap := p.askAs(people[0], http.MethodGet, "/sitemap.xml", nil)
	for _, m := range regexp.MustCompile(`<loc>([^<]*)</loc>`).FindAllStringSubmatch(sitemap, -1) {
		if u, err := url.Parse(m[1]); err == nil {
			sweep(people[0], http.MethodGet, u.Path, nil)
		}
	}

	for _, v := range people {
		sweepMCP(t, p, v, seen)
	}

	t.Logf("%d routes, %d requests", len(routes), sweeps)

	// Bob changed nothing of it.
	if n := count(t, db, `SELECT COUNT(*) FROM private_targets WHERE id = ? AND name = ? AND paused_at IS NULL`, markID, markName); n != 1 {
		t.Error("another team changed the service")
	}

	if n := count(t, db, `SELECT COUNT(*) FROM private_uses WHERE target_id = ? AND services = ?`, markID, openai); n != 1 || count(t, db, `SELECT COUNT(*) FROM private_uses`) != 1 {
		t.Error("another team changed what the service uses")
	}

	if n := count(t, db, `SELECT COUNT(*) FROM app_grants WHERE id = ? AND name = ?`, markID, markApp); n != 1 {
		t.Error("another person ended the connection of the app")
	}

	if n := count(t, db, `SELECT COUNT(*) FROM private_targets`); n != 1 {
		t.Errorf("the sweep left %d services", n-1)
	}

	// The runner checks it: the name does not exist, so it fails once more.
	eventually(t, 100*time.Second, "a check of the service", func() bool {
		_, body := p.askAs(ada, http.MethodGet, "/app/services/"+number, nil)

		return strings.Contains(body, netguard.NoName.Text())
	})

	after := len(p.log())

	// Its own team uses each page.
	for _, step := range []struct {
		path string
		form url.Values
	}{
		{"/find", url.Values{"q": {markHost}}},
		{"", url.Values{"name": {markName}, "address": {"https://" + markHost + "/" + markPath + "?x"}, "every": {"5"}}},
		{"/" + number, url.Values{"name": {markName + " 2"}, "address": {"https://" + markHost + "/" + markPath}, "every": {"5"}, "fail_after": {"3"}}},
		{"/" + number + "/domain", url.Values{}},
		{"/" + number + "/public", url.Values{}},
		{"/" + number + "/uses", url.Values{"uses": {"openai", "anthropic"}}},
		{"/apps/" + number + "/disconnect", url.Values{}},
		{"/" + number + "/pause", url.Values{}},
		{"/" + number + "/resume", url.Values{}},
		{"/bulk", url.Values{"action": {"remove"}, "confirm": {"1"}, "id": {number}}},
	} {
		if code, _ := p.askAs(ada, http.MethodPost, "/app/services"+step.path, step.form); code >= 500 {
			t.Errorf("POST /app/services%s answers %d", step.path, code)
		}
	}

	if n := count(t, db, `SELECT COUNT(*) FROM private_targets WHERE id = ?`, markID); n != 0 {
		t.Error("its own team could not remove it")
	}

	if n := count(t, db, `SELECT COUNT(*) FROM app_grants WHERE id = ?`, markID); n != 0 {
		t.Error("its owner could not disconnect the app")
	}

	p.stop(syscall.SIGTERM, 25*time.Second)

	// What the sweep asked for holds the name and the host, in addresses that
	// the request log keeps. The rest of the log holds no mark at all.
	log := strings.ToLower(p.log())
	for part, text := range map[string]string{"its own team's use": log[:before] + log[after:], "the sweep": log[before:after]} {
		for _, mark := range []string{markPath, markText, strings.ToLower(markName), markHost, strings.ToLower(markApp), markAppHost} {
			if part == "the sweep" && (mark == markHost || mark == strings.ToLower(markName)) {
				continue
			}

			if strings.Contains(text, mark) {
				t.Errorf("the log of %s holds %q", part, mark)
			}
		}
	}

	if n := count(t, db, `SELECT COUNT(*) FROM audit_log WHERE detail LIKE '%qzmark%'`); n != 0 {
		t.Errorf("%d audit rows hold the mark", n)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE line LIKE '%Qzmark%'`); n != 0 {
		t.Errorf("%d deliveries hold the name after the service was removed", n)
	}
}

// rpc sends one message to the MCP server and gives the status, the headers
// and the body of the answer.
func (p *proc) rpc(token, method string, params any) (int, http.Header, string) {
	p.t.Helper()

	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		p.t.Fatal(err)
	}

	req, err := http.NewRequest(http.MethodPost, p.base+"/mcp", bytes.NewReader(raw))
	if err != nil {
		p.t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	// A new project's answer waits up to 8 seconds for its first check.
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		p.t.Fatalf("/mcp %s: %v", method, err)
	}
	defer resp.Body.Close()

	out, _ := io.ReadAll(resp.Body)

	if resp.StatusCode == http.StatusTooManyRequests {
		p.t.Fatalf("/mcp %s: over the limit of a minute: this test asks too much", method)
	}

	return resp.StatusCode, resp.Header, string(out)
}

// tool calls one tool of the MCP server.
func (p *proc) tool(token, name string, args map[string]any) (int, http.Header, string) {
	p.t.Helper()

	if args == nil {
		args = map[string]any{}
	}

	return p.rpc(token, "tools/call", map[string]any{"name": name, "arguments": args})
}

// ownTools are the tools that need a sign-in.
var ownTools = []string{"watch", "my_services", "stop_watching", "send_test_alert", "alert_me", "add_alert_place", "my_alerts"}

// sweepMCP calls every tool of the MCP server, with nothing and with the mark
// as each argument.
func sweepMCP(t *testing.T, p *proc, v asker, seen func(who, request, sent, body string)) {
	t.Helper()

	_, _, list := p.rpc(v.token, "tools/list", map[string]any{})

	var tools struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				InputSchema struct {
					Properties map[string]struct {
						Type string `json:"type"`
					} `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}

	if err := json.Unmarshal([]byte(list), &tools); err != nil || len(tools.Result.Tools) == 0 {
		t.Fatalf("tools/list: %v: %s", err, list)
	}

	names := map[string]bool{}

	for _, tool := range tools.Result.Tools {
		names[tool.Name] = true

		for _, mark := range []string{"", markHost} {
			args := map[string]any{}

			for name, prop := range tool.InputSchema.Properties {
				switch {
				case mark == "":
				case prop.Type == "array":
					args[name] = []string{mark}
				default:
					args[name] = mark
				}
			}

			code, header, body := p.tool(v.token, tool.Name, args)
			seen(v.name+"'s agent", "tool "+tool.Name, mark, fmt.Sprint(header)+body)

			if own := slices.Contains(ownTools, tool.Name); own && v.token == "" && code != http.StatusUnauthorized {
				t.Errorf("%s without a sign-in answers %d", tool.Name, code)
			} else if (!own || v.token != "") && code != http.StatusOK {
				t.Errorf("%s: %s answers %d", v.name, tool.Name, code)
			}
		}
	}

	for _, own := range ownTools {
		if !names[own] {
			t.Errorf("%s: tools/list has no %s", v.name, own)
		}
	}

	// By its number and its name too.
	if v.token != "" {
		for _, project := range []string{strconv.Itoa(markID), markName} {
			_, _, body := p.tool(v.token, "stop_watching", map[string]any{"project": project})
			seen(v.name+"'s agent", "tool stop_watching", project, body)
		}
	}
}
