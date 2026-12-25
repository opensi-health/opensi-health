package engine

import (
	"slices"
	"sort"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/vendor"
)

// BusyOfficial reports whether a service has an incident read from its page
// that is open or ended within since: its vendor may still be posting.
func (e *Engine) BusyOfficial(service uint32, since time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	if seen, ok := e.official[service]; ok && OfficialStatus(seen.state.State).Bad() {
		return true
	}

	for _, inc := range e.incidents {
		if inc.ServiceID == service && !inc.Detail.LongRunning && (inc.Open() || inc.ResolvedAt.After(since)) {
			return true
		}
	}

	return false
}

// held is one vendor's record on the incidents of one service.
type held struct {
	service uint32
	key     string
}

// naming is how many incidents of a service, of ours and of more, carry an id
// that each record goes by. A record's times are applied only where that is
// one.
func (e *Engine) naming(book *vendor.Book, more []incident.Incident, now time.Time) map[held]int {
	c := e.o.Config.Get().Catalog
	named, seen := map[held]int{}, map[uint64]bool{}

	count := func(inc *incident.Incident) {
		if seen[inc.ID] {
			return
		}

		seen[inc.ID] = true

		if says, ok := vendorSays(book, c.ServiceByID(inc.ServiceID), inc, now); ok && says.Key != "" {
			named[held{inc.ServiceID, says.Key}]++
		}
	}

	for _, inc := range e.incidents {
		count(inc)
	}

	for i := range more {
		count(&more[i])
	}

	return named
}

// ApplyVendor puts on each incident what the vendor's own record of it says,
// and returns how many changed. It changes no status and starts, ends and
// alerts nothing. Each that changed is given to save before the next reading
// can move it on, so that what is saved is never older than what was.
func (e *Engine) ApplyVendor(book *vendor.Book, now time.Time, save func(incident.Incident)) int {
	// Not while a step is applying a reading: its events would carry the
	// incident as it was.
	e.stepping.Lock()
	defer e.stepping.Unlock()

	c := e.o.Config.Get().Catalog

	e.mu.Lock()
	defer e.mu.Unlock()

	// The records that a service's incidents have, each on one of them.
	taken := map[held]uint64{}

	for _, inc := range e.incidents {
		if v := inc.Detail.Vendor; v != nil {
			taken[held{inc.ServiceID, v.Key}] = inc.ID
		}
	}

	named := e.naming(book, nil, now)

	n := 0

	// The oldest first: of two incidents of a service that one record fits,
	// with no id to tell them by, it is the first one's.
	order := make([]int, len(e.incidents))
	for i := range order {
		order[i] = i
	}

	slices.SortStableFunc(order, func(a, b int) int { return e.incidents[a].StartedAt.Compare(e.incidents[b].StartedAt) })

	for _, i := range order {
		old := e.incidents[i]

		says, ok := vendorSays(book, c.ServiceByID(old.ServiceID), old, now)
		if !ok {
			// One its page no longer lists, as on loading: no window stands
			// that no record gives.
			d, one := &old.Detail, []incident.Incident{*old}
			kept := d.DurationSource == incident.DurationImpact || !d.ImpactStart.IsZero() || d.Vendor != nil && !d.Vendor.ImpactStart.IsZero()

			if kept && e.records == book && len(e.rewindow(one)) == 1 {
				e.incidents[i] = &one[0]
				n++

				if save != nil {
					save(one[0])
				}
			}

			continue
		}

		at := held{old.ServiceID, says.Key}
		if id, was := taken[at]; says.Key != "" && old.Detail.VendorID == "" && was && id != old.ID {
			continue
		}

		if named[at] > 1 {
			says = incident.Vendor{Key: says.Key, URL: says.URL}
		}

		// The same step as on loading: a text the vendor has corrected
		// corrects the window kept from our reading of it.
		inc := *old
		changed := inc.SetVendor(says, now)

		if !inc.Open() && inc.FromOfficial() {
			var from, to time.Time
			if v := inc.Detail.Vendor; v != nil {
				from, to = v.ImpactStart, v.ImpactEnd
			}

			changed = inc.Rewindow(from, to) || changed
		}

		if !changed {
			continue
		}

		// The manager holds the live copy of an open one.
		if live, open := e.o.Incidents.SetVendor(old.ID, says, now); open {
			inc = live
		}

		if says.Key != "" {
			taken[at] = old.ID
		}

		e.incidents[i] = &inc
		n++

		if save != nil {
			save(inc)
		}
	}

	if n > 0 {
		sort.SliceStable(e.incidents, func(i, j int) bool { return e.incidents[i].CountStart().After(e.incidents[j].CountStart()) })

		e.slowAt = time.Time{}
	}

	return n
}

// KeepRecords gives the engine the book of the vendors' records, which stored
// incidents are read against (Rewindow). It is set once, before any is read.
func (e *Engine) KeepRecords(book *vendor.Book) { e.records = book }

// Rewindow gives stored incidents the times people were affected that the
// records held for them give today, and none where no record is held or two
// incidents of a service carry its id. Those of a page not read yet stay as they
// are. It returns where those are that changed.
func (e *Engine) Rewindow(list []incident.Incident) []int {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.rewindow(list)
}

// unlisted reports whether no list of the service's page has been read yet, as
// on the first start that keeps records: what is stored stands until one is.
func (e *Engine) unlisted(s *catalog.Service) bool {
	src, ok := vendor.SourceOf(s)

	return ok && len(e.records.On(src.Page)) == 0
}

func (e *Engine) rewindow(list []incident.Incident) (changed []int) {
	if e.records == nil {
		return nil
	}

	c := e.o.Config.Get().Catalog

	var latest time.Time

	for i := range list {
		if list[i].ResolvedAt.After(latest) {
			latest = list[i].ResolvedAt
		}
	}

	named := e.naming(e.records, list, latest)

	for i := range list {
		inc := &list[i]
		if !inc.FromOfficial() || inc.Open() {
			continue
		}

		s := c.ServiceByID(inc.ServiceID)
		if s != nil && e.unlisted(s) {
			continue
		}

		says, _ := vendorSays(e.records, s, inc, inc.ResolvedAt)
		if named[held{inc.ServiceID, says.Key}] > 1 {
			says = incident.Vendor{}
		}

		if inc.Rewindow(says.ImpactStart, says.ImpactEnd) {
			changed = append(changed, i)
		}
	}

	return changed
}

// vendorSays is what the record of an incident says of it, with no key where
// the record it has is another incident's. ok is false for an incident with
// no record, or with none we can be sure of.
func vendorSays(book *vendor.Book, s *catalog.Service, inc *incident.Incident, now time.Time) (incident.Vendor, bool) {
	if s == nil || inc.Detail.Sample {
		return incident.Vendor{}, false
	}

	src, ok := vendor.SourceOf(s)
	if !ok {
		return incident.Vendor{}, false
	}

	var has *vendor.Incident
	if v := inc.Detail.Vendor; v != nil {
		has = book.Get(v.Key)
	}

	rec := has

	switch id := inc.Detail.VendorID; {
	case has == nil:
		rec = vendorRecord(book.On(src.Page), s, inc, now)
	case id != "" && !probe.MadeKey(id) && !has.Is(id):
		// It was found by title and time before the page gave the id.
		if rec = vendorRecord(book.On(src.Page), s, inc, now); rec == nil {
			return incident.Vendor{}, true
		}
	}

	if rec == nil {
		return incident.Vendor{}, false
	}

	return incident.Vendor{
		Key: rec.Key(), URL: rec.URL, Posted: rec.PostedAt, First: rec.FirstPost(), Resolved: rec.ResolvedAt,
		ImpactStart: rec.ImpactStart, ImpactEnd: rec.ImpactEnd, Reopened: rec.Reopened(),
	}, true
}

// vendorRecord finds the record of an incident on its page: by the id the page
// gives it, or for one with none by its title and times.
func vendorRecord(page []*vendor.Incident, s *catalog.Service, inc *incident.Incident, now time.Time) *vendor.Incident {
	if id := inc.Detail.VendorID; id != "" && !probe.MadeKey(id) {
		return vendor.Find(page, vendor.Query{ID: id, Now: now})
	}

	q := vendor.Query{ID: inc.Detail.VendorID, Title: inc.Detail.OfficialTitle, Started: inc.Detail.VendorStarted, From: inc.StartedAt, Now: now}
	if q.Started.IsZero() {
		q.Started = inc.OfficialStartedAt
	}

	// One we measured is tied to the page by when the page acknowledged it.
	if !inc.FromOfficial() {
		if inc.OfficialStartedAt.IsZero() {
			return nil
		}

		q.From = inc.OfficialStartedAt
	}

	var list []*vendor.Incident

	for _, r := range page {
		if inc.Detail.Other != "" || vendor.Touches(r, s) != vendor.Apart {
			list = append(list, r)
		}
	}

	return vendor.Find(list, q)
}
