package finder

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// A product is not credited with its parent's page, nor with a namesake's.
func TestAPageWithPartOfTheNameIsForAPerson(t *testing.T) {
	for _, c := range []struct{ name, domain, title, want string }{
		{"Adobe Firefly", "adobe.com", "Adobe Status", "the page is Adobe's; does it cover Adobe Firefly?"},
		{"NEAR AI", "near.ai", "NEAR Protocol Status - Incident History", "the page is NEAR Protocol's; does it cover NEAR AI?"},
		{"Acme AI", "acme.ai", "Acme Protocol", "does it cover Acme AI?"},
		{"Rime", "rime.ai", "Prime Intellect Status", "calls itself"},
		{"NEAR AI", "near.ai", "NEAR AI Cloud Status", ""},
		{"Acme AI", "acme.ai", "Acme Status - Incident History", ""},
		{"Acme AI", "acme.ai", "Acme's Status Page", ""},
		{"Acme.ai", "acme.ai", "Acme", ""},
		{"Acme", "getacme.com", "GetAcme Status", ""},
		{"Acme", "try-acme.com", "Try-Acme", ""},
		{"Acme", "useacme.com", "Useacme Protocol", "does it cover Acme?"},
		{"Eleven Labs", "elevenlabs.io", "ElevenLabs Status", ""},
		{"ElevenLabs", "elevenlabs.io", "Eleven Labs", ""},
	} {
		f := &Finder{Now: finderClock}
		got := f.doubt(Name{Name: c.name, Domain: c.domain}, "statuspage", c.title, "", probe.OfficialOperational, nil)

		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s with a page titled %q: %q, want %q", c.name, c.title, got, c.want)
		}
	}

	// The parent's own address on the page does not settle it either.
	f := &Finder{Now: finderClock}
	if got := f.doubt(Name{Name: "Adobe Firefly", Domain: "adobe.com"}, "betterstack", "Adobe", "https://adobe.com", probe.OfficialOperational, nil); !strings.Contains(got, "does it cover") {
		t.Errorf("betterstack: %q", got)
	}
}

func TestAPlatformsPageIsReadAsAWhole(t *testing.T) {
	infra := Name{Name: "Acme AI", Domain: "acme.ai", Category: catalog.CatInfra, Test: "B"}
	site := func(path, doc string) web {
		return web{"acme.ai/": "x", "status.acme.ai/": "x", "status.acme.ai" + path: doc}
	}

	r := look(site("/api/v2/summary.json", fmt.Sprintf(statuspageDoc, "Acme", "acme.ai", "none")), infra)

	c, err := catalog.Parse(map[string][]byte{"x": []byte(YAML(r))}, map[string]bool{"official": true})
	if !r.OK() || err != nil || !c.Service("acme-ai").Official.Whole {
		t.Errorf("not written as a whole platform: %+v %v\n%s", r, err, YAML(r))
	}

	if r := look(site("/summary.json", fmt.Sprintf(instatusDoc, "Acme", "acme.ai")), infra); !strings.Contains(r.Review, "one region") {
		t.Errorf("a platform's page that cannot be marked whole: %+v", r)
	}

	r.Category = catalog.CatApp
	if strings.Contains(YAML(r), "whole") {
		t.Errorf("an app is not a platform:\n%s", YAML(r))
	}
}

func TestANameNotOnOurListIsForAPerson(t *testing.T) {
	more, err := OpenRouter([]byte(`{"data":[{"name":"Acme AI","terms_of_service_url":"https://acme.ai/terms"}]}`))
	if err != nil {
		t.Fatal(err)
	}

	w := web{"acme.ai/": "x", "status.acme.ai/": "x", "status.acme.ai/summary.json": fmt.Sprintf(instatusDoc, "Acme", "acme.ai")}

	if r := look(w, more[0]); r.OK() || !strings.Contains(r.Review, "not on our list") {
		t.Errorf("a guess was taken as settled: %+v", r)
	}

	// Our own row wins, and is not a guess.
	if r := look(w, Merge([]Name{acme()}, more)[0]); r.Name.Guessed {
		t.Errorf("our own row: %+v", r)
	}
}

func TestOurRobotsGroupDecides(t *testing.T) {
	const named = "User-agent: *\nDisallow: /\n\nUser-agent: OpenSI-Health\nDisallow: /private\n"

	for path, want := range map[string]bool{"/api/v2/summary.json": true, "/private": false} {
		if got := RobotsAllow(named, path); got != want {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}

	// A group for us with no rule allows all, whatever the others are told.
	if !RobotsAllow("User-agent: opensi-health\nDisallow:\n\nUser-agent: *\nDisallow: /\n", "/rss") {
		t.Error("an empty group of our own did not decide")
	}
}

func TestARobotsRuleThatEndsThePath(t *testing.T) {
	for _, c := range []struct {
		rule, path string
		want       bool
	}{
		{"/api/*$", "/api/v2/summary.json", true},
		{"/*.json$", "/a.json.json", true},
		{"/*.json$", "/a.json.xml", false},
		{"/*a*a$", "/a", false},
		{"/rss$", "/rss", true},
		{"/rss$", "/rss2", false},
	} {
		if got := robotsMatch(c.rule, c.path); got != c.want {
			t.Errorf("%s on %s: %v, want %v", c.rule, c.path, got, c.want)
		}
	}
}

func TestRobotsIsReadAgainAfterAMoveWithinTheHost(t *testing.T) {
	const rules = "User-agent: *\nDisallow: /private/\n"

	w := web{
		"acme.ai/": "->/private/home", "acme.ai/private/home": "home", "acme.ai/robots.txt": rules,
		"status.acme.ai/": "x", "status.acme.ai/robots.txt": rules,
		"status.acme.ai/summary.json": "->/private/summary.json", "status.acme.ai/private/summary.json": fmt.Sprintf(instatusDoc, "Acme", "acme.ai"),
	}

	if page, _, err := finderOn(w).home(context.Background(), "acme.ai"); err == nil {
		t.Errorf("the home page was read: %q", page)
	}

	if r := look(w, acme()); r.URL != "" || !strings.Contains(r.Missing, "robots.txt") {
		t.Errorf("the data was read: %+v", r)
	}

	// Where the move is allowed, the page is read whole.
	delete(w, "acme.ai/robots.txt")

	if page, at, err := finderOn(w).home(context.Background(), "acme.ai"); err != nil || page != "home" || at != "https://acme.ai/private/home" {
		t.Errorf("%q at %q, %v", page, at, err)
	}
}

func TestAPageOnASharedHostKeepsItsPath(t *testing.T) {
	w := web{
		"acme.ai/": fmt.Sprintf(aiHome, "Acme", `<a href="https://statuspage.incident.io/">Status</a><a href="https://statuspage.incident.io/acme/incidents">Status</a>`),
		"statuspage.incident.io/acme/api/v2/summary.json": fmt.Sprintf(incidentDoc, "Acme", "acme.ai"),
		"statuspage.incident.io/api/v2/summary.json":      fmt.Sprintf(incidentDoc, "Acme", "acme.ai"),
	}

	r := look(w, acme())
	if !r.OK() || r.Page != "https://statuspage.incident.io/acme" || r.URL != r.Page+"/api/v2/summary.json" {
		t.Fatalf("%+v", r)
	}

	// Another company's page on the same host is another page.
	w["statuspage.incident.io/acme/api/v2/summary.json"] = "->/other/api/v2/summary.json"
	w["statuspage.incident.io/other/api/v2/summary.json"] = fmt.Sprintf(incidentDoc, "Acme", "acme.ai")

	if got := look(w, acme()); got.URL != "" {
		t.Errorf("a move to another path was taken: %+v", got)
	}

	c, err := catalog.Parse(map[string][]byte{"x": []byte(YAML(r))}, map[string]bool{"official": true})
	if err != nil {
		t.Fatal(err)
	}

	other := r
	other.URL = "https://statuspage.incident.io/other/api/v2/summary.json"

	if SharedWith(c, r) != "acme-ai" || SharedWith(c, other) != "" {
		t.Errorf("shared: %q and %q", SharedWith(c, r), SharedWith(c, other))
	}
}

func TestASourceTakenOutOfTheCatalogIsForgotten(t *testing.T) {
	c, err := catalog.Parse(map[string][]byte{"c.yaml": []byte(`- {slug: kept, name: Kept, category: app, official: {format: rss, url: "https://status.kept.ai/history.rss"}}`)}, map[string]bool{"official": true})
	if err != nil {
		t.Fatal(err)
	}

	st, _ := ParseState(nil)
	for i := range DeadRuns {
		for _, slug := range []string{"kept", "gone"} {
			st.NoteWatched(slug, probe.Result{Class: probe.Network}, now.AddDate(0, 0, 7*i))
		}
	}

	if d := Sort(c, st, nil, now).Dead; !slices.Equal(d, []string{"kept"}) {
		t.Errorf("dead = %v", d)
	}

	if _, ok := st.Watched["gone"]; ok {
		t.Error("it is still kept")
	}
}
