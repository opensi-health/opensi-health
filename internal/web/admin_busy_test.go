package web

import (
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/busy"
)

func TestAdminSaysWhatKeptTheSiteBusy(t *testing.T) {
	w, now := siteFrom(t, fixture{})
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Admin: true, CSRF: "tok"} }

	if page := do(t, w.admin, in{url: "/admin"}); strings.Contains(page.body, "Busy times") {
		t.Error("an instance that nobody watches says nothing of busy times")
	}

	var last busy.Report

	w.Busy = func() busy.Report { return last }

	mustHave(t, "/admin", do(t, w.admin, in{url: "/admin"}).body, "Busy times", "None since the start")

	last = busy.Report{At: now, Cores: 0.13, Limit: 0.15, Lines: []busy.Line{{Name: "engine.(*Engine).Step", Share: 0.62}}}

	mustHave(t, "/admin", do(t, w.admin, in{url: "/admin"}).body,
		"Busy times", "engine.(*Engine).Step", "62%", "It used 13% of a processor and may use 15%.")
}
