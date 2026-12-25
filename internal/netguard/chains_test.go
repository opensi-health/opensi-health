package netguard

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"testing"
	"time"
)

var chainDay = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func ecKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()

	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	return k
}

func newAuthority(t *testing.T) authority {
	t.Helper()

	k := ecKey(t)
	x := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "chains"}, NotBefore: chainDay.AddDate(0, 0, -1), NotAfter: chainDay.AddDate(1, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}

	return authority{issue(t, x, x, &k.PublicKey, k), k}
}

func issue(t *testing.T, x, parent *x509.Certificate, pub *ecdsa.PublicKey, by *ecdsa.PrivateKey) *x509.Certificate {
	t.Helper()

	der, err := x509.CreateCertificate(rand.Reader, x, parent, pub, by)
	if err != nil {
		t.Fatal(err)
	}

	out, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func (a authority) leaf(t *testing.T, host string, serial int64, until time.Time, key *ecdsa.PrivateKey) *x509.Certificate {
	t.Helper()

	return issue(t, &x509.Certificate{
		SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host}, NotBefore: chainDay.AddDate(0, 0, -1), NotAfter: until,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, a.cert, &key.PublicKey, a.key)
}

func shown(host string, certs ...*x509.Certificate) tls.ConnectionState {
	return tls.ConnectionState{ServerName: host, PeerCertificates: certs}
}

// S12: a chain is remembered only as it was verified. Another name, another
// certificate, another issuer or a later day is verified again.
func TestS12ARememberedChainIsNoShortcutForAnother(t *testing.T) {
	good, other, key := newAuthority(t), newAuthority(t), ecKey(t)
	roots := x509.NewCertPool()
	roots.AddCert(good.cert)

	now := chainDay
	c := newChains(roots)
	c.now = func() time.Time { return now }

	ends := chainDay.Add(6 * time.Hour)
	site := good.leaf(t, "a.example.com", 2, ends, key)

	if err := c.verify(shown("a.example.com", site)); err != nil {
		t.Fatal(err)
	}

	// Remembered: it holds with no root to verify it by.
	c.roots = x509.NewCertPool()

	if err := c.verify(shown("a.example.com", site)); err != nil {
		t.Errorf("the same chain was verified again: %v", err)
	}

	c.roots = roots

	var wrong *tls.CertificateVerificationError

	for what, s := range map[string]tls.ConnectionState{
		"another name":             shown("b.example.com", site),
		"another issuer":           shown("a.example.com", other.leaf(t, "a.example.com", 2, ends, key)),
		"an expired one":           shown("a.example.com", good.leaf(t, "a.example.com", 3, chainDay.Add(-time.Minute), key)),
		"one for somebody else":    shown("a.example.com", good.leaf(t, "c.example.com", 4, ends, key)),
		"the same, tampered with":  shown("a.example.com", tampered(t, site)),
		"no name":                  shown("", site),
		"no certificate":           shown("a.example.com"),
		"a remembered root's host": shown("a.example.com", good.cert),
	} {
		for range 2 { // a refusal is not remembered as anything else either
			if err := c.verify(s); err == nil {
				t.Errorf("%s was accepted", what)
			} else if len(s.PeerCertificates) > 0 && s.ServerName != "" && (!errors.As(err, &wrong) || reasonOf(t.Context(), err) != BadCert) {
				t.Errorf("%s: %v is not a certificate's failure", what, err)
			}
		}
	}

	// The certificate runs out before the day is over.
	now = ends.Add(time.Second)

	if err := c.verify(shown("a.example.com", site)); err == nil {
		t.Error("a certificate that ran out was still taken as verified")
	}

	// One that lasts is verified again each day: a root may have gone.
	now = chainDay
	lasting := good.leaf(t, "d.example.com", 5, chainDay.AddDate(0, 2, 0), key)

	if err := c.verify(shown("d.example.com", lasting)); err != nil {
		t.Fatal(err)
	}

	c.roots, now = x509.NewCertPool(), chainDay.Add(chainFor)

	if err := c.verify(shown("d.example.com", lasting)); err == nil {
		t.Error("a chain was taken as verified for more than a day")
	}
}

// tampered is the certificate with one bit of its signature turned.
func tampered(t *testing.T, x *x509.Certificate) *x509.Certificate {
	t.Helper()

	raw := append([]byte(nil), x.Raw...)
	raw[len(raw)-1] ^= 1

	out, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

// S12: who shows a site's certificate without its key is refused in the
// handshake, also when the chain is remembered.
func TestS12ACertificateWithoutItsKeyIsRefused(t *testing.T) {
	a, key := newAuthority(t), ecKey(t)
	roots := x509.NewCertPool()
	roots.AddCert(a.cert)

	conf := tlsConfig(roots)
	conf.ServerName = "a.example.com"
	c := newChains(roots)
	c.now = func() time.Time { return chainDay }
	conf.VerifyConnection = c.verify

	site := a.leaf(t, "a.example.com", 2, chainDay.AddDate(0, 1, 0), key)

	shake := func(key *ecdsa.PrivateKey) error {
		ours, theirs := net.Pipe()
		defer ours.Close()

		srv := tls.Server(theirs, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{site.Raw}, PrivateKey: key}}})

		go func() { _ = srv.Handshake(); _ = theirs.Close() }()

		return tls.Client(ours, conf).HandshakeContext(t.Context())
	}

	if err := shake(key); err != nil {
		t.Fatal(err)
	}

	if err := shake(ecKey(t)); err == nil {
		t.Error("a server without the certificate's key was taken for the site")
	}
}

func TestTheRememberedChainsAreBounded(t *testing.T) {
	c := newChains(nil)
	for i := range maxChains {
		c.until[[32]byte{byte(i), byte(i >> 8), byte(i >> 16)}] = chainDay.Add(time.Duration(i%2) * time.Hour)
	}

	c.trim(chainDay)

	if n := len(c.until); n == 0 || n > maxChains/2 {
		t.Errorf("%d left of %d, want those that are not over", n, maxChains)
	}

	for i := range maxChains {
		c.until[[32]byte{byte(i), byte(i >> 8), byte(i >> 16), 1}] = chainDay.Add(time.Hour)
	}

	if c.trim(chainDay); len(c.until) != 0 {
		t.Errorf("%d kept past the bound", len(c.until))
	}
}
