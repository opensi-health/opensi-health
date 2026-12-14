//go:build integration

package itest

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/sched"
)

// captured is one request a probe instance sent to the main instance.
type captured struct {
	header http.Header
	body   []byte
	status int
}

// relay stands between a probe instance and the main instance and keeps what
// passes, so that a real request can be replayed.
type relay struct {
	url string

	mu   sync.Mutex
	seen []captured
}

func newRelay(t *testing.T, target string) *relay {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	r := &relay{url: "http://" + l.Addr().String()}

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)

		out, _ := http.NewRequest(req.Method, target+req.URL.Path, bytes.NewReader(body))
		out.Header = req.Header.Clone()

		resp, err := client.Do(out)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)

			return
		}
		defer resp.Body.Close()

		answer, _ := io.ReadAll(resp.Body)

		r.mu.Lock()
		r.seen = append(r.seen, captured{header: req.Header.Clone(), body: body, status: resp.StatusCode})
		r.mu.Unlock()

		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(answer)
	})}

	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })

	return r
}

func (r *relay) requests() []captured {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]captured(nil), r.seen...)
}

// A main instance and a probe instance in another region, both simulated:
// the probe instance posts signed batches, the main instance stores them, and
// everything that is not a fresh, correctly signed batch is refused.
func TestProbeInstancePostsToTheMainInstance(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	key := secret()

	main := h.start("main", name, map[string]string{"INGEST_SECRET": key})
	via := newRelay(t, main.base)

	worker := h.start("worker", "", map[string]string{"ROLE": "probe", "REGION": "fra", "MAIN_URL": via.url, "INGEST_SECRET": key})

	// A probe instance with another secret: the main instance must refuse it.
	stranger := h.start("stranger", "", map[string]string{"ROLE": "probe", "REGION": "sin", "MAIN_URL": main.base, "INGEST_SECRET": secret()})

	if !strings.Contains(worker.log(), "posting to "+via.url) {
		t.Fatalf("the worker does not say where it posts:\n%s", tail(worker.log(), 5))
	}

	// The worker dispatches at the top of the minute and posts every ten
	// seconds; the main instance writes a minute once it has passed.
	eventually(t, 200*time.Second, "rows from the worker's region in MySQL", func() bool {
		return count(t, db, `SELECT COUNT(*) FROM probes WHERE region = 'fra'`) > 0
	})

	reqs := via.requests()
	if len(reqs) == 0 {
		t.Fatal("rows arrived but the relay saw no request")
	}

	sent := 0

	for _, r := range reqs {
		if r.status != 200 {
			t.Errorf("a batch of the worker was answered %d", r.status)
		}

		if r.header.Get(sched.HeaderSignature) == "" || r.header.Get(sched.HeaderTimestamp) == "" {
			t.Errorf("a batch of the worker was not signed: %v", r.header)
		}

		// The signature is the one the shared secret gives.
		ts, _ := strconv.ParseInt(r.header.Get(sched.HeaderTimestamp), 10, 64)
		if sched.Sign(key, ts, r.body) != r.header.Get(sched.HeaderSignature) {
			t.Error("a batch of the worker does not carry the signature of the shared secret")
		}

		var b sched.Batch
		if err := json.Unmarshal(r.body, &b); err != nil {
			t.Fatalf("a batch of the worker is not JSON: %v", err)
		}

		for _, w := range b.Results {
			if w.Region != "fra" {
				t.Fatalf("the worker sent a result for region %q", w.Region)
			}
		}

		sent += len(b.Results)
	}

	// Every monitor is known to both (the same catalog), so nothing is dropped:
	// what was sent before the last flush is what is stored.
	monitors := count(t, db, `SELECT COUNT(*) FROM monitors WHERE enabled = 1`)
	t.Logf("the worker sent %d results in %d batches; MySQL holds %d rows of region fra, %d of region bom; %d monitors",
		sent, len(reqs), count(t, db, `SELECT COUNT(*) FROM probes WHERE region = 'fra'`), count(t, db, `SELECT COUNT(*) FROM probes WHERE region = 'bom'`), monitors)

	// A captured request sent again, signature and all: refused.
	replay := reqs[0]
	header := map[string]string{
		"Content-Type":        "application/json",
		sched.HeaderTimestamp: replay.header.Get(sched.HeaderTimestamp),
		sched.HeaderSignature: replay.header.Get(sched.HeaderSignature),
	}

	if code, body := main.post("/internal/ingest", header, replay.body); code != 401 || !strings.Contains(string(body), "already received") {
		t.Errorf("a replayed batch was answered %d %s; want 401", code, body)
	}

	var known uint32
	if err := db.QueryRow(`SELECT id FROM monitors WHERE enabled = 1 ORDER BY id LIMIT 1`).Scan(&known); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	one := sched.Wire{MonitorID: known, At: now.Add(-time.Second), Region: "tst", Class: 0, TTFTms: 100, Totalms: 200, HTTP: 200}

	refused := func(what string, header map[string]string, body []byte) {
		t.Helper()

		if code, raw := main.post("/internal/ingest", header, body); code != 401 {
			t.Errorf("%s was answered %d %s; want 401", what, code, raw)
		}
	}

	// A wrong secret, no signature, a body changed after signing, a signature
	// older than the window.
	hd, body := signedBatch(t, secret(), now, one)
	refused("a batch signed with another secret", hd, body)

	refused("a batch without a signature", map[string]string{"Content-Type": "application/json"}, body)

	hd, body = signedBatch(t, key, now, one)
	refused("a batch changed after it was signed", hd, bytes.Replace(body, []byte(`"tst"`), []byte(`"tsu"`), 1))

	hd, body = signedBatch(t, key, now.Add(-sched.SignatureWindow-time.Minute), one)
	refused("a batch signed six minutes ago", hd, body)

	// The stranger's batches were refused, and it says so.
	if !stranger.logged(100*time.Second, "main instance answered 401") {
		t.Errorf("the instance with another secret did not log a refusal:\n%s", tail(stranger.log(), 5))
	}

	// A good batch with results the main instance must not take: a monitor it
	// does not know, one stamped in the future, one older than a day. They
	// are dropped and counted; the good one is accepted.
	hd, body = signedBatch(t, key, time.Now().UTC(),
		one,
		sched.Wire{MonitorID: 4294967295, At: now, Region: "tst", Totalms: 1},
		sched.Wire{MonitorID: known, At: now.Add(10 * time.Minute), Region: "tst", Totalms: 1},
		sched.Wire{MonitorID: known, At: now.Add(-25 * time.Hour), Region: "tst", Totalms: 1},
	)

	code, raw := main.post("/internal/ingest", hd, body)

	var ans ingestAnswer
	_ = json.Unmarshal(raw, &ans)

	if code != 200 || ans.Data.Accepted != 1 || ans.Data.Dropped != 3 {
		t.Errorf("the mixed batch was answered %d %s; want 200 with accepted 1, dropped 3", code, raw)
	}

	// And the same good batch again is a replay.
	refused("the mixed batch sent twice", hd, body)

	// The worker is stopped while it holds results it has not posted yet (it
	// posts every ten seconds). They must be posted before it exits.
	posted := func() int {
		n := 0

		for _, r := range via.requests() {
			var b sched.Batch
			if r.status == 200 && json.Unmarshal(r.body, &b) == nil {
				n += len(b.Results)
			}
		}

		return n
	}

	eventually(t, 150*time.Second, "the worker to hold results it has not posted", func() bool {
		return int(worker.metric("opensi_probes_total")) > posted()
	})

	ran, had := int(worker.metric("opensi_probes_total")), posted()
	worker.stop(syscall.SIGTERM, grace+5*time.Second)

	if got := posted(); got < ran {
		t.Errorf("the worker had run %d probes and posted %d when it was told to stop; %d were posted by the time it exited: %d results lost",
			ran, had, got, ran-got)
	}

	// Stop the main instance: everything it accepted is written.
	stranger.stop(syscall.SIGTERM, grace+5*time.Second)
	main.stop(syscall.SIGTERM, grace+5*time.Second)

	if n := count(t, db, `SELECT COUNT(*) FROM probes WHERE region = 'tst'`); n != 1 {
		t.Errorf("%d rows of the test's own batch are stored, want the 1 accepted", n)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM probes WHERE monitor_id = 4294967295`); n != 0 {
		t.Errorf("%d rows for a monitor the main instance does not know", n)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM probes WHERE region = 'sin'`); n != 0 {
		t.Errorf("%d rows from the instance with another secret", n)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM probes WHERE region = 'tsu'`); n != 0 {
		t.Errorf("%d rows from the batch changed after signing", n)
	}

	// The main instance kept probing its own region meanwhile, and the two
	// regions of one monitor and minute are counted together.
	if n := count(t, db, `SELECT COUNT(*) FROM probes WHERE region = 'bom'`); n == 0 {
		t.Error("the main instance stored no result of its own region")
	}

	rollupsAgreeWithProbes(t, db, time.Now().UTC().Add(time.Hour))

	main.noRealCalls(db)
	worker.noRealCalls(nil)
	stranger.noRealCalls(nil)
}
