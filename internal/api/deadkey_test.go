package api

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// On a live server /api/v1/status answered "uptime_24h": 0 for a gateway
// whose key had no credit: every model call was HTTP 402 (stored as class 7),
// and the only results that counted were the calls that timed out. A figure
// with nothing behind it is left out of the JSON, never sent as 0.
func TestStatusOmitsFiguresOfAServiceWhoseKeyIsRefused(t *testing.T) {
	f := newFixture(t)

	model := monitor(t, f.cat, "hush", "hush-1")
	live := monitor(t, f.cat, "hush", "models")

	// What was already stored: buckets of "0 of N".
	for i := 1; i <= 10; i++ {
		f.eng.History().Load(model.ID, engine.Grain1m, engine.Bucket{At: now.Add(-time.Duration(i) * 61 * time.Minute), N: 1, OK: 0, T95: 30001})
	}

	hush := func(at time.Time) map[string]any {
		t.Helper()

		f.eng.Invalidate()
		f.eng.Build(at)

		body, code, _ := f.get(t, f.status, "", nil, nil)
		if code != 200 {
			t.Fatalf("status %d", code)
		}

		for _, s := range body["services"].([]any) {
			if s := s.(map[string]any); s["slug"] == "hush" {
				return s
			}
		}

		t.Fatal("hush is not listed")

		return nil
	}

	// The key runs dry: the model answers 402, with a timeout now and then;
	// the model list still answers 200.
	at := now

	for i := range 10 {
		at = now.Add(time.Duration(i) * time.Minute)

		r := probe.Result{MonitorID: model.ID, At: at, Region: "bom", Class: probe.Inconclusive, HTTP: 402, Total: 50 * time.Millisecond}
		if i == 6 {
			r.Class, r.HTTP, r.Total = probe.Timeout, 0, 30001*time.Millisecond
		}

		f.eng.Ingest(r)
		f.eng.Ingest(probe.Result{MonitorID: live.ID, At: at, Region: "bom", Class: probe.OK, HTTP: 200, Total: 300 * time.Millisecond})

		if r.Class.Ours() || f.eng.Excused(r) {
			continue
		}

		f.eng.History().AddMinute(model.ID, engine.Bucket{At: at.Truncate(time.Minute), N: 1})
	}

	s := hush(at.Add(30 * time.Second))

	// Operational on the model list alone: its uptime, no first-token time.
	if s["status"] != "operational" || s["uptime_24h"] != float64(1) {
		t.Errorf("hush on its model list: status %v, uptime %v; want operational and 1", s["status"], s["uptime_24h"])
	}

	if _, has := s["p95_ttft_ms"]; has {
		t.Errorf("hush sends p95_ttft_ms %v although no model call was answered", s["p95_ttft_ms"])
	}

	if _, has := s["models"]; has {
		t.Errorf("hush lists models: %v", s["models"])
	}

	// The key is revoked outright: the model list is refused too. Nothing
	// is measured, so no figure is sent at all.
	for i := range engine.RefusedAfter {
		at = at.Add(time.Minute)
		f.eng.Ingest(probe.Result{MonitorID: live.ID, At: at, Region: "bom", Class: probe.ClassifyStatus(401), HTTP: 401, Total: 40 * time.Millisecond})
		f.eng.Ingest(probe.Result{MonitorID: model.ID, At: at.Add(time.Duration(i) * time.Second), Region: "bom", Class: probe.ClassifyStatus(401), HTTP: 401})
	}

	// Past the freshness of the last good model-list answer.
	s = hush(at.Add(10 * time.Minute))

	for _, field := range []string{"uptime_24h", "uptime_90d", "p95_ttft_ms", "models"} {
		if v, has := s[field]; has {
			t.Errorf("hush with a revoked key sends %s = %v, want the field left out", field, v)
		}
	}

	if s["status"] != "no-data" {
		t.Errorf("hush with a revoked key: status %v, want no-data", s["status"])
	}
}
