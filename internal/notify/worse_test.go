package notify

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// server is one server: the incident manager, the dispatcher on the shared
// rows, and the incident as that server last had it.
type server struct {
	t   *testing.T
	r   *rig
	m   *incident.Manager
	d   *Dispatcher
	inc incident.Incident
}

func reading(s status.Status) incident.Observation {
	return incident.Observation{
		ServiceID: 7, Service: "openai", Name: "OpenAI", Status: s, Fresh: true,
		Source: incident.SourceOfficial, OfficialBad: s.Bad(),
	}
}

func dispatcherOn(r *rig) *Dispatcher {
	return NewDispatcher(r.repo, r.cipher, r.mail, Options{
		BaseURL: "https://health.example/", Now: func() time.Time { return t0 }, HTTP: &http.Client{Timeout: time.Second},
		Backoff: time.Millisecond,
	})
}

func oneAddress(t *testing.T) *rig {
	t.Helper()

	r := newRig(t)
	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	return r
}

// at is one reading at a minute after t0.
func (s *server) at(minute int, level status.Status) []incident.Event {
	s.t.Helper()

	evs := s.m.Observe(reading(level), t0.Add(time.Duration(minute)*time.Minute))
	for _, ev := range evs {
		s.inc = ev.Incident

		if !ev.Silent() {
			s.d.HandleIncident(context.Background(), ev)
		}
	}

	return evs
}

// open starts a server and an incident at a level, told in one email.
func open(t *testing.T, r *rig, level status.Status) *server {
	t.Helper()

	s := &server{t: t, r: r, m: incident.NewManager(), d: r.d}
	s.at(-1, level)
	s.at(0, level)

	if r.mail.count() != 1 {
		t.Fatalf("%d emails about the opening", r.mail.count())
	}

	return s
}

// stored is the incident as it comes back from the database.
func stored(t *testing.T, inc incident.Incident) incident.Incident {
	t.Helper()

	b, err := json.Marshal(inc.KeepLevel())
	if err != nil {
		t.Fatal(err)
	}

	inc.Current, inc.Detail = 0, incident.Detail{}
	if err := json.Unmarshal(b, &inc.Detail); err != nil {
		t.Fatal(err)
	}

	inc.ReadLevel()

	return inc
}

// restarted is a server started on what s has stored.
func (s *server) restarted() *server {
	s.t.Helper()

	n := &server{t: s.t, r: s.r, m: incident.NewManager(), d: dispatcherOn(s.r), inc: stored(s.t, s.inc)}
	n.m.Restore([]incident.Incident{n.inc})

	return n
}

type step struct {
	minute int
	level  status.Status
	emails int // in all, after it
}

// I166 in docs/INVARIANTS.md: each time an incident gets worse, and each
// easing not told lately, is told once, wherever the server restarts.
func TestI166EveryStepIsToldAcrossRestarts(t *testing.T) {
	const d, p, m = status.Degraded, status.Partial, status.Major

	for name, c := range map[string]struct {
		opened status.Status
		steps  []step
	}{
		"back to the opening level":   {p, []step{{3, d, 2}, {6, p, 3}}},
		"back to a level told, later": {d, []step{{3, p, 2}, {6, d, 3}, {9, p, 4}}},
		"a flip, then held":           {p, []step{{3, d, 2}, {6, p, 3}, {9, d, 3}, {12, p, 3}, {15, d, 3}, {34, p, 3}, {40, d, 4}, {43, p, 5}}},
		"worse while held":            {p, []step{{3, d, 2}, {6, p, 3}, {9, d, 3}, {12, m, 4}, {15, p, 5}, {18, m, 6}, {21, p, 6}}},
		"major twice":                 {m, []step{{3, p, 2}, {6, m, 3}, {9, p, 3}, {12, m, 3}, {40, p, 4}, {43, m, 5}}},
		"a partial outage twice":      {p, []step{{3, m, 2}, {6, p, 3}, {9, m, 4}, {12, p, 4}, {40, d, 5}, {43, m, 6}}},
	} {
		// restart before this step; -1 is never, len(c.steps) before every one.
		for restart := -1; restart <= len(c.steps); restart++ {
			t.Run(name+" restart "+strconv.Itoa(restart), func(t *testing.T) {
				r := oneAddress(t)
				s := open(t, r, c.opened)

				for i, st := range c.steps {
					if restart == i || restart == len(c.steps) {
						s = s.restarted()
					}

					evs := s.at(st.minute, st.level)

					// The same event again, as a second try would give it.
					for _, ev := range evs {
						dispatcherOn(r).HandleIncident(context.Background(), ev)
					}

					// And after a restart that lost nothing.
					s = s.restarted()
					s.at(st.minute+1, st.level)

					if got := r.mail.count(); got != st.emails {
						t.Fatalf("after step %d (%s): %d emails, want %d", i, st.level, got, st.emails)
					}
				}
			})
		}
	}
}

// I166: a page that flips every few minutes costs two alerts in a half hour.
func TestI166FlappingIsToldOnceAHalfHour(t *testing.T) {
	r := oneAddress(t)
	s := open(t, r, status.Partial)

	for minute := 3; minute <= 120; minute += 3 {
		level := status.Partial
		if minute%6 == 3 {
			level = status.Degraded
		}

		s = s.restarted()
		s.at(minute, level)

		// Degraded at 3, then 30 minutes later, then an hour after that;
		// partial again 3 minutes after each.
		want := 1
		for _, told := range []int{3, 6, 33, 36, 93, 96} {
			if minute >= told {
				want++
			}
		}

		if got := r.mail.count(); got != want {
			t.Fatalf("minute %d: %d emails, want %d", minute, got, want)
		}
	}
}

// saidBy is the level an email about an incident gives.
func saidBy(t *testing.T, subject string) status.Status {
	t.Helper()

	for _, s := range []status.Status{status.Degraded, status.Partial, status.Major} {
		if strings.HasSuffix(subject, ": "+s.Label()) || strings.HasSuffix(subject, ": now "+s.Shown()) {
			return s
		}
	}

	t.Fatalf("no level in %q", subject)

	return 0
}

// I166: over random changes, at random times, with restarts: the last level
// told is never milder than the real one, a level worse than it is told at
// once, and nothing is told twice. Of the alerts that reach no new worst, any
// half hour holds at most one easing to each level; so at most 3 alerts where
// the page flips between two levels, and 7 where it moves among all three.
func TestI166NeverLeftWithAMilderLevel(t *testing.T) {
	type alert struct {
		minute int
		easing status.Status // 0 for a worsening
	}

	for seed := range 400 {
		rnd := rand.New(rand.NewPCG(uint64(seed), 166))
		levels := []status.Status{status.Degraded, status.Partial, status.Major}
		most := 7

		if seed%2 == 0 {
			drop := rnd.IntN(3)
			levels, most = slices.Delete(levels, drop, drop+1), 3
		}

		now := levels[rnd.IntN(len(levels))]
		r := oneAddress(t)
		s := open(t, r, now)
		// As stored by the version before, which kept no opening level: it
		// may then tell an easing once more, and never less.
		old := seed%5 == 0
		if old {
			s.inc.Detail.OpenedLevel = ""
			s = s.restarted()
		}
		told, worst, minute := now, now, 0

		var alerts []alert

		for range 60 {
			minute += 1 + rnd.IntN([]int{4, 12, 45}[rnd.IntN(3)])
			level := levels[rnd.IntN(len(levels))]

			if rnd.IntN(3) == 0 {
				s = s.restarted()
			}

			before := r.mail.count()

			for _, ev := range s.at(minute, level) {
				dispatcherOn(r).HandleIncident(context.Background(), ev) // a second try
			}

			sent := r.mail.count() - before

			switch {
			case sent > 1, sent == 1 && level == now, sent == 0 && level > told:
				t.Fatalf("seed %d, minute %d: %s to %s, told %s: %d emails", seed, minute, now, level, told, sent)
			case sent == 1:
				subject := r.mail.sent[len(r.mail.sent)-1].Subject
				if saidBy(t, subject) != level || level == told {
					t.Fatalf("seed %d, minute %d: told %s, at %s, sent %q", seed, minute, told, level, subject)
				}

				if level <= worst {
					a := alert{minute: minute}
					if level < told {
						a.easing = level
					}

					alerts = append(alerts, a)
				}

				told = level
			}

			now, worst = level, max(worst, level)

			if told < now {
				t.Fatalf("seed %d, minute %d: left with %s while it is %s", seed, minute, told, now)
			}
		}

		for i, from := range alerts {
			if old {
				break
			}

			var easings [status.Major + 1]int

			count := 0

			for _, a := range alerts[i:] {
				if a.minute-from.minute >= 30 {
					break
				}

				count++

				if a.easing != 0 {
					if easings[a.easing]++; easings[a.easing] > 1 {
						t.Fatalf("seed %d, from minute %d: two easings to %s in a half hour", seed, from.minute, a.easing)
					}
				}
			}

			if count > most {
				t.Fatalf("seed %d, from minute %d: %d alerts in a half hour", seed, from.minute, count)
			}
		}
	}
}

// I166: what was stored under the key of the version before is not sent again,
// with or without the level the incident opened at.
func TestI166AnAlertStoredBeforeIsNotSentAgain(t *testing.T) {
	ctx := context.Background()
	r := oneAddress(t)
	s := open(t, r, status.Major)
	evs := s.at(3, status.Partial)

	if len(evs) != 1 || r.mail.count() != 2 {
		t.Fatalf("%d events, %d emails", len(evs), r.mail.count())
	}

	// The key as the version before made it.
	old := DedupeKey(r.repo.rules[0].ID, r.repo.channels[0].ID, s.inc.ID, "updated", "4", "3")
	if r.repo.deliveries[old] == nil {
		t.Fatal("the first alert of a step has another key than before")
	}

	before := evs[0]
	before.Incident = stored(t, before.Incident)
	before.Incident.Detail.OpenedLevel = ""
	dispatcherOn(r).HandleIncident(ctx, before)

	if r.mail.count() != 2 {
		t.Fatalf("sent again after the upgrade: %d emails", r.mail.count())
	}

	// And the incident goes on as one of this version does.
	s.inc.Detail.OpenedLevel = ""
	s = s.restarted()

	for i, st := range []step{{6, status.Major, 3}, {9, status.Partial, 4}, {12, status.Major, 5}, {15, status.Partial, 5}, {18, status.Major, 5}, {50, status.Partial, 6}} {
		s.at(st.minute, st.level)

		if got := r.mail.count(); got != st.emails {
			t.Fatalf("step %d: %d emails, want %d", i, got, st.emails)
		}
	}
}

// I166: two servers that read one change tell it once, also where they read it
// on either side of the half hour.
func TestI166TwoServersTellAChangeOnce(t *testing.T) {
	const d, p = status.Degraded, status.Partial

	for name, c := range map[string]struct {
		opened        status.Status
		before        []status.Status // at minutes 3 and 6
		first, second int
		level         status.Status
	}{
		"worse, a minute apart":     {d, []status.Status{p, d}, 20, 21, p},
		"the later one reads first": {d, []status.Status{p, d}, 21, 20, p},
		"eased about the half hour": {p, []status.Status{d, p}, 32, 34, d},
		"eased, after it":           {p, []status.Status{d, p}, 50, 51, d},
	} {
		t.Run(name, func(t *testing.T) {
			r := oneAddress(t)
			s := open(t, r, c.opened)
			s.at(3, c.before[0])
			s.at(6, c.before[1])

			one, two := s.restarted(), s.restarted()
			one.at(c.first, c.level)
			two.at(c.second, c.level)

			if got := r.mail.count(); got != 4 {
				t.Errorf("%d emails, want 4", got)
			}
		})
	}
}
