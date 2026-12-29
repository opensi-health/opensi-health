package notify

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Email about a team's own services goes out at once on every plan. The mail
// service takes a fixed number a day, so each team has an allowance, the free
// teams share one more, and all teams together have a ceiling, which leaves
// the rest of the site's emails to the other alerts. A team is told before its
// last one is gone: an alert that waits for the daily email is never a
// surprise.

const (
	// FreeOwnEmails is how many emails a day the free teams together get about
	// their own services. A team's first outage of the day, and its end, are
	// not held to it: they go as long as the ceiling has room.
	FreeOwnEmails = 30
	// OwnEmailsADay is the ceiling: the most emails a day about own services,
	// for all teams of all plans together. It is lower where the day's cap
	// is, so that otherEmails of it stay for the other alerts, and never below
	// ownEmailsLeast.
	OwnEmailsADay  = 40
	otherEmails    = 30
	ownEmailsLeast = 10
)

// ownCeiling is today's ceiling.
func (d *Dispatcher) ownCeiling(ctx context.Context) int {
	if d.o.EmailCap < 0 {
		return OwnEmailsADay
	}

	d.budget.mu.Lock()
	defer d.budget.mu.Unlock()

	d.today(ctx)

	return min(OwnEmailsADay, max(d.dayCap()-otherEmails, ownEmailsLeast))
}

// firstOutage is how many emails an outage and its end take.
const firstOutage = 2

// JoinWithin is how long the email about an end waits for the service to fail
// again. One that comes and goes is told about as one outage.
const JoinWithin = 10 * time.Minute

// ownMail counts the day's emails about teams' own services. What was sent
// before a restart is read from the delivery log.
type ownMail struct {
	mu        sync.Mutex
	day       string
	team      map[uint64]int
	free, all int
}

// today makes the counts those of the current UTC day, and has the team's in
// them.
func (d *Dispatcher) ownToday(ctx context.Context, teamID uint64) {
	now := d.o.Now().UTC()
	midnight := now.Truncate(24 * time.Hour)
	m := &d.own

	if day := now.Format(time.DateOnly); m.day != day {
		_, free, all, err := d.repo.OwnEmailsSince(ctx, 0, midnight, ownEvents()...)
		if err != nil {
			d.o.Logger.Errorf("notify: counting today's emails about own services: %v", err)
		}

		m.day, m.team, m.free, m.all = day, map[uint64]int{}, free, all
	}

	if _, ok := m.team[teamID]; !ok {
		n, _, _, err := d.repo.OwnEmailsSince(ctx, teamID, midnight, ownEvents()...)
		if err != nil {
			// Counted from zero: an alert is worth more than the count.
			d.o.Logger.Errorf("notify: counting today's emails of team %d: %v", teamID, err)
		}

		m.team[teamID] = n
	}
}

func ownEvents() []string { return []string{ServiceFailing, ServiceRecovered, ServicePaused} }

func (d *Dispatcher) ownRoom(ctx context.Context, teamID uint64, plan account.Plan) bool {
	n := d.own.team[teamID]

	return n < account.LimitsFor(plan).OwnEmails && d.own.all < d.ownCeiling(ctx) &&
		(account.InstantEmail(plan) || n < firstOutage || d.own.free < FreeOwnEmails)
}

// takeOwn spends one of a team's emails about its own services. n is which
// one of the day it is; ok is false when there is none left. giveBack returns
// the email of a send that surely did not go out.
func (d *Dispatcher) takeOwn(ctx context.Context, teamID uint64, plan account.Plan) (n int, giveBack func(), ok bool) {
	d.own.mu.Lock()
	defer d.own.mu.Unlock()

	d.ownToday(ctx, teamID)

	if !d.ownRoom(ctx, teamID, plan) {
		return d.own.team[teamID], nil, false
	}

	back, ok := d.spendFor(ctx, teamID, useOf(plan))
	if !ok {
		return d.own.team[teamID], nil, false
	}

	day, free := d.own.day, 0
	if !account.InstantEmail(plan) {
		free = 1
	}

	d.own.team[teamID]++
	d.own.all++
	d.own.free += free

	return d.own.team[teamID], func() {
		back()

		d.own.mu.Lock()
		defer d.own.mu.Unlock()

		// A day that has turned has counts of its own.
		if d.own.day == day {
			d.own.team[teamID]--
			d.own.all--
			d.own.free -= free
		}
	}, true
}

// OwnMail is a team's email about its own services today: how many went out,
// how many its plan includes, and whether the next one would wait for the
// daily email.
func (d *Dispatcher) OwnMail(ctx context.Context, teamID uint64, plan account.Plan) account.OwnMail {
	d.own.mu.Lock()
	defer d.own.mu.Unlock()

	d.ownToday(ctx, teamID)

	return account.OwnMail{
		Used: d.own.team[teamID], Limit: account.LimitsFor(plan).OwnEmails, Out: !d.ownRoom(ctx, teamID, plan) || d.alertsOut(ctx, teamID, plan),
	}
}

// ending is an outage that is over and whose email waits, or that came back
// before the email went.
type ending struct {
	alert    myservices.Alert // the end of the latest of them
	first    time.Time        // the start of the first of them
	times    int
	timer    *time.Timer
	open     bool      // it failed again: nothing waits, and the count goes on
	reopened time.Time // the start of that failure
	since    time.Time // when the end began to wait
}

type endings struct {
	mu      sync.Mutex
	by      map[uint64]*ending
	sending map[uint64]*ending // on their way, to be kept if they do not go
	// flying is closed when the email on its way has gone or failed.
	flying map[uint64]chan struct{}
	busy   sync.WaitGroup
}

const (
	// endAgain is the longest pause before the email about an end that did not
	// go is tried again, and endStale when it is given up.
	endAgain = time.Minute
	endStale = 24 * time.Hour
)

// joinWait is how long the email about an end waits, negative for not at all.
func (d *Dispatcher) joinWait() time.Duration {
	if d.o.JoinWithin == 0 {
		return JoinWithin
	}

	return d.o.JoinWithin
}

// land waits until no email about an end of the service is on its way, so
// that what is newer does not arrive before it.
func (e *endings) land(ctx context.Context, id uint64) error {
	e.mu.Lock()
	done := e.flying[id]
	e.mu.Unlock()

	if done == nil {
		return nil
	}

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// again reports whether a failure continues an outage whose end was not told
// by email yet. Then there is nothing new to say there: the last email said
// that the service does not answer.
func (d *Dispatcher) again(ctx context.Context, a myservices.Alert) (bool, error) {
	for {
		if err := d.ends.land(ctx, a.ServiceID); err != nil {
			return false, err
		}

		if same, raced := d.againOnce(ctx, a); !raced {
			return same, nil
		}
	}
}

func (d *Dispatcher) againOnce(ctx context.Context, a myservices.Alert) (same, raced bool) {
	e := &d.ends

	e.mu.Lock()

	if e.flying[a.ServiceID] != nil {
		e.mu.Unlock()

		return false, true
	}

	x := e.by[a.ServiceID]

	// What is on its way is not tried again: this is newer.
	delete(e.sending, a.ServiceID)

	if x == nil || x.open {
		// Asked about the same failure once more, or about another one: then
		// the last never got an end, as its service was paused or edited.
		same := x != nil && x.reopened.Equal(a.Since)
		if x != nil && !same {
			delete(e.by, a.ServiceID)
		}

		e.mu.Unlock()

		return same, false
	}

	end, first := x.alert, x.first
	e.mu.Unlock()

	// Another process may have sent it. And only where the email said that
	// the service does not answer is there nothing new to say.
	status := d.endStatus(ctx, end)
	heard := d.heard(ctx, end, first)

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.by[a.ServiceID] != x || x.open {
		return false, true
	}

	x.timer.Stop()

	if status != "" && status != store.DeliveryFailed || !heard {
		delete(e.by, a.ServiceID)

		return false, false
	}

	x.times++
	x.open, x.reopened = true, a.Since

	return true, false
}

// endStatus is what the delivery log says of the email about this end: ""
// when it was never claimed, or cannot be read.
func (d *Dispatcher) endStatus(ctx context.Context, a myservices.Alert) string {
	channels, err := d.repo.EnabledChannels(ctx, a.TeamID)
	if err != nil {
		d.o.Logger.Errorf("notify: channels of team %d: %v", a.TeamID, err)

		return ""
	}

	found := ""

	for _, c := range channels {
		if c.Kind != account.ChannelEmail {
			continue
		}

		status, err := d.repo.DeliveryStatus(ctx, serviceKey(c.ID, a, ServiceRecovered))
		if err != nil {
			d.o.Logger.Errorf("notify: reading a delivery of service %d: %v", a.ServiceID, err)

			continue
		}

		switch status {
		case "", store.DeliveryLeft, store.DeliveryPaused: // says nothing of whether it was sent
		case store.DeliveryFailed:
			found = status
		default:
			return status
		}
	}

	return found
}

// heard reports whether email has the alert that the failure which began at
// first is one, or keeps it for the daily email: some channel of the service
// does, and no other is still to get it. One whose person left, or where the
// delivery failed for good, is not counted.
func (d *Dispatcher) heard(ctx context.Context, a myservices.Alert, first time.Time) bool {
	channels, err := d.repo.EnabledChannels(ctx, a.TeamID)
	if err != nil {
		return true // nothing can be sent either
	}

	picks, err := d.repo.ServicePicks(ctx, a.ServiceID)
	if err != nil {
		d.o.Logger.Errorf("notify: channels picked for service %d: %v", a.ServiceID, err)
	}

	a.Since = first
	counted, has := 0, false

	for _, c := range channels {
		if c.Kind != account.ChannelEmail || c.Left || len(picks) > 0 && !slices.Contains(picks, c.ID) {
			continue
		}

		counted++
		key := serviceKey(c.ID, a, ServiceFailing)

		switch status, err := d.repo.DeliveryStatus(ctx, key); {
		case err != nil:
			d.o.Logger.Errorf("notify: reading a delivery of service %d: %v", a.ServiceID, err)
		case status == store.DeliverySent || status == store.DeliveryDigest || status == store.DeliveryDigested:
			has = true
		case status != store.DeliveryLeft && status != store.DeliveryPaused && !d.tries.gaveUp(key):
			return false
		}
	}

	return has || counted == 0
}

// over has the email about an end sent once it is clear that it is one.
func (d *Dispatcher) over(a myservices.Alert, wait time.Duration) {
	e := &d.ends

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.by == nil {
		e.by, e.sending, e.flying = map[uint64]*ending{}, map[uint64]*ending{}, map[uint64]chan struct{}{}
	}

	// Told of the same end again, it keeps its time.
	if e.holdsLocked(a) {
		return
	}

	x := e.by[a.ServiceID]
	if x == nil {
		x = &ending{first: a.Since, times: 1}
		e.by[a.ServiceID] = x
	}

	x.alert, x.open, x.since = a, false, d.o.Now()
	x.timer = time.AfterFunc(wait, func() { d.tellEnd(context.Background(), a.ServiceID, x) })
}

// tellEnd sends the email about an end, unless the service failed again or
// it was sent already. One that did not go is kept and tried again.
func (d *Dispatcher) tellEnd(ctx context.Context, id uint64, x *ending) {
	e := &d.ends

	e.mu.Lock()

	if e.by[id] != x || x.open {
		e.mu.Unlock()

		return
	}

	x.timer.Stop()
	delete(e.by, id)
	e.sending[id] = x

	// The email is recorded under the start of the latest of them, which is
	// what the runner knows after a restart, and speaks of them all.
	a, first, times := x.alert, x.first, x.times

	done := make(chan struct{})
	e.flying[id] = done

	e.busy.Add(1)
	e.mu.Unlock()

	defer e.busy.Done()

	// Whoever waits goes on once the outcome is noted below.
	defer func() {
		e.mu.Lock()
		defer e.mu.Unlock()

		if e.flying[id] == done {
			delete(e.flying, id)
		}

		close(done)
	}()

	// Removed while its end waited: there is nobody to tell it about.
	if d.o.Watched != nil && !d.o.Watched(a.TeamID, id) {
		e.forget(id)

		return
	}

	mailed, _, _ := d.sendService(ctx, a, first, times, onlyEmail) // logged there

	e.mu.Lock()

	current := e.sending[id] == x
	if current {
		delete(e.sending, id)
	}

	if !mailed && current && e.by[id] == nil && d.o.Now().Sub(x.since) < endStale {
		e.by[id] = x

		wait := endAgain
		if w := d.joinWait(); w > 0 {
			wait = min(w, endAgain)
		}

		x.timer = time.AfterFunc(wait, func() { d.tellEnd(context.Background(), id, x) })
	}

	e.mu.Unlock()

	if mailed {
		d.told(ctx, a)
	}
}

// told passes on that the email about an end has gone, or that there is none
// to send.
func (d *Dispatcher) told(ctx context.Context, a myservices.Alert) {
	if d.o.Told == nil {
		return
	}

	rec, cancel := recording(ctx)
	defer cancel()

	d.o.Told(rec, a.ServiceID, a.Since)
}

// holds reports whether the email about this end is still to go.
func (e *endings) holds(a myservices.Alert) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.holdsLocked(a)
}

func (e *endings) holdsLocked(a myservices.Alert) bool {
	if x := e.by[a.ServiceID]; x != nil && !x.open && x.alert.Since.Equal(a.Since) {
		return true
	}

	x := e.sending[a.ServiceID]

	return x != nil && x.alert.Since.Equal(a.Since)
}

// forget drops what waits for a service that is no longer checked.
func (e *endings) forget(id uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()

	delete(e.sending, id)

	if x := e.by[id]; x != nil {
		x.timer.Stop()
		delete(e.by, id)
	}
}

// TellEnds sends the emails about ends that still wait. The program calls it
// when it is told to stop: nobody else would send them.
func (d *Dispatcher) TellEnds(ctx context.Context) {
	e := &d.ends

	e.mu.Lock()

	waiting := map[uint64]*ending{}

	for id, x := range e.by {
		if !x.open {
			waiting[id] = x
		}
	}

	e.mu.Unlock()

	for id, x := range waiting {
		if ctx.Err() != nil {
			return
		}

		d.tellEnd(ctx, id, x)
	}

	e.busy.Wait()
}

func joinAnd(names []string) string {
	if n := len(names); n > 1 {
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}

	return strings.Join(names, "")
}

// lastEmail is the line of a team's last alert email of the day.
func lastEmail(limit int, more string, baseURL string) string {
	line := fmt.Sprintf("This was the last of today’s %d emails about your own services. Until midnight UTC, new alerts ", limit)
	if more != "" {
		return line + "reach you at once on " + more + ". By email they come tomorrow, together in one."
	}

	return line + "wait, and come tomorrow in one email. To hear at once, connect Slack, Discord, Teams or another channel: " + baseURL + "/app/channels#add-channel"
}
