package netguard_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/netguard/guardtest"
)

func answer(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
}

func redirect(to string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, http.StatusFound) }
}

func TestS1WhatCountsAsAnAddress(t *testing.T) {
	for raw, want := range map[string]string{
		"x.ai": "x.ai", "X.AI.": "x.ai", " https://X.ai/pricing?ref=1#top ": "x.ai", "http://x.ai": "x.ai",
		"https://x.ai:443/": "x.ai", "www.ai": "www.ai", "bücher.example.com": "xn--bcher-kva.example.com",
		"my-app.vercel.app": "my-app.vercel.app", "a.b.co.uk": "a.b.co.uk", "ｘ.ai": "x.ai",
	} {
		if got, err := netguard.Host(raw, "opensi.health"); err != nil || got != want {
			t.Errorf("Host(%q) = %q, %v, want %q", raw, got, err, want)
		}
	}

	for _, raw := range []string{
		"", " ", "0x7f.1", "127.1", "127.0.0.1", "１２７.0.0.1", "2130706433", "[::1]", "https://[::1]/", "::1", "1.1.1.1", "1.2.3.0x10",
		"db.consul", "redis.default.svc", "postgres", "localhost", "a.localhost", "db.internal", "printer.local",
		"facebookcorewwwi.onion", "1.0.0.10.in-addr.arpa", "a@b.ai", "https://user:pw@b.ai/", "x.ai:8443", "https://x.ai:22/", "http://x.ai:80",
		"ftp://x.ai", "javascript://x.ai", "file:///etc/passwd", "https://", "https:///x", "co.uk", "ai", "vercel.app", "x..ai", ".x.ai", "x.ai..",
		"x_y.ai", "x .ai", "x.ai\\@evil.com", "x.ai%00.com", "x.ai\nHost: y", "-x.ai", strings.Repeat("a", 64) + ".ai", strings.Repeat("a.", 130) + "ai",
		"opensi.health", "www.opensi.health", "OPENSI.health.",
	} {
		if got, err := netguard.Host(raw, "opensi.health"); err == nil {
			t.Errorf("Host(%q) = %q, want a refusal", raw, got)
		}
	}

	// "www." goes only where a name that can be registered remains.
	for host, want := range map[string]string{"www.x.ai": "x.ai", "www.ai": "www.ai", "x.ai": "x.ai", "www.co.uk": "www.co.uk", "wwwx.ai": "wwwx.ai"} {
		if got := netguard.Key(host); got != want {
			t.Errorf("Key(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestS1APrivateAddressKeepsItsPathAndNothingAfter(t *testing.T) {
	for raw, want := range map[string]string{
		"api.example.com/health":                "https://api.example.com/health",
		"https://API.example.com:443/v1/Health": "https://api.example.com/v1/Health",
		"https://api.example.com":               "https://api.example.com",
	} {
		if got, err := netguard.Address(raw); err != nil || got != want {
			t.Errorf("Address(%q) = %q, %v, want %q", raw, got, err, want)
		}
	}

	for raw, want := range map[string]error{
		"http://api.example.com/":                  netguard.ErrScheme,
		"https://api.example.com/?token=1":         netguard.ErrQuery,
		"https://api.example.com/?":                netguard.ErrQuery,
		"https://api.example.com/#k":               netguard.ErrQuery,
		"https://api.example.com/#":                netguard.ErrQuery,
		"https://a:b@api.example.com/":             netguard.ErrCredentials,
		"https://api.example.com:8443/":            netguard.ErrPort,
		"https://10.0.0.7/":                        netguard.ErrNotAddress,
		"https://redis.default.svc/":               netguard.ErrNotAddress,
		"https://opensi.health/app":                netguard.ErrOwnHost,
		"https://x.ai/" + strings.Repeat("a", 600): netguard.ErrLongAddress,
		"https://x.ai/" + strings.Repeat("é", 250): netguard.ErrLongAddress,
	} {
		if got, err := netguard.Address(raw, "opensi.health"); !errors.Is(err, want) {
			t.Errorf("Address(%.40q) = %q, %v, want %v", raw, got, err, want)
		}
	}
}

func TestS2OnlyHTTPSOn443(t *testing.T) {
	n := guardtest.New(t)
	n.Site("a.example.com", redirect("https://a.example.com:22/"))
	n.Site("b.example.com", redirect("http://b.example.com/"))
	n.Site("c.example.com", redirect("//c.example.com:8080/"))

	c := n.Client()

	for _, host := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		if a := c.Get(t.Context(), "https://"+host, netguard.Ask{Follow: 3}); a.Code != http.StatusFound || a.Reason != netguard.Answered {
			t.Errorf("%s: %+v, want its 302 as the answer", host, a)
		}
	}

	for _, u := range []string{"http://a.example.com/", "https://a.example.com:8443/", "ftp://a.example.com"} {
		if a := c.Get(t.Context(), u, netguard.Ask{}); a.Reason != netguard.NotAllowed {
			t.Errorf("%s: %+v, want not allowed", u, a)
		}
	}

	if got := len(n.Asked()); got != 3 {
		t.Errorf("%d requests went out, want one to each site: %v", got, n.Asked())
	}

	for _, d := range n.Dials() {
		if d.Port() != 443 {
			t.Errorf("connected to %v", d)
		}
	}
}

func TestS3ANameThatMovesInsideIsRefused(t *testing.T) {
	n := guardtest.New(t)
	n.Site("moves.example.com", answer("ok"))

	c := n.Client()

	if a := c.Get(t.Context(), "https://moves.example.com", netguard.Ask{}); a.Verdict() != netguard.OK {
		t.Fatalf("while public: %+v", a)
	}

	before := len(n.Dials())
	missing := c.Get(t.Context(), "https://nowhere.example.com", netguard.Ask{})

	for _, inside := range []string{"169.254.169.254", "10.88.0.3", "::ffff:127.0.0.1", "127.0.0.1", "::1", "fec0::1", "100::1", "5f00::1", "3fff::1", "168.63.129.16"} {
		// Alone, and hidden behind a public address.
		for _, addrs := range [][]string{{inside}, {guardtest.PublicAddr, inside}} {
			n.Name("moves.example.com", addrs...)

			a := c.Get(t.Context(), "https://moves.example.com", netguard.Ask{})
			if a.Reason != missing.Reason || a.Reason.Text() != missing.Reason.Text() || a.Code != 0 {
				t.Errorf("%v: %+v, want the answer of a name that does not exist", addrs, a)
			}

			if r := c.Resolve(t.Context(), "https://moves.example.com"); r != netguard.NoName {
				t.Errorf("%v: Resolve = %q", addrs, r)
			}
		}
	}

	if after := len(n.Dials()); after != before {
		t.Errorf("%d connections were tried to an inside address", after-before)
	}
}

func TestS4RedirectsStayInsideTheDomain(t *testing.T) {
	n := guardtest.New(t)
	n.Site("x.ai", redirect("https://www.x.ai/"))
	n.Site("www.x.ai", redirect("https://accounts.google.com/login"))
	n.Site("accounts.google.com", answer("not for us"))
	n.Site("one.example.com", redirect("/1"))
	n.Site("mine.vercel.app", redirect("https://yours.vercel.app/"))
	n.Site("yours.vercel.app", answer("somebody else's"))

	c := n.Client()

	// A scheduled check follows none.
	if a := c.Get(t.Context(), "https://x.ai", netguard.Ask{}); a.Code != 302 || a.Host != "x.ai" || a.Verdict() != netguard.OK {
		t.Errorf("no redirects asked for: %+v", a)
	}

	// At submission it is followed inside the domain and stops at its edge.
	if a := c.Get(t.Context(), "https://x.ai", netguard.Ask{Follow: 3}); a.Code != 302 || a.Host != "www.x.ai" || a.Verdict() != netguard.OK {
		t.Errorf("redirect out of the domain: %+v", a)
	}

	// Two customers of one host are two domains.
	if a := c.Get(t.Context(), "https://mine.vercel.app", netguard.Ask{Follow: 3}); a.Code != 302 || a.Host != "mine.vercel.app" {
		t.Errorf("redirect to another customer's site: %+v", a)
	}

	// At most three are followed, whatever is asked for.
	if a := c.Get(t.Context(), "https://one.example.com", netguard.Ask{Follow: 99}); a.Code != 302 {
		t.Errorf("endless redirects: %+v", a)
	}

	asked := n.Asked()
	if got := len(slices.DeleteFunc(slices.Clone(asked), func(s string) bool { return !strings.HasPrefix(s, "one.") })); got != 4 {
		t.Errorf("%d requests for an endless redirect, want 1 and 3 more", got)
	}

	for _, a := range asked {
		if strings.HasPrefix(a, "accounts.") || strings.HasPrefix(a, "yours.") {
			t.Errorf("asked %s", a)
		}
	}
}

func TestS5ACheckIsShortAndSmall(t *testing.T) {
	n := guardtest.New(t)

	hang := make(chan struct{})
	defer close(hang)

	wait := func(r *http.Request) {
		select {
		case <-hang:
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}

	n.Site("silent.example.com", func(_ http.ResponseWriter, r *http.Request) { wait(r) })
	n.Site("drip.example.com", func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			if _, err := w.Write([]byte("x")); err != nil {
				return
			}

			_ = http.NewResponseController(w).Flush()

			select {
			case <-hang:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	})

	var sent int64

	n.Site("huge.example.com", func(w http.ResponseWriter, r *http.Request) {
		chunk := bytes.Repeat([]byte("x"), 1<<20)

		for range 1024 {
			m, err := w.Write(chunk)
			sent += int64(m)

			if err != nil {
				return
			}
		}
	})

	n.Site("bomb.example.com", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "" {
			t.Errorf("compression was asked for: %q", r.Header.Get("Accept-Encoding"))
		}

		w.Header().Set("Content-Encoding", "gzip")

		z := gzip.NewWriter(w)
		_, _ = z.Write(make([]byte, 10<<20))
		_ = z.Close()
	})

	n.Site("headers.example.com", func(w http.ResponseWriter, _ *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)

			return
		}

		defer func() { _ = conn.Close() }()

		_, _ = rw.WriteString("HTTP/1.1 200 OK\r\n")

		for i := range 1 << 20 {
			if _, err := fmt.Fprintf(rw, "X-%d: %s\r\n", i, strings.Repeat("y", 100)); err != nil || rw.Flush() != nil {
				return
			}
		}
	})

	o := n.Options()
	o.Timeout = 300 * time.Millisecond
	short := netguard.NewClient(o)

	start := time.Now()

	for _, host := range []string{"silent.example.com", "drip.example.com"} {
		if a := short.Get(t.Context(), "https://"+host, netguard.Ask{Body: netguard.MaxBody}); a.Reason != netguard.TooSlow {
			t.Errorf("%s: %+v, want too slow", host, a)
		}
	}

	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("two slow sites took %v", took)
	}

	c := n.Client()

	a := c.Get(t.Context(), "https://huge.example.com", netguard.Ask{Body: 1 << 30})
	if len(a.Body) != netguard.MaxBody || !a.Cut || a.Reason != netguard.Answered {
		t.Errorf("1 GB: read %d bytes, cut %v, %q", len(a.Body), a.Cut, a.Reason)
	}

	if a := c.Get(t.Context(), "https://huge.example.com", netguard.Ask{}); len(a.Body) != 0 || a.Verdict() != netguard.OK {
		t.Errorf("1 GB, nothing asked for: %d bytes, %+v", len(a.Body), a.Reason)
	}

	if a := c.Get(t.Context(), "https://bomb.example.com", netguard.Ask{Body: 1000}); a.Reason != netguard.Compressed || len(a.Body) != 0 {
		t.Errorf("gzip: %q, %d bytes", a.Reason, len(a.Body))
	}

	if a := c.Get(t.Context(), "https://headers.example.com", netguard.Ask{}); a.Reason != netguard.BigHeaders {
		t.Errorf("endless headers: %+v", a)
	}

	// The caller giving up is not the site's failure.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if a := c.Get(ctx, "https://silent.example.com", netguard.Ask{}); a.Reason != netguard.Stopped || a.Verdict() != netguard.NoReading {
		t.Errorf("stopped: %+v", a)
	}
}

func TestS5EachCheckIsItsOwnHTTP11Connection(t *testing.T) {
	n := guardtest.New(t)
	n.Site("a.example.com", func(w http.ResponseWriter, r *http.Request) {
		if r.Proto != "HTTP/1.1" || !r.Close {
			t.Errorf("got %s, close %v", r.Proto, r.Close)
		}
	})

	c := n.Client()
	for range 3 {
		c.Get(t.Context(), "https://a.example.com", netguard.Ask{})
	}

	if got := len(n.Dials()); got != 3 {
		t.Errorf("%d connections for 3 checks", got)
	}
}

func TestS6NothingOfOursIsSent(t *testing.T) {
	n := guardtest.New(t)

	var heads []http.Header

	n.Site("a.example.com", func(w http.ResponseWriter, r *http.Request) {
		heads = append(heads, r.Header.Clone())
		http.SetCookie(w, &http.Cookie{Name: "id", Value: "1"})
		http.Redirect(w, r, "https://b.example.com/", http.StatusFound)
	})
	n.Site("b.example.com", func(_ http.ResponseWriter, r *http.Request) { heads = append(heads, r.Header.Clone()) })

	c := n.Client()
	for range 2 {
		c.Get(t.Context(), "https://a.example.com/x", netguard.Ask{Follow: 3})
	}

	if len(heads) != 4 {
		t.Fatalf("%d requests, want 4", len(heads))
	}

	for _, h := range heads {
		if got := h.Get("User-Agent"); got != "opensi-health/1.0 (+https://opensi.health/bot)" {
			t.Errorf("User-Agent %q", got)
		}

		for name := range h {
			if name != "User-Agent" && name != "Accept" && name != "Connection" {
				t.Errorf("sent %s: %s", name, h.Get(name))
			}
		}
	}
}

func TestS7OneSiteAndWhoseDomainItIs(t *testing.T) {
	for host, want := range map[string][2]string{
		"x.ai": {"x.ai", ""}, "a.b.x.ai": {"x.ai", ""}, "a.co.uk": {"a.co.uk", ""}, "x.a.co.uk": {"a.co.uk", ""},
		"me.vercel.app": {"me.vercel.app", "vercel.app"}, "x.me.vercel.app": {"me.vercel.app", "vercel.app"},
		"me.modal.run": {"me.modal.run", "modal.run"}, "a.me.gradio.live": {"me.gradio.live", "gradio.live"},
		"me.v0.app": {"me.v0.app", "v0.app"}, "me.softr.app": {"me.softr.app", "softr.app"}, "me.chatgpt.site": {"me.chatgpt.site", "chatgpt.site"},
	} {
		reg, shared := netguard.Domain(host)
		if reg != want[0] || shared != want[1] {
			t.Errorf("Domain(%s) = %q, %q, want %v", host, reg, shared, want)
		}
	}

	// However many subdomains are given, they are one owner's.
	owners := map[string]bool{}
	for i := range 200 {
		reg, _ := netguard.Domain(fmt.Sprintf("s%d.example.com", i))
		owners[reg] = true
	}

	if len(owners) != 1 {
		t.Errorf("200 subdomains read as %d owners", len(owners))
	}
}

func TestS10AnOwnersNoCoversEverythingUnderIt(t *testing.T) {
	o := netguard.NewOptOuts([]string{"example.ai", "API.other.com."})

	for host, want := range map[string]bool{
		"example.ai": true, "app.example.ai": true, "a.b.example.ai": true, "www.example.ai": true, "Example.AI.": true,
		"notexample.ai": false, "example.ai.com": false, "ai": false, "other.com": false, "api.other.com": true, "x.api.other.com": true, "": false,
	} {
		if got := o.Covers(host); got != want {
			t.Errorf("Covers(%q) = %v", host, got)
		}
	}

	if !o.CoversAddress("https://app.example.ai/health?x=1") || o.CoversAddress("https://fine.com/example.ai") {
		t.Error("CoversAddress reads something other than the host")
	}

	if !netguard.NewOptOuts([]string{"www.y.ai"}).Covers("y.ai") {
		t.Error("a no given for www.y.ai leaves y.ai, the same site")
	}

	if netguard.NewOptOuts(nil).Covers("example.ai") {
		t.Error("an empty list covers a host")
	}
}

// S11: nothing the guard says holds the address it was asked about.
func TestS11NoWordOfTheAddressInAnyError(t *testing.T) {
	const mark = "marked-secret-host"

	n := guardtest.New(t)
	n.Site(mark+".example.com", answer("ok"))
	n.BadCert(mark + ".example.com")

	c := n.Client()

	for _, raw := range []string{
		mark, mark + ".consul", "https://" + mark + ".example.com:1", "https://u:p@" + mark + ".example.com",
		"https://" + mark + ".example.com/?" + mark, "http://" + mark + ".example.com", "https://" + mark + ".example.com/%zz",
	} {
		_, err := netguard.Address(raw)
		if err == nil || strings.Contains(err.Error(), "marked") {
			t.Errorf("Address: %v", err)
		}

		if _, err := netguard.Host(raw); err != nil && strings.Contains(err.Error(), "marked") {
			t.Errorf("Host: %v", err)
		}
	}

	for _, u := range []string{"https://" + mark + ".example.com", "https://" + mark + ".example.org"} {
		a := c.Get(t.Context(), u, netguard.Ask{})
		if a.Reason == netguard.Answered || strings.Contains(string(a.Reason)+a.Reason.Text(), "marked") {
			t.Errorf("%+v", a)
		}
	}
}

func TestWhatAnAnswerSays(t *testing.T) {
	n := guardtest.New(t)

	for _, tc := range []struct {
		code      int
		challenge bool
		want      netguard.Verdict
	}{
		{200, false, netguard.OK}, {204, false, netguard.OK}, {301, false, netguard.OK}, {404, false, netguard.Failed},
		{410, false, netguard.Failed}, {500, false, netguard.Failed}, {503, false, netguard.Failed}, {401, false, netguard.NoReading},
		{403, false, netguard.NoReading}, {429, false, netguard.NoReading}, {503, true, netguard.NoReading}, {200, true, netguard.NoReading},
	} {
		n.Site("a.example.com", func(w http.ResponseWriter, _ *http.Request) {
			if tc.challenge {
				w.Header().Set("cf-mitigated", "challenge")
			}

			w.WriteHeader(tc.code)
		})

		if a := n.Client().Get(t.Context(), "https://a.example.com", netguard.Ask{}); a.Verdict() != tc.want || a.Code != tc.code {
			t.Errorf("%d (challenge %v): %+v = %v, want %v", tc.code, tc.challenge, a, a.Verdict(), tc.want)
		}
	}

	n.BadCert("bad.example.com")
	n.Site("bad.example.com", answer("ok"))

	if a := n.Client().Get(t.Context(), "https://bad.example.com", netguard.Ask{}); a.Reason != netguard.BadCert || a.Verdict() != netguard.Failed {
		t.Errorf("bad certificate: %+v", a)
	}
}

// The real last step of a dial, not the tests' stand-in, checks the address
// once more at the socket.
func TestTheSocketItselfIsGuarded(t *testing.T) {
	hit := false

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()

	if err := netguard.DialForTest(t.Context(), strings.TrimPrefix(srv.URL, "http://")); !errors.Is(err, netguard.ErrPort) {
		t.Errorf("a port other than 443: %v", err)
	}

	for _, to := range []string{"127.0.0.1:443", "169.254.169.254:443", "[::ffff:10.0.0.1]:443"} {
		if err := netguard.DialForTest(t.Context(), to); !errors.Is(err, netguard.ErrBlockedAddress) {
			t.Errorf("%s: %v", to, err)
		}
	}

	if hit {
		t.Error("a local server was reached")
	}
}

func TestUplinkBlamesOurselvesFirst(t *testing.T) {
	var u netguard.Uplink

	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

	if u.Trusted(now) {
		t.Error("trusted before any read")
	}

	for range 19 {
		u.Observe(now, true)
	}

	if u.Trusted(now) {
		t.Error("trusted after 19 reads")
	}

	for range 11 {
		u.Observe(now, true)
	}

	if !u.Trusted(now) {
		t.Error("30 good reads are not trusted")
	}

	for range 12 {
		u.Observe(now, false)
	}

	// 12 of 42 is under 30%; one more is not.
	if !u.Trusted(now) {
		t.Error("28% failed is held against us")
	}

	u.Observe(now, false)

	if u.Trusted(now) {
		t.Error("30% failed and the websites are blamed")
	}

	if u.Trusted(now.Add(4 * time.Minute)) {
		t.Error("trusted with no read in the last three minutes")
	}

	u.Observe(now.Add(4*time.Minute), true)

	if !u.Trusted(now.Add(4 * time.Minute)) {
		t.Error("the old failures still count")
	}
}

// A site that takes the connection and never speaks holds nothing of ours
// once the check gave up: the socket is closed, not left to the site.
func TestS5AHalfOpenSiteHoldsNoSocket(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	const checks = 5

	closed := make(chan struct{}, checks)

	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}

			go func() {
				_, _ = io.Copy(io.Discard, c) // ends when the other side closes
				_ = c.Close()

				closed <- struct{}{}
			}()
		}
	}()

	c := netguard.NewClient(netguard.Options{
		Timeout: 200 * time.Millisecond, Resolver: oneAddress{},
		Connect: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", l.Addr().String())
		},
	})

	for range checks {
		if a := c.Get(t.Context(), "https://silent.example.com", netguard.Ask{}); a.Verdict() != netguard.Failed {
			t.Fatalf("a site that says nothing: %+v", a)
		}
	}

	for i := range checks {
		select {
		case <-closed:
		case <-time.After(3 * time.Second):
			t.Fatalf("%d of %d sockets were closed", i, checks)
		}
	}
}

type oneAddress struct{}

func (oneAddress) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
}

func TestOnlyGlobalIPv6IsPublic(t *testing.T) {
	for ip, want := range map[string]bool{
		"2606:4700::1111": true, "::ffff:0:a9fe:a9fe": false, "::ffff:169.254.169.254": false, "4000::1": false, "fd00::1": false, "64:ff9b::a00:1": false, "::1": false,
	} {
		if got := netguard.PublicIP(net.ParseIP(ip)); got != want {
			t.Errorf("%s: %v", ip, got)
		}
	}
}

// S12: a site that was fine and then shows a certificate for another name is
// refused on the next check.
func TestS12ACertificateThatChangesIsSeenAtOnce(t *testing.T) {
	n := guardtest.New(t)
	n.Site("a.example.com", func(http.ResponseWriter, *http.Request) {})

	c := n.Client()

	for range 2 {
		if a := c.Get(t.Context(), "https://a.example.com", netguard.Ask{}); a.Reason != netguard.Answered {
			t.Fatalf("%+v", a)
		}
	}

	n.BadCert("a.example.com")

	if a := c.Get(t.Context(), "https://a.example.com", netguard.Ask{}); a.Reason != netguard.BadCert {
		t.Errorf("%q, want a bad certificate", a.Reason)
	}
}

// Two checks a minute apart must not both be held against a site when our
// connection went just before the first: the good reads of the minutes before
// do not speak for the last one.
func TestUplinkSeesAFreshLossWithinItsMinute(t *testing.T) {
	u, at := &netguard.Uplink{}, time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	for i := range 36 { // three minutes of good reads, one every five seconds
		u.Observe(at.Add(time.Duration(i)*5*time.Second), true)
	}

	at = at.Add(3 * time.Minute)
	if !u.Trusted(at) {
		t.Fatal("not trusted while all is well")
	}

	for i := range 5 { // 25 seconds without a connection
		u.Observe(at.Add(time.Duration(i)*5*time.Second), false)
	}

	if u.Trusted(at.Add(25 * time.Second)) {
		t.Error("trusted 25 seconds after it went")
	}

	for i := range 24 {
		u.Observe(at.Add(30*time.Second+time.Duration(i)*5*time.Second), true)
	}

	if !u.Trusted(at.Add(150 * time.Second)) {
		t.Error("not trusted again two minutes after it came back")
	}
}

// Next says where a redirect leads that was not followed, and only when it could
// be asked at all.
func TestNextIsWhereARedirectLeads(t *testing.T) {
	for to, want := range map[string]string{
		"https://Other.com/x?y=1": "https://other.com/x?y=1", "//other.com/": "https://other.com/", "/here": "https://one.example.com/here",
		"http://other.com/": "", "https://other.com:8443/": "", "https://127.0.0.1/": "", "https://ann@other.com/": "",
	} {
		n := guardtest.New(t)
		n.Site("one.example.com", redirect(to))

		if a := n.Client().Get(t.Context(), "https://one.example.com", netguard.Ask{}); a.Next != want || a.Code != http.StatusFound {
			t.Errorf("%q: %q, code %d", to, a.Next, a.Code)
		}
	}
}
