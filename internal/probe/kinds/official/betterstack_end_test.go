package official

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// The published times and marks are those of four reports of Vapi's page; the
// texts are made up. An update after the one that closed it is no later end,
// and the order the feed gives them in does not matter.
func TestABetterStackReportEndsWithTheUpdateThatResolvedIt(t *testing.T) {
	type u struct{ at, st string }
	for _, c := range []struct {
		id, start string
		ups       []u
		end       string
	}{
		{"1083466", "2026-10-06T20:30:00Z", []u{{"2026-10-07T00:09:00Z", "resolved"}, {"2026-10-06T21:29:00Z", "resolved"}, {"2026-10-06T21:04:00Z", "degraded"}, {"2026-10-06T20:35:00Z", "downtime"}}, "2026-10-06T21:29:00Z"},
		{"1085254", "2026-10-08T19:00:00Z", []u{{"2026-10-09T14:47:07.926Z", "resolved"}, {"2026-10-08T20:08:00Z", "degraded"}, {"2026-10-08T19:05:00Z", "degraded"}}, "2026-10-09T14:47:07.926Z"},
		{"1088347", "2026-10-12T16:00:00Z", []u{{"2026-10-12T18:03:26.214Z", "resolved"}, {"2026-10-12T16:05:00Z", "downtime"}}, "2026-10-12T18:03:26.214Z"},
		{"1092161", "2026-10-16T14:00:00Z", []u{{"2026-10-16T15:01:33.201Z", "resolved"}, {"2026-10-16T14:05:00Z", "degraded"}}, "2026-10-16T15:01:33.201Z"},
	} {
		for perm := 0; perm < 2; perm++ {
			var ids, inc []string
			for i, x := range c.ups {
				if perm == 1 {
					x = c.ups[len(c.ups)-1-i]
				}
				ids = append(ids, fmt.Sprintf(`{"id":"%s%d","type":"status_update"}`, c.id, i))
				inc = append(inc, fmt.Sprintf(`{"id":"%s%d","type":"status_update","attributes":{"message":"m","published_at":"%s","affected_resources":[{"status_page_resource_id":"77","status":"%s"}]}}`, c.id, i, x.at, x.st))
			}
			body := `{"data":{"id":"1","type":"status_page","attributes":{"aggregate_state":"operational"}},"included":[{"id":"77","type":"status_page_resource","attributes":{"status":"operational"}},{"id":"` + c.id + `","type":"status_report","attributes":{"title":"T","starts_at":"` + c.start + `","ends_at":null,"aggregate_state":"resolved"},"relationships":{"status_updates":{"data":[` + strings.Join(ids, ",") + `]}}},` + strings.Join(inc, ",") + `]}`
			end, _ := time.Parse(time.RFC3339, c.end)
			st, err := parse("betterstack", []byte(body), "", end.Add(5*time.Hour))
			l := probe.UnpackEnded(st.Ended)
			if err != nil || len(l) != 1 || !l[0].End.Equal(end) || len(l[0].Earlier) != 0 {
				t.Errorf("%s perm %d: %v %+v", c.id, perm, err, l)
			}
		}
	}
}
