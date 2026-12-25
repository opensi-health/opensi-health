package web

import (
	"net/http"
	"sort"
	"strings"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
)

// A hub is the address at the top of a family of URLs, such as /outages over
// every /outages/{slug}. Somebody who shortens a URL by hand, or a search
// engine that knows the address, is led to the page that answers the same
// question. None of them is a page of its own: each was a bare list that no
// page linked to. /compare is the exception, because choosing two services
// is a question no other page takes.
type hub struct{ Path, To string }

var hubs = []hub{
	{"/status", "/tools"},
	{"/outages", "/incidents"},
	{"/uptime", "/reports"},
	{"/latency", "/fastest-llm-api"},
	{"/errors", "/down-or-me#codes"},
	{"/alternatives", "/compare"},
}

// hubPage serves one hub. Two of the pages come and go with what we have (the
// ranking needs model calls, the reports a month): no browser keeps the way
// to those, and while one is not there the list of services stands in.
func (w *Web) hubPage(h hub) gofr.Handler {
	return func(ctx *gofr.Context) (any, error) {
		p := w.page("", "", h.Path)
		there, comes := map[string]bool{"/fastest-llm-api": p.HasSpeed, "/reports": p.HasReports}[h.To]

		if !comes {
			return w.moved(ctx, h.To)
		}

		to := h.To
		switch {
		case !there:
			to = "/tools"
		case h.To == "/reports":
			// That address leads on to the newest one.
			to = p.ReportsHref
		}

		ex := httpx.From(ctx)
		ex.SetStatus(http.StatusFound)
		ex.SetHeader("Location", to)
		ex.SetHeader("Cache-Control", "no-cache")

		return httpx.HTML([]byte(`<a href="` + to + `">Go on</a>`)), nil
	}
}

func (w *Web) registerHubs(app *gofr.App) {
	for _, h := range hubs {
		app.GET(h.Path, w.hubPage(h))
	}

	app.GET("/compare", w.comparePick)
}

// comparable are the services that may be put side by side here, by name.
func (w *Web) comparable(s *engine.Snapshot) []*engine.Service {
	var out []*engine.Service

	for _, v := range s.Services {
		if w.ranked(v) {
			out = append(out, v)
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].Def.CallsName()) < strings.ToLower(out[j].Def.CallsName())
	})

	return out
}

// comparePick is /compare: two services to pick. Its form comes back here
// with both and is sent on to their page.
func (w *Web) comparePick(ctx *gofr.Context) (any, error) {
	q := httpx.From(ctx).Query
	a, b, said := q.Get("a"), q.Get("b"), ""

	if a != "" || b != "" {
		s := w.Engine.Snapshot().Public()
		va, vb := s.Service(a), s.Service(b)

		switch {
		case a == "" || b == "":
			said = "Pick two services."
		case a == b || va != nil && va == vb:
			said = "Pick two different services."
		case va == nil || vb == nil || !w.ranked(va) || !w.ranked(vb):
			said = "We don’t have figures of our own for both of those."
		default:
			ex := httpx.From(ctx)
			ex.SetStatus(http.StatusSeeOther)
			ex.SetHeader("Location", compareURL(s, va, vb))
			ex.SetHeader("Cache-Control", "no-cache")

			return httpx.HTML([]byte(`<a href="` + compareURL(s, va, vb) + `">Compare</a>`)), nil
		}
	}

	build := func() (string, *Page, error) {
		p := w.page(titled("Compare Super Intelligence APIs side by side", "Compare two services"),
			"Pick two Super Intelligence (AI) services and see their status, uptime, speed and incidents side by side. Uptime and speed are from our own checks.", "/compare")
		p.Nav = "tools"
		p.crumbs(Crumb{"Compare", "/compare"})

		all := w.comparable(p.S)
		// With nothing to pick from there is nothing for a search engine.
		p.NoIndex = len(all) < 2

		var others []*engine.Service

		for _, v := range all {
			if _, ok := w.alternativesOf(p.S, v); ok {
				others = append(others, v)
			}
		}

		p.D = map[string]any{"All": all, "Others": others, "Said": said, "A": a, "B": b}

		return "compare_pick", p, nil
	}

	if said != "" {
		_, p, err := build()
		if err != nil {
			return nil, err
		}

		p.NoIndex = true
		if w.Viewer != nil {
			p.Viewer = w.Viewer(ctx)
		}

		return w.private(ctx, "compare_pick", p)
	}

	return w.public(ctx, "compare", build)
}
