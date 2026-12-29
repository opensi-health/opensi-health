package notify

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// ResumeWithin is how old a claimed alert that was not sent may be and still
// be sent. It covers a deploy, a crash and an outage of some hours; after
// that the news is history, which the pages tell. It is also well inside the
// day for which the mail service remembers a key.
const ResumeWithin = 6 * time.Hour

// Stopping: a send starts in the first startWithin after Stop, which leaves it
// the time to end before the process does.
const startWithin = 8 * time.Second

// endNews is how long the end of an incident is still worth sending late.
const endNews = time.Hour

// abandonedAfter is how long a delivery stays claimed and unsent before even a
// server that was already running takes it that nobody will send it: far longer
// than one that is at work on it needs.
const abandonedAfter = 10 * time.Minute

// Stop is for a process that was told to end. No alert about an incident
// starts to be sent once startWithin has passed, though each is still claimed,
// and Stop returns when those under way are done, or when ctx is. What was
// claimed and not sent is sent by Resume after the next start.
func (d *Dispatcher) Stop(ctx context.Context) {
	d.cutoff.CompareAndSwap(0, time.Now().Add(startWithin).UnixNano())

	for d.busy.Load() > 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (d *Dispatcher) stopped() bool {
	at := d.cutoff.Load()

	return at != 0 && time.Now().UnixNano() >= at
}

// Resume sends the alerts about incidents that were claimed and not sent, by an
// earlier run of the program or by another server that is gone: of each channel and incident only the latest, and
// in words about the incident as it is now, which incidentOf tells. It is to
// be called every minute. It does nothing until this run has lasted
// staleClaim, and the run before surely no longer sends.
func (d *Dispatcher) Resume(ctx context.Context, incidentOf func(uint64) (incident.Incident, bool)) error {
	now := d.o.Now()
	if now.Sub(d.started) < staleClaim {
		return nil
	}

	d.busy.Add(1)
	defer d.busy.Add(-1)

	// Claimed before this run, or long ago.
	before := now.Add(-abandonedAfter)
	if d.started.After(before) {
		before = d.started
	}

	if latest := now.Add(-staleClaim); before.After(latest) {
		before = latest
	}

	qctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()

	rows, err := d.repo.Unsent(qctx, now.Add(-ResumeWithin), before)
	if err != nil || d.stopped() {
		return err
	}

	by := map[uint64][]store.Unsent{}

	var ids []uint64

	for _, r := range rows {
		// This process is at work on it, or is sending it again for its team.
		if _, busy := d.mine.Load(r.ID); busy {
			continue
		}

		if by[r.IncidentID] == nil {
			ids = append(ids, r.IncidentID)
		}

		by[r.IncidentID] = append(by[r.IncidentID], r)
	}

	var all []error

	for _, id := range ids {
		// One that is not to be had, as when it was never stored, has nothing
		// to say.
		inc, ok := incidentOf(id)
		if !ok || inc.Detail.Sample || inc.Detail.Other != "" || inc.Detail.LongRunning || inc.Open() && (!inc.Current.Bad() || inc.Recovering()) {
			continue
		}

		all = append(all, d.resume(ctx, &inc, by[id], now.Add(-ResumeWithin), before))
	}

	return errors.Join(all...)
}

func (d *Dispatcher) resume(ctx context.Context, inc *incident.Incident, rows []store.Unsent, from, abandoned time.Time) error {
	// In line with what else is told about the service's incidents.
	turn := d.events.take(uint64(inc.ServiceID))
	defer turn.done()

	turn.wait()

	qctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()

	// A channel that newer news was claimed for since, or is to be, is left to
	// that: inc is as it was before.
	latest, err := d.repo.Unsent(qctx, from, abandoned)
	if err != nil {
		return err
	}

	rows = slices.DeleteFunc(rows, func(r store.Unsent) bool {
		return d.unclaimed.any(aboutIncident{r.ChannelID, inc.ID}) || !slices.ContainsFunc(latest, func(l store.Unsent) bool { return l.ID == r.ID })
	})

	matches, err := d.repo.MatchingRules(qctx, inc.ServiceID, store.RuleStatus, uint8(inc.Severity))
	if err != nil {
		return err
	}

	type to struct{ rule, channel uint64 }

	there := map[to]job{}
	// The rows of a team whose channels can't be read wait for the next run.
	all, unread := d.jobs(ctx, inc.ServiceID, matches, func(account.Plan) bool { return true }, callLimit)
	for _, j := range all {
		there[to{j.match.RuleID, j.channel.ID}] = j
	}

	var still []job

	for _, r := range rows {
		if j, ok := there[to{r.RuleID, r.ChannelID}]; ok && !j.channel.Left {
			still = append(still, j)
		}
	}

	// Without this a channel could be told twice, so it all waits.
	heard, err := d.lastHeardAll(ctx, still, inc.ID, abandoned)
	if err != nil {
		return err
	}

	var jobs []job

	for _, r := range rows {
		i := slices.IndexFunc(still, func(j job) bool { return j.match.RuleID == r.RuleID && j.channel.ID == r.ChannelID })
		if i < 0 {
			continue
		}

		j := still[i]

		kind, level, ok := resumed(r, heard[j.channel.ID], inc, d.o.Now())
		if !ok {
			continue
		}

		msg, err := incidentMessage(incident.Event{Kind: kind, At: d.o.Now(), Incident: *inc},
			d.o.IncidentURL(inc), d.o.BaseURL, d.o.Now())
		if err != nil {
			return err
		}

		// The same news keeps its key, so that neither the log nor the mail
		// service takes it twice. Other words have another, and leave the
		// old one to the change it stands for.
		key := r.Key
		if string(kind) != r.Event || levelHeard(r.Subject) != level {
			key = DedupeKey(r.RuleID, r.ChannelID, inc.ID, "resumed", r.Key, string(kind), strconv.Itoa(int(level)))
		}

		// Not taken up by a process that will not send it.
		if d.stopped() {
			break
		}

		now := d.o.Now()
		wctx, cancel := context.WithTimeout(ctx, callLimit)
		taken, err := d.repo.Retake(wctx, r.ID, r.Key, key, string(kind), msg.Subject, now.Add(-staleClaim), now)

		cancel()

		if err != nil {
			return err
		}

		if !taken {
			continue
		}

		j.id, j.key, j.event, j.msg, j.resumed = r.ID, key, string(kind), &msg, true
		j.use = useFor(heard[j.channel.ID], level)
		jobs = append(jobs, j)
	}

	d.sendAll(ctx, jobs, inc.ID, turn)

	return unread
}

// resumed says what to tell, of an incident as it is now, a channel with an
// alert that was not marked sent: heard is the level it surely heard last. ok
// is false where there is nothing to tell it.
func resumed(r store.Unsent, heard status.Status, inc *incident.Incident, now time.Time) (kind incident.EventKind, level status.Status, ok bool) {
	switch {
	case !inc.Open():
		// Of an end only those hear who heard of the incident, and only
		// while it is news.
		return incident.Resolved, status.NoData, heard != status.NoData && now.Sub(inc.ResolvedAt) <= endNews
	// The one not marked may have gone all the same: one that said it was
	// milder is put right.
	case heard == inc.Current && levelHeard(r.Subject) >= inc.Current:
		return "", 0, false
	case heard != status.NoData:
		return incident.Updated, inc.Current, true
	case r.Event == string(Ongoing):
		return Ongoing, inc.Current, true
	case r.Event == string(incident.Updated):
		return incident.Updated, inc.Current, true
	}

	return incident.Opened, inc.Current, true
}
