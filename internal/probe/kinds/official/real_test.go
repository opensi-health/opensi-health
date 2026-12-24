package official

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

func when(t *testing.T, s string) time.Time {
	t.Helper()

	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}

	return v
}

// upd is one update of a page's incident, dated at its display_at.
func upd(status, at string) string {
	return `{"status":"` + status + `","body":"","created_at":"` + at + `","display_at":"` + at + `"}`
}

// The shapes, and all but a few of the times, are those of real notices. A
// page's resolved_at and started_at are not always the end and the start.
func TestI106TheEndAndTheStartOfARealIncident(t *testing.T) {
	for _, c := range []struct {
		name, fields string
		updates      []string
		from, to     string
		away         time.Duration // closed in between
	}{
		{
			name: "opened again after resolved_at", fields: `"created_at":"2026-11-18T20:00:00Z","resolved_at":"2026-11-18T21:02:57Z"`,
			updates: []string{
				upd("resolved", "2026-11-19T17:02:01Z"), upd("investigating", "2026-11-19T15:11:00Z"),
				upd("resolved", "2026-11-18T21:02:57Z"), upd("investigating", "2026-11-18T20:00:00Z"),
			},
			from: "2026-11-18T20:00:00Z", to: "2026-11-19T17:02:01Z", away: 18*time.Hour + 8*time.Minute + 3*time.Second,
		},
		{
			name: "a note after the end is no later end", fields: `"created_at":"2026-12-06T01:34:55Z","resolved_at":"2026-12-06T02:58:59Z"`,
			updates: []string{
				upd("resolved", "2026-12-06T03:50:40Z"), upd("resolved", "2026-12-06T02:58:59Z"), upd("identified", "2026-12-06T01:34:55Z"),
			},
			from: "2026-12-06T01:34:55Z", to: "2026-12-06T02:58:59Z",
		},
		{
			name: "no started_at, and a first update dated back", fields: `"created_at":"2026-11-01T09:19:13Z","resolved_at":"2026-11-01T10:00:00Z"`,
			updates: []string{
				upd("resolved", "2026-11-01T10:00:00Z"),
				`{"status":"investigating","body":"","created_at":"2026-11-01T09:19:13Z","display_at":"2026-11-01T09:04:00Z"}`,
			},
			from: "2026-11-01T09:04:00Z", to: "2026-11-01T10:00:00Z",
		},
		{
			name:    "a started_at after the end",
			fields:  `"created_at":"2026-11-11T04:09:12-08:00","started_at":"2026-11-11T05:48:13-08:00","resolved_at":"2026-11-11T04:33:05-08:00"`,
			updates: []string{upd("resolved", "2026-11-11T04:33:05-08:00"), upd("identified", "2026-11-11T04:00:00-08:00")},
			from:    "2026-11-11T12:00:00Z", to: "2026-11-11T12:33:05Z",
		},
	} {
		body := `{"incidents":[{"id":"i","name":"x","status":"resolved",` + c.fields + `,"incident_updates":[` + strings.Join(c.updates, ",") + `]}]}`

		e, ok := resolvedNotice([]byte(body), probe.Notice{ID: "i", Title: "x"})
		if !ok || !e.Started.Equal(when(t, c.from)) || !e.End.Equal(when(t, c.to)) {
			t.Errorf("%s: %v to %v (%v), want %s to %s", c.name, e.Started, e.End, ok, c.from, c.to)
		}

		away := time.Duration(0)
		if len(e.Earlier) == 1 {
			away = e.Since.Sub(e.Earlier[0].To)
		}

		if away != c.away {
			t.Errorf("%s: %v closed in between, want %v", c.name, away, c.away)
		}
	}
}

// An incident whose last word is that it is not over, on a list that marks it
// closed at an earlier time, has no end we can tell.
func TestI106AnEndTheUpdatesContradictIsNotTaken(t *testing.T) {
	body := `{"incidents":[{"id":"i","name":"x","status":"resolved","created_at":"2026-11-18T20:00:00Z","resolved_at":"2026-11-18T21:00:00Z","incident_updates":[` +
		upd("monitoring", "2026-11-18T22:00:00Z") + "," + upd("investigating", "2026-11-18T20:00:00Z") + `]}]}`

	if e, ok := resolvedNotice([]byte(body), probe.Notice{ID: "i", Title: "x"}); ok {
		t.Errorf("end = %v", e.End)
	}
}

// An open incident that was closed for a while says so in its updates.
func TestI106AnOpenIncidentKeepsItsEarlierStretch(t *testing.T) {
	body := `{"status":{"indicator":"minor","description":"Errors"},"incidents":[{"id":"i","name":"x","status":"investigating","impact":"minor","created_at":"2026-11-18T20:00:00Z","incident_updates":[` +
		upd("investigating", "2026-11-19T15:11:00Z") + "," + upd("resolved", "2026-11-18T21:02:57Z") + "," + upd("investigating", "2026-11-18T20:00:00Z") + `]}]}`

	st, err := parseSummary([]byte(body), "")
	if err != nil {
		t.Fatal(err)
	}

	list := probe.UnpackNotices(st.Notices)
	if len(list) != 1 || len(list[0].Earlier) != 1 || !list[0].Earlier[0].To.Equal(when(t, "2026-11-18T21:02:57Z")) ||
		!list[0].Since.Equal(when(t, "2026-11-19T15:11:00Z")) {
		t.Errorf("notices = %+v", list)
	}
}

const betterReal = `{"data":{"id":"1","type":"status_page","attributes":{"aggregate_state":"%page"}},"included":[
 {"id":"r1","type":"status_page_resource","attributes":{"public_name":"Dashboard","status":"%page"}},
 {"id":"r2","type":"status_page_resource","attributes":{"public_name":"API","status":"operational"}},
 {"id":"1159888","type":"status_report","attributes":{"title":"Dashboard is unavailable","report_type":"manual","starts_at":"2026-12-18T15:50:00.000Z","ends_at":null,"aggregate_state":"%report"},
  "relationships":{"status_updates":{"data":[{"id":"6280112","type":"status_update"},{"id":"6280111","type":"status_update"}]}}},
 {"id":"6280111","type":"status_update","attributes":{"message":"This is due to an AWS outage.","published_at":"2026-12-18T15:55:00.000Z"%bad}},
 {"id":"6280112","type":"status_update","attributes":{"message":"All is well again.","published_at":"2026-12-18T16:40:00.000Z"%good}}]}`

func better2(page, report, bad, good string) []byte {
	return []byte(strings.NewReplacer("%page", page, "%report", report, "%bad", bad, "%good", good).Replace(betterReal))
}

// A Better Stack page joins a report to its updates in the report's
// relationships; no update names its report.
func TestI106ABetterStackReportFindsItsUpdates(t *testing.T) {
	st, err := parse("betterstack", better2("downtime", "downtime", "", ""), "", when(t, "2026-12-18T17:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}

	w, list := probe.UnpackWords(st.Said), probe.UnpackNotices(st.Notices)
	if len(w.Updates) != 2 || w.Updates[0].Text != "This is due to an AWS outage." || len(list) != 1 || len(list[0].Updates) != 2 {
		t.Errorf("words = %+v, notices = %+v", w, list)
	}
}

// ends_at is null on a closed report: the update that leaves its parts
// resolved is its end, and where none says so no end is given.
func TestI106ABetterStackEndIsTheUpdateThatResolvesTheParts(t *testing.T) {
	bad := `,"affected_resources":[{"status_page_resource_id":"r1","status":"downtime"}]`
	good := `,"affected_resources":[{"status_page_resource_id":"r1","status":"resolved"}]`
	at := when(t, "2026-12-18T17:00:00Z")

	st, err := parse("betterstack", better2("operational", "resolved", bad, good), "", at)
	if err != nil {
		t.Fatal(err)
	}

	list := probe.UnpackEnded(st.Ended)
	if len(list) != 1 || list[0].ID != "1159888" || !list[0].End.Equal(when(t, "2026-12-18T16:40:00Z")) ||
		!list[0].Started.Equal(when(t, "2026-12-18T15:50:00Z")) {
		t.Errorf("ended = %+v", list)
	}

	if st, _ = parse("betterstack", better2("operational", "resolved", "", ""), "", at); st.Ended != "" {
		t.Errorf("an end no update gives: %s", st.Ended)
	}
}

// A report that is still open while every part is up is still listed.
func TestI102ABetterStackReportStaysListedWhileThePartsAreUp(t *testing.T) {
	st, err := parse("betterstack", better2("operational", "degraded", "", ""), "", when(t, "2026-12-18T17:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}

	if st.State != probe.OfficialOperational || st.IncidentTitle != "" || len(probe.UnpackNotices(st.Notices)) != 1 {
		t.Errorf("state = %+v", st)
	}
}
