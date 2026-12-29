package mcp

import (
	"context"
	"encoding/json"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/http/response"
	"gofr.dev/pkg/gofr/logging"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/probe"
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/all"
	"github.com/opensi-health/opensi-health/internal/wording"
)

var now = time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)

// Four services, one of each kind of source:
//   - acme: its official page and real model calls of ours;
//   - gate: our endpoint checks only (its model is never answered);
//   - pages: its official status page only, which reports a major outage;
//   - ghost: a website check only, so no source of a status at all.
const testCatalog = `
- slug: acme
  name: Acme
  category: llm-api
  aliases: [acme-api]
  also:
    - { slug: acmechat, name: AcmeChat }
  official: { format: statuspage, url: "https://status.acme.example/api/v2/summary.json", page: "https://status.acme.example" }
  monitors:
    - kind: llm.openai
      base_url: https://api.acme.example/v1
      key_env: ACME_KEY
      models:
        - { id: acme-mini }
- slug: gate
  name: Gate API
  category: llm-api
  monitors:
    - kind: llm.openai
      base_url: https://api.gate.example/v1
      key_env: GATE_KEY
      models:
        - { id: gate-1 }
- slug: pages
  name: Pages
  category: app
  official: { format: statuspage, url: "https://status.pages.example/api/v2/summary.json", page: "https://status.pages.example" }
- slug: ghost
  name: Ghost
  category: app
  http:
    - { url: "https://ghost.example/" }
`

type fixture struct {
	*Server
	eng *engine.Engine
	cat *catalog.Catalog
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	cost, err := fs.ReadFile(opensi.ConfigFS, "configs/cost.yaml")
	if err != nil {
		t.Fatal(err)
	}

	holder, err := config.NewHolder(&config.Loader{
		Embedded: fstest.MapFS{"configs/cost.yaml": {Data: cost}, "catalog/test.yaml": {Data: []byte(testCatalog)}},
		Kinds:    map[string]bool{"llm.openai": true, catalog.KindOfficial: true, catalog.KindHTTP: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	holder.Get().Cost.Cost.DailyBudgetUSD, holder.Get().Cost.Cost.MaxCallUSD = 100, 0

	c := holder.Get().Catalog
	env := map[string]string{"ACME_KEY": "k", "GATE_KEY": "k"}

	eng := engine.New(engine.Options{
		Config: holder, Region: "bom", Getenv: func(k string) string { return env[k] },
		Simulated: func(*catalog.Monitor) bool { return false }, Heartbeat: func() time.Time { return now },
	})

	for ts := now.Add(-20 * time.Minute); ts.Before(now); ts = ts.Add(time.Minute) {
		for _, m := range c.Monitors {
			if m.Service == "ghost" {
				continue
			}

			r := probe.Result{MonitorID: m.ID, At: ts.Add(5 * time.Second), Region: "bom", Class: probe.OK, Total: 900 * time.Millisecond, HTTP: 200}

			switch {
			case m.Mode == catalog.ModeInference && m.Service == "gate":
				continue // never answered: gate stands on its endpoint checks
			case m.Mode == catalog.ModeInference:
				r.TTFT = 300 * time.Millisecond
			case m.Mode == catalog.ModeOfficial && m.Service == "pages" && ts.After(now.Add(-6*time.Minute)):
				r.Official = &probe.OfficialState{State: probe.OfficialMajor, Description: "Major Outage", IncidentTitle: "Logins fail", IncidentStarted: now.Add(-6 * time.Minute)}
			case m.Mode == catalog.ModeOfficial:
				r.Official = &probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}
			}

			eng.Ingest(r)
		}

		eng.Step(ts.Add(59 * time.Second))
	}

	eng.Build(now)

	return &fixture{
		Server: New(Deps{Engine: eng, Now: func() time.Time { return now }, BaseURL: "https://opensi.health", Version: "test"}),
		eng:    eng, cat: c,
	}
}

// post sends one message the way GoFr would and returns the HTTP status, the
// raw body and the exchange.
func (f *fixture) post(t *testing.T, body string, header map[string]string) (int, []byte, *httpx.Exchange) {
	t.Helper()

	ex := &httpx.Exchange{Method: "POST", Path: Path, Host: "opensi.health", IP: "203.0.113.9", Body: []byte(body)}
	ctx := httpx.With(context.Background(), ex)

	for k, v := range header {
		ex.Header.Set(k, v)
	}

	out, err := f.Post(&gofr.Context{Context: ctx, Container: &container.Container{Logger: logging.NewMockLogger(logging.FATAL)}})
	if err != nil {
		t.Fatalf("Post returned an error, which GoFr would turn into its own JSON: %v", err)
	}

	file, ok := out.(response.File)
	if !ok {
		t.Fatalf("Post returned %T, want response.File", out)
	}

	code := ex.Status()
	if code == 0 {
		code = 200
	}

	return code, file.Content, ex
}

type rpcReply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func (f *fixture) rpc(t *testing.T, method string, params any) rpcReply {
	t.Helper()

	msg := map[string]any{"jsonrpc": "2.0", "id": 7, "method": method}
	if params != nil {
		msg["params"] = params
	}

	b, _ := json.Marshal(msg)

	code, body, _ := f.post(t, string(b), nil)
	if code != 200 {
		t.Fatalf("%s: HTTP %d: %s", method, code, body)
	}

	var r rpcReply
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatalf("%s: not JSON: %s", method, body)
	}

	if r.JSONRPC != "2.0" || string(r.ID) != "7" {
		t.Fatalf("%s: envelope %s", method, body)
	}

	return r
}

type callResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Structured json.RawMessage `json:"structuredContent"`
	IsError    bool            `json:"isError"`
}

func (c callResult) text() string {
	var b strings.Builder
	for _, p := range c.Content {
		b.WriteString(p.Text)
	}

	return b.String()
}

func (f *fixture) call(t *testing.T, name string, arguments any) callResult {
	t.Helper()

	r := f.rpc(t, "tools/call", map[string]any{"name": name, "arguments": arguments})
	if r.Error != nil {
		t.Fatalf("%s: protocol error %+v", name, r.Error)
	}

	var c callResult
	if err := json.Unmarshal(r.Result, &c); err != nil {
		t.Fatalf("%s: result %s", name, r.Result)
	}

	if len(c.Content) == 0 || c.Content[0].Type != "text" {
		t.Fatalf("%s: no text content: %s", name, r.Result)
	}

	return c
}

func TestInitializeAgreesOnAVersionAndOffersTools(t *testing.T) {
	f := newFixture(t)

	for asked, want := range map[string]string{"2025-06-18": "2025-06-18", "2025-03-26": "2025-03-26", "1999-01-01": Versions[0], "": Versions[0]} {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
			"protocolVersion": asked, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"},
		}})

		code, body, ex := f.post(t, string(b), nil)
		if code != 200 {
			t.Fatalf("initialize %q: HTTP %d", asked, code)
		}

		var r struct {
			Result initResult `json:"result"`
		}

		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatal(err)
		}

		if r.Result.ProtocolVersion != want || ex.ResponseHeader("MCP-Protocol-Version") != want {
			t.Errorf("asked %q: got %q (header %q), want %q", asked, r.Result.ProtocolVersion, ex.ResponseHeader("MCP-Protocol-Version"), want)
		}

		if _, ok := r.Result.Capabilities["tools"]; !ok || r.Result.ServerInfo["name"] != "opensi-health" {
			t.Errorf("initialize result %s", body)
		}
	}

	// The client's "initialized" notification is accepted with no body.
	code, body, _ := f.post(t, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil)
	if code != 202 || len(body) != 0 {
		t.Errorf("notification: HTTP %d %q, want 202 and no body", code, body)
	}

	if r := f.rpc(t, "ping", nil); r.Error != nil || string(r.Result) != "{}" {
		t.Errorf("ping: %+v %s", r.Error, r.Result)
	}
}

// I14: the MCP server only reads.
func TestI14TheMCPServerOnlyReads(t *testing.T) {
	f := newFixture(t)

	r := f.rpc(t, "tools/list", nil)

	var list struct {
		Tools []tool `json:"tools"`
	}

	if err := json.Unmarshal(r.Result, &list); err != nil {
		t.Fatal(err)
	}

	names := map[string]bool{}

	for _, tl := range list.Tools {
		names[tl.Name] = true

		if a := tl.Annotations; !a.ReadOnlyHint || a.DestructiveHint || a.OpenWorldHint {
			t.Errorf("%s: annotations %+v, want read-only, not destructive, closed world", tl.Name, a)
		}

		if tl.InputSchema["type"] != "object" {
			t.Errorf("%s: input schema %v", tl.Name, tl.InputSchema)
		}

		if handlers[tl.Name] == nil {
			t.Errorf("%s is listed but has no handler", tl.Name)
		}
	}

	for _, want := range []string{"list_services", "get_status", "get_incidents"} {
		if !names[want] {
			t.Errorf("tools/list lacks %s", want)
		}
	}

	if len(handlers) != len(list.Tools) {
		t.Errorf("%d handlers for %d listed tools", len(handlers), len(list.Tools))
	}

	// Nothing in this package can write, call a provider or reach the
	// database by itself: none of the packages that do is imported. A
	// person's own projects are asked of the account, which takes a session
	// that only a token gives (P3).
	forbidden := []string{"/internal/store", "/internal/probe", "/internal/sched", "/internal/notify", "database/sql", "net/http/httputil"}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}

		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}

		for _, imp := range file.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)

			for _, bad := range forbidden {
				if strings.HasSuffix(path, bad) || path == bad {
					t.Errorf("%s imports %s", name, path)
				}
			}
		}
	}

	// And GET or DELETE change nothing either: there is no session to open
	// or close.
	ex := &httpx.Exchange{Method: "GET"}

	out, err := f.NotHere(&gofr.Context{Context: httpx.With(context.Background(), ex)})
	if err != nil || ex.Status() != 405 || ex.ResponseHeader("Allow") != "POST" {
		t.Errorf("GET %s: %v, status %d, Allow %q", Path, err, ex.Status(), ex.ResponseHeader("Allow"))
	}

	if file, ok := out.(response.File); !ok || !strings.Contains(string(file.Content), "claude mcp add --transport http --scope user opensi https://opensi.health/mcp") {
		t.Errorf("GET %s does not say how to add the server: %v", Path, out)
	}
}

// I15: an answer says where it comes from in the pages' words, and an
// endpoint check is never called a model call.
func TestI15AnAnswerSaysWhereItComesFromAndNeverClaimsAModelCall(t *testing.T) {
	f := newFixture(t)

	status := func(name string) (string, ServiceOut) {
		t.Helper()

		c := f.call(t, "get_status", map[string]any{"service": name})
		if c.IsError {
			t.Fatalf("get_status %s: %s", name, c.text())
		}

		var o ServiceOut
		if err := json.Unmarshal(c.Structured, &o); err != nil {
			t.Fatal(err)
		}

		return c.text(), o
	}

	// Real calls and an official page: both are named, each as itself.
	txt, acme := status("acme")
	if acme.Ours == nil || acme.Ours.Detail != "real calls" || acme.Official == nil || acme.Official.Detail != "All Systems Operational" {
		t.Errorf("acme signals: ours %+v, official %+v", acme.Ours, acme.Official)
	}

	if !strings.Contains(txt, "Our own checks (real calls)") || !strings.Contains(txt, "Official status page: Operational (All Systems Operational)") {
		t.Errorf("acme text:\n%s", txt)
	}

	if acme.Verdict == "" || !strings.Contains(txt, acme.Verdict) {
		t.Errorf("acme has both readings, but no verdict: %q", acme.Verdict)
	}

	// Endpoint checks only: never "real calls", never "model call".
	txt, gate := status("gate")
	if gate.Ours == nil || gate.Ours.Detail != "endpoint checks" || gate.Source != "from our checks that its API server answers" {
		t.Errorf("gate: ours %+v, source %q", gate.Ours, gate.Source)
	}

	for _, claim := range []string{"real call", "model call", "Real call"} {
		if strings.Contains(txt, claim) {
			t.Errorf("gate is checked at its endpoint only, but the answer says %q:\n%s", claim, txt)
		}
	}

	// The official page only: the answer says so and claims no check of ours.
	txt, pages := status("pages")
	if pages.Source != "from the official status page" || pages.Ours != nil || pages.Status != "major-outage" {
		t.Errorf("pages: source %q, ours %+v, status %s", pages.Source, pages.Ours, pages.Status)
	}

	if !strings.HasPrefix(txt, "Yes, Pages’s status page reports a problem.") || !strings.Contains(txt, "We don’t make our own calls to this service.") {
		t.Errorf("pages text:\n%s", txt)
	}

	if pages.Open == nil || pages.Open.From != "official status page" {
		t.Errorf("pages has an open incident from its page: %+v", pages.Open)
	}

	// An app's name finds its provider, and says whose status it is.
	txt, chat := status("AcmeChat")
	if chat.Slug != "acme" || chat.Whose == "" || !strings.Contains(txt, chat.Whose) {
		t.Errorf("AcmeChat: slug %s, whose %q", chat.Slug, chat.Whose)
	}

	// The list carries the same source line as the status.
	c := f.call(t, "list_services", nil)

	var list struct {
		WithProblems int          `json:"with_problems"`
		Services     []ServiceOut `json:"services"`
	}

	if err := json.Unmarshal(c.Structured, &list); err != nil {
		t.Fatal(err)
	}

	// None of these is a plain row, so each has its source.
	got := map[string]string{}
	for _, s := range list.Services {
		got[s.Slug] = s.Source
	}

	want := map[string]string{"acme": acme.Source, "gate": gate.Source, "pages": pages.Source}
	if len(got) != len(want) {
		t.Errorf("list_services lists %v, want %v (a service with no source is left out)", got, want)
	}

	for slug, src := range want {
		if got[slug] != src {
			t.Errorf("list_services %s: source %q, get_status %q", slug, got[slug], src)
		}
	}

	if list.WithProblems != 1 {
		t.Errorf("with_problems = %d, want 1", list.WithProblems)
	}

	// Asked for one category, the count is of that category and says so.
	c = f.call(t, "list_services", map[string]any{"category": "gateway"})
	if !strings.Contains(c.text(), "services OpenSI Health watches under “Gateways” ") {
		t.Errorf("gateways: %s", c.text())
	}

	c = f.call(t, "list_services", map[string]any{"problems_only": true})
	if err := json.Unmarshal(c.Structured, &list); err != nil || len(list.Services) != 1 || list.Services[0].Slug != "pages" {
		t.Errorf("problems_only: %s", c.Structured)
	}
}

func TestIncidentsAreFilteredAndLabelledBySource(t *testing.T) {
	f := newFixture(t)

	c := f.call(t, "get_incidents", map[string]any{"service": "pages"})

	var out struct {
		Incidents []IncidentOut `json:"incidents"`
	}

	if err := json.Unmarshal(c.Structured, &out); err != nil {
		t.Fatal(err)
	}

	if len(out.Incidents) != 1 || !out.Incidents[0].Open || out.Incidents[0].From != "official status page" || out.Incidents[0].Name != "Pages" {
		t.Fatalf("pages incidents: %s\n%s", c.Structured, c.text())
	}

	if !strings.Contains(c.text(), "from the official status page") || !strings.Contains(c.text(), out.Incidents[0].URL) {
		t.Errorf("pages incidents text:\n%s", c.text())
	}

	// None for acme; an open incident is listed whatever since says.
	c = f.call(t, "get_incidents", map[string]any{"service": "acme"})
	if !strings.HasPrefix(c.text(), "No incidents of Acme since") {
		t.Errorf("acme incidents:\n%s", c.text())
	}

	c = f.call(t, "get_incidents", map[string]any{"since": now.Format(time.RFC3339)})
	if err := json.Unmarshal(c.Structured, &out); err != nil || len(out.Incidents) != 1 {
		t.Errorf("an open incident must be listed whatever since says: %s", c.Structured)
	}

	// A since older than the 90 days kept is moved up and says so.
	c = f.call(t, "get_incidents", map[string]any{"since": "2020-01-01"})
	if !strings.Contains(c.text(), "we list 90 days at most") {
		t.Errorf("an old since: %s", c.text())
	}
}

// Bad input never reaches a 5xx: a bad message is a JSON-RPC error, a bad
// argument a tool error.
func TestBadInputGetsAnErrorTheCallerCanRead(t *testing.T) {
	f := newFixture(t)

	for name, tc := range map[string]struct {
		body string
		http int
		code int
	}{
		"not JSON":       {`{"jsonrpc":`, 400, codeParse},
		"empty":          {``, 400, codeParse},
		"batch":          {`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, 400, codeInvalidRequest},
		"wrong version":  {`{"jsonrpc":"1.0","id":1,"method":"ping"}`, 400, codeInvalidRequest},
		"unknown method": {`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`, 200, codeNoMethod},
		"unknown tool":   {`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_everything"}}`, 200, codeInvalidParams},
		"no tool name":   {`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`, 200, codeInvalidParams},
	} {
		code, body, _ := f.post(t, tc.body, nil)

		var r rpcReply
		if err := json.Unmarshal(body, &r); err != nil {
			t.Errorf("%s: body is not JSON: %s", name, body)
			continue
		}

		if code != tc.http || r.Error == nil || r.Error.Code != tc.code {
			t.Errorf("%s: HTTP %d error %+v, want HTTP %d code %d", name, code, r.Error, tc.http, tc.code)
		}
	}

	for name, a := range map[string]struct {
		tool string
		args any
	}{
		"unknown service":    {"get_status", map[string]any{"service": "nope"}},
		"no service":         {"get_status", map[string]any{}},
		"wrong type":         {"get_status", map[string]any{"service": 3}},
		"unknown argument":   {"list_services", map[string]any{"everything": true}},
		"unknown category":   {"list_services", map[string]any{"category": "toasters"}},
		"bad since":          {"get_incidents", map[string]any{"since": "yesterday"}},
		"limit out of range": {"get_incidents", map[string]any{"limit": 500}},
		"incidents nope":     {"get_incidents", map[string]any{"service": "nope"}},
		"no source service":  {"get_incidents", map[string]any{"service": "ghost"}},
	} {
		c := f.call(t, a.tool, a.args)
		if name == "no source service" {
			// Ghost is watched, so this is not an error: it has no incidents.
			if c.IsError {
				t.Errorf("%s: %s", name, c.text())
			}

			continue
		}

		if !c.IsError || c.text() == "" {
			t.Errorf("%s: isError %v, text %q", name, c.IsError, c.text())
		}
	}

	// Another site's page may not drive the endpoint.
	code, _, _ := f.post(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{"Origin": "https://evil.example"})
	if code != 403 {
		t.Errorf("a cross-origin POST: HTTP %d, want 403", code)
	}
}

func TestTheRateLimitAnswersInJSONRPC(t *testing.T) {
	f := newFixture(t)
	f.Limit = httpx.NewLimiter(2, time.Minute)

	var code int

	var body []byte

	for range 3 {
		code, body, _ = f.post(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
	}

	var r rpcReply
	if err := json.Unmarshal(body, &r); code != 429 || err != nil || r.Error == nil {
		t.Errorf("third message: HTTP %d %s, want 429 with a JSON-RPC error", code, body)
	}
}

// I16: what the server says follows the site's wording rule.
func TestI16TheMCPServerFollowsTheWordingRule(t *testing.T) {
	f := newFixture(t)

	var names []string
	for _, s := range f.cat.Services {
		names = append(names, s.Name)
	}

	said := []string{instructions, Howto("https://opensi.health")}

	for _, tl := range tools {
		b, _ := json.Marshal(tl)
		said = append(said, string(b))
	}

	for _, c := range []callResult{
		f.call(t, "list_services", nil),
		f.call(t, "get_status", map[string]any{"service": "acme"}),
		f.call(t, "get_status", map[string]any{"service": "gate"}),
		f.call(t, "get_status", map[string]any{"service": "pages"}),
		f.call(t, "get_incidents", nil),
		f.call(t, "get_status", map[string]any{"service": "nope"}),
	} {
		said = append(said, c.text())
	}

	for _, s := range said {
		if slips := wording.Slips(s, names...); len(slips) > 0 {
			t.Errorf("wording slips %q in:\n%s", slips, s)
		}
	}
}

// The names get_status offers as examples are ones the shipped catalog
// knows, so an agent that copies one gets an answer.
func TestTheExampleNamesAreInTheShippedCatalog(t *testing.T) {
	holder, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	c := holder.Get().Catalog

	var desc string

	for _, tl := range tools {
		if tl.Name == "get_status" {
			desc = tl.Description
		}
	}

	_, examples, ok := strings.Cut(desc, "for example ")
	if !ok {
		t.Fatalf("get_status gives no examples: %s", desc)
	}

	examples, _, _ = strings.Cut(examples, ".")

	for _, name := range strings.FieldsFunc(examples, func(r rune) bool { return r == ',' || r == ' ' }) {
		if name == "or" {
			continue
		}

		if c.Resolve(name) == nil {
			t.Errorf("get_status offers %q as an example, but the catalog does not know it", name)
		}
	}
}
