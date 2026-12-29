package web

import (
	"strconv"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// AG12: the terms, the privacy page and the documentation speak of accounts
// that agents open where agents can, and nowhere else, with the limits the
// code enforces.
func TestAG12PagesFollowTheSwitchOfAgentSignup(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.PrivateChecks = func() float64 { return 0 }

	n := strconv.Itoa

	pages := map[string][]string{
		"/terms": {`id="agents"`, "Accounts opened by software agents", "An agent cannot agree to these terms itself.",
			"is responsible for what it does here, as if they had done it", "agrees to them by taking it over", "Keep it like a password.", "Last updated " + agentsUpdated},
		"/privacy": {`id="agents"`, "Accounts opened by software agents", "We ask for no email address or name of a person.", "is held in memory for up to", "opensi_claim", "for an hour", "Last updated " + agentsUpdated},
		"/docs/api": {`id="agents"`, "create_account", "account_key", "alerts about " + n(account.LimitsFor(account.Free).MaxAlertServices) + " services", "up to " + n(account.UnclaimedPlaces) + " places",
			"It ends 3 days after", "and 90 days after", "told 7 days before", "can open " + n(account.SignupsPerHour) + " accounts an hour and " + n(account.SignupsPerDay) + " a day",
			"one network " + n(account.SignupsPerRange) + " a day", "all agents together " + n(account.SignupsInAll) + " a day", n(account.UnclaimedChanges) + " changes an hour and " + n(account.UnclaimedChangesDay) + " a day", "if it has no place", "at most " + n(account.MaxUnclaimed) + " accounts that nobody", n(account.PlacesPerHour) + " tries an hour"},
		"/guides/mcp": {"create_account"},
		"/llms.txt":   {"create_account", "/docs/api#agents"},
	}

	for _, on := range []bool{false, true} {
		w.AgentSignup = on

		for path, words := range pages {
			var body string

			if path == "/llms.txt" {
				body = do(t, w.llms, in{}).body
			} else {
				h, params := route(w, path)
				body = with(t, w, capsPaid, h, params)
			}

			body = squeeze(body) + body

			for _, s := range words {
				if strings.Contains(body, s) != on {
					t.Errorf("sign-up on %v: %s says %q: %v", on, path, s, !on)
				}
			}

			if path == "/terms" || path == "/privacy" || path == "/docs/api" {
				if bad := wording.Slips(visible(body), thirdParty(w)...); len(bad) > 0 {
					t.Errorf("%s: %q", path, bad)
				}
			}
		}
	}
}
