package kit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

func TestCut(t *testing.T) {
	cases := map[string]bool{
		`{"choices":[{"delta":{"reasoning":"The user"},"finish_reason":"length"}]}`: true,
		`{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`:             true,
		`{"candidates":[{"finishReason": "MAX_TOKENS"}]}`:                           true,
		`{"stopReason":"max_tokens"}`:                                               true,
		`{"choices":[{"delta":{"content":"OK"},"finish_reason":"stop"}]}`:           false,
		`{"choices":[{"delta":{"content":"the length of"},"finish_reason":null}]}`:  false,
		``: false,
	}

	for frame, want := range cases {
		if got := Cut([]byte(frame)); got != want {
			t.Errorf("Cut(%s) = %v, want %v", frame, got, want)
		}
	}
}

func TestVerdict(t *testing.T) {
	boom := errors.New("connection reset")

	cases := []struct {
		name string
		text string
		err  error
		cut  bool
		want probe.ErrClass
	}{
		{name: "answered", text: "OK", want: probe.OK},
		{name: "answered then cut", text: "OK", cut: true, want: probe.OK},
		{name: "answered then error", text: "OK.", err: boom, want: probe.OK},
		{name: "wrong answer", text: "Sure!", want: probe.BadResponse},
		{name: "wrong answer cut short", text: "Sure", cut: true, want: probe.BadResponse},
		{name: "nothing at all", want: probe.BadResponse},
		{name: "only reasoning, stopped at the limit", cut: true, want: probe.Inconclusive},
		{name: "error before any text", err: boom, cut: true, want: probe.Network},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Verdict(context.Background(), tc.text, tc.err, tc.cut); got != tc.want {
				t.Errorf("Verdict = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestInconclusiveIsNotCountedAgainstTheProvider(t *testing.T) {
	if !probe.Inconclusive.Ours() {
		t.Error("an inconclusive probe must be left out of success rates")
	}

	if probe.BadResponse.Ours() || probe.ServerError.Ours() || probe.Timeout.Ours() {
		t.Error("a real failure must still count")
	}
}

// clock moves one millisecond per reading, so durations are never zero.
func clock() func() time.Time {
	var n atomic.Int64

	base := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	return func() time.Time { return base.Add(time.Duration(n.Add(1)) * time.Millisecond) }
}

func deps(env map[string]string) probe.Deps {
	return probe.Deps{Client: probe.NewClient(nil), Getenv: func(k string) string { return env[k] }, Now: clock()}
}

func get(target string) Build {
	return func(ctx context.Context) (*http.Request, error) { return Request(ctx, http.MethodGet, target, nil) }
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBaseAndRefuse(t *testing.T) {
	d := deps(map[string]string{"AZURE_BASE": " https://x.openai.azure.com/ "})

	tests := []struct {
		m    catalog.Monitor
		want string
	}{
		{catalog.Monitor{BaseURL: "https://api.acme.test/v1/"}, "https://api.acme.test/v1"},
		{catalog.Monitor{BaseEnv: "AZURE_BASE"}, "https://x.openai.azure.com"},
		{catalog.Monitor{BaseURL: "https://fixed.test", BaseEnv: "AZURE_BASE"}, "https://fixed.test"}, // the catalog wins
		{catalog.Monitor{BaseEnv: "UNSET"}, ""},
		{catalog.Monitor{}, ""},
	}

	for _, tc := range tests {
		if got := Base(d, &tc.m); got != tc.want {
			t.Errorf("Base(%+v) = %q, want %q", tc.m, got, tc.want)
		}
	}

	// A missing key is an auth error of ours, stamped like any result, and
	// no request is made (there is no server here to make one to).
	r := Refuse(d, &catalog.Monitor{ID: 9})
	if r.Class != probe.AuthError || !r.Class.Ours() || r.MonitorID != 9 || r.HTTP != 0 || r.Total <= 0 || r.At.Location() != time.UTC {
		t.Errorf("Refuse = %+v", r)
	}
}

func TestRequest(t *testing.T) {
	req, err := Request(context.Background(), http.MethodGet, "https://api.test/v1/models", nil)
	if err != nil || req.Header.Get("User-Agent") != UserAgent || req.Header.Get("Content-Type") != "" || req.Body != nil {
		t.Fatalf("GET: %v %v", req, err)
	}

	req, err = Request(context.Background(), http.MethodPost, "https://api.test/v1/chat", []byte(`{}`))
	if err != nil || req.Header.Get("Content-Type") != "application/json" || req.ContentLength != 2 {
		t.Fatalf("POST: %v %v", req, err)
	}

	if _, err := Request(context.Background(), http.MethodGet, "://no-scheme", nil); err == nil {
		t.Error("a URL that does not parse must be an error")
	}
}

func TestInferStatus(t *testing.T) {
	for code, want := range map[int]probe.ErrClass{
		200: probe.OK, 400: probe.Inconclusive, 404: probe.Inconclusive, 422: probe.Inconclusive,
		401: probe.AuthError, 402: probe.AuthError, 403: probe.AuthError, 429: probe.RateLimited, 408: probe.Timeout,
		500: probe.ServerError, 503: probe.ServerError, 504: probe.Timeout,
		302: probe.BadResponse, // not a refusal of our request: a 3xx on an API call is the provider's
	} {
		if got := InferStatus(code); got != want {
			t.Errorf("InferStatus(%d) = %s, want %s", code, got, want)
		}
	}
}

func TestFetchClassesWhatCanGoWrong(t *testing.T) {
	m := &catalog.Monitor{ID: 5}

	plain := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}

	// Says 100 bytes are coming, sends 5 and hangs up.
	truncated := func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}

		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nhello")
		_ = buf.Flush()
		_ = conn.Close()
	}

	tests := []struct {
		name     string
		handler  http.HandlerFunc
		limit    int64
		want     probe.ErrClass
		http     uint16
		body     string
		nilReply bool
	}{
		{name: "200", handler: plain(200, "hello"), limit: 64, want: probe.OK, http: 200, body: "hello"},
		{name: "the body is read up to the limit, no further", handler: plain(200, "hello world"), limit: 5, want: probe.OK, http: 200, body: "hello"},
		{name: "401 is ours", handler: plain(401, "no"), limit: 64, want: probe.AuthError, http: 401, body: "no"},
		{name: "403 is ours", handler: plain(403, ""), limit: 64, want: probe.AuthError, http: 403},
		{name: "429 is ours", handler: plain(429, ""), limit: 64, want: probe.RateLimited, http: 429},
		{name: "500", handler: plain(500, "boom"), limit: 64, want: probe.ServerError, http: 500, body: "boom"},
		{name: "404", handler: plain(404, ""), limit: 64, want: probe.BadResponse, http: 404},
		{name: "a body cut short is a network failure, with the status kept", handler: truncated, limit: 64, want: probe.Network, http: 200, nilReply: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			r, body := Fetch(context.Background(), deps(nil), m, get(srv.URL), tc.limit)

			if r.Class != tc.want || r.HTTP != tc.http || string(body) != tc.body || (tc.nilReply && body != nil) {
				t.Errorf("class %s http %d body %q (nil %v); want %s %d %q", r.Class, r.HTTP, body, body == nil, tc.want, tc.http, tc.body)
			}

			if r.MonitorID != 5 || r.Total <= 0 || r.At.IsZero() {
				t.Errorf("result not stamped: %+v", r)
			}
		})
	}
}

func TestFetchWithoutAReply(t *testing.T) {
	m := &catalog.Monitor{ID: 5}

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	defer untrusted.Close()

	hung := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer hung.Close()

	dns := deps(nil)
	dns.Client = probe.NewClient(roundTrip(func(r *http.Request) (*http.Response, error) {
		return nil, &net.DNSError{Err: "no such host", Name: r.URL.Hostname(), IsNotFound: true}
	}))

	short, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()

	tests := []struct {
		name  string
		ctx   context.Context
		d     probe.Deps
		build Build
		want  probe.ErrClass
	}{
		{"nothing is listening", context.Background(), deps(nil), get(closed.URL), probe.Network},
		{"the name does not resolve", context.Background(), dns, get("https://nowhere.test/"), probe.Network},
		{"a certificate we do not trust", context.Background(), deps(nil), get(untrusted.URL), probe.Network},
		{"no answer before the deadline", short, deps(nil), get(hung.URL), probe.Timeout},
		{"the request could not be built", context.Background(), deps(nil), get("://bad"), probe.BadResponse},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, body := Fetch(tc.ctx, tc.d, m, tc.build, 64)
			if r.Class != tc.want || r.HTTP != 0 || body != nil {
				t.Errorf("class %s http %d body %q; want %s with no reply", r.Class, r.HTTP, body, tc.want)
			}

			// Live is Fetch judged by status alone.
			if l := Live(tc.ctx, tc.d, m, tc.build); l.Class != tc.want {
				t.Errorf("Live = %s, want %s", l.Class, tc.want)
			}
		})
	}
}

// chunk is a minimal stream frame: {"t":"text"} or {"finish_reason":"length"}.
func chunk(data []byte) string {
	var c struct {
		T string `json:"t"`
	}

	_ = json.Unmarshal(data, &c)

	return c.T
}

func TestInferOverServerSentEvents(t *testing.T) {
	m := &catalog.Monitor{ID: 5}

	stream := func(code int, frames ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(code)

			for _, f := range frames {
				_, _ = io.WriteString(w, f+"\n\n")
				w.(http.Flusher).Flush()
			}
		}
	}

	// Sends half a frame and drops the connection.
	dropped := func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}

		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
		_, _ = buf.WriteString("14\r\ndata: {\"t\":\"Sure\"}\n\n\r\n8\r\ndata: {")
		_ = buf.Flush()
		_ = conn.Close()
	}

	// Answers, then keeps the stream open: the probe must not wait for it.
	lingering := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "data: {\"t\":\"OK\"}\n\ndata: [DONE]\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}

	// Sends the headers and one frame of thinking, then nothing.
	stalled := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "data: {\"reasoning\":\"hmm\"}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}

	tests := []struct {
		name      string
		handler   http.HandlerFunc
		deadline  time.Duration
		want      probe.ErrClass
		http      uint16
		ttft      bool
		tokensIn  int
		tokensOut int
	}{
		{name: "the expected reply", handler: stream(200, `data: {"t":"OK"}`, `data: [DONE]`), want: probe.OK, http: 200, ttft: true, tokensIn: probe.PromptCeiling, tokensOut: probe.MaxTokens},
		{name: "the reply split across two frames", handler: stream(200, `data: {"role":"assistant"}`, `data: {"t":"O"}`, `data: {"t":"K"}`), want: probe.OK, http: 200, ttft: true, tokensIn: probe.PromptCeiling, tokensOut: probe.MaxTokens},
		{name: "a different reply", handler: stream(200, `data: {"t":"Sure!"}`, `data: [DONE]`), want: probe.BadResponse, http: 200, ttft: true, tokensIn: probe.PromptCeiling, tokensOut: probe.MaxTokens},
		{name: "a 200 with nothing in it", handler: stream(200), want: probe.BadResponse, http: 200, tokensIn: probe.PromptCeiling, tokensOut: probe.MaxTokens},
		{name: "garbage instead of events", handler: stream(200, `<html>Bad gateway</html>`), want: probe.BadResponse, http: 200, tokensIn: probe.PromptCeiling, tokensOut: probe.MaxTokens},
		{name: "only reasoning, stopped at our limit", handler: stream(200, `data: {"reasoning":"The user"}`, `data: {"finish_reason":"length"}`), want: probe.Inconclusive, http: 200, tokensIn: probe.PromptCeiling, tokensOut: probe.MaxTokens},
		{name: "visible text, stopped at our limit, still wrong", handler: stream(200, `data: {"t":"Sur"}`, `data: {"finish_reason":"length"}`), want: probe.BadResponse, http: 200, ttft: true, tokensIn: probe.PromptCeiling, tokensOut: probe.MaxTokens},
		{name: "the connection dropped mid-frame", handler: dropped, want: probe.Network, http: 200, ttft: true, tokensIn: probe.PromptCeiling, tokensOut: probe.MaxTokens},
		{name: "the stream stalled until the deadline", handler: stalled, deadline: 80 * time.Millisecond, want: probe.Timeout, http: 200, tokensIn: probe.PromptCeiling, tokensOut: probe.MaxTokens},
		{name: "an answer is not held up by a stream left open", handler: lingering, deadline: 5 * time.Second, want: probe.OK, http: 200, ttft: true, tokensIn: probe.PromptCeiling, tokensOut: probe.MaxTokens},
		{name: "the provider says what it used", handler: stream(200, `data: {"t":"OK"}`, `data: {"usage":{"prompt_tokens":17,"completion_tokens":90}}`, `data: [DONE]`), want: probe.OK, http: 200, ttft: true, tokensIn: 17, tokensOut: 90},
		{name: "429 before the stream", handler: stream(429, `{"error":"slow down"}`), want: probe.RateLimited, http: 429},
		{name: "403 before the stream", handler: stream(403), want: probe.AuthError, http: 403},
		{name: "a refused request is not an outage", handler: stream(400, `{"error":"max_tokens too small"}`), want: probe.Inconclusive, http: 400},
		{name: "503", handler: stream(503), want: probe.ServerError, http: 503},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			ctx := context.Background()

			if tc.deadline > 0 {
				var cancel context.CancelFunc

				ctx, cancel = context.WithTimeout(ctx, tc.deadline)
				defer cancel()
			}

			began := time.Now()

			r := Infer(ctx, deps(nil), m, func(ctx context.Context) (*http.Request, error) {
				return Request(ctx, http.MethodPost, srv.URL, []byte(`{}`))
			}, chunk)

			if r.Class != tc.want || r.HTTP != tc.http || (r.TTFT > 0) != tc.ttft || r.TokensOut != tc.tokensOut {
				t.Errorf("class %s http %d ttft %s tokens out %d; want %s %d ttft=%v %d",
					r.Class, r.HTTP, r.TTFT, r.TokensOut, tc.want, tc.http, tc.ttft, tc.tokensOut)
			}

			if r.TokensIn != tc.tokensIn || r.TTFT > r.Total {
				t.Errorf("tokens in %d, ttft %s of total %s", r.TokensIn, r.TTFT, r.Total)
			}

			if tc.deadline >= time.Second && time.Since(began) > tc.deadline/2 {
				t.Errorf("the probe took %s: it waited for the provider to close the stream", time.Since(began))
			}
		})
	}
}

func TestInferWithoutAReply(t *testing.T) {
	m := &catalog.Monitor{ID: 5}

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	r := Infer(context.Background(), deps(nil), m, func(ctx context.Context) (*http.Request, error) {
		return Request(ctx, http.MethodPost, closed.URL, []byte(`{}`))
	}, chunk)

	// No call was made, so no tokens are charged to the budget.
	if r.Class != probe.Network || r.HTTP != 0 || r.TokensIn != 0 || r.TokensOut != 0 {
		t.Errorf("unreachable: %+v", r)
	}

	r = Infer(context.Background(), deps(nil), m, func(ctx context.Context) (*http.Request, error) {
		return Request(ctx, http.MethodPost, "://bad", nil)
	}, chunk)

	if r.Class != probe.BadResponse || r.TokensIn != 0 {
		t.Errorf("unbuildable request: %+v", r)
	}

	// A context that has already ended: a timeout only if it was a deadline.
	gone, cancel := context.WithCancel(context.Background())
	cancel()

	if got := Classify(gone, context.Canceled); got != probe.Network {
		t.Errorf("a cancelled probe = %s", got)
	}

	late, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	// A deadline that fired mid-body can surface as a plain read error.
	if got := Classify(late, io.ErrUnexpectedEOF); got != probe.Timeout {
		t.Errorf("a read error after the deadline = %s, want timeout", got)
	}
}

// The statuses below are the ones a live deployment stored: every inference
// call through an OpenRouter key without credit answered HTTP 402 (17,584
// rows in a day). The bodies were not stored; the ones here are the shapes
// each vendor documents, and they are marked unverified in DECISIONS-catalog.
func TestARefusalAboutOurAccountIsOursAndNeverInconclusive(t *testing.T) {
	m := &catalog.Monitor{ID: 9}

	reply := func(code int, kind, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", kind)
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}

	const sse, js = "text/event-stream", "application/json"

	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    probe.ErrClass
		http    uint16
	}{
		{"402 with no body, as stored", reply(402, js, ``), probe.AuthError, 402},
		{"OpenRouter 402 insufficient credits", reply(402, js, `{"error":{"code":402,"message":"Insufficient credits. Add more using https://openrouter.ai/settings/credits"}}`), probe.AuthError, 402},
		{"Anthropic 400 that is about billing", reply(400, js, `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`), probe.AuthError, 400},
		{"Anthropic billing_error", reply(400, js, `{"type":"error","error":{"type":"billing_error","message":"payment required"}}`), probe.AuthError, 400},
		{"403 with a quota body stays an account refusal", reply(403, js, `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"billing disabled"}}`), probe.AuthError, 403},
		{"Gemini 429 quota", reply(429, js, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"You exceeded your current quota"}}`), probe.RateLimited, 429},
		{"OpenAI 429 insufficient_quota", reply(429, js, `{"error":{"type":"insufficient_quota","code":"insufficient_quota"}}`), probe.RateLimited, 429},
		{"a 400 that is about the request stays inconclusive", reply(400, js, `{"error":{"type":"invalid_request_error","message":"max_tokens must be at least 16"}}`), probe.Inconclusive, 400},
		{"a 404 for a model that is gone stays inconclusive", reply(404, js, `{"error":{"code":"model_not_found","message":"The model does not exist"}}`), probe.Inconclusive, 404},
		{"a 200 stream that carries a 402 error frame", reply(200, sse, "data: {\"error\":{\"code\":402,\"message\":\"Insufficient credits\"}}\n\n"), probe.AuthError, 200},
		{"a 200 stream that carries a rate-limit error frame", reply(200, sse, "data: {\"error\":{\"code\":429,\"message\":\"Rate limit exceeded\"}}\n\n"), probe.RateLimited, 200},
		{"a 200 stream with the provider's own error is still theirs", reply(200, sse, "data: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"), probe.BadResponse, 200},
		{"a reply that talks about billing is not an error", reply(200, sse, "data: {\"t\":\"billing\"}\n\ndata: [DONE]\n\n"), probe.BadResponse, 200},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			r := Infer(context.Background(), deps(nil), m, func(ctx context.Context) (*http.Request, error) {
				return Request(ctx, http.MethodPost, srv.URL, []byte(`{}`))
			}, chunk)

			if r.Class != tc.want || r.HTTP != tc.http {
				t.Errorf("class %s http %d, want %s %d", r.Class, r.HTTP, tc.want, tc.http)
			}

			if !r.Class.Ours() && tc.want.Ours() {
				t.Errorf("%s is counted against the provider", r.Class)
			}
		})
	}

	// The liveness path reads the status alone.
	srv := httptest.NewServer(reply(402, js, ``))
	defer srv.Close()

	if l := Live(context.Background(), deps(nil), m, get(srv.URL)); l.Class != probe.AuthError || l.HTTP != 402 {
		t.Errorf("Live on 402 = %s http %d, want auth_error 402", l.Class, l.HTTP)
	}
}

func TestAccount(t *testing.T) {
	for body, want := range map[string]probe.ErrClass{
		`{"error":{"code":402,"message":"Insufficient credits"}}`:                     probe.AuthError,
		`{"error":{"message":"Incorrect API key provided","code":"invalid_api_key"}}`: probe.AuthError,
		`{"type":"error","error":{"type":"authentication_error"}}`:                    probe.AuthError,
		`{"type":"error","error":{"type":"permission_error"}}`:                        probe.AuthError,
		`{"error":{"status":"UNAUTHENTICATED"}}`:                                      probe.AuthError,
		`{"type":"error","error":{"type":"rate_limit_error"}}`:                        probe.RateLimited,
		`{"error":{"status":"RESOURCE_EXHAUSTED"}}`:                                   probe.RateLimited,
	} {
		if got, ok := Account([]byte(body)); !ok || got != want {
			t.Errorf("Account(%s) = %s, %v; want %s", body, got, ok, want)
		}
	}

	for _, body := range []string{
		``, `{"t":"OK"}`, `{"choices":[{"delta":{"content":"your billing credit"}}]}`,
		`{"error":{"type":"overloaded_error"}}`, `{"error":{"message":"max_tokens too small"}}`, `<html>402</html>`,
	} {
		if got, ok := Account([]byte(body)); ok {
			t.Errorf("Account(%s) = %s: not an account refusal", body, got)
		}
	}
}

// DECISIONS-catalog, open risk 4: xAI answers an invalid key with HTTP 400,
// not 401 (seen on GET /v1/models). By its status that is a bad response,
// which counts against the provider; its body says it is about our key.
func TestLiveReadsAnAccountRefusalFromTheBody(t *testing.T) {
	m := &catalog.Monitor{ID: 3}

	for _, tc := range []struct {
		name string
		code int
		body string
		want probe.ErrClass
	}{
		{"an invalid key answered with 400", 400, `{"code":"Client specified an invalid argument","error":"Incorrect API key provided: xa***. You can obtain an API key from https://console.x.ai."}`, probe.AuthError},
		{"a 400 about something else is still theirs", 400, `{"error":"unknown parameter"}`, probe.BadResponse},
		{"a 404 with no body is still theirs", 404, ``, probe.BadResponse},
		{"a 500 that mentions billing is still a server error", 500, `{"error":"billing backend down"}`, probe.ServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			if r := Live(context.Background(), deps(nil), m, get(srv.URL)); r.Class != tc.want || int(r.HTTP) != tc.code {
				t.Errorf("Live = %s http %d, want %s %d", r.Class, r.HTTP, tc.want, tc.code)
			}
		})
	}
}
