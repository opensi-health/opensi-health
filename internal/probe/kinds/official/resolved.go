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
				c.said = probe.UnpackWords(words.Pack()).Updates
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
			if begin, end, impact, ok := resolvedNotice(body, c.n); ok {
				c.found = true
				c.ended = probe.Ended{ID: id, Title: c.n.Title, Started: begin, End: end, ImpactStart: impact.from, ImpactEnd: impact.to}
				words := saidIn(body, c.n.Title, begin, false)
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

// resolvedNotice is resolvedIn for an incident of the summary's list: by the
// page's own id where both give one, else by title and start.
func resolvedNotice(body []byte, n probe.Notice) (begin, end time.Time, impact impactSpan, ok bool) {
	if !probe.MadeKey(n.ID) {
		var doc struct {
			Incidents []map[string]json.RawMessage `json:"incidents"`
		}

		if json.Unmarshal(body, &doc) != nil {
			return time.Time{}, time.Time{}, impactSpan{}, false
		}

		id, _ := json.Marshal(n.ID)

		for _, inc := range doc.Incidents {
			if string(inc["id"]) != string(id) {
				continue
			}

			var name string

			_ = json.Unmarshal(inc["name"], &name)
			one, _ := json.Marshal(map[string]any{"incidents": []any{inc}})

			return resolvedIn(one, name, time.Time{})
		}
	}

	return resolvedIn(body, n.Title, n.Started)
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
