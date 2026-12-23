package incident

import (
	"slices"
	"time"
)

// A provider's page can name another provider as the cause of its own
// trouble. The cause is stored with the sentence that says so, and nothing
// else makes one: not timing, not a shared supplier, not our own checks.

// Cause is the provider an incident's own status page names as its cause.
type Cause struct {
	Upstream string    `json:"upstream"` // catalog slug of a service or a supplier
	Name     string    `json:"name,omitempty"`
	Sentence string    `json:"sentence"` // the page's words
	URL      string    `json:"url,omitempty"`
	At       time.Time `json:"at,omitzero"`
	// Hidden is set by an operator: the cause is then shown nowhere.
	Hidden bool `json:"hidden,omitempty"`
}

// Mention is a sentence of the incident's text that names a provider without
// naming it as the cause.
type Mention struct {
	Upstream string    `json:"upstream"`
	Sentence string    `json:"sentence"`
	URL      string    `json:"url,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

// Denial is when the page last ruled a provider out. A sentence no newer
// than that does not name it again.
type Denial struct {
	Upstream string    `json:"upstream"`
	At       time.Time `json:"at,omitzero"`
}

// RemarkKind is what one sentence of a page says of a provider.
type RemarkKind uint8

const (
	RemarkMention RemarkKind = iota // it names the provider
	RemarkCause                     // it names the provider as the cause
	RemarkDenial                    // it outright denies that it was
	// RemarkTakenBack names nobody: the page takes back what it said before.
	RemarkTakenBack
)

// Remark is one sentence of a page's words that names a provider.
type Remark struct {
	Kind     RemarkKind
	Upstream string
	Name     string // the provider's name, for the timeline
	Sentence string
	URL      string
	At       time.Time
}

// HideCause takes the incident's cause off every page. It reports whether
// there was one to hide. What it changes is copied first, so a reader of an
// earlier copy sees no change.
func (i *Incident) HideCause() bool {
	c := i.Detail.Cause
	if c == nil || c.Hidden {
		return false
	}

	hidden := *c
	hidden.Hidden = true
	i.Detail.Cause = &hidden

	i.Detail.Timeline = slices.DeleteFunc(slices.Clone(i.Detail.Timeline), func(e Entry) bool { return e.Cause == c.Upstream })
	i.Detail.Mentions = slices.DeleteFunc(slices.Clone(i.Detail.Mentions), func(m Mention) bool { return m.Upstream == c.Upstream })

	return true
}

// HideCause hides the cause of an open incident the manager holds, and
// returns a copy of it.
func (m *Manager) HideCause(id uint64) (Incident, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, s := range m.st {
		if s.open != nil && s.open.ID == id && s.open.HideCause() {
			return clone(s.open), true
		}
	}

	// A closed one is remembered too: opened again, it keeps the cause hidden.
	for _, set := range m.sets {
		for _, inc := range set.closed {
			if inc.ID == id && inc.HideCause() {
				return clone(inc), true
			}
		}

		for _, s := range set.tracks {
			if s.open.ID == id && s.open.HideCause() {
				return clone(s.open), true
			}
		}
	}

	return Incident{}, false
}

// remark applies what the page's words say, oldest first, and reports whether
// the incident changed. The same words read again change nothing.
func remark(inc *Incident, remarks []Remark, now time.Time) bool {
	d := &inc.Detail
	changed := false

	denied := func(r Remark) int {
		return slices.IndexFunc(d.Denials, func(x Denial) bool { return x.Upstream == r.Upstream })
	}

	for _, r := range remarks {
		said := " says " + r.Name + " was not the cause: “"

		// Whoever was named before this update is named no more.
		if r.Kind == RemarkTakenBack {
			c := d.Cause
			if c == nil || !r.At.After(c.At) {
				continue
			}

			r.Kind, r.Upstream, r.Name = RemarkDenial, c.Upstream, c.Name
			said = " no longer names " + r.Name + " as the cause: “"
		}

		i := denied(r)

		switch r.Kind {
		case RemarkDenial:
			if i >= 0 && !r.At.After(d.Denials[i].At) {
				continue
			}

			if i < 0 {
				d.Denials = append(d.Denials, Denial{Upstream: r.Upstream, At: r.At})
			} else {
				d.Denials[i].At = r.At
			}

			changed = true

			if c := d.Cause; c != nil && c.Upstream == r.Upstream && !r.At.Before(c.At) {
				d.Cause = nil
				d.Timeline = append(d.Timeline, Entry{
					At: now, Tone: ToneOfficial,
					Text: inc.ServiceName + said + r.Sentence + "”",
				})
			}
		case RemarkCause:
			// One cause is kept, unless a later update takes it back or
			// names another provider.
			later := d.Cause != nil && !d.Cause.Hidden && d.Cause.Upstream != r.Upstream && r.At.After(d.Cause.At)
			if d.Cause != nil && !later || i >= 0 && !d.Denials[i].At.Before(r.At) {
				continue
			}

			at := r.At
			if at.IsZero() {
				at = now
			}

			d.Cause = &Cause{Upstream: r.Upstream, Name: r.Name, Sentence: r.Sentence, URL: r.URL, At: at}
			d.Mentions = slices.DeleteFunc(d.Mentions, func(x Mention) bool { return x.Upstream == r.Upstream })
			d.Timeline = append(d.Timeline, Entry{
				At: now, Tone: ToneOfficial, Cause: r.Upstream,
				Text: inc.ServiceName + " named " + r.Name + " as the cause: “" + r.Sentence + "”",
			})
			changed = true
		case RemarkMention:
			if d.Cause != nil && d.Cause.Upstream == r.Upstream {
				continue
			}

			// The newest sentence that names the provider.
			m := Mention{Upstream: r.Upstream, Sentence: r.Sentence, URL: r.URL, At: r.At}

			switch j := slices.IndexFunc(d.Mentions, func(x Mention) bool { return x.Upstream == r.Upstream }); {
			case j < 0:
				d.Mentions = append(d.Mentions, m)
				changed = true
			case r.At.After(d.Mentions[j].At):
				d.Mentions[j] = m
				changed = true
			}
		}
	}

	return changed
}

// closedIs reports whether the closing words of the page are this incident's.
func closedIs(inc *Incident, title string, started time.Time) bool {
	vendor := inc.Detail.VendorStarted
	if vendor.IsZero() {
		vendor = inc.OfficialStartedAt
	}

	if !vendor.IsZero() && !started.IsZero() && vendor.Sub(started).Abs() <= 2*time.Minute {
		return true
	}

	// The same title, on an incident that began about when ours did.
	return inc.Detail.OfficialTitle != "" && titled(title) == inc.Detail.OfficialTitle &&
		started.After(inc.StartedAt.Add(-time.Hour))
}
