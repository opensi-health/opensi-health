package web

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// unreadShot gives a site's snapshot a record of the time without a reading, the
// same for every service.
func unreadShot(w *Web, since time.Time, gaps ...incident.Period) *engine.Snapshot {
	s := w.Engine.Snapshot().Public()

	for _, one := range []*engine.Snapshot{s, s.Full()} {
		one.Unread, one.UnreadSince = gaps, since

		for _, v := range one.Services {
			v.Unread = gaps
		}
	}

	return s
}

func TestAReportSaysHowLongWeReadNothing(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)
	at := func(m time.Month, d, h, min int) time.Time { return time.Date(2026, m, d, h, min, 0, 0, time.UTC) }
	s := unreadShot(w, at(time.September, 10, 8, 0),
		// Over the end of August: only September's part is September's.
		incident.Period{From: at(time.August, 31, 23, 30), To: at(time.September, 1, 0, 30)},
		incident.Period{From: at(time.September, 24, 1, 0), To: at(time.September, 24, 8, 48)})

	rep := Build(s, "2026-09", now)
	want := "We had no readings of any service for 8 h 18 min in September 2026. An incident in that time may be missing. " +
		"Our record of missed readings starts on 10 Sep."

	if got := rep.UnreadNote(); got != want {
		t.Errorf("report: %q, want %q", got, want)
	}

	row := *reportRowOf(t, rep, "openai")
	if row.Unread != 8*time.Hour+18*time.Minute || rep.UnreadRow(row) != "" {
		t.Errorf("row: %s, note %q", row.Unread, rep.UnreadRow(row))
	}

	// A service missed for longer than all of them says so in its row.
	row.Unread += time.Hour
	if got := rep.UnreadRow(row); got != "No readings for 9 h 18 min" {
		t.Errorf("row note %q", got)
	}

	running := *rep
	running.Complete = false

	if got, want := running.UnreadNoteOf(*reportRowOf(t, rep, "openai"), "OpenAI"), "We had no readings of OpenAI for 8 h 18 min in September 2026. Our record of missed readings starts on 10 Sep."; got != want {
		t.Errorf("a running month: %q, want %q", got, want)
	}

	// The figure is stored with the report.
	body, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}

	back := &Report{}
	if err := json.Unmarshal(body, back); err != nil || back.UnreadNote() != want {
		t.Errorf("stored report: %q, %v", back.UnreadNote(), err)
	}

	if body := page(t, w, "/uptime/openai/2026-09"); !strings.Contains(body,
		"No readings for 8 h 18 min of the month. Our record of missed readings starts on 10 Sep.") {
		t.Errorf("the description does not say where the record starts")
	}

	for path, say := range map[string]string{
		"/reports/2026-09": want,
		"/uptime/openai/2026-09": "We had no readings of OpenAI for 8 h 18 min in September 2026. " +
			"Our record of missed readings starts on 10 Sep.",
		"/incidents": "We had no readings of any service for 8 h 48 min on 31 Aug, 1 Sep and 24 Sep, " +
			"so an incident in that time may be missing from this list.",
	} {
		if text := strings.Join(strings.Fields(visible(page(t, w, path))), " "); !strings.Contains(text, say) {
			t.Errorf("%s does not say %q", path, say)
		}
	}
}

func TestNoPageSpeaksOfReadingsWithoutAGap(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	unreadShot(w, time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC))

	for _, path := range []string{"/reports/2026-09", "/uptime/openai/2026-09", "/incidents"} {
		if body := page(t, w, path); strings.Contains(body, "no readings") || strings.Contains(body, "missed readings") {
			t.Errorf("%s speaks of readings", path)
		}
	}
}

func TestTheIncidentListSaysWhenWeReadNothing(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	at := func(d, h int) time.Time { return time.Date(2026, 12, d, h, 0, 0, 0, time.UTC) }
	since := at(22, 0)
	watched := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)

	shot := &engine.Snapshot{UnreadSince: since, Unread: []incident.Period{{From: at(24, 1), To: at(24, 3)}, {From: at(25, 23), To: at(26, 1)}}}
	got := incidentsUnread(shot, watched, now)
	want := "We had no readings of any service for 4 h on 24 Dec, 25 Dec and 26 Dec, so an incident in that time may be missing from this list. " +
		"Our record of missed readings starts on 22 Dec."

	if got != want {
		t.Errorf("%q, want %q", got, want)
	}

	if got := incidentsUnread(&engine.Snapshot{UnreadSince: since}, watched, now); got != "" {
		t.Errorf("no gap: %q", got)
	}
}

func TestADayWeDidNotReadIsNotADayWithoutAnIncident(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	v := &engine.Service{Def: &catalog.Service{ID: 7}, Unread: []incident.Period{{From: day(24), To: day(25).Add(2 * time.Hour)}}}

	tips := ""
	for _, b := range statusDays(v, nil, day(23), now) {
		tips += b.Tip + "\n"
	}

	for _, want := range []string{"24 Dec: no readings all day\n", "25 Dec: no incident reported by the official status page · no readings for 2 h\n"} {
		if !strings.Contains(tips, want) {
			t.Errorf("no %q in:\n%s", want, tips)
		}
	}

	// A minor incident the page dates into that day does not make it a day
	// we read.
	minor := &incident.Incident{ID: 1, ServiceID: 7, Severity: status.Degraded, StartedAt: day(24).Add(time.Hour), ResolvedAt: day(24).Add(2 * time.Hour),
		Detail: incident.Detail{Source: incident.SourceOfficial, Impact: probe.ImpactMinor}}

	bars := statusDays(v, []*incident.Incident{minor}, day(23), now)
	if got := bars[1]; got.Status != status.NoData || got.Tip != "24 Dec: no readings all day · "+engine.MinorTip {
		t.Errorf("a day without a reading and with a minor incident is %v, %q", got.Status, got.Tip)
	}
}

// A day on which nothing was read is not among the days watched.
func TestADayWithoutAReadingIsNotADayWatched(t *testing.T) {
	t.Parallel()

	w, now := seoSite(t)
	s := w.Engine.Snapshot().Public()

	var v *engine.Service

	for _, x := range s.Services {
		if o, ok := outagesOf(s, x, now); ok && o.Watched && o.Days > 3 {
			v = x

			break
		}
	}

	if v == nil {
		t.Fatal("no service that is only watched")
	}

	before, _ := outagesOf(s, v, now)
	today := now.UTC().Truncate(24 * time.Hour)
	v.Unread = []incident.Period{{From: today.AddDate(0, 0, -2), To: today}}

	// A day with an incident keeps its colour and still counts.
	lost := 2

	for _, inc := range s.Incidents {
		if inc.ServiceID == v.Def.ID && incident.Covered(inc.CountedSpans(now), today.AddDate(0, 0, -2), today) > 0 {
			t.Skip("the fixture has an incident on those days")
		}
	}

	if after, _ := outagesOf(s, v, now); after.Days != before.Days-lost || after.Span != fmt.Sprintf("the %d days we have watched it", after.Days) {
		t.Errorf("days %d, span %q; before: %d, %q", after.Days, after.Span, before.Days, before.Span)
	}
}
