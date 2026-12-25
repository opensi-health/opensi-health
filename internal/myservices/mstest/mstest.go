// Package mstest is a store of services in memory, for tests of the runner,
// the pages and the API.
package mstest

import (
	"cmp"
	"context"
	"fmt"
	"hash"
	"hash/fnv"
	"slices"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// Repo implements myservices.Repo.
type Repo struct {
	mu sync.Mutex

	Rows    map[uint64]*store.Service
	Plans   map[uint64]string // by team; missing is "free"
	Others  map[uint64]int    // other private targets of a team, all older
	Lives   map[uint64]store.ServiceLive
	Days    map[uint64]map[string]store.ServiceDay
	Outages []store.ServiceOutage
	Outs    []string
	Domains []store.TeamDomain
	// Fail, when set, is asked before each write and read.
	Fail func(op string) error

	// Read counts the reads of the services themselves, and Wrote the rows
	// written for the checks.
	Read, Wrote int

	last uint64
}

// New builds an empty store.
func New() *Repo {
	return &Repo{
		Rows: map[uint64]*store.Service{}, Plans: map[uint64]string{}, Others: map[uint64]int{},
		Lives: map[uint64]store.ServiceLive{}, Days: map[uint64]map[string]store.ServiceDay{},
	}
}

func (r *Repo) lock(op string) (func(), error) {
	r.mu.Lock()

	if r.Fail != nil {
		if err := r.Fail(op); err != nil {
			r.mu.Unlock()

			return nil, err
		}
	}

	return r.mu.Unlock, nil
}

// Set runs f with the store locked.
func (r *Repo) Set(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()

	f()
}

func (r *Repo) sorted() []*store.Service {
	out := make([]*store.Service, 0, len(r.Rows))
	for _, s := range r.Rows {
		out = append(out, s)
	}

	slices.SortFunc(out, func(a, b *store.Service) int { return cmp.Compare(a.ID, b.ID) })

	return out
}

func (r *Repo) row(s *store.Service) store.Service {
	c := *s
	c.Live, c.Channels = r.Lives[s.ID], slices.Clone(s.Channels)

	return c
}

// Services implements myservices.Repo.
func (r *Repo) Services(_ context.Context, teamID uint64) ([]store.Service, error) {
	done, err := r.lock("read")
	if err != nil {
		return nil, err
	}
	defer done()

	var out []store.Service

	for _, s := range r.sorted() {
		if s.TeamID == teamID {
			out = append(out, r.row(s))
		}
	}

	slices.SortStableFunc(out, func(a, b store.Service) int { return cmp.Compare(a.Name, b.Name) })

	return out, nil
}

// EachWatchedService implements myservices.Repo.
func (r *Repo) EachWatchedService(_ context.Context, teamID uint64, f func(store.WatchedService)) error {
	done, err := r.lock("read")
	if err != nil {
		return err
	}

	r.Read++

	var out []store.WatchedService

	n := map[uint64]int{}

	for _, s := range r.sorted() {
		if teamID != 0 && s.TeamID != teamID {
			continue
		}

		n[s.TeamID]++
		out = append(out, store.WatchedService{
			Service: r.row(s), Plan: cmp.Or(r.Plans[s.TeamID], "free"), Position: r.Others[s.TeamID] + n[s.TeamID], ServicePosition: n[s.TeamID],
		})
	}

	done()

	for _, w := range out {
		f(w)
	}

	return nil
}

// TeamSums implements myservices.Repo.
func (r *Repo) TeamSums(context.Context) (map[uint64]uint64, error) {
	done, err := r.lock("read")
	if err != nil {
		return nil, err
	}
	defer done()

	of := map[uint64]hash.Hash64{}

	for _, s := range r.sorted() {
		if of[s.TeamID] == nil {
			of[s.TeamID] = fnv.New64a()
			fmt.Fprintln(of[s.TeamID], r.Plans[s.TeamID], r.Others[s.TeamID])
		}

		fmt.Fprintln(of[s.TeamID], s.ID, s.Address, s.EveryS, s.ExpectStatus, s.ExpectText, s.FailAfter, s.Name, s.PausedAt)
	}

	out := map[uint64]uint64{}
	for id, h := range of {
		out[id] = h.Sum64()
	}

	return out, nil
}

// CreateService implements myservices.Repo.
func (r *Repo) CreateService(_ context.Context, v store.Service, limit int, models bool, now time.Time) (uint64, error) {
	done, err := r.lock("create")
	if err != nil {
		return 0, err
	}
	defer done()

	n := 0
	if models {
		n = r.Others[v.TeamID]
	}

	for _, s := range r.Rows {
		if s.TeamID == v.TeamID {
			n++
		}
	}

	if limit >= 0 && n >= limit {
		return 0, nil
	}

	r.last++
	v.ID, v.CreatedAt = r.last, now
	r.Rows[v.ID] = &v

	return v.ID, nil
}

func (r *Repo) own(teamID, id uint64) *store.Service {
	if s := r.Rows[id]; s != nil && s.TeamID == teamID {
		return s
	}

	return nil
}

// UpdateService implements myservices.Repo.
func (r *Repo) UpdateService(_ context.Context, v store.Service) (bool, error) {
	done, err := r.lock("update")
	if err != nil {
		return false, err
	}
	defer done()

	s := r.own(v.TeamID, v.ID)
	if s == nil {
		return false, nil
	}

	v.CreatedAt, v.PausedAt, v.PausedWhy = s.CreatedAt, s.PausedAt, s.PausedWhy
	*s = v

	return true, nil
}

// SetServiceChannels implements myservices.Repo.
func (r *Repo) SetServiceChannels(_ context.Context, teamID uint64, ids, picks []uint64) error {
	done, err := r.lock("channels")
	if err != nil {
		return err
	}
	defer done()

	for _, id := range ids {
		if s := r.own(teamID, id); s != nil {
			s.Channels = slices.Clone(picks)
		}
	}

	return nil
}

// PauseServices implements myservices.Repo.
func (r *Repo) PauseServices(_ context.Context, teamID uint64, ids []uint64, why string, now time.Time) error {
	done, err := r.lock("pause")
	if err != nil {
		return err
	}
	defer done()

	for _, id := range ids {
		if s := r.own(teamID, id); s != nil && s.PausedAt.IsZero() {
			s.PausedAt, s.PausedWhy = now, why
		}
	}

	r.cut(teamID, ids, now)

	return nil
}

func (r *Repo) cut(teamID uint64, ids []uint64, at time.Time) {
	for i := range r.Outages {
		o := &r.Outages[i]
		if o.EndedAt.IsZero() && slices.Contains(ids, o.ServiceID) && r.own(teamID, o.ServiceID) != nil {
			o.EndedAt, o.Cut = at, true
		}
	}
}

// ResumeServices implements myservices.Repo.
func (r *Repo) ResumeServices(_ context.Context, teamID uint64, ids []uint64) error {
	done, err := r.lock("resume")
	if err != nil {
		return err
	}
	defer done()

	for _, id := range ids {
		if s := r.own(teamID, id); s != nil {
			s.PausedAt, s.PausedWhy = time.Time{}, ""
		}
	}

	return nil
}

// DeleteServices implements myservices.Repo.
func (r *Repo) DeleteServices(_ context.Context, teamID uint64, ids []uint64) (int, error) {
	done, err := r.lock("delete")
	if err != nil {
		return 0, err
	}
	defer done()

	n := 0

	for _, id := range ids {
		if r.own(teamID, id) == nil {
			continue
		}

		n++

		delete(r.Rows, id)
		delete(r.Lives, id)
		delete(r.Days, id)
		r.Outages = slices.DeleteFunc(r.Outages, func(o store.ServiceOutage) bool { return o.ServiceID == id })
	}

	return n, nil
}

// SaveServiceLive implements myservices.Repo.
func (r *Repo) SaveServiceLive(_ context.Context, live map[uint64]store.ServiceLive) error {
	done, err := r.lock("live")
	if err != nil {
		return err
	}
	defer done()

	r.Wrote += len(live)

	for id, l := range live {
		if r.Rows[id] != nil {
			r.Lives[id] = l
		}
	}

	return nil
}

// SaveServiceDays implements myservices.Repo.
func (r *Repo) SaveServiceDays(_ context.Context, days []store.ServiceDay) error {
	done, err := r.lock("days")
	if err != nil {
		return err
	}
	defer done()

	r.Wrote += len(days)

	for _, d := range days {
		if r.Rows[d.ServiceID] == nil {
			continue
		}

		if r.Days[d.ServiceID] == nil {
			r.Days[d.ServiceID] = map[string]store.ServiceDay{}
		}

		r.Days[d.ServiceID][d.Day.UTC().Format(time.DateOnly)] = d
	}

	return nil
}

// OpenServiceOutage implements myservices.Repo.
func (r *Repo) OpenServiceOutage(_ context.Context, o store.ServiceOutage) error {
	done, err := r.lock("open")
	if err != nil {
		return err
	}
	defer done()

	for _, x := range r.Outages {
		if x.ServiceID == o.ServiceID && x.StartedAt.Equal(o.StartedAt) {
			return nil
		}
	}

	o.ID = uint64(len(r.Outages) + 1)
	r.Outages = append(r.Outages, o)

	return nil
}

// CloseServiceOutage implements myservices.Repo.
func (r *Repo) CloseServiceOutage(_ context.Context, id uint64, at time.Time, cut bool) error {
	done, err := r.lock("close")
	if err != nil {
		return err
	}
	defer done()

	for i := range r.Outages {
		if o := &r.Outages[i]; o.ServiceID == id && o.EndedAt.IsZero() {
			o.EndedAt, o.Cut = at, cut
		}
	}

	return nil
}

// OpenServiceOutages implements myservices.Repo.
func (r *Repo) OpenServiceOutages(context.Context) ([]uint64, error) {
	done, err := r.lock("read")
	if err != nil {
		return nil, err
	}
	defer done()

	var ids []uint64

	for _, o := range r.Outages {
		if o.EndedAt.IsZero() {
			ids = append(ids, o.ServiceID)
		}
	}

	return ids, nil
}

// CutServiceOutages implements myservices.Repo.
func (r *Repo) CutServiceOutages(_ context.Context, teamID uint64, ids []uint64, at time.Time) error {
	done, err := r.lock("cut")
	if err != nil {
		return err
	}
	defer done()

	r.cut(teamID, ids, at)

	return nil
}

func (r *Repo) days(keep func(store.ServiceDay) bool) []store.ServiceDay {
	var out []store.ServiceDay

	for _, m := range r.Days {
		for _, d := range m {
			if keep(d) {
				out = append(out, d)
			}
		}
	}

	slices.SortFunc(out, func(a, b store.ServiceDay) int {
		return cmp.Or(cmp.Compare(a.ServiceID, b.ServiceID), a.Day.Compare(b.Day))
	})

	return out
}

// ServiceDays implements myservices.Repo.
func (r *Repo) ServiceDays(_ context.Context, teamID, id uint64, since time.Time) ([]store.ServiceDay, error) {
	done, err := r.lock("read")
	if err != nil {
		return nil, err
	}
	defer done()

	return r.days(func(d store.ServiceDay) bool {
		return d.ServiceID == id && r.own(teamID, id) != nil && !d.Day.Before(since)
	}), nil
}

// ServiceDaysOn implements myservices.Repo.
func (r *Repo) ServiceDaysOn(_ context.Context, day time.Time) ([]store.ServiceDay, error) {
	done, err := r.lock("read")
	if err != nil {
		return nil, err
	}
	defer done()

	want := day.UTC().Format(time.DateOnly)

	return r.days(func(d store.ServiceDay) bool { return d.Day.UTC().Format(time.DateOnly) == want }), nil
}

// ServiceOutages implements myservices.Repo.
func (r *Repo) ServiceOutages(_ context.Context, teamID, id uint64, since time.Time, limit int) ([]store.ServiceOutage, error) {
	done, err := r.lock("read")
	if err != nil {
		return nil, err
	}
	defer done()

	var out []store.ServiceOutage

	for _, o := range slices.Backward(r.Outages) {
		if o.ServiceID == id && r.own(teamID, id) != nil && len(out) < limit && (o.EndedAt.IsZero() || !o.EndedAt.Before(since)) {
			out = append(out, o)
		}
	}

	return out, nil
}

// PruneServices implements myservices.Repo.
func (r *Repo) PruneServices(_ context.Context, before time.Time) error {
	done, err := r.lock("prune")
	if err != nil {
		return err
	}
	defer done()

	for _, m := range r.Days {
		for k, d := range m {
			if d.Day.Before(before) {
				delete(m, k)
			}
		}
	}

	r.Outages = slices.DeleteFunc(r.Outages, func(o store.ServiceOutage) bool { return !o.EndedAt.IsZero() && o.EndedAt.Before(before) })

	return nil
}

// SiteOptOuts implements myservices.Repo.
func (r *Repo) SiteOptOuts(context.Context) ([]string, error) {
	done, err := r.lock("read")
	if err != nil {
		return nil, err
	}
	defer done()

	return slices.Clone(r.Outs), nil
}

// TeamDomains implements myservices.Repo.
func (r *Repo) TeamDomains(context.Context) ([]store.TeamDomain, error) {
	done, err := r.lock("read")
	if err != nil {
		return nil, err
	}
	defer done()

	return slices.Clone(r.Domains), nil
}

// SaveTeamDomain implements myservices.Repo.
func (r *Repo) SaveTeamDomain(_ context.Context, d store.TeamDomain) error {
	done, err := r.lock("domain")
	if err != nil {
		return err
	}
	defer done()

	r.Domains = slices.DeleteFunc(r.Domains, func(x store.TeamDomain) bool { return x.TeamID == d.TeamID && x.Domain == d.Domain })
	r.Domains = append(r.Domains, d)

	return nil
}

// DropTeamDomain implements myservices.Repo.
func (r *Repo) DropTeamDomain(_ context.Context, teamID uint64, domain string) error {
	done, err := r.lock("domain")
	if err != nil {
		return err
	}
	defer done()

	r.Domains = slices.DeleteFunc(r.Domains, func(x store.TeamDomain) bool { return x.TeamID == teamID && x.Domain == domain })

	return nil
}
