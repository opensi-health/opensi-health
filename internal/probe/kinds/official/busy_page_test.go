package official

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A Better Stack page never marks a report as a major outage. When every part
// is down it is one, and it opens as one at its second reading, however many
// small ones the page had in the hour.
func TestATotalOutageOpensOnABusyBetterStackPage(t *testing.T) {
	body := func(state, parts string, at time.Time, small int, total bool) []byte {
		list := []string{
			`{"id":"p1","type":"status_page_resource","attributes":{"public_name":"API","status":"` + parts + `"}}`,
			`{"id":"p2","type":"status_page_resource","attributes":{"public_name":"Console","status":"` + parts + `"}}`,
		}

		for i := range small {
			list = append(list, fmt.Sprintf(`{"id":"s%d","type":"status_report","attributes":{"title":"Slow job %d","starts_at":%q,"aggregate_state":"degraded"}}`, i, i, at.Format(time.RFC3339)))
		}

		if total {
			list = append(list, fmt.Sprintf(`{"id":"big","type":"status_report","attributes":{"title":"Everything is down","starts_at":%q,"aggregate_state":"downtime"},"relationships":{"status_updates":{"data":[{"id":"u"}]}}}`, at.Format(time.RFC3339)),
				fmt.Sprintf(`{"id":"u","type":"status_update","attributes":{"message":"Down.","published_at":%q,"affected_resources":[{"status_page_resource_id":"p1","status":"downtime"},{"status_page_resource_id":"p2","status":"downtime"}]}}`, at.Format(time.RFC3339)))
		}

		return []byte(`{"data":{"id":"1","type":"status_page","attributes":{"aggregate_state":"` + state + `"}},"included":[` + strings.Join(list, ",") + `]}`)
	}

	for _, kept := range []int{0, 15, 19, 40} { // of the small ones, still listed
		b, err := (&config.Loader{Embedded: fstest.MapFS{
			"configs/cost.yaml": {Data: []byte("cost: { profile: lean, daily_budget_usd: 1 }\nprofiles: { lean: { liveness: 1m, inference: 1m, flagship: 3m, drift: daily, official: 1m, http: 1m } }\nadaptive: { enabled: false }\nprices: { default: { in: 1, out: 4 } }\n")},
			"catalog/c.yaml":    {Data: []byte("- { slug: hub, name: Hub, category: inference, official: { format: betterstack, url: \"https://status.hub.test/index.json\", page: \"https://status.hub.test\" } }\n")},
		}, Kinds: map[string]bool{"official": true}}).Load()
		if err != nil {
			t.Fatal(err)
		}

		now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
		eng := engine.New(engine.Options{Config: config.Static(b)})
		m := b.Catalog.Service("hub").Monitors[0]
		at := now

		run := func(page []byte, minutes int) *engine.Snapshot {
			var s *engine.Snapshot

			for range minutes {
				st, err := parse("betterstack", page, "", now)
				if err != nil {
					t.Fatal(err)
				}

				eng.Ingest(probe.Result{MonitorID: m.ID, At: now, Class: probe.OK, Official: &st})
				eng.Step(now)
				s = eng.Build(now)
				now = now.Add(time.Minute)
			}

			return s
		}

		run(body("operational", "operational", at, 0, false), 2)
		run(body("degraded", "degraded", at, 40, false), 10)

		s := run(body("downtime", "downtime", now, kept, true), 2)

		v := s.Service("hub")
		if v.Open == nil || v.Open.Detail.VendorID != "big" || v.Open.Current != status.Major || v.Open.Detail.Untold {
			t.Errorf("%d small ones listed: shown %+v", kept, v.Open)
		}
	}
}
