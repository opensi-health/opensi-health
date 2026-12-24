package analytics

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
)

// maxProxyBody is the largest request the proxy forwards. PostHog asks a
// proxy to accept 64 MB: a session recording can be large.
const maxProxyBody = 64 << 20

// Proxy serves PostHog from our own address, so that a browser that blocks
// PostHog's hosts still loads the library and sends its events. Under prefix,
// /static/ and /array/ go to the assets host and everything else to the
// ingestion host, each with the upstream's own Host header, as PostHog's
// proxy reference requires.
//
// The visitor's cookies and credentials are ours and are not sent upstream;
// an upstream cookie is not set on our domain. The path is cleaned before it
// is forwarded and the two hosts are fixed, so a request cannot choose where
// it goes. With either host missing or not a plain http(s) address the
// middleware does nothing.
func Proxy(prefix, apiHost, assetsHost string) func(http.Handler) http.Handler {
	apiBase, _ := Endpoint(apiHost)
	assetsBase, _ := Endpoint(assetsHost)

	api, errAPI := url.Parse(apiBase)
	assets, errAssets := url.Parse(assetsBase)

	if apiBase == "" || assetsBase == "" || errAPI != nil || errAssets != nil {
		return func(next http.Handler) http.Handler { return next }
	}

	forward := func(target *url.URL) *httputil.ReverseProxy {
		return &httputil.ReverseProxy{
			Rewrite: func(r *httputil.ProxyRequest) {
				r.Out.URL.Scheme, r.Out.URL.Host = target.Scheme, target.Host
				r.Out.URL.Path, r.Out.URL.RawPath = target.Path+r.In.URL.Path, ""
				r.Out.Host = target.Host

				r.Out.Header.Del("Cookie")
				r.Out.Header.Del("Authorization")

				// Keep the visitor's address for PostHog's geolocation.
				r.Out.Header["X-Forwarded-For"] = r.In.Header["X-Forwarded-For"]
				r.SetXForwarded()
			},
			ModifyResponse: func(res *http.Response) error {
				res.Header.Del("Set-Cookie")

				return nil
			},
		}
	}

	toAPI, toAssets := forward(api), forward(assets)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, prefix+"/") {
				next.ServeHTTP(w, r)

				return
			}

			if r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodHead && r.Method != http.MethodOptions {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)

				return
			}

			// A router in front of us may have stripped the trailing slash from
			// the path; PostHog's paths end in one. The request line still has it.
			asked := r.URL.Path
			if u, err := url.ParseRequestURI(r.RequestURI); err == nil && u.Path == asked+"/" {
				asked = u.Path
			}

			rest := path.Clean("/" + strings.TrimPrefix(asked, prefix+"/"))
			if strings.HasSuffix(asked, "/") && rest != "/" {
				rest += "/"
			}

			in := r.Clone(r.Context())
			in.URL.Path, in.URL.RawPath = rest, ""
			in.Body = http.MaxBytesReader(w, r.Body, maxProxyBody)

			// The address goes upstream with the copy and is taken off r, so that
			// a log written from r does not have it. In this program the request
			// log reads the request httpx.ForLog has already cleaned; this keeps
			// the proxy right on its own. The header map is replaced, never
			// edited: the copy shares nothing with it.
			r.RemoteAddr = ""

			if len(r.Header.Values("X-Forwarded-For")) > 0 {
				kept := r.Header.Clone()
				kept.Del("X-Forwarded-For")
				r.Header = kept
			}

			if strings.HasPrefix(rest, "/static/") || strings.HasPrefix(rest, "/array/") {
				toAssets.ServeHTTP(w, in)

				return
			}

			toAPI.ServeHTTP(w, in)
		})
	}
}

// UIHost is the address of the PostHog app for an ingestion host: the
// library needs it when events go through a proxy. A host that is not
// PostHog Cloud is its own app.
func UIHost(host string) string {
	const suffix = ".i.posthog.com"

	if n := len(host) - len(suffix); n > 0 && host[n:] == suffix {
		return host[:n] + ".posthog.com"
	}

	return host
}
