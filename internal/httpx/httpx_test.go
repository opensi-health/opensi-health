package httpx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// serve runs one request through the middleware and returns what the handler
// saw and what the client got.
func serve(t *testing.T, o Options, r *http.Request, h func(e *Exchange, w http.ResponseWriter, r *http.Request)) (*Exchange, *httptest.ResponseRecorder) {
	t.Helper()

	var seen *Exchange

	rec := httptest.NewRecorder()

	Middleware(o)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = From(r.Context())

		if h != nil {
			h(seen, w, r)
		}
	})).ServeHTTP(rec, r)

	return seen, rec
}

func form(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/suggest", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	return r
}

func TestTheExchangeCarriesTheRequest(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "https://opensi.health/status/openai?range=7d&x=1&x=2", nil)
	r.Header.Set("X-API-Key", "k_1")
	r.Header.Set("HX-Request", "true")
	r.AddCookie(&http.Cookie{Name: "opensi_session", Value: "abc"})
	r.RemoteAddr = "203.0.113.9:4711"

	e, _ := serve(t, Options{}, r, nil)

	if e.Method != "GET" || e.Path != "/status/openai" || e.Host != "opensi.health" || e.IP != "203.0.113.9" {
		t.Errorf("exchange = %s %s host=%s ip=%s", e.Method, e.Path, e.Host, e.IP)
	}

	if e.Query.Get("range") != "7d" || len(e.Query["x"]) != 2 || e.Header.Get("X-API-Key") != "k_1" {
		t.Errorf("query = %v, header = %v", e.Query, e.Header)
	}

	if e.Cookie("opensi_session") != "abc" || e.Cookie("other") != "" {
		t.Errorf("cookie = %q / %q", e.Cookie("opensi_session"), e.Cookie("other"))
	}

	if !e.IsHTMX() || e.Form == nil || len(e.Form) != 0 || e.Body != nil {
		t.Errorf("htmx=%v form=%v body=%v", e.IsHTMX(), e.Form, e.Body)
	}
}

func TestFromAndWithNeverHandOutNilMaps(t *testing.T) {
	e := From(context.Background())
	if e == nil || e.Header == nil || e.Query == nil || e.Form == nil {
		t.Fatalf("From without an exchange = %+v", e)
	}

	// A handler run from a cron job or a test can call everything.
	e.SetHeader("X-A", "1")
	e.SetStatus(204)
	e.SetCookie(&http.Cookie{Name: "a", Value: "b"})

	if e.Cookie("x") != "" || e.IsHTMX() || !e.SameOrigin("https://opensi.health") || e.ResponseHeader("X-A") != "1" {
		t.Errorf("the empty exchange misbehaves")
	}

	if got := (&Exchange{}).ResponseHeader("X-A"); got != "" {
		t.Errorf("ResponseHeader before any header was set = %q", got)
	}

	mine := &Exchange{IP: "198.51.100.1"}
	got := From(With(context.Background(), mine))

	if got != mine || got.Header == nil || got.Query == nil || got.Form == nil {
		t.Fatalf("With did not attach a usable exchange: %+v", got)
	}

	// Test exchanges carry cookies in the Cookie header.
	mine.Header.Set("Cookie", "a=1; opensi_session=tok")

	if mine.Cookie("opensi_session") != "tok" || mine.Cookie("missing") != "" {
		t.Errorf("cookie from the header = %q", mine.Cookie("opensi_session"))
	}

	cookies := mine.ResponseCookies()
	if len(cookies) != 0 {
		t.Errorf("cookies = %v", cookies)
	}

	mine.SetCookie(&http.Cookie{Name: "s", Value: "v"})

	if c := mine.ResponseCookies(); len(c) != 1 || c[0].Name != "s" {
		t.Errorf("cookies = %v", c)
	}
}

func TestFormBodiesAreParsedAndStillReadable(t *testing.T) {
	e, _ := serve(t, Options{}, form("name=Acme+AI&url=https%3A%2F%2Facme.example&name=second"), func(_ *Exchange, _ http.ResponseWriter, r *http.Request) {
		// GoFr's ctx.Bind must still find the body.
		b, err := io.ReadAll(r.Body)
		if err != nil || string(b) != "name=Acme+AI&url=https%3A%2F%2Facme.example&name=second" {
			t.Errorf("the handler read %q, %v", b, err)
		}
	})

	if e.Form.Get("name") != "Acme AI" || e.Form.Get("url") != "https://acme.example" || len(e.Form["name"]) != 2 {
		t.Errorf("form = %v", e.Form)
	}

	// A form is parsed; it is not kept raw unless the path asks for it.
	if e.Body != nil {
		t.Errorf("raw body kept for a path that did not ask: %q", e.Body)
	}
}

func TestBodiesAreReadOnlyWhereTheyAreNeeded(t *testing.T) {
	const payload = `{"results":[]}`

	raw := Options{RawBody: []string{"/webhooks/", "/internal/ingest"}}

	tests := []struct {
		name     string
		method   string
		path     string
		ct       string
		body     string
		wantRaw  string
		wantForm string
	}{
		{"raw path keeps the exact bytes", "POST", "/internal/ingest", "application/json", payload, payload, ""},
		{"raw prefix", "POST", "/webhooks/stripe", "application/json", payload, payload, ""},
		{"raw path with a form body gets both", "POST", "/webhooks/x", "application/x-www-form-urlencoded", "a=1", "a=1", "1"},
		{"form with a charset", "POST", "/suggest", "application/x-www-form-urlencoded; charset=UTF-8", "a=1", "", "1"},
		{"JSON on an ordinary path is left to the handler", "POST", "/api/v1/report/openai", "application/json", payload, "", ""},
		{"PUT and PATCH forms are parsed too", "PUT", "/x", "application/x-www-form-urlencoded", "a=1", "", "1"},
		{"PATCH", "PATCH", "/x", "application/x-www-form-urlencoded", "a=1", "", "1"},
		{"a GET body is never read", "GET", "/internal/ingest", "application/x-www-form-urlencoded", "a=1", "", ""},
		{"a DELETE body is never read", "DELETE", "/webhooks/x", "application/x-www-form-urlencoded", "a=1", "", ""},
		{"a form that does not parse gives an empty form", "POST", "/suggest", "application/x-www-form-urlencoded", "a=%zz&b=2", "", ""},
		{"a path that only resembles a raw prefix", "POST", "/webhook", "application/json", payload, "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.ct)

			var left string

			e, rec := serve(t, raw, r, func(_ *Exchange, _ http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				left = string(b)
			})

			if rec.Code != 200 {
				t.Fatalf("status %d", rec.Code)
			}

			if string(e.Body) != tc.wantRaw {
				t.Errorf("raw body = %q, want %q", e.Body, tc.wantRaw)
			}

			if e.Form.Get("a") != tc.wantForm {
				t.Errorf("form a = %q, want %q", e.Form.Get("a"), tc.wantForm)
			}

			if left != tc.body {
				t.Errorf("the handler could read %q of %q", left, tc.body)
			}
		})
	}
}

func TestBodyCap(t *testing.T) {
	raw := Options{RawBody: []string{"/internal/ingest"}}

	post := func(path, ct string, n int) (*Exchange, int) {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("a", n)))
		r.Header.Set("Content-Type", ct)

		e, rec := serve(t, raw, r, nil)

		return e, rec.Code
	}

	e, code := post("/internal/ingest", "application/json", MaxBody)
	if code != 200 || len(e.Body) != MaxBody {
		t.Fatalf("a body of exactly MaxBody: status %d, %d bytes kept", code, len(e.Body))
	}

	if e, code = post("/internal/ingest", "application/json", MaxBody+1); code != http.StatusRequestEntityTooLarge || e != nil {
		t.Fatalf("MaxBody+1 on a raw path: status %d, handler ran = %v; want 413 and no handler", code, e != nil)
	}

	if e, code = post("/suggest", "application/x-www-form-urlencoded", MaxBody); code != 200 || e == nil {
		t.Fatalf("a form of exactly MaxBody: status %d", code)
	}

	if e, code = post("/suggest", "application/x-www-form-urlencoded", MaxBody+1); code != http.StatusRequestEntityTooLarge || e != nil {
		t.Fatalf("MaxBody+1 as a form: status %d, handler ran = %v; want 413 and no handler", code, e != nil)
	}
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
func (failingBody) Close() error             { return nil }

func TestABodyThatCannotBeReadIsRefused(t *testing.T) {
	r := form("")
	r.Body = failingBody{}

	e, rec := serve(t, Options{}, r, nil)
	if e != nil || rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, handler ran = %v", rec.Code, e != nil)
	}
}

func TestResponseHeadersCookiesAndStatus(t *testing.T) {
	tests := []struct {
		name     string
		override int
		written  int
		want     int
	}{
		{"201 of a POST becomes the status the handler asked for", 200, 201, 200},
		{"200 can be raised", 202, 200, 202},
		{"no override leaves the status alone", 0, 201, 201},
		{"a redirect is not overridden", 200, 303, 303},
		{"an error is not overridden", 200, 404, 404},
		{"a server error is not overridden", 200, 500, 500},
		{"299 is still a success", 200, 299, 200},
		{"300 is not", 200, 300, 300},
		{"199 is not", 200, 199, 199},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, rec := serve(t, Options{}, httptest.NewRequest("POST", "/x", nil), func(e *Exchange, w http.ResponseWriter, _ *http.Request) {
				e.SetHeader("Cache-Control", "no-store")
				e.SetHeader("cache-control", "private, no-store") // the last one wins, whatever the spelling
				e.SetCookie(&http.Cookie{Name: "a", Value: "1"})
				e.SetCookie(&http.Cookie{Name: "b", Value: "2"})

				if tc.override != 0 {
					e.SetStatus(tc.override)
				}

				w.WriteHeader(tc.written)
				w.WriteHeader(599) // a second WriteHeader is ignored
				_, _ = w.Write([]byte("body"))
			})

			if rec.Code != tc.want {
				t.Errorf("status %d, want %d", rec.Code, tc.want)
			}

			// Headers and cookies are applied whatever the status is.
			if got := rec.Header().Values("Cache-Control"); len(got) != 1 || got[0] != "private, no-store" {
				t.Errorf("Cache-Control = %v", got)
			}

			if got := rec.Result().Cookies(); len(got) != 2 || got[0].Name != "a" || got[1].Value != "2" {
				t.Errorf("cookies = %v", got)
			}

			if rec.Body.String() != "body" {
				t.Errorf("body = %q", rec.Body.String())
			}
		})
	}
}

func TestWriteWithoutWriteHeaderStillAppliesTheExchange(t *testing.T) {
	_, rec := serve(t, Options{}, httptest.NewRequest("GET", "/x", nil), func(e *Exchange, w http.ResponseWriter, _ *http.Request) {
		e.SetHeader("X-Cache", "hit")
		e.SetStatus(203)
		_, _ = w.Write([]byte("a"))
		_, _ = w.Write([]byte("b"))

		if f, ok := w.(http.Flusher); !ok {
			t.Error("the wrapped writer lost http.Flusher")
		} else {
			f.Flush()
		}

		if u, ok := w.(interface{ Unwrap() http.ResponseWriter }); !ok || u.Unwrap() == nil {
			t.Error("the wrapped writer cannot be unwrapped")
		}
	})

	if rec.Code != 203 || rec.Header().Get("X-Cache") != "hit" || rec.Body.String() != "ab" || !rec.Flushed {
		t.Fatalf("status %d, X-Cache %q, body %q, flushed %v", rec.Code, rec.Header().Get("X-Cache"), rec.Body.String(), rec.Flushed)
	}
}

// A header the handler sets replaces one an outer middleware already put on
// the response; that is how one route can loosen a site-wide header.
func TestAHandlerHeaderReplacesAnOuterOne(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	rec.Header().Set("X-Content-Type-Options", "nosniff")

	Middleware(Options{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		From(r.Context()).SetHeader("Content-Security-Policy", "frame-ancestors *")
		w.WriteHeader(200)
	})).ServeHTTP(rec, httptest.NewRequest("GET", "/embed/openai", nil))

	if got := rec.Header().Values("Content-Security-Policy"); len(got) != 1 || got[0] != "frame-ancestors *" {
		t.Errorf("Content-Security-Policy = %v", got)
	}

	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("a header the handler did not touch was lost")
	}
}

func TestSameOrigin(t *testing.T) {
	const base = "https://opensi.health"

	tests := []struct {
		name      string
		host      string
		base      string
		fetchSite string
		origin    string
		want      bool
	}{
		{"same-origin fetch", "opensi.health", base, "same-origin", "", true},
		{"typed into the address bar", "opensi.health", base, "none", "", true},
		{"a sibling subdomain", "opensi.health", base, "same-site", "", false},
		{"another site", "opensi.health", base, "cross-site", "", false},
		{"an unknown Sec-Fetch-Site value", "opensi.health", base, "SAME-ORIGIN", "", false},
		{"Sec-Fetch-Site wins over a matching Origin", "opensi.health", base, "cross-site", base, false},
		{"Sec-Fetch-Site wins over a foreign Origin", "opensi.health", base, "same-origin", "https://evil.example", true},

		{"neither header (curl, an API client)", "opensi.health", base, "", "", true},
		{"Origin equal to the Host header", "opensi.health", base, "", "https://opensi.health", true},
		{"Origin equal to the Host header, with a port", "localhost:8000", base, "", "http://localhost:8000", true},
		{"Origin equal to BASE_URL behind a proxy that rewrites Host", "10.0.0.5:8000", base, "", "https://opensi.health", true},
		{"a foreign Origin", "opensi.health", base, "", "https://evil.example", false},
		{"a look-alike Origin", "opensi.health", base, "", "https://opensi.health.evil.example", false},
		{"the same name on another port", "opensi.health", base, "", "https://opensi.health:8443", false},
		{"Origin: null (a sandboxed frame, a cross-origin redirect)", "opensi.health", base, "", "null", false},
		{"an Origin that does not parse", "opensi.health", base, "", "https://%zz", false},
		{"BASE_URL that does not parse", "opensi.health", "://", "", "https://evil.example", false},

		// A hostname is case-insensitive: an operator who writes
		// BASE_URL=https://OpenSI.Health must not lock every form out.
		{"BASE_URL in mixed case", "10.0.0.5:8000", "https://OpenSI.Health", "", "https://opensi.health", true},
		{"Host header in mixed case", "OpenSI.Health", "http://localhost:8000", "", "https://opensi.health", true},

		// With no host to compare against, an Origin without one must not
		// count as a match of "" with "".
		{"Origin: null with an empty BASE_URL", "opensi.health", "", "", "null", false},
		{"Origin: null with no Host header", "", base, "", "null", false},
		{"Origin without a host and an empty BASE_URL", "opensi.health", "", "", "file:///tmp/x.html", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := &Exchange{Host: tc.host, Header: http.Header{}}

			if tc.fetchSite != "" {
				e.Header.Set("Sec-Fetch-Site", tc.fetchSite)
			}

			if tc.origin != "" {
				e.Header.Set("Origin", tc.origin)
			}

			if got := e.SameOrigin(tc.base); got != tc.want {
				t.Errorf("SameOrigin = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClientIP(t *testing.T) {
	tests := []struct {
		name   string
		header string // configured CLIENT_IP_HEADER
		value  string // what the request carries in it
		remote string
		want   string
	}{
		{"no header configured: the socket", "", "", "203.0.113.9:4711", "203.0.113.9"},
		{"no header configured: a forged header is ignored", "", "198.51.100.1", "203.0.113.9:4711", "203.0.113.9"},
		{"header configured", "CF-Connecting-IP", "198.51.100.1", "10.0.0.1:55", "198.51.100.1"},
		{"the last of a comma list", "X-Forwarded-For", "192.0.2.66, 198.51.100.1", "10.0.0.1:55", "198.51.100.1"},
		{"a header of one address is never read as a list", "CF-Connecting-IP", "192.0.2.66, 198.51.100.1", "10.0.0.1:55", "10.0.0.1"},
		{"spaces around the value", "CF-Connecting-IP", "  198.51.100.1  ", "10.0.0.1:55", "198.51.100.1"},
		{"header configured but absent: the socket", "CF-Connecting-IP", "", "10.0.0.1:55", "10.0.0.1"},
		{"garbage falls back to the socket", "CF-Connecting-IP", "not-an-ip", "10.0.0.1:55", "10.0.0.1"},
		{"a host name is not an IP", "CF-Connecting-IP", "evil.example", "10.0.0.1:55", "10.0.0.1"},
		{"an IP with a port is not an IP", "CF-Connecting-IP", "198.51.100.1:80", "10.0.0.1:55", "10.0.0.1"},
		{"an empty last element", "X-Forwarded-For", "198.51.100.1, ", "10.0.0.1:55", "10.0.0.1"},
		{"IPv6 from the header", "CF-Connecting-IP", "2001:db8::1", "10.0.0.1:55", "2001:db8::1"},
		{"IPv6 is put in one spelling, so it is one rate-limit key", "CF-Connecting-IP", "2001:0DB8:0000:0000:0000:0000:0000:0001", "10.0.0.1:55", "2001:db8::1"},
		{"IPv6 socket", "", "", "[2001:db8::2]:4711", "2001:db8::2"},
		{"a socket address without a port is used as it is", "", "", "203.0.113.9", "203.0.113.9"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tc.remote

			if tc.value != "" {
				name := tc.header
				if name == "" {
					name = "CF-Connecting-IP"
				}

				r.Header.Set(name, tc.value)
			}

			if got, _ := clientIP(r, tc.header, 0); got != tc.want {
				t.Errorf("clientIP = %q, want %q", got, tc.want)
			}

			// The middleware puts the same value on the exchange.
			e, _ := serve(t, Options{IPHeader: tc.header}, r, nil)
			if e.IP != tc.want {
				t.Errorf("Exchange.IP = %q, want %q", e.IP, tc.want)
			}
		})
	}
}

// S11: the request log never holds the name of a submitted website.
func TestTheNameOfASubmittedWebsiteIsKeptOutOfTheLog(t *testing.T) {
	for path, want := range map[string]string{
		"/add/shop.example":                  "/add/REDACTED",
		"/add/shop.example/again?said=1":     "/add/REDACTED",
		"/site/shop.example":                 "/site/REDACTED",
		"/site/shop.example/owner":           "/site/REDACTED",
		"/site/shop.example/badge.svg?x=y":   "/site/REDACTED",
		"/site/shop%2eexample/owner":         "/site/REDACTED",
		"/api/v1/sites/shop.example":         "/api/v1/sites/REDACTED",
		"/add":                               "/add",
		"/add/":                              "/add/",
		"/address/of/something":              "/address/of/something",
		"/sites/shop":                        "/sites/shop",
		"/status/openai?window=7d":           "/status/openai?window=7d",
		"/status/site/openai":                "/status/site/openai",
		"/admin/sites?done=1":                "/admin/sites?done=1",
		"/track/this-is-no-longer-a-pattern": "/track/this-is-no-longer-a-pattern",
	} {
		r := httptest.NewRequest("GET", path, nil)

		var seen string

		inner := ForLog()(Middleware(Options{})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r.URL.RequestURI() })))
		inner.ServeHTTP(httptest.NewRecorder(), r)

		if r.RequestURI != want {
			t.Errorf("%s: the log would hold %q, want %q", path, r.RequestURI, want)
		}

		if seen != path {
			t.Errorf("%s: the handler read %q", path, seen)
		}

		if got := NamesSite(r.URL.Path); got != strings.HasSuffix(want, "REDACTED") {
			t.Errorf("%s: NamesSite is %v", path, got)
		}
	}
}

func TestErrorsCarryTheirStatus(t *testing.T) {
	for want, e := range map[int]Error{
		404: NotFound("a"), 400: BadRequest("a"), 401: Unauthorized("a"), 403: Forbidden("a"), 429: TooMany("a"),
	} {
		if e.StatusCode() != want || e.Error() != "a" {
			t.Errorf("%d: StatusCode() = %d, Error() = %q", want, e.StatusCode(), e.Error())
		}

		// GoFr reads the status through this interface, and callers find the
		// error behind a wrap.
		var sc interface{ StatusCode() int }
		if !errors.As(fmt.Errorf("wrapped: %w", e), &sc) || sc.StatusCode() != want {
			t.Errorf("%d cannot be found behind a wrap", want)
		}
	}
}

func TestHTMLAndBytes(t *testing.T) {
	if f := HTML([]byte("<p>")); f.ContentType != "text/html; charset=utf-8" || string(f.Content) != "<p>" {
		t.Errorf("HTML = %+v", f)
	}

	if f := Bytes("image/png", []byte{1}); f.ContentType != "image/png" || len(f.Content) != 1 {
		t.Errorf("Bytes = %+v", f)
	}
}

func TestTokenAndEqual(t *testing.T) {
	seen := map[string]bool{}

	for _, n := range []int{1, 16, 32} {
		for range 50 {
			tok := Token(n)
			if len(tok) != 2*n || strings.Trim(tok, "0123456789abcdef") != "" {
				t.Fatalf("Token(%d) = %q", n, tok)
			}

			if n > 1 && seen[tok] {
				t.Fatalf("Token(%d) repeated %q", n, tok)
			}

			seen[tok] = true
		}
	}

	if Token(0) != "" {
		t.Errorf("Token(0) = %q", Token(0))
	}

	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"secret", "secret", true}, {"secret", "Secret", false}, {"secret", "secre", false},
		{"", "", true}, {"", "x", false}, {"x", "", false},
	} {
		if got := Equal(tc.a, tc.b); got != tc.want {
			t.Errorf("Equal(%q, %q) = %v", tc.a, tc.b, got)
		}
	}
}

func TestLimiterWindows(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	l := NewLimiter(3, 10*time.Minute)
	l.SetClock(func() time.Time { return now })

	for i := range 3 {
		if !l.Allow("a") {
			t.Fatalf("event %d of 3 was refused", i+1)
		}
	}

	if l.Allow("a") {
		t.Fatal("the 4th event in a window was allowed")
	}

	// Keys are independent.
	if !l.Allow("b") {
		t.Fatal("another key was refused")
	}

	// One instant before the window ends it is still the same window.
	now = now.Add(10*time.Minute - time.Nanosecond)
	if l.Allow("a") {
		t.Fatal("allowed one nanosecond before the window ended")
	}

	// Exactly a window after its first event, the key starts again.
	now = now.Add(time.Nanosecond)

	for i := range 3 {
		if !l.Allow("a") {
			t.Fatalf("event %d of the next window was refused", i+1)
		}
	}

	if l.Allow("a") {
		t.Fatal("the 4th event of the next window was allowed")
	}
}

// The window is fixed and starts at a key's first event; refused events do
// not push it out.
func TestRefusedEventsDoNotExtendTheWindow(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	l := NewLimiter(1, time.Minute)
	l.SetClock(func() time.Time { return now })

	if !l.Allow("a") {
		t.Fatal("first event refused")
	}

	for range 5 {
		now = now.Add(10 * time.Second)

		if l.Allow("a") {
			t.Fatalf("allowed at +%s", now.Sub(time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)))
		}
	}

	now = now.Add(10 * time.Second) // +60s

	if !l.Allow("a") {
		t.Fatal("a visitor who kept trying is still locked out after the window")
	}
}

func TestLimiterWithNoAllowance(t *testing.T) {
	l := NewLimiter(0, time.Minute)
	if l.Allow("a") {
		t.Fatal("a limit of zero allowed an event")
	}
}

// The limiter keeps one bucket per key. Keys that went quiet are swept once a
// window, so what it holds is bounded by the keys seen in the last two windows.
func TestLimiterSweepsKeysThatWentQuiet(t *testing.T) {
	start := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	now := start
	l := NewLimiter(3, time.Minute)
	l.SetClock(func() time.Time { return now })

	held := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()

		return len(l.buckets)
	}

	for i := range 5000 {
		l.Allow(fmt.Sprintf("198.51.100.%d|openai", i))
	}

	if held() != 5000 {
		t.Fatalf("holding %d buckets, want 5000", held())
	}

	// Inside the window nothing is forgotten: forgetting would reset a limit.
	now = start.Add(59 * time.Second)
	l.Allow("fresh")

	if held() != 5001 {
		t.Fatalf("holding %d buckets inside the window, want 5001", held())
	}

	// After it, one more event from anyone sweeps the rest.
	now = start.Add(61 * time.Second)
	l.Allow("someone-else")

	if got := held(); got != 2 {
		t.Fatalf("holding %d buckets after the window, want 2 (the two live keys)", got)
	}

	// A swept key starts with a full allowance.
	for i := range 3 {
		if !l.Allow("198.51.100.0|openai") {
			t.Fatalf("event %d of a swept key was refused", i+1)
		}
	}
}

func TestLimiterIsSafeForConcurrentUse(t *testing.T) {
	l := NewLimiter(100, time.Minute)

	done := make(chan int, 8)

	for range 8 {
		go func() {
			n := 0

			for range 50 {
				if l.Allow("shared") {
					n++
				}
			}

			done <- n
		}()
	}

	total := 0
	for range 8 {
		total += <-done
	}

	if total != 100 {
		t.Fatalf("%d of 400 concurrent events were allowed, want exactly 100", total)
	}
}

func TestQueryValuesAreNotSharedWithTheRequest(t *testing.T) {
	r := httptest.NewRequest("GET", "/?a=1", nil)

	e, _ := serve(t, Options{}, r, nil)
	e.Query.Set("a", "changed")

	if got, _ := url.ParseQuery(r.URL.RawQuery); got.Get("a") != "1" {
		t.Fatalf("changing Exchange.Query rewrote the request: %v", got)
	}
}

// The request log is written by a middleware outside ours, from the request's
// RequestURI, after the handler returns. A sign-in, confirm or OAuth link
// carries its secret in the query, so the value is blanked there; the handler
// still reads the real one.
func TestSecretsInTheQueryAreKeptOutOfTheRequestLog(t *testing.T) {
	for _, tc := range []struct{ uri, logged, param, want string }{
		{"/auth/magic?token=0123456789abcdef", "/auth/magic?token=REDACTED", "token", "0123456789abcdef"},
		{"/newsletter/confirm?token=abc&utm=x", "/newsletter/confirm?token=REDACTED&utm=x", "token", "abc"},
		{"/auth/google/callback?state=s1&code=c1", "/auth/google/callback?code=REDACTED&state=REDACTED", "code", "c1"},
		{"/admin/issues?q=ann@example.com&state=all", "/admin/issues?q=REDACTED&state=REDACTED", "q", "ann@example.com"},
		{"/report-an-issue?about=website&name=acme", "/report-an-issue?about=website&name=REDACTED", "name", "acme"},
		{"/app/services/start?w=c2VhbGVk", "/app/services/start?w=REDACTED", "w", "c2VhbGVk"},
		{"/signin?next=%2Fapp%2Fservices%2Fstart%3Fw%3Dc2VhbGVk", "/signin?next=%2Fapp%2Fservices%2Fstart", "next", "/app/services/start?w=c2VhbGVk"},
		{"/tools?q=claude", "/tools?q=claude", "q", "claude"},
		{"/status/openai", "/status/openai", "token", ""},
		{"/auth/magic?token=", "/auth/magic?token=", "token", ""},
	} {
		var seen, logged string

		inner := ForLog()(Middleware(Options{})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			seen = From(r.Context()).Query.Get(tc.param)
		})))

		// Stands in for GoFr's logging middleware.
		outer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inner.ServeHTTP(w, r)
			logged = r.RequestURI
		})

		req := httptest.NewRequest(http.MethodGet, tc.uri, nil)
		outer.ServeHTTP(httptest.NewRecorder(), req)

		if logged != tc.logged {
			t.Errorf("%s: the log would show %q, want %q", tc.uri, logged, tc.logged)
		}

		if seen != tc.want {
			t.Errorf("%s: the handler read %q, want %q", tc.uri, seen, tc.want)
		}
	}
}

// logged is what GoFr's request log would record as the client address. It
// follows getIPAddress in gofr.dev v1.62.0
// (pkg/gofr/http/middleware/logger.go): the first entry of X-Forwarded-For,
// else RemoteAddr.
func logged(r *http.Request) string {
	xff := r.Header.Get("X-Forwarded-For")
	if i := strings.IndexByte(xff, ','); i >= 0 {
		xff = xff[:i]
	}

	if xff == "" {
		xff = r.RemoteAddr
	}

	return strings.TrimSpace(xff)
}

// The privacy page says a visitor's address is never written to disk. GoFr's
// request log is written by a middleware outside this one, after the handler
// has returned, from the same request: what it would read must be empty,
// while the handler and the rate limits still see the address.
func TestTheVisitorAddressIsKeptOutOfTheRequestLog(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ipHeader string // the configured CLIENT_IP_HEADER
		headers  map[string]string
		remote   string
		wantIP   string // what the Exchange carries for the rate limits
	}{
		{"socket address only", "", nil, "203.0.113.9:4711", "203.0.113.9"},
		{"a forwarded header nobody trusts", "", map[string]string{"X-Forwarded-For": "198.51.100.7, 10.0.0.2"}, "203.0.113.9:4711", "203.0.113.9"},
		{"the forwarded header is the trusted one", "X-Forwarded-For", map[string]string{"X-Forwarded-For": "192.0.2.66, 198.51.100.7"}, "10.0.0.1:55", "198.51.100.7"},
		{"another trusted header", "CF-Connecting-IP", map[string]string{"CF-Connecting-IP": "198.51.100.8", "X-Forwarded-For": "198.51.100.8"}, "10.0.0.1:55", "198.51.100.8"},
		{"an IPv6 socket", "", nil, "[2001:db8::1]:4711", "2001:db8::1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				seenIP, innerRemote, innerXFF, innerUA string
				entry                                  string
			)

			inner := ForLog()(Middleware(Options{IPHeader: tc.ipHeader})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				seenIP = From(r.Context()).IP
				// Whatever runs inside still reads the request as it came.
				innerRemote, innerXFF, innerUA = r.RemoteAddr, r.Header.Get("X-Forwarded-For"), r.UserAgent()

				if got := From(r.Context()).Header.Get("X-Forwarded-For"); got != tc.headers["X-Forwarded-For"] {
					t.Errorf("the Exchange header reads %q, want %q", got, tc.headers["X-Forwarded-For"])
				}
			})))

			// Stands in for GoFr's logging middleware: it reads the request
			// after the handler has returned.
			outer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				inner.ServeHTTP(w, r)
				entry = logged(r)

				if r.UserAgent() != "smoke/1" || r.Header.Get("Connection") != "keep-alive" {
					t.Errorf("headers other than the address were changed: %v", r.Header)
				}
			})

			req := httptest.NewRequest(http.MethodPost, "/report/openai", nil)
			req.RemoteAddr = tc.remote
			req.Header.Set("User-Agent", "smoke/1")
			req.Header.Set("Connection", "keep-alive")

			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}

			outer.ServeHTTP(httptest.NewRecorder(), req)

			if entry != "" {
				t.Errorf("the request log would record the address %q", entry)
			}

			if seenIP != tc.wantIP {
				t.Errorf("the handler's rate-limit key is %q, want %q", seenIP, tc.wantIP)
			}

			if innerRemote != tc.remote || innerXFF != tc.headers["X-Forwarded-For"] || innerUA != "smoke/1" {
				t.Errorf("the handler read remote=%q xff=%q ua=%q", innerRemote, innerXFF, innerUA)
			}
		})
	}
}

// A request refused before the handler runs (the body is too large) is logged
// too, and its address must be as absent.
func TestTheVisitorAddressIsKeptOutOfTheLogOfARefusedRequest(t *testing.T) {
	inner := ForLog()(Middleware(Options{})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the handler ran")
	})))

	req := form(strings.Repeat("a", MaxBody+2))
	req.RemoteAddr = "203.0.113.9:4711"
	req.Header.Set("X-Forwarded-For", "198.51.100.7")

	rec := httptest.NewRecorder()
	inner.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d", rec.Code)
	}

	if got := logged(req); got != "" {
		t.Errorf("the request log would record the address %q", got)
	}
}

// A path in SmallForms takes a smaller form than the rest.
func TestSmallFormsAreSmaller(t *testing.T) {
	h := Middleware(Options{SmallForms: []string{"/alerts/"}})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	for _, tc := range []struct {
		path string
		size int
		want int
	}{
		{"/alerts/connect", SmallForm, http.StatusNoContent},
		{"/alerts/connect", SmallForm + 1, http.StatusRequestEntityTooLarge},
		{"/app/alerts", SmallForm + 1, http.StatusNoContent},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader("a="+strings.Repeat("x", tc.size-2)))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != tc.want {
			t.Errorf("%s with %d bytes: %d, want %d", tc.path, tc.size, w.Code, tc.want)
		}
	}
}

// A file is taken on the paths that ask for one, and nowhere else.
func TestAFileIsTakenOnlyWhereItIsAskedFor(t *testing.T) {
	var got *Exchange

	h := Middleware(Options{Uploads: []string{"/sponsor"}})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = From(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))

	for _, c := range []struct {
		path string
		size int
		file int
		over bool
	}{
		{"/sponsor", 100, 100, false},
		{"/sponsor", 2 << 20, 2 << 20, false},
		{"/sponsor", MaxUpload, 0, true},
		{"/sponsor/pay", 100, 0, false},
		{"/account", 100, 0, false},
	} {
		var b bytes.Buffer

		m := multipart.NewWriter(&b)
		_ = m.WriteField("name", "Acme")
		f, _ := m.CreateFormFile("logo", "../../evil.png")
		_, _ = f.Write(bytes.Repeat([]byte("x"), c.size))
		_ = m.Close()

		req := httptest.NewRequest(http.MethodPost, c.path, &b)
		req.Header.Set("Content-Type", m.FormDataContentType())
		h.ServeHTTP(httptest.NewRecorder(), req)

		if len(got.File) != c.file || got.TooLarge != c.over || (got.Form.Get("name") == "Acme") != (c.file > 0) {
			t.Errorf("%s with %d bytes: a file of %d, too large %v, form %v", c.path, c.size, len(got.File), got.TooLarge, got.Form)
		}
	}

	for _, ct := range []string{"multipart/form-data", "multipart/form-data; boundary=", "multipart/form-data; boundary=x"} {
		req := httptest.NewRequest(http.MethodPost, "/sponsor", strings.NewReader("--y\r\nbroken"))
		req.Header.Set("Content-Type", ct)
		h.ServeHTTP(httptest.NewRecorder(), req)

		if len(got.File)+len(got.Form) != 0 {
			t.Errorf("%q: %v", ct, got.Form)
		}
	}
}

// While the page is closed its form is not read at all.
func TestNoFileIsReadWhileThePageIsClosed(t *testing.T) {
	open := false

	var got *Exchange

	h := Middleware(Options{Uploads: []string{"/sponsor"}, UploadsOpen: func() bool { return open }})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = From(r.Context())
	}))

	for _, open = range []bool{false, true} {
		body := strings.NewReader("--x\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\nAcme\r\n--x--\r\n")
		size := body.Len()

		req := httptest.NewRequest(http.MethodPost, "/sponsor", body)
		req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
		h.ServeHTTP(httptest.NewRecorder(), req)

		if read := body.Len() != size; read != open || (got.Form.Get("name") == "Acme") != open {
			t.Errorf("open %v: read %v, form %v", open, read, got.Form)
		}
	}
}

// A form with a file is held in memory, so only a few are read at once. One
// more is turned away, and a place is free again when another is done.
func TestOnlySoManyFilesAtOnce(t *testing.T) {
	h := Middleware(Options{Uploads: []string{"/sponsor"}})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	send := func(body io.Reader) int {
		req := httptest.NewRequest(http.MethodPost, "/sponsor", body)
		req.Header.Set("Content-Type", "multipart/form-data; boundary=x")

		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		return w.Code
	}

	var (
		wg   sync.WaitGroup
		open []*io.PipeWriter
	)

	for range maxUploads {
		r, w := io.Pipe()
		open = append(open, w)

		wg.Go(func() { send(r) })

		_, _ = w.Write([]byte("-")) // it is being read once this returns
	}

	if got := send(strings.NewReader("--x--")); got != http.StatusServiceUnavailable {
		t.Errorf("one too many: %d", got)
	}

	for _, w := range open {
		_ = w.Close()
	}

	wg.Wait()

	if got := send(strings.NewReader("--x--")); got != http.StatusNoContent {
		t.Errorf("after them: %d", got)
	}
}

// On a quiet site nobody comes after a visitor whose window is over, and
// their address is forgotten all the same.
func TestLimiterForgetsAnAddressOnAQuietSite(t *testing.T) {
	l := NewLimiter(3, 30*time.Millisecond)
	l.Allow("203.0.113.5")

	held := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()

		return len(l.buckets)
	}

	for end := time.Now().Add(5 * time.Second); held() > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("an address is held long after its window")
		}
	}

	if l.Allow("203.0.113.6"); held() != 1 {
		t.Error("the limiter stopped counting")
	}
}

func TestRefundTakesBackOneEvent(t *testing.T) {
	l := NewLimiter(1, time.Minute)
	l.Refund("a")
	l.Allow("a")
	l.Refund("a")

	if !l.Allow("a") || l.Allow("a") {
		t.Error("a refund is worth more or less than one event")
	}
}

// The form of a page that is closed is not read, however large it is.
func TestTheFormOfAClosedPageIsLeftUnread(t *testing.T) {
	open := false

	var got *Exchange

	h := Middleware(Options{Unread: []string{"/sponsor"}, UploadsOpen: func() bool { return open }})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = From(r.Context())
	}))

	for _, open = range []bool{false, true} {
		body := strings.NewReader("name=Acme")
		size := body.Len()

		req := httptest.NewRequest(http.MethodPost, "/sponsor", body)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		h.ServeHTTP(httptest.NewRecorder(), req)

		if read := body.Len() != size; read != open || (got.Form.Get("name") == "Acme") != open {
			t.Errorf("open %v: read %v, form %v", open, read, got.Form)
		}
	}

	open, got = false, nil
	req := httptest.NewRequest(http.MethodPost, "/sponsor", strings.NewReader(strings.Repeat("a", MaxBody+1)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK || got == nil {
		t.Errorf("a large form got %d", w.Code)
	}
}
