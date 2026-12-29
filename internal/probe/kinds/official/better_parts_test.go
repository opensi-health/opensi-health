package official

import (
	"slices"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// A Better Stack report names the parts it touches in its updates, and its title
// can speak of another one. The incident names those that are left with a
// problem, by the names the page shows.
func TestABetterStackReportNamesItsParts(t *testing.T) {
	now := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)

	page := func(updates, ids string) []byte {
		return []byte(`{"data":{"id":"1","type":"status_page","attributes":{"aggregate_state":"downtime"}},"included":[
{"id":"1","type":"status_page_resource","attributes":{"public_name":"API","status":"downtime"}},
{"id":"2","type":"status_page_resource","attributes":{"public_name":"Dream Machine","status":"operational"}},
{"id":"3","type":"status_page_resource","attributes":{"public_name":"Luma  Agents","status":"degraded"}},
{"id":"r","type":"status_report","attributes":{"title":"Luma Agents are undergoing maintenance","starts_at":"2026-12-29T05:00:00Z","aggregate_state":"downtime"},
 "relationships":{"status_updates":{"data":[` + ids + `]}}},` + updates + `]}`)
	}

	first := `{"id":"u1","type":"status_update","attributes":{"message":"Down.","published_at":"2026-12-29T05:00:00Z","affected_resources":[
{"status_page_resource_id":"1","status":"downtime"},{"status_page_resource_id":3,"status":"degraded"},{"status_page_resource_id":"gone","status":"downtime"}]}}`
	second := `{"id":"u2","type":"status_update","attributes":{"message":"Agents are back.","published_at":"2026-12-29T06:00:00Z","affected_resources":[{"status_page_resource_id":"3","status":"resolved"}]}}`

	for _, c := range []struct {
		name, updates, ids string
		want               []string
	}{
		{"both have a problem", first, `{"id":"u1"}`, []string{"API", "Luma Agents"}},
		{"one is over", second + "," + first, `{"id":"u2"},{"id":"u1"}`, []string{"API"}},
	} {
		st, err := parseBetterStack(page(c.updates, c.ids), now)
		if err != nil {
			t.Fatal(err)
		}

		list := probe.UnpackNotices(st.Notices)
		if len(list) != 1 || !slices.Equal(list[0].Parts, c.want) {
			t.Errorf("%s: %+v, want one notice of %q", c.name, list, c.want)
		}
	}
}
