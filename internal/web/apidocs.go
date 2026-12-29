package web

import (
	"strings"

	"github.com/opensi-health/opensi-health/internal/api"
)

// What /docs/api and /llms.txt say about the ways a program reads the site,
// written once for both.

// MCPPath is mcp.Path, which this package cannot import: mcp reads the pages'
// sentences from it. A test in mcp holds the two together.
const MCPPath = "/mcp"

// statusCurl is the one request that needs nothing but to be copied.
func statusCurl(base string) string { return "curl -s " + base + "/api/v1/status" }

// mcpSetup is how one client is given the MCP server.
type mcpSetup struct{ Client, Where, Snippet string }

func mcpSetups(base string) []mcpSetup {
	url := base + MCPPath

	return []mcpSetup{
		{"Claude Code", "Run in a terminal", "claude mcp add --transport http --scope user opensi " + url},
		{"Cursor", "~/.cursor/mcp.json, or .cursor/mcp.json in a project", `{
  "mcpServers": {
    "opensi": {
      "url": "` + url + `"
    }
  }
}`},
		{"VS Code", ".vscode/mcp.json", `{
  "servers": {
    "opensi": {
      "type": "http",
      "url": "` + url + `"
    }
  }
}`},
		{"Without a client", "One question, asked with curl", "curl -s " + url + ` -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_status","arguments":{"service":"claude"}}}'`},
	}
}

// statusSample is the sample answer of GET /status as of now.
func (w *Web) statusSample() string {
	return api.StatusSample(w.Engine.Snapshot(), w.BaseURL, w.Now)
}

// llmsAPI is the part of /llms.txt about the API and the MCP server: what
// works with no key first, then what needs one.
func (w *Web) llmsAPI(b *strings.Builder, keys bool) {
	b.WriteString("## Read this from code or an agent\n\n")
	b.WriteString("These work today, free and with no key.\n\n")
	b.WriteString("Every service we track, as JSON (GET /api/v1/status):\n\n```sh\n" + statusCurl(w.BaseURL) + "\n```\n\n")

	if body := w.statusSample(); body != "" {
		b.WriteString("A sample answer, cut to one service:\n\n```json\n" + body + "\n```\n\n")
	}

	b.WriteString("The MCP server is at " + w.BaseURL + MCPPath + ". ")

	if w.PrivateChecks != nil {
		own := make([]string, 0, len(MCPOwnTools))
		for _, t := range MCPOwnTools {
			own = append(own, t.Name)
		}

		b.WriteString("Its tools list_services, get_status, get_incidents and get_impact only read. " +
			"The tools " + strings.Join(own[:len(own)-1], ", ") + " and " + own[len(own)-1] + " are about the person's own websites, APIs and alerts, and ask that person to sign in once. " +
			"To have a website watched, call watch with its address. To be told when a service such as Claude has a problem, call alert_me with its name.\n")

		if w.AgentSignup {
			b.WriteString("\nNobody there to sign in? Call create_account with your name: you get an account and a key at once, for alerts about the services we track to Slack, Discord, Google Chat or a webhook. " +
				"Its limits: " + w.BaseURL + "/docs/api#agents\n")
		}
	} else {
		b.WriteString("It only reads. Its tools are list_services, get_status, get_incidents and get_impact.\n")
	}

	for _, s := range mcpSetups(w.BaseURL) {
		lang := "sh"
		if strings.HasPrefix(s.Snippet, "{") {
			lang = "json"
		}

		b.WriteString("\n" + s.Client + " (" + s.Where + "):\n\n```" + lang + "\n" + s.Snippet + "\n```\n")
	}

	b.WriteString("\nPro: /api/v1/services/{slug}, /api/v1/monitors/{id}/metrics, /api/v1/incidents and /api/v1/drift/{monitor_id} need an API key.")

	if !keys {
		b.WriteString(" They will come with Pro and are not open yet: no API key can be created today.")
	} else {
		b.WriteString(" Keys are part of the Pro plan and higher.")
	}

	b.WriteString("\n\n- [API reference](" + w.BaseURL + "/docs/api): every endpoint, its limits and its access\n\n")
}
