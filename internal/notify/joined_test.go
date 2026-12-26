package notify

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/store"
)

// mailbox is a mail service that answers each send as told.
type mailbox struct {
	mu     sync.Mutex
	took   []account.Message
	answer func(m account.Message) error
}

func (m *mailbox) Send(_ context.Context, msg account.Message) error {
	var err error
	if m.answer != nil {
		err = m.answer(msg)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err == nil {
		m.took = append(m.took, msg)
	}

	return err
}

func (m *mailbox) to(address string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []string

	for _, x := range m.took {
		if x.To == address {
			out = append(out, x.Subject)
		}
	}

	return out
}

func outage(e myservices.Event, minute int) []myservices.Alert {
	a := serviceAlert(e, 5, t0.Add(time.Duration(minute)*time.Minute))
	a.Plan = "pro"

	return []myservices.Alert{a}
}

func TestTheNextFailureDoesNotOvertakeAnEndOnItsWay(t *testing.T) {
	for _, n := range []int{1, 2} {
		r := newRig(t)
		m := &mailbox{}
		sending := make(chan struct{})
		tried := 0
		m.answer = func(msg account.Message) error {
			if !strings.HasPrefix(msg.Subject, "Recovered") {
				return nil
			}

			if tried++; tried == 1 {
				close(sending)

				return &account.Refused{Status: 503}
			}

			return nil
		}
		r.d.mail = m
		r.d.o.Backoff, r.d.o.JoinWithin = 200*time.Millisecond, 10*time.Millisecond
		r.team(1, "pro")
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

		ctx := context.Background()
		_ = r.d.HandleServices(ctx, outage(myservices.Failing, 0))
		_ = r.d.HandleServices(ctx, outage(myservices.Recovered, 0))
		<-sending

		next := outage(myservices.Failing, 12)
		if n == 2 {
			other := serviceAlert(myservices.Failing, 6, t0)
			other.Plan = "pro"
			next = append(next, other)
		}

		// One that cannot wait any longer is told again, and not mailed.
		short, stop := context.WithTimeout(ctx, 20*time.Millisecond)

		var untold *myservices.Untold
		if err := r.d.HandleServices(short, next); !errors.As(err, &untold) ||
			!errors.Is(err, context.DeadlineExceeded) || untold.Alerts[0] != next[0] {
			t.Errorf("%d: with no time to wait: %v", n, err)
		}

		stop()

		if err := r.d.HandleServices(ctx, next); err != nil {
			t.Fatal(err)
		}

		r.d.TellEnds(ctx)

		got := m.to("ada@example.com")
		last, recovered := got[len(got)-1], slices.IndexFunc(got, func(s string) bool { return strings.HasPrefix(s, "Recovered") })

		if recovered < 0 || strings.HasPrefix(last, "Recovered") {
			t.Errorf("%d: mailed %q", n, got)
		}
	}
}

// An address that will never take the mail, or whose person left, does not
// stop an outage that comes back from being one email for the others.
func TestAnAddressThatCannotBeReachedDoesNotBreakTheJoining(t *testing.T) {
	for _, why := range []string{"refused", "left"} {
		r := newRig(t)
		m := &mailbox{answer: func(msg account.Message) error {
			if msg.To == "bad@example.com" {
				return &account.Refused{Status: 422}
			}

			return nil
		}}
		r.d.mail = m
		r.team(1, "pro", 7)
		bad := r.channel(t, 1, account.ChannelEmail, "bad@example.com", "")
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
		r.repo.setLeft(bad, why == "left")

		ctx := context.Background()

		for i := range 6 {
			_ = r.d.HandleServices(ctx, outage(myservices.Failing, 5*i))
			_ = r.d.HandleServices(ctx, outage(myservices.Recovered, 5*i))
		}

		r.d.TellEnds(ctx)

		if got := m.to("ada@example.com"); len(got) != 2 {
			t.Errorf("%s: mailed %q", why, got)
		}
	}
}

// The record of a former member says nothing of whether the end was sent.
func TestAFormerMembersRecordDoesNotCountAsAnEndSent(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.team(1, "pro", 7)
	gone := r.channel(t, 1, account.ChannelEmail, "gone@example.com", "")
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.repo.setLeft(gone, true)
	_ = r.d.HandleServices(ctx, outage(myservices.Failing, 0))

	r.mail.fail = errors.New("down")
	a := outage(myservices.Recovered, 0)[0]
	_, _, _ = r.d.sendService(ctx, a, a.Since, 1, onlyEmail)

	if got := r.d.endStatus(ctx, a); got != store.DeliveryFailed {
		t.Errorf("the end is %q", got)
	}
}

func TestAChannelWhosePersonLeftIsNotTriedAgain(t *testing.T) {
	ctx := context.Background()

	for _, n := range []int{1, 3} {
		r := newRig(t)
		r.team(1, "pro", 7)
		gone := r.channel(t, 1, account.ChannelEmail, "gone@example.com", "")
		r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
		r.channel(t, 1, account.ChannelEmail, "bea@example.com", "")

		now := t0
		r.d.o.Now = func() time.Time { return now }

		m := &mailbox{answer: func(msg account.Message) error {
			if msg.To != "bea@example.com" {
				return &account.Refused{Status: 503}
			}

			return nil
		}}
		r.d.mail = m
		alerts := many(n, myservices.Failing)

		// Their email failed while they were in the team.
		_ = r.d.HandleServices(ctx, alerts)
		r.repo.setLeft(gone, true)
		m.answer = nil
		now = now.Add(5 * time.Minute)

		for range 2 {
			if err := r.d.HandleServices(ctx, alerts); err != nil {
				t.Errorf("%d: %v", n, err)
			}

			now = now.Add(time.Hour)
		}

		if d := r.repo.lastOf(gone); d.status != store.DeliveryLeft {
			t.Errorf("%d: recorded as %q", n, d.status)
		}

		if len(m.to("gone@example.com")) != 0 || len(m.to("ada@example.com")) != 1 || len(m.to("bea@example.com")) != 1 {
			t.Errorf("%d: took %v", n, m.took)
		}
	}
}

func TestSendingAgainByHandIsOneMoreEmail(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.team(1, "pro", 7)
	ada := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	now := t0
	r.d.o.Now = func() time.Time { return now }

	m := &mailbox{answer: func(account.Message) error { return &account.Refused{Status: 503} }}
	r.d.mail = m
	alerts := outage(myservices.Failing, 0)
	_ = r.d.HandleServices(ctx, alerts)
	now = now.Add(5 * time.Minute)

	// The automatic retry comes due while the person's send is on its way.
	asked := false
	m.answer = func(account.Message) error {
		if !asked {
			asked = true
			_ = r.d.HandleServices(ctx, alerts)
		}

		return nil
	}

	if _, err := r.d.Retry(ctx, 1, r.repo.lastOf(ada).id); err != nil {
		t.Fatal(err)
	}

	now = now.Add(time.Hour)

	if err := r.d.HandleServices(ctx, alerts); err != nil {
		t.Error(err)
	}

	if len(m.took) != 1 || m.took[0].Key != "" || !strings.HasPrefix(m.took[0].Subject, "Sent again: ") {
		t.Errorf("took %d, the first %q with key %q", len(m.took), m.took[0].Subject, m.took[0].Key)
	}
}

func TestNoTextIsKeptOfWhatAnotherTryDelivered(t *testing.T) {
	ctx := context.Background()

	for _, n := range []int{1, 3} {
		for _, restart := range []bool{false, true} {
			r := newRig(t)
			r.team(1, "pro", 7)
			r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

			now := t0
			r.d.o.Now = func() time.Time { return now }

			r.mail.fail = &account.Refused{Status: 503}
			_ = r.d.HandleServices(ctx, many(n, myservices.Failing))

			if r.repo.kept() != n {
				t.Fatalf("%d: %d texts kept", n, r.repo.kept())
			}

			if restart {
				r.d = NewDispatcher(r.repo, r.cipher, r.mail, r.d.o)
			}

			r.mail.fail = nil
			now = now.Add(5 * time.Minute)

			if err := r.d.HandleServices(ctx, many(n, myservices.Failing)); err != nil {
				t.Fatal(err)
			}

			if got := r.repo.kept(); got != 0 {
				t.Errorf("%d alerts, restart %v: %d texts are still kept", n, restart, got)
			}
		}
	}
}

// atRead runs something the first time the delivery log is read for a key.
type atRead struct {
	Repo
	key  string
	once sync.Once
	run  func()
}

func (r *atRead) DeliveryStatus(ctx context.Context, key string) (string, error) {
	if key == r.key {
		r.once.Do(r.run)
	}

	return r.Repo.DeliveryStatus(ctx, key)
}

// The email about an end leaves while the next failure is being looked at,
// and is still on its way after that. It must not come after that failure.
func TestAnEndThatLeavesWhileTheNextFailureIsLookedAt(t *testing.T) {
	for _, refused := range []bool{false, true} {
		r := newRig(t)
		r.team(1, "pro")
		ada := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

		var (
			first sync.Once
			after atomic.Bool
		)

		left := make(chan struct{})
		m := &mailbox{answer: func(x account.Message) error {
			if !strings.HasPrefix(x.Subject, "Recovered") {
				return nil
			}

			first.Do(func() {
				close(left)
				time.Sleep(100 * time.Millisecond)
			})

			if refused && !after.Load() {
				return &account.Refused{Status: 503}
			}

			return nil
		}}
		r.d.mail = m
		ctx := t.Context()

		_ = r.d.HandleServices(ctx, outage(myservices.Failing, 0))
		_ = r.d.HandleServices(ctx, outage(myservices.Recovered, 0))

		var sent sync.WaitGroup

		r.d.repo = &atRead{Repo: r.d.repo, key: serviceKey(ada, outage(myservices.Recovered, 0)[0], ServiceRecovered), run: func() {
			sent.Go(func() { r.d.TellEnds(ctx) })
			<-left
		}}

		_ = r.d.HandleServices(ctx, outage(myservices.Failing, 12))

		sent.Wait()
		after.Store(true)
		r.d.TellEnds(ctx)

		got := m.to("ada@example.com")
		if len(got) == 0 || strings.HasPrefix(got[len(got)-1], "Recovered") {
			t.Errorf("refused %v: the service is down and the last email is an end: %q", refused, got)
		}
	}
}

// An email sent again by hand does not say which one of that day it was.
func TestSentAgainByHandWithoutTheDaysCount(t *testing.T) {
	r := newRig(t)
	r.team(1, "pro", 7)
	ada := r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	m := &mailbox{}
	r.d.mail = m

	limit := account.LimitsFor("pro").OwnEmails
	for i := range limit {
		if i == limit-1 {
			m.answer = func(account.Message) error { return &account.Refused{Status: 422} }
		}

		a := serviceAlert(myservices.Failing, uint64(100+i), t0)
		a.Plan = "pro"
		_ = r.d.HandleServices(t.Context(), []myservices.Alert{a})
	}

	m.answer = nil

	if _, err := r.d.Retry(t.Context(), 1, r.repo.lastOf(ada).id); err != nil {
		t.Fatal(err)
	}

	if text := m.took[len(m.took)-1].Text; !strings.Contains(text, "Sent again") || strings.Contains(text, "last of today") {
		t.Errorf("sent again: %s", text)
	}
}
