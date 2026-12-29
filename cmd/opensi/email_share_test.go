package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/notify"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The day's emails, as the weekly job and the alert dispatcher really spend
// them: one Dispatcher and one Digest, wired as the server wires them, over
// one record of what was sent.

type shareStore struct {
	notify.Repo
	account.DigestRepo
	account.NewsletterRepo

	mu      sync.Mutex
	subs    int
	claimed map[uint64]bool
	weekly  []time.Time // sent_at of each weekly email
	alerts  []time.Time // sent_at of each email alert
	capped  int
	next    uint64
}

func (s *shareStore) since(list []time.Time, t time.Time) (n int) {
	for _, at := range list {
		if !at.Before(t) {
			n++
		}
	}

	return n
}

func (s *shareStore) AlertEmailsSince(_ context.Context, t time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.since(s.alerts, t) + s.since(s.weekly, t), nil
}

func (s *shareStore) ProIsFree(context.Context, uint64, []string) (bool, error) { return false, nil }
func (s *shareStore) HumanEmailsSince(context.Context, time.Time) (int, error)  { return 0, nil }

func (s *shareStore) ListEmailsSince(context.Context, time.Time) (int, error) { return 0, nil }

func (s *shareStore) WeeklyEmailsSince(_ context.Context, t time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.since(s.weekly, t), nil
}

func (s *shareStore) MatchingRules(context.Context, uint32, string, uint8) ([]store.RuleMatch, error) {
	return []store.RuleMatch{{RuleID: 1, TeamID: 1, Plan: "pro"}}, nil
}

func (s *shareStore) ChannelsOfTeams(context.Context, []uint64) (map[uint64][]store.AlertChannel, error) {
	return map[uint64][]store.AlertChannel{1: {{ID: 1, TeamID: 1, Kind: account.ChannelEmail, Target: "ops@example.com", Enabled: true}}}, nil
}

func (s *shareStore) InsertDelivery(context.Context, store.Delivery, time.Time) (uint64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.next++

	return s.next, true, nil
}

func (s *shareStore) SaveMessage(context.Context, uint64, uint64, string, time.Time) error {
	return nil
}

func (s *shareStore) DropMessage(context.Context, uint64) error { return nil }

func (s *shareStore) FinishDelivery(_ context.Context, _ uint64, state, _ string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch state {
	case store.DeliverySent:
		s.alerts = append(s.alerts, at)
	case store.DeliveryCapped:
		s.capped++
	}

	return nil
}

func (s *shareStore) DigestRecipients(_ context.Context, _ string, after uint64, limit int) ([]store.DigestRecipient, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []store.DigestRecipient

	for id := after + 1; id <= uint64(s.subs) && len(out) < limit; id++ {
		if !s.claimed[id] {
			out = append(out, store.DigestRecipient{ID: id, Email: fmt.Sprintf("s%03d@example.com", id)})
		}
	}

	return out, nil
}

func (s *shareStore) ClaimDigest(_ context.Context, id uint64, _ string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	won := !s.claimed[id]
	s.claimed[id] = true

	return won, nil
}

func (s *shareStore) ReleaseDigest(_ context.Context, id uint64, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.claimed, id)

	return nil
}

func (s *shareStore) MarkDigestSent(_ context.Context, _ uint64, _ string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.weekly = append(s.weekly, at)

	return nil
}

func (s *shareStore) DigestStatus(context.Context, string) (store.DigestProgress, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return store.DigestProgress{Recipients: s.subs, Claimed: len(s.claimed), Sent: len(s.weekly)}, nil
}

func (s *shareStore) CountDigestFailure(context.Context, string, time.Time) error { return nil }

func (s *shareStore) NoteDigest(context.Context, string, string, time.Time) (bool, error) {
	return true, nil
}

// shareMail takes every alert; a weekly email goes wherever down says.
type shareMail struct {
	mu   sync.Mutex
	down error
	got  map[string]int
}

func (m *shareMail) Send(_ context.Context, msg account.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.down != nil && strings.HasPrefix(msg.To, "s") {
		return m.down
	}

	m.got[msg.To]++

	return nil
}

type shareRig struct {
	now  time.Time
	repo *shareStore
	mail *shareMail
	disp *notify.Dispatcher
	job  *account.Digest
}

// shareMonday is the slot of the default schedule: Monday 09:00 UTC.
var shareMonday = time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)

func newShareRig(subscribers int) *shareRig {
	r := &shareRig{now: shareMonday, repo: &shareStore{subs: subscribers, claimed: map[uint64]bool{}},
		mail: &shareMail{got: map[string]int{}}}
	r.start()

	return r
}

// start is a new process over the same record.
func (r *shareRig) start() {
	clock := func() time.Time { return r.now }
	caps := account.Deps{ResendAPIKey: "re_1", SessionSecret: "s3cret"}.Capabilities()
	news := account.NewNewsletter(r.repo, r.mail, "https://health.example", "s3cret", clock)
	facts := func(from, to time.Time, _ bool) account.DigestFacts { return account.DigestFacts{From: from, To: to} }

	r.disp = notify.NewDispatcher(r.repo, nil, r.mail, notify.Options{BaseURL: "https://health.example", Now: clock})
	r.job = account.NewDigest(r.repo, r.mail, news, caps, "https://health.example", account.DefaultSchedule, facts, clock, nil)
	r.job.Budget = r.disp.TakeWeekly
}

// minutes runs the weekly job once a minute, as the server does.
func (r *shareRig) minutes(t *testing.T, n int) {
	t.Helper()

	for range n {
		r.now = r.now.Add(time.Minute)

		if _, err := r.job.Run(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
	}
}

// alert raises one incident alert and reports whether its email left.
func (r *shareRig) alert() bool {
	before := r.mail.got["ops@example.com"]

	r.disp.HandleIncident(context.Background(), incident.Event{Kind: incident.Opened, At: r.now, Incident: incident.Incident{
		ID: 1, ServiceID: 7, Service: "openai", ServiceName: "OpenAI", Severity: status.Major, Current: status.Major,
		StartedAt: r.now.Add(-time.Minute),
	}})

	return r.mail.got["ops@example.com"] == before+1
}

func TestWeeklySendsThatFailLeaveAlertsTheirEmails(t *testing.T) {
	r := newShareRig(100)
	r.mail.down = errors.New("context deadline exceeded") // it may or may not have gone out

	r.minutes(t, 6*60)

	if !r.alert() {
		t.Fatalf("after six hours of failing weekly sends the alert email was not sent (%d capped)", r.repo.capped)
	}
}

func TestTheWeeklyEmailTakesHalfADayAndAlertsTheRest(t *testing.T) {
	r := newShareRig(100)

	r.minutes(t, 30)

	if got := len(r.repo.weekly); got != notify.DailyEmailCap/2 {
		t.Fatalf("%d weekly emails on Monday, want half of %d", got, notify.DailyEmailCap)
	}

	for i := range notify.DailyEmailCap - notify.DailyEmailCap/2 {
		if !r.alert() {
			t.Fatalf("alert %d of Monday's other half was not sent", i+1)
		}
	}

	if r.alert() {
		t.Fatal("more emails went than the day allows")
	}

	// After 00:00 UTC, still within 24 hours of the slot, the next half.
	r.now = shareMonday.Add(15 * time.Hour)
	r.minutes(t, 30)

	if got := len(r.repo.weekly); got != 2*(notify.DailyEmailCap/2) {
		t.Fatalf("%d weekly emails after two days, want %d", got, 2*(notify.DailyEmailCap/2))
	}

	for to, n := range r.mail.got {
		if strings.HasPrefix(to, "s") && n != 1 {
			t.Errorf("%s got %d weekly emails", to, n)
		}
	}
}

func TestARestartKeepsTheWeeklyShare(t *testing.T) {
	r := newShareRig(100)

	// Thirty went before the restart.
	for i := range 30 {
		r.repo.claimed[uint64(i+1)] = true
		r.repo.weekly = append(r.repo.weekly, shareMonday)
	}

	r.start()
	r.minutes(t, 30)

	if got := len(r.repo.weekly); got != notify.DailyEmailCap/2 {
		t.Fatalf("%d weekly emails today across a restart, want %d", got, notify.DailyEmailCap/2)
	}

	r.start()
	r.minutes(t, 30)

	if got := len(r.repo.weekly); got != notify.DailyEmailCap/2 {
		t.Fatalf("%d weekly emails today after a second restart", got)
	}
}
