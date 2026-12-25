// Package guardtest is a small internet for tests of code that asks websites
// through netguard: names with addresses, and https sites with certificates
// the client trusts. Everything runs on this machine; the guard sees the
// public addresses the names were given.
package guardtest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
)

// PublicAddr is the address Site gives a name.
const PublicAddr = "93.184.216.34"

// Net is the internet of one test.
type Net struct {
	srv  *httptest.Server
	pool *x509.CertPool
	ca   *x509.Certificate
	key  *ecdsa.PrivateKey

	mu     sync.Mutex
	names  map[string][]string
	sites  map[string]http.Handler
	bad    map[string]bool
	certs  map[string]*tls.Certificate
	dials  []netip.AddrPort
	asked  []string
	serial int64
}

// New starts an empty internet that ends with the test.
func New(t testing.TB) *Net {
	t.Helper()

	n := &Net{
		names: map[string][]string{}, sites: map[string]http.Handler{}, bad: map[string]bool{},
		certs: map[string]*tls.Certificate{}, serial: 1, pool: x509.NewCertPool(),
	}

	var err error
	if n.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		t.Fatal(err)
	}

	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "guardtest"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}

	der, err := x509.CreateCertificate(rand.Reader, root, root, &n.key.PublicKey, n.key)
	if err != nil {
		t.Fatal(err)
	}

	if n.ca, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}

	n.pool.AddCert(n.ca)

	n.srv = httptest.NewUnstartedServer(http.HandlerFunc(n.serve))
	n.srv.TLS = &tls.Config{GetCertificate: n.certificate}
	n.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	n.srv.StartTLS()

	t.Cleanup(func() {
		n.srv.CloseClientConnections()
		n.srv.Close()
	})

	return n
}

// Site serves h at https://host, at PublicAddr.
func (n *Net) Site(host string, h http.HandlerFunc) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.sites[host] = h

	if _, ok := n.names[host]; !ok {
		n.names[host] = []string{PublicAddr}
	}
}

// Name sets the addresses a name resolves to from now on; none removes it.
func (n *Net) Name(host string, addrs ...string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if len(addrs) == 0 {
		delete(n.names, host)

		return
	}

	n.names[host] = addrs
}

// BadCert makes a site answer with a certificate nobody trusts for its name.
func (n *Net) BadCert(host string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.bad[host] = true
}

// Dials are the addresses connected to so far, after the guard.
func (n *Net) Dials() []netip.AddrPort {
	n.mu.Lock()
	defer n.mu.Unlock()

	return append([]netip.AddrPort(nil), n.dials...)
}

// Asked are the requests the sites received so far, as "host/path?query".
func (n *Net) Asked() []string {
	n.mu.Lock()
	defer n.mu.Unlock()

	return append([]string(nil), n.asked...)
}

// Options are the client options that lead into this internet.
func (n *Net) Options(own ...string) netguard.Options {
	return netguard.Options{
		Own: own, Resolver: n, RootCAs: n.pool,
		Connect: func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
			n.mu.Lock()
			n.dials = append(n.dials, to)
			n.mu.Unlock()

			return (&net.Dialer{}).DialContext(ctx, "tcp", n.srv.Listener.Addr().String())
		},
	}
}

// Client is a guarded client in this internet.
func (n *Net) Client(own ...string) *netguard.Client { return netguard.NewClient(n.Options(own...)) }

// LookupIPAddr answers for the names given, so a Net is a netguard.Resolver.
func (n *Net) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	n.mu.Lock()
	defer n.mu.Unlock()

	addrs, ok := n.names[strings.TrimSuffix(host, ".")]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}

	out := make([]net.IPAddr, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, net.IPAddr{IP: net.ParseIP(a)})
	}

	return out, nil
}

func (n *Net) serve(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	h := n.sites[r.Host]
	n.asked = append(n.asked, r.Host+r.URL.RequestURI())
	n.mu.Unlock()

	if h == nil {
		http.Error(w, "no such site in this test", http.StatusMisdirectedRequest)

		return
	}

	h.ServeHTTP(w, r)
}

func (n *Net) certificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	name := hello.ServerName
	if n.bad[name] {
		name = "somebody-else.example.org"
	}

	if c := n.certs[name]; c != nil {
		return c, nil
	}

	n.serial++

	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(n.serial), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, n.ca, &n.key.PublicKey, n.key)
	if err != nil {
		return nil, err
	}

	c := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: n.key}
	n.certs[name] = c

	return c, nil
}
