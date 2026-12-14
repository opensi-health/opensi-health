package probe

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

func TestClassifyStatus(t *testing.T) {
	tests := []struct {
		code int
		want ErrClass
	}{
		{200, OK}, {204, OK}, {299, OK},
		{301, BadResponse}, {400, BadResponse}, {404, BadResponse}, {499, BadResponse},
		{401, AuthError}, {402, AuthError}, {403, AuthError},
		{429, RateLimited},
		{408, Timeout}, {504, Timeout},
		{500, ServerError}, {502, ServerError}, {503, ServerError}, {529, ServerError}, {599, ServerError},
		{0, BadResponse}, {199, BadResponse},
	}

	for _, tc := range tests {
		if got := ClassifyStatus(tc.code); got != tc.want {
			t.Errorf("ClassifyStatus(%d) = %s, want %s", tc.code, got, tc.want)
		}
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestClassifyErr(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want ErrClass
	}{
		{"no error", nil, OK},
		{"the probe's deadline", context.DeadlineExceeded, Timeout},
		{"a wrapped deadline", fmt.Errorf("read body: %w", context.DeadlineExceeded), Timeout},
		{"a dial that timed out", &net.OpError{Op: "dial", Err: timeoutErr{}}, Timeout},
		{"a request that timed out", &url.Error{Op: "Get", URL: "https://x.test", Err: timeoutErr{}}, Timeout},
		{"a name that does not resolve", &url.Error{Op: "Get", URL: "https://x.test", Err: &net.DNSError{Err: "no such host", Name: "x.test", IsNotFound: true}}, Network},
		{"a resolver that timed out", &net.DNSError{Err: "i/o timeout", Name: "x.test", IsTimeout: true}, Timeout},
		{"connection refused", &net.OpError{Op: "dial", Err: errors.New("connection refused")}, Network},
		{"a certificate we do not trust", &url.Error{Op: "Get", URL: "https://x.test", Err: &tls.CertificateVerificationError{Err: errors.New("x509: unknown authority")}}, Network},
		{"a body cut short", io.ErrUnexpectedEOF, Network},
		{"a cancelled context is not a timeout", context.Canceled, Network},
	}

	for _, tc := range tests {
		if got := ClassifyErr(tc.err); got != tc.want {
			t.Errorf("%s: ClassifyErr = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestErrClassNamesAndWhoseFaultItIs(t *testing.T) {
	names := map[ErrClass]string{
		OK: "ok", Timeout: "timeout", RateLimited: "rate_limited", ServerError: "server_error", AuthError: "auth_error",
		BadResponse: "bad_response", Network: "network", Inconclusive: "inconclusive", ErrClass(200): "class(200)",
	}

	for c, want := range names {
		if got := c.String(); got != want {
			t.Errorf("%d = %q, want %q", c, got, want)
		}

		// Only a rejected key, a rate limit and an unjudgeable probe are ours.
		if ours := c == RateLimited || c == AuthError || c == Inconclusive; c.Ours() != ours {
			t.Errorf("%s.Ours() = %v", c, c.Ours())
		}
	}
}

func TestRedact(t *testing.T) {
	tests := []struct {
		in      string
		secrets []string
		want    string
	}{
		{"Get https://api.test?key=sk-12345: refused", []string{"sk-12345"}, "Get https://api.test?key=[redacted]: refused"},
		{"sk-a and sk-a again, then tok-9", []string{"sk-a", "tok-9"}, "[redacted] and [redacted] again, then [redacted]"},
		{"a short secret abc stays", []string{"abc"}, "a short secret abc stays"}, // under 4 bytes would redact ordinary words
		{"nothing to hide", []string{""}, "nothing to hide"},
		{"no secrets given", nil, "no secrets given"},
	}

	for _, tc := range tests {
		if got := Redact(tc.in, tc.secrets...); got != tc.want {
			t.Errorf("Redact(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTokenLimit(t *testing.T) {
	if got := TokenLimit(&catalog.Monitor{}); got != MaxTokens {
		t.Errorf("default limit = %d", got)
	}

	if got := TokenLimit(&catalog.Monitor{MaxTokens: 256}); got != 256 {
		t.Errorf("catalog limit = %d", got)
	}

	if got := TokenLimit(&catalog.Monitor{MaxTokens: -1}); got != MaxTokens {
		t.Errorf("a negative limit = %d, want the default", got)
	}
}

type stubProber struct{ kind string }

func (s stubProber) Kind() string { return s.kind }

func (stubProber) Probe(context.Context, *catalog.Monitor) Result { return Result{} }

func stubFactory(kind string) Factory {
	return func(Deps) Prober { return stubProber{kind} }
}

// withRegistry runs fn against an empty registry and puts the real one back.
func withRegistry(t *testing.T, fn func()) {
	t.Helper()

	swap := func(to map[string]Factory) map[string]Factory {
		regMu.Lock()
		defer regMu.Unlock()

		old := registry
		registry = to

		return old
	}

	saved := swap(map[string]Factory{})
	defer swap(saved)

	fn()
}

func TestRegistry(t *testing.T) {
	withRegistry(t, func() {
		if len(Kinds()) != 0 || KindNames() != nil || len(Build(Deps{})) != 0 {
			t.Fatal("an empty registry is not empty")
		}

		Register("zeta", stubFactory("zeta"))
		Register("alpha", stubFactory("alpha"))

		if got := KindNames(); len(got) != 2 || got[0] != "alpha" || got[1] != "zeta" {
			t.Errorf("KindNames = %v, want sorted", got)
		}

		if k := Kinds(); !k["alpha"] || !k["zeta"] || k["http"] {
			t.Errorf("Kinds = %v", k)
		}

		built := Build(Deps{})
		if len(built) != 2 || built["alpha"].Kind() != "alpha" || built["zeta"].Kind() != "zeta" {
			t.Errorf("Build = %v", built)
		}

		defer func() {
			if recover() == nil {
				t.Error("registering a kind twice must panic: two probers would fight over one name")
			}
		}()

		Register("alpha", stubFactory("alpha"))
	})
}

func sse(lines ...string) io.Reader { return strings.NewReader(strings.Join(lines, "\n") + "\n") }

type brokenReader struct {
	data string
	err  error
	done bool
}

func (b *brokenReader) Read(p []byte) (int, error) {
	if b.done {
		return 0, b.err
	}

	b.done = true

	return copy(p, b.data), nil
}

func TestStream(t *testing.T) {
	boom := errors.New("connection reset by peer")
	content := func(data []byte) string { return strings.TrimPrefix(string(data), "c:") }
	onlyC := func(data []byte) string {
		if s := string(data); strings.HasPrefix(s, "c:") {
			return s[2:]
		}

		return ""
	}

	tests := []struct {
		name     string
		body     io.Reader
		extract  func([]byte) string
		wantText string
		wantErr  error
		hasTTFT  bool
	}{
		{name: "one frame", body: sse("data: c:OK", "", "data: [DONE]"), extract: onlyC, wantText: "OK", hasTTFT: true},
		{name: "the reply split across frames", body: sse("data: c:O", "data: c:K"), extract: onlyC, wantText: "OK", hasTTFT: true},
		{name: "no space after the colon", body: sse("data:c:OK"), extract: onlyC, wantText: "OK", hasTTFT: true},
		{name: "comments, events and blank lines are skipped", body: sse(": keep-alive", "event: message", "id: 4", "", "data: c:OK"), extract: onlyC, wantText: "OK", hasTTFT: true},
		{name: "frames without content do not start the clock", body: sse("data: role", "data: thinking"), extract: onlyC},
		{name: "nothing after DONE is read", body: sse("data: c:no", "data: [DONE]", "data: c:OK"), extract: onlyC, wantText: "no", hasTTFT: true},
		{name: "reading stops after MaxTokens content frames", body: sse("data: 1", "data: 2", "data: 3", "data: 4", "data: 5", "data: 6"), extract: content, wantText: "12345", hasTTFT: true},
		{name: "an empty body", body: strings.NewReader("")},
		{name: "a last line without a newline still counts", body: strings.NewReader("data: c:OK"), extract: onlyC, wantText: "OK", hasTTFT: true},
		{name: "a stream cut off keeps what arrived and the error", body: &brokenReader{data: "data: c:O\ndata: c:", err: boom}, extract: onlyC, wantText: "O", wantErr: boom, hasTTFT: true},
		{name: "a line longer than the buffer is an error, not a hang", body: strings.NewReader("data: " + strings.Repeat("x", 2<<20)), extract: onlyC, wantErr: bufio.ErrTooLong},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
			now := func() time.Time { return start.Add(250 * time.Millisecond) }

			extract := tc.extract
			if extract == nil {
				extract = onlyC
			}

			ttft, text, err := Stream(tc.body, start, now, extract)

			if text != tc.wantText {
				t.Errorf("text = %q, want %q", text, tc.wantText)
			}

			if tc.wantErr == nil && err != nil || tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}

			if want := map[bool]time.Duration{true: 250 * time.Millisecond}[tc.hasTTFT]; ttft != want {
				t.Errorf("ttft = %s, want %s", ttft, want)
			}
		})
	}
}

func TestClientLimitsRequestsPerHost(t *testing.T) {
	var running, peak atomic.Int64

	release := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := running.Add(1)
		for {
			if p := peak.Load(); n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}

		<-release
		running.Add(-1)
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	c := NewClient(nil)

	var wg sync.WaitGroup

	for range 6 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)

			resp, done, err := c.Do(req)
			if err != nil {
				t.Errorf("Do: %v", err)
				return
			}

			_, _ = io.ReadAll(resp.Body)

			done()
			done() // releasing twice must not free a second slot
		}()
	}

	// Wait until the host's slots are taken, then check that a request
	// whose context ends while it queues gives up without a slot.
	for running.Load() < PerHost {
		time.Sleep(time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)

	if _, done, err := c.Do(req); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a queued request whose deadline passed: err = %v", err)
	} else {
		done()
	}

	close(release)
	wg.Wait()

	if got := peak.Load(); got != PerHost {
		t.Errorf("%d requests ran against one host at once, want %d", got, PerHost)
	}
}

func TestClientFreesTheSlotWhenARequestFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	addr := srv.URL
	srv.Close() // nothing listens here any more

	c := NewClient(nil)

	for i := range PerHost + 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)

		_, done, err := c.Do(req)
		if err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("request %d: err = %v, want a refused connection (a leaked slot would wait for the deadline)", i, err)
		}

		if got := ClassifyErr(err); got != Network {
			t.Errorf("a refused connection is %s, want network", got)
		}

		done()
		cancel()
	}
}

// A certificate the client does not trust is a failure to connect, and a
// redirect to somewhere else is followed by the transport but never retried.
func TestClientAgainstTLSWeDoNotTrust(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)

	_, done, err := NewClient(nil).Do(req)
	defer done()

	if err == nil || ClassifyErr(err) != Network {
		t.Fatalf("err = %v (%s), want a network failure", err, ClassifyErr(err))
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientUsesTheTransportItIsGivenAndNeverRetries(t *testing.T) {
	calls := 0

	c := NewClient(roundTrip(func(*http.Request) (*http.Response, error) {
		calls++

		return nil, &net.DNSError{Err: "no such host", Name: "nowhere.test", IsNotFound: true}
	}))

	req, _ := http.NewRequest(http.MethodGet, "https://nowhere.test/v1/models", nil)

	_, done, err := c.Do(req)
	done()

	if calls != 1 || ClassifyErr(err) != Network {
		t.Fatalf("calls = %d, err = %v (%s); want one attempt and a network failure", calls, err, ClassifyErr(err))
	}
}

func TestRereadKeepsStoredRowsReadable(t *testing.T) {
	for _, tc := range []struct {
		stored ErrClass
		http   uint16
		want   ErrClass
	}{
		{Inconclusive, 402, AuthError}, // 17,584 rows of one day on a live server
		{BadResponse, 402, AuthError},  // a liveness check answered 402
		{Inconclusive, 400, Inconclusive},
		{Inconclusive, 200, Inconclusive}, // a reply cut short at our token limit
		{Inconclusive, 0, Inconclusive},   // a timeout forgiven as our own outage
		{BadResponse, 200, BadResponse},
		{BadResponse, 404, BadResponse},
		{Timeout, 0, Timeout}, {ServerError, 503, ServerError}, {OK, 200, OK}, {AuthError, 401, AuthError}, {RateLimited, 429, RateLimited},
	} {
		if got := Reread(tc.stored, tc.http); got != tc.want {
			t.Errorf("Reread(%s, %d) = %s, want %s", tc.stored, tc.http, got, tc.want)
		}
	}
}
