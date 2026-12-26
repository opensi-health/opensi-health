package official

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// The shape is that of https://docs.slack.dev/reference/slack-status-api.
func slackDoc(entries string) string {
	return `{"status":"active","date_created":"2026-11-11T09:00:00-08:00","date_updated":"2026-11-11T09:20:00-08:00","active_incidents":[` + entries + `]}`
}

func TestSlackWithNothingOpenIsOperational(t *testing.T) {
	t.Parallel()

	got, err := parse("slack", []byte(`{"status":"ok","date_created":"2026-12-09T08:37:05-08:00","date_updated":"2026-12-09T08:37:05-08:00","active_incidents":[]}`), "", time.Now())
	if err != nil || got.State != probe.OfficialOperational || got.IncidentTitle != "" || !got.Listed || got.Notices != "" {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestSlackTypesOfEntries(t *testing.T) {
	t.Parallel()

	entry := func(kind, status string) string {
		return `{"id":1583,"date_created":"2026-11-11T09:00:00-08:00","date_updated":"2026-11-11T09:20:00-08:00","title":"Trouble loading Slack","type":"` + kind + `","status":"` + status + `","url":"https://slack-status.com/2026-11/x","services":["Connectivity","Messaging"],"notes":[{"date_created":"2026-11-11T09:20:00-08:00","body":"We are still looking."},{"date_created":"2026-11-11T09:00:00-08:00","body":"Some people can’t load Slack."}]}`
	}

	for _, c := range []struct{ kind, status, want string }{
		{"incident", "active", probe.OfficialDegraded},
		{"outage", "active", probe.OfficialPartial}, // Slack never says that all of it is down
		{"something new", "active", probe.OfficialDegraded},
		{"notice", "active", probe.OfficialOperational},
		{"incident", "scheduled", probe.OfficialOperational},
		{"outage", "resolved", probe.OfficialOperational},
		{"incident", "cancelled", probe.OfficialOperational},
	} {
		got, err := parse("slack", []byte(slackDoc(entry(c.kind, c.status))), "", time.Now())
		if err != nil || got.State != c.want {
			t.Errorf("%s, %s: %q, %v; want %q", c.kind, c.status, got.State, err, c.want)
		}

		if counts := c.want != probe.OfficialOperational; counts != (got.IncidentTitle != "") || counts != (got.Notices != "") {
			t.Errorf("%s, %s: titled %q, notices %q", c.kind, c.status, got.IncidentTitle, got.Notices)
		}
	}

	got, err := parse("slack", []byte(slackDoc(entry("notice", "active")+","+entry("incident", "active"))), "", time.Now())
	if err != nil {
		t.Fatal(err)
	}

	list := probe.UnpackNotices(got.Notices)
	if len(list) != 1 || list[0].ID != "1583" || !list[0].Started.Equal(time.Date(2026, 11, 11, 17, 0, 0, 0, time.UTC)) || len(list[0].Updates) != 2 || !strings.HasPrefix(list[0].Updates[0].Text, "Some people") {
		t.Errorf("%+v", list)
	}

	if got.IncidentParts != "Connectivity\nMessaging" {
		t.Errorf("parts %q", got.IncidentParts)
	}
}

func TestSlackThatIsNotItsStatusIsNotRead(t *testing.T) {
	t.Parallel()

	for _, body := range []string{"", "{}", "<html></html>", `{"status":"ok"}`, `{"status":"something new","active_incidents":[]}`, `[]`} {
		if got, err := parse("slack", []byte(body), "", time.Now()); err == nil {
			t.Errorf("%q was read as %q", body, got.State)
		}
	}
}
