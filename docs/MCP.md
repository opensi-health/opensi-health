# MCP server

OpenSI Health answers coding agents over the
[Model Context Protocol](https://modelcontextprotocol.io) at `/mcp`, so an
agent that hits a provider error can ask "is Anthropic down?" before it
blames your code. That is free, needs no account and no key, and only reads.
An instance can also let the same address watch a website or API of your own
and tell you when it stops answering. That is off by default
(`SITES_PRIVATE=on` turns it on): see [Your own services](#your-own-services).

The answers are the site's own sentences, made by the same functions as the
pages (`internal/web/agent.go`). Each one says where it comes from: the
provider's official status page, our own checks of its API, or both. A check
that an API endpoint answers is called an endpoint check and never a model
call.

## Add it

[opensi.health/ai](https://opensi.health/ai) asks which app you use and shows its
one step. Claude, Cursor (now Grok Build), VS Code, Kiro and Goose open with the
address filled in, and the app asks before it adds anything.

Or run one line:

```sh
# Claude Code
claude mcp add --transport http --scope user opensi https://opensi.health/mcp
# Codex
codex mcp add opensi --url https://opensi.health/mcp
# Gemini CLI
gemini mcp add --transport http --scope user opensi https://opensi.health/mcp
```

Or write the setting yourself.

**Cursor** (`~/.cursor/mcp.json`, or `.cursor/mcp.json` in a project):

```json
{
  "mcpServers": {
    "opensi": {
      "url": "https://opensi.health/mcp"
    }
  }
}
```

**VS Code** (`.vscode/mcp.json`):

```json
{
  "servers": {
    "opensi": {
      "type": "http",
      "url": "https://opensi.health/mcp"
    }
  }
}
```

A self-hosted instance answers at its own `BASE_URL` followed by `/mcp`.

## Tools

| Tool | Arguments | Answers |
|---|---|---|
| `list_services` | `problems_only` (boolean), `category` | Every service with a status right now and a link to its page, and its answer to "is it down?" with where that comes from. A service whose official status page reports no problem has only its name, category, status and link. `problems_only` keeps only what is degraded or down. |
| `get_status` | `service` (required): a slug or a name such as `claude`, `openai`, `chatgpt`, `openrouter`, `cursor` | The answer; what the official status page says; what our own checks found and whether they are endpoint checks or real calls; whether the two agree; any open incident; the page addresses. |
| `get_incidents` | `service`, `since` (RFC 3339 or `YYYY-MM-DD`, default 7 days ago, at most 90), `limit` (1 to 50, default 10) | Incidents newest first, each with its start, its end, and whether it came from the official status page or from our own checks (with how many minutes before the official page, when we were first). |
| `get_impact` | `provider` (required): a slug or a name such as `aws` or `Cloudflare` | Which services use or can use the provider, each by a published quote with its source and claim (`vendor_named_it` or `uses`; nothing of a service’s own trouble is said unless its notice names the provider), the words its page shows at `/affected-by/{slug}`, and what the provider itself uses. `can_use_only` marks a link whose source shows only that the service can use the provider; `note` is our own sentence beside the quote. |

Each result carries the text an agent reads and the same facts as
`structuredContent`.

### Your own services

For people who run their own instance. These tools, and the sign-in they
ask for, are there only with `SITES_PRIVATE=on`, which is off by
default. Say "watch myapp.com and tell me when it
breaks".

| Tool | Arguments | Does |
|---|---|---|
| `watch` | `address` (required), `name`, `uses` (names such as `openai`, `vercel`) | Watches a public https address and says what the first check saw and where the alerts go. Asked again for the same address, it updates it, or starts it again when it was paused. |
| `my_services` | none | What you watch, how each is doing now, what the services it uses report, and where the alerts go. |
| `stop_watching` | One of `project` (its address or name), `service` (one with an alert) or `place` (its number in `my_alerts`) | Pauses it. Nothing is deleted; `watch`, `alert_me` or `add_alert_place` starts it again. A paused email address is not started by `add_alert_place`: start it on our site. |
| `send_test_alert` | none | Sends a test to every place your alerts go. |
| `alert_me` | `services` (required): names such as `claude`, `openai`; `only_serious` (boolean) | Alerts about services we track, within your plan's number of services. Says where they go and whether they would arrive. |
| `add_alert_place` | `address` (required), `code`, `name` | Slack, Discord and Google Chat incoming webhooks get a test and are ready. Another https address is posted a six-digit `code`, and is added when you call again with it within 15 minutes. |
| `my_alerts` | none | The alerts, the places with how the last message there went, and whether an outage would reach you. |

The first call to one of them is answered `401`, with the address of our
sign-in in `WWW-Authenticate`. The app opens it in your browser, you sign in
and press Allow, and it goes on by itself. The connected apps are listed under
Services on your dashboard, each with a Disconnect button. An app that was connected before there were tools
for alerts is answered `403` with `insufficient_scope` when it calls one: it asks
you to press Allow again.

### An account for an agent alone

With `AGENT_SIGNUP=on` there is one tool more, for an agent that has nobody to
sign in, such as a scheduled job. It is off by default.

| Tool | Arguments | Does |
|---|---|---|
| `create_account` | `name` (required): what the agent is, such as `Claude Code` | Opens a free account and answers with its key, a claim link and the day the account ends if it is not used. |

The key works for `alert_me`, `add_alert_place`, `my_alerts`, `stop_watching`
and `send_test_alert`: as the header `Authorization: Bearer <key>`, or as the
argument `account_key` in a client that can't change its headers. The account
has the alerts of the Free plan, up to 3 places, and sends no email. A person
who opens the claim link and signs in takes it over; email and websites of
their own come with that. An account nobody takes over ends when it is not
used. Its limits are at `/docs/api#agents`.

## Try it with curl

```sh
curl -s https://opensi.health/mcp -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_status","arguments":{"service":"claude"}}}'
```

## How it works

- Streamable HTTP, stateless: each JSON-RPC message is one `POST /mcp` and
  each answer one `application/json` body. A notification is answered `202`
  with no body. There are no sessions and no server-sent events, so `GET` and
  `DELETE` are answered `405` (a browser that opens the address is told how to
  add the server).
- Protocol revisions `2025-11-25`, `2025-06-18` and `2025-03-26`.
- What needs no sign-in reads the engine's snapshot, as the pages do: no
  database query, no call to a provider, nothing written. Incidents are the open ones and those of
  the last 90 days.
- The sign-in is OAuth 2.1: `/.well-known/oauth-protected-resource`,
  `/.well-known/oauth-authorization-server`, registration by the client itself
  (RFC 7591), authorization code with PKCE (S256), and tokens that are replaced
  at each renewal. An app without it can still use what needs no account.
- 60 messages a minute per IP, and 60 per person about their own services. A request from another site's web page
  (an `Origin` that is not ours) is refused.
- Batches are refused; send one message per request.

The promises it keeps are I14 to I16, P3 and P4 in [INVARIANTS.md](INVARIANTS.md).
