package engine

import (
	"net/url"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// Failure is one failed check, kept so that a page can say what went wrong
// and when instead of only giving an error rate.
type Failure struct {
	At     time.Time
	Check  string // what was called: a model, the API endpoint, a URL
	Via    string // the gateway the call went through, if any
	Class  probe.ErrClass
	HTTP   uint16
	Took   time.Duration
	Region string

	monitor uint32
	ours    bool // set when the failure turned out to be our own outage, or a call on a refused key
}

const (
	// FailureSpan is how long a failed check stays listed. It matches the
	// "Errors · 24 hours" figure the list explains.
	FailureSpan = 24 * time.Hour
	// FailureKeep bounds the list per service; FailureShow is how many a
	// page gets.
	FailureKeep = 200
	FailureShow = 25
)

// checkName says what a monitor calls, in words a visitor understands.
func checkName(m *catalog.Monitor) string {
	switch m.Mode {
	case catalog.ModeInference:
		if m.Name != "" {
			return m.Name
		}

		return m.Target
	case catalog.ModeLiveness:
		return "API endpoint check"
	}

	if u, err := url.Parse(m.Target); err == nil && u.Host != "" {
		return u.Host + u.Path
	}

	return m.Target
}

// fail records a failed check against its service, and against the provider
// behind it when the call went through a gateway. Failures that are ours
// (401, 402, 403, 429, inconclusive) and status-page fetches are not listed: neither
// is the service failing. e.mu held.
func (e *Engine) fail(c *catalog.Catalog, m *catalog.Monitor, r probe.Result) {
	if r.Class == probe.OK || r.Class.Ours() || m.Mode == catalog.ModeOfficial {
		return
	}

	// A call that got no answer on a key that is being refused is not the
	// service failing either.
	if unreachable(r.Class) && e.refusedAt(m.ID, r.At) {
		return
	}

	f := Failure{monitor: m.ID, At: r.At, Check: checkName(m), Class: r.Class, HTTP: r.HTTP, Took: r.Total, Region: r.Region}
	e.keep(m.ServiceID, f)

	if m.Provider == "" {
		return
	}

	if p := c.Service(m.Provider); p != nil {
		if gw := c.ServiceByID(m.ServiceID); gw != nil {
			f.Via = gw.Name
		}

		e.keep(p.ID, f)
	}
}

func (e *Engine) keep(service uint32, f Failure) {
	list := append(e.fails[service], f)

	cut := f.At.Add(-FailureSpan)
	i := 0

	for i < len(list) && (list[i].At.Before(cut) || len(list)-i > FailureKeep) {
		i++
	}

	e.fails[service] = list[i:]
}

// forgiveFailures marks the listed failures that happened while we were cut
// off. Only recent ones can still be judged; older ones were judged when
// they were recent. e.mu held.
func (e *Engine) forgiveFailures() {
	for _, list := range e.fails {
		for i := len(list) - 1; i >= 0; i-- {
			f := &list[i]
			if !f.ours && unreachable(f.Class) && (e.refusedAt(f.monitor, f.At) || e.blind(f.At, f.At.Add(f.Took), f.Region)) {
				f.ours = true
			}
		}
	}
}

// failures returns a service's failed checks of the last 24 hours, newest
// first. e.mu held.
func (e *Engine) failures(service uint32, now time.Time) []Failure {
	list := e.fails[service]
	cut := now.Add(-FailureSpan)

	var out []Failure

	for i := len(list) - 1; i >= 0 && len(out) < FailureShow; i-- {
		if !list[i].ours && !list[i].At.Before(cut) {
			out = append(out, list[i])
		}
	}

	return out
}

// LoadDay replays stored results from before the ring buffers begin, so that
// a restart keeps the list of failed checks. All results are needed, not only
// the failures: whether a timeout was ours is read from its neighbours.
func (e *Engine) LoadDay(rs []probe.Result) {
	d := e.StartDay()
	for _, r := range rs {
		d.Add(r)
	}

	d.Done()
}

// DayLoad is LoadDay for results that come one by one, oldest first.
type DayLoad struct {
	e *Engine
	c *catalog.Catalog
	// day holds what was replayed, apart from the engine that pages are built
	// from, until Done: a check is judged by its neighbours, so none may be
	// judged while they are still to come. Only fails, conn and refused of it
	// are used.
	day Engine
}

// StartDay begins a DayLoad. Its Done has to be called.
func (e *Engine) StartDay() *DayLoad {
	return &DayLoad{e: e, c: e.o.Config.Get().Catalog, day: Engine{fails: map[uint32][]Failure{}, refused: map[uint32]*refusal{}}}
}

// Add replays one result.
func (d *DayLoad) Add(r probe.Result) {
	e := &d.day

	m := d.c.Monitor(r.MonitorID)
	if m == nil {
		return
	}

	r.Class = probe.Reread(r.Class, r.HTTP)

	e.judge(m.ID, r)

	if fail := unreachable(r.Class); fail || r.HTTP != 0 {
		e.conn = append(e.conn, connEvent{start: r.At, done: r.At.Add(r.Total), service: m.ServiceID, region: r.Region, fail: fail})
	}

	e.fail(d.c, m, r)
}

// Done hands the day to the engine in one go, judges the failures and keeps
// what the live guard needs.
func (d *DayLoad) Done() {
	e := d.e

	e.mu.Lock()
	defer e.mu.Unlock()

	// The day is older than anything that arrived since StartDay.
	e.conn = append(d.day.conn, e.conn...)

	for service, list := range d.day.fails {
		later := e.fails[service]
		e.fails[service] = list

		for _, f := range later {
			e.keep(service, f)
		}
	}

	for id, r := range d.day.refused {
		if e.refused[id] == nil {
			e.refused[id] = r
		}
	}

	d.day = Engine{}

	e.forgiveFailures()

	// Keep only what the live guard needs.
	if n := len(e.conn); n > 0 {
		cut := e.conn[n-1].start.Add(-blindKeep)
		i := 0

		for i < n && e.conn[i].done.Before(cut) {
			i++
		}

		e.conn = append([]connEvent(nil), e.conn[i:]...)
	}
}
