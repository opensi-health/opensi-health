package web

import (
	"html"
	"strconv"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// An incident that only the checks of an API server found is told as that
// wherever it is named: no model was called, so no text speaks of requests,
// of calls or of a success rate, and the answer opens with what fails now.
func TestAnAPIServerThatFailsOurChecksIsSaidAsThat(t *testing.T) {
	t.Parallel()

	w, now := keyedSite(t, 0, map[string]string{"OPENROUTER_API_KEY": deadKeySecret}, 12)

	var m *catalog.Monitor

	for _, x := range w.Config.Get().Catalog.Service("openrouter").Monitors {
		if x.Mode == catalog.ModeLiveness {
			m = x
		}
	}

	check := func(class probe.ErrClass, after time.Duration) {
		now = now.Add(after)
		w.Engine.Ingest(probe.Result{MonitorID: m.ID, At: now, Class: class, Total: time.Second, Region: "bom"})
		w.Engine.Step(now)
		w.Now = func() time.Time { return now }
		w.Engine.Build(now)
	}

	// Close together: the site's own heartbeat stands still in this fixture.
	for range 14 {
		check(probe.Timeout, 10*time.Second)
	}

	v := w.Engine.Snapshot().Service("openrouter")
	if v.Status != status.Major || v.Open == nil || !v.Open.ServerCheck() {
		t.Fatalf("status %v, open %+v: the test proves nothing", v.Status, v.Open)
	}

	link := "/incidents/" + strconv.FormatUint(v.Open.ID, 10)
	text := func(path string) string { return html.UnescapeString(squeeze(untied(page(t, w, path)))) }

	incidentPage := text(link)
	mustHave(t, link, incidentPage, "of our checks failed at the worst point", "Found by our own checks", "Fewest checks answered", "Checks answered during the incident",
		"Our checks from Mumbai get no good answer from its API server.", "Incident opened: our checks showed a problem on 2 readings in a row.", reachNote)
	mustLack(t, link, incidentPage, "uccess rate", "Our probes", "Measured by us", "measured by OpenSI", "requests")

	down := text("/is-openrouter-down")
	mustHave(t, "is-down", down, "The OpenRouter API server does not answer our checks right now. "+reachOnlyTests+" Last check", "API endpoint check", "Not answering")
	mustLack(t, "is-down", down, "of our checks in the last 24 hours", "Our measurements", "Its API server does not answer our checks")

	mustHave(t, "status", text("/status/openrouter"), "API endpoint check")
	mustHave(t, "errors", text("/errors/openrouter"), "Share of our checks that failed in the last 24 hours")

	if got, want := ReadAt(v), "last check "+now.Format("2 Jan 15:04 UTC"); got != want {
		t.Errorf("the time beside our answer is %q, want %q", got, want)
	}

	for range 17 {
		check(probe.OK, time.Minute)
	}

	closed := text(link)
	mustHave(t, "closed", closed, "Its API server answers our checks again.", "Closed: our checks have found no problem for 10 min.")
	mustLack(t, "closed", closed, "uccess rate", "Resolved: our")
}

// A month's figure is the mean of its days, and says so.
func TestAMonthsFigureIsOfAnAverageDay(t *testing.T) {
	t.Parallel()

	if got := capital(onAverage(7, "the Acme API server")); got != "On an average day the Acme API server" {
		t.Errorf("seven days: %q", got)
	}

	if got := capital(onAverage(1, "the Acme API server")); got != "The Acme API server" {
		t.Errorf("one day: %q", got)
	}
}
