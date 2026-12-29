package official

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// googleIncident is one entry of Google's incident lists: the Workspace
// dashboard's and Google Cloud's have the same shape.
type googleIncident struct {
	ID           string `json:"id"`
	Begin        string `json:"begin"`
	End          string `json:"end"`
	ExternalDesc string `json:"external_desc"`
	Severity     string `json:"severity"`
	StatusImpact string `json:"status_impact"`
	Affected     []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"affected_products"`
	Current  []googleLocation `json:"currently_affected_locations"`
	Previous []googleLocation `json:"previously_affected_locations"`
	Recent   struct {
		Status string `json:"status"`
	} `json:"most_recent_update"`
}

type googleLocation struct {
	Title string `json:"title"`
}

// open reports whether the incident has no end and its latest update does
// not say the service is available again.
func (i googleIncident) open() bool {
	return strings.TrimSpace(i.End) == "" && !strings.EqualFold(i.Recent.Status, "AVAILABLE")
}

func (i googleIncident) started() time.Time {
	t, _ := time.Parse(time.RFC3339, i.Begin)

	return t.UTC()
}

// notice is the incident as the list of open ones carries it.
func (i googleIncident) notice(title, state string) probe.Notice {
	n := probe.Notice{ID: i.ID, Title: title, Started: i.started(), Impact: markOf(i.StatusImpact), State: state}
	if n.ID == "" {
		n.ID = probe.NoticeKey(title, n.Started)
	}

	return n
}

// endedRecently is how long after its end a list's incident is still said to
// be over: long enough for a reading of ours to take it up.
const endedRecently = 24 * time.Hour

// ended is the incident as one the page says is over, when it gives an end.
func (i googleIncident) ended(title string, now time.Time) (probe.Ended, bool) {
	end, err := time.Parse(time.RFC3339, strings.TrimSpace(i.End))
	if err != nil || now.Sub(end) > endedRecently || !end.After(i.started()) {
		return probe.Ended{}, false
	}

	n := i.notice(title, "")

	return probe.Ended{ID: n.ID, Title: title, Started: n.Started, End: end.UTC()}, true
}

// parseWorkspace reads Google's Workspace status dashboard incident list
// (www.google.com/appsstatus/dashboard/incidents.json). The list covers every
// Workspace product, so it is read for one product only, named by its id in
// the catalog URL's "#component=": an incident counts only when that id is
// among its affected products. A product's name is not matched, so an
// incident on "Gemini Admin Console" never counts against the Gemini app.
func parseWorkspace(body []byte, product string) (probe.OfficialState, error) {
	return parseWorkspaceAt(body, product, time.Now())
}

// parseWorkspaceAt is parseWorkspace as of now, which says which of the
// list's ends are recent.
func parseWorkspaceAt(body []byte, product string, now time.Time) (probe.OfficialState, error) {
	var list []googleIncident

	if err := json.Unmarshal(body, &list); err != nil || product == "" {
		return probe.OfficialState{}, errFormat
	}

	out := probe.OfficialState{State: probe.OfficialOperational, Description: "No open incidents"}

	var (
		said    []string
		notices []probe.Notice
		ended   []probe.Ended
	)

	for _, inc := range list {
		ours := false
		for _, a := range inc.Affected {
			ours = ours || a.ID == product
		}

		if !ours || probe.TestTitle(workspaceTitle(inc.ExternalDesc)) {
			continue
		}

		if !inc.open() {
			if e, ok := inc.ended(workspaceTitle(inc.ExternalDesc), now); ok {
				ended = append(ended, e)
			}

			continue
		}

		said = append(said, inc.StatusImpact)
		out.IncidentImpact = marks(said)

		if started := inc.started(); out.IncidentTitle == "" || started.After(out.IncidentStarted) {
			out.IncidentTitle, out.IncidentStarted = workspaceTitle(inc.ExternalDesc), started
		}

		state := probe.OfficialDegraded

		switch strings.ToUpper(inc.StatusImpact) {
		case "SERVICE_OUTAGE":
			state = probe.OfficialMajor
		case "SERVICE_DISRUPTION":
			state = probe.OfficialPartial
		}

		out.State = worse(out.State, state)
		notices = append(notices, inc.notice(workspaceTitle(inc.ExternalDesc), state))
	}

	out.Listed, out.Notices, out.Ended = true, probe.PackNotices(notices), probe.PackEnded(ended)

	if out.IncidentTitle != "" {
		out.Description = out.IncidentTitle
	}

	return out, nil
}

// How many products of Google Cloud an incident must touch to read as more
// than a problem in a part of the cloud.
const (
	gcloudMajorOutage       = 10
	gcloudPartialDisruption = 5
)

// parseGCloud reads Google Cloud's incident list
// (status.cloud.google.com/incidents.json) for the whole cloud. An incident
// in one product or place must not read as the cloud being down, so how bad
// it is goes by how many products it touches, and its title names them and
// the places.
//
// An incident open for more than LongRunningAfter, on a few products in named
// places, is read apart, into the Long* fields.
func parseGCloud(body []byte, now time.Time) (probe.OfficialState, error) {
	var list []googleIncident

	if err := json.Unmarshal(body, &list); err != nil {
		return probe.OfficialState{}, errFormat
	}

	var (
		current, long []googleIncident
		places        = map[string]time.Time{}
		wide          = map[string]bool{}
	)

	var ended []probe.Ended

	for _, inc := range list {
		if probe.TestTitle(workspaceTitle(inc.ExternalDesc)) {
			continue
		}

		if !inc.open() {
			if e, ok := inc.ended(gcloudTitle(inc), now); ok {
				ended = append(ended, e)
			}

			continue
		}

		if !inc.longRunning(now) {
			current = append(current, inc)
			continue
		}

		long = append(long, inc)

		disrupted := strings.EqualFold(inc.StatusImpact, "SERVICE_OUTAGE") || strings.EqualFold(inc.StatusImpact, "SERVICE_DISRUPTION")

		for _, l := range inc.Current {
			seenAt(places, l.Title, inc.started())

			if disrupted {
				wide[l.Title] = true
			}
		}
	}

	if len(wide) >= awsMajorRegions {
		current, long = append(current, long...), nil
	}

	out := probe.OfficialState{State: probe.OfficialOperational, Description: "No open incidents"}

	if len(current) > 0 {
		out.State, out.IncidentTitle, out.IncidentStarted = gcloudSummary(current)

		var said []string
		for _, inc := range current {
			said = append(said, inc.StatusImpact)
		}

		out.IncidentImpact = marks(said)
		out.Description = out.IncidentTitle
	}

	var notices []probe.Notice

	for _, inc := range current {
		state, title, _ := gcloudSummary([]googleIncident{inc})
		n := inc.notice(title, state)
		n.Name = workspaceTitle(inc.ExternalDesc)
		notices = append(notices, n)
	}

	out.Listed, out.Notices, out.Ended = true, probe.PackNotices(notices), probe.PackEnded(ended)

	if len(long) > 0 {
		slices.SortStableFunc(long, func(a, b googleIncident) int { return a.started().Compare(b.started()) })

		each := make([]probe.Notice, 0, len(long))

		for _, inc := range long {
			state, title, _ := gcloudSummary([]googleIncident{inc})
			n := inc.notice(title, state)
			n.Name = workspaceTitle(inc.ExternalDesc)

			var places []string
			for _, l := range inc.Current {
				places = append(places, l.Title)
			}

			n.Region = longRegions(seen(places, inc.started()))
			each = append(each, n)
		}

		out.LongState, _, _ = gcloudSummary(long)
		out.LongTitle, out.LongStarted, out.LongNotices = each[0].Title, each[0].Started, probe.PackNotices(each)
		out.LongRegions = longRegions(places)

		if len(current) == 0 {
			out.Description = "No other open incidents"
		}
	}

	return out, nil
}

// longRunning reports whether an open incident is a long-running regional
// one: older than LongRunningAfter, on fewer products than a disruption of
// the cloud, and in places that are all named.
func (i googleIncident) longRunning(now time.Time) bool {
	if !isOld(i.started(), now) || len(i.Current) == 0 || len(i.Affected) >= gcloudPartialDisruption {
		return false
	}

	for _, l := range i.Current {
		name := strings.ToLower(strings.TrimSpace(l.Title))
		if name == "global" || strings.HasPrefix(name, "multi-region") {
			return false
		}
	}

	return true
}

// gcloudSummary is the state, the title and the start of a set of open
// incidents: the worst of their states, the title and start of the newest.
func gcloudSummary(list []googleIncident) (state, title string, started time.Time) {
	state = probe.OfficialOperational

	for _, inc := range list {
		if at := inc.started(); title == "" || at.After(started) {
			title, started = gcloudTitle(inc), at
		}

		impact, n := strings.ToUpper(inc.StatusImpact), len(inc.Affected)

		switch {
		case impact == "SERVICE_OUTAGE" && n >= gcloudMajorOutage:
			state = worse(state, probe.OfficialMajor)
		case impact == "SERVICE_OUTAGE", impact == "SERVICE_DISRUPTION" && n >= gcloudPartialDisruption:
			state = worse(state, probe.OfficialPartial)
		default:
			state = worse(state, probe.OfficialDegraded)
		}
	}

	return state, title, started
}

// gcloudTitle is the incident's headline, then the products and places it is
// on. The headline is what is cut to keep the title short.
func gcloudTitle(inc googleIncident) string {
	var products, places []string

	for _, p := range inc.Affected {
		products = append(products, p.Title)
	}

	locations := inc.Current
	if len(locations) == 0 {
		locations = inc.Previous
	}

	for _, l := range locations {
		places = append(places, l.Title)
	}

	where := firstFew(products)
	if len(places) > 0 {
		where = strings.TrimSpace(where + " in " + firstFew(places))
	}

	head := workspaceTitle(inc.ExternalDesc)
	if where == "" {
		return clip(head, titleLimit)
	}

	suffix := " (" + where + ")"

	return clip(clip(head, max(titleLimit-len([]rune(suffix)), titleLimit/4))+suffix, titleLimit)
}

// titleLimit is the longest title, in runes, built from a list of names.
const titleLimit = 240

// firstFew joins the first three names and counts the rest.
func firstFew(names []string) string {
	if len(names) <= 3 {
		return strings.Join(names, ", ")
	}

	return strings.Join(names[:3], ", ") + " and " + strconv.Itoa(len(names)-3) + " more"
}

// clip cuts s to at most n runes, ending a cut one with an ellipsis.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}

	return s
}

// workspaceTitle is the first line of an incident's text that says
// something: the text opens with a "**Title**" or "**Summary**" heading.
func workspaceTitle(desc string) string {
	for _, line := range strings.Split(desc, "\n") {
		line = strings.TrimSpace(strings.ReplaceAll(line, "**", ""))

		for _, head := range []string{"Title", "Summary", "Description"} {
			if rest, ok := strings.CutPrefix(line, head); ok {
				line = strings.TrimSpace(strings.TrimLeft(rest, ": "))
			}
		}

		if line != "" {
			if r := []rune(line); len(r) > 200 {
				line = string(r[:200]) + "…"
			}

			return line
		}
	}

	return "Incident"
}

// parseRHealth reads an rhealth.dev public status page
// (/api/v1/public/status/<page>): the vendor's own checks of each of its
// parts, each "up" or not. No part down is operational; some down is a
// partial outage, every one down a major outage, and a part that is neither
// up nor down is degraded.
func parseRHealth(body []byte) (probe.OfficialState, error) {
	var s struct {
		Data *struct {
			Groups []struct {
				Monitors []struct {
					Name   string `json:"name"`
					Status string `json:"status"`
				} `json:"monitors"`
			} `json:"groups"`
		} `json:"data"`
	}

	if err := json.Unmarshal(body, &s); err != nil || s.Data == nil {
		return probe.OfficialState{}, errFormat
	}

	var all, down, other []string

	for _, g := range s.Data.Groups {
		for _, m := range g.Monitors {
			all = append(all, m.Name)

			switch strings.ToLower(m.Status) {
			case "up":
			case "down":
				down = append(down, m.Name)
			default:
				other = append(other, m.Name)
			}
		}
	}

	if len(all) == 0 {
		return probe.OfficialState{}, errFormat
	}

	out := probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}

	// The page names no incident: what is said of it is a description of ours,
	// never a title, and the parts are what it names.
	switch {
	case len(down) == len(all):
		out.State, out.Description = probe.OfficialMajor, "Every part is down"
	case len(down) > 0:
		out.State, out.Description = probe.OfficialPartial, strings.Join(down, ", ")+" down"
	case len(other) > 0:
		out.State, out.Description = probe.OfficialDegraded, strings.Join(other, ", ")+" degraded"
	}

	out.IncidentParts = strings.Join(append(down, other...), "\n")

	return out, nil
}

// betterItem is one object of a Better Stack page: a part, a report or an
// update of a report.
type betterItem struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Attributes struct {
		// The fields of a status_update.
		Message     string `json:"message"`
		PublishedAt string `json:"published_at"`
		Affected    []struct {
			ID     json.RawMessage `json:"status_page_resource_id"`
			Status string          `json:"status"`
		} `json:"affected_resources"`

		// The fields of a status_report.
		Title    string `json:"title"`
		StartsAt string `json:"starts_at"`
		EndsAt   string `json:"ends_at"`
		State    string `json:"aggregate_state"`

		// The fields of a status_page_resource.
		Name   string `json:"public_name"`
		Status string `json:"status"`
	} `json:"attributes"`
	// A report names its updates here; an update does not name its report.
	Relationships struct {
		Updates struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		} `json:"status_updates"`
	} `json:"relationships"`
}

func (it betterItem) published() time.Time {
	at, _ := time.Parse(time.RFC3339, it.Attributes.PublishedAt)

	return at.UTC()
}

// betterReport is a report with its updates, oldest first.
type betterReport struct {
	betterItem
	updates []betterItem
}

// started is the start the page gives, or the first update where that is
// earlier.
func (r betterReport) started() time.Time {
	var out time.Time
	if at, err := time.Parse(time.RFC3339, r.Attributes.StartsAt); err == nil {
		out = at.UTC()
	}

	if len(r.updates) > 0 {
		if at := r.updates[0].published(); !at.IsZero() && (out.IsZero() || at.Before(out)) {
			out = at
		}
	}

	return out
}

func (r betterReport) said() []probe.Said {
	var out []probe.Said

	for _, u := range r.updates {
		out = append(out, probe.Said{At: u.published(), Text: strings.TrimSpace(plain(u.Attributes.Message))})
	}

	return out
}

// marks are the moments at which the updates leave every part they name
// resolved, or leave one that is not.
func (r betterReport) marks() []mark {
	var out []mark

	parts := map[string]bool{} // resolved, by part

	for _, u := range r.updates {
		if len(u.Attributes.Affected) == 0 || u.published().IsZero() {
			continue
		}

		for _, a := range u.Attributes.Affected {
			parts[strings.Trim(string(a.ID), `"`)] = strings.EqualFold(a.Status, "resolved")
		}

		over := true
		for _, ok := range parts {
			over = over && ok
		}

		out = append(out, mark{u.published(), over})
	}

	return ordered(out)
}

// down are the parts that the report's updates leave down.
func (r betterReport) down() map[string]bool {
	out := map[string]bool{}

	for _, u := range r.updates {
		for _, a := range u.Attributes.Affected {
			out[strings.Trim(string(a.ID), `"`)] = strings.EqualFold(a.Status, "downtime")
		}
	}

	maps.DeleteFunc(out, func(_ string, isDown bool) bool { return !isDown })

	return out
}

// hit is the names of the parts that the report's updates leave with a
// problem, in the order it named them. Its title can speak of another part.
func (r betterReport) hit(names map[string]string) []string {
	var order, out []string

	last := map[string]string{} // the newest status, by part

	for _, u := range r.updates {
		for _, a := range u.Attributes.Affected {
			id := strings.Trim(string(a.ID), `"`)
			if _, ok := last[id]; !ok {
				order = append(order, id)
			}

			last[id] = strings.ToLower(a.Status)
		}
	}

	for _, id := range order {
		if s := last[id]; s != "downtime" && s != "degraded" {
			continue
		}

		if name := names[id]; name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}

	return out
}

// gradeDown marks the reports of a page whose every monitored part is down:
// each that takes them all down by itself or, where none does, the one with
// which, in the order of their starts, nothing is left. One that names no part
// may be about them all. A later report does not move the mark.
func gradeDown(notices []probe.Notice, down []map[string]bool, parts []string) {
	var order []int

	found := false

	for i := range notices {
		if notices[i].State != probe.OfficialPartial {
			continue
		}

		if !slices.ContainsFunc(parts, func(id string) bool { return !down[i][id] }) {
			notices[i].State, found = probe.OfficialMajor, true
		}

		order = append(order, i)
	}

	if found || len(order) == 0 {
		return
	}

	slices.SortStableFunc(order, func(a, b int) int { return notices[a].Started.Compare(notices[b].Started) })

	pick, gone := order[len(order)-1], map[string]bool{}

	for _, i := range order {
		maps.Copy(gone, down[i])

		if len(down[i]) == 0 || !slices.ContainsFunc(parts, func(id string) bool { return !gone[id] }) {
			pick = i

			break
		}
	}

	notices[pick].State = probe.OfficialMajor
}

func (r betterReport) notice() probe.Notice {
	state := strings.ToLower(r.Attributes.State)
	n := probe.Notice{
		ID: r.ID, Title: strings.TrimSpace(r.Attributes.Title), Started: r.started(),
		Status: state, Impact: markOf(state), Updates: r.said(),
	}

	switch state {
	case "degraded":
		n.State = probe.OfficialDegraded
	case "downtime":
		n.State = probe.OfficialPartial
	}

	if spans, open := spansOf(n.Started, r.marks()); open && len(spans) > 1 {
		last := len(spans) - 1
		n.Earlier, n.Since = spans[:last], spans[last].From
	}

	if n.ID == "" {
		n.ID = probe.NoticeKey(n.Title, n.Started)
	}

	return n
}

// ended is a closed report. ends_at is null on most: the end is then the
// update that left its parts resolved, and where no update says so there is
// none to give.
func (r betterReport) ended(now time.Time) (probe.Ended, bool) {
	out := probe.Ended{ID: r.ID, Title: strings.TrimSpace(r.Attributes.Title), Started: r.started(), Updates: r.said()}

	spans, open := spansOf(out.Started, r.marks())
	last := len(spans) - 1

	if open {
		end, err := time.Parse(time.RFC3339, r.Attributes.EndsAt)
		if err != nil || !end.After(spans[last].From) {
			return out, false
		}

		spans[last].To = end.UTC()
	}

	out.End = spans[last].To
	if last > 0 {
		out.Earlier, out.Since = spans[:last], spans[last].From
	}

	return out, r.ID != "" && !out.Started.IsZero() && now.Sub(out.End) <= endedRecently
}

// parseBetterStack reads a Better Stack status page's /index.json. Its RSS
// feed says an incident is over only in free text ("operations have
// resumed"), so the JSON is read instead: the page's own aggregate state, and
// the status reports that are not resolved. A part down is a partial outage
// unless every part the page monitors is down. A part it does not monitor says
// nothing of how it is: with no other kind of part, and no open report, the
// state is unknown.
func parseBetterStack(body []byte, now time.Time) (probe.OfficialState, error) {
	var s struct {
		Data *struct {
			Attributes struct {
				State string `json:"aggregate_state"`
			} `json:"attributes"`
		} `json:"data"`
		Included []betterItem `json:"included"`
	}

	if err := json.Unmarshal(body, &s); err != nil || s.Data == nil || s.Data.Attributes.State == "" {
		return probe.OfficialState{}, errFormat
	}

	updates := map[string]betterItem{}

	for _, it := range s.Included {
		if it.Type == "status_update" {
			updates[it.ID] = it
		}
	}

	names := map[string]string{} // the parts of the page, by id

	for _, it := range s.Included {
		if it.Type == "status_page_resource" {
			names[it.ID] = strings.Join(strings.Fields(it.Attributes.Name), " ")
		}
	}

	parts, unmonitored, down, bad, tests := 0, 0, 0, 0, 0 // parts: the monitored ones

	var (
		out     probe.OfficialState
		said    []string
		notices []probe.Notice
		ended   []probe.Ended
		newest  *probe.Notice     // the report that is shown
		ids     []string          // the monitored parts
		downs   []map[string]bool // by notice
		hit     []string          // the names of the parts with a problem
	)

	for _, it := range s.Included {
		a := it.Attributes

		switch it.Type {
		case "status_page_resource":
			if a.Status == "not_monitored" {
				unmonitored++

				continue
			}

			parts++
			ids = append(ids, it.ID)

			if a.Status == "downtime" {
				down++
			}

			if a.Status == "downtime" || a.Status == "degraded" {
				bad++

				if name := names[it.ID]; name != "" && !slices.Contains(hit, name) {
					hit = append(hit, name)
				}
			}
		case "status_report":
			if a.State == "" {
				continue
			}

			if probe.TestTitle(a.Title) {
				if !strings.EqualFold(a.State, "resolved") {
					tests++
				}

				continue
			}

			r := betterReport{betterItem: it}

			for _, u := range it.Relationships.Updates.Data {
				if x, ok := updates[u.ID]; ok {
					r.updates = append(r.updates, x)
				}
			}

			slices.SortStableFunc(r.updates, func(a, b betterItem) int { return a.published().Compare(b.published()) })

			if strings.EqualFold(a.State, "resolved") {
				if e, ok := r.ended(now); ok {
					ended = append(ended, e)
				}

				continue
			}

			said = append(said, a.State)
			out.IncidentImpact = marks(said)

			n := r.notice()
			n.Parts = r.hit(names)

			// Maintenance is no incident.
			if !strings.EqualFold(a.State, "maintenance") {
				notices, downs = append(notices, n), append(downs, r.down())
			}

			if newest == nil || n.Started.After(newest.Started) {
				newest = &n
			}
		}
	}

	switch strings.ToLower(s.Data.Attributes.State) {
	case "operational":
		out.State, out.Description = probe.OfficialOperational, "All Systems Operational"
	case "degraded":
		out.State, out.Description = probe.OfficialDegraded, probe.OwnDegraded
	case "downtime":
		out.State, out.Description = probe.OfficialPartial, probe.OwnPartial
		if parts > 0 && down == parts {
			out.State, out.Description = probe.OfficialMajor, probe.OwnMajor
			gradeDown(notices, downs, ids)
		}
	case "maintenance":
		out.State, out.Description = probe.OfficialMaintenance, "Under maintenance"
	default:
		out.State, out.Description = probe.OfficialUnknown, s.Data.Attributes.State
	}

	// Only a test entry is open and every part is up: no problem is reported.
	if tests > 0 && bad == 0 && len(said) == 0 && severity[out.State] >= severity[probe.OfficialDegraded] {
		out.State, out.Description = probe.OfficialOperational, onlyTests
	}

	switch {
	case unmonitored == 0:
	case parts == 0 && (len(notices) == 0 || out.State == probe.OfficialOperational):
		out.State, out.Description, out.Unmonitored = probe.OfficialUnknown, "This status page doesn’t monitor the parts it lists", true
	case out.State == probe.OfficialOperational:
		out.Description = "No problem in the parts this page monitors"
	}

	// A report the page still holds open while every part is up says nothing
	// about the state, and opens no incident; one that is open stays open.
	if out.State == probe.OfficialOperational || out.Unmonitored {
		newest, out.IncidentImpact = nil, ""
	}

	out.Listed, out.Notices, out.Ended = true, probe.PackNotices(notices), probe.PackEnded(ended)

	// The page shows a part with a problem and has written no report of it:
	// the names of its parts are all it says.
	if len(notices) == 0 && severity[out.State] >= severity[probe.OfficialDegraded] {
		out.IncidentParts = strings.Join(hit, "\n")
	}

	if newest != nil {
		out.IncidentTitle, out.IncidentStarted, out.Description = newest.Title, newest.Started, newest.Title
		out.Said = probe.Words{Title: newest.Title, Started: newest.Started, Updates: newest.Updates}.Pack()
	}

	return out, nil
}
