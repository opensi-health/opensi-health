// Package vendor holds incidents as the vendor's own status page tells them:
// its title, its updates with their times, the parts it names, and the times
// it says people were affected. There is one record for one incident of a
// page, however many services of ours the page covers.
//
// A record never decides a status. The official prober and the engine do
// that; what is here is what a page about an incident shows.
package vendor

import (
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// Where the times people were affected come from (Incident.ImpactFrom).
const (
	// FromText: a sentence of the vendor's update states them.
	FromText = "text"
	// FromPage: the vendor's list has a field for each, and its page says
	// "Incident began at ... and ended at ...".
	FromPage = "page"
)

// How a record came to be read (Incident.Origin).
const (
	OriginRead   = "read"   // by the reader, from the page's list
	OriginImport = "import" // stored by hand from the page's history
)

// Update is one thing the vendor posted about an incident.
type Update struct {
	At time.Time `json:"at"`
	// State is the vendor's own word for it, in lower case ("resolved");
	// "" when the page gives none.
	State string `json:"state,omitempty"`
	Text  string `json:"text"`
}

// Incident is one incident of a vendor's status page.
type Incident struct {
	// Page is the host of the status page and VendorID what the page calls
	// the incident, in the form the status reading gives it
	// (probe.Notice.ID). The two are the record's key. Also are the other
	// ids the page gives the same incident.
	Page     string
	VendorID string
	Also     []string

	URL   string // the incident's own page at the vendor, https, or ""
	Title string
	// Level is the vendor's own word for how bad it was ("major",
	// "service_disruption"), "" when it gives none.
	Level string
	// Parts are the parts of the vendor's product the page names. PartIDs
	// are their identifiers, on a page that has them.
	Parts   []string
	PartIDs []string

	// PostedAt is the time of the vendor's first post, and ResolvedAt that of
	// the post that closed it; zero when the page gives none, and ResolvedAt
	// also while it is open. Both are posting times: they do not say when
	// people were affected.
	PostedAt   time.Time
	ResolvedAt time.Time

	// ImpactStart and ImpactEnd are when people were affected, only where the
	// vendor states it plainly. ImpactEnd is zero when only the start is
	// stated. ImpactText is the sentence that states them (FromText).
	ImpactStart time.Time
	ImpactEnd   time.Time
	ImpactFrom  string
	ImpactText  string

	Updates []Update // oldest first

	// Maintenance is set on a planned maintenance: it is no outage.
	Maintenance bool

	Origin string
	// FirstReadAt is when we first read the record, and ReadAt when we last
	// read it from the vendor's page.
	FirstReadAt time.Time
	ReadAt      time.Time
	storedAt    time.Time // the ReadAt that was last given to be stored
	loaded      bool      // from the store, and not read since: see ReadSinceStart

	// partial is set on a reading that may lack updates the vendor posted: a
	// feed that gives only the newest state, or an entry for each update and
	// no more than so many entries.
	partial bool
}

// How much of a record is kept.
const (
	updatesMax  = 60
	updateRunes = 4000
	titleRunes  = 300
	partsMax    = probe.PartsMax
)

// Key names the record among all vendors' incidents.
func (i *Incident) Key() string { return i.Page + "/" + i.VendorID }

// Open reports whether the vendor has not closed the incident.
func (i *Incident) Open() bool { return i.ResolvedAt.IsZero() }

// ReadSinceStart reports whether the record was read since this process
// started. Until then ReadAt is a time it was read, and may not be the last:
// that is stored once a day (saveEvery).
func (i *Incident) ReadSinceStart() bool { return !i.loaded }

// Is reports whether the page calls the incident by that id.
func (i *Incident) Is(id string) bool {
	return id != "" && (id == i.VendorID || slices.Contains(i.Also, id))
}

// FirstPost is the time of the vendor's first post, zero when it is not known:
// a page may give an earlier start (PostedAt).
func (i *Incident) FirstPost() time.Time {
	for _, u := range i.Updates {
		if !u.At.IsZero() {
			// A feed that gives the newest state only: PostedAt is not known.
			if i.PostedAt.IsZero() {
				return time.Time{}
			}

			return u.At
		}
	}

	return time.Time{}
}

// Reopened reports whether the vendor posted more about the incident after it
// had closed it: it was opened again, or closed more than once.
func (i *Incident) Reopened() bool {
	shut, said := false, false

	for _, u := range i.Updates {
		switch {
		case after(u.State):
		case closing(u.State):
			if shut && said {
				return true
			}

			shut = true
		case shut && u.State != "":
			return true
		case shut:
			said = true
		}
	}

	return false
}

// HasImpact reports whether the vendor stated when people were affected,
// from start to end.
func (i *Incident) HasImpact() bool {
	return !i.ImpactStart.IsZero() && i.ImpactEnd.After(i.ImpactStart)
}

// closing are the states that end an incident. A later update with any other
// state opens it again.
func closing(state string) bool {
	switch strings.ToLower(state) {
	case "resolved", "completed", "postmortem", "closed", "available":
		return true
	}

	return false
}

// after reports whether a state says something that comes after the close:
// a postmortem does not move the time the incident ended.
func after(state string) bool { return strings.EqualFold(state, "postmortem") }

// settle puts the updates in order, bounds what is kept, and works out from
// them when the vendor first posted and when it closed the incident. started
// and resolved are the page's own fields for those, zero when it has none.
//
// The updates decide the end: a page's resolved field can keep the time of
// the first close of an incident that was opened again.
func (i *Incident) settle(started, resolved time.Time) {
	i.Title = clip(i.Title, titleRunes)

	slices.SortStableFunc(i.Updates, func(a, b Update) int { return a.At.Compare(b.At) })

	i.Updates = slices.DeleteFunc(i.Updates, func(u Update) bool { return u.Text == "" && u.State == "" })
	for n := range i.Updates {
		i.Updates[n].Text = clip(i.Updates[n].Text, updateRunes)
	}

	if len(i.Updates) > updatesMax {
		// The first post says when it began; the newest say how it ended.
		i.Updates = append(i.Updates[:1:1], i.Updates[len(i.Updates)-updatesMax+1:]...)
	}

	if len(i.Parts) > partsMax {
		i.Parts = i.Parts[:partsMax]
	}

	i.PostedAt = started

	for _, u := range i.Updates {
		if !u.At.IsZero() {
			if i.PostedAt.IsZero() || u.At.Before(i.PostedAt) {
				i.PostedAt = u.At
			}

			break
		}
	}

	i.ResolvedAt = resolved

	stated := slices.ContainsFunc(i.Updates, func(u Update) bool { return u.State != "" })
	if !stated {
		return
	}

	i.ResolvedAt = time.Time{}

	for _, u := range i.Updates {
		switch {
		case u.State == "", after(u.State) && !i.ResolvedAt.IsZero():
		case closing(u.State):
			// A second closing post about one close does not move it.
			if i.ResolvedAt.IsZero() {
				if i.ResolvedAt = u.At; u.At.IsZero() {
					i.ResolvedAt = resolved
				}
			}
		default:
			i.ResolvedAt = time.Time{}
		}
	}
}

// Merge is a record after another reading of it. What the vendor's page says
// now replaces what it said. On a page whose list may leave updates out, those
// it no longer gives are kept.
func Merge(old, now Incident) Incident {
	out := now

	out.FirstReadAt = old.FirstReadAt
	if out.FirstReadAt.IsZero() || (!now.FirstReadAt.IsZero() && now.FirstReadAt.Before(out.FirstReadAt)) {
		out.FirstReadAt = now.FirstReadAt
	}

	if now.partial {
		out.partial = false
		ups := slices.Clone(now.Updates)

		for _, u := range old.Updates {
			gone := !slices.ContainsFunc(ups, func(x Update) bool {
				return x.At.Equal(u.At) || (x.Text == u.Text && x.State == u.State)
			})
			if gone && !u.At.IsZero() {
				ups = append(ups, u)
			}
		}

		out.Updates = ups
		out.settle(old.PostedAt, now.ResolvedAt)

		if old.PostedAt.IsZero() && now.PostedAt.IsZero() {
			out.PostedAt = time.Time{} // still not known
		}

		// The window is worked out from all that is held now.
		if out.ImpactFrom == FromText {
			out.ImpactStart, out.ImpactEnd, out.ImpactFrom, out.ImpactText = time.Time{}, time.Time{}, "", ""
		}

		out.readImpact()
	}

	if out.URL == "" {
		out.URL = old.URL
	}

	for _, id := range old.Also {
		if !out.Is(id) {
			out.Also = append(slices.Clip(out.Also), id)
		}
	}

	if out.Level == "" {
		out.Level = old.Level
	}

	if len(out.Parts) == 0 {
		out.Parts, out.PartIDs = old.Parts, old.PartIDs
	}

	// A page's own fields that once gave the times have not taken them back by
	// leaving them out, unless it opened the incident again. What was read from
	// its words is what they say now.
	if out.ImpactStart.IsZero() && old.ImpactFrom == FromPage && (!out.Open() || old.Open()) {
		out.ImpactStart, out.ImpactEnd, out.ImpactFrom, out.ImpactText = old.ImpactStart, old.ImpactEnd, old.ImpactFrom, old.ImpactText
	}

	return out
}

// Same reports whether two readings of a record say the same. When it was
// read does not count.
func Same(a, b Incident) bool {
	return a.Key() == b.Key() && a.URL == b.URL && a.Title == b.Title && a.Level == b.Level && a.Maintenance == b.Maintenance &&
		a.PostedAt.Equal(b.PostedAt) && a.ResolvedAt.Equal(b.ResolvedAt) &&
		a.ImpactStart.Equal(b.ImpactStart) && a.ImpactEnd.Equal(b.ImpactEnd) && a.ImpactFrom == b.ImpactFrom && a.ImpactText == b.ImpactText &&
		slices.Equal(a.Also, b.Also) && slices.Equal(a.Parts, b.Parts) && slices.Equal(a.PartIDs, b.PartIDs) &&
		slices.EqualFunc(a.Updates, b.Updates, func(x, y Update) bool {
			return x.At.Equal(y.At) && x.State == y.State && x.Text == y.Text
		})
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}

	return a
}

// clip cuts s to at most n characters, ending a cut one with an ellipsis.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}

	return s
}
