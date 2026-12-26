package web

import (
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
)

// tag is the opening tag of the element with that id.
func tag(t *testing.T, body, id string) string {
	t.Helper()

	m := regexp.MustCompile(`<[a-z0-9]+ id="` + id + `"[^>]*>`).FindString(body)
	if m == "" {
		t.Fatalf("no element with id=%q", id)
	}

	return m
}

func attr(tag, name string) string {
	m := regexp.MustCompile(` ` + name + `="([^"]*)"`).FindStringSubmatch(tag)
	if m == nil {
		return ""
	}

	return html.UnescapeString(m[1])
}

// group is the tabs of one segmented control, as their opening <a> tags.
func group(body, label string) []string {
	_, rest, ok := strings.Cut(body, `aria-label="`+label+`"`)
	if !ok {
		return nil
	}

	rest, _, _ = strings.Cut(rest, "</div>")

	return regexp.MustCompile(`<a [^>]*>`).FindAllString(rest, -1)
}

func current(tabs []string) string {
	for _, a := range tabs {
		if strings.Contains(a, `aria-current="true"`) {
			return attr(a, "hx-get")
		}
	}

	return ""
}

// A tab chosen inside the region that refreshes itself has to survive the
// refresh: the region refetches the URL of the chosen tab, and choosing a tab
// replaces the region, so the URL it refetches is never an older choice.
func TestTheLiveRegionRefetchesTheChosenTab(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	t.Run("ranking, gateway", func(t *testing.T) {
		plain := do(t, w.fastest, in{}).body

		if got := attr(tag(t, plain, "live"), "hx-get"); got != "/fastest-llm-api" {
			t.Fatalf("with nothing chosen the region refetches %q, want /fastest-llm-api", got)
		}

		tabs := group(plain, "Gateway")
		if len(tabs) < 2 {
			t.Fatalf("the fixture has %d gateway tabs, want two or more", len(tabs))
		}

		pick := attr(tabs[len(tabs)-1], "hx-get")
		if pick == current(tabs) || !strings.HasPrefix(pick, "/fastest-llm-api?via=") {
			t.Fatalf("the last gateway tab is %q, the current one %q", pick, current(tabs))
		}

		chosen := do(t, w.fastest, in{query: map[string]string{"via": strings.TrimPrefix(pick, "/fastest-llm-api?via=")}}).body

		if got := current(group(chosen, "Gateway")); got != pick {
			t.Fatalf("asked for %s, the current tab is %q", pick, got)
		}

		if got := attr(tag(t, chosen, "live"), "hx-get"); got != pick {
			t.Errorf("with %s chosen the region refetches %q", pick, got)
		}

		// The tabs sit inside the region; a click must bring a region that
		// refetches the new choice.
		for _, a := range tabs {
			if attr(a, "hx-target") != "#live" || attr(a, "hx-select") != "#live" {
				t.Errorf("a gateway tab swaps %q, want the whole live region: %s", attr(a, "hx-target"), a)
			}
		}
	})

	// The range tabs of a status page and a model page are outside the
	// region that refreshes: they swap the chart only and a refresh leaves it
	// alone, so the region refetches the page without the range.
	t.Run("status and model, range", func(t *testing.T) {
		v := w.Engine.Snapshot().Public().Service("openai")
		line := []engine.Pt{{P95: 1}, {P95: 2}}

		// Two ranges with a chart, so the page offers tabs.
		v.Series[engine.Range7d] = line
		v.Models[0].Series[engine.Range7d] = line

		for base, h := range map[string]func() out{
			"/status/openai": func() out {
				return do(t, w.status, in{path: map[string]string{"slug": "openai"}, query: map[string]string{"range": "7d"}})
			},
			"/status/openai/" + v.Models[0].Slug: func() out {
				return do(t, w.model, in{path: map[string]string{"slug": "openai", "model": v.Models[0].Slug}, query: map[string]string{"range": "7d"}})
			},
		} {
			body := h().body
			tabs := group(body, "Range")

			if got := current(tabs); got != base+"?range=7d" {
				t.Fatalf("%s: asked for 7 days, the current tab is %q of %d", base, got, len(tabs))
			}

			region := section(body, `id="live"`)
			if region == "" || !strings.Contains(body, `id="ttft"`) {
				t.Fatalf("%s: no live region, or no chart", base)
			}

			if strings.Contains(region, `id="ttft"`) || strings.Contains(region, `aria-label="Range"`) {
				t.Errorf("%s: the range tabs are inside the live region; it must then refetch the chosen range", base)
			}

			if got := attr(tag(t, body, "live"), "hx-get"); got != base {
				t.Errorf("%s: the region refetches %q", base, got)
			}

			for _, a := range tabs {
				if attr(a, "hx-target") != "#ttft" {
					t.Errorf("%s: a range tab swaps %q, want the chart", base, attr(a, "hx-target"))
				}
			}
		}
	})

	t.Run("fastest, region", func(t *testing.T) {
		region := secondRegion(t, w)
		body := do(t, w.fastest, in{query: map[string]string{"region": region}}).body

		if got := current(group(body, "Region")); got != "/fastest-llm-api?region="+region {
			t.Fatalf("asked for %s, the current tab is %q", region, got)
		}

		if got := attr(tag(t, body, "live"), "hx-get"); got != "/fastest-llm-api?region="+region {
			t.Errorf("with %s chosen the region refetches %q", region, got)
		}

		if got := attr(tag(t, do(t, w.fastest, in{}).body, "live"), "hx-get"); got != "/fastest-llm-api" {
			t.Errorf("with nothing chosen the region refetches %q", got)
		}
	})
}

// secondRegion gives the fixture, which probes from one region, a second one
// with the same ranking, so that the pages have a region to choose.
func secondRegion(t *testing.T, w *Web) string {
	t.Helper()

	s := w.Engine.Snapshot().Public()
	if len(s.Regions) == 0 || len(s.Fastest[s.Regions[0]]) == 0 {
		t.Fatal("the fixture has no speed ranking")
	}

	s.Regions = append(s.Regions[:len(s.Regions):len(s.Regions)], "fra")
	s.Fastest["fra"] = s.Fastest[s.Regions[0]]

	return "fra"
}

func TestChosen(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		tabs []Tab
		want string
	}{
		{"the first tab is what the bare URL shows", []Tab{{URL: "/x?range=24h", On: true}, {URL: "/x?range=7d"}}, "/x"},
		{"another tab", []Tab{{URL: "/x?range=24h"}, {URL: "/x?range=7d", On: true}}, "/x?range=7d"},
		{"no tabs", nil, "/x"},
	} {
		if got := chosen(tc.tabs, "/x"); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The two controls of the ranking each keep the other's choice: a region
// tab does not drop the gateway from the URL, nor a gateway tab the region.
func TestRankingTabsCarryEachOthersChoice(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	region := secondRegion(t, w)

	tabs := group(do(t, w.fastest, in{}).body, "Gateway")
	if len(tabs) < 2 {
		t.Fatalf("the fixture has %d gateway tabs", len(tabs))
	}

	via := strings.TrimPrefix(attr(tabs[len(tabs)-1], "hx-get"), "/fastest-llm-api?via=")
	body := do(t, w.fastest, in{query: map[string]string{"via": via, "region": region}}).body

	for _, a := range group(body, "Gateway") {
		if !strings.HasSuffix(attr(a, "hx-get"), "&region="+region) {
			t.Errorf("a gateway tab loses the region: %s", a)
		}
	}

	regions := group(body, "Region")
	if len(regions) == 0 {
		t.Fatal("the fixture has no region tabs")
	}

	for _, a := range regions {
		if !strings.HasPrefix(attr(a, "hx-get"), "/fastest-llm-api?via="+via+"&region=") {
			t.Errorf("a region tab loses the gateway: %s", a)
		}
	}

	if got := attr(tag(t, body, "live"), "hx-get"); got != "/fastest-llm-api?via="+via+"&region="+region {
		t.Errorf("the live region holds both choices; it refetches %q", got)
	}
}

// The heading that names the category is part of the directory, beside the
// menu that picks it.
func TestTheDirectoryHeadingIsInsideTheSwappedRegion(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	paths := []map[string]string{nil}
	for _, c := range catalog.Categories {
		paths = append(paths, map[string]string{"category": string(c)})
	}

	seen := map[string]bool{}

	for _, p := range paths {
		body := do(t, w.tools, in{path: p}).body

		_, region, ok := strings.Cut(body, `<div id="directory"`)
		if !ok {
			t.Fatalf("%v: no #directory", p)
		}

		region, _, _ = strings.Cut(region, `id="suggest"`)

		m := regexp.MustCompile(`(?s)<h1[^>]*>(.*?)</h1>`).FindStringSubmatch(region)
		if m == nil {
			t.Errorf("%v: the <h1> is outside #directory, away from the menu it answers", p)

			continue
		}

		if strings.Count(body, "<h1") != 1 {
			t.Errorf("%v: %d headings", p, strings.Count(body, "<h1"))
		}

		want := "Every Super Intelligence service we track, on one live board"
		if p != nil {
			want = catalog.Category(p["category"]).Plural() + ": live status"
		}

		if got := untied(html.UnescapeString(m[1])); got != want {
			t.Errorf("%v: the heading in #directory is %q, want %q", p, got, want)
		}

		seen[m[1]] = true
	}

	if len(seen) != len(paths) {
		t.Errorf("%d headings for %d directory pages", len(seen), len(paths))
	}
}

// A path no route matches gets the site's own 404 page; under /api it stays
// the JSON an API client expects.
func TestAPathThatIsNotARoute(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, p := range []string{"no-such-page", "app/no-such-page", "status", "apiary"} {
		got := do(t, w.notFound, in{path: map[string]string{"path": p}})
		if got.code != 404 || !strings.Contains(got.body, "That page isn’t here") || !strings.Contains(got.body, "<!DOCTYPE html>") {
			t.Errorf("/%s: %d %.80s", p, got.code, got.body)
		}

		if got.ex.ResponseHeader("Cache-Control") != "no-store" {
			t.Errorf("/%s: the 404 page may be cached: %q", p, got.ex.ResponseHeader("Cache-Control"))
		}
	}

	for _, p := range []string{"api", "api/v1/nope", "api/v2/status"} {
		got := do(t, w.notFound, in{path: map[string]string{"path": p}})
		if got.code != 404 || strings.Contains(got.body, "<") {
			t.Errorf("/%s: %d %.80s, want a 404 without a page", p, got.code, got.body)
		}
	}
}

// The catch-all is registered before GoFr's own routes, so it must leave
// alone what GoFr answers itself.
func TestTheCatchAllLeavesGoFrsOwnPaths(t *testing.T) {
	t.Parallel()

	re := regexp.MustCompile(`^/(?:` + unrouted + `)$`)

	for path, want := range map[string]bool{
		"/no-such-page": true, "/app/no-such-page": true, "/status": true, "/f": true, "/favicon": true,
		"/favicon.icon": true, "/favicon.ic": true, "/favicon.ico/x": true, "/favicon.png": true, "/faq": true,
		"/api/v1/nope": true, "/a/.well-known/health": true,
		"/favicon.ico": false, "/.well-known/health": false, "/.well-known/alive": false,
		"/.well-known/swagger": false, "/.env": false, "/": false,
	} {
		if got := re.MatchString(path); got != want {
			t.Errorf("%s: caught %v, want %v", path, got, want)
		}
	}

	if regexp.MustCompile(unrouted).NumSubexp() != 0 {
		t.Error("the pattern has a capture group; the router accepts none inside a path parameter")
	}
}
