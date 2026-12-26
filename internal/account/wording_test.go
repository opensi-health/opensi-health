package account

import (
	"strings"
	"testing"
)

func TestQuantity(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, "0 seats"}, {1, "1 seat"}, {2, "2 seats"}, {10, "10 seats"}, {Unlimited, "unlimited seats"},
	} {
		if got := quantity(tc.n, "seat", "seats"); got != tc.want {
			t.Errorf("quantity(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

// The dashboard words each limit of the plan. A one-seat plan, Free or Pro,
// has no Team tab and does not talk of seats or a team.
func TestDashboardWordsThePlansLimits(t *testing.T) {
	solo := []string{"seat", `href="/app/settings?tab=team"`, "Your account and team.", "<dt>Team</dt>", "Invite", "Members"}

	for _, tc := range []struct {
		plan  Plan
		want  []string
		never []string
	}{
		{Free, []string{"Free covers 3 services.", "Your account and what we send you.", "<dt>Plan</dt><dd>Free"}, solo},
		{Pro, []string{"Your account and what we send you."}, solo},
		{Team, []string{"Your plan includes 10 seats.", `href="/app/settings?tab=team"`}, nil},
		{Enterprise, []string{"Your plan includes unlimited seats."}, nil},
	} {
		r := newHandlerRig(t, "https://health.example")
		cookie, s := r.signIn("ada@example.com")
		r.repo.teams[s.TeamID] = teamRow(s.TeamID, string(tc.plan))

		page := r.pages(cookie, "/app/alerts", "/app/settings", "/app/settings?tab=team")

		for _, no := range tc.never {
			if strings.Contains(page, no) {
				t.Errorf("%s: the dashboard says %q", tc.plan, no)
			}
		}

		for _, want := range tc.want {
			if !strings.Contains(page, want) {
				t.Errorf("%s: the dashboard does not say %q", tc.plan, want)
			}
		}

		for _, slip := range []string{" 1 seats", " 1 services", " 1 checks"} {
			if strings.Contains(page, slip) {
				t.Errorf("%s: the dashboard says %q", tc.plan, slip)
			}
		}
	}
}

// A refusal names the plan's limit; a limit of one is singular.
func TestRefusalsWordALimitOfOne(t *testing.T) {
	old := limits[Free]
	limits[Free] = Limits{MaxAlertServices: 1, PrivateProbes: 1, Seats: 2}

	t.Cleanup(func() { limits[Free] = old })

	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"alerts": {CanAddAlert(Free, 1), "Free covers alerts for 1 service. Remove one to add another. Pro has no limit."},
		"probes": {CanAddPrivateProbe(Free, 1), "Free includes 1 check of your own calls. Remove one to add another."},
		"seats":  {CanAddSeat(Free, 2), "The Free plan includes 2 seats. Contact us for more."},
	} {
		if tc.err == nil || tc.err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", name, tc.err, tc.want)
		}
	}

	limits[Free] = old

	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"alerts": {CanAddAlert(Free, 3), "Free covers alerts for 3 services. Remove one to add another. Pro has no limit."},
		"probes": {CanAddPrivateProbe(Pro, 5), "Pro includes 5 checks of your own calls. Remove one to add another."},
		"seats":  {CanAddSeat(Team, 10), "The Team plan includes 10 seats. Contact us for more."},
	} {
		if tc.err == nil || tc.err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", name, tc.err, tc.want)
		}
	}
}
