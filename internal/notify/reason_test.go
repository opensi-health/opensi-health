package notify

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A delivery that gets no answer says why in a few words, naming the
// endpoint's host and nothing else of its URL: Last alert shows it.
func TestTransportFailuresSayWhyByHost(t *testing.T) {
	// A port nothing listens on.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	closed := ln.Addr().String()
	_ = ln.Close()

	// A server that hangs up without answering.
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, _ := w.(http.Hijacker).Hijack()
		_ = c.Close()
	}))
	t.Cleanup(hang.Close)

	// A TLS server whose certificate the client does not trust.
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(tlsSrv.Close)

	for _, tc := range []struct {
		name, url, want string
	}{
		{"refused", "http://" + closed + "/hook/SECRETTOKEN", "127.0.0.1 refused the connection"},
		{"hung up", hang.URL + "/hook/SECRETTOKEN", "127.0.0.1 closed the connection"},
		{"untrusted certificate", tlsSrv.URL + "/hook/SECRETTOKEN", "secure connection to 127.0.0.1 failed"},
		{"no such host", "https://no-such-host.invalid/hook/SECRETTOKEN", "no-such-host.invalid does not resolve"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			// Straight out, as the guarded client in production: no proxy.
			r.d.o.HTTP = &http.Client{Transport: &http.Transport{}}

			err := r.d.post(context.Background(), tc.url, []byte(`{}`), nil)
			if err == nil || safeError(err) != tc.want {
				t.Fatalf("post = %v, want %q", err, tc.want)
			}

			if strings.Contains(safeError(err), "SECRETTOKEN") || strings.Contains(safeError(err), "/") {
				t.Fatalf("the reason quotes more of the URL than its host: %q", safeError(err))
			}

			// Each of these may pass on a later try: none is final.
			var p permanent
			if errors.As(err, &p) {
				t.Fatalf("a failure to connect is final: %v", err)
			}
		})
	}

	// Anything else still names only the host.
	if got := transportError(fmt.Errorf("odd: %w", errors.New("x")), "hooks.example.com").Error(); got != "could not reach hooks.example.com" {
		t.Fatalf("other error = %q", got)
	}
}
