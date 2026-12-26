package official

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// summary covers three JSON shapes with one struct:
//
//   - Atlassian Statuspage /api/v2/summary.json
//   - incident.io's copy of that endpoint, which leaves out "incidents" when
//     there are none
//   - incident.io's own /api/v1/summary (page_title, ongoing_incidents)
type summary struct {
	Status     *headline `json:"status"`
	Components []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		// Group is set on a heading over other components: its status is
		// theirs.
		Group bool `json:"group"`
	} `json:"components"`
	Incidents    []incident `json:"incidents"`
	Maintenances []incident `json:"scheduled_maintenances"`

	PageTitle  *string    `json:"page_title"`
	Ongoing    []incident `json:"ongoing_incidents"`
	InProgress []incident `json:"in_progress_maintenances"`
}

// headline is what a Statuspage says of itself as a whole.
type headline struct {
	Indicator   string `json:"indicator"`
	Description string `json:"description"`
}

// indicator and description are empty on a page with no headline.
func (h *headline) indicator() string {
	if h == nil {
		return ""
	}

	return h.Indicator
}

func (h *headline) description() string {
	if h == nil {
		return ""
	}

	return h.Description
}

type incident struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Impact      string `json:"impact"`
	WorstImpact string `json:"current_worst_impact"`
	StartedAt   string `json:"started_at"`
	CreatedAt   string `json:"created_at"`
	Components  []struct {
		Name string `json:"name"`
	} `json:"components"`
	Affected []struct {
		Name string `json:"name"`
	} `json:"affected_components"`
	Updates []update `json:"incident_updates"`
}

func (i incident) open() bool {
	switch strings.ToLower(i.Status) {
	case "resolved", "postmortem", "completed", "closed":
		return false
	}

	return true
}

// started is when the page says the incident began: the start it gives, or
// its first update where that is dated earlier. People type these times, and
// a start after the first update cannot be one.
func (i incident) started() time.Time {
	var out time.Time

	for _, s := range []string{i.StartedAt, i.CreatedAt} {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			out = t.UTC()

			break
		}
	}

	for _, u := range i.Updates {
		if at := u.at(); !at.IsZero() && (out.IsZero() || at.Before(out)) {
			out = at
		}
	}

	return out
}

// beganAt reports whether a start read before is one the page gives for it.
func (i incident) beganAt(at time.Time) bool {
	near := func(t time.Time) bool { return t.Sub(at).Abs() <= sameStart }

	for _, s := range []string{i.StartedAt, i.CreatedAt} {
		if t, err := time.Parse(time.RFC3339, s); err == nil && near(t) {
			return true
		}
	}

	return near(i.started())
}

func (i incident) touches(component string) bool {
	if component == "" {
		return true
	}

	return i.touchesAny([]string{component})
}

// touchesAny reports whether the incident names one of the components.
func (i incident) touchesAny(names []string) bool {
	for _, n := range names {
		for _, c := range i.Components {
			if strings.EqualFold(c.Name, n) {
				return true
			}
		}

		for _, c := range i.Affected {
			if strings.EqualFold(c.Name, n) {
				return true
			}
		}
	}

	return false
}

// namesComponents reports whether the page said which components the
// incident is on.
func (i incident) namesComponents() bool { return len(i.Components)+len(i.Affected) > 0 }

// titleWithComponents names the components an incident lists before its
// name, so that an incident of one product of a platform is read as that
// product's: "Workers, Queues: Events are delayed". A name that already
// holds the first of them is left as it is.
func (i incident) titleWithComponents() string {
	var names []string

	for _, c := range i.Components {
		names = append(names, c.Name)
	}

	for _, c := range i.Affected {
		if !containsFold(names, c.Name) {
			names = append(names, c.Name)
		}
	}

	if len(names) == 0 || strings.Contains(strings.ToLower(i.Name), strings.ToLower(names[0])) {
		return i.Name
	}

	return firstFew(names) + ": " + i.Name
}

// addParts adds the components the incident names to parts.
func (i incident) addParts(parts []string) []string {
	for _, c := range append(i.Components, i.Affected...) {
		if c.Name != "" && !containsFold(parts, c.Name) {
			parts = append(parts, c.Name)
		}
	}

	return parts
}

// impact is the state the incident's own impact word says, "minor" when it
// gives none.
func (i incident) impact() string {
	return impactState(firstNonEmpty(i.WorstImpact, i.Impact, "minor"))
}

// impactIn is the incident's impact on the service: one model's (or one
// route's) incident, on a page that files them that way, is degraded service
// at most.
func (i incident) impactIn(sc scope) string {
	if sc.narrow(i.Name) {
		return atMost(i.impact(), probe.OfficialDegraded)
	}

	return i.impact()
}

// notice is the incident as the list of open ones carries it.
func (i incident) notice(sc scope, title string) probe.Notice {
	n := probe.Notice{
		ID: i.ID, Title: title, Started: i.started(), Impact: markOf(firstNonEmpty(i.WorstImpact, i.Impact)),
		State: i.impactIn(sc), Parts: i.addParts(nil), Status: strings.ToLower(i.Status),
	}

	if n.ID == "" {
		n.ID = probe.NoticeKey(i.Name, n.Started)
	}

	if title != i.Name {
		n.Name = i.Name
	}

	n.Earlier, n.Since = i.stretches()

	if sc.perModel || sc.perRoute {
		n.Model = modelOf(i.Name)
	}

	return n
}

// onlyNarrow reports whether there is an open incident that counts and every
// one of them is about one model or, on a gateway's page, one route.
func onlyNarrow(list []incident, counts func(incident) bool, sc scope) bool {
	n := 0

	for _, i := range list {
		if !i.open() || !counts(i) {
			continue
		}

		if !sc.narrow(i.Name) {
			return false
		}

		n++
	}

	return n > 0
}

// impactState maps an impact or indicator word to a state. Statuspage says
// none/minor/major/critical; incident.io says degraded_performance,
// partial_outage and full_outage; components use the long words too.
func impactState(word string) string {
	switch strings.ToLower(word) {
	case "none", "operational":
		return probe.OfficialOperational
	case "minor", "degraded_performance":
		return probe.OfficialDegraded
	case "major", "partial_outage":
		return probe.OfficialPartial
	case "critical", "major_outage", "full_outage":
		return probe.OfficialMajor
	case "maintenance", "under_maintenance":
		return probe.OfficialMaintenance
	}

	return probe.OfficialUnknown
}

func parseSummary(body []byte, component string) (probe.OfficialState, error) {
	return parseSummaryIn(body, component, scope{})
}

// scope is what the catalog says of a page beyond its URL.
type scope struct {
	// components is the allow-list of the page's components that are the
	// service (catalog OfficialSpec.Components); empty counts everything.
	components []string
	// excluded are components that are not the service (catalog
	// OfficialSpec.ExcludeComponents).
	excluded []string
	// perModel is set for a page that files an incident per model.
	perModel bool
	// perRoute is set for a gateway's page that files an incident per route:
	// one upstream provider or one model.
	perRoute bool
	// whole is set for the page of a whole platform (catalog
	// OfficialSpec.Whole).
	whole bool
	// mixed is set for a page that lists other companies' parts beside the
	// service's own (catalog OfficialSpec.Mixed).
	mixed bool
}

func scopeOf(m *catalog.Monitor) scope {
	return scope{components: m.Components, excluded: m.Excluded, perModel: m.PerModel, perRoute: m.PerRoute, whole: m.Whole, mixed: m.Mixed}
}

func (sc scope) set() bool {
	return len(sc.components) > 0 || len(sc.excluded) > 0 || sc.perModel || sc.perRoute || sc.whole
}

// narrow reports whether an incident with this title is about one model or
// one route of the service, so that it says no more than degraded service.
func (sc scope) narrow(title string) bool {
	switch {
	case sc.perRoute:
		return modelOf(title) != "" || routeOf(title) != ""
	case sc.perModel:
		return modelOf(title) != ""
	}

	return false
}

// parseSummaryIn reads a summary for a service that is only part of the page.
// With an allow-list of components, an incident that names components, none
// of them on the list, is another product's: it is reported as Other and
// sets nothing else. The state is then worked out from the listed components
// and the incidents that count, since the page's own headline covers every
// product on it. A list that names no component the page has is not used: a
// renamed component must not hide every incident.
func parseSummaryIn(body []byte, component string, sc scope) (probe.OfficialState, error) {
	var s summary

	if err := json.Unmarshal(body, &s); err != nil {
		return probe.OfficialState{}, errFormat
	}

	var out probe.OfficialState

	switch {
	case s.Status != nil:
		out.State = impactState(s.Status.Indicator)
		out.Description = s.Status.Description
	case s.PageTitle != nil:
		// incident.io's own summary has no headline; the lists are the state.
		out.State = probe.OfficialOperational
		out.Description = "All Systems Operational"
	default:
		return probe.OfficialState{}, errFormat
	}

	if component != "" {
		state, found := componentState(s, component)
		if !found {
			// The page was renamed under us. Saying "unknown" is honest;
			// reporting the whole page as this product would not be.
			return probe.OfficialState{State: probe.OfficialUnknown, Description: "component not listed: " + component}, nil
		}

		out.State, out.Description = state, component+": "+strings.ReplaceAll(state, "_", " ")
	}

	allow := listed(s, sc.components)
	excluding := len(sc.excluded) > 0

	if excluding {
		for _, c := range s.Components {
			if !c.Group && !containsFold(sc.excluded, c.Name) {
				allow = append(allow, c.Name)
			}
		}
	}

	if component != "" {
		allow = nil // the component's own state is the state
	}

	counts := func(i incident) bool {
		if len(allow) == 0 {
			return i.touches(component)
		}

		return !i.namesComponents() || i.touchesAny(allow)
	}

	var (
		open       []incident
		real, test bool // an open entry that is an incident, or a test
	)

	for _, i := range append(append([]incident{}, s.Incidents...), s.Ongoing...) {
		// An entry the page titles as a test is no incident.
		if probe.TestTitle(i.Name) {
			test = test || i.open()

			continue
		}

		open, real = append(open, i), real || i.open()
	}

	// A test entry puts the page's own mark on too. With no other one open
	// and every part up, the page reports no problem.
	if test && !real && component == "" && severity[out.State] >= severity[probe.OfficialDegraded] && allUp(s) {
		out.State, out.Description = probe.OfficialOperational, onlyTests
		s.Status = &headline{Indicator: "none", Description: onlyTests}
	}

	if len(allow) > 0 {
		out.State = probe.OfficialOperational

		for _, c := range s.Components {
			state := impactState(c.Status)
			// Maintenance in one place does not change a whole platform.
			if containsFold(allow, c.Name) && !(sc.whole && state == probe.OfficialMaintenance) {
				out.State = worse(out.State, state)
			}
		}

		for _, i := range open {
			if i.open() && counts(i) {
				out.State = worse(out.State, i.impactIn(sc))
			}
		}

		out.Description = strings.Join(allow, ", ") + ": " + strings.ReplaceAll(out.State, "_", " ")

		// What is excluded has its own entry, so it is not listed here as
		// another product's.
		if excluding {
			// The page's own headline covers what is excluded too: the
			// service is never worse than it, when it says there is a
			// problem.
			if head := impactState(s.Status.indicator()); severity[head] >= severity[probe.OfficialDegraded] {
				out.State = atMost(out.State, head)
			}

			out.Description = "All Systems Operational"
			if out.State != probe.OfficialOperational {
				out.Description = s.Status.description()
			}
		}

		other, ok := latestOpen(open, func(i incident) bool { return !counts(i) })
		if ok && !excluding {
			out.OtherTitle, out.OtherStarted, out.OtherState = other.Name, other.started(), other.impact()

			var others []probe.Notice

			for _, i := range open {
				if i.open() && !counts(i) {
					others = append(others, i.notice(scope{}, i.Name))
				}
			}

			out.OtherNotices = probe.PackNotices(others)
		}
	}

	// The parts say how far a problem reaches. A mark of "critical" beside
	// parts that are up is a part of the service out, not all of it.
	partly := component == "" && !sc.mixed && partlyUp(s, allow)
	if partly {
		out.State = atMost(out.State, probe.OfficialPartial)
	}

	var (
		said, parts []string
		notices     []probe.Notice
	)

	for _, i := range open {
		if i.open() && counts(i) {
			title := i.Name
			if sc.whole {
				title = i.titleWithComponents()
			}

			n := i.notice(sc, title)
			if partly {
				n.State = atMost(n.State, probe.OfficialPartial)
			}

			notices = append(notices, n)
			said = append(said, firstNonEmpty(i.WorstImpact, i.Impact))
			parts = i.addParts(parts)
		}
	}

	out.IncidentImpact, out.IncidentParts = marks(said), strings.Join(parts, "\n")
	out.Listed, out.Notices = true, probe.PackNotices(notices)

	// The page's own headline, not one worked out here.
	if s.Status != nil && component == "" && len(allow) == 0 && impactState(s.Status.Indicator) != probe.OfficialOperational {
		out.Headline = strings.TrimSpace(s.Status.Description)
	}

	if latest, ok := latestOpen(open, counts); ok {
		out.IncidentTitle, out.IncidentStarted = latest.Name, latest.started()
		if sc.whole {
			out.IncidentTitle = latest.titleWithComponents()
		}

		// incident.io's own summary carries the impact on the incident.
		if s.Status == nil {
			out.State = worse(out.State, latest.impactIn(sc))
		}

		if sc.perModel || sc.perRoute {
			out.IncidentModel = modelOf(latest.Name)
		}

		if s.Status == nil || len(allow) > 0 {
			out.Description = latest.Name
		}
	}

	// A maintenance window that is running now. Statuspage lists it among the
	// scheduled ones with an in_progress status; incident.io has its own list.
	running := append([]incident{}, s.InProgress...)

	for _, mt := range s.Maintenances {
		if strings.EqualFold(mt.Status, "in_progress") || strings.EqualFold(mt.Status, "verifying") {
			running = append(running, mt)
		}
	}

	// A whole platform has maintenance in some place most of the time; only
	// the page's own headline says that the platform is under it.
	if sc.whole {
		running = nil
	}

	for _, mt := range running {
		if out.State != probe.OfficialOperational || !counts(mt) {
			continue
		}

		out.State, out.Description = probe.OfficialMaintenance, mt.Name
		if out.IncidentTitle == "" {
			out.IncidentTitle, out.IncidentStarted = mt.Name, mt.started()
		}
	}

	// A page that files an incident per model (or per route) says nothing
	// about the rest of the service while every open incident is about one.
	if (sc.perModel || sc.perRoute) && onlyNarrow(open, counts, sc) {
		out.State = atMost(out.State, probe.OfficialDegraded)
	}

	return out, nil
}

// onlyTests describes a page whose only open entries are titled as tests.
const onlyTests = "No open incidents but a test entry"

// allUp reports whether no part of the page has a problem.
func allUp(s summary) bool {
	for _, c := range s.Components {
		if severity[impactState(c.Status)] >= severity[probe.OfficialDegraded] {
			return false
		}
	}

	return true
}

// besideService matches a part that is about the service and not the service.
var besideService = regexp.MustCompile(`(?i)\b(docs?|documentation|web ?sites?|home ?pages?|knowledge ?base|(landing|status|marketing) pages?|blog|forums?|community|support|help cent(er|re))\b`)

// partlyUp reports whether the page's own parts say that some of the service
// works: one of them has a problem, none is fully out and one or more is up.
// Where every part is up beside an open incident, the page has not marked its
// parts, and they say nothing. With an allow-list only its parts count. A part
// whose mark we can't read may be out, and docs or a website that are up say
// nothing of the service.
func partlyUp(s summary, allow []string) bool {
	var up, hurt bool

	for _, c := range s.Components {
		if c.Group || len(allow) > 0 && !containsFold(allow, c.Name) {
			continue
		}

		switch impactState(c.Status) {
		case probe.OfficialMajor, probe.OfficialUnknown:
			return false
		case probe.OfficialPartial, probe.OfficialDegraded:
			hurt = true
		case probe.OfficialOperational:
			up = up || !besideService.MatchString(c.Name)
		}
	}

	return up && hurt
}

func componentState(s summary, component string) (string, bool) {
	for _, c := range s.Components {
		if strings.EqualFold(c.Name, component) {
			return impactState(c.Status), true
		}
	}

	return "", false
}

// listed is the part of an allow-list that the page lists among its
// components, in the page's own spelling.
func listed(s summary, allow []string) []string {
	var out []string

	for _, c := range s.Components {
		if containsFold(allow, c.Name) && !containsFold(out, c.Name) {
			out = append(out, c.Name)
		}
	}

	return out
}

func containsFold(list []string, name string) bool {
	for _, n := range list {
		if strings.EqualFold(strings.TrimSpace(n), strings.TrimSpace(name)) {
			return true
		}
	}

	return false
}

// latestOpen picks the unresolved incident that started most recently among
// those keep accepts.
func latestOpen(list []incident, keep func(incident) bool) (incident, bool) {
	var (
		best  incident
		found bool
	)

	for _, inc := range list {
		if !inc.open() || !keep(inc) {
			continue
		}

		if !found || inc.started().After(best.started()) {
			best, found = inc, true
		}
	}

	return best, found
}

var severity = map[string]int{
	probe.OfficialOperational: 0, probe.OfficialUnknown: 1, probe.OfficialMaintenance: 2,
	probe.OfficialDegraded: 3, probe.OfficialPartial: 4, probe.OfficialMajor: 5,
}

// atMost caps a state at limit; a state that is not a problem is kept.
func atMost(state, limit string) string {
	if severity[state] > severity[limit] {
		return limit
	}

	return state
}

func worse(a, b string) string {
	if severity[b] > severity[a] {
		return b
	}

	return a
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}

	return ""
}

// parseInstatus reads Instatus /summary.json.
func parseInstatus(body []byte) (probe.OfficialState, error) {
	var s struct {
		Page *struct {
			Status string `json:"status"`
		} `json:"page"`
		ActiveIncidents []struct {
			ID      string `json:"id"`
			URL     string `json:"url"`
			Status  string `json:"status"`
			Name    string `json:"name"`
			Started string `json:"started"`
			Impact  string `json:"impact"`
		} `json:"activeIncidents"`
		ActiveMaintenances []struct {
			Name  string `json:"name"`
			Start string `json:"start"`
		} `json:"activeMaintenances"`
	}

	if err := json.Unmarshal(body, &s); err != nil || s.Page == nil || s.Page.Status == "" {
		return probe.OfficialState{}, errFormat
	}

	var out probe.OfficialState

	switch strings.ToUpper(s.Page.Status) {
	case "UP":
		out.State, out.Description = probe.OfficialOperational, "All Systems Operational"
	case "HASISSUES":
		out.State, out.Description = probe.OfficialDegraded, "Experiencing issues"
	case "UNDERMAINTENANCE":
		out.State, out.Description = probe.OfficialMaintenance, "Under maintenance"
	default:
		out.State, out.Description = probe.OfficialUnknown, s.Page.Status
	}

	var (
		said    []string
		notices []probe.Notice
	)

	tests := 0

	for _, inc := range s.ActiveIncidents {
		if probe.TestTitle(inc.Name) {
			tests++

			continue
		}

		said = append(said, inc.Impact)
		out.IncidentImpact = marks(said)
		started, _ := time.Parse(time.RFC3339, inc.Started)
		if out.IncidentTitle == "" || started.After(out.IncidentStarted) {
			out.IncidentTitle, out.IncidentStarted = inc.Name, started.UTC()
		}

		state := ""

		switch strings.ToUpper(inc.Impact) {
		case "MAJOROUTAGE":
			state = probe.OfficialMajor
		case "PARTIALOUTAGE":
			state = probe.OfficialPartial
		case "DEGRADEDPERFORMANCE":
			state = probe.OfficialDegraded
		}

		if state != "" {
			out.State = worse(out.State, state)
		}

		n := probe.Notice{
			ID: firstNonEmpty(inc.ID, inc.URL), Title: inc.Name, Started: started.UTC(),
			Impact: markOf(inc.Impact), State: state, Status: strings.ToLower(inc.Status),
		}
		if started.IsZero() {
			n.Started = time.Time{}
		}

		if n.ID == "" {
			n.ID = probe.NoticeKey(n.Title, n.Started)
		}

		notices = append(notices, n)
	}

	// The summary lists no parts: with only a test entry open, the page's
	// issues are that entry's.
	if tests > 0 && len(notices) == 0 && out.State == probe.OfficialDegraded {
		out.State, out.Description = probe.OfficialOperational, onlyTests
	}

	out.Listed, out.Notices = true, probe.PackNotices(notices)

	if out.IncidentTitle != "" {
		out.Description = out.IncidentTitle
	} else if len(s.ActiveMaintenances) > 0 {
		mt := s.ActiveMaintenances[0]
		started, _ := time.Parse(time.RFC3339, mt.Start)
		out.IncidentTitle, out.IncidentStarted, out.Description = mt.Name, started.UTC(), mt.Name
	}

	return out, nil
}
