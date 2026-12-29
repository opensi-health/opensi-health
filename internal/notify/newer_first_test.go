package notify

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// readFirst does something else right after the unsent alerts were read, once.
type readFirst struct {
	*fakeRepo
	then func()
}

func (r *readFirst) Unsent(ctx context.Context, from, before time.Time) ([]store.Unsent, error) {
	rows, err := r.fakeRepo.Unsent(ctx, from, before)

	if then := r.then; then != nil {
		r.then = nil
		then()
	}

	return rows, err
}

// The level changes just as the minute's job takes up what an earlier process
// left: the newer level is told, and the older one not after it.
func TestI166AnOlderLevelIsNotSentAfterANewerOne(t *testing.T) {
	r := newRig(t)
	r.team(1, "pro", 7)
	channel := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	now := t0
	r.d.o.Now = func() time.Time { return now }

	open := event(incident.Opened, status.Partial)

	rules, err := r.repo.MatchingRules(context.Background(), 7, store.RuleStatus, uint8(status.Major))
	if err != nil || len(rules) == 0 {
		t.Fatalf("no rule matches: %v", err)
	}

	rule := rules[len(rules)-1].RuleID
	if _, _, err := r.repo.InsertDelivery(context.Background(), store.Delivery{TeamID: 1, RuleID: rule, ChannelID: channel, IncidentID: open.Incident.ID, Event: "opened",
		DedupeKey: DedupeKey(rule, channel, open.Incident.ID, "opened"), ServiceID: 7, Subject: "OpenAI: Partial outage"}, t0.Add(-5*time.Minute)); err != nil {
		t.Fatal(err)
	}

	r.d.repo = &readFirst{fakeRepo: r.repo, then: func() {
		r.d.HandleIncident(context.Background(), event(incident.Updated, status.Major))
	}}
	now = t0.Add(2 * time.Minute)

	if err := r.d.Resume(context.Background(), func(uint64) (incident.Incident, bool) { return open.Incident, true }); err != nil {
		t.Fatal(err)
	}

	if got := r.subjects(); !strings.Contains(got, "ajor outage") || strings.Contains(got, "artial") {
		t.Errorf("sent %q, want the major outage alone", got)
	}
}

// A level that comes back while an easing is still to be claimed: nobody is
// left with the easing.
func TestI166ALevelThatComesBackReplacesALateClaim(t *testing.T) {
	r, resume := stalledRig(t, false)
	resume()

	s := &server{t: t, r: r, m: incident.NewManager(), d: r.d}
	r.d.lateFirst = 300 * time.Millisecond

	s.see(-1, listed(status.Major, ""))
	s.see(0, listed(status.Major, ""))
	settled(t, r.d)

	log := r.d.repo.(stalledRepo)
	stall := func(on bool) {
		log.mu.Lock()
		*log.stalled = on
		log.mu.Unlock()
	}

	stall(true)
	s.see(3, listed(status.Partial, ""))
	stall(false)
	s.see(4, listed(status.Major, ""))
	settled(t, r.d)

	last, _ := lastOfEach(r)
	if len(last) == 0 {
		t.Fatal("nobody was told")
	}

	for to, subject := range last {
		if levelHeard(subject) != status.Major {
			t.Errorf("%s last heard %q, and the site says a major outage", to, subject)
		}
	}
}
