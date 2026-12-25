package myservices

import (
	"context"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

const (
	// LooksPerMinute is how many first checks all visitors together get
	// before anybody signs in. They come out of the same room as the checks
	// of the teams.
	LooksPerMinute = 30
	// LooksPerDomain is how many of them one registered domain gets. It is
	// beside the share the teams have of it: what a visitor types must never
	// put off a check that somebody relies on.
	LooksPerDomain = 2
	// lookFor is more than a check may take (netguard ends it after 10
	// seconds), so that a site that hangs is said to be too slow.
	lookFor = 15 * time.Second
)

// Seen is the first check of an address nobody watches yet. Nothing of it is
// stored.
type Seen struct {
	Address string
	Verdict netguard.Verdict
	Reason  string
	Code    int
	MS      int
	// Checked is false when there was no room for a check now, or when the
	// trouble may be ours.
	Checked bool
}

// Look checks an address once, by the rules of any other check. An error is
// what is wrong with the address, worded for the person who typed it.
func (m *Manager) Look(ctx context.Context, raw string) (Seen, error) {
	address, err := netguard.Address(raw, m.o.Own...)
	if err != nil {
		return Seen{}, httpx.BadRequest(sentence(err.Error()))
	}

	outs, err := m.o.Repo.SiteOptOuts(ctx)
	if err != nil {
		return Seen{}, err
	}

	if netguard.NewOptOuts(outs).CoversAddress(address) {
		return Seen{}, ErrOwnerRefused
	}

	out := Seen{Address: address}

	if !m.r.reserve(domainOf(address)) {
		return out, nil
	}
	defer m.r.release()

	ctx, stop := context.WithTimeout(ctx, lookFor)
	defer stop()

	switch r := m.o.Checker.Resolve(ctx, address); r {
	case netguard.Answered:
	case netguard.Stopped:
		return out, nil
	default:
		return Seen{}, httpx.BadRequest(r.Text())
	}

	s := store.Service{Address: address}
	a := m.o.Checker.Get(ctx, address, ask(s))
	v, reason := judge(s, a)

	if reason == netguard.Stopped || v == netguard.Failed && !m.o.Trusted(m.o.Now()) {
		return out, nil
	}

	out.Verdict, out.Reason, out.Code, out.MS, out.Checked = v, string(reason), a.Code, int(a.Took/time.Millisecond), true

	return out, nil
}

// reserve takes the room of one check outside the runner's own round.
func (r *Runner) reserve(domain string) bool {
	now := r.o.Now()

	r.mu.Lock()
	defer r.mu.Unlock()

	r.all, r.looks = recent(r.all, now), recent(r.looks, now)

	for d, l := range r.looked {
		if l = recent(l, now); len(l) == 0 {
			delete(r.looked, d)
		} else {
			r.looked[d] = l
		}
	}

	if r.free == 0 || len(r.all) >= MaxPerMinute || len(r.looks) >= LooksPerMinute || len(r.looked[domain]) >= LooksPerDomain {
		return false
	}

	r.free--
	r.all = append(r.all, now)
	r.looks = append(r.looks, now)
	r.looked[domain] = append(r.looked[domain], now)

	return true
}

func (r *Runner) release() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.free++
}
