package main

import (
	"context"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/store"
)

func TestTheNewPriceIsNotCountedForAnOldSubscriber(t *testing.T) {
	for raised, want := range map[bool][2]float64{false: {127, 0}, true: {100, 3}} {
		mrr, left := counted(100, 3, 0, account.Price{Month: 9, Year: 84}, raised)
		if mrr != want[0] || left != int(want[1]) {
			t.Errorf("raised %v: $%v a month, %d left out", raised, mrr, left)
		}
	}
}

// The email is read later, maybe after an offer's last day.
func TestTheUpgradeLineNamesNoPriceDuringAnOffer(t *testing.T) {
	for _, offer := range []bool{false, true} {
		line := upgradeLine(true, "https://health.example", func(context.Context, string) account.Quote {
			q := account.Quote{Month: account.Line{USD: 9, Full: 12}, Year: account.Line{USD: 79, Full: 99}}
			if offer {
				q.Month.Offer = &store.Offer{}
			} else {
				q.Month.USD = 12
			}

			return q
		})()

		if named := strings.Contains(line, "$"); named == offer || !strings.Contains(line, "/pricing") {
			t.Errorf("offer %v: %q", offer, line)
		}
	}
}

// One that is known to pay by the year counts a twelfth of the yearly price.
func TestAYearlyPlanWithoutAPriceIsCountedByTheYear(t *testing.T) {
	if mrr, left := counted(100, 3, 1, account.Price{Month: 9, Year: 84}, false); mrr != 100+9+9+7 || left != 0 {
		t.Errorf("$%v a month, %d left out", mrr, left)
	}
}
