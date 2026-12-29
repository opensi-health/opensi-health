package incident

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// world is one minute of a service: what its page shows and what our calls see.
type world struct {
	page  status.Status // NoData: the page could not be read
	calls status.Status
	// ids are the incidents a list names while the page is bad, one bit for
	// each: none set is the first alone, and nothingListed is an empty list.
	ids uint8
}

const nothingListed = 8

// seen is the reading the engine makes of a minute: the worse of the two, and
// whose it is. A page that lists its incidents names one while it is bad.
func seen(w world, lists bool, now time.Time) Observation {
	o := obs(w.calls, true)

	if w.page.Bad() {
		o.OfficialBad = true
		if w.page >= w.calls {
			o = official(w.page)
		}
	}

	if w.page == status.Operational {
		o.HealthyAt = now
	}

	if lists && w.page != status.NoData {
		o.Listed = true
		for i := range 3 {
			if w.page.Bad() && w.ids != nothingListed && max(w.ids, 1)&(1<<i) != 0 {
				o.Notices = append(o.Notices, note(fmt.Sprint("n", i+1), fmt.Sprint("API errors ", i+1), map[status.Status]string{
					status.Degraded: probe.OfficialDegraded, status.Partial: probe.OfficialPartial, status.Major: probe.OfficialMajor,
				}[w.page], t0.Add(time.Duration(i)*time.Second)))
			}
		}
	}

	return o
}

// kept drives a manager and keeps every incident as it was last stored.
type kept struct {
	m      *Manager
	stored map[uint64]Incident
}

func newKept() *kept { return &kept{m: NewManager(), stored: map[uint64]Incident{}} }

func (k *kept) step(w world, lists bool, min int) []Event {
	evs := k.m.Observe(seen(w, lists, at(min)), at(min))
	for _, e := range evs {
		k.stored[e.Incident.ID] = e.Incident
	}

	return evs
}

func (k *kept) restart() {
	list := make([]Incident, 0, len(k.stored))
	for _, inc := range k.stored {
		list = append(list, clone(&inc))
	}

	slices.SortFunc(list, func(a, b Incident) int { return b.StartedAt.Compare(a.StartedAt) })
	k.m = NewManager()
	k.m.Restore(list)
}

func (k *kept) ours() []Incident {
	var out []Incident

	for _, inc := range k.stored {
		if !inc.FromOfficial() || inc.Detail.PageFirst {
			out = append(out, inc)
		}
	}

	return out
}

func (k *kept) pages() (open int, closed []Incident) {
	for _, inc := range k.stored {
		switch {
		case inc.Detail.PageFirst:
		case inc.FromOfficial() && inc.Open():
			open++
		case inc.FromOfficial():
			closed = append(closed, inc)
		}
	}

	return open, closed
}

// afterThePage runs a page's incident, then minutes from minute 3 on.
func afterThePage(t *testing.T, lists bool, restartAt int, rest ...world) *kept {
	t.Helper()

	k := newKept()
	for i := range 3 {
		k.step(world{page: status.Degraded, calls: status.Degraded}, lists, i)
	}

	for i, w := range rest {
		if i == restartAt {
			k.restart()
		}

		k.step(w, lists, 3+i)
	}

	if open, closed := k.pages(); open+len(closed) != 1 {
		t.Fatalf("not one incident of the page: %d open, %d closed", open, len(closed))
	}

	return k
}

func times(n int, w world) []world { return slices.Repeat([]world{w}, n) }

// Ours is dated from the first reading at which only our calls failed, and no
// lead over the page is claimed when it posts the problem again.
func TestOursAfterThePagesIsNotAheadOfIt(t *testing.T) {
	healthy := world{page: status.Operational, calls: status.Partial}
	again := world{page: status.Major, calls: status.Partial}

	for _, lists := range []bool{false, true} {
		// The restart, when there is one, is after the page's incident closed
		// and before ours opened.
		for _, restartAt := range []int{-1, 5, 11} {
			for _, before := range []int{14, 11} { // posted after ours opened, and before
				t.Run(fmt.Sprint(lists, restartAt, before), func(t *testing.T) {
					k := afterThePage(t, lists, restartAt, append(times(before, healthy), times(3, again)...)...)

					ours := k.ours()
					if len(ours) != 1 {
						t.Fatalf("%d incidents after the page's, want 1", len(ours))
					}

					if inc := ours[0]; !inc.StartedAt.Equal(at(3)) || !inc.Detail.PageFirst {
						t.Errorf("starts %v (page first %v), want %v", inc.StartedAt, inc.Detail.PageFirst, at(3))
					}

					if d, ok := ours[0].Lead(); ok {
						t.Errorf("claims a lead of %v over the page, which had the problem first", d)
					}
				})
			}
		}
	}
}

// One healthy reading, then a page we can't read, and calls that fail worse:
// the page's incident closes after 10 minutes and ours tells of it.
func TestAPageReadHealthyOnceDoesNotHoldUpWhatOurCallsSee(t *testing.T) {
	for _, lists := range []bool{false, true} {
		for _, then := range []status.Status{status.Major, status.Degraded} {
			t.Run(fmt.Sprint(lists, then), func(t *testing.T) {
				rest := append([]world{{page: status.Operational, calls: status.Degraded}}, times(12, world{page: status.NoData, calls: then})...)
				k := afterThePage(t, lists, -1, rest...)

				open, closed := k.pages()
				if open != 0 || !closed[0].ResolvedAt.Equal(at(3)) || closed[0].Detail.StillBy != StillCalls {
					t.Fatalf("the page's incident: %d open, %+v", open, closed)
				}

				if text := story(closed[0]); !strings.Contains(text, map[bool]string{false: callsLine, true: goneCalls}[lists]) || strings.Contains(text, " for 10 min") {
					t.Errorf("closed with: %s", text)
				}

				ours := k.ours()
				if len(ours) != 1 || !ours[0].Open() || ours[0].Severity != then || !ours[0].StartedAt.Equal(at(3)) {
					t.Fatalf("ours: %+v", ours)
				}
			})
		}
	}
}

// The page read healthy twice and our calls show something worse than its
// incident: it closes at once.
func TestAWorseLevelDoesNotWaitOutTheTenMinutes(t *testing.T) {
	for _, lists := range []bool{false, true} {
		rest := append(times(2, world{page: status.Operational, calls: status.Degraded}), times(2, world{page: status.Operational, calls: status.Major})...)
		k := afterThePage(t, lists, -1, rest...)

		if open, _ := k.pages(); open != 0 {
			t.Errorf("listed %v: the page's incident still open", lists)
		}

		if ours := k.ours(); len(ours) != 1 || ours[0].Severity != status.Major || !ours[0].StartedAt.Equal(at(3)) {
			t.Errorf("listed %v: ours: %+v", lists, ours)
		}
	}
}

// While a list can't be read, an open incident is raised to what our calls show.
func TestAnUnreadListDoesNotHideAWorseLevel(t *testing.T) {
	k := newKept()
	for i := range 3 {
		k.step(world{page: status.Degraded, calls: status.Degraded}, true, i)
	}

	k.step(world{page: status.NoData, calls: status.Major}, true, 3)

	if ours := k.stored; len(ours) != 1 {
		t.Fatalf("%d incidents", len(ours))
	}

	for _, inc := range k.stored {
		if inc.Level() != status.Major {
			t.Errorf("shown as %v", inc.Level())
		}
	}
}

// Whatever the page and our calls do, minute by minute, and whenever the
// process restarts.
func TestIncidentsAfterAPagesHoldInAnyMix(t *testing.T) {
	levels := []status.Status{status.Operational, status.Degraded, status.Partial, status.Major}

	for seed := range uint64(4500) {
		r := rand.New(rand.NewPCG(seed, 1))
		// One run in three has no list, one a list of one incident and one a
		// list of up to three.
		lists, several, restarts := seed%3 != 0, seed%3 == 2, seed%4 == 0
		k := newKept()

		var days []world

		w := world{page: status.Operational, calls: status.Operational}
		restarted := map[int]bool{}
		keep := 0.05 + 0.3*r.Float64()

		for i := range 90 {
			if r.Float64() < keep {
				if several {
					w.ids = uint8(1 + r.IntN(nothingListed))
				}

				w.page = levels[r.IntN(4)]
				if r.IntN(3) == 0 {
					w.page = status.NoData
				}
			}

			if r.Float64() < keep/2 {
				w.calls = levels[r.IntN(4)]
			}

			if restarts && r.IntN(25) == 0 {
				k.restart()
				restarted[i] = true
			}

			days = append(days, w)
			k.step(w, lists, i)
			check(t, k, days, restarted, seed)

			if t.Failed() {
				for j, d := range days {
					t.Logf("%d page %v calls %v ids %d restart %v", j, d.page, d.calls, d.ids, restarted[j])
				}

				for _, inc := range k.stored {
					t.Logf("%v-%v %v official %v pageFirst %v\n%s", inc.StartedAt.Sub(t0), inc.ResolvedAt.Sub(t0), inc.Level(), inc.FromOfficial(), inc.Detail.PageFirst, story(inc))
				}

				t.FailNow()
			}
		}
	}
}

func check(t *testing.T, k *kept, days []world, restarted map[int]bool, seed uint64) {
	t.Helper()

	now := len(days) - 1

	// No lead where the page had the problem first: while our calls have
	// failed without a break. One reading of the page that opened nothing is
	// not kept over a restart.
	for _, inc := range k.stored {
		if _, ok := inc.Lead(); !ok {
			continue
		}

		start := int(inc.StartedAt.Sub(t0) / time.Minute)
		for i := start; i >= 0 && days[i].calls.Bad() && !restarted[i+1]; i-- {
			if days[i].page.Bad() && i < start {
				t.Errorf("seed %d: a lead for the incident of minute %d, and the page had it at %d", seed, start, i)
			}
		}
	}

	// A level worse than the open incident's is told within 12 minutes, and
	// none stays "just ending" that long while our calls fail.
	if now >= 12 {
		worse, ending := true, map[uint64]bool{}
		for id, inc := range k.stored {
			ending[id] = inc.Open() && inc.Recovering() && !inc.Detail.RecoveringSince.After(at(now-12))
		}

		var top status.Status

		open := false

		for _, inc := range k.stored {
			if inc.Open() {
				open, top = true, max(top, inc.Level())
			}
		}

		calls := true

		for i := now - 12; i <= now; i++ {
			// A restart may count the wait again (see good).
			worse = worse && days[i].calls > top && !restarted[i]
			calls = calls && days[i].calls.Bad() && !days[i].page.Bad() && !restarted[i]
		}

		if open && worse {
			t.Errorf("seed %d: minute %d: calls worse than %v for 12 minutes", seed, now, top)
		}

		for id := range ending {
			if ending[id] && calls {
				t.Errorf("seed %d: minute %d: incident %d just ending through 12 minutes of failing calls", seed, now, id)
			}
		}
	}

	// Ours never starts before the stretch of failing calls it covers, nor,
	// after one of the page's, before the stretch of calls alone failing: but
	// for the readings at which the page posted again before ours opened.
	for _, inc := range k.stored {
		at := slices.IndexFunc(inc.Detail.Timeline, func(e Entry) bool { return strings.HasPrefix(e.Text, "Incident opened:") })
		if inc.FromOfficial() || at < 0 {
			continue
		}

		start, opened := int(inc.StartedAt.Sub(t0)/time.Minute), int(inc.Detail.Timeline[at].At.Sub(t0)/time.Minute)
		for i := start; i <= opened; i++ {
			// That calls recovered is not stored: a restart before ours
			// opened takes over again, for a few minutes.
			lost := opened-start <= int(restartedFor/time.Minute) && slices.ContainsFunc(seq(i+1, opened), func(m int) bool { return restarted[m] })
			if !days[i].calls.Bad() && !days[i].page.Bad() && !lost || inc.Detail.PageFirst && i <= opened-3 && days[i].page.Bad() {
				t.Errorf("seed %d: ours of minute %d, opened at %d, starts before the calls alone failed (minute %d)", seed, start, opened, i)
				return
			}
		}
	}

	// No minute of a run of failing calls is left in no incident, once the
	// run is 12 minutes on.
	// A list that swaps what it names ends the run: the new one opens on its
	// own rule, and ours never starts before it.
	first := now
	for first >= 0 && days[first].calls.Bad() && !restarted[first] && !(days[first].page.Bad() && days[first].ids != 0) {
		first--
	}

	// The run's first minute may be before the page's own start.
	for i := first + 2; i <= now-12; i++ {
		covered := slices.ContainsFunc(values(k.stored), func(x Incident) bool {
			return !x.StartedAt.After(at(i)) && (x.Open() || x.ResolvedAt.After(at(i)))
		})
		if !covered {
			t.Errorf("seed %d: minute %d of failing calls is in no incident (run from %d, now %d)", seed, i, first+1, now)
			return
		}
	}
}

// seq is the minutes from first to last.
func seq(first, last int) []int {
	var out []int
	for i := first; i <= last; i++ {
		out = append(out, i)
	}

	return out
}

func values(m map[uint64]Incident) []Incident {
	out := make([]Incident, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}

	return out
}

// The page gives the end at the first reading at which only our calls fail, and
// the process restarts before ours opens: what was taken over is kept.
func TestARestartKeepsWhatOursTakesOver(t *testing.T) {
	k := newKept()
	for i := range 3 {
		k.step(world{page: status.Degraded, calls: status.Degraded}, true, i)
	}

	o := seen(world{page: status.Operational, calls: status.Partial}, true, at(3))
	o.Ended = []EndedNotice{{Ended: probe.Ended{ID: "n1", Started: t0, End: at(3)}}}

	for _, e := range k.m.Observe(o, at(3)) {
		k.stored[e.Incident.ID] = e.Incident
	}

	if open, closed := k.pages(); open != 0 || len(closed) != 1 {
		t.Fatalf("the page's incident: %d open, %d closed", open, len(closed))
	}

	k.restart()
	k.step(world{page: status.Operational, calls: status.Partial}, true, 4)

	ours := k.ours()
	if len(ours) != 1 || !ours[0].StartedAt.Equal(at(3)) || !ours[0].Detail.PageFirst {
		t.Fatalf("ours: %+v", ours)
	}
}

// The page takes an incident off its list while only our calls fail, then lists
// it again: what they saw before is no start of theirs when it goes for good.
func TestAnIncidentListedAgainDoesNotDateOursFromBefore(t *testing.T) {
	dropped := world{page: status.Operational, calls: status.Degraded}
	listed := world{page: status.Degraded, calls: status.Degraded}

	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint(restart), func(t *testing.T) {
			rest := append(times(2, dropped), times(90, listed)...)
			rest = append(rest, times(12, dropped)...)

			restartAt := -1
			if restart {
				restartAt = 40
			}

			k := afterThePage(t, true, restartAt, rest...)

			ours := k.ours()
			if len(ours) != 1 || !ours[0].StartedAt.Equal(at(3+92)) {
				t.Fatalf("ours: %d, %+v", len(ours), ours)
			}
		})
	}
}

// The same where another incident of the list closes first, and the page lists
// the one left again.
func TestWhatOursTookOverGoesWhenThePageListsAnotherAgain(t *testing.T) {
	both := world{page: status.Degraded, calls: status.Degraded, ids: 3}
	first := world{page: status.Degraded, calls: status.Degraded, ids: 1}
	none := world{page: status.Operational, calls: status.Degraded}
	again := world{page: status.Degraded, calls: status.Degraded, ids: 1}

	for _, restartAt := range []int{-1, 20, 60} {
		t.Run(fmt.Sprint(restartAt), func(t *testing.T) {
			// Both open; the second goes, then the first; the second closes
			// while the first still waits, which the page then lists again.
			days := slices.Concat(times(3, both), times(5, first), times(7, none), times(90, again), times(12, none))
			k := newKept()

			for i, w := range days {
				if i == restartAt {
					k.restart()
				}

				k.step(w, true, i)
			}

			ours := k.ours()
			if len(ours) != 1 || !ours[0].StartedAt.Equal(at(105)) {
				t.Fatalf("ours: %d, %+v", len(ours), ours)
			}
		})
	}
}
