package web

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// tile is one entry of the home board or of the directory: one service, with
// its one status. A provider and its app are one service in the catalog, so
// a tile never holds two checks.
type tile struct {
	V      *engine.Service
	Name   string        // the provider and the products people know it by
	Status status.Status // the service's own
	Detail string        // the status in words
	Line   string        // the directory's second line: what it is, and Detail
	Tip    string        // said under the pointer: one line for the one check
	Note   string        // a recent incident
}

// heroDown is what the hero says is down: each provider with a problem, the
// worst first, and the line that sums them up. One provider is named
// ("Anthropic · Claude has a partial outage"); several are counted.
func heroDown(s *engine.Snapshot, now time.Time) (string, []tile) {
	var down []tile

	for _, t := range boardOf(s, now, nil) {
		if t.Status.Bad() {
			down = append(down, t)
		}
	}

	sort.SliceStable(down, func(i, j int) bool { return down[i].Status > down[j].Status })

	switch len(down) {
	case 0:
		return "", nil
	case 1:
		if v := down[0].V; !ownSays(v) {
			return capital(readingClause(v, down[0].Name)), down
		}

		return down[0].Name + " " + statusClause(down[0].Status), down
	}

	return fmt.Sprintf("%d services have a problem", len(down)), down
}

// tileOf is the tile of one service. note is its recent incident, if any.
func tileOf(v *engine.Service, now time.Time, note string) tile {
	t := tile{V: v, Name: v.Def.FullName(), Status: v.Status, Detail: v.Status.Label(), Note: note}

	t.Line = v.Def.KindLabel() + " · " + t.Detail
	t.Tip = t.Name + " · " + sourceLine(v)

	if !v.LastCheck.IsZero() {
		t.Tip += " · last check " + Ago(v.LastCheck, now)
	}

	return t
}

// tilesOf is one tile for each service of list, in its order.
func tilesOf(list []*engine.Service, now time.Time, notes map[string]string) []tile {
	out := make([]tile, 0, len(list))

	for _, v := range list {
		out = append(out, tileOf(v, now, notes[v.Def.Slug]))
	}

	return out
}

// boardOf is every service with a status, one tile each: what the board
// shows. It is also the one thing the site counts, so that the hero, the
// board and the share image never state different totals.
func boardOf(s *engine.Snapshot, now time.Time, notes map[string]string) []tile {
	return tilesOf(watched(s), now, notes)
}

// watched is every service with a status, in catalog order: the providers
// the site watches. The board and the monthly report both list these, so
// the two never count differently.
func watched(s *engine.Snapshot) []*engine.Service {
	var known []*engine.Service

	for _, v := range s.Services {
		if rated(v) {
			known = append(known, v)
		}
	}

	return known
}

// rated reports whether a service has a status now, and so counts as watched.
func rated(v *engine.Service) bool { return present(v) && v.Status != status.NoData }

// listed is every service the directory has a tile for. A service that
// nothing could give a status has a page of its own, which says so, and no
// tile: a tile is a status.
func listed(s *engine.Snapshot) []*engine.Service {
	var out []*engine.Service

	for _, v := range s.Services {
		if !noSource(v) {
			out = append(out, v)
		}
	}

	return out
}

// problems is how many tiles are not operational.
func problems(tiles []tile) int {
	n := 0

	for _, t := range tiles {
		if t.Status.Bad() {
			n++
		}
	}

	return n
}

// shownIncident is an incident's service name and title as the site shows
// them: under the name on the service's tile ("OpenAI · ChatGPT"), as its
// incident lists do, not the provider's short name.
func shownIncident(s *engine.Snapshot, inc *incident.Incident) (name, title string) {
	name, title = inc.ServiceName, incident.Title(inc)

	if inc.OtherLabel() != "" {
		return name, title
	}

	if v := s.Service(inc.Service); v != nil {
		full := v.Def.FullName()
		title = full + strings.TrimPrefix(title, inc.ServiceName)
		name = full
	}

	return name, title
}

// incidentRow is one line of an incident list: the incident it opens, and
// the name it goes by, which is the name on the service's tile.
type incidentRow struct {
	I    *incident.Incident
	Name string
	// D is the service's catalog entry, for its mark. It is nil for a service
	// that is not in the catalog any more, and for another product of the
	// provider, which is not the service's.
	D *catalog.Service
}

// incidentRows is the snapshot's incidents as a list names them, newest
// first. A row is named like the tile of its service ("OpenAI · ChatGPT"),
// so that a reader who knows the product finds the incident. An incident of
// another product on the provider's page is listed too, under that name
// ("Other Anthropic product"): it is on the page people read, and it is not
// the service's.
func incidentRows(s *engine.Snapshot) []incidentRow {
	defs := make(map[uint32]*catalog.Service, len(s.Services))
	for _, v := range s.Services {
		defs[v.Def.ID] = v.Def
	}

	out := make([]incidentRow, 0, len(s.Incidents)+len(s.Others)+len(s.LongRunning))

	for _, inc := range withOthers(s.Incidents, withOthers(s.Others, s.LongRunning)) {
		row := incidentRow{I: inc, Name: inc.ServiceName}
		if d := defs[inc.ServiceID]; d != nil {
			row.Name, row.D = d.FullName(), d
		}

		if l := inc.OtherLabel(); l != "" {
			row.Name, row.D = l, nil
		}

		out = append(out, row)
	}

	return out
}

// withOthers merges a service's own incidents and those of other products,
// both newest first, into one list newest first.
func withOthers(own, others []*incident.Incident) []*incident.Incident {
	if len(others) == 0 {
		return own
	}

	if len(own) == 0 {
		return others
	}

	all := append(append(make([]*incident.Incident, 0, len(own)+len(others)), own...), others...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].CountStart().After(all[j].CountStart()) })

	return all
}

// recentOf is the short list on a service's page: its last incidents and
// those of the provider's other products, at most five.
func recentOf(s *engine.Snapshot, v *engine.Service) []*incident.Incident {
	var others []*incident.Incident

	for _, inc := range s.Others {
		if inc.ServiceID == v.Def.ID {
			others = append(others, inc)
		}
	}

	all := withOthers(v.Recent, others)
	if len(all) > 5 {
		all = all[:5]
	}

	return all
}

// readAt is when the source that decides a service's status was last read: the
// official page's own time where the page decides it, and our last check
// anywhere else. LastCheck alone is the newest of the two, so beside "from the
// official page" it would give the page a time that is not its own.
func readAt(v *engine.Service) time.Time {
	if v.Source == engine.SourceOfficial && !v.OfficialAt.IsZero() {
		return v.OfficialAt
	}

	if v.Source == engine.SourceMeasured && !v.MeasuredAt.IsZero() {
		return v.MeasuredAt
	}

	return v.LastCheck
}

// heroChip is one of the three services the home headline asks about, as a
// chip under it: its name as people say it, its status in words, and when it
// was last checked. It leads to the page that answers for that name.
type heroChip struct {
	Href, Name, Status, Slug, Checked string
}

// heroStale is how old a service's last check may be before its chip says
// the status is unknown rather than repeat it.
const heroStale = 10 * time.Minute

// heroChips is the status of three products people know by name, on the
// first screen. A service the catalog doesn't hold is left out; one whose
// last check is older than heroStale says "Status unknown".
func heroChips(s *engine.Snapshot, now time.Time) []heroChip {
	out := make([]heroChip, 0, 3)

	for _, c := range [...]struct{ slug, name string }{{"chatgpt", "ChatGPT"}, {"claude", "Claude"}, {"cursor", "Cursor"}} {
		v := s.Service(c.slug)
		if v == nil || !v.Present() {
			continue
		}

		chip := heroChip{Href: "/is-" + c.slug + "-down", Name: c.name, Status: v.Status.Label(), Slug: v.Status.Slug()}

		if v.Status == status.NoData || v.LastCheck.IsZero() || now.Sub(v.LastCheck) > heroStale {
			chip.Status, chip.Slug = "Status unknown", status.NoData.Slug()
		} else {
			chip.Checked = "checked " + Ago(readAt(v), now)
		}

		out = append(out, chip)
	}

	return out
}
