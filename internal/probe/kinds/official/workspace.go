package official

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// parseWorkspace reads Google's Workspace status dashboard incident list
// (www.google.com/appsstatus/dashboard/incidents.json). The list covers every
// Workspace product, so it is read for one product only, named by its id in
// the catalog URL's "#component=": an incident counts only when that id is
// among its affected products. A product's name is not matched, so an
// incident on "Gemini Admin Console" never counts against the Gemini app.
// An incident is open while it has no end.
func parseWorkspace(body []byte, product string) (probe.OfficialState, error) {
	var list []struct {
		Begin        string `json:"begin"`
		End          string `json:"end"`
		ExternalDesc string `json:"external_desc"`
		Severity     string `json:"severity"`
		StatusImpact string `json:"status_impact"`
		Affected     []struct {
			ID string `json:"id"`
		} `json:"affected_products"`
		Recent struct {
			Status string `json:"status"`
		} `json:"most_recent_update"`
	}

	if err := json.Unmarshal(body, &list); err != nil || product == "" {
		return probe.OfficialState{}, errFormat
	}

	out := probe.OfficialState{State: probe.OfficialOperational, Description: "No open incidents"}

	for _, inc := range list {
		if strings.TrimSpace(inc.End) != "" || strings.EqualFold(inc.Recent.Status, "AVAILABLE") {
			continue
		}

		ours := false
		for _, a := range inc.Affected {
			ours = ours || a.ID == product
		}

		if !ours {
			continue
		}

		started, _ := time.Parse(time.RFC3339, inc.Begin)
		title := workspaceTitle(inc.ExternalDesc)

		if out.IncidentTitle == "" || started.After(out.IncidentStarted) {
			out.IncidentTitle, out.IncidentStarted = title, started.UTC()
		}

		switch strings.ToUpper(inc.StatusImpact) {
		case "SERVICE_OUTAGE":
			out.State = worse(out.State, probe.OfficialMajor)
		case "SERVICE_DISRUPTION":
			out.State = worse(out.State, probe.OfficialPartial)
		default:
			out.State = worse(out.State, probe.OfficialDegraded)
		}
	}

	if out.IncidentTitle != "" {
		out.Description = out.IncidentTitle
	}

	return out, nil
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
			Type       string `json:"type"`
			Attributes struct {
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

	var out probe.OfficialState

	for _, it := range s.Included {
		a := it.Attributes

		switch it.Type {
		case "status_page_resource":
			parts++
			if a.Status == "downtime" {
				down++
			}
		case "status_report":
			if a.State == "" || strings.EqualFold(a.State, "resolved") {
				continue
			}

			started, _ := time.Parse(time.RFC3339, a.StartsAt)
			if out.IncidentTitle == "" || started.After(out.IncidentStarted) {
				out.IncidentTitle, out.IncidentStarted = strings.TrimSpace(a.Title), started.UTC()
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
		out.IncidentTitle, out.IncidentStarted = "", time.Time{}
	}

	if out.IncidentTitle != "" {
		out.Description = out.IncidentTitle
	}

	return out, nil
}
