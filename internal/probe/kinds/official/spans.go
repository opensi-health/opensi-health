package official

// When an incident began, stopped and began again, read from the times of its
// updates. A page's own started_at and resolved_at are typed by people, and
// may be of the first close of an incident that was opened again.

import (
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// update is one update of an incident in a page's JSON.
type update struct {
	Status    string `json:"status"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	DisplayAt string `json:"display_at"`
}

// at is the time the page shows for the update.
func (u update) at() time.Time {
	for _, s := range []string{u.DisplayAt, u.CreatedAt} {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC()
		}
	}

	return time.Time{}
}

// mark is a moment at which a page says that an incident is over, or that it
// is not.
type mark struct {
	at   time.Time
	over bool
}

// marks are what the updates say, oldest first. A postmortem says neither.
func (i incident) marks() []mark {
	var out []mark

	for _, u := range i.Updates {
		s, at := strings.ToLower(u.Status), u.at()
		if at.IsZero() || s == "" || s == "postmortem" {
			continue
		}

		out = append(out, mark{at, s == "resolved" || s == "completed" || s == "closed"})
	}

	return ordered(out)
}

// ordered sorts marks by time; at one moment "not over" comes first, as it
// must have been said before the close.
func ordered(list []mark) []mark {
	slices.SortStableFunc(list, func(a, b mark) int {
		switch {
		case !a.at.Equal(b.at):
			return a.at.Compare(b.at)
		case a.over == b.over:
			return 0
		case b.over:
			return -1
		}

		return 1
	})

	return list
}

// spansOf reads the stretches of an incident that began at start: each ends at
// the first word that it is over after the last that it is not, so a note
// added after the end is no later end, and the time between a close and the
// next opening is in none. open is set when the last stretch has no end.
func spansOf(start time.Time, list []mark) (spans []probe.Span, open bool) {
	cur := probe.Span{From: start}
	open = true

	for _, m := range list {
		switch {
		case open && m.over && m.at.After(cur.From):
			cur.To, open = m.at, false
			spans = append(spans, cur)
		case !open && !m.over:
			cur, open = probe.Span{From: m.at}, true
		}
	}

	if open {
		spans = append(spans, cur)
	}

	return spans, open
}

// stretches are the earlier stretches of an open incident that was opened
// again, and when the latest began; nothing for one that never closed.
func (i incident) stretches() (earlier []probe.Span, since time.Time) {
	spans, open := spansOf(i.started(), i.marks())
	if !open || len(spans) < 2 {
		return nil, time.Time{}
	}

	last := len(spans) - 1

	return spans[:last], spans[last].From
}

// ended are the stretches of a closed incident. Where its updates give no
// close that held, the page's resolved_at is taken, unless an update that
// says it is not over is later: then its end is not known.
func (i incident) ended(resolvedAt string) ([]probe.Span, bool) {
	marks := i.marks()

	spans, open := spansOf(i.started(), marks)
	if !open {
		return spans, true
	}

	at, err := time.Parse(time.RFC3339, resolvedAt)
	last := len(spans) - 1

	if err != nil || spans[last].From.IsZero() || !at.After(spans[last].From) ||
		slices.ContainsFunc(marks, func(m mark) bool { return !m.over && m.at.After(at) }) {
		return nil, false
	}

	spans[last].To = at.UTC()

	return spans, true
}
