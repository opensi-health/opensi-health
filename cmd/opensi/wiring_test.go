package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
)

// Every table is utf8mb4; GoFr's default connection charset is three bytes
// wide and MySQL refuses a four-byte character on it (found on a real MySQL:
// Error 1366 for a suggested service named with an emoji).
func TestTheConnectionCharsetDefaultsToUTF8MB4(t *testing.T) {
	t.Setenv("DB_CHARSET", "")
	defaultCharset()

	if got := os.Getenv("DB_CHARSET"); got != "utf8mb4" {
		t.Fatalf("DB_CHARSET = %q, want utf8mb4", got)
	}

	// A charset the operator set in the environment is kept.
	t.Setenv("DB_CHARSET", "latin1")
	defaultCharset()

	if got := os.Getenv("DB_CHARSET"); got != "latin1" {
		t.Fatalf("DB_CHARSET = %q, the operator's latin1 was replaced", got)
	}
}

// A probe instance posts every ten seconds. Told to stop, it must post what
// it still holds, once, and not before.
func TestAProbeInstancePostsWhatItHoldsWhenToldToStop(t *testing.T) {
	const key = "shared-secret"

	var (
		mu      sync.Mutex
		batches []sched.Batch
	)

	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		ts, _ := strconv.ParseInt(r.Header.Get(sched.HeaderTimestamp), 10, 64)
		if r.URL.Path != "/internal/ingest" || sched.Sign(key, ts, body) != r.Header.Get(sched.HeaderSignature) {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		var b sched.Batch
		_ = json.Unmarshal(body, &b)

		mu.Lock()
		batches = append(batches, b)
		mu.Unlock()
	}))
	defer main.Close()

	remote := &sched.Remote{URL: main.URL, Secret: key}
	at := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	remote.Add(probe.Result{MonitorID: 7, At: at, Region: "fra", Class: probe.OK, Total: 200 * time.Millisecond, HTTP: 200})
	remote.Add(probe.Result{MonitorID: 8, At: at, Region: "fra", Class: probe.ServerError, Total: time.Second, HTTP: 503})

	var (
		parked atomic.Bool
		errs   atomic.Int32
	)

	stopping := make(chan os.Signal, 1)
	job := lastFlush(&parked, stopping, lastPost(context.Background(), remote, func(string, ...any) { errs.Add(1) }))

	done := make(chan struct{})

	go func() {
		job(nil)
		close(done)
	}()

	for i := 0; !parked.Load(); i++ {
		if i > 2000 {
			t.Fatal("the job never parked")
		}

		time.Sleep(time.Millisecond)
	}

	mu.Lock()
	early := len(batches)
	mu.Unlock()

	if early != 0 {
		t.Fatalf("%d batches posted before the stop signal", early)
	}

	stopping <- syscall.SIGTERM

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stop signal did not release the job")
	}

	mu.Lock()
	defer mu.Unlock()

	if len(batches) != 1 || len(batches[0].Results) != 2 || batches[0].Results[1].MonitorID != 8 || batches[0].Results[0].Region != "fra" {
		t.Fatalf("posted on stop: %+v, want one batch with both results", batches)
	}

	if errs.Load() != 0 {
		t.Fatalf("%d errors logged", errs.Load())
	}

	// Nothing is left, so nothing is posted twice.
	if err := remote.Flush(context.Background()); err != nil || len(batches) != 1 {
		t.Fatalf("a second flush posted again: %d batches, %v", len(batches), err)
	}
}

// The main instance is away when the probe instance stops: the error is
// logged and the stop is not held up.
func TestAProbeInstanceStopsWhenTheMainInstanceIsAway(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()

	remote := &sched.Remote{URL: gone.URL, Secret: "k", Client: &http.Client{Timeout: time.Second}}
	remote.Add(probe.Result{MonitorID: 7, Region: "fra"})

	var errs atomic.Int32

	lastPost(context.Background(), remote, func(string, ...any) { errs.Add(1) })(nil)

	if errs.Load() != 1 {
		t.Fatalf("%d errors logged, want 1", errs.Load())
	}
}
