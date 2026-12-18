package web

import (
	"strings"
	"testing"
)

// A model row measures real calls to the model, even on a provider whose
// own figure is only that its API endpoint answers: the row and the model
// page say Uptime, and the day strip's text says what its heading says.
func TestModelFiguresAreNamedForTheModelCalls(t *testing.T) {
	w, _ := seoSite(t)

	// Prod has such a provider; the fixture marks one: its service figure
	// comes from endpoint checks, its model rows from model calls.
	w.Engine.Snapshot().Public().Service("openai").Reach = true

	found := false

	for _, v := range w.Engine.Snapshot().Public().Services {
		if !v.Reach || len(v.Models) == 0 {
			continue
		}

		found = true
		body := page(t, w, "/status/"+v.Def.Slug)
		models := meta(body, `(?s)(<h2 class="h2">Models we probe</h2>.*?</table>)`)

		if !strings.Contains(models, "Uptime · 24h") || strings.Contains(models, reachTitle) {
			t.Errorf("%s: the model rows are not labelled Uptime: %q", v.Def.Slug, visible(models))
		}

		m := v.Models[0]
		mp := page(t, w, "/status/"+v.Def.Slug+"/"+m.Slug)

		if strings.Contains(mp, reachTitle+" · ") {
			t.Errorf("%s/%s: a model figure is labelled %q", v.Def.Slug, m.Slug, reachTitle)
		}

		if strip := meta(mp, `(?s)(<h2 class="h2">[^<]* of [a-z ]+</h2>.*?role="img" aria-label="[^"]*")`); strip != "" && (!strings.Contains(strip, " of uptime</h2>") || !strings.Contains(strip, `aria-label="Uptime, day by day`)) {
			t.Errorf("%s/%s: the day strip's heading and text disagree: %q", v.Def.Slug, m.Slug, strip)
		}
	}

	if !found {
		t.Fatal("the fixture has no provider measured by its endpoint that also has model calls")
	}
}

// The privacy subtitle is true: analytics services receive the address,
// so it says the address is kept out of our database, not that it is
// never stored anywhere.
func TestPrivacySubtitleIsTrue(t *testing.T) {
	w, _ := seoSite(t)
	body := page(t, w, "/privacy")

	if strings.Contains(body, "never stores (your IP address)") {
		t.Error("/privacy still says the site never stores the IP address")
	}

	if !strings.Contains(body, "we never write it to our database") && !strings.Contains(body, "We never write it to our database") {
		t.Error("/privacy does not say the address is kept out of our database")
	}
}

// The licence and its contact are links on /about and /contribute.
func TestLicenceAndItsContactAreLinks(t *testing.T) {
	w, _ := seoSite(t)

	for _, path := range []string{"/about", "/contribute"} {
		body := page(t, w, path)

		if !strings.Contains(body, `<a href="`+licenceURL+`" rel="noopener">PolyForm Noncommercial 1.0.0</a>`) {
			t.Errorf("%s: the licence name is not a link to the licence", path)
		}

		if !strings.Contains(body, `<a href="mailto:`+licenceContact+`">`+licenceContact+`</a>`) {
			t.Errorf("%s: the licence contact is not a mailto link", path)
		}
	}
}
