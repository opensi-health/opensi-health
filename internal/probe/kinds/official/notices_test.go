package official

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

const twoOpen = `{"page":{"id":"p","name":"Acme"},"components":[{"name":"API","status":"degraded_performance"}],
"incidents":[
{"id":"a1","name":"API errors","status":"investigating","impact":"minor","created_at":"2026-10-04T11:00:00Z"},
{"id":"b2","name":"Console down","status":"identified","impact":"critical","created_at":"2026-10-04T11:30:00Z"},
{"id":"c3","name":"Test incident","status":"investigating","impact":"critical","created_at":"2026-10-04T11:40:00Z"}],
"status":{"indicator":"major","description":"Partial System Outage"}}`

const oneOfTwoOpen = `{"page":{"id":"p","name":"Acme"},"components":[{"name":"API","status":"degraded_performance"}],
"incidents":[{"id":"a1","name":"API errors","status":"monitoring","impact":"minor","created_at":"2026-10-04T11:00:00Z"}],
"status":{"indicator":"minor","description":"Minor Service Outage"}}`

// Every open incident that counts is listed with the page's id of it, and one
// the page titles as a test is none. When one of them is gone, the page's
// incident list says, by that id, when it ended.
func TestI100EveryOpenIncidentIsListedAndEndsByItsOwnID(t *testing.T) {
	var closed atomic.Bool

	srv, _ := kittest.Server(t, func(w http.ResponseWriter, r *http.Request, _ <-chan struct{}) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/incidents.json"):
			// It was renamed when it was resolved: the id is what matches.
			_, _ = w.Write([]byte(`{"incidents":[{"id":"b2","name":"Console was down","status":"resolved",
"created_at":"2026-10-04T11:30:00Z","resolved_at":"2026-10-04T11:50:00Z","incident_updates":[{"status":"resolved","body":"Fixed."}]}]}`))
		case closed.Load():
			_, _ = w.Write([]byte(oneOfTwoOpen))
		default:
			_, _ = w.Write([]byte(twoOpen))
		}
	})

	m := &catalog.Monitor{ID: 3, Kind: Kind, Mode: catalog.ModeOfficial, Target: srv.URL + "/api/v2/summary.json", Format: "statuspage"}
	p := New(kittest.Deps(nil))

	st := p.Probe(context.Background(), m).Official

	list := probe.UnpackNotices(st.Notices)
	if !st.Listed || len(list) != 2 || list[0].ID != "a1" || list[1].ID != "b2" || list[0].State != probe.OfficialDegraded ||
		list[1].State != probe.OfficialMajor || st.Headline != "Partial System Outage" || st.IncidentTitle != "Console down" {
		t.Fatalf("listed %+v, headline %q, title %q", list, st.Headline, st.IncidentTitle)
	}

	closed.Store(true)

	st = p.Probe(context.Background(), m).Official

	ended := probe.UnpackEnded(st.Ended)
	if len(probe.UnpackNotices(st.Notices)) != 1 || len(ended) != 1 || ended[0].ID != "b2" || !ended[0].End.Equal(ts("2026-10-04T11:50:00Z")) {
		t.Fatalf("open %+v, ended %+v", probe.UnpackNotices(st.Notices), ended)
	}
}

// Two incidents of a feed, each with a link of its own, are both listed while
// the feed has them as being worked on.
func TestAFeedsOpenIncidentsAreEachListed(t *testing.T) {
	item := func(id, title, body, at string) string {
		return `<item><title>` + title + `</title><link>https://status.acme.test/incidents/` + id + `</link>
<description>` + body + `</description><pubDate>` + at + `</pubDate></item>`
	}
	at := time.Date(2026, 7, 16, 9, 0, 0, 0, time.UTC)
	older := item("1", "API errors", "Investigating - we are looking.", "Thu, 16 Jul 2026 08:00:00 +0000")
	newer := item("2#update-3", "Console down", "Identified - a fix is coming.", "Thu, 16 Jul 2026 08:30:00 +0000")

	read := func(items ...string) probe.OfficialState {
		st, err := parse("rss", []byte(`<rss version="2.0"><channel>`+strings.Join(items, "")+`</channel></rss>`), "", at)
		if err != nil {
			t.Fatal(err)
		}

		return st
	}

	list := probe.UnpackNotices(read(older, newer).Notices)
	if len(list) != 2 || list[0].ID != "https://status.acme.test/incidents/2" || list[1].Title != "API errors" {
		t.Fatalf("listed %+v", list)
	}

	// The newest is over; the other is not.
	st := read(older, item("2", "Console down", "Resolved - done.", "Thu, 16 Jul 2026 08:45:00 +0000"))
	if list = probe.UnpackNotices(st.Notices); len(list) != 1 || list[0].Title != "API errors" || st.State != probe.OfficialDegraded {
		t.Errorf("listed %+v, state %s", list, st.State)
	}

	if st = read(item("3", "Test incident", "Investigating - x", "Thu, 16 Jul 2026 08:50:00 +0000")); st.State != probe.OfficialOperational || st.Notices != "" {
		t.Errorf("a test incident reads %+v", st)
	}
}

// Google's lists give each incident's id and end.
func TestAListThatGivesEndsSaysThem(t *testing.T) {
	st, err := parse("gworkspace", []byte(`[{"id":"g1","begin":"2026-10-04T09:00:00Z","end":"2026-10-04T10:00:00Z",
"external_desc":"Errors","status_impact":"SERVICE_DISRUPTION","affected_products":[{"id":"p"}]}]`), "p", now)
	if err != nil {
		t.Fatal(err)
	}

	if e := probe.UnpackEnded(st.Ended); len(e) != 1 || e[0].ID != "g1" || !e[0].End.Equal(ts("2026-10-04T10:00:00Z")) {
		t.Errorf("ended = %+v", e)
	}
}

// A feed that never says when an incident ends is fetched and read for
// nothing: no state, no incident.
func TestI105AFeedThatNeverEndsOpensNothing(t *testing.T) {
	srv, _ := kittest.Server(t, func(w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) {
		_, _ = w.Write([]byte(`<rss version="2.0"><channel><item><title>Delays</title><description>Investigating</description></item></channel></rss>`))
	})

	m := &catalog.Monitor{ID: 4, Kind: Kind, Mode: catalog.ModeOfficial, Target: srv.URL, Format: "rss", NoEnds: true}

	st := New(kittest.Deps(nil)).Probe(context.Background(), m).Official
	if st.State != probe.OfficialUnknown || st.Listed || st.Notices != "" || st.IncidentTitle != "" ||
		!strings.Contains(st.Description, "never says when one ends") {
		t.Errorf("state = %+v", st)
	}
}
