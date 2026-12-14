// Package kittest is the shared test bench for prober kinds: a stepping
// clock, an environment map and the table every LLM kind must pass.
package kittest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// Clock returns a clock that moves one millisecond per reading, so that
// durations are non-zero and the same on every run.
func Clock() func() time.Time {
	var n atomic.Int64

	base := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	return func() time.Time {
		return base.Add(time.Duration(n.Add(1)) * time.Millisecond)
	}
}

// Deps builds prober dependencies over a fixed environment.
func Deps(env map[string]string) probe.Deps {
	return probe.Deps{
		Client: probe.NewClient(nil),
		Getenv: func(k string) string { return env[k] },
		Now:    Clock(),
	}
}

// Server starts a test server and counts the requests it receives. A handler
// may block on the returned channel; it is closed before the server stops.
func Server(t *testing.T, h func(w http.ResponseWriter, r *http.Request, stop <-chan struct{})) (*httptest.Server, *atomic.Int64) {
	t.Helper()

	var hits atomic.Int64

	stop := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		h(w, r, stop)
	}))

	t.Cleanup(func() {
		close(stop)
		srv.Close()
	})

	return srv, &hits
}

// LLM describes one LLM kind to the shared table.
type LLM struct {
	New probe.Factory
	// Monitor builds a monitor pointed at base, in the given mode.
	Monitor func(base, mode string) *catalog.Monitor
	// Env is the complete environment; KeyEnv names the variable whose
	// absence means "not monitored".
	Env    map[string]string
	KeyEnv string
	// OK and Wrong are streaming replies: one that contains the expected
	// text and one that does not.
	OK, Wrong   []byte
	ContentType string
	// Check inspects each request the prober sends (method, path, auth).
	Check func(t *testing.T, r *http.Request)
}

// Run puts an LLM kind through the cases every kind must handle.
func Run(t *testing.T, k LLM) {
	t.Helper()

	reply := func(status int, body []byte) func(http.ResponseWriter, *http.Request, <-chan struct{}) {
		return func(w http.ResponseWriter, r *http.Request, _ <-chan struct{}) {
			if k.Check != nil {
				k.Check(t, r)
			}

			w.Header().Set("Content-Type", k.ContentType)
			w.WriteHeader(status)
			_, _ = w.Write(body)
		}
	}

	hang := func(_ http.ResponseWriter, r *http.Request, stop <-chan struct{}) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}

	cases := []struct {
		name     string
		mode     string
		handler  func(http.ResponseWriter, *http.Request, <-chan struct{})
		deadline time.Duration
		want     probe.ErrClass
		http     uint16
		stream   bool // expect TTFT and token estimates
	}{
		{name: "liveness ok", mode: catalog.ModeLiveness, handler: reply(200, []byte(`{"data":[]}`)), want: probe.OK, http: 200},
		{name: "liveness 401", mode: catalog.ModeLiveness, handler: reply(401, nil), want: probe.AuthError, http: 401},
		{name: "liveness 500", mode: catalog.ModeLiveness, handler: reply(500, nil), want: probe.ServerError, http: 500},
		{name: "inference ok", mode: catalog.ModeInference, handler: reply(200, k.OK), want: probe.OK, http: 200, stream: true},
		{name: "wrong reply", mode: catalog.ModeInference, handler: reply(200, k.Wrong), want: probe.BadResponse, http: 200},
		{name: "empty stream", mode: catalog.ModeInference, handler: reply(200, nil), want: probe.BadResponse, http: 200},
		{name: "request refused", mode: catalog.ModeInference, handler: reply(400, []byte(`{"error":"max_tokens must be at least 16"}`)), want: probe.Inconclusive, http: 400},
		{name: "model gone", mode: catalog.ModeInference, handler: reply(404, []byte(`{"error":"no such model"}`)), want: probe.Inconclusive, http: 404},
		{name: "429", mode: catalog.ModeInference, handler: reply(429, []byte(`{"error":"slow down"}`)), want: probe.RateLimited, http: 429},
		{name: "401", mode: catalog.ModeInference, handler: reply(401, []byte(`{"error":"bad key"}`)), want: probe.AuthError, http: 401},
		{name: "500", mode: catalog.ModeInference, handler: reply(500, []byte(`{"error":"boom"}`)), want: probe.ServerError, http: 500},
		{name: "hung server", mode: catalog.ModeInference, handler: hang, deadline: 80 * time.Millisecond, want: probe.Timeout},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, hits := Server(t, tc.handler)
			m := k.Monitor(srv.URL, tc.mode)
			m.ID = 4242

			ctx := context.Background()

			if tc.deadline > 0 {
				var cancel context.CancelFunc

				ctx, cancel = context.WithTimeout(ctx, tc.deadline)
				defer cancel()
			}

			got := k.New(Deps(k.Env)).Probe(ctx, m)

			if got.Class != tc.want {
				t.Fatalf("class = %s, want %s", got.Class, tc.want)
			}

			if got.HTTP != tc.http {
				t.Errorf("HTTP = %d, want %d", got.HTTP, tc.http)
			}

			if got.MonitorID != m.ID || got.At.IsZero() || got.At.Location() != time.UTC {
				t.Errorf("result not stamped: id=%d at=%v", got.MonitorID, got.At)
			}

			if got.Total <= 0 {
				t.Errorf("Total = %v, want > 0", got.Total)
			}

			if got.Region != "" {
				t.Errorf("Region = %q; the scheduler stamps it", got.Region)
			}

			if tc.stream {
				if got.TTFT <= 0 || got.TTFT > got.Total {
					t.Errorf("TTFT = %v (Total %v), want 0 < TTFT <= Total", got.TTFT, got.Total)
				}

				// The OK stream of every kind reports 17 tokens in and 9 out,
				// more than the visible text: the count must be the
				// provider's, not ours.
				if got.TokensIn != 17 || got.TokensOut != 9 {
					t.Errorf("tokens = %d in, %d out, want the 17 and 9 the provider reported", got.TokensIn, got.TokensOut)
				}
			}

			if tc.mode == catalog.ModeLiveness && (got.TokensIn != 0 || got.TokensOut != 0 || got.TTFT != 0) {
				t.Errorf("liveness must cost nothing: %+v", got)
			}

			if hits.Load() != 1 {
				t.Errorf("requests = %d, want exactly 1 (no retries)", hits.Load())
			}
		})
	}

	t.Run("missing key makes no request", func(t *testing.T) {
		srv, hits := Server(t, reply(200, k.OK))

		env := map[string]string{}

		for name, v := range k.Env {
			if name != k.KeyEnv {
				env[name] = v
			}
		}

		for _, mode := range []string{catalog.ModeLiveness, catalog.ModeInference} {
			got := k.New(Deps(env)).Probe(context.Background(), k.Monitor(srv.URL, mode))
			if got.Class != probe.AuthError {
				t.Errorf("%s: class = %s, want %s", mode, got.Class, probe.AuthError)
			}
		}

		if hits.Load() != 0 {
			t.Errorf("requests = %d, want 0", hits.Load())
		}
	})
}
