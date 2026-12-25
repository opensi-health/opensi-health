package account

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A new subscription reaches a team that pays through another one only with
// the mark of our checkout.
func TestSubscriptionsAreMatchedToTheirTeam(t *testing.T) {
	for name, c := range map[string]struct {
		paying, marked, applied bool
	}{
		"marked, free team":     {false, true, true},
		"marked, paying team":   {true, true, true},
		"unmarked, free team":   {false, false, true},
		"unmarked, paying team": {true, false, false},
	} {
		r := newOfferRig(t, Price{12, 99})
		ctx := context.Background()
		team := fmt.Sprint(r.s.TeamID)
		plain := map[string]any{"team_id": team, "plan": "pro"}

		if c.paying {
			r.sold("m1", "active", plain, "pdt_monthly") // sub_1
		}

		meta := map[string]any{"team_id": team, "plan": "pro"}

		if c.marked {
			m := map[string]string{"team_id": team, "plan": "pro"}
			sale{cents: 1200}.note(m, false, dodoConfig(DodoLive).DodoWebhookSecret)

			for k, v := range m {
				meta[k] = v
			}
		}

		mails := r.mail.count()
		err := r.another("m2", "active", meta)

		sub, _, serr := r.repo.SubscriptionByTeam(ctx, r.s.TeamID)
		if serr != nil {
			t.Fatal(serr)
		}

		if c.applied {
			// Two paid at once: the operators are told.
			told := 0
			if c.paying {
				told = 1
			}

			if err != nil || sub.ExternalID != "sub_2" || r.mail.count() != mails+told {
				t.Errorf("%s: %v, the team's is %s", name, err, sub.ExternalID)
			}

			continue
		}

		if statusOf(err) != 422 || sub.ExternalID != "sub_1" || sub.Status != "active" {
			t.Errorf("%s: %v, the team's is %s, %s", name, err, sub.ExternalID, sub.Status)
		}

		if m := r.mail.last(); r.mail.count() != mails+1 || !strings.EqualFold(m.To, "root@example.com") || !strings.Contains(m.Text, "sub_2") {
			t.Errorf("%s: the operator was told %+v", name, m.Subject)
		}

		// Sent again by the provider: refused again, told once.
		if err := r.another("m2", "active", meta); statusOf(err) != 422 || r.mail.count() != mails+1 {
			t.Errorf("%s again: %v", name, err)
		}

		// One that could not take the row is let through, and changes nothing.
		for i, status := range []string{"past_due", "on_hold", "cancelled"} {
			err := r.another(fmt.Sprint("late", i), status, meta)

			sub, _, serr := r.repo.SubscriptionByTeam(ctx, r.s.TeamID)
			if err != nil || serr != nil || sub.ExternalID != "sub_1" || r.plan() != Pro {
				t.Errorf("%s, then %s: %v, the team's is %s, plan %s", name, status, err, sub.ExternalID, r.plan())
			}
		}
	}
}

// Later events of a subscription that is known need no mark.
func TestAKnownSubscriptionNeedsNoMark(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	meta := map[string]any{"team_id": fmt.Sprint(r.s.TeamID), "plan": "pro"}

	for i, step := range []struct {
		status, product, want string
		plan                  Plan
	}{
		{"active", "pdt_monthly", "active", Pro},
		{"active", "pdt_monthly", "active", Pro}, // a renewal
		{"active", "pdt_yearly", "active", Pro},  // another period
		{"past_due", "pdt_yearly", "past_due", Pro},
		{"cancelled", "pdt_yearly", "cancelled", Free},
	} {
		r.sold(fmt.Sprint("m", i), step.status, meta, step.product)

		sub, _, err := r.repo.SubscriptionByTeam(context.Background(), r.s.TeamID)
		if err != nil || sub.ExternalID != "sub_1" || sub.Status != step.want || r.plan() != step.plan {
			t.Errorf("step %d: %s %s, plan %s, %v", i, sub.ExternalID, sub.Status, r.plan(), err)
		}
	}
}

// another delivers an event of a second subscription, sub_2.
func (r *offerRig) another(id, status string, meta map[string]any) error {
	r.t.Helper()

	body, _ := json.Marshal(map[string]any{"type": "subscription." + status, "data": map[string]any{
		"subscription_id": "sub_2", "status": status, "product_id": "pdt_monthly", "metadata": meta,
		"next_billing_date": r.clk.now().AddDate(0, 1, 0).Format(time.RFC3339), "customer": map[string]string{"customer_id": "cus_2"},
	}})

	return r.deliver(id, body, fmt.Sprint(r.clk.now().Unix()), "")
}
