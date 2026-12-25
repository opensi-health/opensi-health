package sites

import (
	"bytes"
	"context"
	"fmt"
	"github.com/opensi-health/opensi-health/internal/proof"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
)

// inner are addresses that only our own network, or nobody, can reach.
var inner = []string{
	"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "168.63.129.16", "100.64.0.1", "0.0.0.0", "::1", "::", "fd00::1",
	"fe80::1", "::ffff:10.0.0.1", "::ffff:169.254.169.254", "64:ff9b::a00:1", "2002:a00:1::1",
}

// moving is a resolver whose answers for some names change: the first looks
// get the first address, and every later one the last.
type moving struct {
	netguard.Resolver
	mu    sync.Mutex
	names map[string][]string
	looks map[string]int
}

func (m *moving) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	m.mu.Lock()
	list := m.names[host]

	n := m.looks[host]
	m.looks[host]++
	m.mu.Unlock()

	if len(list) == 0 {
		return m.Resolver.LookupIPAddr(ctx, host)
	}

	return []net.IPAddr{{IP: net.ParseIP(list[min(n, len(list)-1)])}}, nil
}

// through gives the rig a client of its own.
func (r *rig) through(change func(*netguard.Options)) {
	o := r.net.Options("opensi.health")
	change(&o)
	r.o.Asker = netguard.NewClient(o)
}

// moves makes names change their address between two looks.
func (r *rig) moves(names map[string][]string) {
	r.through(func(o *netguard.Options) {
		o.Resolver = &moving{Resolver: r.net, names: names, looks: map[string]int{}}
	})
}

// onlyPublic fails if anything but a public address was connected to, or any
// port but 443.
func (r *rig) onlyPublic() {
	r.t.Helper()

	for _, d := range r.net.Dials() {
		if d.Port() != 443 || !netguard.PublicIP(net.IP(d.Addr().AsSlice())) {
			r.t.Errorf("connected to %s", d)
		}
	}
}

// answers is a site that would pass every way in: a home page that fits and
// holds the owner's tag, the owner's file, and a status document.
func (r *rig) answers(value string) http.HandlerFunc {
	return func(w http.ResponseWriter, q *http.Request) {
		switch q.URL.Path {
		case "/":
			fmt.Fprint(w, "<head><title>Acme AI</title>"+meta(value)+"</head>")
		case strings.TrimPrefix(proof.File("x"), "https://x"):
			fmt.Fprint(w, value)
		case "/api/v2/summary.json":
			fmt.Fprintf(w, summary, "none", "operational")
		default:
			http.NotFound(w, q)
		}
	}
}

// S3, by every way in: a name with an inner address is never connected to.
func TestS3NoWayInReachesAnInnerAddress(t *testing.T) {
	for _, addr := range inner {
		r := newRig(t)
		r.net.Site("acmebot.ai", r.answers(r.OwnerValue("acmebot.ai", hers)))
		r.wants(r.submit("acmebot.ai"), Started)

		value := r.OwnerValue("innerbot.ai", hers)
		for _, h := range []string{"innerbot.ai", "www.innerbot.ai", "status.innerbot.ai"} {
			r.net.Site(h, r.answers(value))
		}

		for what, addrs := range map[string][]string{"alone": {addr}, "after a public one": {"93.184.216.34", addr}, "before one": {addr, "93.184.216.34"}} {
			for _, h := range []string{"innerbot.ai", "www.innerbot.ai", "status.innerbot.ai"} {
				r.net.Name(h, addrs...)
			}

			got := r.submit("innerbot.ai", Visitor{Addr: "198.51.100.5"})
			r.wants(got, NotReached)

			if got.Reason != netguard.NoName {
				t.Errorf("%s %s: the visitor learns %v", addr, what, got.Reason)
			}

			if r.OwnedBy(bg, "innerbot.ai", hers) {
				t.Errorf("%s %s: a proof was read there", addr, what)
			}

			if _, ok := r.OwnerStatusPage(bg, "acmebot.ai", "status.innerbot.ai"); ok {
				t.Errorf("%s %s: a status page was read there", addr, what)
			}

			r.pass(time.Hour)
		}

		for _, a := range r.net.Asked() {
			if strings.Contains(a, "innerbot.ai/") {
				t.Errorf("%s: %s was asked", addr, a)
			}
		}

		r.onlyPublic()
	}
}

// S3: the address is looked at each time, so a name that was public a moment
// ago is refused the moment it is not.
func TestS3ANameThatMovesBetweenTwoLooks(t *testing.T) {
	const public = "93.184.216.34"

	r := newRig(t)
	value := r.OwnerValue("acmebot.ai", hers)

	for _, h := range []string{"acmebot.ai", "www.acmebot.ai", "status.acmebot.ai", "status.example.com"} {
		r.net.Site(h, r.answers(value))
	}

	home := func() (n int) {
		for _, a := range r.net.Asked() {
			if a == "acmebot.ai/" {
				n++
			}
		}

		return n
	}

	// Public for robots.txt, inner for the home page.
	r.moves(map[string][]string{"acmebot.ai": {public, "10.0.0.1"}, "www.acmebot.ai": {"10.0.0.1"}})
	r.wants(r.submit("acmebot.ai"), NotReached)

	if home() != 0 || !slices.Contains(r.net.Asked(), "acmebot.ai/robots.txt") {
		t.Fatalf("asked %v", r.net.Asked())
	}

	// Public for the submission, inner for its status page and for every check
	// after it.
	r.pass(time.Hour)
	r.moves(map[string][]string{"acmebot.ai": {public, public, "169.254.169.254"}, "status.acmebot.ai": {"10.0.0.1"}})
	r.wants(r.submit("acmebot.ai"), Started)

	before := home()

	for range 4 {
		r.turn("acmebot.ai")
	}

	if home() != before {
		t.Error("a check asked it at its inner address")
	}

	if p, _, _ := r.Page(bg, "acmebot.ai"); p.State != NotAnswering {
		t.Errorf("state %v", p.State)
	}

	// A status page that was read, and moved.
	r.moves(map[string][]string{"status.example.com": {public, "127.0.0.1"}})

	if _, ok := r.OwnerStatusPage(bg, "acmebot.ai", "status.example.com"); !ok {
		t.Fatal("the status page is not read at all")
	}

	n := len(r.net.Asked())
	r.turn("acmebot.ai")

	if asked := r.net.Asked()[n:]; len(asked) != 0 {
		t.Errorf("asked %v", asked)
	}

	// The owner's places are looked up one by one.
	r.moves(map[string][]string{"acmebot.ai": {"127.0.0.1"}, "www.acmebot.ai": {"::1"}})

	if r.OwnedBy(bg, "acmebot.ai", hers) {
		t.Error("a proof was read at an inner address")
	}

	r.onlyPublic()
}

// S4: where a redirect may not lead, by every way in. Each target would pass
// if it were asked.
func TestS4NoWayInFollowsARedirectOut(t *testing.T) {
	for _, to := range []string{
		"http://acmebot.ai/x", "https://acmebot.ai:8443/", "http://acmebot.ai:443/", "https://otherbot.ai/", "//otherbot.ai/", "https://ann@app.acmebot.ai/",
		"https://ann:pw@app.acmebot.ai/", "https://127.0.0.1/", "https://[::1]/", "https://2130706433/", "https://0x7f.1/", "https://0177.0.0.1/",
		"https://169.254.169.254/latest/meta-data/", "https://metadata.google.internal/", "https://localhost/", "https://opensi.health/", "ftp://app.acmebot.ai/",
		"file:///etc/passwd", "javascript:alert(1)", "https://acmebot.ai.example.com/", "https://acmebot.ai@otherbot.ai/", "https:///", "",
		"https://inner.acmebot.ai/", "\\\\otherbot.ai\\", "https://otherbot.ai\\.acmebot.ai/",
	} {
		t.Run(to, func(t *testing.T) {
			r := newRig(t)
			value := r.OwnerValue("acmebot.ai", hers)

			lead := func(w http.ResponseWriter, _ *http.Request) {
				if to != "" {
					w.Header()["Location"] = []string{to}
				}

				w.WriteHeader(http.StatusFound)
			}

			for _, h := range []string{"acmebot.ai", "www.acmebot.ai", "status.acmebot.ai"} {
				r.net.Site(h, lead)
			}

			for _, h := range []string{"otherbot.ai", "app.acmebot.ai", "inner.acmebot.ai", "acmebot.ai.example.com", "opensi.health", "localhost", "metadata.google.internal"} {
				r.net.Site(h, r.answers(value))
			}

			r.net.Name("inner.acmebot.ai", "10.0.0.1")
			r.net.Site("tulipbot.ai", page200("Tulip AI"))
			r.wants(r.submit("tulipbot.ai"), Started)

			if got := r.submit("acmebot.ai"); got.Outcome != DoesntFit && got.Outcome != NotReached {
				t.Errorf("submitted: %+v", got)
			}

			if r.OwnedBy(bg, "acmebot.ai", hers) {
				t.Error("a proof was read behind it")
			}

			if at, ok := r.OwnerStatusPage(bg, "tulipbot.ai", "status.acmebot.ai"); ok {
				t.Errorf("a status page was read behind it: %s", at)
			}

			for _, a := range r.net.Asked() {
				host, _, _ := strings.Cut(a, "/")
				if !slices.Contains([]string{filterHost, "acmebot.ai", "www.acmebot.ai", "status.acmebot.ai", "tulipbot.ai", "status.tulipbot.ai"}, host) {
					t.Errorf("%s was asked", a)
				}
			}

			r.onlyPublic()
		})
	}
}

// Inside the domain a status page may move. What its owner gives is asked at
// no other place than a public website's.
func TestS1WhatAnOwnerGivesAsAStatusPage(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)

	before := len(r.net.Asked())
	dials := len(r.net.Dials())

	bad := []string{
		"", " ", "127.0.0.1", "https://127.0.0.1/", "127.1", "0x7f.1", "0x7f000001", "017700000001", "2130706433", "0177.0.0.1", "127.0.0.1.", "①②⑦.⓪.⓪.①",
		"１２７.０.０.１", "[::1]", "https://[::ffff:127.0.0.1]/", "[fe80::1%25eth0]", "169.254.169.254", "status.acmebot.ai:8443", "status.acmebot.ai:80",
		"https://status.acmebot.ai:0/", "ann@status.acmebot.ai", "https://ann:pw@status.acmebot.ai/", "https://status.acmebot.ai@127.0.0.1/", "localhost",
		"localhost.localdomain", "db.internal", "redis.default.svc.cluster.local", "metadata.google.internal", "printer.local", "router.lan", "x.onion",
		"1.0.0.127.in-addr.arpa", "com", "co.uk", "ftp://status.acmebot.ai", "file:///etc/passwd", "gopher://status.acmebot.ai", "opensi.health",
		"status.opensi.health", "WWW.OPENSI.HEALTH.", "status acmebot.ai", "status.acmebot.ai\r\nHost: x", "a..b.ai", ".acmebot.ai", strings.Repeat("a", 64) + ".ai",
		strings.Repeat("a.", 130) + "ai",
	}
	for _, raw := range bad {
		if at, ok := r.OwnerStatusPage(bg, "acmebot.ai", raw); ok {
			t.Errorf("%q was read at %s", raw, at)
		}

		if host, ok := r.OwnerHost(raw); ok {
			t.Errorf("%q is an owner's host: %s", raw, host)
		}
	}

	if len(r.net.Asked()) != before || len(r.net.Dials()) != dials {
		t.Errorf("asked %v", r.net.Asked()[before:])
	}

	// A path or a query is dropped: only the documents we know are asked for.
	r.statusDoc("status.acmebot.ai")

	if at, ok := r.OwnerStatusPage(bg, "acmebot.ai", "https://Status.AcmeBot.ai/admin?token=1#x"); !ok || at != "status.acmebot.ai" {
		t.Errorf("%q, %v", at, ok)
	}

	if asked := r.net.Asked()[before:]; !slices.Equal(asked, []string{filterHost + "/dns-query?type=A&name=status.acmebot.ai", "status.acmebot.ai/api/v2/summary.json"}) {
		t.Errorf("asked %v", asked)
	}

	// One that moved inside its own domain.
	r.net.Site("old.acmebot.ai", func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, "https://status.acmebot.ai"+q.URL.Path, http.StatusMovedPermanently)
	})

	if _, ok := r.OwnerStatusPage(bg, "acmebot.ai", "old.acmebot.ai"); !ok {
		t.Error("a status page that moved inside its domain is not read")
	}

	if _, ok := r.OwnerStatusPage(bg, "nobody-here.ai", "status.acmebot.ai"); ok {
		t.Error("a site without a page got a status page")
	}

	r.onlyPublic()
}

// S1: whatever stands in for the host, a proof is only read at a public name.
func TestS1AProofIsOnlyReadAtAPublicName(t *testing.T) {
	r := newRig(t)

	for _, host := range []string{
		"127.0.0.1", "[::1]", "::1", "169.254.169.254", "2130706433", "0x7f.1", "localhost", "metadata.google.internal", "acmebot.ai:8443", "ann@acmebot.ai",
		"opensi.health", "acmebot.ai:80/x", "", " ",
	} {
		if r.OwnedBy(bg, host, hers) {
			t.Errorf("%q is proved", host)
		}
	}

	if len(r.net.Asked()) != 0 || len(r.net.Dials()) != 0 {
		t.Errorf("asked %v, connected to %v", r.net.Asked(), r.net.Dials())
	}
}

// S2: each request goes out over https, to port 443, with nothing of ours in
// it, whichever way it was asked for.
func TestS2WhatIsSentByEveryWayIn(t *testing.T) {
	r := newRig(t)
	value := r.OwnerValue("acmebot.ai", hers)

	var (
		mu   sync.Mutex
		seen []http.Header
	)

	h := r.answers(value)
	for _, host := range []string{"acmebot.ai", "www.acmebot.ai", "status.acmebot.ai"} {
		r.net.Site(host, func(w http.ResponseWriter, q *http.Request) {
			mu.Lock()
			seen = append(seen, q.Header.Clone())
			mu.Unlock()

			if q.Method != http.MethodGet || q.TLS == nil || q.ContentLength > 0 {
				t.Errorf("%s %s", q.Method, q.URL)
			}

			w.Header().Set("Set-Cookie", "id=1")
			h(w, q)
		})
	}

	r.wants(r.submit("acmebot.ai"), StartedPage)

	if !r.OwnedBy(bg, "acmebot.ai", hers) {
		t.Error("not proved")
	}

	if _, ok := r.OwnerStatusPage(bg, "acmebot.ai", "status.acmebot.ai"); !ok {
		t.Error("the status page is not read")
	}

	r.turn("acmebot.ai")
	mu.Lock()
	defer mu.Unlock()

	if len(seen) < 6 {
		t.Fatalf("only %d requests", len(seen))
	}

	for _, got := range seen {
		for k := range got {
			if !slices.Contains([]string{"User-Agent", "Accept", "Connection"}, k) {
				t.Errorf("%s: %s is sent", k, got.Get(k))
			}
		}
	}

	r.onlyPublic()
}

// S5: big, endless and slow answers end, by every way in, and say nothing.
func TestS5AnAnswerThatDoesNotEnd(t *testing.T) {
	junk := bytes.Repeat([]byte("x"), 1<<10)

	endless := func(w http.ResponseWriter, q *http.Request) {
		for q.Context().Err() == nil {
			if _, err := w.Write(junk); err != nil {
				return
			}
		}
	}

	for name, h := range map[string]http.HandlerFunc{
		"an endless body": endless,
		"an endless body of tags": func(w http.ResponseWriter, q *http.Request) {
			w.Header().Set("Content-Type", "text/html")

			for q.Context().Err() == nil {
				if _, err := w.Write([]byte("<meta name=opensi-verify content=x><!-- ")); err != nil {
					return
				}
			}
		},
		"big headers": func(w http.ResponseWriter, _ *http.Request) {
			for i := range 80 {
				w.Header().Set(fmt.Sprintf("X-Junk-%d", i), string(junk))
			}
		},
		"a slow drip": func(w http.ResponseWriter, q *http.Request) {
			for q.Context().Err() == nil {
				if _, err := w.Write([]byte("x")); err != nil {
					return
				}

				_ = http.NewResponseController(w).Flush()
				time.Sleep(5 * time.Millisecond)
			}
		},
		"no answer": func(_ http.ResponseWriter, q *http.Request) { <-q.Context().Done() },
		"a cut answer": func(w http.ResponseWriter, _ *http.Request) {
			c, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\n<title>AI"))
				_ = c.Close()
			}
		},
		"no HTTP": func(w http.ResponseWriter, _ *http.Request) {
			c, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_, _ = c.Write([]byte("SSH-2.0-OpenSSH_9.9\r\n"))
				_ = c.Close()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.net.Site("tulipbot.ai", page200("Tulip AI"))
			r.wants(r.submit("tulipbot.ai"), Started)
			r.through(func(o *netguard.Options) { o.Timeout = 150 * time.Millisecond })

			for _, host := range []string{"acmebot.ai", "www.acmebot.ai", "status.acmebot.ai"} {
				r.net.Site(host, h)
			}

			start := time.Now()

			if got := r.submit("acmebot.ai"); got.Outcome == Started || got.Outcome == StartedPage {
				t.Errorf("it started: %+v", got)
			}

			if r.OwnedBy(bg, "acmebot.ai", hers) {
				t.Error("it proves something")
			}

			if _, ok := r.OwnerStatusPage(bg, "tulipbot.ai", "status.acmebot.ai"); ok {
				t.Error("it is a status page")
			}

			// Eight requests in turn at most, each with an end.
			if took := time.Since(start); took > 12*time.Second {
				t.Errorf("it took %s", took)
			}
		})
	}
}

// S5: only so much of an answer is read, and what stands further on does not
// count.
func TestS5OnlyTheStartOfAnAnswerCounts(t *testing.T) {
	r := newRig(t)
	value := r.OwnerValue("acmebot.ai", hers)
	pad := strings.Repeat("<!-- x -->", netguard.MaxBody/10+1)
	spaces := strings.Repeat("\n", 2<<10)

	r.net.Site("tulipbot.ai", page200("Tulip AI"))
	r.wants(r.submit("tulipbot.ai"), Started)

	for name, tc := range map[string]struct {
		home, file string
		want       bool
	}{
		"a tag before the end":       {"<head>" + meta(value) + pad, "", true},
		"a tag past the end":         {"<head>" + pad + meta(value), "", false},
		"a file with a line break":   {"", value + "\r\n", true},
		"a file with more after it":  {"", value + "\n" + strings.Repeat("x", 4<<10), true},
		"a file with 2000 breaks":    {"", value + spaces, true},
		"a file with more before it": {"", "x\n" + value, true},
		"a value far down the file":  {"", spaces + spaces + value, false},
		"a file that is a page":      {"", "<html>" + value + "</html>", false},
		"a file with two values":     {"", value + "\n" + value, true},
	} {
		r.net.Site("acmebot.ai", func(w http.ResponseWriter, q *http.Request) {
			switch q.URL.Path {
			case "/":
				fmt.Fprint(w, tc.home)
			case strings.TrimPrefix(proof.File("x"), "https://x"):
				fmt.Fprint(w, tc.file)
			}
		})

		if got := r.OwnedBy(bg, "acmebot.ai", hers); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}

	r.net.Site("acmebot.ai", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<head>"+pad+"<title>AI</title>") })
	r.wants(r.submit("acmebot.ai"), DoesntFit)

	r.net.Site("status.acmebot.ai", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, summary, "none", "operational")
		fmt.Fprint(w, strings.Repeat(" ", netguard.MaxBody))
	})

	if _, ok := r.OwnerStatusPage(bg, "tulipbot.ai", "status.acmebot.ai"); ok {
		t.Error("a status page of any size is read")
	}
}

// What is not the site's own plain answer proves nothing.
func TestAProofNeedsTheSitesOwnAnswer(t *testing.T) {
	r := newRig(t)
	good := r.answers(r.OwnerValue("acmebot.ai", hers))
	r.net.Site("acmebot.ai", good)

	if !r.OwnedBy(bg, "acmebot.ai", hers) {
		t.Fatal("not even as it should be")
	}

	r.net.Site("acmebot.ai", func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		good(w, q)
	})

	if r.OwnedBy(bg, "acmebot.ai", hers) {
		t.Error("an answer in a form we did not ask for counts")
	}

	r.net.Site("acmebot.ai", func(w http.ResponseWriter, q *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		good(w, q)
	})

	if r.OwnedBy(bg, "acmebot.ai", hers) {
		t.Error("an error page counts")
	}

	r.net.Site("badcertbot.ai", r.answers(r.OwnerValue("badcertbot.ai", hers)))
	r.net.BadCert("badcertbot.ai")

	if r.OwnedBy(bg, "badcertbot.ai", hers) {
		t.Error("a site nobody can tell from another counts")
	}
}

// A person waits for the proof: however slow the places are, it ends.
func TestAProofEndsWithTheVisitorsPatience(t *testing.T) {
	r := newRig(t)

	ctx, stop := context.WithCancel(bg)
	r.net.Site("acmebot.ai", func(_ http.ResponseWriter, q *http.Request) {
		stop()
		<-q.Context().Done()
	})

	done := make(chan bool, 1)
	go func() { done <- r.OwnedBy(ctx, "acmebot.ai", hers) }()

	select {
	case got := <-done:
		if got {
			t.Error("proved")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it goes on after the visitor has left")
	}

	// Its place is free again.
	if len(r.proofs) != 0 {
		t.Errorf("%d places are still taken", len(r.proofs))
	}
}
