package account

import (
	"encoding/json"
	stdhtml "html"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A payment Dodo has not confirmed holds up a deletion, for a day at most: a
// checkout that was left does not hold it up for good.
func TestAnUnconfirmedPaymentHoldsUpADeletionForADay(t *testing.T) {
	f := newPaidFlow(t)
	f.dodoState = "pending"
	f.ok("subscription.updated", "pending", 30)

	remove := func() (any, error) {
		ex := exchange(f.cookie, url.Values{"email": {"ada@example.com"}, "csrf": {f.s.CSRF}})
		ex.Path = "/app/settings/delete"

		return f.req(f.h.AccountDelete, ex, "")
	}

	out, err := remove()
	if statusOf(err) == 0 {
		t.Fatalf("deleted while a payment may still go through: %v", err)
	}

	if page := stdhtml.UnescapeString(html(t, out)); !strings.Contains(page, "has a payment that is not confirmed yet") ||
		!strings.Contains(page, "24 hours after that try") {
		t.Error("the page does not say what to do")
	}

	f.clk.add(unconfirmedFor)

	out, err = remove()
	if err != nil || !strings.Contains(html(t, out), "Your account is deleted") {
		t.Fatalf("a day later: %v", err)
	}
}

// A payment for a team that is not there is logged as an error and emailed to
// the operators, once a day for one subscription or payment.
func TestAPaymentForAMissingTeamTellsAnOperator(t *testing.T) {
	f := newPaidFlow(t)
	f.h.d.AdminEmails = []string{"ops@example.com"}
	log := &capLog{}
	f.h.Billing.log = log

	deliver := func(id, kind string, data map[string]any) error {
		body, _ := json.Marshal(map[string]any{"type": kind, "data": data})

		return f.deliver(id, body, strconv.FormatInt(f.clk.now().Unix(), 10), "")
	}

	sub := map[string]any{"subscription_id": "sub_gone", "status": "active", "product_id": "pdt_monthly",
		"metadata": map[string]string{"team_id": "4040"}}
	pay := map[string]any{"payment_id": "pay_gone", "status": "succeeded", "metadata": map[string]string{"team_id": "4040"}}

	for i := range 2 {
		f.clk.add(time.Minute)

		if err := deliver("m_sub"+strconv.Itoa(i), "subscription.active", sub); statusOf(err) == 0 {
			t.Fatalf("a subscription with no team was taken: %v", err)
		}
	}

	before := f.mail.count()

	if before == 0 || f.mail.last().To != "ops@example.com" || !strings.Contains(f.mail.last().Text, "sub_gone") {
		t.Fatalf("the operator was not told: %d emails, %+v", before, f.mail.last())
	}

	if err := deliver("m_pay", "payment.succeeded", pay); err != nil {
		t.Fatal(err)
	}

	if f.mail.count() != before+1 || !strings.Contains(f.mail.last().Text, "pay_gone") {
		t.Errorf("a payment with no team: %d new emails, %q", f.mail.count()-before, f.mail.last().Text)
	}

	if lines := strings.Join(log.lines(), "\n"); !strings.Contains(lines, "names no known team") || !strings.Contains(lines, "pay_gone") {
		t.Errorf("logged: %s", lines)
	}

	// A payment of a team that is there is nobody's concern.
	pay["metadata"] = map[string]string{"team_id": idText(f.s.TeamID)}

	if err := deliver("m_ok", "payment.succeeded", pay); err != nil || f.mail.count() != before+1 {
		t.Errorf("a payment of a team that is there: %v, %d emails", err, f.mail.count()-before-1)
	}
}

// A plan cancelled before we kept that word is stored as renewing. Dodo is
// asked once when the Billing page is opened, and the page and a deletion go
// by its answer.
func TestACancellationWeNeverHeardOfIsReadFromDodo(t *testing.T) {
	for _, first := range []string{"billing", "delete"} {
		f := newPaidFlow(t)
		f.ok("subscription.active", "active", 30)
		f.cancelledAtDodo = true

		if first == "billing" {
			page := f.pages(f.cookie, "/app/billing")
			if !strings.Contains(page, "you are not charged again") {
				t.Error("the Billing page does not say the plan is cancelled")
			}

			f.pages(f.cookie, "/app/billing")

			if n := f.reads(); n != 1 {
				t.Errorf("Dodo was asked %d times, want once", n)
			}
		}

		ex := exchange(f.cookie, url.Values{"email": {"ada@example.com"}, "csrf": {f.s.CSRF}})
		ex.Path = "/app/settings/delete"

		out, err := f.req(f.h.AccountDelete, ex, "")
		if err != nil || !strings.Contains(html(t, out), "Your account is deleted") {
			t.Fatalf("%s first: a cancelled plan stopped the deletion: %v", first, err)
		}
	}
}

// reads counts how often a subscription was read from Dodo.
func (f *paidFlow) reads() (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, c := range f.calls {
		if c.line == "GET /subscriptions/sub_1" {
			n++
		}
	}

	return n
}
