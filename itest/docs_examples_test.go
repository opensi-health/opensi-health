//go:build integration

package itest

// The API and MCP examples of the guides, use cases, /docs/api, the API keys
// and checks pages, README.md and docs/MCP.md, taken from where they are
// written and tried against a real server. Only the host is changed (the
// server's own pages already name it) and the named placeholders are filled.
//
// Run as written: the curl examples, the cron script, the run step of the
// GitHub Action (not on GitHub), the command of the crontab line (not by
// cron), and the Python signature check of /guides/channels when python3 is
// there.
//
// Only parsed, no client program is run: the commands that add the server and the
// Claude Desktop (npx mcp-remote), Cursor and VS Code configs, whose address
// the test then speaks MCP to itself; the example webhook body, decoded into
// notify.Payload; the badge, embed, address and feed snippets, of which only
// the links are fetched.
//
// Not checked (allow-listed): the example questions, and the build, test,
// deploy and catalog blocks of README.md.

import (
	"bytes"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/opensi-health/opensi-health/internal/notify"
)

// visitor keeps cookies, as a browser does.
type visitor struct {
	t       *testing.T
	p       *proc
	cookies map[string]string
}

func (v *visitor) do(method, path string, form url.Values) (int, string, http.Header) {
	v.t.Helper()

	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}

	req, err := http.NewRequest(method, v.p.base+path, body)
	if err != nil {
		v.t.Fatal(err)
	}

	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", v.p.base)
	}

	for name, value := range v.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}

	resp, err := client.Do(req)
	if err != nil {
		v.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()

	for _, c := range resp.Cookies() {
		v.cookies[c.Name] = c.Value
	}

	out, _ := io.ReadAll(resp.Body)

	return resp.StatusCode, string(out), resp.Header
}

func (v *visitor) page(path string) string {
	v.t.Helper()

	code, body, _ := v.do("GET", path, nil)
	if code != 200 {
		v.t.Fatalf("GET %s = %d", path, code)
	}

	return body
}

func first(t *testing.T, re, in, what string) string {
	t.Helper()

	m := regexp.MustCompile(re).FindStringSubmatch(in)
	if m == nil {
		t.Fatalf("no %s found", what)
	}

	return html.UnescapeString(m[1])
}

func signIn(t *testing.T, p *proc, email string) *visitor {
	t.Helper()

	v := &visitor{t: t, p: p, cookies: map[string]string{}}

	if code, _, _ := v.do("POST", "/signin", url.Values{"email": {email}}); code/100 != 2 {
		t.Fatalf("POST /signin = %d", code)
	}

	if !p.logged(20*time.Second, "email not sent", email) {
		t.Fatal("the sign-in mail is not in the log")
	}

	link := regexp.MustCompile(regexp.QuoteMeta(p.base) + `(/auth/magic\?token=[A-Za-z0-9_\-.%]+)`).FindStringSubmatch(p.log())
	if link == nil {
		t.Fatal("the sign-in mail has no link")
	}

	v.do("GET", link[1], nil)

	if code, _, _ := v.do("POST", "/auth/magic/confirm", url.Values{}); code/100 != 3 {
		t.Fatalf("POST /auth/magic/confirm = %d", code)
	}

	v.page("/app")

	return v
}

type block struct{ page, label, text string }

var preBlock = regexp.MustCompile(`(?s)<pre class="code[^"]*"([^>]*)>(.*?)</pre>`)

var ariaLabel = regexp.MustCompile(`aria-label="([^"]*)"`)

func blocksOf(page, body string) []block {
	var out []block

	for _, m := range preBlock.FindAllStringSubmatch(body, -1) {
		label := ""
		if l := ariaLabel.FindStringSubmatch(m[1]); l != nil {
			label = html.UnescapeString(l[1])
		}

		out = append(out, block{page, label, html.UnescapeString(m[2])})
	}

	return out
}

var anyURL = regexp.MustCompile(`https?://[^\s"'\\)]*`)

// onlyLocal fails the test before a script that names any address but the
// servers of this test is run.
func onlyLocal(t *testing.T, script string, local []string) {
	t.Helper()

	for _, u := range anyURL.FindAllString(script, -1) {
		if !slices.ContainsFunc(local, func(a string) bool {
			return u == a || strings.HasPrefix(u, a+"/") || strings.HasPrefix(u, a+"?")
		}) {
			t.Fatalf("not run: the script names %s, which is not a server of this test:\n%s", u, script)
		}
	}
}

// shell runs a script with sh under a clean environment, and returns what
// each curl in it was answered: the body, then the status on its own line.
// Anything not on this machine is sent to a closed port.
func shell(t *testing.T, local []string, script string, env ...string) string {
	t.Helper()
	onlyLocal(t, script, local)

	cmd := exec.Command("sh", "-c", `curl() { command curl --max-time 20 -w '\n%{http_code}\n' "$@"; }`+"\n"+script)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(),
		"http_proxy=http://127.0.0.1:1", "https_proxy=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1",
		"ALL_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1"}, env...)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sh: %v\n%s\nscript:\n%s", err, out, script)
	}

	return string(out)
}

// answers splits the output of shell into one (status, body) per request.
func answers(out string) (codes []string, bodies []string) {
	body := []string{}

	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if regexp.MustCompile(`^[1-5]\d\d$`).MatchString(line) {
			codes = append(codes, line)
			bodies = append(bodies, strings.TrimSpace(strings.Join(body, "\n")))
			body = nil

			continue
		}

		body = append(body, line)
	}

	return codes, bodies
}

// rpc posts one MCP message to the address a config names.
func rpc(t *testing.T, address string, header map[string]string, msg string) (int, map[string]any, http.Header) {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, address, strings.NewReader(msg))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	for k, v := range header {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", address, err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)

	var out map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s answered %d with %q", msg, resp.StatusCode, raw)
		}
	}

	return resp.StatusCode, out, resp.Header
}

// handshake is what an MCP client does on connecting, then each tool once
// with the arguments the docs name. It returns the tools' argument names.
func handshake(t *testing.T, address string) map[string][]string {
	t.Helper()

	code, init, _ := rpc(t, address, nil,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)

	result, _ := init["result"].(map[string]any)
	if code != 200 || result == nil || result["protocolVersion"] != "2025-11-25" || result["capabilities"].(map[string]any)["tools"] == nil {
		t.Fatalf("initialize = %d %v", code, init)
	}

	version := map[string]string{"MCP-Protocol-Version": "2025-11-25"}

	if code, body, _ := rpc(t, address, version, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != 202 || body != nil {
		t.Errorf("notifications/initialized = %d %v, want 202 with no body", code, body)
	}

	_, list, _ := rpc(t, address, version, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	args := map[string][]string{}

	for _, raw := range list["result"].(map[string]any)["tools"].([]any) {
		tool := raw.(map[string]any)
		names := []string{}

		for name := range tool["inputSchema"].(map[string]any)["properties"].(map[string]any) {
			names = append(names, name)
		}

		sort.Strings(names)
		args[tool["name"].(string)] = names
	}

	since := time.Now().Add(-48 * time.Hour).UTC()

	for i, call := range []string{
		`"name":"list_services","arguments":{}`,
		`"name":"list_services","arguments":{"problems_only":true,"category":"llm-api"}`,
		`"name":"get_status","arguments":{"service":"claude"}`,
		`"name":"get_status","arguments":{"service":"OpenRouter"}`,
		`"name":"get_status","arguments":{"service":"chatgpt"}`,
		`"name":"get_status","arguments":{"service":"cursor"}`,
		`"name":"get_incidents","arguments":{"service":"openai","since":"` + since.Format("2006-01-02") + `","limit":50}`,
		`"name":"get_incidents","arguments":{"since":"` + since.Format(time.RFC3339) + `"}`,
		`"name":"get_impact","arguments":{"provider":"aws"}`,
		`"name":"get_impact","arguments":{"provider":"Cloudflare"}`,
	} {
		code, out, _ := rpc(t, address, version, `{"jsonrpc":"2.0","id":`+string(rune('0'+i%10))+`,"method":"tools/call","params":{`+call+`}}`)

		res, _ := out["result"].(map[string]any)
		if code != 200 || res == nil || res["isError"] == true || res["structuredContent"] == nil ||
			res["content"].([]any)[0].(map[string]any)["text"] == "" {
			t.Errorf("tools/call %s = %d %v", call, code, out)
		}
	}

	return args
}

func (p *proc) text(t *testing.T, path string) string {
	t.Helper()

	code, body := p.get(path)
	if code != 200 {
		t.Fatalf("GET %s = %d", path, code)
	}

	return string(body)
}

// undeclared lists the fields of a response the OpenAPI schema does not have.
func undeclared(spec, schema map[string]any, value any, at string, out map[string]bool) {
	if ref, ok := schema["$ref"].(string); ok {
		schema = spec["components"].(map[string]any)["schemas"].(map[string]any)[ref[strings.LastIndex(ref, "/")+1:]].(map[string]any)
	}

	switch v := value.(type) {
	case []any:
		if items, ok := schema["items"].(map[string]any); ok {
			for _, e := range v {
				undeclared(spec, items, e, at+"[]", out)
			}
		}
	case map[string]any:
		props, ok := schema["properties"].(map[string]any)
		if !ok {
			return // a free object says nothing about its fields
		}

		for k, e := range v {
			p, ok := props[k].(map[string]any)
			if !ok {
				out[at+"."+k] = true

				continue
			}

			undeclared(spec, p, e, at+"."+k, out)
		}
	}
}

// addCommands are the one-line commands that add the MCP server to a program,
// all but the address each ends with.
var addCommands = []string{
	"claude mcp add --transport http --scope user opensi",
	"codex mcp add opensi --url",
	"gemini mcp add --transport http --scope user opensi",
}

// isAddCommand: the block is such a command, or a list of them under comments.
func isAddCommand(text string) bool {
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "# ") && !strings.Contains(line, " mcp add ") {
			return false
		}
	}

	return strings.Contains(text, " mcp add ")
}

func TestDocumentedExamplesRun(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	p := h.start("docs", name, nil)

	eventually(t, 150*time.Second, "a status of openai", func() bool {
		time.Sleep(3 * time.Second) // /status is limited to 60 a minute per address
		s := p.status()

		return s["openai"].Status != "" && s["openai"].Status != "no-data"
	})

	// The MCP server knows a service from its first reading on, and a new
	// server may still be waiting for the one of cursor, which the examples
	// ask about.
	eventually(t, 150*time.Second, "a first reading of cursor", func() bool {
		time.Sleep(3 * time.Second) // MCP takes 60 messages a minute per address
		_, answer, _ := rpc(t, p.base+"/mcp", nil, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_status","arguments":{"service":"cursor"}}}`)
		result, _ := answer["result"].(map[string]any)

		return result != nil && result["isError"] != true
	})

	user := signIn(t, p, "docs-examples@example.com")

	// The locked API keys page gives an example too.
	lockedExample := first(t, `(?s)<span class="lbl">Example</span><pre>(.*?)</pre>`, user.page("/app/keys"), "example on the API keys page")

	if _, err := db.Exec(`UPDATE teams SET plan = 'pro'`); err != nil {
		t.Fatal(err)
	}

	csrf := first(t, `name="csrf" value="([^"]+)"`, user.page("/app/keys"), "CSRF token")
	_, made, _ := user.do("POST", "/app/keys", url.Values{"csrf": {csrf}, "name": {"ci"}})
	key := first(t, `<pre id="reveal-value">([^<]+)</pre>`, made, "new API key")

	auth := map[string]string{"X-API-Key": key}

	getJSON := func(path string, header map[string]string) (int, map[string]any, http.Header) {
		t.Helper()

		v := &visitor{t: t, p: p, cookies: map[string]string{}}
		req, _ := http.NewRequest("GET", v.p.base+path, nil)

		for k, val := range header {
			req.Header.Set(k, val)
		}

		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()

		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("GET %s = %d, not JSON: %v", path, resp.StatusCode, err)
		}

		return resp.StatusCode, out, resp.Header
	}

	// ---- every curl block of the guides, use cases and API page ----

	pages := []string{"/docs/api"}

	for _, index := range []string{"/guides", "/use-cases"} {
		// One page lists both.
		for _, m := range regexp.MustCompile(`href="(`+index+`/[a-z0-9-]+)"`).FindAllStringSubmatch(p.text(t, "/guides"), -1) {
			if !slices.Contains(pages, m[1]) {
				pages = append(pages, m[1])
			}
		}
	}

	var blocks []block
	for _, page := range pages {
		body := p.text(t, page)
		found := blocksOf(page, body)

		if n := strings.Count(body, "<pre"); n != len(found) {
			t.Errorf("%s has %d code blocks, the test reads %d", page, n, len(found))
		}

		blocks = append(blocks, found...)
	}

	local := []string{p.base}

	fill := strings.NewReplacer("YOUR_API_KEY", key, "opensi_...", key, "{slug}", "openai")

	var configs, commands []block

	ran, webhookBodies, reports, verifiers := 0, 0, 0, 0

	for _, b := range blocks {
		switch {
		case strings.HasPrefix(b.text, "curl "):
			if strings.Contains(b.text, "OPENSI_REPORT_TOKEN") {
				reports++

				continue // run below, with a token
			}

			codes, bodies := answers(shell(t, local, fill.Replace(b.text)))
			ran++

			for i, code := range codes {
				if code != "200" {
					t.Errorf("%s: %q answered %s: %s", b.page, b.text, code, bodies[i])
				}
			}

			if len(codes) != strings.Count(b.text, "curl ") {
				t.Errorf("%s: %d answers for %q", b.page, len(codes), b.text)
			}
		case strings.HasPrefix(b.text, "{") && strings.Contains(b.text, "mcp"):
			configs = append(configs, b)
		case isAddCommand(b.text):
			commands = append(commands, b)
		case b.page == "/docs/api" && strings.HasPrefix(b.text, `{`) && strings.Contains(b.text, `"data"`):
			sampleAnswer(t, p, b.text)
		case b.label == "An example body":
			webhookBodies++

			var body notify.Payload

			dec := json.NewDecoder(strings.NewReader(b.text))
			dec.DisallowUnknownFields()

			if err := dec.Decode(&body); err != nil {
				t.Errorf("%s: the example webhook body is not what is sent: %v", b.page, err)
			}
		case b.label == "Python":
			verifiers++

			verifySignature(t, b.text)
		case b.label == "Markdown" || b.label == "HTML" || b.label == "Address" || b.label == "Feeds":
			// Their links are fetched below.
		case b.label == "Example questions": // allow-listed
		default:
			t.Errorf("%s: a code block the test does not know (%q): %q", b.page, b.label, b.text)
		}
	}

	if webhookBodies == 0 || reports == 0 || verifiers == 0 {
		t.Errorf("found %d example webhook bodies, %d report commands, %d signature checks; want each", webhookBodies, reports, verifiers)
	}

	if ran < 6 {
		t.Errorf("only %d curl examples found on the pages", ran)
	}

	if codes, bodies := answers(shell(t, local, lockedExample, "OPENSI_KEY="+key)); len(codes) != 1 || codes[0] != "200" {
		t.Errorf("the API keys page example answered %v %v", codes, bodies)
	}

	// ---- README.md and docs/MCP.md ----

	fence := regexp.MustCompile("(?ms)^```([a-z]*)\n(.*?)^```")
	toolRows := map[string][]string{}

	// Blocks that are no API or MCP example, by how they start.
	allowed := []string{
		"make dev", "cp configs/.env.example", "bash scripts/itest.sh", "OPENSI_LIVE_CATALOG=1", "docker pull",
		"ROLE=probe", "catalog/*.yaml", "- slug: example", "cost:",
	}

	for _, file := range []string{"../README.md", "../docs/MCP.md"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}

		for _, m := range fence.FindAllStringSubmatch(string(raw), -1) {
			text := strings.ReplaceAll(strings.TrimSpace(m[2]), "https://opensi.health", p.base)

			switch {
			case slices.ContainsFunc(allowed, func(a string) bool { return strings.HasPrefix(strings.TrimSpace(m[2]), a) }):
			case isAddCommand(text):
				// One line for each program, each under a comment naming it.
				for line := range strings.Lines(text) {
					if line = strings.TrimSpace(line); !strings.HasPrefix(line, "# ") {
						commands = append(commands, block{page: file, text: line})
					}
				}
			case m[1] == "json":
				configs = append(configs, block{page: file, text: text})
			case strings.HasPrefix(text, "curl "):
				codes, bodies := answers(shell(t, local, text))
				if len(codes) != 1 || codes[0] != "200" || !strings.Contains(bodies[0], `"structuredContent"`) {
					t.Errorf("%s: %q answered %v %v", file, text, codes, bodies)
				}
			default:
				t.Errorf("%s: a code block the test does not know: %q", file, text)
			}
		}

		for _, row := range regexp.MustCompile("(?m)^\\| `((?:list|get)_[a-z_]+)` \\| ([^|]*)\\|").FindAllStringSubmatch(string(raw), -1) {
			names := []string{}
			// The names before any ":", without what is said in brackets.
			cell, _, _ := strings.Cut(regexp.MustCompile(`\([^)]*\)`).ReplaceAllString(row[2], ""), ":")
			for _, a := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(cell, -1) {
				names = append(names, a[1])
			}

			sort.Strings(names)
			toolRows[row[1]] = names
		}
	}

	// ---- the MCP handshake at every address a command or a config names ----

	var addresses []string

	programs := map[string]int{}

	for _, c := range commands {
		cut := strings.LastIndex(c.text, " ")
		if !slices.Contains(addCommands, c.text[:cut]) {
			t.Errorf("%s: command %q", c.page, c.text)

			continue
		}

		addresses = append(addresses, c.text[cut+1:])
		programs[c.text[:cut]]++
	}

	for _, command := range addCommands {
		if programs[command] < 2 {
			t.Errorf("%q is written %d times, want it in the guide and in docs/MCP.md", command, programs[command])
		}
	}

	for _, c := range configs {
		var cfg map[string]map[string]struct {
			URL, Type, Command string
			Args               []string
		}

		if err := json.Unmarshal([]byte(c.text), &cfg); err != nil {
			t.Errorf("%s: config is not JSON: %v\n%s", c.page, err, c.text)

			continue
		}

		for _, servers := range cfg {
			s := servers["opensi"]
			if s.Command == "npx" {
				s.URL = s.Args[len(s.Args)-1]
			}

			addresses = append(addresses, s.URL)
		}
	}

	if len(addresses) < 8 {
		t.Fatalf("only %d MCP addresses found in the docs", len(addresses))
	}

	for _, a := range addresses {
		if a != p.base+"/mcp" {
			t.Errorf("a command or config names %q", a)
		}
	}

	mcpURL := p.base + "/mcp"
	offered := handshake(t, mcpURL)

	if len(toolRows) != 4 || len(offered) != 4 {
		t.Errorf("docs/MCP.md lists %d tools, the server %d", len(toolRows), len(offered))
	}

	for tool, names := range toolRows {
		if !slices.Equal(names, offered[tool]) {
			t.Errorf("docs/MCP.md: %s takes %v, the server takes %v", tool, names, offered[tool])
		}
	}

	for _, method := range []string{"GET", "DELETE"} {
		if code := p.ask(method, "/mcp", nil); code != 405 {
			t.Errorf("%s /mcp = %d, want 405", method, code)
		}
	}

	if code, _, _ := rpc(t, mcpURL, map[string]string{"Origin": "https://other.example"}, `{"jsonrpc":"2.0","id":1,"method":"ping"}`); code != 403 {
		t.Errorf("another site's Origin = %d, want refused", code)
	}

	if code, _, _ := rpc(t, mcpURL, nil, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`); code != 400 {
		t.Errorf("a batch = %d, want refused", code)
	}

	// ---- the OpenAPI document ----

	_, spec, _ := getJSON("/api/v1/openapi.json", nil)
	_, one, _ := getJSON("/api/v1/services/openai", auth)

	models, _ := one["data"].(map[string]any)["models"].([]any)
	if len(models) == 0 {
		t.Fatal("openai has no model")
	}

	monitor := strings.TrimSuffix(jsonText(models[0].(map[string]any)["monitor_id"]), ".0")
	fillPath := strings.NewReplacer("/impact/{slug}", "/impact/aws", "/services/{slug}", "/services/openai",
		"{id}", monitor, "{monitor_id}", monitor)

	missing := map[string]bool{}

	for path, ops := range spec["paths"].(map[string]any) {
		op, ok := ops.(map[string]any)["get"].(map[string]any)
		if !ok {
			continue
		}

		query := url.Values{}
		params, _ := op["parameters"].([]any)

		for _, raw := range params {
			param := raw.(map[string]any)
			if param["in"] == "query" {
				query.Set(param["name"].(string), map[string]string{
					"from": time.Now().Add(-24 * time.Hour).UTC().Format("2006-01-02"), "to": time.Now().UTC().Format(time.RFC3339),
					"grain": "1m", "service": "openai",
				}[param["name"].(string)])
			}
		}

		header := map[string]string{}

		if op["security"] != nil {
			if code, body, _ := getJSON("/api/v1"+fillPath.Replace(path), nil); code != 401 || body["error"].(map[string]any)["message"] == "" {
				t.Errorf("%s without a key = %d %v, want 401", path, code, body)
			}

			header = auth
		}

		code, body, _ := getJSON("/api/v1"+fillPath.Replace(path)+"?"+query.Encode(), header)

		if path == "/drift/{monitor_id}" && code == 404 {
			continue // no drift run yet on a new instance
		}

		if code != 200 {
			t.Errorf("%s = %d %v", path, code, body)

			continue
		}

		schema := op["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		undeclared(spec, schema, body, path, missing)
	}

	if len(missing) > 0 {
		names := make([]string, 0, len(missing))
		for k := range missing {
			names = append(names, k)
		}

		sort.Strings(names)
		t.Errorf("PRODUCT BUG: the OpenAPI document does not declare these fields of the responses (internal/api/openapi.go): %v", names)
	}

	// ---- what /docs/api says about limits and errors ----

	_, clamped, _ := getJSON("/api/v1/monitors/"+monitor+"/metrics?from=2000-01-01", auth)

	from, err := time.Parse(time.RFC3339Nano, jsonText(clamped["data"].(map[string]any)["from"]))
	if age := time.Since(from); err != nil || age < 89*24*time.Hour || age > 91*24*time.Hour {
		t.Errorf("a Pro key's from=2000-01-01 was moved to %v (%v), want 90 days back", from, err)
	}

	for path, want := range map[string]int{"/api/v1/services/nope": 404, "/api/v1/monitors/" + monitor + "/metrics?grain=2h": 400} {
		if code, body, _ := getJSON(path, auth); code != want || body["error"].(map[string]any)["message"] == "" {
			t.Errorf("%s = %d %v, want %d", path, code, body, want)
		}
	}

	code, counted := p.post("/api/v1/report/openai", nil, nil)
	if code != 200 || !strings.Contains(string(counted), `"counted":true`) {
		t.Errorf("POST /report/openai = %d %s", code, counted)
	}

	if code, _ := p.post("/api/v1/report/openai", nil, nil); code != 429 {
		t.Errorf("a second report within the window = %d, want 429", code)
	}

	if code, _ := p.post("/api/v1/report/anthropic", map[string]string{"Origin": "https://other.example"}, nil); code != 403 {
		t.Errorf("a report from another site = %d, want 403", code)
	}

	// ---- badges, embeds, feeds and llms.txt ----

	status := p.text(t, "/status/openai")

	if code, text := p.get("/status/openai.md"); code != 200 || !strings.HasPrefix(string(text), "# OpenAI status\n") {
		t.Errorf("/status/openai.md = %d %.80q, and the page names it", code, text)
	}

	snippets := first(t, `<div class="snip"><code>(\[!\[[^<]*)</code>`, status, "badge snippet")

	for _, b := range blocks {
		if b.label == "Markdown" || b.label == "HTML" || b.label == "Address" || b.label == "Feeds" {
			snippets += "\n" + b.text
		}
	}

	llms := p.text(t, "/llms.txt")
	links := regexp.MustCompile(regexp.QuoteMeta(p.base)+`[A-Za-z0-9/._-]*`).FindAllString(snippets+"\n"+llms+"\n"+p.base+"/is-chatgpt-down", -1)
	slices.Sort(links)

	for _, link := range slices.Compact(links) {
		link = strings.TrimRight(link, ".") // the full stop of the sentence it ends

		// The MCP endpoint takes POST only; the handshakes above call it.
		if link == p.base+"/mcp" {
			continue
		}

		if code, _ := p.get(strings.TrimPrefix(link, p.base)); code != 200 {
			t.Errorf("a snippet or llms.txt links to %s, which answers %d", strings.TrimPrefix(link, p.base), code)
		}
	}

	if svg := p.text(t, "/badge/openai.svg"); !strings.Contains(svg, "<svg") {
		t.Error("the badge is not an SVG")
	}

	// ---- the scripts of a check the customer runs ----

	scripts(t, p, user, blocks)

	// ---- the public rate limits, last ----

	for _, c := range []struct {
		what, send string
		ask        func() int
	}{
		{"GET /status and /impact, counted together", "60", func() int {
			code, _ := p.get("/api/v1/impact")

			return code
		}},
		{"MCP messages", "60", func() int {
			code, _, _ := rpc(t, mcpURL, nil, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)

			return code
		}},
	} {
		limited := false

		for range 61 {
			if c.ask() == 429 {
				limited = true

				break
			}
		}

		if !limited {
			t.Errorf("%s: 61 requests in a row and none was limited to %s a minute", c.what, c.send)
		}
	}

	if code, _, _ := getJSON("/api/v1/status", nil); code != 429 {
		t.Errorf("/status after /impact used the address's requests = %d, want 429", code)
	}
}

// verifySignature runs the guide's Python on a body signed as alerts are.
// sampleAnswer holds the sample answer printed on the API page to what
// /api/v1/status answers: every field the sample shows is one the API sends.
func sampleAnswer(t *testing.T, p *proc, sample string) {
	t.Helper()

	var shown, live any

	if err := json.Unmarshal([]byte(sample), &shown); err != nil {
		t.Errorf("/docs/api: the sample answer is not JSON: %v", err)

		return
	}

	code, body := p.get("/api/v1/status")
	if code != 200 {
		t.Errorf("GET /api/v1/status = %d, want 200 to compare the sample answer with", code)

		return
	}

	if err := json.Unmarshal(body, &live); err != nil {
		t.Errorf("/api/v1/status is not JSON: %v", err)

		return
	}

	sent := map[string]bool{}
	fieldPaths(live, "", sent)

	wanted := map[string]bool{}
	fieldPaths(shown, "", wanted)

	for path := range wanted {
		if !sent[path] {
			t.Errorf("/docs/api: the sample answer shows %s, which /api/v1/status does not send", path)
		}
	}
}

// fieldPaths collects the path of every field in a decoded JSON value; the
// items of a list share one path.
func fieldPaths(value any, at string, out map[string]bool) {
	switch v := value.(type) {
	case map[string]any:
		for k, inner := range v {
			out[at+"."+k] = true
			fieldPaths(inner, at+"."+k, out)
		}
	case []any:
		for _, inner := range v {
			fieldPaths(inner, at+"[]", out)
		}
	}
}

func verifySignature(t *testing.T, code string) {
	t.Helper()

	python, err := exec.LookPath("python3")
	if err != nil {
		t.Log("not checked: no python3 to run the signature example")

		return
	}

	const secret, body = "a-signing-secret-of-enough-length", `{"event":"test"}`

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	call := "\nimport sys\nsig, body = sys.argv[1], sys.argv[2].encode()\n" +
		"print(verify(sys.argv[3], sys.argv[4], sig, body), verify(sys.argv[3], sys.argv[4], sig, body + b\" \"))\n"

	out, err := exec.Command(python, "-I", "-c", code+call, notify.Sign(secret, ts, []byte(body)), body, secret, ts).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "True False" {
		t.Errorf("the signature example, on a signed and then a changed body: %q (%v), want True False", out, err)
	}
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)

	return strings.Trim(string(b), `"`)
}

// scripts adds checks on the dashboard and runs what it gives for them: the
// cron script, the GitHub Action's step, the crontab line and the guide's
// curl. The provider is a fake on this machine.
func scripts(t *testing.T, p *proc, user *visitor, blocks []block) {
	t.Helper()

	var (
		mu   sync.Mutex
		seen []string
	)

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(body))
		mu.Unlock()

		if !json.Valid(bytes.TrimSpace(body)) {
			w.WriteHeader(400)
		}
	}))
	t.Cleanup(provider.Close)

	csrf := first(t, `name="csrf" value="([^"]+)"`, user.page("/app/checks"), "CSRF token")

	add := func(name string) string {
		_, page, _ := user.do("POST", "/app/checks", url.Values{"csrf": {csrf}, "name": {name}, "service": {"openai"}, "model": {"gpt-6-luna"}})

		return first(t, `<pre id="reveal-value">([^<]+)</pre>`, page, "report token")
	}

	tokens := []string{add("script"), add("action"), add("cron"), add("guide")}

	page := user.page("/app/checks")
	script := first(t, `(?s)<span class="lbl">Cron</span><div class="codebox"><pre>(.*?)</pre>`, page, "cron script")
	action := first(t, `(?s)<span class="lbl">GitHub Action</span><div class="codebox"><pre>(.*?)</pre>`, page, "GitHub Action")
	cron := first(t, `(?s)<span class="lbl">Cron</span><div class="codebox"><pre>.*?</pre><button[^>]*>Copy</button></div><pre>(.*?)</pre>`, page, "crontab line")

	hosts := []string{p.base, provider.URL}
	toFake := func(s string) string { return strings.ReplaceAll(s, "https://api.openai.com", provider.URL) }
	env := func(token string) []string {
		return []string{"PROVIDER_API_KEY=sk-test", "OPENSI_REPORT_TOKEN=" + token}
	}

	accepted := func(what, out, class string) {
		t.Helper()

		codes, bodies := answers(out)
		if len(codes) == 0 || codes[len(codes)-1] != "202" || !strings.Contains(bodies[len(bodies)-1], `"class":"`+class+`"`) {
			t.Errorf("%s: the report was answered %v %v", what, codes, bodies)
		}
	}

	// The script's own curl of the provider prints its status into a
	// variable, so only the report's answer comes out.
	accepted("the cron script", shell(t, hosts, toFake(script), env(tokens[0])...), "ok")

	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Run string            `yaml:"run"`
				Env map[string]string `yaml:"env"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}

	if err := yaml.Unmarshal([]byte(action), &workflow); err != nil || len(workflow.Jobs["check"].Steps) != 1 {
		t.Fatalf("the GitHub Action is not a workflow: %v", err)
	}

	step := workflow.Jobs["check"].Steps[0]
	for _, name := range []string{"PROVIDER_API_KEY", "OPENSI_REPORT_TOKEN"} {
		if step.Env[name] != "${{ secrets."+name+" }}" {
			t.Errorf("the Action's %s is %q", name, step.Env[name])
		}
	}

	accepted("the GitHub Action step", shell(t, hosts, toFake(step.Run), env(tokens[1])...), "ok")

	// The crontab line, with its two values and the saved script's path.
	file := t.TempDir() + "/opensi-check.sh"
	onlyLocal(t, toFake(script), hosts) // sh runs it from a file
	saved := `curl() { command curl -w '\n%{http_code}\n' "$@"; }` + "\n" + toFake(script)

	if err := os.WriteFile(file, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}

	line := regexp.MustCompile(`(?m)^\* \* \* \* \* (.*)$`).FindStringSubmatch(cron)
	if line == nil {
		t.Fatalf("no crontab line in %q", cron)
	}

	command := strings.NewReplacer("PROVIDER_API_KEY=...", "PROVIDER_API_KEY=sk-test",
		"OPENSI_REPORT_TOKEN=...", "OPENSI_REPORT_TOKEN="+tokens[2], "/path/to/opensi-check.sh", file,
		">/dev/null 2>&1", "").Replace(line[1])
	accepted("the crontab line", shell(t, hosts, command), "ok")

	for _, b := range blocks {
		if strings.HasPrefix(b.text, "curl ") && strings.Contains(b.text, "OPENSI_REPORT_TOKEN") {
			accepted("the guide's report", shell(t, hosts, b.text, env(tokens[3])...), "ok")

			if codes, _ := answers(shell(t, hosts, b.text, env(tokens[3])...)); len(codes) != 1 || codes[0] != "429" {
				t.Errorf("a second report within 30 s was answered %v, want 429", codes)
			}
		}
	}

	mu.Lock()
	defer mu.Unlock()

	if len(seen) != 3 {
		t.Fatalf("the provider was called %d times, want once for each script run", len(seen))
	}

	for _, s := range seen {
		if !strings.HasPrefix(s, "POST /v1/chat/completions Bearer sk-test ") || !strings.Contains(s, `"model":"gpt-6-luna"`) {
			t.Errorf("the provider was sent %s", s)
		}
	}
}
