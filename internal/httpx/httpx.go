// Package httpx is the thin layer between GoFr handlers and the parts of HTTP
// that GoFr's Request and response types do not expose: request headers and
// cookies, the caller's IP, raw webhook bodies, and response headers, cookies
// and status codes for full HTML pages.
//
// Handlers stay ordinary GoFr handlers, func(ctx *gofr.Context) (any, error).
// The middleware puts an Exchange in the request context; httpx.From(ctx)
// fetches it.
package httpx

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"gofr.dev/pkg/gofr/http/response"
)

type ctxKey struct{}

// MaxBody is the largest body the middleware will buffer.
const MaxBody = 1 << 20

// SmallForm is the largest form taken on the paths in Options.SmallForms.
const SmallForm = 64 << 10

// MaxUpload is the largest form with a file in it, taken only on the paths in
// Options.Uploads.
const MaxUpload = 2<<20 + SmallForm

// maxUploads is how many such forms are read at once, uploadTime how long one
// may take.
const (
	maxUploads = 6
	uploadTime = time.Minute
)

// Exchange is one request and the response metadata a handler wants to set.
type Exchange struct {
	Method string
	Path   string
	Host   string
	Query  url.Values
	Header http.Header
	IP     string
	// Form holds a parsed application/x-www-form-urlencoded body.
	Form url.Values
	// File is the first file of a form sent to a path in Options.Uploads. Its
	// name and what the browser calls it are not kept: nothing may go by them.
	File []byte
	// TooLarge is set when such a form was over MaxUpload. It is then empty.
	TooLarge bool
	// Body is the raw body, kept only for the paths in Options.RawBody, where
	// a signature has to be checked against the exact bytes.
	Body []byte

	req      *http.Request
	ipHeader string // Options.IPHeader
	ipHops   int    // Options.IPHops

	mu      sync.Mutex
	out     http.Header
	cookies []*http.Cookie
	status  int
	memo    map[string]any
}

// Once returns what build made for this request under key, and builds it the
// first time.
func (e *Exchange) Once(key string, build func() any) any {
	e.mu.Lock()
	defer e.mu.Unlock()

	v, ok := e.memo[key]
	if !ok {
		if e.memo == nil {
			e.memo = map[string]any{}
		}

		v = build()
		e.memo[key] = v
	}

	return v
}

// From returns the Exchange for this request. It never returns nil, so a
// handler called from a test or a cron job can use it without checks.
func From(ctx context.Context) *Exchange {
	if e, ok := ctx.Value(ctxKey{}).(*Exchange); ok {
		return e
	}

	return &Exchange{Header: http.Header{}, Query: url.Values{}, Form: url.Values{}}
}

// With attaches an Exchange to a context. Tests use it.
func With(ctx context.Context, e *Exchange) context.Context {
	if e.Header == nil {
		e.Header = http.Header{}
	}

	if e.Query == nil {
		e.Query = url.Values{}
	}

	if e.Form == nil {
		e.Form = url.Values{}
	}

	return context.WithValue(ctx, ctxKey{}, e)
}

// Cookie returns a request cookie's value, or "".
func (e *Exchange) Cookie(name string) string {
	if e.req != nil {
		if c, err := e.req.Cookie(name); err == nil {
			return c.Value
		}

		return ""
	}

	// Test exchanges carry cookies in the Cookie header.
	r := http.Request{Header: e.Header}
	if c, err := r.Cookie(name); err == nil {
		return c.Value
	}

	return ""
}

// SetHeader sets a response header.
func (e *Exchange) SetHeader(k, v string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.out == nil {
		e.out = http.Header{}
	}

	e.out.Set(k, v)
}

// SetCookie adds a response cookie.
func (e *Exchange) SetCookie(c *http.Cookie) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.cookies = append(e.cookies, c)
}

// SetStatus overrides the status GoFr would pick for a successful response
// (GoFr answers every successful POST with 201).
func (e *Exchange) SetStatus(code int) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.status = code
}

// Status returns the status set with SetStatus, or 0. Tests use it.
func (e *Exchange) Status() int {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.status
}

// ResponseHeader returns a response header set so far. Tests use it.
func (e *Exchange) ResponseHeader(k string) string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.out.Get(k)
}

// ResponseCookies returns the cookies set so far. Tests use it.
func (e *Exchange) ResponseCookies() []*http.Cookie {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]*http.Cookie(nil), e.cookies...)
}

// IsHTMX reports whether the request came from HTMX and wants a fragment.
func (e *Exchange) IsHTMX() bool { return e.Header.Get("HX-Request") == "true" }

// SameOrigin reports whether a state-changing request came from our own
// pages. Public pages are cached and shared between visitors, so they cannot
// carry a per-visitor CSRF token; refusing cross-site POSTs gives the same
// protection. Requests with neither header (curl, API clients) are allowed:
// they carry no ambient browser credentials worth forging.
func (e *Exchange) SameOrigin(baseURL string) bool {
	if s := e.Header.Get("Sec-Fetch-Site"); s != "" {
		return s == "same-origin" || s == "none"
	}

	origin := e.Header.Get("Origin")
	if origin == "" {
		return true
	}

	// "Origin: null" (a sandboxed frame, a cross-origin redirect) has no host,
	// and must not match a request or a BASE_URL that has none either.
	o, err := url.Parse(origin)
	if err != nil || o.Host == "" {
		return false
	}

	// Host names are case-insensitive.
	if strings.EqualFold(o.Host, e.Host) {
		return true
	}

	b, err := url.Parse(baseURL)

	return err == nil && strings.EqualFold(b.Host, o.Host)
}

// Options configure the middleware.
type Options struct {
	// IPHeader names the header that carries the client IP when a trusted
	// proxy sits in front (for Cloudflare, "CF-Connecting-IP"). Empty means
	// the socket address is used. Never set it without a proxy that writes
	// the header, or any client can pick its own rate-limit key.
	IPHeader string
	// IPHops is the visitor's place in a header that holds a list, counted
	// from the right: how many addresses the proxies in front of the server
	// add. What a visitor writes into the header before the first of them is
	// further left. 0 is 1.
	IPHops int
	// Errorf, when set, is told once that IPHops does not fit a list. It is
	// never given an address.
	Errorf func(format string, args ...any)
	// RawBody lists path prefixes whose raw body is kept on the Exchange.
	RawBody []string
	// SmallForms lists path prefixes that take a form of at most SmallForm.
	SmallForms []string
	// Uploads lists the paths, whole, that take a form with a file in it.
	Uploads []string
	// UploadsOpen reports whether those paths take one now. nil means always.
	UploadsOpen func() bool
	// Unread lists the paths, whole, whose form is left unread while
	// UploadsOpen says no: what is closed reads nothing that is sent to it.
	Unread []string
}

// ForLog makes the request GoFr's request log reads hold no link secret and no
// visitor address. It goes outermost, so that every answer is logged alike,
// whichever of our middleware gives it. What runs inside gets a copy made
// before the cleaning, with the request line and the address as they came: the
// analytics proxy, the handlers and the rate limits read them.
func ForLog() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			kept := r.WithContext(r.Context())

			redactURI(r)
			hideAddress(r)
			next.ServeHTTP(w, kept)
		})
	}
}

// Middleware builds the GoFr middleware.
func Middleware(o Options) func(http.Handler) http.Handler {
	var (
		told    sync.Once
		uploads = make(chan struct{}, maxUploads)
	)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip, amiss := clientIP(r, o.IPHeader, o.IPHops)
			if amiss != "" && o.Errorf != nil {
				told.Do(func() {
					o.Errorf("the visitor's address, place %d from the right in %s: %s. Either CLIENT_IP_HOPS does not fit, or the request did not come "+
						"through every proxy. /admin/config shows which number is right. This is said once", max(o.IPHops, 1), o.IPHeader, amiss)
				})
			}

			e := &Exchange{
				Method: r.Method, Path: r.URL.Path, Host: r.Host, Query: r.URL.Query(),
				Header: r.Header, IP: ip, Form: url.Values{}, req: r, ipHeader: o.IPHeader, ipHops: o.IPHops,
			}

			r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, e))
			e.req = r

			if r.Body != nil && (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch) {
				if slices.Contains(o.Unread, r.URL.Path) && o.UploadsOpen != nil && !o.UploadsOpen() {
					r.Body = http.NoBody
				}

				raw := false

				for _, p := range o.RawBody {
					if strings.HasPrefix(r.URL.Path, p) {
						raw = true
						break
					}
				}

				ct := r.Header.Get("Content-Type")
				form := strings.HasPrefix(ct, "application/x-www-form-urlencoded")

				if slices.Contains(o.Uploads, r.URL.Path) && strings.HasPrefix(ct, "multipart/form-data") && (o.UploadsOpen == nil || o.UploadsOpen()) {
					// Each is held in memory, so there are only so many at once,
					// and none for long.
					select {
					case uploads <- struct{}{}:
					default:
						w.Header().Set("Retry-After", "10")
						http.Error(w, "Many files are coming in right now. Go back and send it again in a few seconds.", http.StatusServiceUnavailable)

						return
					}

					func() {
						defer func() { <-uploads }()

						// Without support for it in w there is only the limit above.
						within := http.NewResponseController(w)
						_ = within.SetReadDeadline(time.Now().Add(uploadTime))

						defer func() { _ = within.SetReadDeadline(time.Time{}) }()

						e.readUpload(r)
					}()
				}

				limit := MaxBody

				for _, p := range o.SmallForms {
					if strings.HasPrefix(r.URL.Path, p) {
						limit = SmallForm

						break
					}
				}

				if raw || form {
					b, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
					_ = r.Body.Close()

					if err != nil || len(b) > limit {
						http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
						return
					}

					// Hand GoFr an unread copy so ctx.Bind still works.
					r.Body = io.NopCloser(bytes.NewReader(b))

					if raw {
						e.Body = b
					}

					if form {
						if v, err := url.ParseQuery(string(b)); err == nil {
							e.Form = v
						}
					}
				}
			}

			next.ServeHTTP(&writer{ResponseWriter: w, e: e}, r)
		})
	}
}

// readUpload reads a form with a file in it, whole and in memory: nothing is
// written to a disk. A form that is broken is an empty one.
func (e *Exchange) readUpload(r *http.Request) {
	b, err := io.ReadAll(io.LimitReader(r.Body, MaxUpload+1))
	if err == nil && len(b) > MaxUpload {
		// The rest is read and thrown away, up to a point: a browser that is
		// still sending does not see the answer.
		_, _ = io.CopyN(io.Discard, r.Body, 8*MaxUpload)
		e.TooLarge = true
	}

	_ = r.Body.Close()
	r.Body = http.NoBody

	if err != nil || e.TooLarge {
		return
	}

	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return
	}

	form, err := multipart.NewReader(bytes.NewReader(b), params["boundary"]).ReadForm(MaxUpload)
	if err != nil {
		return
	}

	defer func() { _ = form.RemoveAll() }()

	e.Form = url.Values(form.Value)

	names := slices.Sorted(maps.Keys(form.File))
	if len(names) == 0 {
		return
	}

	f, err := form.File[names[0]][0].Open()
	if err != nil {
		return
	}

	e.File, _ = io.ReadAll(f)
	_ = f.Close()
}

// singleAddress are the headers that hold one address and never a list.
var singleAddress = map[string]bool{
	"Cf-Connecting-Ip": true, "Cf-Connecting-Ipv6": true, "True-Client-Ip": true, "X-Real-Ip": true, "Fly-Client-Ip": true,
	"Fastly-Client-Ip": true, "Do-Connecting-Ip": true, "X-Client-Ip": true, "X-Appengine-User-Ip": true,
}

// HoldsList reports whether a header may hold a list of addresses, one from
// each proxy, as X-Forwarded-For does. A name we do not know may.
func HoldsList(header string) bool {
	return header != "" && !singleAddress[http.CanonicalHeaderKey(header)]
}

// What clientIP says of a place in a list that does not give an address, or
// gives one that is hardly a visitor's.
const (
	tooShort   = "the list is shorter than that"
	unreadable = "what stands there is no address"
	inside     = "a private address stands there, and a public one further left"
)

// clientIP reads the visitor's address: the header's, else the socket's. In a
// list it counts from the right (Options.IPHops). A list with fewer addresses
// than that gives its last one, which the proxy nearest to us wrote. amiss
// says what is wrong with the place in the list, or "".
func clientIP(r *http.Request, header string, hops int) (ip, amiss string) {
	if list := addressList(r, header); list != nil {
		at := len(list) - max(hops, 1)
		if at < 0 {
			at, amiss = len(list)-1, tooShort
		}

		a := listed(list[at])

		switch {
		case a == nil:
			amiss = unreadable
		case amiss == "" && private(a) && slices.ContainsFunc(list[:at], func(s string) bool { b := listed(s); return b != nil && !private(b) }):
			amiss = inside
		}

		if a != nil {
			return a.String(), amiss
		}
	} else if header != "" && !HoldsList(header) {
		if a := net.ParseIP(strings.TrimSpace(r.Header.Get(header))); a != nil {
			return a.String(), ""
		}
	}

	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr, amiss
	}

	return host, amiss
}

// addressList is what a header that may hold a list holds, or nil for
// nothing: a request that came past the proxies, like a health check of the
// host's. A proxy may add a line of its own instead of adding to the last.
func addressList(r *http.Request, header string) []string {
	if !HoldsList(header) {
		return nil
	}

	all := strings.Join(r.Header.Values(header), ",")
	if strings.Trim(all, ", \t") == "" {
		return nil
	}

	return strings.Split(all, ",")
}

// listed is one entry of a list as an address, or nil. Some proxies write the
// port behind it, and an IPv6 address in brackets.
func listed(s string) net.IP {
	s = strings.TrimSpace(s)

	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	} else if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}

	return net.ParseIP(s)
}

// sharedNet is 100.64.0.0/10, which providers use inside their own networks.
var sharedNet = net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

func private(a net.IP) bool {
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || sharedNet.Contains(a)
}

// AddressReading is the address of a request as one setting would read it.
type AddressReading struct {
	Header string // CLIENT_IP_HEADER; "" is the connection's own address
	Hops   int    // CLIENT_IP_HOPS; 0 for a header that holds no list
	IP     string // "" when what stands there is no address
	InUse  bool
}

// maxReadings bounds the readings of one list, which anyone can make long.
// The place that is set is read too, however far it is.
const maxReadings = 5

// AddressReadings is every way to read this request's address: the
// connection's, and each address of the headers that proxies commonly write
// and of the one that is set. An operator finds their own among them.
func (e *Exchange) AddressReadings() []AddressReading {
	if e.req == nil {
		return nil
	}

	set, hops := http.CanonicalHeaderKey(e.ipHeader), max(e.ipHops, 1)
	socket, _ := clientIP(e.req, "", 0)
	out := []AddressReading{{IP: socket, InUse: set == ""}}

	headers := []string{"X-Forwarded-For", "X-Real-Ip", "Cf-Connecting-Ip"}
	if set != "" && !slices.Contains(headers, set) {
		headers = append(headers, set)
	}

	add := func(header string, n int, a net.IP, used bool) {
		row := AddressReading{Header: header, Hops: n, InUse: used}
		if a != nil {
			row.IP = a.String()
		}

		out = append(out, row)
	}

	for _, h := range headers {
		if v := e.req.Header.Get(h); !HoldsList(h) && v != "" {
			add(h, 0, net.ParseIP(strings.TrimSpace(v)), h == set)
		}

		list := addressList(e.req, h)
		for n := 1; n <= len(list); n++ {
			if used := h == set && n == hops; used || n <= maxReadings {
				add(h, n, listed(list[len(list)-n]), used)
			}
		}
	}

	return out
}

// AddressAmiss says what is wrong with the address in use, or "".
func (e *Exchange) AddressAmiss() string {
	if e.req == nil {
		return ""
	}

	_, amiss := clientIP(e.req, e.ipHeader, e.ipHops)

	return amiss
}

// writer applies the Exchange's headers, cookies and status override at the
// moment GoFr writes the header.
type writer struct {
	http.ResponseWriter
	e     *Exchange
	wrote bool
}

func (w *writer) WriteHeader(code int) {
	if w.wrote {
		return
	}

	w.wrote = true

	w.e.mu.Lock()

	for k, vs := range w.e.out {
		w.Header()[k] = vs
	}

	for _, c := range w.e.cookies {
		http.SetCookie(w.ResponseWriter, c)
	}

	if w.e.status != 0 && code >= 200 && code < 300 {
		code = w.e.status
	}

	w.e.mu.Unlock()

	w.ResponseWriter.WriteHeader(code)
}

func (w *writer) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}

	return w.ResponseWriter.Write(b)
}

func (w *writer) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// HTML is a full page or fragment response.
func HTML(b []byte) response.File {
	return response.File{Content: b, ContentType: "text/html; charset=utf-8"}
}

// Bytes is a response with an explicit content type (SVG, PNG, XML, text).
func Bytes(contentType string, b []byte) response.File {
	return response.File{Content: b, ContentType: contentType}
}

// Error is an error with an HTTP status. GoFr reads StatusCode().
type Error struct {
	Code    int
	Message string
}

func (e Error) Error() string   { return e.Message }
func (e Error) StatusCode() int { return e.Code }

// Errorf-style constructors.
func NotFound(msg string) Error     { return Error{http.StatusNotFound, msg} }
func BadRequest(msg string) Error   { return Error{http.StatusBadRequest, msg} }
func Unauthorized(msg string) Error { return Error{http.StatusUnauthorized, msg} }
func Forbidden(msg string) Error    { return Error{http.StatusForbidden, msg} }
func TooMany(msg string) Error      { return Error{http.StatusTooManyRequests, msg} }
func Unavailable(msg string) Error  { return Error{http.StatusServiceUnavailable, msg} }

// Token returns n random bytes as hex.
func Token(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the OS has no entropy; nothing sensible can continue
	}

	return hex.EncodeToString(b)
}

// Equal compares two secrets in constant time.
func Equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// Limiter is a fixed-window counter per key, held in memory. It is what keeps
// per-IP limits on sign-in, problem reports and the public API without
// storing an IP anywhere.
type Limiter struct {
	max    int
	window time.Duration
	now    func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	sweep   time.Time
	// tidying is set while a timer waits to forget the keys whose window is
	// over, so that none is held longer than that on a quiet site.
	tidying bool
}

type bucket struct {
	start time.Time
	n     int
}

// NewLimiter allows max events per window per key.
func NewLimiter(max int, window time.Duration) *Limiter {
	return &Limiter{max: max, window: window, now: time.Now, buckets: map[string]*bucket{}}
}

// Max is how many events a key is allowed per window. The pages that state a
// limit read it from here, so the sentence cannot drift from the limiter.
func (l *Limiter) Max() int { return l.max }

// Window is the length of the window Max is counted over.
func (l *Limiter) Window() time.Duration { return l.window }

// SetClock replaces the clock. Tests use it.
func (l *Limiter) SetClock(now func() time.Time) { l.now = now }

// sharedRange is where the requests of Claude's own servers come from, for
// everybody who uses it there (platform.claude.com/docs, "IP addresses"). A
// limit made for one visitor would be one for all of them together.
var sharedRange = netip.MustParsePrefix("160.79.104.0/21")

// SharedShare is how many visitors' worth such a range is allowed.
const SharedShare = 20

// Shared is the range of an address, if it is in one that is counted as shared.
func Shared(ip string) (string, bool) {
	a, err := netip.ParseAddr(ip)

	return sharedRange.String(), err == nil && sharedRange.Contains(a.Unmap())
}

// Network is what a visitor is counted by: the address, or for IPv6 the /64
// that one connection has to itself.
func Network(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || a.Unmap().Is4() {
		return ip
	}

	p, err := a.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}

	return p.String()
}

// Site is what a visitor is counted by over a day: the address, or for IPv6
// the /48 that one customer can have to itself.
func Site(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || a.Unmap().Is4() {
		return ip
	}

	p, err := a.WithZone("").Prefix(48)
	if err != nil {
		return ip
	}

	return p.String()
}

// AllowFrom is Allow for a visitor's address, with room for many people
// behind a range that is known to be shared.
func (l *Limiter) AllowFrom(ip string) bool {
	if r, ok := Shared(ip); ok {
		return l.allow(r, l.max*SharedShare)
	}

	return l.allow(Network(ip), l.max)
}

// Allow counts one event and reports whether it is within the limit.
func (l *Limiter) Allow(key string) bool { return l.allow(key, l.max) }

func (l *Limiter) allow(key string, most int) bool {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	if now.Sub(l.sweep) > l.window {
		for k, b := range l.buckets {
			if now.Sub(b.start) >= l.window {
				delete(l.buckets, k)
			}
		}

		l.sweep = now
	}

	b := l.buckets[key]
	if b == nil || now.Sub(b.start) >= l.window {
		b = &bucket{start: now}
		l.buckets[key] = b

		if !l.tidying {
			l.tidying = true
			time.AfterFunc(l.window, l.tidy)
		}
	}

	b.n++

	return b.n <= most
}

// tidy forgets the keys whose window is over, and waits for the next one.
func (l *Limiter) tidy() {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	next := l.window

	for k, b := range l.buckets {
		left := l.window - now.Sub(b.start)
		if left <= 0 {
			delete(l.buckets, k)

			continue
		}

		next = min(next, left)
	}

	if l.tidying = len(l.buckets) > 0; l.tidying {
		time.AfterFunc(max(next, time.Second), l.tidy)
	}
}

// Full reports whether a key has used its window up, without counting.
func (l *Limiter) Full(key string) bool {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.buckets[key]

	return b != nil && now.Sub(b.start) < l.window && b.n >= l.max
}

// Refund takes back one event that Allow counted, for work that then failed
// on our side.
func (l *Limiter) Refund(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if b := l.buckets[key]; b != nil && b.n > 0 {
		b.n--
	}
}

// forwardedFor is the header GoFr's request log reads the client address
// from before it falls back to the socket address.
const forwardedFor = "X-Forwarded-For"

// hideAddress removes the visitor's address from what GoFr's request log will
// read. That log is written by a middleware outside this one, after the
// handler has returned, and takes the address from X-Forwarded-For, else from
// RemoteAddr (getIPAddress in gofr.dev/pkg/gofr/http/middleware/logger.go).
// The caller has already given the handlers a copy of the request, so they
// and the rate limits still see both. The header map is shared with that
// copy: it is replaced here, never edited.
func hideAddress(r *http.Request) {
	r.RemoteAddr = ""

	if len(r.Header.Values(forwardedFor)) > 0 {
		h := r.Header.Clone()
		h.Del(forwardedFor)
		r.Header = h
	}
}

// secretParams are the query parameters whose value signs someone in or acts
// for them: the token of a sign-in, confirm or unsubscribe link, and the code
// and state of an OAuth answer. "w" is the sealed address of a website that
// somebody has watched; it also travels inside "next".
var secretParams = []string{"token", "code", "state", "w", "site"}

// namedPaths are the pages whose address holds a submitted website's name.
var namedPaths = []string{"/add/", "/site/", "/api/v1/sites/"}

// NamesSite reports whether an address holds a submitted website's name.
func NamesSite(path string) bool {
	for _, p := range namedPaths {
		if len(path) > len(p) && strings.HasPrefix(path, p) {
			return true
		}
	}

	return false
}

// privateParams are those whose value may be about a person, by page: what an
// operator searches the reports for, and what a visitor typed.
var privateParams = map[string][]string{"/admin/issues": {"q"}, "/report-an-issue": {"name"}, "/sponsor/order": {"email"}}

// redactURI blanks those values in r.RequestURI. GoFr's request log is
// written by a middleware outside this one, from RequestURI, after the
// handler has returned; a link in a log signs in whoever reads the log.
// Handlers read r.URL, which is left as it came.
func redactURI(r *http.Request) {
	// With the time beside it, a log of these pages would be a list of who
	// looked at what.
	for _, p := range namedPaths {
		if len(r.URL.Path) > len(p) && strings.HasPrefix(r.URL.Path, p) {
			r.RequestURI = p + "REDACTED"

			return
		}
	}

	if r.URL.RawQuery == "" {
		return
	}

	q := r.URL.Query()
	found := false

	for _, name := range append(privateParams[r.URL.Path], secretParams...) {
		for i, v := range q[name] {
			if v != "" {
				q[name][i], found = "REDACTED", true
			}
		}
	}

	for i, v := range q["next"] {
		if to, _, ok := strings.Cut(v, "?w="); ok {
			q["next"][i], found = to, true
		}
	}

	if found {
		r.RequestURI = r.URL.EscapedPath() + "?" + q.Encode()
	}
}
