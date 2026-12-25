// Package mcp is the Model Context Protocol server at /mcp: an app asks "is
// Claude down?" and gets the answer the site gives, in the site's own words.
// A person who signs in can also have their own website watched (mine.go).
//
// It speaks the Streamable HTTP transport in its stateless form: every
// JSON-RPC message is one POST, and every answer is one application/json
// body. There are no sessions and no server-sent events, so GET and DELETE
// are answered 405, as the transport allows.
//
// The promises, each pinned by a test in this package (see docs/INVARIANTS.md):
//
//  1. Without a sign-in it only reads. Those tools read the engine's
//     snapshot: they write nothing, call no provider and reach no database,
//     and each says so in its annotations. The tools of a person's own
//     projects answer 401 without a token, act for that person alone, and
//     delete nothing.
//  2. It says where an answer comes from in the words the pages use: the
//     official status page is named as such, and a check that an API
//     endpoint answers is never called a model call.
//  3. A bad request gets a JSON-RPC error, a bad argument gets a tool error
//     the agent can read, and neither ever reaches a 5xx.
//  4. Its words follow the site's wording rule.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/web"
)

// Path is where the server answers.
const Path = "/mcp"

// Versions are the protocol revisions this server speaks, newest first. All
// of them define the Streamable HTTP transport.
var Versions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

// Deps wire the server. Engine is the only one required; the rest have
// defaults that do nothing surprising.
type Deps struct {
	Engine  *engine.Engine
	Now     func() time.Time
	BaseURL string
	// Version is the server version reported to clients.
	Version string
	// Limit is the per-IP limiter. The default is 60 messages a minute, as
	// for GET /api/v1/status: an agent's session is a handful of them.
	Limit *httpx.Limiter
	// Account, when set, is the person's own projects.
	Account Account
	Errorf  func(format string, args ...any)
	// PerPerson is the limit of one person's calls about their projects.
	PerPerson *httpx.Limiter
}

// Server holds the handlers.
type Server struct{ Deps }

// New builds the server.
func New(d Deps) *Server {
	if d.Now == nil {
		d.Now = time.Now
	}

	if d.Version == "" {
		d.Version = "dev"
	}

	if d.Limit == nil {
		d.Limit = httpx.NewLimiter(60, time.Minute)
	}

	if d.PerPerson == nil {
		d.PerPerson = httpx.NewLimiter(60, time.Minute)
	}

	return &Server{d}
}

// Register adds the routes. The middleware must keep the raw body of Path
// (httpx.Options.RawBody).
func (s *Server) Register(app *gofr.App) {
	app.POST(Path, s.Post)
	app.GET(Path, s.NotHere)
	app.DELETE(Path, s.NotHere)
}

// JSON-RPC error codes.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeNoMethod       = -32601
	codeInvalidParams  = -32602
)

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	// A client's answer to a request of ours carries one of these. This
	// server sends no requests, so such a message is acknowledged and dropped.
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

type reply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

var null = json.RawMessage("null")

// answer writes one JSON-RPC message with an HTTP status.
func answer(ex *httpx.Exchange, code int, r reply) (any, error) {
	r.JSONRPC = "2.0"
	if len(r.ID) == 0 {
		r.ID = null
	}

	b, err := json.Marshal(r)
	if err != nil {
		code, b = http.StatusInternalServerError, []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32603,"message":"internal error"}}`)
	}

	ex.SetStatus(code)
	ex.SetHeader("Cache-Control", "no-store")

	return httpx.Bytes("application/json", b), nil
}

func fail(ex *httpx.Exchange, code int, id json.RawMessage, rpc int, msg string) (any, error) {
	return answer(ex, code, reply{ID: id, Error: &rpcError{Code: rpc, Message: msg}})
}

// Post answers one JSON-RPC message.
func (s *Server) Post(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	// A browser page on another site must not drive this endpoint. Agents
	// send no Origin; our own pages are welcome.
	if !ex.SameOrigin(s.BaseURL) {
		return fail(ex, http.StatusForbidden, nil, codeInvalidRequest, "requests from other web origins are not accepted")
	}

	if !s.Limit.AllowFrom(ex.IP) {
		return fail(ex, http.StatusTooManyRequests, nil, codeInvalidRequest, "rate limit exceeded: 60 messages a minute")
	}

	body := bytes.TrimSpace(ex.Body)
	if len(body) > 0 && body[0] == '[' {
		return fail(ex, http.StatusBadRequest, nil, codeInvalidRequest, "send one JSON-RPC message per request; batches are not supported")
	}

	var m message
	if err := json.Unmarshal(body, &m); err != nil {
		return fail(ex, http.StatusBadRequest, nil, codeParse, "the body is not a JSON-RPC message")
	}

	if m.JSONRPC != "2.0" {
		return fail(ex, http.StatusBadRequest, m.ID, codeInvalidRequest, `"jsonrpc" must be "2.0"`)
	}

	// A notification, or a client's answer: nothing to say back.
	if len(m.ID) == 0 || bytes.Equal(m.ID, null) {
		if m.Method == "" && m.Result == nil && m.Error == nil {
			return fail(ex, http.StatusBadRequest, nil, codeInvalidRequest, "a message needs a method")
		}

		ex.SetStatus(http.StatusAccepted)

		return httpx.Bytes("application/json", nil), nil
	}

	if m.Method == "" {
		ex.SetStatus(http.StatusAccepted)

		return httpx.Bytes("application/json", nil), nil
	}

	result, rerr := s.call(ctx, m)
	if errors.Is(rerr, errSignIn) {
		// The one answer that makes an app offer its Connect button. It has
		// to be the HTTP status: an error inside a 200 is only read aloud.
		s.challenge(ex)

		return answer(ex, http.StatusUnauthorized, reply{ID: m.ID, Result: signInResult(ex.ResponseHeader("WWW-Authenticate"))})
	}

	var rpc *rpcError
	if errors.As(rerr, &rpc) {
		return answer(ex, http.StatusOK, reply{ID: m.ID, Error: rpc})
	}

	if m.Method == "initialize" {
		if v, ok := result.(initResult); ok {
			ex.SetHeader("MCP-Protocol-Version", v.ProtocolVersion)
		}
	}

	return answer(ex, http.StatusOK, reply{ID: m.ID, Result: result})
}

// NotHere answers GET and DELETE: this server keeps no stream and no
// session. A person who opens the address in a browser is told how to use it.
func (s *Server) NotHere(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	ex.SetStatus(http.StatusMethodNotAllowed)
	ex.SetHeader("Allow", "POST")

	how := Howto(s.BaseURL)
	if s.ownOn() {
		how += "\nTo have your own website watched, ask for it: \"watch myapp.com and tell me when it breaks\". Your assistant then asks you to sign in once.\n"
	}

	return httpx.Bytes("text/plain; charset=utf-8", []byte(how)), nil
}

// Howto is the plain-text note a browser is shown at /mcp.
func Howto(base string) string {
	return "This is the MCP server of OpenSI Health: live status of model APIs, gateways and tools, for coding agents.\n\n" +
		"It answers POST requests with JSON-RPC (Streamable HTTP). To add it to Claude, ChatGPT, Cursor, VS Code, Codex or another app, open " + base + web.AIPath + "\n" +
		"In Claude Code:\n\n" +
		"  claude mcp add --transport http --scope user opensi " + base + Path + "\n\n" +
		"Tools: list_services, get_status, get_incidents, get_impact. They only read and need no account.\n"
}

type initResult struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities"`
	ServerInfo      map[string]any `json:"serverInfo"`
	Instructions    string         `json:"instructions,omitempty"`
}

// instructions is what an agent is told about the server as a whole.
const instructions = "OpenSI Health reports the live status of model APIs, gateways, inference platforms and apps. " +
	"Each answer says where it comes from: the provider's official status page, our own checks of its API, or both. " +
	"An endpoint check only shows that the API answers; it is not a model call. " +
	"Use get_status before blaming your own code for a provider error, list_services with problems_only to see what is down, " +
	"get_incidents for what happened recently, and get_impact for who uses a provider."

// ownInstructions is added where people can have their own projects watched.
const ownInstructions = " When the user names a website or an API of their own (\"watch myapp.com\"), call watch: we check it and email them when it " +
	"stops answering. my_services says how their projects do beside what the services they use report. These need the user to sign in once; the others need nothing. " +
	"This connection cannot write to the user first: alerts reach them by email, or by Slack, Discord, Google Chat or a webhook they connect on the website."

func (s *Server) instructions() string {
	if s.ownOn() {
		return instructions + ownInstructions
	}

	return instructions
}

func (s *Server) call(ctx context.Context, m message) (any, error) {
	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}

		if len(m.Params) > 0 {
			if err := json.Unmarshal(m.Params, &p); err != nil {
				return nil, &rpcError{codeInvalidParams, "initialize params are not an object"}
			}
		}

		version := Versions[0]

		for _, v := range Versions {
			if v == p.ProtocolVersion {
				version = v
			}
		}

		return initResult{
			ProtocolVersion: version,
			Capabilities:    map[string]any{"tools": map[string]any{"listChanged": false}},
			ServerInfo:      map[string]any{"name": "opensi-health", "title": "OpenSI Health", "version": s.Version},
			Instructions:    s.instructions(),
		}, nil
	case "ping":
		return struct{}{}, nil
	case "tools/list":
		return map[string]any{"tools": s.tools()}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}

		if err := json.Unmarshal(m.Params, &p); err != nil || p.Name == "" {
			return nil, &rpcError{codeInvalidParams, "tools/call needs a tool name"}
		}

		if own, ok := ownHandlers[p.Name]; ok && s.ownOn() {
			who, err := s.Account.AppSession(ctx, bearer(httpx.From(ctx)))
			if errors.Is(err, account.ErrNoApp) {
				return nil, errSignIn
			}

			if err != nil {
				return s.said(err), nil
			}

			if !s.PerPerson.Allow(strconv.FormatUint(who.UserID, 10)) {
				return toolError("That is a lot of calls in a minute. Please wait a little."), nil
			}

			return own(s, ctx, who, p.Arguments), nil
		}

		run, ok := handlers[p.Name]
		if !ok {
			return nil, &rpcError{codeInvalidParams, "unknown tool " + p.Name + "; call tools/list"}
		}

		return run(s, p.Arguments), nil
	}

	return nil, &rpcError{codeNoMethod, "method not found: " + m.Method}
}
