package official

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// A test entry puts the page's own mark on. While it is the only open one and
// every part is up, the page reports no problem.
func TestAPageWithOnlyATestEntryOpenReportsNoProblem(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	statuspage := func(part, extra string) string {
		return `{"page":{"id":"p"},"status":{"indicator":"minor","description":"Partially Degraded Service"},
"components":[{"name":"API","status":"` + part + `"}],"incidents":[{"id":"t","name":"Test incident","status":"investigating","impact":"minor","created_at":"2026-12-22T11:00:00Z"}` + extra + `]}`
	}
	better := func(part string) string {
		return `{"data":{"id":"1","type":"status_page","attributes":{"aggregate_state":"degraded"}},"included":[
{"id":"7","type":"status_page_resource","attributes":{"status":"` + part + `"}},
{"id":"9","type":"status_report","attributes":{"title":"Test incident","starts_at":"2026-12-22T11:00:00Z","aggregate_state":"degraded"}}]}`
	}

	const real = `,{"id":"a","name":"API errors","status":"investigating","impact":"minor","created_at":"2026-12-22T11:30:00Z"}`

	for _, c := range []struct {
		name, format, body string
		up                 bool
	}{
		{"statuspage", "statuspage", statuspage("operational", ""), true},
		{"statuspage, a part is not up", "statuspage", statuspage("degraded_performance", ""), false},
		{"statuspage, a real one too", "statuspage", statuspage("operational", real), false},
		{"better stack", "betterstack", better("operational"), true},
		{"better stack, a part is not up", "betterstack", better("degraded"), false},
		{"instatus", "instatus", `{"page":{"status":"HASISSUES"},"activeIncidents":[{"id":"t","name":"Test incident","impact":"DEGRADEDPERFORMANCE"}]}`, true},
		{"instatus, a real one too", "instatus", `{"page":{"status":"HASISSUES"},"activeIncidents":[{"id":"t","name":"Test incident"},{"id":"a","name":"API errors"}]}`, false},
	} {
		st, err := parse(c.format, []byte(c.body), "", now)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}

		if (st.State == probe.OfficialOperational) != c.up || c.up && (st.Notices != "" || st.IncidentTitle != "" || st.Headline != "") {
			t.Errorf("%s: %+v", c.name, st)
		}
	}
}

// A feed's closing entry says when the incident ended.
func TestAFeedsClosingEntryGivesTheEnd(t *testing.T) {
	now := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	item := func(title, text, clock, link string) string {
		return `<item><title>` + title + `</title><description>` + text + `</description><pubDate>Tue, 22 Dec 2026 ` + clock + `:00 GMT</pubDate><link>https://s.test/i/` + link + `</link></item>`
	}
	at := func(h, m int) time.Time { return time.Date(2026, 12, 22, h, m, 0, 0, time.UTC) }

	read := func(items string) ([]probe.Ended, []probe.Notice) {
		t.Helper()

		st, err := parseFeed([]byte("<rss><channel>"+items+"</channel></rss>"), "", now)
		if err != nil {
			t.Fatal(err)
		}

		return probe.UnpackEnded(st.Ended), probe.UnpackNotices(st.Notices)
	}

	// An entry per update: the first one that closes it, not the later note.
	ended, _ := read(item("API errors", "Postmortem. The incident is resolved.", "14:00", "a") + item("API errors", "This has been resolved.", "13:00", "a") +
		item("API errors", "We are investigating.", "12:00", "a"))
	if len(ended) != 1 || ended[0].ID != "https://s.test/i/a" || !ended[0].Started.Equal(at(12, 0)) || !ended[0].End.Equal(at(13, 0)) {
		t.Errorf("an entry per update: %+v", ended)
	}

	// One entry for all: its date is the latest update's, and no start.
	ended, _ = read(item("API errors", "This has been resolved.", "13:00", "b"))
	if len(ended) != 1 || !ended[0].Started.IsZero() || !ended[0].End.Equal(at(13, 0)) {
		t.Errorf("one entry: %+v", ended)
	}

	// One that is open has no end, and maintenance is no incident.
	ended, open := read(item("API errors", "We are investigating.", "12:00", "c") + item("Scheduled maintenance", "Completed.", "11:00", "d"))
	if len(ended) != 0 || len(open) != 1 || !open[0].Redated {
		t.Errorf("open: ended %+v, open %+v", ended, open)
	}
}
