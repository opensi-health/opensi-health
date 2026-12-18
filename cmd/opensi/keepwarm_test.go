package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeepWarmEveryReadsTheSetting(t *testing.T) {
	for v, want := range map[string]struct {
		every time.Duration
		ok    bool
	}{
		"": {0, true}, "off": {0, true}, "5m": {5 * time.Minute, true}, "1m": {time.Minute, true},
		"30s": {0, false}, "five": {0, false}, "-5m": {0, false},
	} {
		if every, ok := keepWarmEvery(v); every != want.every || ok != want.ok {
			t.Errorf("KEEP_WARM %q: %s %v, want %s %v", v, every, ok, want.every, want.ok)
		}
	}
}

// The loop asks the liveness path of the public address, says who it is, and
// stops with its context.
func TestKeepWarmAsksTheLivenessPath(t *testing.T) {
	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != keepWarmPath || r.Header.Get("User-Agent") != "opensi-keep-warm" {
			t.Errorf("asked %s as %q", r.URL.Path, r.Header.Get("User-Agent"))
		}

		hits.Add(1)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		keepWarm(ctx, srv.Client(), srv.URL, 10*time.Millisecond, func(f string, a ...any) { t.Errorf(f, a...) })
		close(done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for hits.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	cancel()
	<-done

	if hits.Load() < 3 {
		t.Fatalf("%d requests, want at least 3", hits.Load())
	}
}
