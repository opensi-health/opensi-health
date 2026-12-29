package notify

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// missedWithin is how shortly before this run a change may have been stored
// and still be told by it, and for how long after its start it tries.
const missedWithin = 15 * time.Minute

// Missed tells of the changes stored shortly before this run started that a
// channel has no delivery for: a process that ends between the two leaves
// nothing for Resume. It is to be called after Resume, every minute, and does
// its work once, when this run has lasted staleClaim. A change of an incident
// that is recovering waits, so it is looked for again for as long as
// missedWithin lasts.
//
// It tells nothing to an alert or a place made after the change, and nothing
// to a channel that has a delivery about the incident from since then, under
// whichever key: one sent by an earlier version is not sent again. incidentOf
// is as in Resume.
func (d *Dispatcher) Missed(ctx context.Context, incidents []incident.Incident,
	incidentOf func(uint64) (incident.Incident, bool)) {
	age := d.o.Now().Sub(d.started)
	if age < staleClaim || age > missedWithin || !d.lookedBack.CompareAndSwap(false, true) {
		return
	}

	d.busy.Add(1)
	defer d.busy.Add(-1)

	var (
		all   []error
		waits bool
	)

	for i := range incidents {
		inc := incidents[i]

		kind, changed, ok := d.lastChange(&inc)

		switch {
		case !ok:
		case inc.Recovering():
			waits = true
		default:
			err := d.tellMissed(ctx, incident.Event{Kind: kind, At: d.o.Now(), Incident: inc}, changed, incidentOf)
			if errors.Is(err, errRecovering) {
				waits = true
			} else {
				all = append(all, err)
			}
		}
	}

	// What could not be read, and what waits, is asked for again in a minute.
	err := errors.Join(all...)
	if err != nil {
		d.o.Logger.Errorf("notify: looking back over changes: %v", err)
	}

	if err != nil || waits {
		d.lookedBack.Store(false)
	}
}

// errRecovering says that an incident began to recover while its change
// waited for its turn.
var errRecovering = errors.New("the incident is recovering")

// lastChange is the change of an incident that Missed may have to tell. One
// with no problem at its last reading has none: it is on its way out.
func (d *Dispatcher) lastChange(inc *incident.Incident) (kind incident.EventKind, at time.Time, ok bool) {
	if inc.Detail.Sample || inc.Detail.Other != "" || inc.Detail.LongRunning || inc.Detail.Untold {
		return "", at, false
	}

	switch again := inc.ReopenedOn(); {
	case !inc.Open():
		// When it was written to be over, which the wait to be sure and the
		// provider's own time of the end come before.
		kind, at = incident.Resolved, inc.ClosedOn()
	case !inc.Current.Bad():
		return "", at, false
	case !again.IsZero():
		kind, at = incident.Updated, again
	case inc.Current.Slug() != inc.Detail.OpenedLevel:
		kind, at = incident.Updated, inc.StartedAt
	default:
		kind, at = incident.Opened, inc.StartedAt
	}

	if kind == incident.Updated {
		// A line of a recovery changes nothing.
		for _, e := range inc.Detail.Timeline {
			if e.Tone != incident.ToneInfo && e.At.After(at) {
				at = e.At
			}
		}
	}

	// What changed since this run started, it tells itself. A change the
	// incident marks as told to nobody stays so.
	ok = at.Before(d.started) && d.started.Sub(at) <= missedWithin && !slices.ContainsFunc(inc.Detail.Unsent, at.Equal)

	return kind, at, ok
}

func (d *Dispatcher) tellMissed(ctx context.Context, ev incident.Event, changed time.Time,
	incidentOf func(uint64) (incident.Incident, bool)) error {
	inc := &ev.Incident

	msg, extra, pick, err := d.incidentNews(ev)
	if err != nil {
		return err
	}

	// In line with what else is told about the service's incidents.
	turn := d.events.take(uint64(inc.ServiceID))
	defer turn.done()

	turn.wait()

	if d.stopped() {
		return nil
	}

	// The sends before this one can take minutes: one that has changed since
	// is told of by what changed it.
	now, ok := incidentOf(inc.ID)
	if !ok {
		return nil
	}

	switch kind, at, ok := d.lastChange(&now); {
	case !ok || kind != ev.Kind || !at.Equal(changed) || now.Current != inc.Current:
		return nil
	case now.Recovering():
		return errRecovering
	}

	rctx, cancel := context.WithTimeout(ctx, callLimit)
	matches, err := d.repo.MatchingRules(rctx, inc.ServiceID, store.RuleStatus, uint8(inc.Severity))

	cancel()

	if err != nil {
		return err
	}

	// What can be read is told now, the rest in a minute.
	jobs, unread := d.jobs(ctx, inc.ServiceID, matches, func(account.Plan) bool { return true }, callLimit)

	rctx, cancel = context.WithTimeout(ctx, callLimit)
	rules, channels, err := d.repo.NotDue(rctx, inc.ID, changed)

	cancel()

	if err != nil {
		return err
	}

	jobs = slices.DeleteFunc(jobs, func(j job) bool {
		// Newer news of the incident that is still to be claimed stays.
		return slices.Contains(rules, j.match.RuleID) || slices.Contains(channels, j.channel.ID) ||
			d.unclaimed.any(aboutIncident{j.channel.ID, inc.ID})
	})

	heard, err := d.lastHeardAll(ctx, jobs, inc.ID, d.started)
	if err != nil {
		return err
	}

	// An end is for those who heard of the incident, the rest for those who
	// have not heard this level.
	jobs = slices.DeleteFunc(jobs, func(j job) bool {
		if ev.Kind == incident.Resolved {
			return heard[j.channel.ID] == status.NoData
		}

		return heard[j.channel.ID] == inc.Current
	})

	d.run(ctx, jobs, msg, inc.ID, string(ev.Kind), func(j job) string {
		return DedupeKey(j.match.RuleID, j.channel.ID, inc.ID, string(ev.Kind), extra...)
	}, turn, pick, nil)

	return unread
}
