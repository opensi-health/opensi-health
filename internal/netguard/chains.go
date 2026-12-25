package netguard

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"sync"
	"time"
)

const (
	// chainFor is how long a verified certificate chain is taken as verified.
	chainFor = 24 * time.Hour
	// maxChains bounds how many are remembered: one for each site, and about
	// 60 bytes for each.
	maxChains = 100_000
)

// chains verifies the certificates of the sites we ask, and remembers what it
// has verified. Checking the signatures of a chain is half of what a check
// costs, and a site shows the same chain every time for weeks.
//
// Nothing is taken on trust: a chain is known by the hash of every byte the
// site sent and of the name it was asked by, so another certificate, another
// intermediate or another name is verified in full. That the site holds the
// certificate's key is proved in each handshake, as always. A chain that was
// refused is never remembered, and a remembered one is over when the first of
// its certificates is.
type chains struct {
	roots *x509.CertPool // nil for the system's
	now   func() time.Time

	mu    sync.Mutex
	until map[[sha256.Size]byte]time.Time
}

func newChains(roots *x509.CertPool) *chains {
	return &chains{roots: roots, now: time.Now, until: map[[sha256.Size]byte]time.Time{}}
}

// verify is a tls.Config's VerifyConnection. It answers as crypto/tls does.
func (c *chains) verify(s tls.ConnectionState) error {
	if len(s.PeerCertificates) == 0 || s.ServerName == "" {
		return errors.New("netguard: no certificate, or no name to hold it against")
	}

	key, now := chainKey(s), c.now()

	c.mu.Lock()
	until, ok := c.until[key]
	c.mu.Unlock()

	if ok && now.Before(until) {
		return nil
	}

	o := x509.VerifyOptions{Roots: c.roots, CurrentTime: now, DNSName: s.ServerName, Intermediates: x509.NewCertPool()}
	for _, i := range s.PeerCertificates[1:] {
		o.Intermediates.AddCert(i)
	}

	found, err := s.PeerCertificates[0].Verify(o)
	if err != nil {
		return &tls.CertificateVerificationError{UnverifiedCertificates: s.PeerCertificates, Err: err}
	}

	until = now.Add(chainFor)

	for _, x := range found[0] {
		if x.NotAfter.Before(until) {
			until = x.NotAfter
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.until) >= maxChains {
		c.trim(now)
	}

	c.until[key] = until

	return nil
}

// trim forgets what is over, and everything where that does not make room:
// each chain is then verified once more.
func (c *chains) trim(now time.Time) {
	for k, t := range c.until {
		if !now.Before(t) {
			delete(c.until, k)
		}
	}

	if len(c.until) >= maxChains {
		clear(c.until)
	}
}

func chainKey(s tls.ConnectionState) [sha256.Size]byte {
	h := sha256.New()

	put := func(b []byte) {
		var n [4]byte

		binary.BigEndian.PutUint32(n[:], uint32(len(b)))
		h.Write(n[:])
		h.Write(b)
	}

	put([]byte(s.ServerName))

	for _, x := range s.PeerCertificates {
		put(x.Raw)
	}

	return [sha256.Size]byte(h.Sum(nil))
}
