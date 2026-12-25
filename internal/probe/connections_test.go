package probe

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A status page is read every two minutes. Beginning each read with a full
// handshake was most of what the site did all day.
func TestAReadDoesNotBeginWithAFullHandshake(t *testing.T) {
	var opened, resumed atomic.Int64

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.TLS.DidResume {
			resumed.Add(1)
		}
	}))
	srv.TLS = &tls.Config{VerifyConnection: func(tls.ConnectionState) error { opened.Add(1); return nil }}
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	c := NewClient(nil)

	tr := c.http.Transport.(*http.Transport)
	if tr.IdleConnTimeout <= 2*time.Minute || tr.MaxIdleConns < 300 {
		t.Errorf("a connection is kept for %v, and %d of them: less than from one read to the next, or than there are pages", tr.IdleConnTimeout, tr.MaxIdleConns)
	}

	tr.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs

	read := func() {
		t.Helper()

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		resp, release, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}

		if resp.StatusCode != http.StatusOK || resp.ProtoMajor != 2 {
			t.Errorf("%s %s", resp.Proto, resp.Status)
		}

		release()
	}

	read()
	read()

	if n := opened.Load(); n != 1 {
		t.Errorf("two reads opened %d connections", n)
	}

	// The site closed it: the next connection takes up where it was.
	tr.CloseIdleConnections()
	read()

	if opened.Load() != 2 || resumed.Load() != 1 {
		t.Errorf("%d connections, %d resumed; want 2 and 1", opened.Load(), resumed.Load())
	}
}

// A certificate that is not trusted is refused, as before.
func TestAnUnknownCertificateIsRefused(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	if _, release, err := NewClient(nil).Do(req); err == nil {
		release()
		t.Error("a certificate that nobody we trust signed was taken")
	}
}

// path is the network between us and a site. cut drops from then on what its
// connections carry, without a word, as a router that has forgotten them does.
// New ones work.
type path struct {
	net.Listener
	to string

	mu   sync.Mutex
	dead []*atomic.Bool
}

func (p *path) serve() {
	for {
		in, err := p.Accept()
		if err != nil {
			return
		}

		out, err := net.Dial("tcp", p.to)
		if err != nil {
			_ = in.Close()

			continue
		}

		dead := &atomic.Bool{}

		p.mu.Lock()
		p.dead = append(p.dead, dead)
		p.mu.Unlock()

		pipe := func(dst, src net.Conn) {
			buf := make([]byte, 32<<10)

			for {
				n, err := src.Read(buf)
				if err != nil {
					_ = dst.Close()

					return
				}

				if !dead.Load() {
					_, _ = dst.Write(buf[:n])
				}
			}
		}

		go pipe(in, out)
		go pipe(out, in)
	}
}

func (p *path) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()

	for _, d := range p.dead {
		d.Store(true)
	}
}

// A connection that dies without a word costs no read of a page that is read
// again two minutes later.
func TestADeadConnectionIsNotUsedAgain(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	p := &path{Listener: l, to: srv.Listener.Addr().String()}
	go p.serve()

	c := NewClient(nil)
	tr := c.http.Transport.(*http.Transport)
	tr.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs

	if h := tr.HTTP2; h == nil || h.SendPingTimeout <= 0 || h.SendPingTimeout+h.PingTimeout >= 2*time.Minute {
		t.Fatalf("a dead connection is not found out between two reads: %+v", h)
	}

	// The same, a thousand times faster.
	tr.HTTP2 = &http.HTTP2Config{SendPingTimeout: tr.HTTP2.SendPingTimeout / 1000, PingTimeout: tr.HTTP2.PingTimeout / 100}

	read := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+l.Addr().String(), http.NoBody)
		if err != nil {
			return err
		}

		_, release, err := c.Do(req)
		release()

		return err
	}

	if err := read(); err != nil {
		t.Fatal(err)
	}

	p.cut()
	time.Sleep(500 * time.Millisecond)

	if err := read(); err != nil {
		t.Errorf("the read after a connection died: %v", err)
	}
}

// Once an hour every connection is a new one: a page that has moved to
// another address is found there.
func TestConnectionsAreRenewed(t *testing.T) {
	closed := 0
	c := NewClient(idleCloser{func() { closed++ }})

	for m := range 3 * 60 {
		c.renew(c.fresh.Add(time.Minute))
		c.renew(time.Now().Add(time.Duration(m) * time.Minute))
	}

	if closed != 2 {
		t.Errorf("closed %d times in three hours, want 2", closed)
	}
}

type idleCloser struct{ f func() }

func (idleCloser) RoundTrip(*http.Request) (*http.Response, error) { return nil, http.ErrNotSupported }
func (i idleCloser) CloseIdleConnections()                         { i.f() }
