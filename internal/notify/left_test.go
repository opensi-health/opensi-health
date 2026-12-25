package notify

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// setLeft says whether the address of a channel belongs to someone who has
// left the team, as the store reads it.
func (f *fakeRepo) setLeft(id uint64, left bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for i := range f.channels {
		if f.channels[i].ID == id {
			f.channels[i].Left = left
		}
	}
}

func (r *rig) mailedTo() []string {
	out := []string{}
	for _, m := range r.mail.sent {
		out = append(out, m.To)
	}

	slices.Sort(out)

	return out
}

// An alert is not sent to the address of someone who has left the team. It
// is recorded as such, the channel stays, and a member and an address that
// was never a member's get theirs.
func TestI64AFormerMemberIsSkipped(t *testing.T) {
	ctx := context.Background()

	for _, plan := range []string{"pro", "free"} {
		t.Run(plan, func(t *testing.T) {
			r := newRig(t)
			r.team(1, plan, 7)
			r.channel(t, 1, account.ChannelEmail, "member@example.com", "")
			gone := r.channel(t, 1, account.ChannelEmail, "gone@example.com", "")
			r.channel(t, 1, account.ChannelEmail, "outside@example.com", "")
			r.repo.setLeft(gone, true)

			r.d.HandleIncident(ctx, event(incident.Opened, status.Major))

			if _, err := r.d.SendDigests(ctx); err != nil {
				t.Fatal(err)
			}

			if got := r.mailedTo(); !slices.Equal(got, []string{"member@example.com", "outside@example.com"}) {
				t.Errorf("mailed %v", got)
			}

			if d := r.repo.lastOf(gone); d == nil || d.status != store.DeliveryLeft || r.repo.texts[d.id] != "" {
				t.Errorf("the record of the one who left: %+v", d)
			}

			if cs, _ := r.repo.EnabledChannels(ctx, 1); len(cs) != 3 {
				t.Errorf("%d channels are left of 3", len(cs))
			}

			// Back in the team, they hear of what is still open.
			r.repo.setLeft(gone, false)
			r.d.HandleOngoing(ctx, 1, event(incident.Opened, status.Major).Incident)

			if _, err := r.d.SendDigests(ctx); err != nil {
				t.Fatal(err)
			}

			if got := r.mailedTo(); !slices.Equal(got, []string{"gone@example.com", "member@example.com", "outside@example.com"}) {
				t.Errorf("after they came back, mailed %v", got)
			}
		})
	}
}

// What was already kept for the daily email when someone left is not sent
// either, and takes none of the day's emails.
func TestI64ADigestOfAFormerMemberIsSkipped(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.d.o.EmailCap = 1
	r.team(1, "free", 7)
	gone := r.channel(t, 1, account.ChannelEmail, "gone@example.com", "")
	r.channel(t, 1, account.ChannelEmail, "member@example.com", "")

	r.d.HandleIncident(ctx, event(incident.Opened, status.Major))
	r.repo.setLeft(gone, true)

	if n, err := r.d.SendDigests(ctx); n != 1 || err != nil || !slices.Equal(r.mailedTo(), []string{"member@example.com"}) {
		t.Fatalf("SendDigests = %d, %v; mailed %v", n, err, r.mailedTo())
	}

	if d := r.repo.lastOf(gone); d.status != store.DeliveryLeft {
		t.Errorf("recorded as %q", d.status)
	}
}

// A test, an alert sent again and an alert of the team's own check do not
// reach them either.
func TestI64NoOtherWayToAFormerMember(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.team(1, "pro", 7)
	gone := r.channel(t, 1, account.ChannelEmail, "gone@example.com", "")

	r.mail.fail = errors.New("down")
	r.d.HandleIncident(ctx, event(incident.Opened, status.Major))
	r.mail.fail = nil
	r.repo.setLeft(gone, true)

	n := len(r.mail.sent)
	d := r.repo.lastOf(gone)

	if _, err := r.d.Retry(ctx, 1, d.id); !errors.Is(err, ErrLeft) || d.status != store.DeliveryFailed {
		t.Errorf("sent again: %v, %q", err, d.status)
	}

	if err := r.d.SendTest(ctx, 1, gone, account.Pro); !errors.Is(err, ErrLeft) {
		t.Errorf("a test: %v", err)
	}

	r.d.HandlePrivate(ctx, account.PrivateAlert{TeamID: 1, TargetID: 9, Name: "Chat", Plan: account.Pro, Failing: true, Since: t0, At: t0})

	if d := r.repo.lastOf(gone); d.status != store.DeliveryLeft {
		t.Errorf("their own check: %q", d.status)
	}

	if len(r.mail.sent) != n {
		t.Errorf("mailed %v", r.mailedTo())
	}
}

// Nor does an alert about one of the team's own services. One that failed for
// a member is kept, with its heading, so that it can be sent again.
func TestOwnServiceAlertsSkipAFormerMemberAndCanBeSentAgain(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.team(1, "pro", 7)
	stays := r.channel(t, 1, account.ChannelEmail, "member@example.com", "")
	gone := r.channel(t, 1, account.ChannelEmail, "gone@example.com", "")
	r.repo.setLeft(gone, true)

	r.mail.fail = errors.New("down")
	r.d.HandleService(ctx, serviceAlert(myservices.Failing, 5, t0))
	r.mail.fail = nil

	if d := r.repo.lastOf(gone); d == nil || d.status != store.DeliveryLeft {
		t.Errorf("the one who left: %+v", d)
	}

	d := r.repo.lastOf(stays)
	if d == nil || d.status != store.DeliveryFailed || r.repo.texts[d.id] == "" || d.Subject == "" {
		t.Fatalf("the member's: %+v", d)
	}

	if _, err := r.d.Retry(ctx, 1, d.id); err != nil || d.status != store.DeliverySent {
		t.Errorf("sent again: %v, %q", err, d.status)
	}

	if got := r.mailedTo(); !slices.Contains(got, "member@example.com") || slices.Contains(got, "gone@example.com") {
		t.Errorf("mailed %v", got)
	}
}

// Several changes that go out as one message are each in the team's history,
// can each be sent again, and skip somebody who has left just the same.
func TestManyServicesAreEachInTheHistory(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.team(1, "pro", 7)
	stays := r.channel(t, 1, account.ChannelEmail, "member@example.com", "")
	gone := r.channel(t, 1, account.ChannelEmail, "gone@example.com", "")
	r.repo.setLeft(gone, true)

	r.mail.fail = errors.New("down")

	// The member's email did not go and may yet, so all three come again. The
	// one who left is not what they wait for.
	var untold *myservices.Untold
	if err := r.d.HandleServices(ctx, many(3, myservices.Failing)); !errors.As(err, &untold) ||
		!errors.Is(err, errUntold) || !slices.Equal(untold.Alerts, many(3, myservices.Failing)) {
		t.Fatalf("HandleServices = %v", err)
	}

	r.mail.fail = nil

	if d := r.repo.lastOf(gone); d == nil || d.status != store.DeliveryLeft {
		t.Errorf("the one who left: %+v", d)
	}

	d := r.repo.lastOf(stays)
	if d == nil || d.status != store.DeliveryFailed || !strings.Contains(d.Subject, "Shop") {
		t.Fatalf("the member's: %+v", d)
	}

	if _, err := r.d.Retry(ctx, 1, d.id); err != nil || d.status != store.DeliverySent {
		t.Errorf("sent again: %v, %q", err, d.status)
	}

	if got := r.mailedTo(); !slices.Contains(got, "member@example.com") || slices.Contains(got, "gone@example.com") {
		t.Errorf("mailed %v", got)
	}
}
