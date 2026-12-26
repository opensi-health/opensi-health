package web

import (
	"html"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Any service can be searched for and reported, with or without JavaScript:
// the incident list leads to the form, which is a page of its own.
func TestAnyServiceCanBeSearchedAndReported(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	mustHave(t, "/incidents", do(t, w.incidents, in{}).body, `<a href="/report?q=" class="go">Report a problem →</a>`)

	form := do(t, w.reportFind, in{query: map[string]string{"q": ""}})
	if form.code != 200 {
		t.Fatalf("the form answers %d", form.code)
	}

	mustHave(t, "the form", form.body, `<form method="get" action="/report"`, `name="q"`, ">Report a problem</h1>")
	mustLack(t, "the form", form.body, "We don’t track", `action="/report/`)

	for q, slug := range map[string]string{"chatgpt": "openai", "is chatgpt down": "openai", "notion": "notion", "cloud": "google-cloud"} {
		res := do(t, w.reportFind, in{query: map[string]string{"q": q}})
		mustHave(t, q, res.body, `action="/report/`+slug+`"`, `content="noindex`)
		mustLack(t, q, res.body, "We don’t track")
	}

	// With no search, /report is still the reports' address said in the singular.
	if res := do(t, w.reportFind, in{}); res.ex.ResponseHeader("Location") != "/reports" {
		t.Errorf("/report leads to %q", res.ex.ResponseHeader("Location"))
	}

	none := do(t, w.reportFind, in{query: map[string]string{"q": "zzzz-no-such-thing"}}).body
	mustHave(t, "no match", none, "We don’t track")
	mustLack(t, "no match", none, `action="/report/`)
}

var undoForm = regexp.MustCompile(`action="(/report/[a-z0-9-]+/undo)"`)

// Undo takes back the report just made: once, by the visitor who made it,
// for a few minutes, and without giving them a report more than the limit.
func TestAReportCanBeTakenBackByWhoeverMadeIt(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	id := w.Engine.Snapshot().Service("cursor").Def.ID
	before := w.Engine.Crowd().View(id, now).LastHour
	counted := func() int { return w.Engine.Crowd().View(id, now).LastHour - before }

	call := func(h func() out, want int, step string) out {
		t.Helper()

		res := h()
		if got := counted(); got != want {
			t.Errorf("%s: counted %d, want %d", step, got, want)
		}

		return res
	}
	header := func(htmx bool) map[string]string {
		h := map[string]string{"Sec-Fetch-Site": "same-origin"}
		if htmx {
			h["HX-Request"] = "true"
		}

		return h
	}
	report := func(ip string, htmx bool) func() out {
		return func() out {
			return do(t, w.reportProblem, in{method: "POST", path: map[string]string{"slug": "cursor"}, header: header(htmx), ip: ip})
		}
	}
	undo := func(ip string, htmx bool) func() out {
		return func() out {
			return do(t, w.reportUndo, in{method: "POST", path: map[string]string{"slug": "cursor"}, header: header(htmx), ip: ip})
		}
	}

	const one, two = "198.51.100.30", "198.51.100.31"

	frag := call(report(one, true), 1, "first report")
	if m := undoForm.FindStringSubmatch(html.UnescapeString(frag.body)); m == nil || m[1] != "/report/cursor/undo" {
		t.Errorf("the thank-you offers no Undo: %q", frag.body)
	}

	thanks := do(t, w.isDown, in{path: map[string]string{"slug": "cursor"}, query: map[string]string{"reported": "1"}}).body
	mustHave(t, "the page after a report", thanks, `action="/report/cursor/undo"`)

	call(undo(two, false), 1, "another visitor's undo")
	call(report(two, false), 2, "another visitor's report")

	res := call(undo(one, false), 1, "undo")
	if res.location != "/is-cursor-down?undone=1" {
		t.Errorf("undo leads to %q", res.location)
	}

	mustHave(t, "the page after an undo", do(t, w.isDown, in{path: map[string]string{"slug": "cursor"}, query: map[string]string{"undone": "1"}}).body,
		"Your report is taken back")

	call(undo(one, false), 1, "a second undo")

	// The limit is not given back: the report cannot be made again yet.
	over := call(report(one, false), 1, "report after undo")
	if over.code != 429 {
		t.Errorf("a report right after an undo: %d", over.code)
	}

	// Another site cannot take a report back.
	call(func() out {
		return do(t, w.reportUndo, in{method: "POST", path: map[string]string{"slug": "cursor"},
			header: map[string]string{"Sec-Fetch-Site": "cross-site"}, ip: two})
	}, 1, "cross-site undo")

	// Nor can it be taken back after a few minutes.
	w.Now = func() time.Time { return now.Add(undoWindow + time.Second) }
	late := undo(two, true)()

	w.Now = func() time.Time { return now }

	if got := counted(); got != 1 || !strings.Contains(late.body, "Nothing to take back") {
		t.Errorf("a late undo: counted %d, %q", got, late.body)
	}
}
