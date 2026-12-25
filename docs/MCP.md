# MCP server

OpenSI Health answers coding agents over the
[Model Context Protocol](https://modelcontextprotocol.io) at `/mcp`, so an
agent that hits a provider error can ask "is Anthropic down?" before it
blames your code. It is free, needs no account and no key, and only reads.

The answers are the site's own sentences, made by the same functions as the
pages (`internal/web/agent.go`). Each one says where it comes from: the
provider's official status page, our own checks of its API, or both. A check
that an API endpoint answers is called an endpoint check and never a model
call.

## Add it

[opensi.health/guides/mcp](https://opensi.health/guides/mcp) has a button for
Claude, Cursor (now Grok Build), VS Code and Kiro. Each opens the app with the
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
| `list_services` | `problems_only` (boolean), `category` | Every service with a status right now, its answer to "is it down?" and where that comes from. `problems_only` keeps only what is degraded or down. |
| `get_status` | `service` (required): a slug or a name such as `claude`, `openai`, `chatgpt`, `openrouter`, `cursor` | The answer; what the official status page says; what our own checks found and whether they are endpoint checks or real calls; whether the two agree; any open incident; the page addresses. |
| `get_incidents` | `service`, `since` (RFC 3339 or `YYYY-MM-DD`, default 7 days ago, at most 90), `limit` (1 to 50, default 10) | Incidents newest first, each with its start, its end, and whether it came from the official status page or from our own checks (with how many minutes before the official page, when we were first). |
| `get_impact` | `provider` (required): a slug or a name such as `aws` or `Cloudflare` | Which services use or can use the provider, each by a published quote with its source and claim (`vendor_named_it` or `uses`; nothing of a service’s own trouble is said unless its notice names the provider), the words its page shows at `/affected-by/{slug}`, and what the provider itself uses. `can_use_only` marks a link whose source shows only that the service can use the provider; `note` is our own sentence beside the quote. |

Each result carries the text an agent reads and the same facts as
`structuredContent`.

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
- It reads the engine's snapshot, as the pages do: no database query, no call
  to a provider, nothing written. Incidents are the open ones and those of
  the last 90 days.
- 60 messages a minute per IP. A request from another site's web page
  (an `Origin` that is not ours) is refused.
- Batches are refused; send one message per request.

The promises it keeps are I14 to I16 in [INVARIANTS.md](INVARIANTS.md).
