package sites

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/proof"
	"github.com/opensi-health/opensi-health/internal/store"
)

// An owner proves that a site is theirs by putting a value where only the
// owner can: in the head of the home page, at a fixed address of the site, or
// in the DNS. The value is
// made from a random part that only the owner's browser has, so one left in
// place helps nobody else.

// CanProve reports whether owners can prove themselves on this instance.
func (s *Service) CanProve() bool { return s.o.Secret != "" && s.o.TXT != nil }

// OwnerValue is the value for a host and the random part of one browser.
func (s *Service) OwnerValue(host, random string) string {
	if !s.CanProve() || random == "" {
		return ""
	}

	m := hmac.New(sha256.New, []byte(s.o.Secret))
	_, _ = m.Write([]byte("site-owner|" + host + random))

	return proof.Value(hex.EncodeToString(m.Sum(nil)))
}

// OwnedBy reads the three places and reports whether one of them holds the
// value of this browser.
func (s *Service) OwnedBy(ctx context.Context, host, random string) bool {
	want := s.OwnerValue(host, random)
	if want == "" {
		return false
	}

	ctx, cancel := context.WithTimeout(ctx, ownerTimeout)
	defer cancel()

	// A few proofs are read at one time.
	select {
	case s.proofs <- struct{}{}:
		defer func() { <-s.proofs }()
	case <-ctx.Done():
		return false
	}

	// The home page is read beside the DNS and the file: a person waits.
	names := []string{host}
	if www := netguard.WWW(host); www != "" {
		names = append(names, www)
	}

	found := make(chan bool, 1+len(names))

	go func() {
		r, err := s.proof.Look(ctx, host, strings.TrimPrefix(want, proof.Value("")))
		found <- err == nil && r.Found != proof.None
	}()

	for _, at := range names {
		go func() { found <- s.ownerMeta(ctx, at, want) }()
	}

	for range cap(found) {
		if <-found {
			return true
		}
	}

	return false
}

// Prove is OwnedBy for the visitor at an address. One visitor has one proof
// read at a time, and an IPv6 network of 48 bits NetworkShare of them, so
// that few visitors do not hold every place. busy is true when this one was
// not read for that reason.
func (s *Service) Prove(ctx context.Context, host, random, addr string) (owned, busy bool) {
	done, ok := s.startProof(addr)
	if !ok {
		return false, true
	}
	defer done()

	return s.OwnedBy(ctx, host, random), false
}

// startProof takes the visitor's own place for a proof, and returns what
// gives it back.
func (s *Service) startProof(addr string) (done func(), ok bool) {
	places := s.tally.places(addr, s.now())

	s.provingMu.Lock()
	defer s.provingMu.Unlock()

	for _, p := range places {
		if s.proving[p.sum] >= p.share {
			return nil, false
		}
	}

	if s.proving == nil {
		s.proving = map[sum]int{}
	}

	for _, p := range places {
		s.proving[p.sum]++
	}

	return func() {
		s.provingMu.Lock()
		defer s.provingMu.Unlock()

		for _, p := range places {
			if s.proving[p.sum]--; s.proving[p.sum] <= 0 {
				delete(s.proving, p.sum)
			}
		}
	}, true
}

// ownerTimeout bounds how long an owner waits for the proof to be read.
const ownerTimeout = 8 * time.Second

// asked lets internal/proof read its file through the guarded client of the
// checks: the same rules hold for every request to a website somebody added.
type asked struct{ asker Asker }

func (a asked) RoundTrip(q *http.Request) (*http.Response, error) {
	r := a.asker.Get(q.Context(), q.URL.String(), netguard.Ask{Body: 4 << 10, Accept: q.Header.Get("Accept")})
	if r.Reason != netguard.Answered {
		return nil, errors.New(string(r.Reason))
	}

	return &http.Response{StatusCode: r.Code, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(r.Body)), Request: q}, nil
}

type txtFunc func(ctx context.Context, name string) ([]string, error)

func (f txtFunc) LookupTXT(ctx context.Context, name string) ([]string, error) { return f(ctx, name) }

// newProof looks for owners' values in the DNS and in a file. No redirect is
// followed: one may lead to a page anyone can write.
func newProof(s *Service) *proof.Checker { return NewProof(current{s}, s.o.TXT) }

// current asks through whatever client the service has then.
type current struct{ s *Service }

func (c current) Get(ctx context.Context, address string, ask netguard.Ask) netguard.Answer {
	return c.s.o.Asker.Get(ctx, address, ask)
}

// NewProof is the same for another part of the site that has to know whose a
// website is.
func NewProof(asker Asker, txt func(ctx context.Context, name string) ([]string, error)) *proof.Checker {
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return proof.New(&http.Client{Transport: asked{asker}, CheckRedirect: stay}, txtFunc(txt))
}

// OwnerStops is an owner's no: the checks stop, the page goes, and no one can
// submit the host or anything under it again. saved is false when that could
// not be written and would be gone after a restart.
func (s *Service) OwnerStops(ctx context.Context, host string) (saved bool) {
	return s.no(ctx, host, store.OptOutOwner)
}

// OwnerAllows takes that no back. free is false while a name above it, or its
// robots.txt, still says no.
func (s *Service) OwnerAllows(ctx context.Context, host string) (free bool) {
	s.yesAgain(ctx, host)

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.said(host) == ""
}

// OwnerSaidNo reports whether this very host is one whose owner said no.
func (s *Service) OwnerSaidNo(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.nos[host] == store.OptOutOwner
}

// OwnerStatusPage makes a status page the source of a site's state. It has to
// be one we can read, whose own owner has not said no, that the safety filter
// does not list and, outside the site's own domain, whose name looks like no
// known one. It takes a place among those we read.
func (s *Service) OwnerStatusPage(ctx context.Context, host, raw string) (found string, ok bool) {
	at, err := netguard.Host(raw, s.o.Own...)
	if err != nil {
		return "", false
	}

	domain, _ := netguard.Domain(host)

	// may reports whether the page can be taken as things stand. The lock is
	// held.
	may := func(st *site) bool {
		return st != nil && s.sites[host] == st && s.said(at) == "" && (st.Source == store.SiteOfficial || s.officials() < MaxOfficial) &&
			(at == domain || strings.HasSuffix(at, "."+domain) || !s.suspect(at))
	}

	s.mu.Lock()
	st := s.sites[host]
	ok = may(st)
	s.mu.Unlock()

	if !ok {
		return "", false
	}

	ctx, cancel := context.WithTimeout(ctx, 3*netguard.CheckTimeout)
	defer cancel()

	if s.filter(ctx, at) != filterClean {
		return "", false
	}

	p, ok := s.statusPage(ctx, at)
	if !ok {
		return "", false
	}

	now := s.now()

	s.mu.Lock()

	// Things may have changed while it was read.
	if !may(st) {
		s.mu.Unlock()

		return "", false
	}

	outage := st.outage
	ended := Event{Kind: SiteUnclear, SiteID: st.ID, OutageID: outage, Host: st.Host, Official: st.Source == store.SiteOfficial, State: p.State,
		Worst: st.h.worst, Switched: true, Since: st.began, At: now}
	st.outage, st.owed = 0, false
	st.Source, st.StatusURL, st.Format = store.SiteOfficial, p.URL, p.Format
	st.h = health{State: p.State, Since: now, worst: p.State}
	st.State, st.StateSince, st.Fails = uint8(p.State), now, 0
	st.last, st.due = now, now.Add(PageEvery)
	st.StoppedAt = time.Time{}
	delete(s.pages, host)
	s.mu.Unlock()

	// A failure of our own check ends with our own check, and who was told of
	// it is told so.
	if outage != 0 {
		s.close(ctx, outage, now)
		s.o.Alert(ended)
	}

	s.save(ctx, st)

	if p.State.Bad() {
		s.begin(ctx, st, now, p.State.Slug(), false)
	}

	return at, true
}

// OwnerHost reads the host an owner's page is about.
func (s *Service) OwnerHost(raw string) (string, bool) {
	host, err := netguard.Host(raw, s.o.Own...)
	if err != nil {
		return "", false
	}

	host = netguard.Key(host)

	// A site of the catalog is not one of ours to take down here.
	return host, s.o.Catalog().ServiceAt(host) == nil && !strings.Contains(host, "/")
}
