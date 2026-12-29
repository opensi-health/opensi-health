package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
)

// maxPending bounds what the writer holds while MySQL is unreachable. Beyond
// it the oldest results are dropped: the live site keeps working from memory
// and only raw history for the outage is lost.
const maxPending = 200_000

// lateSpan is how long the results of a flushed minute are kept. A probe is
// stamped with the time it started, so one that starts late in a minute, or
// times out, arrives after that minute was written; a result from another
// region arrives later still. Its minute is then rolled up again from all of
// its results, not from the late one alone.
const lateSpan = 10 * time.Minute

// UnreadSource gives the writer the changes to that record.
type UnreadSource interface {
	DrainUnread() (time.Time, []engine.UnreadChange)
	RestoreUnread([]engine.UnreadChange)
}

// Writer collects what the live path produces and writes it once a minute in
// a few multi-row statements. Nothing on the request path waits for it.
type Writer struct {
	Store   *Store
	History *engine.History
	Crowd   *engine.Crowd
	Guard   *sched.Guard
	// Interest, when set, is the page counter the home board is ranked by.
	Interest *engine.Interest
	// Unread, when set, is where the record of the time without a reading is
	// kept.
	Unread  UnreadSource
	Catalog func() *catalog.Catalog
	// Skip, when set, names results to leave out of the rollups: connection
	// failures from a moment when our own uplink was down. The raw probe
	// row is still written as it happened.
	Skip func(probe.Result) bool

	flushing sync.Mutex // one flush at a time
	saving   sync.Mutex // one writer of incidents at a time

	mu        sync.Mutex
	results   []probe.Result
	flushed   []probe.Result // counted results of the last lateSpan, by time of flush
	incidents map[uint64]incident.Incident
	official  map[uint32]probe.OfficialState // last vendor state written, by service
	dropped   int
	lastFlush time.Time
	lastErr   error
}

// Add buffers one probe result.
func (w *Writer) Add(r probe.Result) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(w.results) >= maxPending {
		w.results = w.results[len(w.results)/10:]
		w.dropped += maxPending / 10
	}

	w.results = append(w.results, r)
}

// AddIncident buffers the latest state of an incident.
func (w *Writer) AddIncident(ev incident.Event) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.incidents == nil {
		w.incidents = map[uint64]incident.Incident{}
	}

	w.incidents[ev.Incident.ID] = ev.Incident
}

// flushIncidents writes the buffered incidents. One that fails stays buffered.
func (w *Writer) flushIncidents(ctx context.Context) []error {
	w.saving.Lock()
	defer w.saving.Unlock()

	w.mu.Lock()
	incs := w.incidents
	w.incidents = nil
	w.mu.Unlock()

	var errs []error

	for id := range incs {
		inc := incs[id]
		if err := w.Store.SaveIncident(ctx, &inc); err != nil {
			errs = append(errs, err)

			w.mu.Lock()
			if w.incidents == nil {
				w.incidents = map[uint64]incident.Incident{}
			}

			if _, newer := w.incidents[id]; !newer {
				w.incidents[id] = inc
			}
			w.mu.Unlock()
		}
	}

	return errs
}

// SaveIncidentNow writes an incident that waits for the next flush, without
// waiting for it. It stays buffered. One that a flush has taken is written by
// the time this returns, or is buffered again.
func (w *Writer) SaveIncidentNow(ctx context.Context, id uint64) error {
	w.saving.Lock()
	defer w.saving.Unlock()

	w.mu.Lock()
	inc, ok := w.incidents[id]
	w.mu.Unlock()

	if !ok || w.Store == nil {
		return nil
	}

	return w.Store.SaveIncident(ctx, &inc)
}

// Status reports the last flush, for /admin.
func (w *Writer) Status() (last time.Time, pending, dropped int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.lastFlush, len(w.results), w.dropped, w.lastErr
}

// Flush writes everything for the minutes that have fully passed. Results of
// the current minute stay buffered so that each minute's rollup is computed
// once, from all of its results.
//
// The cron starts a flush every minute whether or not the last one has
// returned. A flush that finds another still running does nothing: what it
// would have written waits for the next one.
func (w *Writer) Flush(ctx context.Context, now time.Time) error {
	if !w.flushing.TryLock() {
		return nil
	}
	defer w.flushing.Unlock()

	edge := now.UTC().Truncate(time.Minute)

	w.mu.Lock()

	var done, keep []probe.Result

	for _, r := range w.results {
		if r.At.Before(edge) {
			done = append(done, r)
		} else {
			keep = append(keep, r)
		}
	}

	w.results = keep

	w.mu.Unlock()

	counted := done
	if w.Skip != nil {
		counted = make([]probe.Result, 0, len(done))

		for _, r := range done {
			if !w.Skip(r) {
				counted = append(counted, r)
			}
		}
	}

	counted = w.fresh(counted)

	rollups := MinuteRollups(w.withFlushed(counted))
	stored := true

	// Memory first: the pages should not lag behind a slow database.
	if w.History != nil {
		for _, r := range rollups {
			w.History.AddMinute(r.Monitor, r.Bucket)
		}
	}

	var errs []error

	if w.Store != nil {
		if err := w.Store.InsertProbes(ctx, done); err != nil {
			errs = append(errs, err)
			stored = false

			// Put the raw results back so the next flush retries them.
			w.mu.Lock()
			w.results = append(done, w.results...)
			w.mu.Unlock()
		}

		if err := w.Store.UpsertRollups(ctx, rollups); err != nil {
			errs = append(errs, err)
		}

		errs = append(errs, w.flushIncidents(ctx)...)

		errs = append(errs, w.officialEvents(ctx, done)...)

		if w.Crowd != nil {
			if rows := w.Crowd.Drain(now); len(rows) > 0 {
				if err := w.Store.SaveCrowd(ctx, rows); err != nil {
					errs = append(errs, err)
				}
			}
		}

		// Page counts are additions to the day's row, so rows that were not
		// written go back and are added by the next flush.
		if w.Interest != nil {
			if rows := w.Interest.Drain(now); len(rows) > 0 {
				if err := w.Store.SaveInterest(ctx, rows); err != nil {
					errs = append(errs, err)

					w.Interest.Restore(rows)
				}
			}
		}

		if w.Unread != nil {
			if since, changes := w.Unread.DrainUnread(); !since.IsZero() {
				if err := w.Store.SaveUnread(ctx, since, changes); err != nil {
					errs = append(errs, err)

					w.Unread.RestoreUnread(changes)
				}
			}
		}

		if w.Guard != nil {
			if rows := w.Guard.Drain(); len(rows) > 0 {
				if err := w.Store.SaveSpend(ctx, rows); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}

	err := errors.Join(errs...)

	w.mu.Lock()

	// Results that went back for a retry are counted again by that retry.
	if stored {
		w.flushed = append(w.flushed, counted...)
	}

	keep = w.flushed[:0]

	for _, r := range w.flushed {
		if !r.At.Before(edge.Add(-lateSpan)) {
			keep = append(keep, r)
		}
	}

	w.flushed = keep
	w.lastFlush, w.lastErr = now, err
	w.mu.Unlock()

	return err
}

// rowKey is what makes two results the same row of probes: its primary key.
type rowKey struct {
	monitor uint32
	ms      int64
	region  string
}

func rowOf(r *probe.Result) rowKey {
	return rowKey{r.MonitorID, r.At.UnixMilli(), regionCol(r.Region)}
}

// fresh returns rs without the results that were counted before, in an
// earlier flush or earlier in rs. A probe instance that did not see the answer
// to its batch posts the batch again: the raw row is then written once
// (INSERT IGNORE on the primary key), and the rollup has to agree with it.
func (w *Writer) fresh(rs []probe.Result) []probe.Result {
	w.mu.Lock()
	defer w.mu.Unlock()

	seen := make(map[rowKey]struct{}, len(w.flushed)+len(rs))
	for i := range w.flushed {
		seen[rowOf(&w.flushed[i])] = struct{}{}
	}

	out := make([]probe.Result, 0, len(rs))

	for i := range rs {
		k := rowOf(&rs[i])
		if _, dup := seen[k]; dup {
			continue
		}

		seen[k] = struct{}{}
		out = append(out, rs[i])
	}

	return out
}

// Prime tells a new writer which results the last run of the process already
// wrote: the raw rows boot reads back. Without it the first late result for
// one of their minutes (a batch a probe instance kept while this instance was
// down) is rolled up alone, and its rollup replaces the one the last run
// wrote, in MySQL and in memory.
func (w *Writer) Prime(rs []probe.Result, now time.Time) {
	from := now.UTC().Truncate(time.Minute).Add(-lateSpan)

	w.mu.Lock()
	defer w.mu.Unlock()

	for i := range rs {
		if !rs[i].At.Before(from) {
			w.flushed = append(w.flushed, rs[i])
		}
	}
}

// withFlushed returns rs together with the results flushed earlier for the
// same monitors and minutes.
func (w *Writer) withFlushed(rs []probe.Result) []probe.Result {
	type key struct {
		m uint32
		t int64
	}

	of := func(r *probe.Result) key { return key{r.MonitorID, r.At.UTC().Truncate(time.Minute).Unix()} }

	w.mu.Lock()
	defer w.mu.Unlock()

	if len(w.flushed) == 0 {
		return rs
	}

	touched := make(map[key]bool, len(rs))
	for i := range rs {
		touched[of(&rs[i])] = true
	}

	out := rs

	for i := range w.flushed {
		if touched[of(&w.flushed[i])] {
			out = append(out[:len(out):len(out)], w.flushed[i])
		}
	}

	return out
}

// officialEvents writes a row when a vendor page starts or stops reporting an
// incident.
func (w *Writer) officialEvents(ctx context.Context, rs []probe.Result) []error {
	if w.Catalog == nil {
		return nil
	}

	c := w.Catalog()

	var errs []error

	for i := range rs {
		r := &rs[i]
		if r.Official == nil {
			continue
		}

		m := c.Monitor(r.MonitorID)
		if m == nil {
			continue
		}

		w.mu.Lock()
		if w.official == nil {
			w.official = map[uint32]probe.OfficialState{}
		}

		prev, seen := w.official[m.ServiceID]
		w.official[m.ServiceID] = *r.Official
		w.mu.Unlock()

		bad := engine.OfficialStatus(r.Official.State).Bad()
		wasBad := seen && engine.OfficialStatus(prev.State).Bad()

		// A write that failed is forgotten again, so that the next reading
		// of the page repeats it.
		forget := func() {
			w.mu.Lock()
			defer w.mu.Unlock()

			if seen {
				w.official[m.ServiceID] = prev
			} else {
				delete(w.official, m.ServiceID)
			}
		}

		// The next incident may have the title and state of the one before.
		since := r.Official.IncidentStarted
		another := !since.IsZero() && !since.Equal(prev.IncidentStarted) &&
			!(since.After(prev.IncidentStarted) && redated(&prev, r.Official))

		switch {
		case bad && (!wasBad || another || prev.State != r.Official.State || prev.IncidentTitle != r.Official.IncidentTitle):
			started := r.Official.IncidentStarted
			if started.IsZero() {
				started = r.At
			}

			// Empty where the page named no incident: our description of
			// its state, stored here, would come back as its title.
			if err := w.Store.SaveOfficialEvent(ctx, m.Service, r.Official.State, r.Official.IncidentTitle, started, time.Time{}); err != nil {
				errs = append(errs, err)

				forget()
			} else if err := w.Store.ResolveOtherOfficialEvents(ctx, m.Service, started, r.At); err != nil {
				errs = append(errs, err)

				// The row is written, so the state before it no longer says
				// what is stored. With none, a healthy reading closes what is
				// open and a bad one is written again.
				w.mu.Lock()
				delete(w.official, m.ServiceID)
				w.mu.Unlock()
			}
		case !bad && (wasBad || !seen):
			// The first reading after a restart closes whatever the last run
			// left open: an incident that ended while we were not looking.
			if err := w.Store.ResolveOfficialEvents(ctx, m.Service, r.At); err != nil {
				errs = append(errs, err)

				forget()
			}
		}
	}

	return errs
}

// redated reports whether the page dates its entry of the named incident anew:
// the incident now named with a later start is one it already named before.
func redated(prev, o *probe.OfficialState) bool {
	for _, n := range probe.UnpackNotices(o.Notices) {
		if !n.Redated || !n.Started.Equal(o.IncidentStarted) {
			continue
		}

		// An ID made of the title and the start says nothing of which it is.
		return probe.MadeKey(n.ID) || slices.ContainsFunc(probe.UnpackNotices(prev.Notices),
			func(was probe.Notice) bool { return was.ID == n.ID })
	}

	return false
}
