package web

import (
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/engine"
)

// The month in progress has its page for every service with a source of
// ours, from its first day of data: the same figures as the report, listed
// first on the provider's page as "October so far".
func TestTheCurrentMonthHasAPageForEveryMeasuredService(t *testing.T) {
	w, now := seoSite(t)
	s := w.Engine.Snapshot().Public()
	month := now.Format("2006-01")

	rep := w.Reports.Get(s, month, now)
	if rep == nil || rep.Complete {
		t.Fatalf("the fixture's %s report is %+v", month, rep)
	}

	listed := map[string]bool{}
	for _, p := range w.SitemapPaths(s) {
		listed[p] = true
	}

	measured := 0

	for _, row := range rep.Rows {
		path := "/uptime/" + row.Slug + "/" + month
		if row.Days < 1 {
			if listed[path] {
				t.Errorf("the sitemap lists %s, a service with no data of ours this month", path)
			}

			continue
		}

		measured++

		body := page(t, w, path)
		text := squeeze(untied(body))

		if !strings.Contains(text, "October 2026 so far") || !strings.Contains(text, "This month is still in progress.") {
			t.Errorf("%s does not say the month is in progress: %.200s", path, text)
		}

		if !listed[path] {
			t.Errorf("the sitemap does not list %s", path)
		}

		// The figure is the report's.
		if row.HasUptime() && !strings.Contains(text, engine.Pct(row.Uptime)) {
			t.Errorf("%s does not show the report's %s", path, engine.Pct(row.Uptime))
		}
	}

	if measured < 5 {
		t.Fatalf("%d services with data of ours this month: the test proves nothing", measured)
	}

	// The provider's page lists the month first, as "October so far".
	body := page(t, w, "/status/openai")
	chips := regexp.MustCompile(`<a href="(/uptime/openai/[0-9-]+)" class="chip">([^<]+)</a>`).FindAllStringSubmatch(body, -1)

	if len(chips) < 3 || chips[0][1] != "/uptime/openai/2026-10" || chips[0][2] != "October so far" || chips[1][2] != "September 2026" {
		t.Errorf("the months on /status/openai are %v, want October so far first", chips)
	}

	// Its monthly figure is linked from the report as the other months are.
	if !hrefs(page(t, w, "/reports/"+month))["/uptime/openai/"+month] {
		t.Errorf("the %s report does not link to OpenAI's month", month)
	}
}

// A service whose figures are only checks that its API server answers has
// its month in progress too, and it is not called uptime (I17).
func TestTheCurrentMonthOfEndpointChecksIsNotUptime(t *testing.T) {
	w, _ := keyedSite(t, 0, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-test"}, 12)

	up := squeeze(untied(page(t, w, "/uptime/anthropic/2026-10")))
	mustHave(t, "/uptime/anthropic/2026-10", up, "Anthropic API endpoint checks, October 2026 so far", "API endpoint answered · October 2026 so far", reachNote)
	mustLack(t, "/uptime/anthropic/2026-10", up, "Uptime ·", "uptime,", "Monthly uptime report")

	status := squeeze(untied(page(t, w, "/status/anthropic")))
	mustHave(t, "/status/anthropic", status, "API endpoint answered by month October so far")
	mustLack(t, "/status/anthropic", status, "Uptime by month")
}
