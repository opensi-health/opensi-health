package web

import (
	"slices"
	"strings"
	"testing"
)

// The page that says how companies count uptime is one page, offered to a
// search engine, dated, and reached from the two pages that show figures.
func TestThePageOnHowUptimeIsCounted(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	path := "/" + uptimeCounted
	body := fetch(t, w, path).body

	mustHave(t, path, visible(body), "How uptime is counted", "as read on 25 December 2026", "errors on the caller’s side, including 429")
	mustLack(t, path, body, "noindex")

	if !slices.Contains(w.SitemapPaths(w.Engine.Snapshot().Public()), path) {
		t.Errorf("the sitemap does not list %s", path)
	}

	if !strings.Contains(fetch(t, w, "/methodology").body, `href="`+path+`"`) {
		t.Errorf("/methodology does not lead to %s", path)
	}

	report := page(t, decemberSite(t, december(t, newYear)), "/reports/2026-12")
	if !strings.Contains(section(report, `id="about-data"`), `href="`+path+`"`) {
		t.Errorf("the monthly report does not lead to %s", path)
	}
}
