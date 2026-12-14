package web

import (
	"regexp"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// updated is the last thing that happened to an incident, as the test
// reads it: its start, its end, or its newest timeline line.
func updated(inc *incident.Incident) time.Time {
	at := inc.StartedAt
	if inc.ResolvedAt.After(at) {
		at = inc.ResolvedAt
	}

	for _, e := range inc.Detail.Timeline {
		if e.At.After(at) {
			at = e.At
		}
	}

	return at
}

// sitemapDates reads every <url> of the sitemap: its path and its lastmod.
func sitemapDates(t *testing.T, w *Web) (paths []string, mods map[string]string) {
	t.Helper()

	xml := do(t, w.sitemap, in{}).body
	if n, m := strings.Count(xml, "<url>"), strings.Count(xml, "<lastmod>"); n == 0 || n != m {
		t.Fatalf("the sitemap has %d <url> and %d <lastmod>", n, m)
	}

	mods = map[string]string{}

	for _, m := range regexp.MustCompile(`<url><loc>([^<]+)</loc><lastmod>([^<]+)</lastmod>`).FindAllStringSubmatch(xml, -1) {
		path := strings.TrimPrefix(m[1], w.BaseURL)
		paths = append(paths, path)
		mods[path] = m[2]
	}

	return paths, mods
}

// I38: every page in the sitemap carries a date, and each date is the last
// time something of the page's own changed, or the time the code was made.
func TestI38EveryPageInTheSitemapIsDatedByWhatChangedIt(t *testing.T) {
	w, now := seoSite(t)
	s := w.Engine.Snapshot().Public()
	paths, mods := sitemapDates(t, w)
	built := builtAt().UTC().Format(time.RFC3339)
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }

	if len(paths) != len(w.SitemapPaths(s)) {
		t.Fatalf("%d dated <url>, %d paths", len(paths), len(w.SitemapPaths(s)))
	}

	for path, mod := range mods {
		if at, err := time.Parse(time.RFC3339, mod); err != nil || !strings.HasSuffix(mod, "Z") || at.After(now) && mod != built {
			t.Errorf("%s: lastmod %q is not an RFC 3339 time in UTC that has passed", path, mod)
		}
	}

	// A service's pages: its newest incident update, else the build time.
	newestOf := map[uint32]time.Time{}
	var newest time.Time

	for _, inc := range append(append([]*incident.Incident{}, s.Incidents...), s.Others...) {
		if u := updated(inc); u.After(newestOf[inc.ServiceID]) {
			newestOf[inc.ServiceID] = u
		}

		if u := updated(inc); u.After(newest) {
			newest = u
		}
	}

	serviceMod := func(v *engine.Service) string {
		if at, ok := newestOf[v.Def.ID]; ok {
			return stamp(at)
		}

		return built
	}

	withIncidents, without := 0, 0

	for _, v := range s.Services {
		path := "/status/" + v.Def.Slug

		mod, listed := mods[path]
		if !listed {
			continue
		}

		if _, ok := newestOf[v.Def.ID]; ok {
			withIncidents++
		} else {
			without++
		}

		want := serviceMod(v)
		if mod != want {
			t.Errorf("%s: lastmod %q, want %q", path, mod, want)
		}

		for _, p := range []string{"/is-" + v.Def.Slug + "-down"} {
			if mods[p] != want {
				t.Errorf("%s: lastmod %q, want %q", p, mods[p], want)
			}
		}

		for _, n := range v.Def.Also {
			if p := "/is-" + n.Slug + "-down"; mods[p] != want {
				t.Errorf("%s: lastmod %q, want %q", p, mods[p], want)
			}
		}

		for _, m := range v.Models {
			if p := path + "/" + m.Slug; mods[p] != "" && mods[p] != want {
				t.Errorf("%s: lastmod %q, want %q", p, mods[p], want)
			}
		}
	}

	if withIncidents == 0 || without == 0 {
		t.Fatalf("%d services with incidents and %d without: the test proves nothing", withIncidents, without)
	}

	// The lists: the newest incident update anywhere.
	for _, p := range []string{"/", "/tools", "/tools/llm-api", "/incidents"} {
		if mods[p] != stamp(newest) {
			t.Errorf("%s: lastmod %q, want the newest incident update %q", p, mods[p], stamp(newest))
		}
	}

	// An incident: its own last update.
	for _, inc := range s.Incidents {
		if p := incidentPath(inc); mods[p] != stamp(updated(inc)) {
			t.Errorf("%s: lastmod %q, want %q", p, mods[p], stamp(updated(inc)))
		}
	}

	// A month: when its report was made.
	for _, m := range []string{"2026-09", "2026-10"} {
		gen := stamp(w.Reports.Get(s, m, now).Generated)
		if mods["/reports/"+m] != gen || mods["/uptime/openai/"+m] != gen {
			t.Errorf("%s: lastmod %q and %q, want the report's %q", m, mods["/reports/"+m], mods["/uptime/openai/"+m], gen)
		}
	}

	// Everything else: when the code was made.
	for _, p := range []string{"/about", "/methodology", "/pricing", "/privacy", "/terms", "/contribute", "/docs/api", "/outages/openai", "/latency/openai"} {
		if mods[p] != built {
			t.Errorf("%s: lastmod %q, want the build time %q", p, mods[p], built)
		}
	}
}

// An incident that is still open is dated by its newest timeline line.
func TestI38AnOpenIncidentIsDatedByItsNewestLine(t *testing.T) {
	w, _ := siteFrom(t, fixture{episode: 20 * time.Minute})
	s := w.Engine.Snapshot().Public()
	_, mods := sitemapDates(t, w)

	open := 0

	for _, inc := range s.Incidents {
		if !inc.Open() {
			continue
		}

		open++

		want := inc.StartedAt
		for _, e := range inc.Detail.Timeline {
			if e.At.After(want) {
				want = e.At
			}
		}

		if p := incidentPath(inc); mods[p] != want.UTC().Format(time.RFC3339) {
			t.Errorf("%s: lastmod %q, want %q", p, mods[p], want.UTC().Format(time.RFC3339))
		}
	}

	if open == 0 {
		t.Fatal("the fixture has no open incident: the test proves nothing")
	}
}

// The build time is the commit time the toolchain stamps, else the time the
// process started.
func TestI38TheBuildTimeIsTheCommitTimeOrTheStart(t *testing.T) {
	start := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	stamped := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "1c60f7a"}, {Key: "vcs.time", Value: "2026-12-12T18:30:05Z"}}}

	if got := buildTime(stamped, true, start); !got.Equal(time.Date(2026, 12, 12, 18, 30, 5, 0, time.UTC)) {
		t.Errorf("with vcs.time: %v", got)
	}

	for _, info := range []*debug.BuildInfo{{}, {Settings: []debug.BuildSetting{{Key: "vcs.time", Value: "yesterday"}}}} {
		if got := buildTime(info, true, start); !got.Equal(start) {
			t.Errorf("without a usable vcs.time (%v): %v, want the start", info.Settings, got)
		}
	}

	if got := buildTime(nil, false, start); !got.Equal(start) {
		t.Errorf("without build info: %v, want the start", got)
	}
}
