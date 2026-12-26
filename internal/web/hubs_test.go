package web

import (
	"net/http"
	"strings"
	"testing"
)

// The top of a family of pages leads to the page that answers the question.
// The way to a page that comes and goes with our data is kept by no browser.
func TestHubsLeadOn(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, h := range hubs {
		want, kept := http.StatusMovedPermanently, "public, max-age=3600"
		if h.To == "/fastest-llm-api" || h.To == "/reports" {
			want, kept = http.StatusFound, "no-cache"
		}

		to := h.To
		if to == "/reports" {
			to = w.page("", "", "/").ReportsHref
		}

		rec := do(t, w.hubPage(h), in{})
		if got := rec.ex.ResponseHeader("Location"); rec.ex.Status() != want || got != to || rec.ex.ResponseHeader("Cache-Control") != kept {
			t.Errorf("%s answers %d to %q with Cache-Control %q, want %d to %s with %q", h.Path, rec.ex.Status(), got, rec.ex.ResponseHeader("Cache-Control"), want, to, kept)
		}
	}
}

// Where the page is not there yet, the list of services stands in.
func TestAHubWaitsForItsPage(t *testing.T) {
	w, _ := siteFrom(t, fixture{shipped: true})
	p := w.page("", "", "/")

	if p.HasSpeed {
		t.Fatal("the fixture has a ranking: the test proves nothing")
	}

	for _, h := range hubs {
		want := h.To
		if h.To == "/fastest-llm-api" || h.To == "/reports" && !p.HasReports {
			want = "/tools"
		} else if h.To == "/reports" {
			want = p.ReportsHref
		}

		if got := do(t, w.hubPage(h), in{}).ex.ResponseHeader("Location"); got != want {
			t.Errorf("%s leads to %q, want %s", h.Path, got, want)
		}
	}
}

func TestCompareAsksForTwoServices(t *testing.T) {
	w, _ := site(t)
	all := w.comparable(w.Engine.Snapshot().Public())

	if len(all) < 2 {
		t.Fatal("the fixture has nothing to compare: the test proves nothing")
	}

	body := do(t, w.comparePick, in{}).body
	mustHave(t, "/compare", body, `<select id="pick-a"`, `<select id="pick-b"`, `value="`+all[0].Def.Slug+`"`)
	mustLack(t, "/compare", body, "noindex", `role="alert"`)

	rec := do(t, w.comparePick, in{query: map[string]string{"a": all[1].Def.Slug, "b": all[0].Def.Slug}})
	if got := rec.ex.ResponseHeader("Location"); rec.ex.Status() != http.StatusSeeOther || !strings.HasPrefix(got, "/compare/") {
		t.Errorf("two services picked answer %d to %q", rec.ex.Status(), got)
	}

	mustHave(t, "the same one twice", do(t, w.comparePick, in{query: map[string]string{"a": all[0].Def.Slug, "b": all[0].Def.Slug}}).body, "Pick two different services.", "noindex")
	mustHave(t, "one by two names", do(t, w.comparePick, in{query: map[string]string{"a": "gemini", "b": "gemini-api"}}).body, "Pick two different services.")
	mustHave(t, "an unknown one", do(t, w.comparePick, in{query: map[string]string{"a": `"><script>`, "b": all[0].Def.Slug}}).body, "We don’t have figures of our own for both of those.")
}

// With no calls of ours there is nothing to pick from, and the page says so.
func TestCompareWithNothingToCompare(t *testing.T) {
	w, _ := siteFrom(t, fixture{shipped: true})

	body := do(t, w.comparePick, in{}).body
	mustHave(t, "/compare", body, "This needs our own calls to at least two services", "noindex", `href="/tools"`)
	mustLack(t, "/compare", body, "<select")
}
