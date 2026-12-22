package official

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kit"
)

const (
	// listTries is how many readings after a close ask the provider's
	// incident list for the end time before giving up.
	listTries = 5
	// listRepeats is how many readings carry an end time once it is known,
	// so that the engine, which looks once a minute, cannot miss it.
	listRepeats = 5
	// sameStart is how far apart two start times of one incident may be.
	sameStart = 2 * time.Minute
)

// closing is what the prober remembers of one page's latest incident: the
// one that is open, and then, once the page has closed it, when the page's
// own list says it ended.
type closing struct {
	title   string
	started time.Time
	tries   int

	found    bool
	resolved time.Time
	impact   impactSpan
	left     int
}

// resolve adds to a reading what the page says about the incident it has
// just closed. A summary lists only what is open, so the end time of an
// incident is in the page's incident list, which is asked for only on the
// readings after a close. Without it an incident nobody measured would end
// when we happened to read "no problem", which can be much later.
func (p *prober) resolve(ctx context.Context, m *catalog.Monitor, target string, state *probe.OfficialState) {
	if (m.Format != "statuspage" && m.Format != "incidentio") || !strings.HasSuffix(target, "summary.json") {
		return
	}

	p.mu.Lock()
	c := p.seen[m.ID]

	switch {
	case state.IncidentTitle != "":
		if c == nil || c.found || c.title != state.IncidentTitle {
			p.seen[m.ID] = &closing{title: state.IncidentTitle, started: state.IncidentStarted}
		}

		c = nil
	case c == nil || state.State != probe.OfficialOperational:
		c = nil
	case c.found:
		state.ResolvedTitle, state.ResolvedStarted, state.ResolvedAt = c.title, c.started, c.resolved
		state.ResolvedImpactStart, state.ResolvedImpactEnd = c.impact.from, c.impact.to

		if c.left--; c.left <= 0 {
			delete(p.seen, m.ID)
		}

		c = nil
	default:
		if c.tries++; c.tries > listTries {
			delete(p.seen, m.ID)

			c = nil
		}
	}
	p.mu.Unlock()

	if c == nil {
		return
	}

	list := strings.TrimSuffix(target, "summary.json") + "incidents.json"

	r, body := kit.Fetch(ctx, p.d, m, func(ctx context.Context) (*http.Request, error) {
		req, err := kit.Request(ctx, http.MethodGet, list, nil)
		if err != nil {
			return nil, err
		}

		req.Header.Set("Accept", "application/json")

		return req, nil
	}, bodyLimit)
	if r.Class != probe.OK {
		return
	}

	started, resolved, impact, ok := resolvedIn(body, c.title, c.started)
	if !ok {
		return
	}

	p.mu.Lock()
	c.found, c.started, c.resolved, c.impact, c.left = true, started, resolved, impact, listRepeats-1
	p.mu.Unlock()

	state.ResolvedTitle, state.ResolvedStarted, state.ResolvedAt = c.title, started, resolved
	state.ResolvedImpactStart, state.ResolvedImpactEnd = impact.from, impact.to
}

// resolvedIn finds, in a page's incident list, the closed incident of that
// title that began at started, and returns when the page says it began and
// ended, and the window of impact its resolved or postmortem updates state,
// if any (impactWindow). An entry whose end is not after its start is not
// believed: a page's times are typed by people and some cannot be true.
func resolvedIn(body []byte, title string, started time.Time) (begin, end time.Time, impact impactSpan, ok bool) {
	var doc struct {
		Incidents []struct {
			incident
			ResolvedAt string `json:"resolved_at"`
			Updates    []struct {
				Status string `json:"status"`
				Body   string `json:"body"`
			} `json:"incident_updates"`
		} `json:"incidents"`
	}

	if json.Unmarshal(body, &doc) != nil {
		return time.Time{}, time.Time{}, impactSpan{}, false
	}

	for _, inc := range doc.Incidents {
		// A whole platform's title may open with the components' names.
		if (inc.Name != title && !strings.HasSuffix(title, ": "+inc.Name)) || inc.open() {
			continue
		}

		from := inc.started()

		to, err := time.Parse(time.RFC3339, inc.ResolvedAt)
		if err != nil || from.IsZero() || !to.After(from) {
			continue
		}

		if !started.IsZero() && (from.Sub(started) > sameStart || started.Sub(from) > sameStart) {
			continue
		}

		// The list is newest first; without a start to match, the newest.
		if !ok || from.After(begin) {
			begin, end, ok = from, to.UTC(), true
			impact = impactSpan{}

			// Only what the provider said once the incident was over: an
			// earlier update may name a window it was still looking into.
			for _, u := range inc.Updates {
				if s := strings.ToLower(u.Status); s != "resolved" && s != "postmortem" {
					continue
				}

				if a, b, found := impactWindow(plain(u.Body), from, end); found {
					impact = impactSpan{a, b}

					break
				}
			}
		}
	}

	return begin, end, impact, ok
}
