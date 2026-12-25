package web

import (
	"strings"
	"testing"
)

// The site says who makes it and where to write, when the operator has set
// both. Readers of a launch post look for this. Without the settings the
// site says, as before, that it publishes no contact address.
func TestTheSiteNamesItsMakerAndAContactAddress(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)

	const name, email = "Ada Example", "ada@example.org"

	page := func(path string) string {
		h, params := route(w, path)

		return with(t, w, capsNone, h, params)
	}

	// Not set: no maker line, and the privacy page says there is no address.
	for _, path := range []string{"/", "/about", "/privacy"} {
		// The licence's own address is named on /about whatever is set.
		body := strings.ReplaceAll(page(path), `href="mailto:`+licenceContact+`"`, "")
		if strings.Contains(body, `id="maker"`) || strings.Contains(body, "mailto:") {
			t.Errorf("%s names a maker or an address with none set", path)
		}
	}

	if !strings.Contains(page("/privacy"), "no contact address is published on this site yet") {
		t.Error("/privacy with no address set does not say that none is published")
	}

	w.MakerName, w.ContactEmail = name, email
	defer func() { w.MakerName, w.ContactEmail = "", "" }()

	for _, path := range []string{"/", "/status/openai", "/tools", "/about", "/privacy"} {
		foot := footOf(t, page(path))

		if strings.Count(foot, `id="maker"`) != 1 || !strings.Contains(foot, "Made by "+name+" · Contact: <a href=\"mailto:"+email+"\"") || !strings.Contains(foot, `href="mailto:`+email+`"`) {
			t.Errorf("%s: the footer does not name the maker and the address once: %q", path, foot)
		}
	}

	about := page("/about")
	if main := about[strings.Index(about, "<main"):strings.Index(about, "</main>")]; !strings.Contains(main, "Who makes it") || !strings.Contains(main, name) || !strings.Contains(main, `href="mailto:`+email+`"`) {
		t.Error("/about does not say who makes it and where to write")
	}

	privacy := page("/privacy")
	if strings.Contains(privacy, "no contact address is published") {
		t.Error("/privacy still says no contact address is published")
	}

	if main := privacy[strings.Index(privacy, "<main"):strings.Index(privacy, "</main>")]; !strings.Contains(main, `href="mailto:`+email+`"`) || !strings.Contains(main, "removed") {
		t.Error("/privacy does not say where to write to have an address removed")
	}

	// An address that is not one is not put in a link.
	for _, bad := range []string{"not an address", "a@b", "x@y.z\"><script>", "javascript:alert(1)@x.io"} {
		w.ContactEmail = bad

		if body := page("/"); strings.Contains(body, "mailto:") || strings.Contains(body, bad) {
			t.Errorf("the value %q was put on the page", bad)
		}
	}
}
