package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// Whichever middleware answers, what the request log reads holds no visitor
// address and no link secret, and the handlers and rate limits still see the
// address.
func TestEveryRequestIsLoggedTheSameWay(t *testing.T) {
	const visitor, forwarded, trusted = "203.0.113.9:4711", "198.51.100.7, 10.0.0.2", "198.51.100.8"

	for _, ipHeader := range []string{"", "X-Forwarded-For", "CF-Connecting-IP"} {
		var (
			mu         sync.Mutex
			logged     []string // what GoFr's logger would write: URI and address
			seen, asks []string // the rate-limit key and token the handler read
		)

		srv := httptest.NewUnstartedServer(nil)

		_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}

		var h http.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()

			seen = append(seen, httpx.From(r.Context()).IP)
			asks = append(asks, httpx.From(r.Context()).Query.Get("token"))
		})

		mws := chain(settings{baseURL: "https://health.example", ipHeader: ipHeader, ipHops: 2}, func(bool) string { return "" }, port, "", "", nil, nil)
		for i := len(mws) - 1; i >= 0; i-- {
			h = mws[i](h)
		}

		// Stands in for GoFr's logging middleware, which is outside them all
		// and reads the request after the answer.
		site := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r)

			mu.Lock()
			defer mu.Unlock()

			address := r.Header.Get("X-Forwarded-For")
			if address == "" {
				address = r.RemoteAddr
			}

			logged = append(logged, r.Method+" "+r.RequestURI+" "+address)
		})
		srv.Config.Handler = site
		srv.Start()

		for _, c := range []struct{ method, host string }{
			{http.MethodGet, "health.example"}, {http.MethodHead, "health.example"},
			{http.MethodGet, "www.health.example"}, {http.MethodPost, "www.health.example"},
		} {
			mu.Lock()
			logged, seen, asks = nil, nil, nil
			mu.Unlock()

			req := httptest.NewRequest(c.method, "/newsletter/unsubscribe?token=s3cret", http.NoBody)
			req.Host, req.RemoteAddr = c.host, visitor
			req.Header.Set("X-Forwarded-For", forwarded)
			req.Header.Set("CF-Connecting-IP", trusted)

			w := httptest.NewRecorder()
			site.ServeHTTP(w, req)

			name := ipHeader + " " + c.method + " " + c.host

			mu.Lock()

			if len(logged) == 0 {
				t.Errorf("%s: nothing was logged", name)
			}

			for _, line := range logged {
				// The GET behind a HEAD comes over loopback: its own socket
				// address is taken off too.
				if !strings.HasSuffix(line, "/newsletter/unsubscribe?token=REDACTED ") {
					t.Errorf("%s: the log would show %q", name, line)
				}
			}

			want := map[string]string{"": "203.0.113.9", "X-Forwarded-For": "198.51.100.7", "CF-Connecting-IP": trusted}[ipHeader]
			// Behind a HEAD the socket is the loopback's, as the rate limits
			// have always seen it.
			if c.method == http.MethodHead && ipHeader == "" {
				want = "127.0.0.1"
			}

			switch {
			case strings.HasPrefix(c.host, "www."):
				if len(seen) != 0 || !strings.HasSuffix(w.Header().Get("Location"), "?token=s3cret") {
					t.Errorf("%s: handled %v, redirected to %q", name, seen, w.Header().Get("Location"))
				}
			case len(seen) != 1 || seen[0] != want || asks[0] != "s3cret":
				t.Errorf("%s: the handler read address %v and token %v, want %s", name, seen, asks, want)
			}

			mu.Unlock()
		}

		srv.Close()
	}
}

// What runs inside reads the request line as it came: the analytics proxy puts
// back the trailing slash the router took off the path, with a query that the
// log shows blanked.
func TestTheProxyKeepsATrailingSlashBeforeAQuery(t *testing.T) {
	var forwarded string

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { forwarded = r.URL.RequestURI() }))
	defer upstream.Close()

	var h http.Handler = http.NotFoundHandler()

	mws := chain(settings{baseURL: "https://health.example"}, func(bool) string { return "" }, "0", upstream.URL, upstream.URL, nil, nil)
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}

	r := httptest.NewRequest(http.MethodGet, "/pulse/api/surveys/?token=phc_t", http.NoBody)
	r.Host = "health.example"
	// The router cleans the path before any middleware; the request line stays.
	r.URL.Path = "/pulse/api/surveys"

	h.ServeHTTP(httptest.NewRecorder(), r)

	if forwarded != "/api/surveys/?token=phc_t" {
		t.Errorf("forwarded %q", forwarded)
	}

	if r.RequestURI != "/pulse/api/surveys?token=REDACTED" {
		t.Errorf("the log would show %q", r.RequestURI)
	}
}
