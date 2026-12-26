package web

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/vendor"
)

// The incident list: one row for one incident, however many services it
// touched, grouped by the UTC day it began, and narrowed by the filters in
// the address.

// listFilter is what the address of the list asks for. A value the list does
// not know is left out of it, so that the address of a filtered page has one
// form and the page cache is not filled with others.
type listFilter struct {
	Service  string // slug
	Category catalog.Category
	Severity string
	From, To time.Time // whole UTC days, both inside; zero for no limit
}

// listSeverities are the severities the list can be narrowed to, worst first.
var listSeverities = []option{
	{Value: "major", Label: "Major outage"}, {Value: "partial", Label: "Partial outage"},
	{Value: "degraded", Label: "Degraded"}, {Value: "minor", Label: "Minor"},
}

// option is one choice of a filter.
type option struct {
	Value, Label string
	On           bool
}

const dayParam = "2006-01-02"

func filterOf(q url.Values, s *engine.Snapshot, now time.Time) listFilter {
	var f listFilter

	if v := s.Service(q.Get("service")); v != nil && v.Def.Slug == q.Get("service") {
		f.Service = v.Def.Slug
	}

	if c := catalog.Category(q.Get("category")); slices.Contains(catalog.Categories, c) {
		f.Category = c
	}

	if sev := q.Get("severity"); slices.ContainsFunc(listSeverities, func(o option) bool { return o.Value == sev }) {
		f.Severity = sev
	}

	// The list goes back 90 days; no other day can hold anything.
	today := now.UTC().Truncate(24 * time.Hour)
	day := func(raw string) time.Time {
		at, err := time.Parse(dayParam, raw)
		if err != nil || at.After(today) || today.Sub(at) > 120*24*time.Hour {
			return time.Time{}
		}

		return at
	}

	f.From, f.To = day(q.Get("from")), day(q.Get("to"))
	if !f.From.IsZero() && !f.To.IsZero() && f.To.Before(f.From) {
		f.From, f.To = f.To, f.From
	}

	return f
}

// Any reports whether the list is narrowed at all.
func (f listFilter) Any() bool { return f != listFilter{} }

// FromDay and ToDay are the limits as a date field takes them.
func (f listFilter) FromDay() string { return dayOf(f.From) }

// ToDay is the last day of the filter.
func (f listFilter) ToDay() string { return dayOf(f.To) }

func dayOf(t time.Time) string {
	if t.IsZero() {
		return ""
	}

	return t.Format(dayParam)
}

// address is the address of one page of the list under the filter.
func (f listFilter) address(page int) string {
	q := url.Values{}

	for _, p := range [][2]string{
		{"service", f.Service}, {"category", string(f.Category)}, {"severity", f.Severity}, {"from", f.FromDay()}, {"to", f.ToDay()},
	} {
		if p[1] != "" {
			q.Set(p[0], p[1])
		}
	}

	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}

	if len(q) == 0 {
		return "/incidents"
	}

	return "/incidents?" + q.Encode()
}

// allows reports whether one service's incident passes the filter.
func (f listFilter) allows(inc *incident.Incident, def *catalog.Service, now time.Time) bool {
	switch {
	case f.Service != "" && (inc.Service != f.Service || inc.Detail.Other != ""):
		return false
	case f.Category != "" && (def == nil || def.Category != f.Category || inc.Detail.Other != ""):
		return false
	case f.Severity != "" && severityKey(inc) != f.Severity:
		return false
	}

	if f.From.IsZero() && f.To.IsZero() {
		return true
	}

	from, to := listAt(inc), now
	if !inc.Open() {
		to = inc.Ended()
	}

	return (f.From.IsZero() || !to.Before(f.From)) && (f.To.IsZero() || from.Before(f.To.Add(24*time.Hour)))
}

// listLevel is the level a row stands for, as LevelWord says it.
func listLevel(inc *incident.Incident) status.Status {
	if inc.Recovering() {
		return inc.Severity
	}

	return inc.Level()
}

// severityKey is the severity the list shows an incident with.
func severityKey(inc *incident.Incident) string {
	if inc.Minor() {
		return "minor"
	}

	return strings.TrimSuffix(listLevel(inc).Slug(), "-outage")
}

// listRow is one row of the list: one incident, and the names of the other
// services it touched.
type listRow struct {
	incidentRow

	Also []serviceLink
}

// AlsoNames is the other services in words: "Cursor", "Cursor and Codex".
func (r listRow) AlsoNames() string {
	names := make([]string, 0, len(r.Also))
	for _, a := range r.Also {
		names = append(names, a.Name)
	}

	if len(names) > 4 {
		names = append(names[:3:3], strconv.Itoa(len(names)-3)+" more services")
	}

	switch n := len(names); n {
	case 0:
		return ""
	case 1:
		return names[0]
	default:
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
}

// AlsoLine says which other services the incident touched.
func (r listRow) AlsoLine() string {
	names := r.AlsoNames()

	switch {
	case names == "":
		return ""
	case r.I.Open():
		return "Also affects " + names
	}

	return "Also affected " + names
}

// dayGroup is the incidents that began on one UTC day, or those whose start is
// not known.
type dayGroup struct {
	Label string // "Today", "Yesterday", "Fri 18 Dec 2026"
	Date  string // 2026-12-18; "" where the start is not known
	Rows  []listRow
}

// listRows makes one row of every incident that passes the filter. The
// incidents of several services that are one incident of a vendor are one
// row, under the service that passes the filter and, among those, the one
// whose page it is. An incident joins another's row only where nothing is
// lost by it: the row names its service (affectsAlso), or it is listed as
// another product's. One we measured always has a row of its own. The other
// services a row names are left to nameAlso.
func (w *Web) listRows(s *engine.Snapshot, f listFilter, now time.Time) []listRow {
	defs := make(map[uint32]*catalog.Service, len(s.Services))
	for _, v := range s.Services {
		defs[v.Def.ID] = v.Def
	}

	var out []listRow

	at := map[string]int{} // by vendor's incident: its row

	for _, row := range incidentRows(s) {
		if !f.allows(row.I, defs[row.I.ServiceID], now) {
			continue
		}

		// A long-running event is a row of its own section.
		if row.I.Detail.Vendor == nil || row.I.Detail.LongRunning || !row.I.FromOfficial() {
			out = append(out, listRow{incidentRow: row})

			continue
		}

		key := row.I.Detail.Vendor.Key

		n, seen := at[key]

		switch {
		case !seen:
			at[key] = len(out)
			out = append(out, listRow{incidentRow: row})
		case outranks(row.I, out[n].I, defs) && w.said(row.I, out[n].I, defs):
			out[n].incidentRow = row
		case !outranks(row.I, out[n].I, defs) && w.said(out[n].I, row.I, defs):
		default:
			out = append(out, listRow{incidentRow: row})
		}
	}

	// By when each began, which for a vendor's incident is its own time.
	slices.SortStableFunc(out, func(a, b listRow) int { return listAt(b.I).Compare(listAt(a.I)) })

	return out
}

// nameAlso puts the other services on rows. It is asked for the rows of the
// page that is shown alone: it goes through every service for each of them.
func (w *Web) nameAlso(s *engine.Snapshot, rows []listRow) {
	for n := range rows {
		if inc := rows[n].I; inc.Detail.Vendor != nil && !inc.Detail.LongRunning {
			rows[n].Also = w.affectsAlso(s, inc)
		}
	}
}

// said reports whether the row of one incident tells all of another one that
// is the same incident of the vendor.
func (w *Web) said(row, other *incident.Incident, defs map[uint32]*catalog.Service) bool {
	d := defs[other.ServiceID]
	r := w.recordOf(row)

	return other.Detail.Other != "" || other.ServiceID == row.ServiceID || r != nil && d != nil && vendor.Touches(r, d) == vendor.Named
}

// outranks reports whether a names a shared incident better than b: one of the
// service itself before one of another product, an open one before a closed
// one, the service whose page it is before a guest on it, and the worse one.
func outranks(a, b *incident.Incident, defs map[uint32]*catalog.Service) bool {
	guest := func(i *incident.Incident) bool {
		d := defs[i.ServiceID]

		return d != nil && d.Official != nil && d.Official.Owner != ""
	}

	switch {
	case (a.Detail.Other == "") != (b.Detail.Other == ""):
		return a.Detail.Other == ""
	case a.Open() != b.Open():
		return a.Open()
	case guest(a) != guest(b):
		return !guest(a)
	}

	return listLevel(a) > listLevel(b)
}

// listAt is when an incident of the list began, as its row says it. One that
// was already open and whose start is not known is placed at our reading.
func listAt(inc *incident.Incident) time.Time {
	if at, known := inc.Began(); known {
		return at
	}

	return inc.StartedAt
}

// byDay groups rows, newest first, by the UTC day they began. One that was
// already open and whose start is not known stands under no day (I46): those
// are the last group.
func byDay(rows []listRow, now time.Time) []dayGroup {
	today := now.UTC().Truncate(24 * time.Hour)

	var (
		out     []dayGroup
		undated []listRow
	)

	for _, r := range rows {
		began, known := r.I.Began()
		if !known {
			undated = append(undated, r)

			continue
		}

		d := began.UTC().Truncate(24 * time.Hour)
		date := d.Format(dayParam)

		if n := len(out); n == 0 || out[n-1].Date != date {
			name := d.Format("Mon 2 Jan 2006")

			switch today.Sub(d) {
			case 0:
				name = "Today, " + d.Format("2 Jan 2006")
			case 24 * time.Hour:
				name = "Yesterday, " + d.Format("2 Jan 2006")
			}

			out = append(out, dayGroup{Label: name, Date: date})
		}

		out[len(out)-1].Rows = append(out[len(out)-1].Rows, r)
	}

	if len(undated) > 0 {
		out = append(out, dayGroup{Label: strings.ToUpper(alreadyOpenNote[:1]) + alreadyOpenNote[1:], Rows: undated})
	}

	return out
}

// filterForm is the choices of the filter form: every service and category
// that has an incident in the list, and every severity.
func filterForm(s *engine.Snapshot, f listFilter) map[string]any {
	has, cats := map[string]bool{f.Service: true}, map[catalog.Category]bool{f.Category: true}

	for _, row := range incidentRows(s) {
		if row.I.Detail.Other == "" {
			has[row.I.Service] = true
		}
	}

	var services, categories []option

	for _, v := range s.Services {
		if has[v.Def.Slug] {
			services = append(services, option{Value: v.Def.Slug, Label: v.Def.FullName(), On: v.Def.Slug == f.Service})
			cats[v.Def.Category] = true
		}
	}

	slices.SortFunc(services, func(a, b option) int { return strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)) })

	for _, c := range catalog.Categories {
		if cats[c] {
			categories = append(categories, option{Value: string(c), Label: c.Plural(), On: c == f.Category})
		}
	}

	severities := slices.Clone(listSeverities)
	for i := range severities {
		severities[i].On = severities[i].Value == f.Severity
	}

	return map[string]any{"F": f, "Services": services, "Categories": categories, "Severities": severities}
}
