package notify

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// unreadRepo fails as many reads of the channels as it is told to.
type unreadRepo struct {
	Repo
	fail *atomic.Int64
}

var errUnread = errors.New("the database does not answer")

func (r unreadRepo) ChannelsOfTeams(ctx context.Context, teams []uint64) (map[uint64][]store.AlertChannel, error) {
	if r.fail.Add(-1) >= 0 {
		return nil, errUnread
	}

	return r.Repo.ChannelsOfTeams(ctx, teams)
}

func (r unreadRepo) EnabledChannels(ctx context.Context, team uint64) ([]store.AlertChannel, error) {
	if r.fail.Add(-1) >= 0 {
		return nil, errUnread
	}

	return r.Repo.EnabledChannels(ctx, team)
}

// I166: channels that can't be read once are read again, when the alerts are
// first claimed and when they are claimed late.
func TestI166AFailedReadOfTheChannelsLosesNoAlert(t *testing.T) {
	// The read of all at once, and then of each team.
	const oneRead = 21

	for _, late := range []bool{false, true} {
		r, resume := stalledRig(t, false)

		var fail atomic.Int64

		r.d.repo = unreadRepo{r.d.repo, &fail}

		if !late {
			resume()
			fail.Store(oneRead)
		}

		r.d.HandleIncident(context.Background(), event(incident.Opened, status.Partial))

		if late {
			fail.Store(oneRead)
			resume()
		}

		settled(t, r.d)

		if last, twice := lastOfEach(r); r.mail.count() != 20 || len(last) != 20 || twice != 0 {
			t.Errorf("late %v: %d sent to %d", late, r.mail.count(), len(last))
		}
	}
}

// I166: an alert claimed late goes to the address as it is by then.
func TestI166ALateClaimGoesToTheAddressAsItIsNow(t *testing.T) {
	r, resume := stalledRig(t, false)

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Partial))

	r.repo.mu.Lock()
	for i := range r.repo.channels {
		if r.repo.channels[i].Target == "f0@example.com" {
			r.repo.channels[i].Target = "moved@example.com"
		}
	}
	r.repo.mu.Unlock()

	resume()
	settled(t, r.d)

	if last, _ := lastOfEach(r); r.mail.count() != 20 || last["moved@example.com"] == "" || last["f0@example.com"] != "" {
		t.Errorf("sent %d: %v", r.mail.count(), last)
	}
}

// I166: an alert that waits for its turn is not sent once its place is paused.
func TestI166AQueuedAlertIsNotSentOnceThePlaceIsPaused(t *testing.T) {
	far := newHeld()
	r := newRig(t)
	r.d.recheck = 0
	r.d.o.HTTP = &http.Client{Transport: far}
	r.team(1, "pro", 7)
	id := r.channel(t, 1, account.ChannelWebhook, "https://live.example/a", "0123456789abcdef")

	far.holding(func(string, string) bool { return true })

	first := r.d.QueueIncident(event(incident.Opened, status.Partial))
	second := r.d.QueueIncident(event(incident.Updated, status.Major))

	go first(context.Background())
	go second(context.Background())

	rows := func() int {
		r.repo.mu.Lock()
		defer r.repo.mu.Unlock()

		return len(r.repo.deliveries)
	}

	for end := time.Now().Add(5 * time.Second); rows() < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d claimed", rows())
		}
	}

	if err := r.repo.PauseAlertChannel(context.Background(), 1, id, true); err != nil {
		t.Fatal(err)
	}

	close(far.release)
	settled(t, r.d)

	if n := len(far.heard()); n != 1 {
		t.Errorf("%d sent: %v", n, far.heard())
	}
}

// I166: a change stored before anything was claimed for it, as by a process
// killed between the two, is told by the next one: to whom heard nothing of it,
// once, and only while it is recent.
func TestI166AStoredChangeNobodyClaimedIsTold(t *testing.T) {
	for name, c := range map[string]struct {
		level  status.Status
		told   bool // the opening was
		ended  bool
		before time.Duration
		want   int
	}{
		"an opening":          {level: status.Partial, before: 3 * time.Minute, want: 2},
		"a worse level":       {level: status.Major, told: true, before: 3 * time.Minute, want: 2},
		"told already":        {level: status.Partial, told: true, before: 3 * time.Minute},
		"stored long ago":     {level: status.Partial, before: time.Hour},
		"told to nobody":      {level: status.Major, told: true, before: 3 * time.Minute},
		"set up afterwards":   {level: status.Partial, before: 3 * time.Minute, want: 1},
		"an end":              {level: status.Partial, told: true, ended: true, before: 3 * time.Minute, want: 2},
		"an end never begun":  {level: status.Partial, ended: true, before: 3 * time.Minute},
		"sent by another key": {level: status.Major, before: 3 * time.Minute},
		"over by its turn":    {level: status.Partial, before: 3 * time.Minute},
	} {
		r := newRig(t)

		var rules []uint64

		for i, to := range []string{"ada@example.com", "bo@example.com"} {
			r.team(uint64(i+1), "pro", 7)
			r.channel(t, uint64(i+1), account.ChannelEmail, to, "")
			rules = append(rules, ruleIDs(r, uint64(i+1))...)
		}

		if name == "set up afterwards" {
			r.repo.newRules = rules[:1]
		}

		if c.told {
			// Told before the change that is looked back on.
			r.d.o.Now = func() time.Time { return t0.Add(-10 * time.Minute) }
			r.d.HandleIncident(context.Background(), event(incident.Opened, status.Partial))
		}

		ev := event(incident.Opened, status.Partial)
		inc := ev.Incident
		inc.StartedAt = t0.Add(-c.before)
		inc.Current, inc.Severity = c.level, c.level
		inc.Detail.OpenedLevel = status.Partial.Slug()

		if c.level != status.Partial {
			inc.Detail.Timeline = append(inc.Detail.Timeline, incident.Entry{At: t0.Add(-c.before), Text: "We now show it as a major outage."})
		}

		if c.ended {
			inc.ResolvedAt, inc.Current = t0.Add(-time.Minute), status.Operational
		}

		if name == "told to nobody" {
			inc.Detail.Unsent = []time.Time{t0.Add(-c.before)}
		}

		if name == "sent by another key" {
			for i, rule := range rules {
				channel := channelID(r, uint64(i+1))
				id, _, _ := r.repo.InsertDelivery(context.Background(), store.Delivery{TeamID: uint64(i + 1), RuleID: rule,
					ChannelID: channel, IncidentID: inc.ID, Event: "updated", DedupeKey: "as an earlier version named it " + string(rune('a'+i))}, t0.Add(-c.before))
				_ = r.repo.FinishDelivery(context.Background(), id, store.DeliverySent, "", t0)
			}
		}

		sent := r.mail.count()

		next := NewDispatcher(r.repo, r.cipher, r.mail, r.d.o)
		next.o.Now = func() time.Time { return t0.Add(2 * time.Minute) }
		next.started = t0.Add(30 * time.Second)

		asked := func(uint64) (incident.Incident, bool) {
			now := inc
			if name == "over by its turn" {
				now.ResolvedAt, now.Current = t0.Add(time.Minute), status.Operational
			}

			return now, true
		}

		next.Missed(context.Background(), []incident.Incident{inc}, asked)
		next.lookedBack.Store(false) // and were it asked again
		next.Missed(context.Background(), []incident.Incident{inc}, asked)

		if got := r.mail.count() - sent; got != c.want {
			t.Errorf("%s: %d sent, want %d: %s", name, got, c.want, r.subjects())
		}
	}
}

// I166: an end is looked for from
// when it was written, and an incident opened again from when it was.
func TestI166TheLastChangeOfAStoredIncident(t *testing.T) {
	d := newRig(t).d
	d.started = t0

	base := event(incident.Opened, status.Partial).Incident
	base.StartedAt, base.Detail.OpenedLevel = t0.Add(-3*time.Hour), status.Partial.Slug()

	recovering := base
	recovering.StartedAt = t0.Add(-time.Minute)
	recovering.Detail.RecoveringSince = t0.Add(-time.Minute)

	// The provider's end is long before we wrote it.
	over := base
	over.ResolvedAt, over.Current = t0.Add(-time.Hour), status.Operational
	over.Detail.Timeline = []incident.Entry{{At: t0.Add(-time.Minute), Tone: incident.ToneOK, Text: "Resolved."}}

	again := base
	again.Detail.ReopenedAt = t0.Add(-2 * time.Minute)

	for name, c := range map[string]struct {
		inc  incident.Incident
		kind incident.EventKind
		at   time.Duration
		ok   bool
	}{
		"recovering":   {recovering, incident.Opened, -time.Minute, true},
		"over":         {over, incident.Resolved, -time.Minute, true},
		"opened again": {again, incident.Updated, -2 * time.Minute, true},
	} {
		kind, at, ok := d.lastChange(&c.inc)
		if ok != c.ok || ok && (kind != c.kind || !at.Equal(t0.Add(c.at))) {
			t.Errorf("%s: %q at %v, %v", name, kind, at.Sub(t0), ok)
		}
	}
}

// I166: a change not yet told waits while its incident is recovering. It is
// told once when the problem is back, and an end is told once, by itself.
func TestI166AMissedChangeWaitsOutARecovery(t *testing.T) {
	for name, c := range map[string]struct {
		level status.Status // its level, where it was opened at a milder one
		ends  bool
	}{
		"back":                 {level: status.Partial},
		"back, level changed":  {level: status.Major},
		"ended":                {level: status.Partial, ends: true},
		"ended, level changed": {level: status.Major, ends: true},
	} {
		r := oneAddress(t)

		inc := event(incident.Opened, status.Partial).Incident
		inc.StartedAt = t0.Add(-time.Minute)
		inc.Current, inc.Severity = c.level, c.level
		inc.Detail.OpenedLevel = status.Partial.Slug()

		if c.level != status.Partial {
			inc.Detail.Timeline = append(inc.Detail.Timeline, incident.Entry{At: inc.StartedAt, Tone: incident.ToneBad, Text: "Worse."})
		}

		recovering := inc
		recovering.Detail.RecoveringSince = t0.Add(time.Minute)
		recovering.Detail.Timeline = append(slices.Clone(inc.Detail.Timeline),
			incident.Entry{At: t0.Add(time.Minute), Tone: incident.ToneInfo, Text: "Recovering."})

		now, clock := recovering, t0.Add(2*time.Minute)
		next := NewDispatcher(r.repo, r.cipher, r.mail, r.d.o)
		next.o.Now = func() time.Time { return clock }
		next.started = t0.Add(30 * time.Second)

		look := func() {
			clock = clock.Add(time.Minute)
			next.Missed(context.Background(), []incident.Incident{now},
				func(uint64) (incident.Incident, bool) { return now, true })
		}

		look()
		look()

		if r.mail.count() != 0 {
			t.Errorf("%s: told while recovering: %v", name, r.subjects())
		}

		now.Detail = recovering.Detail
		if c.ends {
			now.ResolvedAt, now.Current = t0.Add(time.Minute), status.Operational
			next.HandleIncident(context.Background(), incident.Event{Kind: incident.Resolved, At: clock, Incident: now})
		} else {
			now.Detail.RecoveringSince = time.Time{}
		}

		look()
		next.lookedBack.Store(false) // and were it asked again
		look()

		if r.mail.count() != 1 || strings.Contains(strings.ToLower(r.subjects()), "resolved") != c.ends {
			t.Errorf("%s: %v", name, r.subjects())
		}
	}
}

// I166: what was left unsent of an incident waits while it is recovering.
func TestI166NothingIsResumedOfARecoveringIncident(t *testing.T) {
	r := oneAddress(t)
	inc := event(incident.Opened, status.Partial).Incident
	rule, channel := ruleIDs(r, 1)[0], channelID(r, 1)

	if _, _, err := r.repo.InsertDelivery(context.Background(), store.Delivery{TeamID: 1, RuleID: rule, ChannelID: channel,
		IncidentID: inc.ID, Event: "opened", DedupeKey: "left unsent"}, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	r.d.started = t0.Add(-2 * time.Minute)

	for _, recovering := range []bool{true, false} {
		now := inc
		if recovering {
			now.Detail.RecoveringSince = t0.Add(-time.Minute)
		}

		if err := r.d.Resume(context.Background(), func(uint64) (incident.Incident, bool) { return now, true }); err != nil {
			t.Fatal(err)
		}

		if want := map[bool]int{true: 0, false: 1}[recovering]; r.mail.count() != want {
			t.Errorf("recovering %v: %d sent", recovering, r.mail.count())
		}
	}
}

// I166: the last emails of a day are for who pays, and an account that an
// agent opened and that has no subscription is not one. So it is for an alert
// sent as it happens, sent again, in the daily email, and for a test.
func TestI166AnAgentsAccountDoesNotTakeTheEmailsKeptForWhoPays(t *testing.T) {
	for name, c := range map[string]struct {
		plan, status, why string
	}{
		"on Free":         {"free", store.DeliveryDigest, ""},
		"with a free Pro": {"pro", store.DeliveryCapped, store.CappedPaid},
	} {
		r := newRig(t)
		ctx := context.Background()
		r.repo.emailsToday, r.repo.freePros = DailyEmailCap-PaidReserve, map[uint64]bool{2: c.plan == "pro"}
		r.repo.agents = map[uint64]bool{2: true}

		var ch [2]uint64

		for i, plan := range []string{"pro", c.plan} {
			r.team(uint64(i+1), plan, 7)
			ch[i] = r.channel(t, uint64(i+1), account.ChannelEmail, []string{"pays@example.com", "agent@example.com"}[i], "")
		}

		r.d.HandleIncident(ctx, event(incident.Opened, status.Major))

		pays, agent := r.repo.lastOf(ch[0]), r.repo.lastOf(ch[1])
		if pays.status != store.DeliverySent || agent.status != c.status || agent.err != c.why {
			t.Errorf("%s: who pays: %s; the agent's: %s %q", name, pays.status, agent.status, agent.err)
		}

		if c.why != "" {
			if _, err := r.d.Retry(ctx, 2, agent.id); err == nil || err.Error() != c.why {
				t.Errorf("%s: sent again: %v", name, err)
			}
		}

		if _, err := r.d.SendDigests(ctx); err != nil {
			t.Fatal(err)
		}

		places, err := r.repo.EnabledChannels(ctx, 2)
		if err != nil || len(places) != 1 {
			t.Fatalf("%s: %v, %v", name, places, err)
		}

		err = r.d.testChannel(ctx, places[0], account.ParsePlan(c.plan), r.d.attemptGuest)
		if err == nil || r.mail.count() != 1 {
			t.Errorf("%s: a test: %v, %d emails", name, err, r.mail.count())
		}
	}
}
