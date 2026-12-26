package web

import (
	"encoding/base64"
	"encoding/json"
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// I140: each install link carries this instance's own address, in the form
// its app reads, and nothing else.
func TestI140EachInstallLinkCarriesTheServersAddress(t *testing.T) {
	t.Parallel()

	const at = "https://status.example.com/mcp"

	got := map[string]map[string]string{}

	for _, in := range installs(at, false) {
		u, err := url.Parse(string(in.Href))
		if err != nil {
			t.Fatalf("%s: %v", in.App, err)
		}

		q, cfg := u.Query(), map[string]string{}

		switch in.App {
		case "Claude":
			if u.Host != "claude.ai" || q.Get("modal") != "add-custom-connector" || q.Get("connectorName") != "OpenSI Health" {
				t.Errorf("Claude: %s", in.Href)
			}

			cfg["url"] = q.Get("connectorUrl")
		case "Cursor":
			if u.Scheme != "cursor" || q.Get("name") != serverName {
				t.Errorf("Cursor: %s", in.Href)
			}

			raw, err := base64.StdEncoding.DecodeString(q.Get("config"))
			if err != nil {
				t.Fatal(err)
			}

			unmarshal(t, string(raw), &cfg)
		case "VS Code":
			raw, err := url.PathUnescape(strings.TrimPrefix(string(in.Href), "vscode:mcp/install?"))
			if err != nil {
				t.Fatal(err)
			}

			unmarshal(t, raw, &cfg)

			if cfg["type"] != "http" || cfg["name"] != serverName {
				t.Errorf("VS Code: %v", cfg)
			}
		case "Kiro":
			if u.Host != "kiro.dev" || q.Get("name") != serverName {
				t.Errorf("Kiro: %s", in.Href)
			}

			unmarshal(t, q.Get("config"), &cfg)
		case "Goose":
			if u.Scheme != "goose" || u.Host != "extension" || q.Get("type") != "streamable_http" || q.Get("id") != serverName {
				t.Errorf("Goose: %s", in.Href)
			}

			cfg["url"] = q.Get("url")
		default:
			t.Errorf("%s has no test: add one that reads its link back", in.App)
		}

		if cfg["url"] != at {
			t.Errorf("%s adds %q, want %q", in.App, cfg["url"], at)
		}

		if strings.Contains(string(in.Href), "+") {
			t.Errorf("%s: a plus sign, which the app would keep: %s", in.App, in.Href)
		}

		got[in.App] = cfg
	}

	if len(got) != 5 {
		t.Errorf("apps: %v", got)
	}
}

// The guide shows every link as it was built: html/template writes
// "#ZgotmplZ" for a scheme it does not trust.
func TestI140TheGuideShowsEveryInstallLink(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	body := mainOf(t, howtoPage(t, w, testCaps, "/guides/mcp"))

	mustLack(t, "/guides/mcp", body, "ZgotmplZ")

	links := map[string]string{}
	for _, m := range regexp.MustCompile(`data-install="([^"]*)" href="([^"]*)"`).FindAllStringSubmatch(body, -1) {
		links[m[1]] = html.UnescapeString(m[2])
	}

	for _, in := range installs(w.BaseURL+"/mcp", false) {
		if links[in.App] != string(in.Href) {
			t.Errorf("%s: %q on the page, built %q", in.App, links[in.App], in.Href)
		}
	}

	for _, id := range []string{"claude-code", "codex", "gemini-cli"} {
		if !strings.Contains(body, `data-block="`+id+`"`) {
			t.Errorf("no command for %s", id)
		}
	}
}

func unmarshal(t *testing.T, raw string, v any) {
	t.Helper()

	if err := json.Unmarshal([]byte(raw), v); err != nil {
		t.Fatalf("%q: %v", raw, err)
	}
}
