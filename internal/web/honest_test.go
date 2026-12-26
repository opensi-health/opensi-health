package web

import (
	"strings"
	"testing"
)

// I17: a figure that comes only from checks that a provider's API server
// answers is never called uptime, and never makes the provider "measured by
// us". The instance here is the live one as it runs today: keys for
// Anthropic and OpenRouter, a budget that holds no model call, and twelve
// days before today in which every reachability check was answered. One helper,
// measuredByUs, decides the M tag and every "Measured by us" on every page.
func TestI17AReachabilityCheckIsNeverUptimeOrMeasuredByUs(t *testing.T) {
	t.Parallel()

	w, _ := keyedSite(t, 0, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-test", "OPENROUTER_API_KEY": deadKeySecret}, 12)
	s := w.Engine.Snapshot().Public()

	for _, slug := range []string{"anthropic", "openrouter"} {
		v := s.Service(slug)
		if v == nil || !v.HasUptime || !v.Has90d {
			t.Fatalf("%s has no figure of its reachability checks: the test proves nothing", slug)
		}

		if measuredByUs(v) || !reachOnly(v) {
			t.Errorf("%s: measuredByUs %v, reachOnly %v; want false and true: no model was called", slug, measuredByUs(v), reachOnly(v))
		}

		for _, path := range []string{"/status/" + slug, "/is-" + slug + "-down"} {
			body := page(t, w, path)
			text := squeeze(untied(body))

			mustLack(t, path, text, "Uptime ·", "Uptime by month", "Measured by us", "Errors · 24 hours", "measured independently", "real calls")

			if path == "/status/"+slug {
				mustHave(t, path, text, "API endpoint answered: 100.00% of checks (13 days)", reachNote, "API endpoint check")

				if strings.Contains(body, `aria-label="Key numbers"`) {
					t.Errorf("%s makes its reachability figure a headline number", path)
				}
			}
		}
	}

	// The directory: no M tag, and no legend for one.
	tools := page(t, w, "/tools")
	mustLack(t, "/tools", tools, "Measured by us")

	for _, slug := range []string{"anthropic", "openrouter"} {
		if _, inner, ok := tileWith(section(tools, `id="live"`), slug); !ok || strings.Contains(inner, `data-tip="Measured by us"`) {
			t.Errorf("/tools: the tile of %s carries the M tag (or is missing): %v", slug, ok)
		}
	}

	// The home page has no "Measured by us right now" of these.
	mustLack(t, "/", page(t, w, "/"), "Measured by us right now", "Measured directly")

	// The report has no uptime figure and no M tag for them, and counts
	// none as measured by us.
	rep := page(t, w, "/reports/2026-10")
	mustLack(t, "/reports/2026-10", squeeze(rep), "measured by us ·")

	for _, row := range w.Reports.Get(s, "2026-10", w.Now()).Rows {
		if (row.Slug == "anthropic" || row.Slug == "openrouter") && (row.HasUptime() || row.SourceTag().Letter == "M") {
			t.Errorf("the report gives %s an uptime figure or the M tag: %+v", row.Slug, row)
		}
	}

	// The share that answered is said once, and not the rest of it again.
	codes := squeeze(untied(page(t, w, "/errors/anthropic")))
	mustHave(t, "/errors/anthropic", codes, "answered 100.00% of our checks in the last 24 hours")
	mustLack(t, "/errors/anthropic", codes, "that failed in the last 24 hours")

	// A month of its checks has a page, and the page calls it what it is.
	up := squeeze(untied(page(t, w, "/uptime/anthropic/2026-09")))
	mustHave(t, "/uptime/anthropic/2026-09", up, "Anthropic API endpoint checks, September 2026", "the Anthropic API server answered 100.00% of our checks", reachNote, "API endpoint answered")
	mustLack(t, "/uptime/anthropic/2026-09", up, ">Uptime<", "uptime,", "Monthly uptime report")
}

// I18: no page that says what this instance does claims a model call that
// does not run. They all say it in one sentence, built in one place
// (todayLine): the status pages counted from the catalog, the providers whose
// own reachability check holds its key here, its interval from the profile,
// and the model calls from what runs (calledCount, the mechanism of I12).
func TestI18NoPageClaimsModelCallsWhenNoneRun(t *testing.T) {
	t.Parallel()

	w, _ := keyedSite(t, 0, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-test", "OPENROUTER_API_KEY": deadKeySecret}, 0)
	s := w.Engine.Snapshot().Public()
	p := w.Config.Get().Cost.Active()

	if n := calledCount(s, w.Config.Get().Cost); n != 0 {
		t.Fatalf("the fixture calls %d providers: the test proves nothing", n)
	}

	official := 0

	for _, v := range s.Services {
		if v.Def.Official != nil && !v.Def.Official.NoEnds {
			official++
		}
	}

	want := Count(official, "service", "services")
	sentence := "Today we read the official status pages of " + want + " and count user reports. For Anthropic and OpenRouter we also check " + Every(p.Liveness.D()) + " that the API server answers. We don’t run model calls yet."

	if got := w.whatWeDo(s); got != sentence {
		t.Fatalf("the sentence is\n%q, want\n%q", got, sentence)
	}

	// Words that claim a model call, or a signal of ours that is not one.
	never := []string{
		"where we hold a key", "APIs we call ourselves", "real calls to a provider’s API", "with real calls made on a schedule",
		"OpenSI’s own checks", "OpenSI's own checks", "What we called", "a small model every",
		"Each call is a small real request", "tiny real request", "We check API reachability",
	}

	bodies := map[string]string{
		"/tools":       page(t, w, "/tools"),
		"/methodology": page(t, w, "/methodology"),
		"/about":       page(t, w, "/about"),
		"/llms.txt":    do(t, w.llms, in{}).body,
	}

	// The home page says what it reads, and names no call.
	front := squeeze(untied(page(t, w, "/")))
	mustHave(t, "/", front, "We read official status pages and run our own checks of Anthropic and OpenRouter.")
	mustLack(t, "/", front, append(never, "call the models", "call models")...)

	for path, body := range bodies {
		text := squeeze(untied(body))

		mustHave(t, path, text, sentence)
		mustLack(t, path, text, never...)
	}

	// /llms.txt names no figure that only a model call gives.
	mustLack(t, "/llms.txt", bodies["/llms.txt"], "time to first token", "uptime,")

	// The methodology keeps the model schedule, as a plan, under its own
	// heading.
	method := squeeze(untied(bodies["/methodology"]))
	small := "a small model is called " + Every(p.Inference.D())

	if at, plan := strings.Index(method, small), strings.Index(method, "Planned"); plan < 0 || at < plan {
		t.Errorf("/methodology does not put the model schedule under Planned")
	}

	// A failed check is something we checked, not something we called.
	router := page(t, w, "/status/openrouter")
	if strings.Contains(router, `id="failures"`) && !strings.Contains(router, "What we checked") {
		t.Errorf("/status/openrouter lists failed checks without saying what was checked")
	}
}

// I19: a page marked noindex is never in the sitemap, and the sitemap never
// lists a page of a service that is coming soon (no source on this
// instance), under any of its addresses. Both on the simulated site and on
// one like the live instance, where most providers are coming soon.
func TestI19TheSitemapListsNoNoindexPageAndNoComingSoonPage(t *testing.T) {
	t.Parallel()

	seo, _ := seoSite(t)
	live, _ := keyedSite(t, 0, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-test", "OPENROUTER_API_KEY": deadKeySecret}, 12)

	for name, w := range map[string]*Web{"simulated": seo, "live": live} {
		s := w.Engine.Snapshot().Public()
		listed := map[string]bool{}

		for _, path := range w.SitemapPaths(s) {
			listed[path] = true

			if h, _ := route(w, path); h == nil {
				continue
			}

			if res := fetch(t, w, path); strings.Contains(res.body, `name="robots" content="noindex"`) {
				t.Errorf("%s: %s is in the sitemap and says noindex", name, path)
			}
		}

		soon := 0

		for _, v := range s.Services {
			if !ComingSoon(v) {
				continue
			}

			soon++

			slug := v.Def.Slug
			paths := []string{"/status/" + slug, "/is-" + slug + "-down", "/outages/" + slug, "/latency/" + slug, "/alternatives/" + slug, "/errors/" + slug}

			for _, n := range v.Def.Also {
				paths = append(paths, "/is-"+n.Slug+"-down", "/status/"+n.Slug)
			}

			for _, a := range v.Def.Aliases {
				paths = append(paths, "/is-"+a+"-down", "/status/"+a)
			}

			for _, path := range paths {
				if listed[path] {
					t.Errorf("%s: the sitemap lists %s, a page of %s, which is coming soon", name, path, slug)
				}

				// A page that answers says noindex.
				if res := fetch(t, w, path); res.code == 200 && !strings.Contains(res.body, `name="robots" content="noindex"`) {
					t.Errorf("%s: %s answers a page of %s, which is coming soon, without noindex", name, path, slug)
				}
			}

			for path := range listed {
				if strings.HasSuffix(path, "/"+slug) || strings.Contains(path, "/"+slug+"/") || strings.Contains(path, "-"+slug+"-") || strings.HasSuffix(path, "-vs-"+slug) {
					t.Errorf("%s: the sitemap lists %s, a page of %s, which is coming soon", name, path, slug)
				}
			}
		}

		if soon == 0 {
			t.Fatalf("%s: no service is coming soon: the test proves nothing", name)
		}
	}
}
