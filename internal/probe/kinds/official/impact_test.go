package official

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

// I36 in docs/INVARIANTS.md: the impact window a provider states in its own
// resolved or postmortem update ("between 00:26 and 00:48 UTC") is read, and
// believed only when it can be true of the incident.
func TestI36TheImpactWindowIsReadFromTheProvidersOwnText(t *testing.T) {
	posted, resolved := ts("2026-10-05T00:26:00Z"), ts("2026-10-05T00:53:00Z")

	tests := []struct {
		name             string
		text             string
		posted, resolved time.Time
		from, to         string // "" when no window is believed
	}{
		{"from ... to", "Users saw elevated latency from 14:05 to 14:40 UTC.", ts("2026-10-05T14:10:00Z"), ts("2026-10-05T15:02:00Z"), "2026-10-05T14:05:00Z", "2026-10-05T14:40:00Z"},
		{"posted after the impact ended", "Users saw elevated latency from 14:05 to 14:40 UTC.", ts("2026-10-05T15:00:00Z"), ts("2026-10-05T15:01:00Z"), "2026-10-05T14:05:00Z", "2026-10-05T14:40:00Z"},
		{"between ... and, UTC once", "This incident has been resolved. Between 00:26 and 00:48 UTC some requests failed.", posted, resolved, "2026-10-05T00:26:00Z", "2026-10-05T00:48:00Z"},
		{"UTC after both times", "between 00:26 UTC and 00:48 UTC, users saw errors", posted, resolved, "2026-10-05T00:26:00Z", "2026-10-05T00:48:00Z"},
		{"no one said to have seen it", "From 14:05 to 14:40 UTC, elevated latency on the API.", ts("2026-10-05T14:10:00Z"), ts("2026-10-05T15:02:00Z"), "", ""},
		{"lower case, one-digit hour", "impact lasted from 9:05 to 9:40 utc.", ts("2026-10-05T09:20:00Z"), ts("2026-10-05T10:00:00Z"), "2026-10-05T09:05:00Z", "2026-10-05T09:40:00Z"},
		{"a note with no sentence", "From 14:05 to 14:40 UTC, elevated latency.", ts("2026-10-05T15:00:00Z"), ts("2026-10-05T15:01:00Z"), "", ""},
		{"crossing midnight", "Between 23:50 and 00:20 UTC requests timed out.", ts("2026-10-05T00:10:00Z"), ts("2026-10-05T00:40:00Z"), "2026-10-04T23:50:00Z", "2026-10-05T00:20:00Z"},
		{"the night before it was posted", "Requests failed between 23:00 and 23:30 UTC", posted, resolved, "2026-10-04T23:00:00Z", "2026-10-04T23:30:00Z"},
		{"nothing said of an effect", "between 23:00 and 23:30 UTC", posted, resolved, "", ""},
		{"ends after the provider resolved it", "From 01:00 to 02:00 UTC we saw errors.", posted, resolved, "", ""},
		{"a window of no length", "from 10:00 to 10:00 UTC", ts("2026-10-05T10:00:00Z"), ts("2026-10-05T10:30:00Z"), "", ""},
		{"not a time of day", "between 24:10 and 25:00 UTC", posted, resolved, "", ""},
		{"no UTC at all", "between 00:26 and 00:48 some requests failed", posted, resolved, "", ""},
		{"a day told from another one", "Between 00:26 and 00:48 UTC yesterday some requests failed.", posted, resolved, "", ""},
		{"another weekday", "On Friday, between 00:26 and 00:48 UTC, some requests failed.", posted, resolved, "", ""},
		{"another zone", "Between 00:26 and 00:48 UTC-8 some requests failed.", posted, resolved, "", ""},
		{"nobody was affected", "No users were affected between 00:26 and 00:48 UTC.", posted, resolved, "", ""},
		{"no window", "This incident has been resolved.", posted, resolved, "", ""},
		{"another time beside the window", "Maintenance from 09:00 to 17:00 UTC is unrelated. Between 00:26 and 00:48 UTC requests failed.", posted, resolved, "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			closed := []update{{Status: "resolved", Body: tc.text, CreatedAt: tc.resolved.Format(time.RFC3339)}}
			from, to, ok := impactWindow(closed, tc.posted, tc.resolved)

			if tc.from == "" {
				if ok {
					t.Errorf("window %v to %v, want none", from, to)
				}

				return
			}

			if !ok || !from.Equal(ts(tc.from)) || !to.Equal(ts(tc.to)) {
				t.Errorf("window %v to %v (found %v), want %s to %s", from, to, ok, tc.from, tc.to)
			}
		})
	}
}

const incidentsWithUpdates = `{"page":{"id":"p"},"incidents":[
{"name":"Elevated errors on Claude Opus","status":"postmortem","impact":"minor","created_at":"2026-10-05T00:26:00Z","resolved_at":"2026-10-05T00:53:00Z",
 "incident_updates":[
  {"status":"postmortem","body":"A configuration change caused errors.","created_at":"2026-10-06T10:00:00Z"},
  {"status":"resolved","body":"Between 00:26 and 00:48 UTC, some requests to Claude Opus returned errors. This has been resolved.","created_at":"2026-10-05T00:53:00Z"},
  {"status":"investigating","body":"We are investigating errors.","created_at":"2026-10-05T00:26:00Z"}]},
{"name":"Slow responses","status":"resolved","impact":"minor","created_at":"2026-10-03T10:00:00Z","resolved_at":"2026-10-03T11:00:00Z",
 "incident_updates":[{"status":"investigating","body":"Between 10:00 and 10:30 UTC responses were slow.","created_at":"2026-10-03T10:00:00Z"},
  {"status":"resolved","body":"This incident has been resolved.","created_at":"2026-10-03T11:00:00Z"}]}]}`

// The window is read from the resolved and postmortem updates of the page's
// incident list, the one the prober already asks for after a close, and
// from no other update.
func TestI36TheReadingAfterACloseCarriesTheImpactWindow(t *testing.T) {
	_, _, w, ok := resolvedIn([]byte(incidentsWithUpdates), "Elevated errors on Claude Opus", ts("2026-10-05T00:26:00Z"))
	if !ok || !w.from.Equal(ts("2026-10-05T00:26:00Z")) || !w.to.Equal(ts("2026-10-05T00:48:00Z")) {
		t.Errorf("window = %+v (found %v), want 00:26 to 00:48", w, ok)
	}

	// Only an update that is not resolved or postmortem names a window.
	if _, _, w, ok := resolvedIn([]byte(incidentsWithUpdates), "Slow responses", ts("2026-10-03T10:00:00Z")); !ok || !w.from.IsZero() {
		t.Errorf("window = %+v (found %v), want an end time and no window", w, ok)
	}

	open := `{"page":{"id":"p"},"components":[],"incidents":[{"name":"Elevated errors on Claude Opus","status":"investigating","impact":"minor","created_at":"2026-10-05T00:26:00Z"}],"status":{"indicator":"minor","description":"Minor"}}`

	var phase atomic.Int32

	srv, _ := kittest.Server(t, func(w http.ResponseWriter, r *http.Request, _ <-chan struct{}) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/incidents.json"):
			_, _ = w.Write([]byte(incidentsWithUpdates))
		case phase.Load() == 0:
			_, _ = w.Write([]byte(open))
		default:
			_, _ = w.Write([]byte(statuspageOK))
		}
	})

	m := &catalog.Monitor{ID: 11, Kind: Kind, Mode: catalog.ModeOfficial, Target: srv.URL + "/api/v2/summary.json", Format: "statuspage"}
	p := New(kittest.Deps(nil))

	p.Probe(context.Background(), m)
	phase.Store(1)

	for i := range 2 {
		got := p.Probe(context.Background(), m).Official
		if got == nil || !got.ResolvedImpactStart.Equal(ts("2026-10-05T00:26:00Z")) || !got.ResolvedImpactEnd.Equal(ts("2026-10-05T00:48:00Z")) {
			t.Errorf("reading %d after the close = %+v, want the window 00:26 to 00:48", i+1, got)
		}
	}
}

// The window of the reading after a close is the one the list of the vendor's
// incidents would give, or none.
func TestI36AWindowThatIsNotPlainIsNotCarried(t *testing.T) {
	posted, resolved := ts("2026-12-16T13:00:00Z"), ts("2026-12-16T17:00:00Z")

	for _, text := range []string{
		"Chat failed between 14:00 and 14:20 UTC. Images failed between 14:40 and 15:50 UTC.",
		"A fix was rolled out between 16:00 and 16:30 UTC and the incident is resolved.",
		"The errors were resolved between 16:00 and 16:30",
		"We will perform maintenance from 16:00 to 16:30 UTC",
		"We deployed between 14:00 and 14:05 UTC, and errors lasted until 16:20",
	} {
		closed := []update{{Status: "resolved", Body: text, CreatedAt: "2026-12-16T17:00:00Z"}}
		if from, to, ok := impactWindow(closed, posted, resolved); ok {
			t.Errorf("%q: window %v to %v, want none", text, from, to)
		}
	}
}
