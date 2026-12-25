package account

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// deleteAda asks for the account of the paid rig to be deleted.
func (f *paidFlow) deleteAda() (string, error) {
	ex := exchange(f.cookie, url.Values{"email": {"ada@example.com"}, "csrf": {f.s.CSRF}})
	ex.Path = "/app/settings/delete"

	out, err := f.req(f.h.AccountDelete, ex, "")

	return html(f.t, out), err
}

func (f *paidFlow) stored() (status string, ends bool) {
	f.t.Helper()

	sub, ok, err := f.repo.SubscriptionByTeam(f.t.Context(), f.s.TeamID)
	if err != nil || !ok {
		f.t.Fatal(ok, err)
	}

	return sub.Status, sub.CancelAtPeriodEnd
}

// An event of the unconfirmed checkout that arrives after its subscription
// was billed changes nothing.
func TestALateUnconfirmedEventLeavesABilledPlan(t *testing.T) {
	for _, c := range []struct{ kind, status, want string }{
		{"subscription.active", "active", "active"},
		{"subscription.on_hold", "on_hold", "halted"},
		{"subscription.paused", "paused", "paused"},
		{"subscription.updated", "past_due", "past_due"},
	} {
		f := newPaidFlow(t)
		f.dodoState = c.status
		f.ok(c.kind, c.status, 30)
		f.ok("subscription.updated", "pending", 30)

		if got, _ := f.stored(); got != c.want {
			t.Errorf("after %s the late event left the row %q", c.want, got)
		}

		f.clk.add(unconfirmedFor)

		if page, err := f.deleteAda(); err == nil && strings.Contains(page, "Your account is deleted") {
			t.Errorf("%s: deleted a day after the late event", c.want)
		}
	}
}

// A checkout stored as unconfirmed is asked about before a deletion, however
// old, and one Dodo calls active holds it.
func TestADeletionAsksDodoAboutAnUnconfirmedCheckout(t *testing.T) {
	f := newPaidFlow(t)
	f.ok("subscription.updated", "pending", 30)
	f.clk.add(unconfirmedFor + time.Hour)

	page, err := f.deleteAda()
	if statusOf(err) == 0 || strings.Contains(page, "Your account is deleted") {
		t.Fatalf("deleted a subscription Dodo says is active: %v", err)
	}

	if got, _ := f.stored(); got != "active" || f.plan() != Pro {
		t.Errorf("stored %q on plan %s", got, f.plan())
	}
}

// What was read from Dodo is written only if the row did not change while it
// was asked.
func TestAReadFromDodoDoesNotWriteOverANewerRow(t *testing.T) {
	f := newPaidFlow(t)
	f.ok("subscription.active", "active", 30)
	f.cancelledAtDodo = true
	f.beforeRead = func() {
		f.clk.add(time.Second)
		f.ok("subscription.on_hold", "on_hold", 30)
	}

	f.pages(f.cookie, "/app/billing")

	if got, ends := f.stored(); got != "halted" || ends {
		t.Errorf("the row is %q, ends with its period %v; want the newer event's", got, ends)
	}
}

func TestAFailedReadFromDodoWaitsFiveMinutes(t *testing.T) {
	f := newPaidFlow(t)
	f.ok("subscription.active", "active", 30)
	f.readFails = true

	f.pages(f.cookie, "/app/billing")
	f.pages(f.cookie, "/app/billing")

	if n := f.reads(); n != 1 {
		t.Fatalf("Dodo was asked %d times straight after a failure, want once", n)
	}

	f.clk.add(unreadWait)
	f.pages(f.cookie, "/app/billing")

	if n := f.reads(); n != 2 {
		t.Errorf("Dodo was asked %d times after the wait, want 2", n)
	}
}
