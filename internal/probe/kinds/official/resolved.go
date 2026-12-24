package official

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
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

// closing is what the prober remembers of one incident of a page: while it
// is open, and then, once the page no longer lists it, when the page's own
// list says it ended.
type closing struct {
	n     probe.Notice // as the summary last listed it
	reads int          // readings since it first appeared
	said  []probe.Said // what the page wrote about it
	began time.Time    // the start the list gives
	tries int          // readings that asked for its end

	found  bool
	ended  probe.Ended
	closed string // what the page wrote once it was over, packed
	left   int
}

// resolve adds to a reading what the page's incident list says that its
// summary does not: the words written about each open incident, and about
// those it has just closed, and when they ended.
//
// A summary lists only what is open, so the end time of an incident is in the
// page's incident list. Without it an incident nobody measured would end when
// we happened to read "no problem", which can be much later.
//
// The list is asked for when an incident first appears, on every fifth
// reading after, and on the readings after it is gone from the summary. Never
// while nothing is open. A list that cannot be read changes nothing of the
// reading.
func (p *prober) resolve(ctx context.Context, m *catalog.Monitor, target string, state *probe.OfficialState) {
	if (m.Format != "statuspage" && m.Format != "incidentio") || !strings.HasSuffix(target, "summary.json") || !state.Listed {
		return
	}

	open := probe.UnpackNotices(state.Notices)
	// Maintenance is not a problem, and nothing to find a cause of.
	bad := severity[state.State] >= severity[probe.OfficialDegraded]

	p.mu.Lock()

	seen := p.seen[m.ID]
	if seen == nil {
		seen = map[string]*closing{}
		p.seen[m.ID] = seen
	}

	ask := false
	listed := map[string]bool{}

	for _, n := range open {
		listed[n.ID] = true

		c := seen[n.ID]
		if c == nil || c.found {
			c = &closing{n: n}
			seen[n.ID] = c
		} else {
			c.n, c.reads = n, c.reads+1
		}

		ask = ask || bad && c.reads%saidEvery == 0
	}

	for id, c := range seen {
		if listed[id] || c.found {
			continue
		}

		if c.tries++; c.tries > listTries {
			delete(seen, id)
		} else {
			ask = true
		}
	}
	p.mu.Unlock()

	var body []byte

	if ask {
		list := strings.TrimSuffix(target, "summary.json") + "incidents.json"

		r, b := kit.Fetch(ctx, p.d, m, func(ctx context.Context) (*http.Request, error) {
			req, err := kit.Request(ctx, http.MethodGet, list, nil)
			if err != nil {
				return nil, err
			}

			req.Header.Set("Accept", "application/json")

			return req, nil
		}, bodyLimit)
		if r.Class == probe.OK {
			body = b
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	var (
		ended []probe.Ended
		last  *closing // the newest of those just closed
	)

	for i, n := range open {
		c := seen[n.ID]
		if c == nil {
			continue
		}

		if body != nil {
			if words := saidIn(body, n.Title, n.Started, true); words.Pack() != "" {
				c.said, c.began = probe.UnpackWords(words.Pack()).Updates, words.Started
			}
		}

		// The list may date the first update before the summary's start.
		if !c.began.IsZero() && (n.Started.IsZero() || c.began.Before(n.Started)) {
			open[i].Started = c.began

			if n.Title == state.IncidentTitle {
				state.IncidentStarted = c.began
			}
		}

		if !bad {
			continue
		}

		open[i].Updates = c.said

		if n.Title == state.IncidentTitle && len(c.said) > 0 {
			state.Said = probe.Words{Title: n.Title, Started: n.Started, Updates: c.said}.Pack()
		}
	}

	state.Notices = probe.PackNotices(open)

	for id, c := range seen {
		if listed[id] {
			continue
		}

		if !c.found && body != nil {
			if e, ok := resolvedNotice(body, c.n); ok {
				c.found, c.ended = true, e
				c.ended.ID, c.ended.Title = id, c.n.Title
				words := saidIn(body, c.n.Title, e.Started, false)
				c.closed, c.ended.Updates, c.left = words.Pack(), words.Updates, listRepeats
			}
		}

		if !c.found {
			continue
		}

		ended = append(ended, c.ended)

		if last == nil || c.ended.End.After(last.ended.End) {
			last = c
		}

		if c.left--; c.left <= 0 {
			delete(seen, id)
		}
	}

	slices.SortFunc(ended, func(a, b probe.Ended) int { return b.End.Compare(a.End) })
	state.Ended = probe.PackEnded(ended)

	if last != nil && len(open) == 0 {
		e := last.ended
		state.ResolvedTitle, state.ResolvedStarted, state.ResolvedAt = e.Title, e.Started, e.End
		state.ResolvedImpactStart, state.ResolvedImpactEnd = e.ImpactStart, e.ImpactEnd
		state.ClosedSaid = last.closed
	}
}

// resolvedNotice is closedIn for an incident of the summary's list: by the
// page's own id where both give one, else by title and start.
func resolvedNotice(body []byte, n probe.Notice) (probe.Ended, bool) {
	if !probe.MadeKey(n.ID) {
		if e, listed, ok := closedIn(body, func(i incident) bool { return i.ID == n.ID }); listed {
			return e, ok
		}
	}

	e, _, ok := closedIn(body, sameNotice(n.Title, n.Started))

	return e, ok
}

// sameNotice finds an incident by its title and, where one is known, start.
func sameNotice(title string, started time.Time) func(incident) bool {
	return func(i incident) bool {
		// A whole platform's title may open with the components' names.
		return (i.Name == title || strings.HasSuffix(title, ": "+i.Name)) && (started.IsZero() || i.beganAt(started))
	}
}

// resolvedIn finds, in a page's incident list, the closed incident of that
// title that began at started, and returns when it began and ended, and the
// window of impact its updates state.
func resolvedIn(body []byte, title string, started time.Time) (begin, end time.Time, impact impactSpan, ok bool) {
	e, _, ok := closedIn(body, sameNotice(title, started))

	return e.Started, e.End, impactSpan{e.ImpactStart, e.ImpactEnd}, ok
}

// closedIn finds the newest closed incident of a page's list that is the one
// asked for: when it began and ended by its updates (incident.ended), and the
// window of impact its resolved or postmortem updates state, if any
// (impactWindow). listed says that the list holds it, open or closed. One
// whose end cannot be told is not ok.
func closedIn(body []byte, is func(incident) bool) (out probe.Ended, listed, ok bool) {
	var doc struct {
		Incidents []struct {
			incident
			ResolvedAt string `json:"resolved_at"`
		} `json:"incidents"`
	}

	if json.Unmarshal(body, &doc) != nil {
		return out, false, false
	}

	for _, inc := range doc.Incidents {
		if !is(inc.incident) {
			continue
		}

		listed = true

		if inc.open() {
			continue
		}

		spans, known := inc.ended(inc.ResolvedAt)
		if !known {
			continue
		}

		last := len(spans) - 1

		// The list is newest first; without a start to match, the newest.
		if ok && !spans[0].From.After(out.Started) {
			continue
		}

		ok = true
		out = probe.Ended{ID: inc.ID, Title: inc.Name, Started: spans[0].From, End: spans[last].To}

		if last > 0 {
			out.Earlier, out.Since = spans[:last], spans[last].From
		}

		// Only what the provider said once the incident was over: an
		// earlier update may name a window it was still looking into.
		for _, u := range inc.Updates {
			if s := strings.ToLower(u.Status); s != "resolved" && s != "postmortem" {
				continue
			}

			if a, b, found := impactWindow(plain(u.Body), out.Started, out.End); found {
				out.ImpactStart, out.ImpactEnd = a, b

				break
			}
		}
	}

	return out, listed, ok
}
