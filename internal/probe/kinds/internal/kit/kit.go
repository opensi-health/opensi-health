// Package kit holds the steps every prober kind shares: stamping a result,
// the 30-second budget, sending through the shared client and classifying
// what came back. Keeping them here is what makes the kinds agree on timing.
package kit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// UserAgent identifies the probe to the services it calls.
const UserAgent = "opensi-health/1.0 (+status probe)"

// Build makes the request for one probe. It is handed the context that
// carries the probe's deadline.
type Build func(ctx context.Context) (*http.Request, error)

// Start returns a result stamped with the monitor and the start time.
func Start(d probe.Deps, m *catalog.Monitor) (probe.Result, time.Time) {
	start := d.Now()

	return probe.Result{MonitorID: m.ID, At: start.UTC()}, start
}

// Finish sets the class and the total time.
func Finish(d probe.Deps, r probe.Result, start time.Time, class probe.ErrClass) probe.Result {
	r.Class = class
	r.Total = d.Now().Sub(start)

	return r
}

// Refuse is the answer when a key or base URL is missing: an auth error,
// with no request made. The scheduler should not get this far; a prober that
// is called anyway must not turn a missing key into a network call.
func Refuse(d probe.Deps, m *catalog.Monitor) probe.Result {
	r, start := Start(d, m)

	return Finish(d, r, start, probe.AuthError)
}

// Base is the monitor's base URL: the catalog value, or the environment
// variable it names (Azure), without a trailing slash.
func Base(d probe.Deps, m *catalog.Monitor) string {
	base := m.BaseURL
	if base == "" && m.BaseEnv != "" {
		base = d.Getenv(m.BaseEnv)
	}

	return strings.TrimRight(strings.TrimSpace(base), "/")
}

// Request builds a request with the probe's user agent. A nil body is a GET
// style request; otherwise the body is sent as JSON.
func Request(ctx context.Context, method, url string, body []byte) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", UserAgent)

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	return req, nil
}

// Classify maps a transport error to a class. The context is checked first
// because a deadline that fires mid-body can surface as a plain read error.
func Classify(ctx context.Context, err error) probe.ErrClass {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return probe.Timeout
	}

	return probe.ClassifyErr(err)
}

// Fetch sends one request and reads at most limit bytes of the reply. The
// class is the transport error or the status class; body is nil when no
// reply arrived. Callers that accept more than 2xx look at r.HTTP.
func Fetch(ctx context.Context, d probe.Deps, m *catalog.Monitor, build Build, limit int64) (probe.Result, []byte) {
	ctx, cancel := context.WithTimeout(ctx, probe.ProbeTimeout)
	defer cancel()

	r, start := Start(d, m)

	req, err := build(ctx)
	if err != nil {
		return Finish(d, r, start, probe.BadResponse), nil
	}

	resp, release, err := d.Client.Do(req)
	if err != nil {
		return Finish(d, r, start, Classify(ctx, err)), nil
	}

	defer release()

	r.HTTP = uint16(resp.StatusCode)

	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return Finish(d, r, start, Classify(ctx, err)), nil
	}

	return Finish(d, r, start, probe.ClassifyStatus(resp.StatusCode)), body
}

// Live runs a liveness check: one request, judged by its status alone.
func Live(ctx context.Context, d probe.Deps, m *catalog.Monitor, build Build) probe.Result {
	// The body of a model list is not needed; a few bytes are read so the
	// connection can be reused, and so that a refusal can be told apart.
	r, body := Fetch(ctx, d, m, build, errorBody)

	// A 4xx that is a bad response by its status may be about our key by its
	// body: one provider answers an invalid key with 400, not 401.
	if r.Class == probe.BadResponse && r.HTTP >= 400 && r.HTTP < 500 {
		if c, ok := Account(body); ok {
			r.Class = c
		}
	}

	return r
}

// Infer runs a streaming inference probe over server-sent events. extract is
// the kind's reader for one data frame (see probe.Stream).
func Infer(ctx context.Context, d probe.Deps, m *catalog.Monitor, build Build, extract func([]byte) string) probe.Result {
	ctx, cancel := context.WithTimeout(ctx, probe.ProbeTimeout)
	defer cancel()

	r, start := Start(d, m)

	req, err := build(ctx)
	if err != nil {
		return Finish(d, r, start, probe.BadResponse)
	}

	resp, release, err := d.Client.Do(req)
	if err != nil {
		Unanswered(&r, m, err)

		return Finish(d, r, start, Classify(ctx, err))
	}

	r.HTTP = uint16(resp.StatusCode)

	if c := InferStatus(resp.StatusCode); c != probe.OK {
		// A 4xx that is not about the key by its status may still be about
		// the account by its body ("credit balance is too low" on a 400).
		if c == probe.Inconclusive {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, errorBody))
			if ac, ok := Account(body); ok {
				c = ac
			}
		}

		release()

		return Finish(d, r, start, c)
	}

	var (
		frames  int
		cut     bool
		refused probe.ErrClass
		usage   probe.Usage
	)

	ttft, text, err := probe.Stream(resp.Body, start, d.Now, func(data []byte) string {
		cut = cut || Cut(data)

		usage.Read(data)

		if ac, ok := Account(data); ok && refused == probe.OK {
			refused = ac
		}

		piece := extract(data)
		if piece != "" {
			frames++
		}

		return piece
	})

	r.TTFT = ttft
	r.Charge(m, usage, err == nil)

	// The answer was complete; only the count that follows it was lost.
	if frames >= probe.MaxTokens {
		err = nil
	}

	class := Verdict(ctx, text, err, cut)

	// A stream that opened with a 200 and then carried an error about our
	// account (a gateway can report "no credit" this way) failed on our side.
	if class != probe.OK && refused != probe.OK {
		class = refused
	}

	r = Finish(d, r, start, class)

	// The stream is abandoned once it has said what it used. Cancel before
	// releasing: release drains the body, and a provider that is still
	// generating would otherwise hold the host slot until the deadline.
	cancel()
	release()

	return r
}

// Unanswered charges a call that got no reply at all. If a connection was
// never made, nothing was sent and nothing is owed. Otherwise the provider may
// have done the work, so the call is charged the most it can have cost.
func Unanswered(r *probe.Result, m *catalog.Monitor, err error) {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return
	}

	r.Charge(m, probe.Usage{}, false)
}

// InferStatus classes the status of an inference call. A 4xx that is not
// about our key means the request itself was refused (a model ID that is
// gone, a token limit below the provider's minimum): that is our catalog,
// not their outage.
func InferStatus(code int) probe.ErrClass {
	c := probe.ClassifyStatus(code)
	if c == probe.BadResponse && code >= 400 && code < 500 {
		return probe.Inconclusive
	}

	return c
}

// cutOff matches the stop reason every supported API uses for "the output
// limit was reached": OpenAI finish_reason length, Anthropic and Bedrock
// stop_reason max_tokens, Gemini finishReason MAX_TOKENS.
var cutOff = regexp.MustCompile(`(?i)"(finish_?reason|stop_?reason)"\s*:\s*"(length|max_tokens)"`)

// Cut reports whether a stream frame says the reply was stopped by the limit.
func Cut(data []byte) bool { return cutOff.Match(data) }

// Verdict decides an inference probe: it passes only if the reply contains
// the expected text. A reply that already passed is not failed by an error
// that arrived after it.
func Verdict(ctx context.Context, text string, err error, cut bool) probe.ErrClass {
	switch {
	case strings.Contains(text, probe.Expect):
		return probe.OK
	case err != nil:
		return Classify(ctx, err)
	case text == "" && cut:
		// The provider said it stopped at our token limit and no visible
		// token had arrived: a model that reasons first spent the limit
		// thinking. The API worked; the probe was too short to judge it.
		return probe.Inconclusive
	}

	return probe.BadResponse
}

// errorBody is how much of a refused request's body is read to find out
// whether the refusal is about our account.
const errorBody = 4 << 10

// errorObject matches an error in the shapes the supported APIs use:
// {"error": ...} and Anthropic's {"type": "error", ...}.
var errorObject = regexp.MustCompile(`(?i)"error"\s*:\s*[{"]|"type"\s*:\s*"error"`)

// What an error says when it is about our account. accountRefused is "the
// key, or the account behind it, is not accepted" (no such key, no
// permission, no credit, billing); accountLimited is "we are being
// throttled". Anything else, an overloaded provider included, is not ours.
var (
	accountRefused = regexp.MustCompile(`(?i)"code"\s*:\s*"?(401|402|403)\b|billing|credit|payment|insufficient_quota|invalid_api_key|api key|authentication_error|permission_error|permission_denied|unauthenticated`)
	accountLimited = regexp.MustCompile(`(?i)"code"\s*:\s*"?429\b|rate_limit|rate limit|resource_exhausted|too many requests`)
)

// Account reports whether an error body or stream frame says the refusal is
// about our account rather than the request or the provider: a key that is
// not accepted, an account without credit, a quota or a rate limit. Like a
// 401 or a 429 status, such a reply says nothing about whether the provider
// works. Only an error object is read, never the text of a reply.
func Account(data []byte) (probe.ErrClass, bool) {
	if !errorObject.Match(data) {
		return probe.OK, false
	}

	switch {
	case accountRefused.Match(data):
		return probe.AuthError, true
	case accountLimited.Match(data):
		return probe.RateLimited, true
	}

	return probe.OK, false
}
