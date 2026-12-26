package web

import (
	"html"
	"regexp"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
)

// Every app has a page of its own that says the one step, how the sign-in
// starts and what to say, and is linked from the list and the sitemap.
func TestEveryAIAppHasItsPage(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.PrivateChecks = func() float64 { return 0 }

	list := do(t, w.aiIndex, in{url: AIPath}).body
	mustHave(t, AIPath, list, "Which AI do you use?", `href="/watch"`)

	paths := strings.Join(w.aiPaths(), " ")
	seen := map[string]bool{}

	for _, a := range aiApps(w.BaseURL+"/mcp", w.PrivateChecks != nil) {
		path := AIPath + "/" + a.Slug

		if seen[a.Slug] || a.Name == "" || len(a.Mark) != 2 && !a.Other || a.Other && a.Mark != "+" || a.SignIn == "" || a.Link == "" && a.Line == "" && len(a.Steps) == 0 {
			t.Errorf("%s is not complete: %+v", a.Name, a)
		}

		seen[a.Slug] = true

		if !strings.Contains(list, `href="`+path+`" data-ai="`+a.Slug+`"`) || !strings.Contains(paths, path) {
			t.Errorf("%s is not linked", path)
		}

		page := do(t, func(ctx *gofr.Context) (any, error) { return w.aiPage(ctx) }, in{url: path, path: map[string]string{"app": a.Slug}}).body
		mustLack(t, path, page, "ZgotmplZ", "<no value>")

		text := html.UnescapeString(page)
		mustHave(t, path, text, "1. Add us", "Watch my app and tell me when it breaks.", a.SignIn, a.Need, `data-state="/watch/state"`)

		switch {
		case a.Line != "":
			mustHave(t, path, text, `data-copy="`+a.Line+`"`, w.BaseURL+"/mcp")
		case len(a.Steps) > 0:
			mustHave(t, path, text, `data-copy="`+w.BaseURL+`/mcp"`)
		default:
			mustHave(t, path, text, `href="`+string(a.Link)+`"`, a.Press)
		}
	}

	if r := do(t, w.aiPage, in{url: "/ai/nonesuch", path: map[string]string{"app": "nonesuch"}}); r.code != 404 {
		t.Errorf("an app we do not have: %d", r.code)
	}
}

// Where nobody can have a project watched, the pages say nothing of it.
func TestTheAIPagesWithoutProjects(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.PrivateChecks = nil

	for _, path := range []string{AIPath, AIPath + "/claude"} {
		h := w.aiIndex
		if path != AIPath {
			h = w.aiPage
		}

		page := do(t, h, in{url: path, path: map[string]string{"app": "claude"}}).body
		mustLack(t, path, page, "/watch", "my app", "sign in")
		mustHave(t, path, page, "Which model APIs have a problem right now?")
	}
}

// What was typed in this browser and what its owner has watched never reach
// the scripts that count visits: the parts of the page that show them are
// marked as private for the only one that reads pages.
func TestTheAIPageKeepsWhatIsTypedPrivate(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.PrivateChecks = func() float64 { return 0 }

	page := do(t, w.aiPage, in{url: "/ai/claude", path: map[string]string{"app": "claude"}}).body

	for _, id := range []string{"say", "ai-state"} {
		if !regexp.MustCompile(`<li class="stack ph-no-capture" id="` + id + `"`).MatchString(page) {
			t.Errorf("#%s can be read by the visit statistics", id)
		}
	}
}
