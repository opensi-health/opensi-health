package account

import (
	"net/url"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// What the signed-in pages draw, read from their HTML. How it lines up on a
// screen is smoke/signedin_lineup_test.go.
func TestSignedInPagesSayAThingOnceAndLeaveNoHoles(t *testing.T) {
	r := newListRig(t, 3, Pro)
	r.watch(1)
	r.alerts.next++
	r.alerts.rules = append(r.alerts.rules, store.AlertRule{ID: r.alerts.next, TeamID: r.s.TeamID,
		ServiceID: r.refs[0].ID, Kind: store.RuleDrift, MinSeverity: uint8(status.Degraded)})

	// A status alert and a drift alert for one service are two rows that
	// can be told apart.
	if rows := section2(r.view("/app"), "services-title"); strings.Count(rows, "Service 001") < 2 || strings.Count(rows, "model drift") != 1 {
		t.Errorf("the overview's two alerts for one service read the same:\n%s", rows)
	}

	// An empty element in the column of a page is a second gap.
	if page := r.view("/app/billing"); strings.Contains(page, `<span id="billing"></span>`) || strings.Count(page, `id="billing"`) != 1 {
		t.Error("/app/billing: want its anchor on the heading, not on an empty element")
	}

	// The month's calls are stated once.
	if page := r.view("/app/keys"); strings.Count(page, "this month") != 1 {
		t.Errorf("/app/keys says \"this month\" %d times, want once", strings.Count(page, "this month"))
	}

	// The number of seats is stated once.
	r.plan(r.s.TeamID, Team)

	if page := r.view("/app/settings?tab=team"); strings.Count(page, "seats.") > 1 || strings.Contains(page, "one seat") {
		t.Error("the Team tab states the number of seats twice")
	}

	// The phone's top bar does not repeat the heading under it.
	if _, bar, _ := strings.Cut(r.view("/app/alerts"), `<div class="topbar">`); strings.Contains(strings.SplitN(bar, "</div>", 2)[0], "Alerts") {
		t.Error("the top bar repeats the page's heading")
	}
}

// section2 is the part of a page that a heading's id labels.
func section2(page, title string) string {
	_, rest, _ := strings.Cut(page, `aria-labelledby="`+title+`"`)
	body, _, _ := strings.Cut(rest, "</section>")

	return body
}

// Each finished step of the setup counts, whichever comes first.
func TestSetupCountsEveryStepDone(t *testing.T) {
	r := newListRig(t, 3, Pro)

	if page := r.view("/app"); !strings.Contains(page, "0 of 3 done") {
		t.Error("nothing set up: want 0 of 3 done")
	}

	// The check comes first here.
	if _, err := r.req(r.h.ProbeAdd, exchange(r.cookie, url.Values{"csrf": {r.s.CSRF}, "name": {"p"}, "kind": {catalog.KindHTTP},
		"base_url": {"https://api.example.com/health"}, "key": {"k"}}), ""); err != nil {
		t.Fatal(err)
	}

	if page := r.view("/app"); !strings.Contains(page, "1 of 3 done") {
		t.Error("one check: want 1 of 3 done")
	}

	r.watch(1)

	if page := r.view("/app"); !strings.Contains(page, "2 of 3 done") {
		t.Error("a check and an alert: want 2 of 3 done")
	}
}
