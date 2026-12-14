package httpkind

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

func TestProbe(t *testing.T) {
	page := func(status int, body string) func(http.ResponseWriter, *http.Request, <-chan struct{}) {
		return func(w http.ResponseWriter, r *http.Request, _ <-chan struct{}) {
			if r.Method != http.MethodGet {
				t.Errorf("method = %s", r.Method)
			}

			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}

	cases := []struct {
		name     string
		handler  func(http.ResponseWriter, *http.Request, <-chan struct{})
		expect   string
		deadline time.Duration
		want     probe.ErrClass
		http     uint16
	}{
		{name: "200", handler: page(200, "<html>hello</html>"), want: probe.OK, http: 200},
		{name: "204 no body", handler: page(204, ""), want: probe.OK, http: 204},
		{name: "304 counts as up", handler: page(304, ""), want: probe.OK, http: 304},
		{name: "expected text present", handler: page(200, "<title>Sign in</title>"), expect: "Sign in", want: probe.OK, http: 200},
		{name: "expected text missing", handler: page(200, "<title>Error</title>"), expect: "Sign in", want: probe.BadResponse, http: 200},
		{name: "expected text beyond the limit", handler: page(200, strings.Repeat("x", bodyLimit)+"needle"), expect: "needle", want: probe.BadResponse, http: 200},
		{name: "404", handler: page(404, "nope"), want: probe.BadResponse, http: 404},
		{name: "429", handler: page(429, ""), want: probe.RateLimited, http: 429},
		{name: "403", handler: page(403, ""), want: probe.AuthError, http: 403},
		{name: "500", handler: page(500, ""), want: probe.ServerError, http: 500},
		{name: "503 with the expected text is still down", handler: page(503, "Sign in"), expect: "Sign in", want: probe.ServerError, http: 503},
		{name: "hung server", handler: func(_ http.ResponseWriter, r *http.Request, stop <-chan struct{}) {
			select {
			case <-stop:
			case <-r.Context().Done():
			}
		}, deadline: 80 * time.Millisecond, want: probe.Timeout},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, hits := kittest.Server(t, tc.handler)
			m := &catalog.Monitor{ID: 7, Kind: Kind, Mode: catalog.ModeHTTP, Target: srv.URL + "/health", Expect: tc.expect}

			ctx := context.Background()

			if tc.deadline > 0 {
				var cancel context.CancelFunc

				ctx, cancel = context.WithTimeout(ctx, tc.deadline)
				defer cancel()
			}

			got := New(kittest.Deps(nil)).Probe(ctx, m)

			if got.Class != tc.want || got.HTTP != tc.http {
				t.Fatalf("got %s/%d, want %s/%d", got.Class, got.HTTP, tc.want, tc.http)
			}

			if got.MonitorID != 7 || got.Total <= 0 || got.TTFT != 0 || got.TokensIn != 0 || got.TokensOut != 0 || got.Official != nil {
				t.Errorf("result = %+v", got)
			}

			if hits.Load() != 1 {
				t.Errorf("requests = %d, want 1", hits.Load())
			}
		})
	}
}

func TestUnreachable(t *testing.T) {
	m := &catalog.Monitor{Kind: Kind, Mode: catalog.ModeHTTP, Target: "http://127.0.0.1:1/"}

	if got := New(kittest.Deps(nil)).Probe(context.Background(), m); got.Class != probe.Network || got.HTTP != 0 {
		t.Fatalf("got %+v, want a network error", got)
	}
}
