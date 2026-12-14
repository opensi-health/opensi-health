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

// The dashboard words each limit of the plan: one seat is singular.
func TestDashboardWordsThePlansLimits(t *testing.T) {
	for _, tc := range []struct {
		plan Plan
		want []string
	}{
		{Free, []string{"Your plan includes 1 seat.", "Your plan covers 3 services."}},
		{Pro, []string{"Your plan includes 1 seat.", "Your plan covers unlimited services."}},
		{Team, []string{"Your plan includes 10 seats.", "Your plan covers unlimited services."}},
		{Enterprise, []string{"Your plan includes unlimited seats."}},
	} {
		r := newHandlerRig(t, "https://health.example")
		cookie, s := r.signIn("ada@example.com")
		r.repo.teams[s.TeamID] = teamRow(s.TeamID, string(tc.plan))

		out, err := r.req(r.h.Dashboard, exchange(cookie, nil), "")
		if err != nil {
			t.Fatalf("%s: %v", tc.plan, err)
		}

		page := html(t, out)

		for _, want := range tc.want {
			if !strings.Contains(page, want) {
				t.Errorf("%s: the dashboard does not say %q", tc.plan, want)
			}
		}

		for _, slip := range []string{" 1 seats", " 1 services", " 1 private probes"} {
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
		"alerts": {CanAddAlert(Free, 1), "The Free plan includes alerts for 1 service. Upgrade to Pro for unlimited alerts."},
		"probes": {CanAddPrivateProbe(Free, 1), "The Free plan includes 1 private probe. Upgrade for more."},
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
		"alerts": {CanAddAlert(Free, 3), "The Free plan includes alerts for 3 services. Upgrade to Pro for unlimited alerts."},
		"probes": {CanAddPrivateProbe(Pro, 5), "The Pro plan includes 5 private probes. Upgrade for more."},
		"seats":  {CanAddSeat(Team, 10), "The Team plan includes 10 seats. Contact us for more."},
	} {
		if tc.err == nil || tc.err.Error() != tc.want {
			t.Errorf("%s: %v, want %q", name, tc.err, tc.want)
		}
	}
}
