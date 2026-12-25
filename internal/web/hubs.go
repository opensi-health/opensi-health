package web

import (
	"sort"
	"strconv"
	"strings"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/engine"
)

// A hub is the page at the top of a family of URLs: /status lists every
// /status/{slug} page, /outages every /outages/{slug}, and so on. A visitor
// who shortens a URL by hand lands on a list, not a 404. Each hub lists every
// page of its family, in the sitemap or not, and a family with no page has an
// empty hub that says so.
type hub struct {
	Path, Heading, Lead, Desc string
	// Calls is set for a family that is made of model calls of ours.
	Calls bool
}

var hubs = []hub{
	{"/status", "Status pages", "The live status page of every service we track.",
		"The live status page of every Super Intelligence (AI) service OpenSI Health tracks.", false},
	{"/outages", "Outage history", "Services with a recorded incident, or with at least " + strconv.Itoa(outageMinDays) + " days of history. Most of it comes from their official status pages.",
		"The outage history of every Super Intelligence (AI) service OpenSI Health tracks.", false},
	{"/uptime", "Monthly figures", "Each service’s figure for a month, from our own checks: how often its API server answered, or uptime where we make enough model calls for one.",
		"Monthly uptime and API reachability of Super Intelligence (AI) services, from OpenSI Health’s own checks.", false},
	{"/latency", "Latency", "How fast each service answers our calls.",
		"How fast each Super Intelligence (AI) service answers, from OpenSI Health’s own calls.", true},
	{"/errors", "Error codes by service", "What an error from each service means, and whether the service is having a problem now.",
		"What an error from each Super Intelligence (AI) service means, and whether it is down now.", false},
	{"/alternatives", "Alternatives", "Services to switch to while one is down.",
		"Alternatives to each Super Intelligence (AI) service, ranked by OpenSI Health’s measurements.", true},
	{"/compare", "Comparisons", "Two related services side by side.",
		"Super Intelligence (AI) services compared side by side, from OpenSI Health’s measurements.", true},
}

// hubLink is one row of a hub.
type hubLink struct{ Href, Label string }

// hubLinks are the pages under a hub, with words for each.
func (w *Web) hubLinks(s *engine.Snapshot, h hub) []hubLink {
	name := func(slug string) string {
		if v := s.Service(slug); v != nil {
			return v.Def.Name
		}

		return slug
	}

	var out []hubLink

	for _, p := range w.pagePaths(s) {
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
			label += ", " + monthLabel(parts[1])
		case h.Path == "/errors":
			// The page is about the API, and is named so.
			if v := s.Service(parts[0]); v != nil {
				label = v.Def.CallsName()
			}
		}

		out = append(out, hubLink{Href: p, Label: label})
	}

	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Label) < strings.ToLower(out[j].Label) })

	return out
}

// hubPage serves one hub.
func (w *Web) hubPage(h hub) gofr.Handler {
	return func(ctx *gofr.Context) (any, error) {
		return w.public(ctx, "hub|"+h.Path, func() (string, *Page, error) {
			p := w.page(titled(h.Heading), h.Desc, h.Path)
			p.crumbs(Crumb{h.Heading, h.Path})

			// A list of every service: the menu's word for that is Services.
			if h.Path == "/status" {
				p.Nav = "tools"
			}

			// Its months are pages of the reports.
			if h.Path == "/uptime" {
				p.Nav = "reports"
			}

			links := w.hubLinks(p.S, h)

			// An empty list has nothing for a search engine, and says what it
			// waits for.
			p.NoIndex = len(links) == 0
			waits := "it fills in as our checks gather data."

			switch {
			case h.Calls && calledCount(p.S, w.Config.Get().Cost) == 0:
				waits = "this needs our own model calls, which have not started."
			case h.Calls:
				waits = "this needs our own model calls to more services."
			}

			p.D = map[string]any{"Heading": h.Heading, "Lead": h.Lead, "Links": links, "Waits": waits}

			return "hub", p, nil
		})
	}
}

func (w *Web) registerHubs(app *gofr.App) {
	for _, h := range hubs {
		app.GET(h.Path, w.hubPage(h))
	}
}
