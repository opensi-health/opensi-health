package analytics

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type seen struct {
	method, path, query, host, body, cookie, auth, forwarded string
}

func upstream(t *testing.T, name string, got *[]seen) *httptest.Server {
	t.Helper()

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*got = append(*got, seen{r.Method, r.URL.Path, r.URL.RawQuery, r.Host, string(b), r.Header.Get("Cookie"), r.Header.Get("Authorization"), r.Header.Get("X-Forwarded-For")})

		w.Header().Set("Set-Cookie", "upstream=1")
		w.Header().Set("X-From", name)
		_, _ = io.WriteString(w, name+" answered "+r.URL.Path)
	}))
	t.Cleanup(s.Close)

	return s
}

func TestProxySendsEachPathToItsUpstream(t *testing.T) {
	var api, assets []seen

	apiSrv, assetSrv := upstream(t, "api", &api), upstream(t, "assets", &assets)

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})

	h := Proxy("/pulse", apiSrv.URL, assetSrv.URL)(next)

	do := func(method, target, body string, header map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r.RemoteAddr = "203.0.113.7:4000"

		for k, v := range header {
			r.Header.Set(k, v)
		}

		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)

		return w
	}

	// The library and the remote config come from the assets host.
	for _, p := range []string{"/pulse/static/array.js", "/pulse/static/1.2.3/recorder.js", "/pulse/array/phc_x/config.js"} {
		assets = nil

		res := do("GET", p, "", nil)
		if res.Code != 200 || len(assets) != 1 || assets[0].path != strings.TrimPrefix(p, "/pulse") {
			t.Fatalf("%s: %d, the assets host saw %+v", p, res.Code, assets)
		}

		if want := strings.TrimPrefix(assetSrv.URL, "http://"); assets[0].host != want {
			t.Errorf("%s: Host %q, want the assets host %q", p, assets[0].host, want)
		}

		if res.Body.String() != "assets answered "+assets[0].path || res.Header().Get("X-From") != "assets" {
			t.Errorf("%s: the answer is not the upstream's: %q", p, res.Body.String())
		}
	}

	// Everything else goes to the ingestion host, body and query untouched,
	// and without anything that identifies the visitor to us.
	res := do("POST", "/pulse/i/v0/e/?ip=0&compression=gzip-js", "payload-bytes", map[string]string{
		"Cookie": "opensi_session=secret", "Authorization": "Bearer secret", "X-Forwarded-For": "198.51.100.9",
	})

	if res.Code != 200 || len(api) != 1 {
		t.Fatalf("event post: %d, the ingestion host saw %+v", res.Code, api)
	}

	got := api[0]
	if got.method != "POST" || got.path != "/i/v0/e/" || got.query != "ip=0&compression=gzip-js" || got.body != "payload-bytes" {
		t.Errorf("the ingestion host saw %+v", got)
	}

	if want := strings.TrimPrefix(apiSrv.URL, "http://"); got.host != want {
		t.Errorf("Host %q, want the ingestion host %q", got.host, want)
	}

	if got.cookie != "" || got.auth != "" {
		t.Errorf("the visitor's cookie or credentials went upstream: %q %q", got.cookie, got.auth)
	}

	if !strings.HasPrefix(got.forwarded, "198.51.100.9") {
		t.Errorf("X-Forwarded-For %q does not keep the visitor's address", got.forwarded)
	}

	if res.Header().Get("Set-Cookie") != "" {
		t.Errorf("an upstream cookie was set on our domain: %q", res.Header().Get("Set-Cookie"))
	}

	// A path that is not ours is not touched, whatever it looks like.
	api, assets = nil, nil

	for _, p := range []string{"/", "/pulsed/static/array.js", "/static/array.js", "/pulse"} {
		if res := do("GET", p, "", nil); res.Code != http.StatusTeapot {
			t.Errorf("%s: %d, want it left to the site", p, res.Code)
		}
	}

	// Only what the library uses is forwarded.
	for _, m := range []string{"PUT", "DELETE", "PATCH"} {
		if res := do(m, "/pulse/i/v0/e/", "", nil); res.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d, want 405", m, res.Code)
		}
	}

	if len(api)+len(assets) != 0 {
		t.Errorf("a refused or foreign request reached an upstream: %+v %+v", api, assets)
	}

	// A path cannot climb out of the prefix or name another host.
	for _, p := range []string{"/pulse/../admin", "/pulse//evil.example/x", "/pulse/static/../../x"} {
		api, assets = nil, nil

		r := httptest.NewRequest("GET", "http://opensi.test/", nil)
		r.URL.Path = p
		r.RemoteAddr = "203.0.113.7:4000"

		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)

		for _, s := range append(api, assets...) {
			if strings.Contains(s.path, "..") || !strings.HasPrefix(s.path, "/") || strings.HasPrefix(s.path, "//") {
				t.Errorf("%s reached an upstream as %q", p, s.path)
			}
		}
	}
}

func TestProxyIsOffWithoutBothHosts(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })

	for _, hosts := range [][2]string{{"", ""}, {"https://us.i.posthog.com", ""}, {"", "https://us-assets.i.posthog.com"}, {"javascript:alert(1)", "https://a.example"}} {
		w := httptest.NewRecorder()
		Proxy("/pulse", hosts[0], hosts[1])(next).ServeHTTP(w, httptest.NewRequest("GET", "/pulse/static/array.js", nil))

		if w.Code != http.StatusTeapot {
			t.Errorf("hosts %v: %d, want the request left to the site", hosts, w.Code)
		}
	}
}

func TestUIHost(t *testing.T) {
	for host, want := range map[string]string{
		"https://us.i.posthog.com": "https://us.posthog.com",
		"https://eu.i.posthog.com": "https://eu.posthog.com",
		"https://ph.example.com":   "https://ph.example.com",
		"":                         "",
	} {
		if got := UIHost(host); got != want {
			t.Errorf("UIHost(%q) = %q, want %q", host, got, want)
		}
	}
}

// A router in front of the proxy may strip the trailing slash from the path
// (GoFr does). PostHog's paths end in one, so the proxy reads it back from
// the request line.
func TestProxyKeepsTheTrailingSlashARouterStripped(t *testing.T) {
	var api, assets []seen

	apiSrv, assetSrv := upstream(t, "api", &api), upstream(t, "assets", &assets)
	h := Proxy("/pulse", apiSrv.URL, assetSrv.URL)(http.NotFoundHandler())

	for line, want := range map[string]string{"/pulse/e/?ip=0": "/e/", "/pulse/i/v0/e/": "/i/v0/e/", "/pulse/flags/?v=2": "/flags/", "/pulse/decide": "/decide"} {
		api = nil

		r := httptest.NewRequest("POST", line, strings.NewReader("{}"))
		r.URL.Path = strings.TrimSuffix(r.URL.Path, "/")

		h.ServeHTTP(httptest.NewRecorder(), r)

		if len(api) != 1 || api[0].path != want {
			t.Errorf("%s: the ingestion host saw %+v, want the path %s", line, api, want)
		}
	}
}

// The request log is written after the handler returns, from the request it
// was given. A proxied request must not leave the visitor's address there,
// while PostHog still receives it for geolocation.
func TestProxyKeepsTheVisitorsAddressOutOfOurLog(t *testing.T) {
	var api, assets []seen

	apiSrv, assetSrv := upstream(t, "api", &api), upstream(t, "assets", &assets)
	h := Proxy("/pulse", apiSrv.URL, assetSrv.URL)(http.NotFoundHandler())

	r := httptest.NewRequest("POST", "/pulse/e/", strings.NewReader("{}"))
	r.RemoteAddr = "203.0.113.7:4000"
	r.Header.Set("X-Forwarded-For", "198.51.100.9")

	h.ServeHTTP(httptest.NewRecorder(), r)

	if r.RemoteAddr != "" || r.Header.Get("X-Forwarded-For") != "" {
		t.Errorf("the logged request still carries the address: RemoteAddr %q, X-Forwarded-For %q", r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	}

	if len(api) != 1 || !strings.HasPrefix(api[0].forwarded, "198.51.100.9") || !strings.Contains(api[0].forwarded, "203.0.113.7") {
		t.Errorf("PostHog did not receive the visitor's address: %+v", api)
	}
}
