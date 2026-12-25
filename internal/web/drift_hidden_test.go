package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/engine"
)

// Until a model has a drift score there is nothing to show and nothing to
// send: /drift says so and asks not to be indexed, and no page offers drift
// alerts. Both come back with the first score.
func TestDriftIsHiddenUntilAModelHasAScore(t *testing.T) {
	t.Parallel()

	w, now := site(t)

	plans := w.Plans
	t.Cleanup(func() { w.Plans = plans })
	w.Plans = []Plan{{Name: "Free", Price: "$0"}, {Name: "Pro", Price: "$9", Features: []string{"Email alerts as they happen", account.DriftAlertsFeature}}}

	w.Engine.SetDrift(map[uint32]engine.DriftScore{})
	w.Engine.Build(now)

	page := with(t, w, capsMail, w.drift, nil)
	mustHave(t, "no scores", page, `content="noindex`, "No drift scores yet")

	pricing := with(t, w, capsMail, w.static_("pricing"), nil)

	for path, body := range map[string]string{"/drift": page, "/pricing": pricing, "/": with(t, w, capsMail, w.home, nil)} {
		for _, never := range []string{`href="/drift"`, "Drift alerts", "drift alerts", "Pro alerts tell you"} {
			if strings.Contains(body, never) {
				t.Errorf("with no scores %s says %q", path, never)
			}
		}
	}

	matureDrift(t, w, now)

	page = with(t, w, capsMail, w.drift, nil)
	if strings.Contains(page, `content="noindex`) {
		t.Error("with scores /drift still asks not to be indexed")
	}

	mustHave(t, "scores", page, "88.4", "Drift alerts are part of Pro")
	mustHave(t, "scores", with(t, w, capsMail, w.static_("pricing"), nil), account.DriftAlertsFeature, "drift alerts")
}
