// Package sitestest is the storage of submitted websites in memory, for tests.
package sitestest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// Repo is the storage in memory.
type Repo struct {
	Mu      sync.Mutex
	next    uint32
	Sites   map[uint32]store.Site
	Days    map[string]store.SiteDay
	Outages map[uint64]store.SiteOutage
	Reviews map[string]store.SiteReview
	Fits    map[string]bool
	Nos     map[string]string
	Fail    error
}

// New is an empty storage.
func New() *Repo {
	return &Repo{
		Sites: map[uint32]store.Site{}, Days: map[string]store.SiteDay{}, Outages: map[uint64]store.SiteOutage{},
		Reviews: map[string]store.SiteReview{}, Fits: map[string]bool{}, Nos: map[string]string{},
	}
}

func (r *Repo) lock() func() { r.Mu.Lock(); return r.Mu.Unlock }

func (r *Repo) LoadSites(context.Context) ([]store.Site, error) {
	defer r.lock()()

	var out []store.Site
	for _, v := range r.Sites {
		out = append(out, v)
	}

	return out, r.Fail
}

func (r *Repo) CreateSite(_ context.Context, v store.Site) (uint32, error) {
	defer r.lock()()

	for _, o := range r.Sites {
		if o.Host == v.Host {
			return 0, errors.New("duplicate")
		}
	}

	r.next++
	v.ID = r.next
	r.Sites[v.ID] = v

	return v.ID, r.Fail
}

func (r *Repo) SaveSite(_ context.Context, v store.Site) error {
	defer r.lock()()

	if _, ok := r.Sites[v.ID]; ok {
		r.Sites[v.ID] = v
	}

	return r.Fail
}

func (r *Repo) DeleteSite(_ context.Context, id uint32) error {
	defer r.lock()()
	delete(r.Sites, id)

	return r.Fail
}

func (r *Repo) SiteDaysSince(_ context.Context, from time.Time) ([]store.SiteDay, error) {
	return r.daysOf(0, from), r.Fail
}

func (r *Repo) SiteDaysOf(_ context.Context, id uint32, from time.Time) ([]store.SiteDay, error) {
	return r.daysOf(id, from), r.Fail
}

func (r *Repo) daysOf(id uint32, from time.Time) []store.SiteDay {
	defer r.lock()()

	var out []store.SiteDay

	for _, d := range r.Days {
		if (id == 0 || d.SiteID == id) && !d.Day.Before(from.Truncate(24*time.Hour)) {
			out = append(out, d)
		}
	}

	return out
}

func (r *Repo) SaveSiteDays(_ context.Context, days []store.SiteDay) error {
	defer r.lock()()

	for _, d := range days {
		r.Days[fmt.Sprint(d.SiteID, d.Day)] = d
	}

	return r.Fail
}

func (r *Repo) OpenSiteOutages(_ context.Context, since time.Time) ([]store.SiteOutage, error) {
	defer r.lock()()

	var out []store.SiteOutage

	for _, o := range r.Outages {
		if o.EndedAt.IsZero() || !o.EndedAt.Before(since) {
			out = append(out, o)
		}
	}

	return out, r.Fail
}

func (r *Repo) SiteOutagesOf(_ context.Context, id uint32, _ time.Time) ([]store.SiteOutage, error) {
	defer r.lock()()

	var out []store.SiteOutage

	for _, o := range r.Outages {
		if o.SiteID == id {
			out = append(out, o)
		}
	}

	return out, r.Fail
}

func (r *Repo) SitesWithOutage(context.Context) (map[uint32]bool, error) {
	defer r.lock()()

	out := map[uint32]bool{}
	for _, o := range r.Outages {
		out[o.SiteID] = true
	}

	return out, r.Fail
}

func (r *Repo) BeginSiteOutage(_ context.Context, id uint32, at time.Time, reason string) (uint64, error) {
	defer r.lock()()

	if r.Fail != nil {
		return 0, r.Fail
	}

	n := uint64(len(r.Outages) + 1)
	r.Outages[n] = store.SiteOutage{ID: n, SiteID: id, StartedAt: at, Reason: reason}

	return n, r.Fail
}

func (r *Repo) WorsenSiteOutage(_ context.Context, n uint64, reason string) error {
	defer r.lock()()

	o := r.Outages[n]
	o.Reason = reason
	r.Outages[n] = o

	return r.Fail
}

func (r *Repo) EndSiteOutage(_ context.Context, n uint64, at time.Time) error {
	defer r.lock()()

	if r.Fail != nil {
		return r.Fail
	}

	o := r.Outages[n]
	o.EndedAt = at
	r.Outages[n] = o

	return r.Fail
}

func (r *Repo) SiteReviews(context.Context) ([]store.SiteReview, error) {
	defer r.lock()()

	var out []store.SiteReview
	for _, v := range r.Reviews {
		out = append(out, v)
	}

	return out, r.Fail
}

func (r *Repo) AskSiteReview(_ context.Context, host, why, said string, now time.Time) error {
	defer r.lock()()

	v, ok := r.Reviews[host+"|"+why]
	if !ok || !v.ClosedAt.IsZero() {
		v = store.SiteReview{Host: host, Why: why, CreatedAt: now, N: v.N}
	}

	v.N++
	v.Said = said
	r.Reviews[host+"|"+why] = v

	return r.Fail
}

func (r *Repo) SettleSiteReview(_ context.Context, host, why, verdict string, now time.Time) error {
	defer r.lock()()

	v, ok := r.Reviews[host+"|"+why]
	if !ok {
		v = store.SiteReview{Host: host, Why: why, CreatedAt: now}
	}

	v.ClosedAt, v.Verdict = now, verdict
	r.Reviews[host+"|"+why] = v

	return r.Fail
}

func (r *Repo) LapseSiteReview(_ context.Context, host, why, said string, now time.Time) (bool, error) {
	defer r.lock()()

	v, ok := r.Reviews[host+"|"+why]
	if !ok || !v.ClosedAt.IsZero() || v.Said != said || r.Fail != nil {
		return false, r.Fail
	}

	v.ClosedAt, v.Verdict = now, store.VerdictLapsed
	r.Reviews[host+"|"+why] = v

	return true, nil
}

func (r *Repo) ForgetSiteReviews(_ context.Context, host string, whys ...string) error {
	defer r.lock()()

	for _, w := range whys {
		delete(r.Reviews, host+"|"+w)
	}

	return r.Fail
}

func (r *Repo) ForgetSiteClaim(_ context.Context, host, keep string) error {
	defer r.lock()()

	k := host + "|" + store.ReviewFit
	if v, ok := r.Reviews[k]; ok && v.Said != keep {
		delete(r.Reviews, k)
	}

	return r.Fail
}

func (r *Repo) SiteFits(context.Context) ([]string, error) {
	defer r.lock()()

	var out []string
	for d := range r.Fits {
		out = append(out, d)
	}

	return out, r.Fail
}

func (r *Repo) AddSiteFit(_ context.Context, d string, _ time.Time) error {
	defer r.lock()()
	r.Fits[d] = true

	return r.Fail
}

func (r *Repo) RemoveSiteFit(_ context.Context, d string) error {
	defer r.lock()()
	delete(r.Fits, d)

	return r.Fail
}

func (r *Repo) SiteNos(context.Context) (map[string]string, error) {
	defer r.lock()()

	out := map[string]string{}
	for h, how := range r.Nos {
		out[h] = how
	}

	return out, r.Fail
}

func (r *Repo) AddSiteNo(_ context.Context, host, how string, _ time.Time) error {
	defer r.lock()()

	if r.Nos[host] != store.OptOutOwner {
		r.Nos[host] = how
	}

	return r.Fail
}

func (r *Repo) RemoveSiteNo(_ context.Context, host string) error {
	defer r.lock()()
	delete(r.Nos, host)

	return r.Fail
}
