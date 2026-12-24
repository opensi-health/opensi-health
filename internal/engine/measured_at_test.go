package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// A model called once a day stands beside an API server checked every minute.
// The time of our own check is that of the newest of the two: else a page
// would say "checked 20 h ago" of a service it looked at a minute ago.
func TestOurOwnCheckIsDatedByTheNewestOfCallAndEndpoint(t *testing.T) {
	f := newFixture(t)
	small, live := f.monitor("acme", catalog.ModeInference, "small"), f.monitor("acme", catalog.ModeLiveness, "")
	small.Every = 24 * time.Hour

	called := f.now
	f.eng.Ingest(probe.Result{MonitorID: small.ID, At: called, Region: "bom", Class: probe.OK, HTTP: 200, TTFT: 300 * time.Millisecond, Total: 400 * time.Millisecond})

	for i := 0; i <= 5*60; i++ {
		f.eng.Ingest(probe.Result{MonitorID: live.ID, At: called.Add(time.Duration(i) * time.Minute), Region: "bom", Class: probe.OK, HTTP: 200, Total: 80 * time.Millisecond})
	}

	last := called.Add(5 * time.Hour)
	if v := f.eng.Build(last.Add(20 * time.Second)).Service("acme"); !v.MeasuredAt.Equal(last) {
		t.Errorf("our own check is dated %v, want the endpoint check of %v (the call was at %v)", v.MeasuredAt, last, called)
	}
}
