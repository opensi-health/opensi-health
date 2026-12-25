package notify

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/myservices"
)

// Email about a team's own services goes out at once on every plan. The mail
// service takes a fixed number a day, so each team has an allowance, and the
// free teams share one more. A team is told before its last one is gone: an
// alert that waits for the daily email is never a surprise.

// FreeOwnEmails is how many emails a day the free teams together get about
// their own services. A team's first outage of the day, and its end, are not
// held to it: they go as long as the site has any alert email left.
const FreeOwnEmails = 40

// firstOutage is how many emails an outage and its end take.
const firstOutage = 2

// JoinWithin is how long the email about an end waits for the service to fail
// again. One that comes and goes is told about as one outage.
const JoinWithin = 10 * time.Minute

// ownMail counts the day's emails about teams' own services. What was sent
// before a restart is read from the delivery log.
type ownMail struct {
	mu   sync.Mutex
	day  string
	team map[uint64]int
	free int
}

// today makes the counts those of the current UTC day, and has the team's in
// them.
func (d *Dispatcher) ownToday(ctx context.Context, teamID uint64) {
	now := d.o.Now().UTC()
	midnight := now.Truncate(24 * time.Hour)
	m := &d.own

	if day := now.Format(time.DateOnly); m.day != day {
		_, all, err := d.repo.OwnEmailsSince(ctx, 0, midnight, ownEvents()...)
		if err != nil {
			d.o.Logger.Errorf("notify: counting today's emails about own services: %v", err)
		}

		m.day, m.team, m.free = day, map[uint64]int{}, all
	}

	if _, ok := m.team[teamID]; !ok {
		n, _, err := d.repo.OwnEmailsSince(ctx, teamID, midnight, ownEvents()...)
		if err != nil {
			// Counted from zero: an alert is worth more than the count.
			d.o.Logger.Errorf("notify: counting today's emails of team %d: %v", teamID, err)
		}

		m.team[teamID] = n
	}
}

func ownEvents() []string { return []string{ServiceFailing, ServiceRecovered, ServicePaused} }

func (d *Dispatcher) ownRoom(teamID uint64, plan account.Plan) bool {
	n := d.own.team[teamID]

	return n < account.LimitsFor(plan).OwnEmails && (account.InstantEmail(plan) || n < firstOutage || d.own.free < FreeOwnEmails)
}

// takeOwn spends one of a team's emails about its own services. n is which
// one of the day it is; ok is false when there is none left.
func (d *Dispatcher) takeOwn(ctx context.Context, teamID uint64, plan account.Plan) (n int, ok bool) {
	d.own.mu.Lock()
	defer d.own.mu.Unlock()

	d.ownToday(ctx, teamID)

	if !d.ownRoom(teamID, plan) || !d.takeEmail(ctx, useOf(plan)) {
		return d.own.team[teamID], false
	}

	d.own.team[teamID]++

	if !account.InstantEmail(plan) {
		d.own.free++
	}

	return d.own.team[teamID], true
}

// OwnMail is a team's email about its own services today: how many went out,
// how many its plan includes, and whether the next one would wait for the
// daily email.
func (d *Dispatcher) OwnMail(ctx context.Context, teamID uint64, plan account.Plan) account.OwnMail {
	d.own.mu.Lock()
	defer d.own.mu.Unlock()

	d.ownToday(ctx, teamID)

	return account.OwnMail{
		Used: d.own.team[teamID], Limit: account.LimitsFor(plan).OwnEmails, Out: !d.ownRoom(teamID, plan) || d.emailsOut(ctx, useOf(plan)),
	}
}

// ending is an outage that is over and whose email waits, or that came back
// before the email went.
type ending struct {
	alert myservices.Alert
	first time.Time // the start of the first of them
	times int
	timer *time.Timer
	open  bool // it failed again: nothing waits, and the count goes on
}

type endings struct {
	mu   sync.Mutex
	by   map[uint64]*ending
	busy sync.WaitGroup
}

// again reports whether a failure continues an outage whose end was not told
// by email yet. Then there is nothing new to say there: the last email said
// that the service does not answer.
func (e *endings) again(a myservices.Alert) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	x := e.by[a.ServiceID]
	if x == nil || x.open {
		return false
	}

	x.timer.Stop()
	x.times++
	x.open = true

	return true
}

// over has the email about an end sent once it is clear that it is one.
func (d *Dispatcher) over(a myservices.Alert, wait time.Duration) {
	e := &d.ends

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.by == nil {
		e.by = map[uint64]*ending{}
	}

	x := e.by[a.ServiceID]
	if x == nil {
		x = &ending{first: a.Since, times: 1}
		e.by[a.ServiceID] = x
	}

	x.alert, x.open = a, false
	x.timer = time.AfterFunc(wait, func() { d.tellEnd(context.Background(), a.ServiceID, x) })
}

// tellEnd sends the email about an end, unless the service failed again or
// it was sent already.
func (d *Dispatcher) tellEnd(ctx context.Context, id uint64, x *ending) {
	e := &d.ends

	e.mu.Lock()

	if e.by[id] != x || x.open {
		e.mu.Unlock()

		return
	}

	x.timer.Stop()
	delete(e.by, id)

	a := x.alert
	a.Since = x.first
	times := x.times

	e.busy.Add(1)
	e.mu.Unlock()

	defer e.busy.Done()

	d.sendService(ctx, a, times, onlyEmail)
}

// forget drops what waits for a service that is no longer checked.
func (e *endings) forget(id uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()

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
	line := fmt.Sprintf("This is email %d of %d for today. Until 00:00 UTC, the next alerts about your projects ", limit, limit)
	if more != "" {
		return line + "go out at once only on " + more + "; by email they come tomorrow, in one mail."
	}

	return line + "wait for one email tomorrow. To hear at once whatever the number, connect Slack, Discord, Teams or another channel: " + baseURL + "/app/channels#add-channel"
}
