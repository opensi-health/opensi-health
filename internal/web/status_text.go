package web

import (
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
)

// The status page of a service as text, at its address with ".md" after it:
// the live answer, where it comes from and the newest incidents, for a program
// that has no use for the page around them.

// textIncidents is how many incidents the text lists.
const textIncidents = 10

// hasText reports whether a status page has a text: one with a status source
// that a search engine is offered. Any other page says nothing of its own.
func hasText(s *engine.Snapshot, v *engine.Service) bool {
	return present(v) && !noSource(v) && statusIndexed(s, v)
}

func (w *Web) statusText(ctx *gofr.Context, slug string) (any, error) {
	s := w.Engine.Snapshot().Public()

	// One we track and could not read yet answers 503, as its page does.
	v, main := w.subject(slug)
	if v == nil || noSource(v) {
		return w.fail(ctx, w.unknown(slug))
	}

	if !hasText(s, v) {
		return w.fail(ctx, httpx.NotFound("There is no page at this address."))
	}

	if main != slug {
		return w.moved(ctx, "/status/"+main+".md")
	}

	ex, page := httpx.From(ctx), w.BaseURL+"/status/"+main

	// The page is named as the address to list, so that the text is not a
	// second page to a search engine.
	ex.SetHeader("Link", "<"+page+`>; rel="canonical"`)
	ex.SetHeader("Cache-Control", "public, max-age=60")

	return httpx.Bytes("text/markdown; charset=utf-8", []byte(w.statusMarkdown(s, v, page))), nil
}

func (w *Web) statusMarkdown(s *engine.Snapshot, v *engine.Service, page string) string {
	var b strings.Builder

	now := w.Now().UTC()

	b.WriteString("# " + mdPlain(v.Def.Name) + " status\n\n")
	b.WriteString("**Right now:** " + mdPlain(Answer(v, s.MonitoringDegraded)) + ". " + mdPlain(answerDetail(v, now, s.MonitoringDegraded)))
	b.WriteString("\n\nThis text was written on " + now.Format("2 January 2006 at 15:04") + " UTC. Checked by " + checkedBy(v) + ".")

	if official := v.Def.OfficialPage(); official != "" {
		b.WriteString(" Official status page: <" + official + ">")
	}

	b.WriteString("\n\n## Newest incidents\n\n" + w.incidentLines(s, v, now))

	if o, ok := outagesOf(s, v, now); ok && len(o.List) > 0 {
		b.WriteString("\n[Outage history](" + w.BaseURL + "/outages/" + v.Def.Slug + ")\n")
	}

	if errorPagesKept[v.Def.Slug] {
		b.WriteString("\n[What each error means](" + w.BaseURL + "/errors/" + v.Def.Slug + ")\n")
	}

	b.WriteString("\nThis page: " + page + "\n")

	return b.String()
}

func (w *Web) incidentLines(s *engine.Snapshot, v *engine.Service, now time.Time) string {
	var out []string

	// Each reads as its row does on the incidents page.
	for _, inc := range s.Incidents {
		if inc.ServiceID != v.Def.ID || len(out) == textIncidents {
			continue
		}

		line := RowLine(inc, now)

		facts := line.Facts
		if inc.Open() {
			facts += " · Ongoing"
		}

		out = append(out, "- ["+mdPlain(line.Title)+"]("+w.BaseURL+incidentPath(inc)+"): "+mdPlain(facts))
	}

	if len(out) == 0 {
		out = append(out, otherIncidents(noIncidents(sinceFor(s, v), now), len(longOf(s, v)) > 0))
	}

	return strings.Join(out, "\n") + "\n"
}

// mdPlain keeps a provider's words from becoming a link, a tag or a line of
// the text.
func mdPlain(s string) string {
	return strings.NewReplacer("[", "(", "]", ")", "<", "‹", ">", "›", "\n", " ", "\r", " ").Replace(s)
}
