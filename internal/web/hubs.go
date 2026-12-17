package web

import (
	"sort"
	"strings"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/engine"
)

// A hub is the page at the top of a family of URLs: /status lists every
// /status/{slug} page, /outages every /outages/{slug}, and so on. A visitor
// who shortens a URL by hand lands on a list, not a 404. Each hub lists the
// pages of its family that the sitemap lists, so it links to nothing that is
// not indexed, and a family with no page has an empty hub that says so.
type hub struct {
	Path, Heading, Lead, Desc string
}

var hubs = []hub{
	{"/status", "Status pages", "The live status page of every provider we follow.",
		"The live status page of every Super Intelligence (AI) provider OpenSI Health follows."},
	{"/outages", "Outage history", "Every provider's outages, from our checks and its official page.",
		"The outage history of every Super Intelligence (AI) provider OpenSI Health follows."},
	{"/uptime", "Monthly figures", "Each provider's figure for a month, from our own checks: uptime where we call its models, API reachability where we check that its server answers.",
		"Monthly uptime and API reachability of Super Intelligence (AI) providers, from OpenSI Health's own checks."},
	{"/latency", "Latency", "How fast each provider answers our calls.",
		"How fast each Super Intelligence (AI) provider answers, from OpenSI Health's own calls."},
	{"/errors", "Error codes by provider", "What an error from each provider means, and whether the provider is having a problem now.",
		"What an error from each Super Intelligence (AI) provider means, and whether it is down now."},
	{"/alternatives", "Alternatives", "Providers to switch to while one is down.",
		"Alternatives to each Super Intelligence (AI) provider, ranked by OpenSI Health's measurements."},
	{"/compare", "Comparisons", "Two related providers side by side.",
		"Super Intelligence (AI) providers compared side by side, from OpenSI Health's measurements."},
}

// hubLink is one row of a hub.
type hubLink struct{ Href, Label string }

// hubLinks are the sitemap's pages under a hub, with words for each.
func (w *Web) hubLinks(s *engine.Snapshot, h hub) []hubLink {
	name := func(slug string) string {
		if v := s.Service(slug); v != nil {
			return v.Def.Name
		}

		return slug
	}

	var out []hubLink

	for _, p := range w.SitemapPaths(s) {
		rest, ok := strings.CutPrefix(p, h.Path+"/")
		if !ok || rest == "" {
			continue
		}

		parts := strings.Split(rest, "/")
		label := name(parts[0])

		switch {
		case h.Path == "/status" && len(parts) > 1:
			continue // a model's page is listed on its provider's page
		case h.Path == "/compare":
			if a, b, ok := strings.Cut(rest, "-vs-"); ok {
				label = name(a) + " vs " + name(b)
			}
		case len(parts) > 1:
			label += ", " + parts[1]
		}

		out = append(out, hubLink{Href: p, Label: label})
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].Label < out[j].Label })

	return out
}

// hubPage serves one hub.
func (w *Web) hubPage(h hub) gofr.Handler {
	return func(ctx *gofr.Context) (any, error) {
		return w.public(ctx, "hub|"+h.Path, func() (string, *Page, error) {
			p := w.page(titled(h.Heading), h.Desc, h.Path)
			p.crumbs(Crumb{h.Heading, h.Path})
			p.D = map[string]any{"Heading": h.Heading, "Lead": h.Lead, "Links": w.hubLinks(p.S, h)}

			return "hub", p, nil
		})
	}
}

func (w *Web) registerHubs(app *gofr.App) {
	for _, h := range hubs {
		app.GET(h.Path, w.hubPage(h))
	}

	// /report is the reports' address said in the singular.
	app.GET("/report", func(ctx *gofr.Context) (any, error) { return w.moved(ctx, "/reports") })
}
