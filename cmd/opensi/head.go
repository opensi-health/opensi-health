package main

import (
	"net/http"
	"net/url"
	"time"
)

// headCopied is what a HEAD answer takes from the GET it stands for. The
// security headers are not in it: securityHeaders has set them already.
var headCopied = []string{"Content-Type", "Content-Length", "Cache-Control", "ETag", "Last-Modified", "Location", "Vary", "Retry-After"}

// headAsGet answers a HEAD request with what a GET of the same address gets,
// without the body. Some link checkers and uptime monitors ask with HEAD
// first and take a 404 to mean the page is gone.
//
// GoFr v1.62.0 registers GET, PUT, POST, DELETE, PATCH and QUERY (rest.go)
// and no HEAD, so a HEAD falls to its catch-all route and is answered 404. A
// middleware runs after the route is chosen and cannot choose again, so this
// asks the same server for the GET over loopback. The address is built from
// the parsed path and query, never from the request line, so it cannot name
// another host.
func headAsGet(port string) func(http.Handler) http.Handler {
	client := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead {
				next.ServeHTTP(w, r)

				return
			}

			target := url.URL{Scheme: "http", Host: "127.0.0.1:" + port, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}

			req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target.String(), http.NoBody)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)

				return
			}

			req.Header = r.Header.Clone()
			req.Host = r.Host

			// A HEAD is not a person opening a page. The GET goes without the
			// visitor's User-Agent, and a request with none is never counted
			// as an open (web.countable). An empty value sends no header.
			req.Header.Set("User-Agent", "")

			resp, err := client.Do(req)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)

				return
			}
			defer resp.Body.Close()

			for _, k := range headCopied {
				if v := resp.Header.Get(k); v != "" {
					w.Header().Set(k, v)
				}
			}

			w.WriteHeader(resp.StatusCode)
		})
	}
}
