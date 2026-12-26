package official

import (
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// parseSlack reads Slack's own status data, /api/v2.0.0/current
// (https://docs.slack.dev/reference/slack-status-api). Slack asks for at most
// one read a minute.
//
// Slack gives each entry a type and no more. "outage" is read as a partial
// outage at most: Slack does not say that all of it is down. "incident" is
// trouble for some. A "notice" tells of a change, and an entry that is not
// "active" is planned, over or called off: neither says that anything is wrong.
func parseSlack(body []byte) (probe.OfficialState, error) {
	var s struct {
		Status string `json:"status"`
		Active *[]struct {
			ID       json.Number `json:"id"`
			Title    string      `json:"title"`
			Type     string      `json:"type"`
			Status   string      `json:"status"`
			Created  string      `json:"date_created"`
			Services []string    `json:"services"`
			Notes    []struct {
				At   string `json:"date_created"`
				Body string `json:"body"`
			} `json:"notes"`
		} `json:"active_incidents"`
	}

	if err := json.Unmarshal(body, &s); err != nil || s.Active == nil {
		return probe.OfficialState{}, errFormat
	}

	out := probe.OfficialState{Listed: true}

	switch s.Status {
	case "ok", "active":
		out.State, out.Description = probe.OfficialOperational, "Slack is up and running"
	default:
		return probe.OfficialState{}, errFormat
	}

	var (
		notices []probe.Notice
		parts   []string
	)

	for _, inc := range *s.Active {
		state := ""

		switch strings.ToLower(inc.Type) {
		case "outage":
			state = probe.OfficialPartial
		case "incident":
			state = probe.OfficialDegraded
		case "notice":
			continue
		default:
			// A type we don't know is not read as fine.
			state = probe.OfficialDegraded
		}

		if st := strings.ToLower(inc.Status); (st != "" && st != "active") || strings.TrimSpace(inc.Title) == "" || probe.TestTitle(inc.Title) {
			continue
		}

		started, _ := time.Parse(time.RFC3339, inc.Created)
		if !started.IsZero() {
			started = started.UTC()
		}

		n := probe.Notice{ID: inc.ID.String(), Title: strings.TrimSpace(inc.Title), Started: started, State: state, Status: "active", Parts: inc.Services}
		if v, err := strconv.ParseInt(n.ID, 10, 64); err != nil || v <= 0 {
			n.ID = probe.NoticeKey(n.Title, n.Started)
		}

		for _, note := range inc.Notes {
			at, _ := time.Parse(time.RFC3339, note.At)
			if text := strings.TrimSpace(plain(note.Body)); text != "" && !at.IsZero() {
				n.Updates = append(n.Updates, probe.Said{At: at.UTC(), Text: text})
			}
		}

		// Slack gives its notes newest first; ours are oldest first.
		sort.SliceStable(n.Updates, func(i, j int) bool { return n.Updates[i].At.Before(n.Updates[j].At) })

		out.State = worse(out.State, state)

		if out.IncidentTitle == "" || started.After(out.IncidentStarted) {
			out.IncidentTitle, out.IncidentStarted, out.Description = n.Title, started, n.Title
			out.Said = probe.Words{Title: n.Title, Started: started, Updates: n.Updates}.Pack()
		}

		for _, p := range inc.Services {
			if !slices.Contains(parts, p) {
				parts = append(parts, p)
			}
		}

		notices = append(notices, n)
	}

	out.IncidentParts, out.Notices = strings.Join(parts, "\n"), probe.PackNotices(notices)

	return out, nil
}
