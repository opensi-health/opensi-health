package web

import (
	"encoding/base64"
	"encoding/json"
	"html/template"
	"net/url"
	"strings"
)

// serverName is what an app calls the MCP server once it is added, and what
// the commands of the guide add it as.
const serverName = "opensi"

// install is an app that has a link of its own for adding an MCP server. The
// link fills in the address; the app shows it and asks before it adds it.
type install struct {
	App, Mark, Does string
	// Href has the app's own scheme (cursor:, vscode:), which html/template
	// refuses in a plain string. installs builds every one from the
	// instance's own address; nothing a visitor sends reaches it.
	Href template.URL
}

// installs are the apps whose maker documents such a link for a server at an
// address. An app is added here only when its own documentation has the link.
//
//	Claude  claude.com/docs/connectors/building/directory-vs-custom
//	        (who adds it on a team: claude.com/docs/connectors/custom/add-unlisted)
//	Cursor  docs.grok.com/build/agents-window/mcp/install-links
//	VS Code code.visualstudio.com/api/extension-guides/ai/mcp
//	Kiro    kiro.dev/docs/mcp/share
//	Goose   github.com/block/goose, documentation/docs/getting-started/using-extensions.md
func installs(mcpURL string, mine bool) []install {
	// What Goose shows beside the name. Alerts about a visitor's own website
	// are named only where mine says they can be had.
	does := "Status of the services you use"
	if mine {
		does += ", and alerts about your own"
	}

	byURL, _ := json.Marshal(map[string]string{"url": mcpURL})
	named, _ := json.Marshal(struct {
		Name string `json:"name"`
		Type string `json:"type"`
		URL  string `json:"url"`
	}{serverName, "http", mcpURL})

	return []install{
		{"Claude", "Cl", "Opens claude.ai", template.URL("https://claude.ai/customize/connectors?modal=add-custom-connector&connectorName=" +
			component("OpenSI Health") + "&connectorUrl=" + component(mcpURL))},
		{"Cursor", "Cu", "Now called Grok Build", template.URL("cursor://anysphere.cursor-deeplink/mcp/install?name=" + serverName +
			"&config=" + component(base64.StdEncoding.EncodeToString(byURL)))},
		{"VS Code", "VS", "Opens the app", template.URL("vscode:mcp/install?" + component(string(named)))},
		{"Kiro", "Ki", "Opens the app", template.URL("https://kiro.dev/launch/mcp/add?name=" + serverName + "&config=" + component(string(byURL)))},
		{"Goose", "Go", "Opens the app", template.URL("goose://extension?url=" + component(mcpURL) + "&type=streamable_http&id=" + serverName +
			"&name=" + component("OpenSI Health") + "&description=" + component(does))},
	}
}

// component is a value as encodeURIComponent writes it: a space is %20, not
// the "+" of a form, which these apps would keep as a plus sign.
func component(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }
