package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// I35: www and the site's own host answer with one address. A request for
// www.<host> is sent, path and query kept, to the base address: 301 for a GET
// or HEAD, 308 for anything that has a body. Every other host is served as it
// came, and a base address that is itself www, or has no host, sends nothing
// anywhere.
func TestI35WwwRedirectsToTheSitesOwnAddress(t *testing.T) {
	served := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })

	cases := []struct {
		base, method, host, target string
		code                       int
		location                   string
	}{
		{"https://opensi.health", http.MethodGet, "www.opensi.health", "/status/cursor?days=30", http.StatusMovedPermanently, "https://opensi.health/status/cursor?days=30"},
		{"https://opensi.health", http.MethodHead, "WWW.OpenSI.health:443", "/", http.StatusMovedPermanently, "https://opensi.health/"},
		{"https://opensi.health", http.MethodPost, "www.opensi.health", "/alerts", http.StatusPermanentRedirect, "https://opensi.health/alerts"},
		{"https://opensi.health", http.MethodGet, "opensi.health", "/", http.StatusTeapot, ""},
		{"https://opensi.health", http.MethodGet, "10.0.0.7:8000", "/.well-known/alive", http.StatusTeapot, ""},
		{"https://opensi.health", http.MethodGet, "www.opensi.health.evil.example", "/", http.StatusTeapot, ""},
		{"https://www.opensi.health", http.MethodGet, "www.opensi.health", "/", http.StatusTeapot, ""},
		{"http://localhost:8000", http.MethodGet, "www.localhost", "/", http.StatusMovedPermanently, "http://localhost:8000/"},
		{"", http.MethodGet, "www.opensi.health", "/", http.StatusTeapot, ""},
	}

	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.target, nil)
		r.Host = c.host
		w := httptest.NewRecorder()

		canonicalHost(c.base)(served).ServeHTTP(w, r)

		if w.Code != c.code || w.Header().Get("Location") != c.location {
			t.Errorf("base %q, %s %s%s: %d %q, want %d %q", c.base, c.method, c.host, c.target,
				w.Code, w.Header().Get("Location"), c.code, c.location)
		}
	}
}
