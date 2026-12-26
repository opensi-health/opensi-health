package web

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
)

// A paid card whose checkout is not open shows its price, so a visitor knows
// what it will cost, but no trial line: a plan that cannot be bought
// promises no trial.
func TestPricedComingSoonCardShowsNoTrial(t *testing.T) {
	t.Parallel()

	pro := account.Card{}

	for _, c := range account.Catalogue() {
		if c.Plan == account.Pro {
			pro = c
		}
	}

	got := priced([]Plan{{Name: pro.Name, CTA: account.ComingSoon, Href: "/waitlist?feature=plan_pro"}})
	if len(got) != 1 {
		t.Fatalf("priced kept %d cards, want the Pro card", len(got))
	}

	if c := got[0]; c.Price != pro.PriceUSD || c.Trial != "" || c.CTA != account.ComingSoon {
		t.Fatalf("coming-soon Pro card = %+v; want price %s, no trial, the waitlist button", c, pro.PriceUSD)
	}
}
