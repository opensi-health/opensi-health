package web

import (
	"html/template"
	"strings"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// AIPath is "Connect your AI": pick the app you use, and one step adds us to
// it. Each app has a page of its own under it.
const AIPath = "/ai"

// aiFirst is how many apps the list shows before "More apps".
const aiFirst = 6

// aiApp is an app a person talks to, and how it takes our server. It is
// listed only when its maker's own documentation says both how to add a
// server at an address and how a person signs in to one.
type aiApp struct {
	Slug, Name, Mark string
	// Link opens the app with our address filled in, where its maker has
	// such a link; Press is what is left to do there. Line is one line for a
	// terminal. With neither, Steps say where to paste the address.
	Link        template.URL
	Press, Line string
	Steps       []string
	// SignIn is how the app asks a person to sign in, and Need the plan or
	// the admin it takes, in the maker's terms.
	SignIn, Need string
	// Computer marks an app that a phone doesn't have.
	Computer bool
	// Other is any app that is not named here.
	Other bool
}

// aiApps are the apps in the order shown. mine says that our server has a
// sign-in, for watching a visitor's own website: without it no line or step
// asks for one, since it would fail. Where each is from, read on 25 Dec
// 2026 (the first six, Copilot CLI, Gemini CLI and opencode were also run
// against this server, as far as they go without an account of theirs):
//
//	Claude       claude.com/docs/connectors/building/directory-vs-custom, /lazy-authentication
//	Claude Code  code.claude.com/docs/en/mcp
//	ChatGPT      developers.openai.com/api/docs/guides/developer-mode, help.openai.com article 12584461
//	Cursor       docs.grok.com/build/agents-window/mcp/install-links
//	VS Code      code.visualstudio.com/api/extension-guides/ai/mcp, docs.github.com on "MCP servers in Copilot"
//	Codex        learn.chatgpt.com/docs/extend/mcp
//	Gemini CLI   github.com/google-gemini/gemini-cli, docs/tools/mcp-server.md
//	Antigravity  antigravity.google/docs/mcp
//	Windsurf     docs.devin.ai/cli/extensibility/mcp/configuration
//	Copilot CLI  docs.github.com, "Add MCP servers" for Copilot CLI
//	Zed          zed.dev/docs/ai/mcp
//	Kiro         kiro.dev/docs/mcp/share
//	Goose        github.com/block/goose, using-extensions.md
//	opencode     opencode.ai/docs/mcp-servers
//	Mistral      docs.mistral.ai/vibe/work/web/connectors/mcp-connectors
//	Perplexity   perplexity.ai/help-center article 13915507
func aiApps(mcpURL string, mine bool) []aiApp {
	link := map[string]template.URL{}
	for _, i := range installs(mcpURL, mine) {
		link[i.App] = i.Href
	}

	// signIn is what a line for a terminal ends with where it has a sign-in.
	signIn := func(then string) string {
		if !mine {
			return ""
		}

		return " && " + then + " " + serverName
	}

	chatgpt := "OpenAI names the Business, Enterprise and Edu plans for this."
	perplexity := []string{"Call it OpenSI, paste this address, choose None for authentication and Streamable HTTP, and press Add."}

	if mine {
		chatgpt += " On Pro it can read but not add a website, so type yours here instead."
		perplexity = []string{"Call it OpenSI, paste this address, choose OAuth and Streamable HTTP, and press Add.", "Press the new connector to sign in."}
	}

	const copilot = "On Copilot Business and Enterprise an admin has to allow MCP servers first."

	return []aiApp{
		{Slug: "claude", Name: "Claude", Mark: "Cl", Link: link["Claude"], Press: "Our address is filled in. Press Add there.",
			SignIn: "Claude asks you to sign in when you first ask it to watch something. You do that once.",
			Need:   "Claude’s Free plan takes one connector of your own. On Team and Enterprise an Owner adds it."},
		{Slug: "chatgpt", Name: "ChatGPT", Mark: "Ch", Link: "https://chatgpt.com/plugins", Press: "ChatGPT has no link that fills this in, so it takes a few presses, on the web:",
			Steps: []string{
				"Press the plus button, then “Add custom MCP server”.",
				"Call it OpenSI and paste this address.",
				"Choose “OAuth or no authentication”, tick the box and press “Create as a plugin”.",
				"Install it.",
			},
			SignIn: "ChatGPT asks you to sign in the first time it needs to.",
			Need:   chatgpt},
		{Slug: "cursor", Name: "Cursor", Mark: "Cu", Link: link["Cursor"], Press: "Cursor, now called Grok Build, opens with everything filled in. Press Install there.",
			SignIn: "It asks you to sign in when it needs to.", Computer: true},
		{Slug: "vscode", Name: "VS Code", Mark: "VS", Link: link["VS Code"], Press: "VS Code opens with everything filled in. Press Install there.",
			SignIn: "If it does not ask you to sign in, choose Authenticate in the server’s actions.", Need: copilot, Computer: true},
		{Slug: "codex", Name: "Codex", Mark: "Co", Line: "codex mcp add " + serverName + " --url " + mcpURL,
			SignIn: "Your browser opens and you sign in once.", Computer: true},
		{Slug: "claude-code", Name: "Claude Code", Mark: "CC", Line: "claude mcp add --transport http --scope user " + serverName + " " + mcpURL + signIn("claude mcp login"),
			SignIn: "Your browser opens and you sign in once.", Computer: true},
		{Slug: "gemini-cli", Name: "Gemini CLI", Mark: "Ge", Line: "gemini mcp add --transport http --scope user " + serverName + " " + mcpURL,
			SignIn: "In Gemini, type /mcp auth " + serverName + " and sign in once.", Need: "Google moved its free and personal plans from Gemini CLI to Antigravity.", Computer: true},
		{Slug: "antigravity", Name: "Antigravity", Mark: "An", Line: "agy mcp add --type http " + serverName + " " + mcpURL,
			SignIn: "Type /mcp, choose " + serverName + ", then Authenticate.", Computer: true},
		{Slug: "windsurf", Name: "Windsurf", Mark: "Wi", Line: "devin mcp add " + serverName + " " + mcpURL + signIn("devin mcp login"),
			SignIn: "Your browser opens and you sign in once.", Need: "Windsurf is now Devin Desktop, and this line is Devin’s. On its Enterprise plan MCP is switched on in the settings first.", Computer: true},
		{Slug: "copilot-cli", Name: "GitHub Copilot CLI", Mark: "GC", Line: "copilot mcp add --transport http " + serverName + " " + mcpURL,
			SignIn: "In Copilot, type /mcp auth " + serverName + " and sign in once.", Need: copilot, Computer: true},
		{Slug: "kiro", Name: "Kiro", Mark: "Ki", Link: link["Kiro"], Press: "Kiro opens with everything filled in. Press Add there.",
			SignIn: "It asks you to sign in when it connects.", Computer: true},
		{Slug: "goose", Name: "Goose", Mark: "Go", Link: link["Goose"], Press: "Goose opens with everything filled in, and asks you before it adds us.",
			SignIn: "It asks you to sign in when it needs to.", Computer: true},
		{Slug: "opencode", Name: "opencode", Mark: "oc", Line: "opencode mcp add " + serverName + " --url " + mcpURL + signIn("opencode mcp auth"),
			SignIn: "Your browser opens and you sign in once.", Computer: true},
		{Slug: "zed", Name: "Zed", Mark: "Ze", Steps: []string{
			"In Zed, open Settings, then AI, then MCP Servers.",
			"Press “Add Server”, then “Add Remote Server”, and paste this address.",
		}, SignIn: "Zed asks you to sign in.", Computer: true},
		{Slug: "mistral", Name: "Mistral", Mark: "Mi", Steps: []string{
			"In Mistral, open Connectors and press “Add Connector”.",
			"Open “Custom MCP Connector”, call it " + serverName + ", paste this address and press Connect.",
		}, SignIn: "It asks you to sign in when it connects.", Need: "On a team only an administrator can add it."},
		{Slug: "perplexity", Name: "Perplexity", Mark: "Pe", Steps: append([]string{
			"In Perplexity, open Connectors, then “Add custom”, then “Add MCP connector”, and choose Remote.",
		}, perplexity...), SignIn: "You sign in once.", Need: "In an organization an admin has to allow it."},
		{Slug: "other", Name: "Another SI app", Mark: "+", Other: true, Steps: []string{
			"In your app’s settings, look for MCP servers or connectors.",
			"Add a remote one (Streamable HTTP) and paste this address.",
		}, SignIn: "The app opens our sign-in when it needs to. There is no key to copy."},
	}
}

// aiSentence is what to say to the app. The page puts in the address that was
// typed in this browser, if there is one.
func (p *Page) aiSentence() string {
	if p.MyServices {
		return "Watch my app and tell me when it breaks."
	}

	return "Which model APIs have a problem right now?"
}

func (w *Web) registerAI(app *gofr.App) {
	app.GET(AIPath, w.aiIndex)
	app.GET(AIPath+"/{app}", w.aiPage)
}

func (w *Web) aiIndex(ctx *gofr.Context) (any, error) {
	return w.public(ctx, "ai", func() (string, *Page, error) {
		// The ones most people use, the rest behind one press, and what fits
		// any other.
		all := aiApps(w.BaseURL+"/mcp", w.PrivateChecks != nil)
		first, rest, other := all[:aiFirst], all[aiFirst:len(all)-1], all[len(all)-1:]

		p := w.page(titled("Connect your SI"), "", AIPath)
		then := "ask it what is down."
		if p.MyServices {
			then = "ask it to watch your website."
		}

		p.Desc = "Add our Super Intelligence health check to the AI tool you use (Claude, ChatGPT, Cursor, VS Code, Codex and more), then " + then
		p.Nav = "ai"
		p.crumbs(Crumb{"Connect your SI", ""})
		p.D = map[string]any{"First": first, "Rest": rest, "Other": other, "Count": len(rest), "Sentence": p.aiSentence()}

		return "ai", p, nil
	})
}

func (w *Web) aiPage(ctx *gofr.Context) (any, error) {
	slug := strings.ToLower(ctx.PathParam("app"))

	for _, a := range aiApps(w.BaseURL+"/mcp", w.PrivateChecks != nil) {
		if a.Slug != slug {
			continue
		}

		return w.public(ctx, "ai|"+a.Slug, func() (string, *Page, error) {
			title, to := "Connect "+a.Name, a.Name
			if a.Other {
				title, to = "Connect another SI app", "it"
			}

			as := ", as with any AI tool"
			if a.Other {
				as = " by its MCP address, whichever AI tool it is"
			}

			p := w.page(titled(title), "", AIPath+"/"+a.Slug)
			then := "which services have a problem right now."
			if p.MyServices {
				then = "to watch your website or API, and hear when it stops answering."
			}

			p.Desc = title + " to our Super Intelligence health check" + as + ". Then ask it " + then
			p.Nav = "ai"
			p.crumbs(Crumb{"Connect your SI", AIPath}, Crumb{a.Name, ""})
			p.D = map[string]any{"App": a, "To": to, "Title": title, "Address": w.BaseURL + "/mcp", "Sentence": p.aiSentence()}

			return "ai_app", p, nil
		})
	}

	return w.fail(ctx, httpx.NotFound("We have no page for that app. “Connect your SI” lists the ones we have."))
}

func (w *Web) aiPaths() []string {
	out := []string{AIPath}
	for _, a := range aiApps(w.BaseURL+"/mcp", w.PrivateChecks != nil) {
		out = append(out, AIPath+"/"+a.Slug)
	}

	return out
}
