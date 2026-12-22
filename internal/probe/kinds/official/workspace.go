package official

import (
	"encoding/json"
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
		out.LongState, out.LongTitle, out.LongStarted = gcloudSummary(long)
		out.LongRegions = longRegions(places)

		if len(current) == 0 {
			out.Description = "No other open incidents"
		}

		if n := len(long) - 1; n > 0 {
			more := " (and 1 more event)"
			if n > 1 {
				more = " (and " + strconv.Itoa(n) + " more events)"
			}

			out.LongTitle = clip(out.LongTitle, titleLimit-len(more)) + more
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

	switch {
	case len(down) == len(all):
		out.State, out.IncidentTitle = probe.OfficialMajor, "Every part is down"
	case len(down) > 0:
		out.State, out.IncidentTitle = probe.OfficialPartial, strings.Join(down, ", ")+" down"
	case len(other) > 0:
		out.State, out.IncidentTitle = probe.OfficialDegraded, strings.Join(other, ", ")+" degraded"
	}

	if out.IncidentTitle != "" {
		out.Description = out.IncidentTitle
	}

	return out, nil
}

// parseBetterStack reads a Better Stack status page's /index.json. Its RSS
// feed says an incident is over only in free text ("operations have
// resumed"), so the JSON is read instead: the page's own aggregate state, and
// the status reports that are not resolved. A part down is a partial outage
// unless every part is down.
func parseBetterStack(body []byte) (probe.OfficialState, error) {
	var s struct {
		Data *struct {
			Attributes struct {
				State string `json:"aggregate_state"`
			} `json:"attributes"`
		} `json:"data"`
		Included []struct {
			ID         string `json:"id"`
			Type       string `json:"type"`
			Attributes struct {
				// The fields of a status_update.
				Message     string      `json:"message"`
				PublishedAt string      `json:"published_at"`
				ReportID    json.Number `json:"status_report_id"`

				Title      string `json:"title"`
				ReportType string `json:"report_type"`
				StartsAt   string `json:"starts_at"`
				State      string `json:"aggregate_state"`
				Status     string `json:"status"`
				Name       string `json:"public_name"`
			} `json:"attributes"`
		} `json:"included"`
	}

	if err := json.Unmarshal(body, &s); err != nil || s.Data == nil || s.Data.Attributes.State == "" {
		return probe.OfficialState{}, errFormat
	}

	parts, down := 0, 0

	var (
		out  probe.OfficialState
		said []string
	)

	var (
		newest  string // the id of the report that is the incident
		notices []probe.Notice
	)

	for _, it := range s.Included {
		a := it.Attributes

		switch it.Type {
		case "status_page_resource":
			parts++
			if a.Status == "downtime" {
				down++
			}
		case "status_report":
			if a.State == "" || strings.EqualFold(a.State, "resolved") || probe.TestTitle(a.Title) {
				continue
			}

			said = append(said, a.State)
			out.IncidentImpact = marks(said)

			started, _ := time.Parse(time.RFC3339, a.StartsAt)
			notices = append(notices, betterNotice(it.ID, strings.TrimSpace(a.Title), started, a.State))

			if out.IncidentTitle == "" || started.After(out.IncidentStarted) {
				out.IncidentTitle, out.IncidentStarted = strings.TrimSpace(a.Title), started.UTC()
				newest = it.ID
			}
		}
	}

	switch strings.ToLower(s.Data.Attributes.State) {
	case "operational":
		out.State, out.Description = probe.OfficialOperational, "All Systems Operational"
	case "degraded":
		out.State, out.Description = probe.OfficialDegraded, "Degraded performance"
	case "downtime":
		out.State, out.Description = probe.OfficialPartial, "Partial outage"
		if parts > 0 && down == parts {
			out.State, out.Description = probe.OfficialMajor, "Major outage"
		}
	case "maintenance":
		out.State, out.Description = probe.OfficialMaintenance, "Under maintenance"
	default:
		out.State, out.Description = probe.OfficialUnknown, s.Data.Attributes.State
	}

	if out.State == probe.OfficialOperational {
		// A report the page still holds open while every part is up says
		// nothing about the state; it is not shown as an incident.
		out.IncidentTitle, out.IncidentStarted, out.IncidentImpact = "", time.Time{}, ""
		notices = nil
	}

	for i := range notices {
		for _, it := range s.Included {
			a := it.Attributes
			if it.Type == "status_update" && a.ReportID.String() == notices[i].ID {
				at, _ := time.Parse(time.RFC3339, a.PublishedAt)
				notices[i].Updates = append(notices[i].Updates, probe.Said{At: at.UTC(), Text: strings.TrimSpace(plain(a.Message))})
			}
		}

		if notices[i].ID == "" {
			notices[i].ID = probe.NoticeKey(notices[i].Title, notices[i].Started)
		}
	}

	out.Listed, out.Notices = true, probe.PackNotices(notices)

	if out.IncidentTitle != "" {
		out.Description = out.IncidentTitle

		words := probe.Words{Title: out.IncidentTitle, Started: out.IncidentStarted}

		for _, it := range s.Included {
			a := it.Attributes
			if it.Type == "status_update" && newest != "" && a.ReportID.String() == newest {
				at, _ := time.Parse(time.RFC3339, a.PublishedAt)
				words.Updates = append(words.Updates, probe.Said{At: at.UTC(), Text: strings.TrimSpace(plain(a.Message))})
			}
		}

		out.Said = words.Pack()
	}

	return out, nil
}

// betterNotice is one open report of a Better Stack page.
func betterNotice(id, title string, started time.Time, state string) probe.Notice {
	n := probe.Notice{ID: id, Title: title, Status: strings.ToLower(state), Impact: markOf(state)}
	if !started.IsZero() {
		n.Started = started.UTC()
	}

	switch strings.ToLower(state) {
	case "degraded":
		n.State = probe.OfficialDegraded
	case "downtime":
		n.State = probe.OfficialPartial
	}

	return n
}
