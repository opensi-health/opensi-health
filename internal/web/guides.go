package web

import (
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/notify"
)

// The use cases and the how-to guides. Each is one value of howto, and one
// template per kind draws it. A guide describes only what this instance does
// (I60): a step that needs a feature which is not live is left out, and the
// page says the feature is coming soon instead. A number comes from the plan
// or the limiter that enforces it.

// repoCorrect is where a wrong entry or status is reported.
const repoCorrect = RepoURL + "/issues/new?template=data-correction.yml"

// repoRequest is where a provider we do not watch is asked for.
const repoRequest = RepoURL + "/issues/new?template=provider-request.yml"

// MCPTools are the tools of the MCP server as the guides name them.
// internal/mcp has a test that they are the server's own.
var MCPTools = []struct{ Name, Does string }{
	{"list_services", "Every service and its status now. problems_only keeps what is degraded or down, category keeps one kind."},
	{"get_status", "One service: is it down, what its official status page says, what our checks found, and any open incident."},
	{"get_incidents", "Outages and slowdowns, newest first, up to 90 days back."},
	{"get_impact", "Who uses a provider, with a source for each, and which services say it caused their trouble."},
}

// MCPOwnTools are those of a person's own projects and alerts, which need a
// sign-in.
var MCPOwnTools = []struct{ Name, Does string }{
	{"watch", "Watch a website or an API of yours, and tell you when it stops answering."},
	{"my_services", "How your projects do now, beside what the services they use report."},
	{"stop_watching", "Pause one of them, the alerts about a service, or a place alerts go to. Nothing is deleted."},
	{"send_test_alert", "Send a test to every place your alerts go."},
	{"alert_me", "Tell you when a service we track, such as Claude or OpenAI, has a problem and when it is over."},
	{"add_alert_place", "Send your alerts to Slack, Discord, Google Chat or a webhook too."},
	{"my_alerts", "What you have alerts for, where they go, and whether an outage would reach you."},
}

// MCPSignupTool is there too where an agent can open an account by itself.
var MCPSignupTool = struct{ Name, Does string }{"create_account", "Open an account for an agent when nobody is there to sign in. It gets a key at once."}

// MCPCurlBody is the request of the guide's curl command.
const MCPCurlBody = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_status","arguments":{"service":"claude"}}}`

// verifyExample checks a webhook's signature. A test runs it on a body that
// notify.Sign signed.
const verifyExample = `import hashlib
import hmac
import time


def verify(secret, timestamp, signature, body):
    """body is the request body as bytes, before any parsing."""
    if not timestamp.isdigit() or abs(time.time() - int(timestamp)) > 300:
        return False
    message = timestamp.encode() + b"." + body
    want = "sha256=" + hmac.new(secret.encode(), message, hashlib.sha256).hexdigest()
    return hmac.compare_digest(want.encode(), signature.encode())
`

type guideLink struct{ Label, Href string }

// guideBlock is a command, a setting or an example to copy. ID names the
// ones a test reads.
type guideBlock struct{ ID, Label, Text string }

type guideStep struct {
	Num    int
	Title  string
	Text   []string
	Blocks []guideBlock
	// Installs are the apps whose own link adds the server (installs.go).
	Installs []install
	Links    []guideLink
	Pro      bool
	// needs is the feature the step cannot be done without, "" for none.
	needs string
	// later is what the page says of the step while that feature is not live;
	// "" is the feature's own line (soonWords).
	later string
}

// guideNotice is a feature of the page that is not live here.
type guideNotice struct{ Text, Feature string }

type howto struct {
	Slug string
	// Name is the heading, the breadcrumb and the words of the title.
	Name string
	// Heading stands for Name on the page itself, where Name is too long to
	// read as one line.
	Heading string
	// Short stands for Name in the title, where Name is too long for one.
	Short string
	// Problem is the one line under the heading, and Desc the description
	// for search engines, the only one of the two that says "AI".
	Problem, Desc string
	// Later stands for Problem while no step can be done: what the page
	// will help with. Such a guide answers at its address and is listed
	// nowhere (howtoKind.usable).
	Later   string
	Steps   []guideStep
	Next    guideLink
	Notices []guideNotice
	// ProSoon is set when a step is Pro and Pro cannot be bought here yet.
	ProSoon, HasPro bool
}

// soonWords are the site's words for each feature that is not live yet.
var soonWords = map[string]string{
	account.FeatureAlerts: "Alerts are coming soon.",
	account.FeatureAPI:    "API keys are coming soon.",
	account.FeatureProbes: "Paid plans are coming soon.",
}

// storesSecrets reports whether a webhook address can be kept here: it is
// stored encrypted, so it needs ENCRYPTION_KEY.
func storesSecrets(c Capabilities) bool {
	s, ok := c.(interface{ StoresSecrets() bool })

	return ok && s.StoresSecrets()
}

// ready drops the steps whose feature is not live, says which are coming
// soon, numbers what is left and picks the next step. With no step left the
// next step is the last one offered that needs nothing.
func ready(p *Page, h howto, next ...guideStepLink) howto {
	var steps []guideStep

	seen := map[string]bool{}

	for _, s := range h.Steps {
		if s.needs != "" && !p.Can(s.needs) {
			if !seen[s.needs] {
				seen[s.needs] = true

				text := s.later
				if text == "" {
					text = soonWords[s.needs]
				}

				h.Notices = append(h.Notices, guideNotice{text, s.needs})
			}

			continue
		}

		s.Num = len(steps) + 1
		steps = append(steps, s)
		h.HasPro = h.HasPro || s.Pro
	}

	h.Steps = steps
	h.ProSoon = h.HasPro && !p.Can(account.FeaturePlanPro)

	if len(steps) == 0 {
		h.Problem = h.Later
	}

	for _, n := range next {
		if n.needs == "" || (len(steps) > 0 && p.Can(n.needs)) {
			h.Next = n.guideLink

			break
		}
	}

	return h
}

type guideStepLink struct {
	guideLink
	needs string
}

func nextStep(label, href, needs string) guideStepLink {
	return guideStepLink{guideLink{label, href}, needs}
}

// badgeMarkdown and embedHTML are the two snippets for a support page, with
// openai as the example slug.
func badgeMarkdown(base string) string {
	return account.BadgeSnippet(base, "openai", "OpenAI")
}

func embedHTML(base string) string {
	return `<iframe src="` + base + `/embed/openai" title="OpenAI status" width="360" height="90" style="border:0"></iframe>`
}

func curl(base, path string) string { return "curl -s " + base + path }

// webhookExample is a body of the shape a webhook receives, written from the
// struct that is sent. The values are made up.
func webhookExample(base string) string {
	at := time.Date(2026, 1, 15, 9, 30, 0, 0, time.UTC)

	b, err := json.MarshalIndent(notify.Payload{
		Event: "incident.opened", SentAt: at.Add(time.Minute),
		Incident: &notify.IncidentPayload{
			ID: "123456789", Service: "openai", ServiceName: "OpenAI", Status: "partial-outage", Severity: "partial-outage",
			StartedAt: at, FirstSeenAt: at, AlreadyOpen: false,
			Summary: "An example summary of the incident.", Models: []string{"example-model"},
			URL: base + "/incidents/123456789",
		},
	}, "", "  ")
	if err != nil {
		return ""
	}

	return string(b)
}

// guides is every how-to guide as this instance can do it.
func (w *Web) guides(p *Page) []howto {
	base := w.BaseURL
	free, pro := account.LimitsFor(account.Free), account.LimitsFor(account.Pro)
	freeN := strconv.Itoa(free.MaxAlertServices)
	f := w.facts(w.Config.Get(), p.S)

	const alerts, api, checks = account.FeatureAlerts, account.FeatureAPI, account.FeatureProbes

	// ---- first alert ----

	// What Pro does is said only where it can be bought: nobody could do it.
	covers := "The Free plan covers up to " + freeN + " services."
	arrives := "On the Free plan, email alerts come together in one mail a day. Slack, Discord, Google Chat and webhook alerts go out as they happen."

	if p.Can(account.FeaturePlanPro) {
		covers += " Pro covers every service we track."
		arrives += " Pro sends each email alert as it happens too."
	}

	// Without an account: only where an address can be stored.
	var noAccount []guideStep
	if p.NoAccount() {
		noAccount = []guideStep{
			{needs: alerts, Title: "Pick services and a place", Text: []string{
				"On “Set up alerts” tick up to " + freeN + " services and press Slack, Discord or Webhook. You need no account. You then pick a channel on Slack’s or Discord’s own page, or paste the address of a webhook, whichever the page asks for.",
				"A test arrives there at once. From then on alerts go out as they happen.",
				"Each message in Slack, Discord or Google Chat has a link that changes the services, sends a test or stops the alerts. Anyone in that channel can use it. For a webhook of your own the link is shown once, when you connect it.",
				"For email, or more than " + freeN + " services, sign in: the steps below are for that.",
			}, Links: []guideLink{{"Set up alerts", account.SetupPath}}},
		}
	}

	first := ready(p, howto{
		Slug: "first-alert", Name: "Set up your first alert",
		Problem: "Hear that a service has trouble without watching a page.",
		Later:   "This guide will show how to get an email when a service has trouble.",
		Desc:    "Set up a free alert for a Super Intelligence (AI) service in Slack, Discord, a webhook or email, and send a test.",
		Steps: append(noAccount, []guideStep{
			{needs: alerts, Title: "Sign in for email", Text: []string{
				"Press “Create an account”, enter your email address and choose a password. Then open the link we email you; if nothing happens, press “Sign in”. Reading your mail on another device? Type the code from the mail instead.",
			}, Links: []guideLink{{"Open the sign-in page", "/signin?next=%2Fapp%2Falerts"}}},
			{needs: alerts, Title: "Pick your services", Text: []string{
				"On the Alerts page press “Add alert”, tick the services you use and press the button under the list. “Only serious problems” keeps to partial and major outages.",
				covers,
			}, Links: []guideLink{{"Open your alerts", "/app/alerts"}}},
			{needs: alerts, Title: "Know when it arrives", Text: []string{
				"Your first alert adds your own email as a channel. An alert is about an incident: one on the provider’s official status page, or one our checks found.",
				arrives,
				"If the service already has a problem when you add it, you are told about that one too.",
			}, Links: []guideLink{{"See your channels", "/app/channels"}}},
			{needs: alerts, Title: "Send a test", Text: []string{
				"On the Channels page press “Send test” beside your email. The test is sent now, whatever your plan. One test per channel a minute.",
			}, Links: []guideLink{{"Open your channels", "/app/channels"}}},
		}...),
	}, nextStep("Send alerts to your team’s chat", "/guides/channels", alerts), nextStep("See every service we watch", "/tools", ""))

	// ---- channels ----

	channels := howto{
		Slug: "channels", Name: "Slack, Discord, Google Chat and webhook alerts", Heading: "Alerts in chat and by webhook", Short: "Slack and webhook alerts",
		Problem: "Send alerts to where your team already talks, or to your own system.",
		Later:   "This guide will show how to send alerts to your team’s chat or your own system.",
		Desc:    "Send Super Intelligence (AI) service alerts to Slack, Discord, Google Chat or a signed webhook, with a payload example.",
	}

	add := []guideLink{{"Open your channels", "/app/channels#add-channel"}}

	if p.Can(alerts) && !storesSecrets(p.caps) {
		channels.Steps = []guideStep{
			{needs: alerts, Title: "Use email", Text: []string{
				"This site does not store webhook addresses, so Slack, Discord, Google Chat and webhook channels cannot be added here. Email works.",
			}, Links: add},
			{needs: alerts, Title: "Send a test", Text: []string{"Press “Send test” beside the channel."}, Links: []guideLink{{"Open your channels", "/app/channels"}}},
		}
	} else {
		// An event only Pro sends is named only where Pro can be bought.
		events := "event is one of incident.opened, incident.updated, incident.resolved, incident.ongoing (a problem that was already open when you added the alert), "
		if p.Can(account.FeaturePlanPro) {
			events += "drift.detected (Pro), "
		}

		if p.Can(checks) {
			events += "check.failing and check.recovered (your own checks, Pro), "
		}

		if p.MyServices {
			events += "service.failing, service.recovered and service.paused (the services you added yourself), "
		}

		channels.Steps = []guideStep{
			{needs: alerts, Title: "Two ways in", Text: []string{
				"“Set up alerts” takes each address below and needs no account: up to " + freeN + " services, one channel. Signed in, the Channels page takes the same addresses, and sends every alert of yours to each channel on it.",
			}, Links: []guideLink{{"Set up alerts", account.SetupPath}, {"Open your channels", "/app/channels"}}},
			{needs: alerts, Title: "Slack", Text: []string{
				"Where the page offers to open Slack, press it, pick a channel and press Allow: there is nothing to paste. Your workspace may need an admin to approve the app first.",
				"In Slack, create an incoming webhook for the channel that should hear alerts. Its address starts with https://hooks.slack.com/.",
				"Here, press “Add channel”, choose Slack, paste the address and press “Add channel”.",
			}, Links: add},
			{needs: alerts, Title: "Discord", Text: []string{
				"Where the page offers to open Discord, press it, pick a server and a channel and press Authorize. You need the “Manage Webhooks” permission there.",
				"In the Discord channel’s settings, create a webhook and copy its address. It starts with https://discord.com/api/webhooks/.",
				"Here, press “Add channel”, choose Discord, paste the address and press “Add channel”.",
			}, Links: add},
			{needs: alerts, Title: "Google Chat", Text: []string{
				"In the Google Chat space, create an incoming webhook and copy its address. It starts with https://chat.googleapis.com/v1/spaces/.",
				"Here, press “Add channel”, choose Webhook, paste the address and press “Add channel”. Leave the signing secret empty: Google Chat gets a plain text message, which is not signed.",
			}, Links: add},
			{needs: alerts, Title: "Your own webhook", Text: []string{
				"Press “Add channel”, choose Webhook and give an https address that is reachable on the public internet.",
				"Without an account, we first send a test whose code field holds six digits. Enter them on the page to show that the address is yours; you then get a signing secret, shown once.",
				"Signed in, give a signing secret of 16 to 256 characters, or leave it empty: we then make one and show it to you once.",
				"We send a JSON POST. Answer with a 2xx status: within " + Span(notify.GuestTimeout) + " for alerts set up without an account, within " + Span(notify.SendTimeout) + " for alerts of a signed-in team. A redirect is not followed.",
				"For a signed-in team, after a server error, a 429 or no answer we try once more. Without an account we try an alert once more only when you surely did not take it: we could not connect, or you answered with a server error or a 429. A code is sent once.",
			}, Links: add},
			{needs: alerts, Title: "Check the signature", Text: []string{
				"A signed request carries X-OpenSI-Timestamp (seconds since 1970) and X-OpenSI-Signature. The signature is “sha256=” and the hex HMAC-SHA256, under your secret, of the timestamp, a dot and the body exactly as received.",
				"Refuse a request whose signature does not match, or whose timestamp is more than five minutes old.",
				"One message is not signed: without an account, the one with the six-digit code, which is sent before there is a secret.",
			}, Blocks: []guideBlock{{ID: "verify", Label: "Python", Text: verifyExample}}},
			{needs: alerts, Title: "Read the body", Text: []string{
				events + "or test.",
				"already_open is true when the provider’s page already reported the incident when we started watching it. started_at is then the provider’s start, if it gives one. first_seen_at is always our first reading.",
				"vendor_statement is there only when the service’s own status page names a provider as the cause: its sentence, the page and the time.",
				"An incident body looks like this. The values are made up. resolved_at and lead_seconds are null until they are known.",
			}, Blocks: []guideBlock{{ID: "payload", Label: "An example body", Text: webhookExample(base)}},
				Links: []guideLink{{"Webhooks in the API documentation", "/docs/api#webhooks"}}},
			{needs: alerts, Title: "Send a test", Text: []string{
				"Press “Send test” beside the channel. A webhook gets the event test. The list then says whether it arrived, and why not.",
				"A channel gets alerts for the services you have an alert for.",
			}, Links: []guideLink{{"Open your channels", "/app/channels"}, {"Add an alert", "/app/alerts#add-alert"}}},
			{needs: alerts, Title: "Choose where each alert goes", Text: []string{
				"An alert goes to every channel. Once you have more than one, press “Edit” beside an alert on the Alerts page to send it only to the channels you choose. A name helps to tell them apart: press “Rename” beside a channel.",
			}, Links: []guideLink{{"Open your alerts", "/app/alerts"}}},
			{needs: alerts, Title: "Send one again", Text: []string{
				"“Sent alerts” lists every alert we sent or tried to send, and why one failed. For three days you can send a failed one again. It says that it is sent again and when it was first tried; a webhook gets the same body, with a new timestamp and signature.",
			}, Links: []guideLink{{"Open your sent alerts", "/app/history"}}},
		}
	}

	channels = ready(p, channels, nextStep("Check your own calls beside the official status", "/guides/own-calls", checks),
		nextStep("See the latest incidents", "/incidents", ""))

	// ---- MCP ----

	mcpURL := base + "/mcp"

	var tools []string
	for _, t := range MCPTools {
		tools = append(tools, t.Name+": "+t.Does)
	}

	count, access := "The server has four tools.", "It needs no account and no key, and it only reads."
	questions := "Is OpenAI down right now?\nWhich model APIs have a problem right now?\nDid Claude have an incident in the last week?"

	if p.MyServices {
		count = "Four tools read the status of the services we track, for anybody. Seven are about your own projects and your alerts, and ask you to sign in once."
		access = "There is no key to copy. What it says of the services we track needs no account; to have your own website watched you sign in once."
		questions = "Watch myapp.com and tell me when it breaks.\nIs it my app or OpenAI?\n" + questions

		for _, t := range MCPOwnTools {
			tools = append(tools, t.Name+": "+t.Does)
		}

		if p.AgentSignup {
			count += " One more opens an account for an agent that has nobody to sign in."
			tools = append(tools, MCPSignupTool.Name+": "+MCPSignupTool.Does)
		}
	}

	mcp := ready(p, howto{
		Slug: "mcp", Name: "Connect the MCP server",
		Problem: mcpProblem(p.MyServices),
		Desc:    "Add the OpenSI MCP server to Claude, Cursor or VS Code so an agent can check a Super Intelligence (AI) provider. No key.",
		Steps: []guideStep{
			{Title: "Add it to your app", Text: []string{
				"The server is at " + mcpURL + ". " + access + " Press your app: it opens with the address filled in, and asks you before it adds anything.",
			}, Installs: installs(mcpURL, p.MyServices), Links: []guideLink{{"ChatGPT and other apps, step by step", AIPath}, {"The server’s documentation", RepoURL + "/blob/main/docs/MCP.md"}}},
			{Title: "Or paste one line", Text: []string{
				"If a button does nothing, the app is not on this device. On a Claude Team or Enterprise plan, an Owner adds the server for the organization, and members then connect to it.",
			}, Blocks: []guideBlock{
				{ID: "claude-code", Label: "Claude Code", Text: "claude mcp add --transport http --scope user opensi " + mcpURL},
				{ID: "codex", Label: "Codex", Text: "codex mcp add opensi --url " + mcpURL},
				{ID: "gemini-cli", Label: "Gemini CLI", Text: "gemini mcp add --transport http --scope user opensi " + mcpURL},
				{Label: "Cursor, .cursor/mcp.json", Text: "{\n  \"mcpServers\": {\n    \"opensi\": {\n      \"url\": \"" + mcpURL + "\"\n    }\n  }\n}"},
				{Label: "VS Code, .vscode/mcp.json", Text: "{\n  \"servers\": {\n    \"opensi\": {\n      \"type\": \"http\",\n      \"url\": \"" + mcpURL + "\"\n    }\n  }\n}"},
			}},
			{Title: "Try it without a client", Text: []string{
				"This asks for the status of Claude. The answer is JSON, with the text in result.content.",
			}, Blocks: []guideBlock{{Label: "curl", Text: "curl -s " + mcpURL + " \\\n  -H 'Content-Type: application/json' \\\n  -H 'Accept: application/json, text/event-stream' \\\n  -d '" + MCPCurlBody + "'"}}},
			{Title: "Ask your agent", Text: append([]string{count}, tools...),
				Blocks: []guideBlock{{Label: "Example questions", Text: questions}},
				Links:  []guideLink{{"What each status means", "/methodology#statuses"}}},
		},
	}, nextStep("How an agent picks another provider", "/use-cases/agents", ""))

	// ---- API key ----

	rate := "Without a key, each IP address may ask " + strconv.Itoa(f.APIPublicMax) + " times " + f.APIPublicPer + "."

	// Until keys open, the page is about the call that needs none.
	keys := howto{
		Slug: "api-key", Name: "Use the API with a key",
		Problem: "Read status, latency and incidents from your own code.",
		Desc:    "Read Super Intelligence (AI) service status as JSON: a public call with no key, then incidents and latency with an API key.",
	}
	if !p.Can(api) {
		keys.Name, keys.Problem = "Use the API", "Read every service’s status from your own code."
		keys.Desc = "Read the status of every Super Intelligence (AI) service we track as JSON, from your own code, with one public call and no key."
	}

	keys.Steps = []guideStep{
		{Title: "Try it without a key", Text: []string{
			"This gives every service and its status. " + rate,
		}, Blocks: []guideBlock{{Label: "curl", Text: curl(base, "/api/v1/status")}},
			Links: []guideLink{{"The API documentation", "/docs/api"}}},
		{needs: api, later: "API keys are coming soon. A key will also read incidents and latency.", Pro: true, Title: "Create a key", Text: []string{
			"Sign in, open API keys, press “Create API key”, give it a name and press “Create key”. Copy it then: it is shown once.",
			"Pro includes " + account.QuotaLine(account.Pro) + ".",
		}, Links: []guideLink{{"Open API keys", "/app/keys"}}},
		{needs: api, Pro: true, Title: "Read one service", Text: []string{
			"Send the key in the X-API-Key header. Put your key where it says YOUR_API_KEY, and the slug of the service at the end.",
		}, Blocks: []guideBlock{{Label: "curl", Text: "curl -s -H \"X-API-Key: YOUR_API_KEY\" " + base + "/api/v1/services/openai"}}},
		{needs: api, Pro: true, Title: "Read incidents", Text: []string{
			"from and to take a date (2026-01-31) or an RFC 3339 time. Without them you get the last 30 days.",
		}, Blocks: []guideBlock{{Label: "curl", Text: "curl -s -H \"X-API-Key: YOUR_API_KEY\" \"" + base + "/api/v1/incidents?service=openai\""}},
			Links: []guideLink{{"Every endpoint", "/api/v1/openapi.json"}}},
		{needs: api, Pro: true, Title: "Look after the key", Text: []string{
			"A call over your monthly quota is answered 429. Keep the key out of your code, and revoke it on the API keys page if it leaks.",
		}, Links: []guideLink{{"Open API keys", "/app/keys"}}},
	}

	apiKey := ready(p, keys, nextStep("Let an agent ask instead", "/guides/mcp", ""))

	// ---- badge and embed ----

	badge := ready(p, howto{
		Slug: "badge-embed", Name: "Add a status badge or an embed",
		Problem: "Show your users a service’s status on your own page.",
		Desc:    "Put a live Super Intelligence (AI) service badge in a README or embed a status card on your support page. No key needed.",
		Steps: []guideStep{
			{Title: "Find the slug", Text: []string{
				"The slug is the end of the address of the service’s status page. For OpenAI it is openai. Use yours in the snippets below.",
			}, Links: []guideLink{{"Find your service", "/tools"}, {"The OpenAI status page", "/status/openai"}}},
			{Title: "Add the badge", Text: []string{
				"The badge is a small image with a short name for the service, such as openai, and its status now. The link around it opens the status page.",
				"When the service is down it reads “major outage” in red. A smaller problem reads “degraded” or “partial outage”. It is cached for one minute; a site that keeps its own copy of images may show it later.",
			}, Blocks: []guideBlock{{Label: "Markdown", Text: badgeMarkdown(base)}}},
			{Title: "Embed the card", Text: []string{
				"The card shows the name and the status, and reloads itself every minute. When the service is down it says so, with a coloured dot. A click opens the status page.",
			}, Blocks: []guideBlock{{Label: "HTML", Text: embedHTML(base)}},
				Links: []guideLink{{"See the card", "/embed/openai"}}},
			{Title: "Link the status page", Text: []string{
				"The status page says what is wrong: the status now, what the provider’s official page says, what our checks found and the open incident.",
			}, Blocks: []guideBlock{{Label: "Address", Text: base + "/status/openai"}},
				Links: []guideLink{{"Its RSS feed", "/rss/openai.xml"}}},
		},
	}, nextStep("Tell your own team with an alert", "/guides/first-alert", alerts), nextStep("See every service we watch", "/tools", ""))

	// ---- own calls ----

	report := "curl -s -X POST " + base + account.ReportPath + " \\\n  -H \"Authorization: Bearer $OPENSI_REPORT_TOKEN\" \\\n" +
		"  -H 'Content-Type: application/json' \\\n  -d '{\"status\":200,\"latency_ms\":812,\"error\":\"\"}'"

	included := "Pro includes " + strconv.Itoa(pro.PrivateProbes) + " checks."
	if p.MyServices {
		included = "You find them under “My services”. Pro includes " + strconv.Itoa(pro.Services) + " services, these checks among them."
	}

	ownSteps := []guideStep{
		{needs: checks, Pro: true, Title: "Add a check", Text: []string{
			"Open “Your own calls” and press “Add a check you run”. Give it a name, pick the provider and write the model ID your app calls.",
			"Copy the report token now: it is shown once. Checks you run can call OpenAI-style, Anthropic and Gemini APIs.",
			included,
		}, Links: []guideLink{{"Open your own calls", "/app/checks"}}},
		{needs: checks, Pro: true, Title: "Store two secrets", Text: []string{
			"PROVIDER_API_KEY is your provider key. A separate key with a low spending limit is best. OPENSI_REPORT_TOKEN is the token from the step before.",
			"Your provider key stays with you. The script sends us only the status code, the time the call took and whether it timed out.",
		}, Links: []guideLink{{"How your data is handled", "/privacy"}}},
		{needs: checks, Pro: true, Title: "Run it", Text: []string{
			"Press “Set up” beside the check. Copy the GitHub Action into .github/workflows/opensi-check.yml, or save the script as opensi-check.sh and run it from cron. The Action runs every 10 minutes.",
			"The script makes one call with a one-token answer, then sends the result like this.",
		}, Blocks: []guideBlock{{ID: "report", Label: "What the script sends", Text: report}},
			Links: []guideLink{{"Open the setup", "/app/checks"}}},
		{needs: checks, Pro: true, Title: "Read it beside the official status", Text: []string{
			"The list shows your calls and the provider’s official status side by side. Any answer that is not a success counts as failed.",
			strconv.Itoa(account.FailAlertAfter) + " failures in a row alert your channels once, and again when a call passes.",
		}, Links: []guideLink{{"Add a channel for the alert", "/guides/channels"}, {"What a match and a mismatch mean", "/use-cases/model-teams"}}},
	}

	own := ready(p, howto{
		Slug: "own-calls", Name: "Check your own calls",
		Problem: "See whether your calls fail, or only the provider’s page says something is wrong.",
		Later:   "With Pro, a script you run will report your own calls, and you will see them beside the provider’s official status.",
		Desc:    "Report your own Super Intelligence (AI) API calls from a GitHub Action or cron and see them beside the official status.",
		Steps:   ownSteps,
	}, nextStep("Send the alert to your team’s chat", "/guides/channels", alerts), nextStep("See every service we watch", "/tools", ""))

	return []howto{first, channels, mcp, apiKey, badge, own}
}

// useCases is every use case as this instance can do it.
func (w *Web) useCases(p *Page) []howto {
	base := w.BaseURL
	free := account.LimitsFor(account.Free)
	freeN := strconv.Itoa(free.MaxAlertServices)

	const alerts, api, checks = account.FeatureAlerts, account.FeatureAPI, account.FeatureProbes

	compare := []guideLink{{"What each status means", "/methodology#statuses"}}
	if p.Can(checks) {
		compare = append(compare, guideLink{"Open your own calls", "/app/checks"})
	}

	teams := ready(p, howto{
		Slug: "model-teams", Name: "Teams that build on models",
		Problem: "Your app fails and you need to know whether it is you or the provider.",
		Desc:    "For teams building on Super Intelligence (AI) models: tell whether it is you or the provider, and get alerts in your team’s chat.",
		Steps: []guideStep{
			{Title: "Look at the status page", Text: []string{
				"Each service has a page with what its official status page says, and our own check where we run one.",
			}, Links: []guideLink{{"Is OpenAI down?", "/is-openai-down"}, {"All services", "/tools"}}},
			{needs: alerts, Title: "Get alerts in your team’s chat", Text: []string{
				"Add an alert for each service you call, then add Slack, Discord or Google Chat as a channel. The Free plan covers up to " + freeN + " services.",
			}, Links: []guideLink{{"Add an alert", "/app/alerts#add-alert"}, {"Set up a chat channel", "/guides/channels"}}},
			{needs: checks, later: "Later, with Pro: your own calls beside the official status.", Pro: true, Title: "Put your own calls beside the official status", Text: []string{
				"A script you run calls your provider with your key and reports the status code and the time. The key stays with you.",
			}, Links: []guideLink{{"Check your own calls", "/guides/own-calls"}}},
			{Title: "Is it you or the provider?", Text: []string{
				"Your calls fail and the official status is fine: look at your key, quota, network and region first. The provider may also have a problem it has not posted.",
				"Your calls fail and the official status shows trouble: the two happen at the same time, which fits a problem on their side.",
				"Your calls pass and the official status shows trouble: the problem may not touch your model or your region.",
				"A match or a mismatch is a clue. Neither proves a cause.",
			}, Links: compare},
		},
	}, nextStep("Set up your first alert", "/guides/first-alert", alerts), nextStep("See every service we watch", "/tools", ""))

	onCall := ready(p, howto{
		Slug: "on-call", Name: "Platform and on-call engineers",
		Problem: "You need provider trouble in the tools you already watch, for clouds and models alike.",
		Desc:    "For on-call engineers: clouds beside Super Intelligence (AI) model APIs, with RSS feeds, a JSON API and signed webhooks.",
		Steps: []guideStep{
			{Title: "See clouds next to models", Text: []string{
				"One directory lists Super Intelligence services and what they run on, such as cloud and developer platforms, with their status.",
			}, Links: []guideLink{{catalog.CatInfra.Plural(), "/tools/infra"}, {catalog.CatLLM.Plural(), "/tools/llm-api"}}},
			{Title: "Follow the RSS feeds", Text: []string{
				"One feed has the newest incidents of every Super Intelligence service, without long-running regional events. Each service also has its own, like the second address here.",
			}, Blocks: []guideBlock{{Label: "Feeds", Text: base + "/rss/incidents.xml\n" + base + "/rss/openai.xml"}},
				Links: []guideLink{{"Open the feed", "/rss/incidents.xml"}}},
			{Title: "Read the status as JSON", Text: []string{
				"No key is needed for the status of every service.",
			}, Blocks: []guideBlock{{Label: "curl", Text: curl(base, "/api/v1/status")}},
				Links: []guideLink{{"The API documentation", "/docs/api"}}},
			{needs: alerts, Title: "Receive signed webhooks", Text: []string{
				"Alerts for the services you pick arrive as signed JSON at your own address.",
			}, Links: []guideLink{{"Set up a webhook", "/guides/channels"}}},
			{needs: api, later: "Later: incidents and latency over time, with an API key.", Pro: true, Title: "Read history with a key", Text: []string{
				"A key reads incidents and latency over time.",
			}, Links: []guideLink{{"Use the API with a key", "/guides/api-key"}}},
		},
	}, nextStep("Connect the MCP server", "/guides/mcp", ""))

	support := ready(p, howto{
		Slug: "support", Name: "Support teams",
		Problem: "Customers ask why your product is slow while a service is down. Show them.",
		Desc:    "For support teams: a status page link, badge or embed to show customers while a Super Intelligence (AI) service is down.",
		Steps: []guideStep{
			{Title: "Send the status page", Text: []string{
				"It opens with the answer. While the service is down it says so, with the open incident and what the official status page says.",
			}, Blocks: []guideBlock{{Label: "Address", Text: base + "/status/openai"}},
				Links: []guideLink{{"The OpenAI status page", "/status/openai"}}},
			{Title: "Put a badge on your help page", Text: []string{
				"A small image with the status now. While the service is down it reads “major outage” in red.",
			}, Blocks: []guideBlock{{Label: "Markdown", Text: badgeMarkdown(base)}},
				Links: []guideLink{{"Add a badge or an embed", "/guides/badge-embed"}}},
			{Title: "Or embed a card", Text: []string{
				"A card with the name and the status. While the service is down it shows the outage in words and colour.",
			}, Blocks: []guideBlock{{Label: "HTML", Text: embedHTML(base)}},
				Links: []guideLink{{"See the card", "/embed/openai"}}},
			{needs: alerts, Title: "Hear when a service has trouble", Text: []string{
				"Add an alert for the services your product uses.",
			}, Links: []guideLink{{"Add an alert", "/app/alerts#add-alert"}}},
		},
	}, nextStep("Set up your first alert", "/guides/first-alert", alerts), nextStep("See every service we watch", "/tools", ""))

	// The comparison is linked only while there is something to compare.
	another := []guideLink{{catalog.CatLLM.Plural(), "/tools/llm-api"}}
	if len(w.alternativePaths(p.S)) > 0 {
		another = append(another, guideLink{"Compare two services", "/compare"})
	}

	agents := ready(p, howto{
		Slug: "agents", Name: "Agents and models",
		Problem: "An agent should check a service before it calls it, and pick another when it is down.",
		Desc:    "Let an agent check a Super Intelligence (AI) provider before calling it, using the MCP server, the JSON API or llms.txt.",
		Steps: []guideStep{
			{Title: "Connect the MCP server", Text: []string{
				"No key is needed. This adds it to Claude Code.",
			}, Blocks: []guideBlock{{Label: "Claude Code", Text: "claude mcp add --transport http --scope user opensi " + base + "/mcp"}},
				Links: []guideLink{{"Other clients", "/guides/mcp"}}},
			{Title: "Check before the call", Text: []string{
				"Call get_status with the service, such as openai or claude. The answer says whether it is down and where that comes from. no-data means we cannot tell, not that it is down.",
			}, Links: []guideLink{{"What each status means", "/methodology#statuses"}}},
			{Title: "Pick another when it is down", Text: []string{
				"Call list_services with the category llm-api and take a service whose status is operational. An operational status does not say that the model you need is offered or that your key works.",
			}, Links: another},
			{Title: "Ask in plain words", Text: []string{"Questions your agent can answer with these tools."},
				Blocks: []guideBlock{{Label: "Example questions", Text: "Is Anthropic down? Check before you retry.\nOpenAI is failing. Which model APIs are operational?\nDid OpenRouter have an incident this week?"}},
				Links:  []guideLink{{"The four tools", "/guides/mcp"}}},
			{Title: "Without MCP", Text: []string{
				"Read the status as JSON, with no key. Or read llms.txt, which gives the answer for each service in plain text.",
			}, Blocks: []guideBlock{{Label: "curl", Text: curl(base, "/api/v1/status") + "\n" + curl(base, "/llms.txt")}},
				Links: []guideLink{{"llms.txt", "/llms.txt"}}},
		},
	}, nextStep("Read the status from your own code", "/guides/api-key", ""))

	// The form needs no account, so it comes first where there is one.
	correct := guideStep{Title: "Correct an entry or a status", Text: []string{
		"Open a Data correction issue: the provider, the time in UTC, what this site showed and what your own page showed.",
		"A request or a contribution never changes a status, a ranking or a report. Statuses come only from measurements and official pages.",
	}, Links: []guideLink{{"Data correction", repoCorrect}, {"How to contribute", "/contribute"}}}

	if p.Issues {
		correct.Text[0] = "Report it with our form, which needs no account, or open a Data correction issue on GitHub. Say which provider, the time in UTC, what this site showed and what your own page showed."
		correct.Links = append([]guideLink{{"Report a wrong status", issuePath}}, correct.Links...)
	}

	listed := guideStep{Title: "Ask to be listed", Text: []string{
		"Use the form at the foot of the directory, or the Provider request form on GitHub with the address of your official status page.",
	}, Links: []guideLink{{"Suggest a service", "/tools#suggest"}, {"Provider request", repoRequest}}}
	then := nextStep("Suggest a service", "/tools#suggest", "")

	// Where people add apps by themselves the directory has no such box.
	if p.Track {
		listed.Text = []string{"Use the Provider request form on GitHub, with the address of your official status page."}
		listed.Links = []guideLink{{"Provider request", repoRequest}}
		then = nextStep("Ask to be listed", repoRequest, "")

		if p.Issues {
			listed.Text = []string{"Tell us with our form, which needs no account, or use the Provider request form on GitHub. Give the address of your official status page."}
			listed.Links = append([]guideLink{{"Tell us about it", missingURL("")}}, listed.Links...)
			then = nextStep("Ask to be listed", missingURL(""), "")
		}
	}

	providers := ready(p, howto{
		Slug: "providers", Name: "Model and tool providers",
		Problem: "You want to know how your service is shown here and how to fix what is wrong.",
		Desc:    "For Super Intelligence (AI) model and tool providers: how you are listed, how to correct an entry and how to show a badge.",
		Steps: []guideStep{
			{Title: "How a service is listed", Text: []string{
				"A service is an entry in the public catalog. Its status comes from your official status page, from our checks of your API where we run them, or both. Each page says which.",
			}, Links: []guideLink{{"How we measure", "/methodology"}, {"The directory", "/tools"}}},
			listed,
			correct,
			{Title: "Show your status", Text: []string{
				"The badge and the embed are free and need no key.",
			}, Links: []guideLink{{"Add a badge or an embed", "/guides/badge-embed"}}},
		},
	}, then)

	everyDay := []guideStep{
		{Title: "Ask whether it is down", Text: []string{
			"Each service has a page that answers, with no account.",
		}, Links: []guideLink{{"Is ChatGPT down?", "/is-chatgpt-down"}, {"Is Claude down?", "/is-claude-down"}, {"Is Cursor down?", "/is-cursor-down"}, {"Find another", "/tools"}}},
	}

	if w.Config.Get().Cost.Flags.Crowd {
		everyDay = append(everyDay, guideStep{Title: "Say that it fails for you", Text: []string{
			"On an “is it down” page press “I’m having a problem”. Reports are counted and shown. They never declare an outage on their own.",
		}, Links: []guideLink{{"How we count reports", "/methodology"}}})
	}

	getAlert := "Sign in with your email and pick up to " + freeN + " services. Email alerts on the Free plan come in one mail a day."
	if p.NoAccount() {
		getAlert = "Pick up to " + freeN + " services and press Slack, Discord or Webhook: no account needed. For email you sign in; email alerts on the Free plan come in one mail a day."
	}

	everyDay = append(everyDay, guideStep{needs: alerts, Title: "Get a free alert", Text: []string{
		getAlert,
	}, Links: []guideLink{{"Set up your first alert", "/guides/first-alert"}}})

	people := ready(p, howto{
		Slug: "everyday", Name: "People who use these tools every day", Short: "People who use SI tools every day",
		Problem: "Your assistant stops answering. Is it down for everyone?",
		Desc:    "Check whether a Super Intelligence (AI) app such as ChatGPT, Claude or Cursor is down, and get a free alert.",
		Steps:   everyDay,
	}, nextStep("See every service we watch", "/tools", ""))

	return []howto{teams, onCall, support, agents, providers, people}
}

// coverage is what the site watches, as the index of the guides says it.
const coverage = "OpenSI Health covers Super Intelligence services and what they run on, and the status of other big services beside them."

// howtoKind is one of the two families of pages.
type howtoKind struct {
	Path, Name, Template, Eyebrow, Lead, Desc string
	Items                                     func(*Web, *Page) []howto
}

var useCaseKind = howtoKind{
	Path: "/use-cases", Name: "Use cases", Template: "usecase",
	Lead:  coverage + " Pick who you are. Each page says what to do and where.",
	Desc:  "What you can do with OpenSI Health, a Super Intelligence (AI) status site: for builders, on-call, support, agents and more.",
	Items: (*Web).useCases,
}

var guideKind = howtoKind{
	Path: "/guides", Name: "Guides", Template: "guide",
	Lead:  coverage + " Each guide gives the page to open or the command to run.",
	Desc:  "Step-by-step guides to Super Intelligence (AI) status alerts, team chat, the MCP server, the API, badges and embeds.",
	Items: (*Web).guides,
}

// usable are the pages of a family with a step to do. The others answer at
// their address and are in no list.
func (k howtoKind) usable(w *Web, p *Page) []howto {
	return slices.DeleteFunc(k.Items(w, p), func(h howto) bool { return len(h.Steps) == 0 })
}

// howtoPaths are the pages of each family, for the sitemap.
func (w *Web) howtoPaths() []string {
	p := w.page("", "", "/")

	out := []string{guideKind.Path}

	for _, k := range []howtoKind{useCaseKind, guideKind} {
		for _, h := range k.usable(w, p) {
			out = append(out, k.Path+"/"+h.Slug)
		}
	}

	return out
}

// howtoIndex is /guides: what to do, then who it is for. /use-cases was a list
// of its own and leads here.
func (w *Web) howtoIndex(ctx *gofr.Context) (any, error) {
	return w.public(ctx, "howto|"+guideKind.Path, func() (string, *Page, error) {
		p := w.page(titled(guideKind.Name), guideKind.Desc, guideKind.Path)
		p.Nav = "guides"
		p.crumbs(Crumb{guideKind.Name, guideKind.Path})
		p.D = map[string]any{
			"Name": guideKind.Name, "Lead": guideKind.Lead,
			"Guides": guideKind.usable(w, p), "Uses": useCaseKind.usable(w, p),
		}

		return "howto_index", p, nil
	})
}

// howtoPage is one use case or one guide.
func (w *Web) howtoPage(k howtoKind) gofr.Handler {
	return func(ctx *gofr.Context) (any, error) {
		slug := ctx.PathParam("slug")

		return w.public(ctx, "howto|"+k.Path+"/"+slug, func() (string, *Page, error) {
			path := k.Path + "/" + slug
			p := w.page("", "", path)

			for _, h := range k.Items(w, p) {
				if h.Slug != slug {
					continue
				}

				p.Title, p.Desc = titled(h.Name), h.Desc
				if h.Short != "" {
					p.Title = titled(h.Name, h.Short)
				}
				p.NoIndex = len(h.Steps) == 0
				p.Nav = "guides"
				p.crumbs(Crumb{guideKind.Name, guideKind.Path}, Crumb{h.Name, ""})
				p.D = map[string]any{"H": h, "Path": guideKind.Path, "Kind": guideKind.Name}

				return k.Template, p, nil
			}

			return "", nil, httpx.NotFound("Look for a service, or go to the live status.")
		})
	}
}

func (w *Web) registerHowtos(app *gofr.App) {
	app.GET("/guides", w.howtoIndex)
	app.GET("/use-cases", func(ctx *gofr.Context) (any, error) { return w.moved(ctx, guideKind.Path) })

	for _, k := range []howtoKind{useCaseKind, guideKind} {
		app.GET(k.Path+"/{slug}", w.howtoPage(k))
	}
}

// mcpProblem is the guide's one line. Where people can have their own website
// watched (SITES_PRIVATE), that is what most of them come for.
func mcpProblem(own bool) string {
	if own {
		return "Let the SI app you use watch your website, and ask whether a service is down before it blames your code."
	}

	return "Let your coding agent ask whether a service is down before it blames your code."
}
