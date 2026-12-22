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

const saidSummary = `{"page":{"id":"p","name":"Acme"},"components":[{"name":"API","status":"degraded_performance"}],
"incidents":[{"name":"API errors","status":"investigating","impact":"minor","created_at":"2026-10-04T11:00:00Z"}],
"status":{"indicator":"minor","description":"Minor Service Outage"}}`

func saidList(status, resolved string) string {
	return `{"page":{"id":"p","url":"https://status.acme.test"},"incidents":[
{"id":"abc","name":"API errors","status":"` + status + `","impact":"minor","created_at":"2026-10-04T11:00:00Z",` + resolved + `
 "shortlink":"https://stspg.test/abc",
 "incident_updates":[
  {"status":"identified","body":"` + strings.Repeat("x", 2500) + `","created_at":"2026-10-04T11:06:00Z"},
  {"status":"u6","body":"six","created_at":"2026-10-04T11:05:00Z"},
  {"status":"u5","body":"five","created_at":"2026-10-04T11:04:00Z"},
  {"status":"u4","body":"four","created_at":"2026-10-04T11:03:00Z"},
  {"status":"u3","body":"<p>This is due to an <b>AWS</b> outage.</p>","created_at":"2026-10-04T11:02:00Z"},
  {"status":"u1","body":"one","created_at":"2026-10-04T11:00:00Z"}]}]}`
}

func saidMonitor(url string) *catalog.Monitor {
	return &catalog.Monitor{ID: 7, Kind: Kind, Mode: catalog.ModeOfficial, Target: url + "/api/v2/summary.json", Format: "statuspage"}
}

// The page's own words are read when its incident first appears and on every
// fifth reading after, and nothing is asked while nothing is open.
func TestTheIncidentsWordsAreReadWhenItAppearsAndEveryFifthReading(t *testing.T) {
	var (
		phase, hits atomic.Int32 // phase 0 quiet, 1 open, 2 list broken, 3 closed
	)

	srv, _ := kittest.Server(t, func(w http.ResponseWriter, r *http.Request, _ <-chan struct{}) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/incidents.json"):
			hits.Add(1)

			switch phase.Load() {
			case 2:
				w.WriteHeader(http.StatusInternalServerError)
			case 3:
				_, _ = w.Write([]byte(saidList("resolved", `"resolved_at":"2026-10-04T11:30:00Z",`)))
			default:
				_, _ = w.Write([]byte(saidList("investigating", "")))
			}
		case phase.Load() == 1 || phase.Load() == 2:
			_, _ = w.Write([]byte(saidSummary))
		default:
			_, _ = w.Write([]byte(statuspageOK))
		}
	})

	p := New(kittest.Deps(nil))
	m := saidMonitor(srv.URL)
	read := func() *probe.OfficialState {
		r := p.Probe(context.Background(), m)
		if r.Class != probe.OK || r.Official == nil {
			t.Fatalf("reading = %+v", r)
		}

		return r.Official
	}

	if st := read(); st.Said != "" || hits.Load() != 0 {
		t.Fatalf("a quiet page: said %q after %d requests", st.Said, hits.Load())
	}

	phase.Store(1)

	for i := range 11 {
		st := read()

		if want := int32(1 + i/5); hits.Load() != want {
			t.Fatalf("reading %d with the incident open: %d requests, want %d", i, hits.Load(), want)
		}

		words := probe.UnpackWords(st.Said)
		if len(words.Updates) != probe.SaidMax {
			t.Fatalf("reading %d keeps %d updates, want %d", i, len(words.Updates), probe.SaidMax)
		}

		first, last := words.Updates[0], words.Updates[len(words.Updates)-1]
		if !strings.Contains(first.Text, "due to an AWS outage") || first.URL != "https://stspg.test/abc" ||
			!first.At.Equal(ts("2026-10-04T11:02:00Z")) || len([]rune(last.Text)) != probe.SaidRunes {
			t.Fatalf("updates = %q … %d characters, %q at %v", first.Text, len(last.Text), first.URL, first.At)
		}

		if words.Title != "API errors" || !words.Started.Equal(ts("2026-10-04T11:00:00Z")) {
			t.Fatalf("words are of %q at %v", words.Title, words.Started)
		}
	}

	// A list that cannot be read changes nothing of what was read.
	phase.Store(2)

	for range 6 {
		if st := read(); st.State != probe.OfficialDegraded || st.IncidentTitle != "API errors" || st.Said == "" {
			t.Fatalf("with the list broken: %+v", st)
		}
	}

	// The closing update is read too.
	phase.Store(3)

	st := read()
	if words := probe.UnpackWords(st.ClosedSaid); words.Title != "API errors" || len(words.Updates) == 0 || st.Said != "" {
		t.Fatalf("after the close: said %q, closed %q", st.Said, st.ClosedSaid)
	}

	at := hits.Load()

	for range 8 {
		read()
	}

	if hits.Load() != at {
		t.Errorf("a quiet page was asked %d more times", hits.Load()-at)
	}
}

// The list is asked of the page itself: a redirect to another host is not
// followed, and the status reads as it did.
func TestTheWordsAreNotReadFromAnotherHost(t *testing.T) {
	var away atomic.Int32

	other, _ := kittest.Server(t, func(w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) {
		away.Add(1)
		_, _ = w.Write([]byte(saidList("investigating", "")))
	})
	srv, _ := kittest.Server(t, func(w http.ResponseWriter, r *http.Request, _ <-chan struct{}) {
		if strings.HasSuffix(r.URL.Path, "/incidents.json") {
			http.Redirect(w, r, other.URL+"/incidents.json", http.StatusFound)
			return
		}

		_, _ = w.Write([]byte(saidSummary))
	})

	r := New(kittest.Deps(nil)).Probe(context.Background(), saidMonitor(srv.URL))
	if r.Official == nil || r.Official.State != probe.OfficialDegraded || r.Official.Said != "" || away.Load() != 0 {
		t.Errorf("reading = %+v, %d requests elsewhere", r.Official, away.Load())
	}
}

const feedSaid = `<?xml version="1.0"?><rss version="2.0"><channel>
<item><title>Hub unavailable</title><link>https://status.hf.test/incident/1</link>
 <pubDate>Thu, 16 Jul 2026 08:30:00 +0000</pubDate><description>&lt;p&gt;The Hub is down following a global outage from Amazon Web Services.&lt;/p&gt;</description></item>
%s
<item><title>Older</title><link>https://status.hf.test/incident/0</link><pubDate>Wed, 01 Jul 2026 08:30:00 +0000</pubDate><description>Resolved.</description></item>
</channel></rss>`

func TestAFeedsEntriesAreItsWords(t *testing.T) {
	at := time.Date(2026, 7, 16, 9, 0, 0, 0, time.UTC)

	st, err := parse("rss", []byte(strings.Replace(feedSaid, "%s", "", 1)), "", at)
	if err != nil {
		t.Fatal(err)
	}

	w := probe.UnpackWords(st.Said)
	if len(w.Updates) != 1 || w.Updates[0].URL != "https://status.hf.test/incident/1" ||
		w.Updates[0].Text != "The Hub is down following a global outage from Amazon Web Services." || st.ClosedSaid != "" {
		t.Errorf("open feed: said %+v, closed %q", w, st.ClosedSaid)
	}

	closing := `<item><title>Resolved: Hub unavailable</title><link>https://status.hf.test/incident/1</link>
 <pubDate>Thu, 16 Jul 2026 10:00:00 +0000</pubDate><description>Root cause confirmed to global Amazon Web Services outage.</description></item>`

	st, err = parse("rss", []byte(strings.Replace(feedSaid, "%s", closing, 1)), "", at.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	w = probe.UnpackWords(st.ClosedSaid)
	if st.State != probe.OfficialOperational || st.Said != "" || len(w.Updates) != 2 ||
		!w.Started.Equal(time.Date(2026, 7, 16, 8, 30, 0, 0, time.UTC)) || !strings.HasPrefix(w.Updates[1].Text, "Root cause") {
		t.Errorf("closed feed: %+v, words %+v", st, w)
	}
}

func TestBetterStacksUpdatesAreItsWords(t *testing.T) {
	doc := strings.Replace(betterStackOpen, `{"type":"status_report",`, `{"id":"7","type":"status_update","attributes":{"message":"This is due to an AWS outage.","published_at":"2026-12-18T15:55:00.000Z","status_report_id":1}},
 {"id":"1","type":"status_report",`, 1)

	st, err := parse("betterstack", []byte(doc), "", now)
	if err != nil {
		t.Fatal(err)
	}

	if w := probe.UnpackWords(st.Said); len(w.Updates) != 1 || w.Updates[0].Text != "This is due to an AWS outage." {
		t.Errorf("words = %+v", w)
	}
}
