package web

import (
	"html/template"
	"sync"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
)

// Taking a report back, and finding the service to report.

// undoWindow is how long a report can be taken back.
const undoWindow = 5 * time.Minute

// sentReport is one report that may still be taken back.
type sentReport struct {
	at    time.Time
	agent string
	taken bool
}

// sentReports holds, in memory only, the reports of the last few minutes by
// the same key as the report limit: one visitor and one service. So each
// visitor can take back only what they added, once, and the limit is not
// given back.
type sentReports struct {
	mu sync.Mutex
	m  map[string]sentReport
}

func (r *sentReports) add(key, agent string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.m == nil {
		r.m = map[string]sentReport{}
	}

	// An entry outlives the window it can be used in, so that a visitor who
	// took a report back is told so while the limit still holds them. Then it
	// goes, also when nobody reports again: the privacy page says how long.
	time.AfterFunc(2*undoWindow, func() {
		r.mu.Lock()
		defer r.mu.Unlock()

		if r.m[key].at.Equal(now) {
			delete(r.m, key)
		}
	})

	r.m[key] = sentReport{at: now, agent: agent}
}

// take marks the report as taken back and returns when it was made.
func (r *sentReports) take(key, agent string, now time.Time) (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	s, ok := r.m[key]
	if !ok || s.taken || s.agent != agent || now.Sub(s.at) > undoWindow {
		return time.Time{}, false
	}

	s.taken = true
	r.m[key] = s

	return s.at, true
}

func (r *sentReports) wasTaken(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.m[key].taken
}

// countedFragment is what a report made with HTMX is answered with: the
// thanks, and the button that takes it back.
func countedFragment(slug string) []byte {
	path := "/report/" + template.HTMLEscapeString(slug) + "/undo"

	return []byte(`<span data-report="done" class="flex flex-wrap items-center gap-2"><span class="pill pill-lg pill-ok" role="status">Thanks, your report is counted</span>` +
		`<form method="post" action="` + path + `" hx-post="` + path + `" hx-target="closest [data-report]" hx-swap="outerHTML" hx-select="unset" class="m-0">` +
		`<button type="submit" class="tap cursor-pointer border-0 bg-transparent text-body text-accent underline">Undo</button></form></span>`)
}

func (w *Web) reportUndo(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	slug := ctx.PathParam("slug")

	if !w.Config.Get().Cost.Flags.Crowd {
		return w.fail(ctx, httpx.NotFound("Problem reports are switched off on this site."))
	}

	v := w.Engine.Snapshot().Public().Service(slug)
	if v == nil {
		return w.fail(ctx, httpx.NotFound("unknown service"))
	}

	if !ex.SameOrigin(w.BaseURL) {
		return w.fail(ctx, httpx.Forbidden("cross-site request refused"))
	}

	at, ok := w.sent.take(ex.IP+"|"+v.Def.Slug, ex.Header.Get("User-Agent"), w.Now())
	if ok {
		w.Engine.Unreport(v.Def.ID, at.UTC())
	}

	if ex.IsHTMX() {
		ex.SetStatus(200)

		if !ok {
			return httpx.HTML([]byte(`<span class="pill pill-lg pill-tint" role="status">Nothing to take back</span>`)), nil
		}

		return httpx.HTML([]byte(`<span class="pill pill-lg pill-tint" role="status">Your report is taken back</span>`)), nil
	}

	if !ok {
		return w.fail(ctx, httpx.BadRequest("There is no report of yours to take back. A report can be taken back for five minutes."))
	}

	return response.Redirect{URL: "/is-" + w.backTo(slug, v) + "-down?undone=1"}, nil
}

// backTo is the address of the "is it down" page a report came from: that of
// a named alias, or the service's own.
func (w *Web) backTo(slug string, v *engine.Service) string {
	if n := w.Config.Get().Catalog.Named(slug); n != nil {
		return n.Slug
	}

	return v.Def.Slug
}

// reportFind is GET /report. With no search it is the reports' address said
// in the singular. A search for a service to report lists what matches, each
// with its own button: nothing is reported by searching.
func (w *Web) reportFind(ctx *gofr.Context) (any, error) {
	if !httpx.From(ctx).Query.Has("q") {
		return w.moved(ctx, "/reports")
	}

	if !w.Config.Get().Cost.Flags.Crowd {
		return w.fail(ctx, httpx.NotFound("Problem reports are switched off on this site."))
	}

	q := httpx.From(ctx).Query.Get("q")
	if r := []rune(q); len(r) > searchShown {
		q = string(r[:searchShown])
	}

	p := w.page(titled("Report a problem"), "Report a problem with a Super Intelligence service.", "/report")
	p.NoIndex = true

	_, matches, guessed := matchServices(p.S, q)

	var found []*engine.Service

	for _, v := range matches {
		if present(v) || noSource(v) {
			found = append(found, v)
		}
	}

	p.D = map[string]any{"Query": searchQuery(q), "Matches": found, "Guessed": guessed, "All": p.S.Services}

	if w.Viewer != nil {
		p.Viewer = w.Viewer(ctx)
	}

	return w.private(ctx, "report_find", p)
}
