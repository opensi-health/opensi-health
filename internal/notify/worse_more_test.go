package notify

import (
	"cmp"
	"context"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// listed is a reading of a page that lists the incident, with its mark.
func listed(s status.Status, impact string) incident.Observation {
	o := reading(s)
	o.Listed, o.OfficialImpact = true, impact
	state := map[status.Status]string{status.Degraded: probe.OfficialDegraded, status.Partial: probe.OfficialPartial, status.Major: probe.OfficialMajor}[s]
	o.Notices = []incident.Notice{{Notice: probe.Notice{ID: "a", Title: "API errors", State: state, Started: t0, Impact: impact}}}

	return o
}

// gone is a reading of that page once it no longer lists it.
func gone() incident.Observation {
	o := reading(status.Operational)
	o.Listed = true

	return o
}

func (s *server) see(minute int, o incident.Observation) []incident.Event {
	s.t.Helper()

	evs := s.m.Observe(o, t0.Add(time.Duration(minute)*time.Minute))
	for _, ev := range evs {
		s.inc = ev.Incident

		if !ev.Silent() {
			s.d.HandleIncident(context.Background(), ev)
		}
	}

	return evs
}

func opened(t *testing.T, r *rig, o incident.Observation) *server {
	t.Helper()

	s := &server{t: t, r: r, m: incident.NewManager(), d: r.d}
	s.see(-1, o)
	s.see(0, o)

	return s
}

func (r *rig) subjects() string {
	var out []string
	for _, m := range r.mail.sent {
		out = append(out, m.Subject)
	}

	return strings.Join(out, " | ")
}

// I166: a change of the provider's mark alone sends nothing, and takes no
// key that the return to that level needs.
func TestI166AChangeOfTheMarkSendsNothing(t *testing.T) {
	r := oneAddress(t)
	s := opened(t, r, listed(status.Partial, probe.ImpactMinor))
	s.see(2, listed(status.Partial, probe.ImpactHigher))

	if n := r.mail.count(); n != 1 {
		t.Fatalf("after the mark: %s", r.subjects())
	}

	s.see(5, listed(status.Degraded, probe.ImpactHigher))
	s.see(8, listed(status.Partial, probe.ImpactHigher))

	if n := r.mail.count(); n != 3 || saidBy(t, r.mail.sent[n-1].Subject) != status.Partial {
		t.Errorf("sent: %s", r.subjects())
	}
}

// I166: after a second opening again, a return to a level is still told.
func TestI166AfterTwoOpeningsAgain(t *testing.T) {
	r := oneAddress(t)
	high := func(l status.Status) incident.Observation { return listed(l, probe.ImpactHigher) }
	s := opened(t, r, high(status.Partial))

	minute := 1
	again := func(level status.Status) {
		for range 13 {
			s.see(minute, gone())
			minute++
		}

		s.see(minute, high(level))
		s.see(minute+1, high(level))
		minute += 2
	}

	again(status.Major)
	again(status.Partial)

	if s.inc.Severity != status.Major || len(s.inc.Detail.Periods) != 2 {
		t.Fatalf("%s, %d periods", s.inc.Severity, len(s.inc.Detail.Periods))
	}

	before := r.mail.count()
	s.see(minute, high(status.Degraded))
	s.see(minute+3, high(status.Partial))

	if n := r.mail.count(); n != before+2 || saidBy(t, r.mail.sent[n-1].Subject) != status.Partial {
		t.Errorf("sent: %s", r.subjects())
	}
}

// I166: a page that goes on flipping is told of less and less often, and
// updates leave the day's last emails to incidents that open or end, however
// many follow it.
func TestI166AFlappingPageLeavesTheCap(t *testing.T) {
	for _, followers := range []int{5, 20} {
		r := newRig(t)

		for i := range followers {
			team := uint64(i + 1)
			r.team(team, "pro", 7)
			r.channel(t, team, account.ChannelEmail, "f"+strconv.Itoa(i)+"@example.com", "")
		}

		r.team(99, "pro", 8)
		r.channel(t, 99, account.ChannelEmail, "other@example.com", "")

		s := opened(t, r, reading(status.Partial))

		for minute := 5; minute <= 20*60; minute += 5 {
			level := status.Partial
			if minute%10 == 5 {
				level = status.Degraded
			}

			s.at(minute, level)
		}

		var worse, milder, kept int

		for _, d := range r.repo.deliveries {
			switch {
			case d.status == store.DeliveryCapped && d.err == store.CappedKept:
				kept++
			case d.status != store.DeliverySent:
				t.Errorf("%d followers: %s %s: %q", followers, d.Subject, d.status, d.err)
			case strings.HasSuffix(d.Subject, "now a partial outage"):
				worse++
			case strings.HasSuffix(d.Subject, "now degraded"):
				milder++
			}
		}

		// An easing is emailed below 70-35, a return below 70-20.
		if used := r.mail.count(); used > DailyEmailCap-20 || kept == 0 || milder > DailyEmailCap-35 || worse == 0 {
			t.Errorf("%d followers: %d emails, %d easings and %d returns sent, %d kept", followers, used, milder, worse, kept)
		}

		before := r.mail.count()

		for _, kind := range []incident.EventKind{incident.Opened, incident.Resolved} {
			ev := event(kind, status.Major)
			ev.Incident.ServiceID, ev.Incident.ID = 8, 77
			r.d.HandleIncident(context.Background(), ev)
		}

		if got := r.mail.count() - before; got != 2 {
			t.Errorf("%d followers: the other team got %d emails, want its opening and its end", followers, got)
		}
	}
}

// I166: openings may use the whole cap, as before.
func TestI166OpeningsUseTheWholeCap(t *testing.T) {
	r := oneAddress(t)

	for id := range uint64(DailyEmailCap + 5) {
		ev := event(incident.Opened, status.Major)
		ev.Incident.ID = id + 1
		r.d.HandleIncident(context.Background(), ev)
	}

	capped := 0

	for _, d := range r.repo.deliveries {
		if d.status == store.DeliveryCapped && d.err == capReached {
			capped++
		}
	}

	if r.mail.count() != DailyEmailCap || capped != 5 {
		t.Fatalf("%d emails and %d capped, want %d and 5", r.mail.count(), capped, DailyEmailCap)
	}
}

// I166: what each use of the day's emails leaves to the others.
func TestI166TheLimitsOfTheDay(t *testing.T) {
	for _, c := range []struct {
		use   mailUse
		limit int
		sends int
	}{
		{forPaid, 70, 70}, {forWorse, 70, 50}, {forMilder, 70, 35}, {forFree, 70, 55}, {forCode, 70, 27},
		{forWorse, 30, 15}, {forMilder, 30, 15}, {forFree, 30, 23},
	} {
		b := &emailBudget{}
		for b.room(c.use, c.limit) {
			b.used++
		}

		if b.used != c.sends {
			t.Errorf("use %d of %d: %d, want %d", c.use, c.limit, b.used, c.sends)
		}
	}
}

// I166: a team that adds its alert while an easing is held back hears the
// milder level, then every return to a worse one, and no level twice. Those
// who had their alert before hear what they would have without it.
func TestI166ALateTeamHearsTheReturn(t *testing.T) {
	const zd, zp, zm = status.Degraded, status.Partial, status.Major

	for _, c := range []struct {
		name  string
		after []status.Status // read after the other team has added its alert
		late  []status.Status // what it hears, its first message first
		early int             // emails to the team that was there from the start
	}{
		{"back to the level told last", []status.Status{zm}, []status.Status{zd, zm}, 3},
		{"back part of the way", []status.Status{zp}, []status.Status{zd, zp}, 4},
		{"part of the way, then all of it", []status.Status{zp, zd, zp, zm}, []status.Status{zd, zp, zm}, 5},
	} {
		r := newGuestRig(t)
		r.team(1, "pro", 7)
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
		first := r.connect(t, account.GuestInput{URL: hookN(1)})

		s := opened(t, r.rig, reading(zm))
		s.at(3, zd)
		s.at(6, zm)
		s.at(9, zd) // held: both were told of this easing just now

		r.team(2, "pro", 7)
		r.channel(t, 2, account.ChannelEmail, "new@example.com", "")
		s.d.HandleOngoing(context.Background(), 2, s.inc)

		guest := r.connect(t, account.GuestInput{URL: hookN(2)})
		late := r.repo.made[account.HashToken(guest)].TeamID
		s.d.HandleOngoing(context.Background(), late, s.inc)

		for i, level := range c.after {
			s.at(12+3*i, level)
		}

		var heard, early []status.Status

		for _, m := range r.mail.sent {
			level := saidBy(t, strings.TrimSuffix(m.Subject, ", already in progress"))
			if m.To == "new@example.com" {
				heard = append(heard, level)
			} else {
				early = append(early, level)
			}
		}

		ds := slices.SortedFunc(maps.Values(r.repo.deliveries), func(a, b *delivery) int { return cmp.Compare(a.id, b.id) })
		sent := map[uint64][]status.Status{}

		for _, d := range ds {
			sent[d.TeamID] = append(sent[d.TeamID], levelHeard(d.Subject))
		}

		if !slices.Equal(heard, c.late) || len(early) != c.early {
			t.Errorf("%s: the late team heard %v, want %v; the first one %v", c.name, heard, c.late, early)
		}

		if was := sent[r.repo.made[account.HashToken(first)].TeamID]; !slices.Equal(was, sent[1]) {
			t.Errorf("%s: the guest that was there heard %v, the team %v", c.name, was, sent[1])
		}

		if !slices.Equal(sent[late], c.late) {
			t.Errorf("%s: the late guest heard %v, want %v; all %v", c.name, sent[late], c.late, sent)
		}
	}
}

// I166: the incident is stored once its alerts are claimed.
func TestI166TheIncidentIsKeptWithItsAlerts(t *testing.T) {
	r := oneAddress(t)

	var kept []int

	r.d.o.Keep = func(_ context.Context, id uint64) error {
		r.repo.mu.Lock()
		defer r.repo.mu.Unlock()

		kept = append(kept, len(r.repo.deliveries))

		return nil
	}

	s := opened(t, r, reading(status.Partial))
	s.see(3, reading(status.Degraded))
	s.see(6, reading(status.Partial))
	s.see(9, reading(status.Degraded)) // held, and kept: a team that adds its alert now hears it

	if !slices.Equal(kept, []int{1, 2, 3, 3}) {
		t.Errorf("kept with %v deliveries claimed", kept)
	}
}

// I166: over random readings, with the mark changing, the incident opened
// again and again, a server stopped with only part of it saved, and two
// servers reading the same: nobody is left with a milder level than the real
// one, and no change that is news loses its alert to a key already used.
func TestI166NeverMilderWhatEverHappens(t *testing.T) {
	levels := []status.Status{status.Degraded, status.Partial, status.Major}

	for seed := range 500 {
		rnd := rand.New(rand.NewPCG(uint64(seed), 7))
		marks, reopens, crashes, two := seed%2 == 0, seed%3 == 0, seed%5 == 1, seed%5 == 2
		impact := probe.ImpactHigher

		if marks {
			impact = probe.ImpactMinor
		}

		r := oneAddress(t)
		now := levels[rnd.IntN(3)]

		var (
			servers []*server
			saved   incident.Incident // the row
		)

		// keeping makes a server save the row when its alerts are claimed.
		keeping := func(s *server) *server {
			s.d.o.Keep = func(context.Context, uint64) error { saved = stored(t, s.inc); return nil }

			return s
		}
		from := func(row incident.Incident) *server {
			s := &server{t: t, r: r, m: incident.NewManager(), d: dispatcherOn(r), inc: row}
			s.m.Restore([]incident.Incident{row})

			return keeping(s)
		}

		first := keeping(&server{t: t, r: r, m: incident.NewManager(), d: dispatcherOn(r)})
		first.see(-1, listed(now, impact))
		first.see(0, listed(now, impact))

		servers = []*server{first}
		if two {
			servers = append(servers, from(saved))
		}

		told, minute := map[string]status.Status{"ada@example.com": now}, 0
		joins := rnd.IntN(50) // when another team adds its alert

		var log []string

		follow := func(before int) {
			sent := map[string]int{}

			for _, m := range r.mail.sent[before:] {
				sent[m.To]++

				if strings.HasPrefix(m.Subject, "Resolved") {
					delete(told, m.To)

					continue
				}

				level := saidBy(t, strings.TrimSuffix(m.Subject, ", already in progress"))
				if level == told[m.To] {
					t.Fatalf("seed %d, minute %d: %s told %s twice: %v", seed, minute, m.To, level, log)
				}

				told[m.To] = level
			}

			for to, n := range sent {
				if n > 1 {
					t.Fatalf("seed %d, minute %d: %d emails to %s at once: %v", seed, minute, n, to, log)
				}
			}
		}

		// read gives every server one reading, and follows what was sent.
		read := func(o incident.Observation) {
			before := r.mail.count()

			for _, s := range servers {
				s.see(minute, o)
			}

			follow(before)
		}

		// follow takes in what was sent since there were before emails.
		for step := range 50 {
			if step == joins {
				before := r.mail.count()
				r.team(2, "pro", 7)
				r.channel(t, 2, account.ChannelEmail, "new@example.com", "")
				servers[0].d.HandleOngoing(context.Background(), 2, servers[0].inc)
				follow(before)
			}

			minute += 1 + rnd.IntN([]int{4, 12, 45}[rnd.IntN(3)])
			now = levels[rnd.IntN(3)]

			if marks && rnd.IntN(10) == 0 {
				impact = probe.ImpactHigher
			}

			switch {
			case reopens && rnd.IntN(8) == 0:
				for range 13 {
					read(gone())
					minute++
				}

				read(listed(now, impact))
				minute++
				read(listed(now, impact))
			case rnd.IntN(4) == 0:
				// What no alert saved since the last flush is lost.
				if crashes {
					servers = []*server{from(saved)}
				} else {
					servers[0] = from(stored(t, servers[0].inc))
				}

				read(listed(now, impact))
			default:
				read(listed(now, impact))
			}

			// The flush of a minute, which a crash may come before.
			if !crashes || rnd.IntN(2) == 0 {
				saved = stored(t, servers[0].inc)
			}

			log = append(log, strconv.Itoa(minute)+":"+now.Slug()+"/"+told["ada@example.com"].Slug()+"/"+told["new@example.com"].Slug())

			for to, level := range told {
				if level < now {
					t.Fatalf("seed %d, minute %d: %s left with %s while it is %s: %v", seed, minute, to, level, now, log)
				}
			}
		}
	}
}

// I166: what an alert's subject says of the level is read back from it.
func TestI166TheLevelASubjectSays(t *testing.T) {
	for _, level := range []status.Status{status.Degraded, status.Partial, status.Major} {
		for _, kind := range []incident.EventKind{incident.Opened, incident.Updated, Ongoing, incident.Resolved} {
			msg, err := incidentMessage(event(kind, level), "https://health.example/incidents/1", "https://health.example", t0)
			if err != nil {
				t.Fatal(err)
			}

			want := level
			if kind == incident.Resolved {
				want = status.NoData
			}

			if got := levelHeard(msg.Subject); got != want {
				t.Errorf("%q says %v, want %v", msg.Subject, got, want)
			}
		}
	}
}
