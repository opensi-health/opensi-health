package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The part of a service's page with its models is one line until it is opened.
// With a model that has a problem, or no reading, it is open and says so.
func TestTheModelsLineSaysWhenOneIsNotWell(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, tc := range []struct {
		status status.Status
		want   string
	}{
		{status.Operational, `<section id="models" class="fold"><details><summary><h2>Models we call</h2>`},
		{status.Major, `<section id="models" class="fold"><details open><summary><h2>Models we call · 1 with a problem</h2>`},
		{status.NoData, `<section id="models" class="fold"><details open><summary><h2>Models we call · 1 with no reading right now</h2>`},
	} {
		p := w.page("", "", "/status/openai")
		v := *p.S.Service("openai")
		v.Models = nil

		for i, m := range p.S.Service("openai").Models {
			one := *m
			one.Status = status.Operational

			if i == 0 {
				one.Status = tc.status
			}

			v.Models = append(v.Models, &one)
		}

		w.statusOf(p, &v, "")

		body, err := w.html("status", p)
		if err != nil {
			t.Fatal(err)
		}

		mustHave(t, tc.status.Label(), string(body), tc.want)
	}
}

// A tile of the home page whose service has no reading says so in words that
// are seen, and not only to a screen reader.
func TestAHomeTileSaysThatItWasNotRead(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	p := w.page("", "", "/")

	s := *p.S
	s.Services = append([]*engine.Service(nil), s.Services...)

	for i, v := range s.Services {
		one := *v
		one.HasO, one.Official, one.Unmonitored = true, status.NoData, false
		s.Services[i] = &one
	}

	p.S = &s

	body, err := w.html("home", w.homeOf(p))
	if err != nil {
		t.Fatal(err)
	}

	mustHave(t, "the list", section(string(body), `id="watched"`), `<small class="st none">`, `Not read right now</small>`)
}

// The links to the failed checks point inside the part that holds them, which a
// browser then opens without scripts.
func TestTheFailedChecksLinkPointsInsideTheirFold(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	body := do(t, w.status, in{path: map[string]string{"slug": "anthropic"}}).body

	mustHave(t, "the page", body, `href="#failed-checks"`)

	fold := section(body, `<section id="failures"`)
	if at := strings.Index(fold, `id="failed-checks"`); at < strings.Index(fold, "</summary>") {
		t.Error("the link's target is not inside the fold")
	}
}

// Each card of a comparison has its list of days under a name of its own, so
// that one that was opened stays open when the page reads again.
func TestTheDaysListsOfAComparisonHaveNames(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	body := do(t, w.compare, in{path: map[string]string{"a": "openai", "b": "anthropic"}}).body

	mustHave(t, "the page", body, `<details class="days-list" id="days-openai">`, `<details class="days-list" id="days-anthropic">`)
}
