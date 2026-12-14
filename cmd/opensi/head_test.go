package main

import (
	"io"
	"net/http"
	"testing"
)

// A HEAD request is how some link checkers and uptime monitors ask whether a
// page exists. It gets what a GET gets, without the body.
func TestHeadAnswersLikeGetWithoutABody(t *testing.T) {
	e := startSite(t)

	tests := []struct {
		path string
		code int
	}{
		{"/", 200},
		{"/status/openai", 200},
		{"/tools", 200},
		{"/reports/2026-10", 200},
		{"/badge/openai.svg", 200},
		{"/rss/incidents.xml", 200},
		{"/no-such-page", 404},
	}

	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			got := e.get(t, tc.path)
			if got.code != tc.code {
				t.Fatalf("GET %s = %d, want %d", tc.path, got.code, tc.code)
			}

			req, err := http.NewRequest(http.MethodHead, e.base+tc.path, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}

			resp, err := e.http.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()

			body, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != tc.code {
				t.Errorf("HEAD %s = %d, want %d", tc.path, resp.StatusCode, tc.code)
			}

			if len(body) != 0 {
				t.Errorf("HEAD %s carried a body of %d bytes", tc.path, len(body))
			}

			if ct := resp.Header.Get("Content-Type"); ct != got.header.Get("Content-Type") {
				t.Errorf("HEAD %s Content-Type = %q, GET says %q", tc.path, ct, got.header.Get("Content-Type"))
			}

			if resp.Header.Get("Content-Security-Policy") == "" {
				t.Errorf("HEAD %s has no Content-Security-Policy", tc.path)
			}
		})
	}
}
