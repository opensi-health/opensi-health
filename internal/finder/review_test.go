package finder

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

const blogDoc = `<?xml version="1.0"?><rss version="2.0"><channel><title>%s</title><item><title>%s</title><description>%s</description><pubDate>%s</pubDate><link>https://acme.ai/blog/1</link></item></channel></rss>`

func TestTheCompanysOwnSiteIsNotItsStatusPage(t *testing.T) {
	blog := fmt.Sprintf(blogDoc, "Acme AI Blog", "A new model", "We are glad to announce it.", day(-2))

	for name, w := range map[string]web{
		"moved to www":  {"acme.ai/": fmt.Sprintf(aiHome, "Acme", ""), "status.acme.ai/": "->https://www.acme.ai/", "www.acme.ai/": "x", "www.acme.ai/rss": blog},
		"home is on it": {"acme.ai/": "->https://app.acme.ai/", "app.acme.ai/": fmt.Sprintf(aiHome, "Acme", ""), "status.acme.ai/": "->https://app.acme.ai/", "app.acme.ai/rss": blog},
		"home is shut":  {"status.acme.ai/": "->https://acme.ai/", "acme.ai/rss": blog},
	} {
		if r := look(w, acme()); r.Missing == "" || r.URL != "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestAFeedHasToReadLikeAStatusFeed(t *testing.T) {
	for _, c := range []struct {
		title, entry, text string
		ok                 bool
	}{
		{"Acme AI Blog", "A new model", "We are glad to announce it.", false},
		{"Acme AI Changelog", "Statuses in the API", "Incidentally, faster.", false},
		{"Acme AI Status", "A new model", "", true},
		{"Acme AI Uptime", "A new model", "", true},
		{"Acme AI", "API errors", "&lt;strong&gt;Resolved&lt;/strong&gt; - All is well.", true},
		{"Acme AI", "API errors", "&lt;b&gt;Status: Monitoring&lt;/b&gt;", true},
		{"Acme AI", "API errors", "Investigating - We are looking.", true},
		{"Acme AI Version History", "1.2", "Bugs resolved.", false},
		{"Acme AI Blog", "Monitoring agents", "We identified three habits, and completed a study.", false},
	} {
		// Served by a wildcard: the address stays the status one.
		r := look(web{"acme.ai/": fmt.Sprintf(aiHome, "Acme", ""), "status.acme.ai/": "x",
			"status.acme.ai/rss": fmt.Sprintf(blogDoc, c.title, c.entry, c.text, day(-2))}, acme())

		if r.OK() != c.ok || (!c.ok && !strings.Contains(r.Review, "like a status feed")) {
			t.Errorf("%q, %q: %+v", c.title, c.entry, r)
		}
	}
}

func TestAMarkedCompanysPageIsReadAsAWhole(t *testing.T) {
	n := Name{Name: "Acme AI", Domain: "acme.ai", Category: catalog.CatInference, Test: "A", Whole: true}
	site := func(path, doc string) web {
		return web{"acme.ai/": "x", "status.acme.ai/": "x", "status.acme.ai" + path: doc}
	}

	for path, doc := range map[string]string{
		"/api/v2/summary.json": fmt.Sprintf(statuspageDoc, "Acme", "acme.ai", "none"),
		"/history.rss":         fmt.Sprintf(feedDoc, "Acme", day(-2)),
	} {
		r := look(site(path, doc), n)

		c, err := catalog.Parse(map[string][]byte{"x": []byte(YAML(r))}, map[string]bool{"official": true})
		if !r.OK() || err != nil || !c.Service("acme-ai").Official.Whole {
			t.Errorf("%s: not written as a whole platform: %+v %v\n%s", path, r, err, YAML(r))
		}
	}

	if r := look(site("/summary.json", fmt.Sprintf(instatusDoc, "Acme", "acme.ai")), n); !strings.Contains(r.Review, "one region") {
		t.Errorf("a platform's page that cannot be marked whole: %+v", r)
	}
}

func TestOldLooksDoNotCount(t *testing.T) {
	good := Result{Slug: "acme", URL: "https://status.acme.ai/x", State: probe.OfficialOperational}

	for days, want := range map[int]bool{7: true, 21: true, 22: false} {
		st, _ := ParseState(nil)
		st.Note(good, now)
		st.Note(good, now.Add(time.Duration(days)*24*time.Hour))

		if ok, why, _ := st.Ready("acme"); ok != want {
			t.Errorf("%d days apart: ready %v (%s)", days, ok, why)
		}
	}
}

func TestLooksAtCompaniesNoLongerLookedUpAreForgotten(t *testing.T) {
	c, err := catalog.Parse(map[string][]byte{"c.yaml": []byte(`- {slug: added, name: Added, category: app, official: {format: rss, url: "https://status.added.ai/history.rss"}}`)}, map[string]bool{"official": true})
	if err != nil {
		t.Fatal(err)
	}

	st, _ := ParseState(nil)
	for _, slug := range []string{"added", "dropped", "kept"} {
		st.Note(Result{Slug: slug}, now)
	}

	Sort(c, st, []Result{{Slug: "kept", Missing: "none"}, {}}, now)

	if len(st.Found) != 1 || len(st.Found["kept"]) != 2 {
		t.Errorf("kept: %+v", st.Found)
	}
}

func TestRobotsWithAMarkOrBareReturns(t *testing.T) {
	for name, r := range map[string]string{
		"a byte-order mark": "\ufeffUser-agent: *\nDisallow: /api/\n",
		"CR only":           "User-agent: *\rDisallow: /api/\r",
		"both, with CRLF":   "\ufeffUser-agent: *\r\nDisallow: /api/\r\n",
	} {
		if RobotsAllow(r, "/api/v2/summary.json") || !RobotsAllow(r, "/history.rss") {
			t.Errorf("%s: read wrongly", name)
		}
	}
}

func TestTheReportAsksForAComparisonBeforeMerging(t *testing.T) {
	rep := &Report{At: now, Ready: []Result{{Slug: "acme"}}}
	if s := rep.Summary(); !strings.Contains(s, "compares each service's reading with its public status page") {
		t.Errorf("%s", s)
	}
}
