package vendor

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// Book holds the records in memory for the pages. Reading it takes no lock,
// so that no page waits on a reading of a vendor's page. The records it gives
// are shared: nothing may change one.
type Book struct {
	mu   sync.Mutex
	shut atomic.Pointer[shelf]
}

type shelf struct {
	byKey  map[string]*Incident
	byPage map[string][]*Incident // newest first
}

func (b *Book) now() *shelf {
	if b != nil {
		if s := b.shut.Load(); s != nil {
			return s
		}
	}

	return &shelf{}
}

// Get is the record of that key, or nil.
func (b *Book) Get(key string) *Incident { return b.now().byKey[key] }

// On is the records of a page (Source.Page), newest first.
func (b *Book) On(page string) []*Incident { return b.now().byPage[page] }

// saveEvery is how old the stored time of the last reading may get while a
// record does not change.
const saveEvery = 24 * time.Hour

// Horizon is how long a record is held after the vendor closed the incident:
// past the 90 days of incidents the pages list, since a vendor may close one
// before ours ends. An older one in a vendor's list is not read again.
const Horizon = 120 * 24 * time.Hour

// past reports whether the vendor closed the incident longer ago than records
// are held.
func (i *Incident) past(now time.Time) bool { return !i.Open() && now.Sub(i.ResolvedAt) > Horizon }

// Load puts stored records in the book at boot.
func (b *Book) Load(list []Incident) {
	list = slices.Clone(list)
	for n := range list {
		list[n].loaded = true
	}

	b.Put(list)
}

// Put merges readings into the book and returns the records to store: those
// that changed, and those whose stored reading is a day old. The time of the
// newest reading is always held. Records past the Horizon at the time of the
// newest reading given are let go; one that comes from an import is stored
// all the same.
func (b *Book) Put(list []Incident) []Incident {
	if len(list) == 0 {
		return nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	var now time.Time

	for _, i := range list {
		if i.ReadAt.After(now) {
			now = i.ReadAt
		}
	}

	old := b.now()
	next := make(map[string]*Incident, len(old.byKey)+len(list))
	touched := map[string]bool{} // the pages whose records are others now

	for k, v := range old.byKey {
		if v.past(now) {
			touched[v.Page] = true

			continue
		}

		next[k] = v
	}

	var changed []Incident

	for _, i := range list {
		if i.past(now) {
			if i.Origin == OriginImport {
				changed = append(changed, i)
			}

			continue
		}

		merged := i

		if was := next[i.Key()]; was != nil {
			merged = Merge(*was, i)

			if Same(*was, merged) {
				merged = *was
			}

			merged.ReadAt, merged.loaded = i.ReadAt, i.loaded
			if was.ReadAt.After(i.ReadAt) {
				merged.ReadAt, merged.loaded = was.ReadAt, was.loaded
			}

			merged.storedAt = was.storedAt
			if Same(*was, merged) && merged.ReadAt.Sub(was.storedAt) < saveEvery {
				next[i.Key()], touched[i.Page] = &merged, true

				continue
			}
		}

		merged.storedAt = merged.ReadAt
		next[i.Key()], touched[i.Page] = &merged, true
		changed = append(changed, merged)
	}

	if len(touched) == 0 {
		return changed
	}

	s := &shelf{byKey: next, byPage: make(map[string][]*Incident, len(old.byPage)+1)}

	for page, l := range old.byPage {
		if !touched[page] {
			s.byPage[page] = l
		}
	}

	for _, i := range next {
		if touched[i.Page] {
			s.byPage[i.Page] = append(s.byPage[i.Page], i)
		}
	}

	for page := range touched {
		slices.SortFunc(s.byPage[page], func(x, y *Incident) int {
			if c := y.from().Compare(x.from()); c != 0 {
				return c
			}

			return strings.Compare(x.VendorID, y.VendorID)
		})
	}

	b.shut.Store(s)

	return changed
}

// from is the earliest time known of a record.
func (i *Incident) from() time.Time {
	return earliest(earliest(i.PostedAt, i.ImpactStart), i.ResolvedAt)
}

// Query is what we know of an incident of ours whose record is looked for.
type Query struct {
	ID      string    // the vendor's id of it (probe.Notice.ID), "" when not known
	Title   string    // the vendor's title as we stored it, "" when not known
	Started time.Time // the vendor's start as we read it, zero when not known
	From    time.Time // when we first saw it
	Now     time.Time
}

const (
	sameStart  = 2 * time.Minute  // how far apart two readings of one start may be
	readAfter  = 45 * time.Minute // how long after its close we may still have seen it open
	readBefore = 15 * time.Minute
)

// Find is the record an incident of ours is about, or nil when none is or
// more than one could be. An id the vendor gave decides alone: its title and
// times are compared only for an incident with none, one that we measured or
// that was stored before the id was kept.
func Find(list []*Incident, q Query) *Incident {
	if q.ID != "" {
		for _, i := range list {
			if !i.Maintenance && i.Is(q.ID) {
				return i
			}
		}

		if !probe.MadeKey(q.ID) {
			return nil
		}
	}

	var (
		best        *Incident
		score, tied int
	)

	for _, i := range list {
		if i.Maintenance {
			continue
		}

		n := i.fits(q)

		switch {
		case n == 0 || n < score:
		case n > score:
			best, score, tied = i, n, 0
		default:
			// The one that began nearest to when we saw it.
			a, b := q.From.Sub(i.from()).Abs(), q.From.Sub(best.from()).Abs()

			switch {
			case score == 1, a == b:
				tied++
			case a < b:
				best = i
			}
		}
	}

	if tied > 0 {
		return nil
	}

	return best
}

// fits says how well a record fits: 3 for the same title and start, 2 for the
// same title and time, 1 for the same start under another title (a vendor
// renames an incident), 0 for not.
func (i *Incident) fits(q Query) int {
	end := i.ResolvedAt
	if i.Open() {
		end = q.Now
	}

	seen := !i.from().IsZero() && !q.From.Before(i.from().Add(-readBefore)) && !q.From.After(end.Add(readAfter))
	named := q.Title != "" && sameTitle(q.Title, i)

	began := false

	if !q.Started.IsZero() {
		for _, t := range []time.Time{i.PostedAt, i.ImpactStart} {
			began = began || (!t.IsZero() && t.Sub(q.Started).Abs() <= sameStart)
		}
	}

	switch {
	case named && began:
		return 3
	case named && seen:
		return 2
	case began && seen:
		return 1
	}

	return 0
}

// sameTitle compares the title we stored, which may be cut, may open with the
// parts of a platform and may end with products and places, to the record's.
func sameTitle(ours string, i *Incident) bool {
	norm := func(s string) string {
		return strings.ToLower(strings.TrimRight(strings.Join(strings.Fields(s), " "), ". "))
	}

	a, b := norm(ours), norm(i.Title)
	if a == b || strings.HasSuffix(a, ": "+b) {
		return true
	}

	if cut, was := strings.CutSuffix(a, "…"); was && len(cut) >= 40 && strings.HasPrefix(b, cut) {
		return true
	}

	// "<headline> (<products> in <places>)", the headline cut to fit.
	if n := strings.LastIndex(a, " ("); i.ImpactFrom == FromPage && n > 0 {
		head := strings.TrimRight(a[:n], "…. ")

		return len(head) >= 30 && strings.HasPrefix(b, head)
	}

	return false
}

// Store is where records are kept.
type Store interface {
	SaveVendorIncidents(ctx context.Context, list []Incident) error
}

// Keeper takes records in, from a reading of a page or from an import of its
// history: Keep is the one way in for both.
type Keeper struct {
	Book  *Book
	Store Store // nil keeps them in memory only
	Logf  func(format string, args ...any)

	mu     sync.Mutex
	unsent []Incident // records a failed write left behind
}

// Keep merges records into the book and stores what changed. Records may be
// given again: one that is already held is updated and never doubled. A write
// that fails is tried again with the next one; a record that cannot be stored
// while others can is left out, so that it keeps none of them back.
func (k *Keeper) Keep(ctx context.Context, list []Incident) error {
	changed := k.Book.Put(list)

	if k.Store == nil {
		return nil
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	changed = append(k.unsent, changed...)
	if len(changed) == 0 {
		return nil
	}

	err := k.Store.SaveVendorIncidents(ctx, changed)
	if err == nil {
		k.unsent = nil

		return nil
	}

	// One by one, and those that fail once more: the database may just have
	// come back. Where none can be stored it is the one at fault, and all are
	// kept for the next time.
	left, saved, why := changed, false, map[string]error{}

	for range 2 {
		var failed []Incident

		for n := range left {
			one := ctx.Err()
			if one == nil {
				one = k.Store.SaveVendorIncidents(ctx, left[n:n+1])
			}

			if one == nil {
				saved = true

				continue
			}

			failed, why[left[n].Key()] = append(failed, left[n]), one
		}

		if left = failed; !saved || ctx.Err() != nil {
			k.unsent = left

			return err
		}
	}

	k.unsent = nil

	for n := range left {
		if k.Logf != nil {
			k.Logf("the incident record %s cannot be stored: %v", left[n].Key(), why[left[n].Key()])
		}
	}

	return nil
}
