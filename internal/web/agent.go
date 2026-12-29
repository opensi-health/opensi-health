package web

import (
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Reading is one service's status in the site's own words, for a reader that
// is not a page: the MCP server that coding agents ask. Every field is a
// sentence a page already shows, made by the same function, so an agent is
// told exactly what a visitor is told, and a change of wording here reaches
// both at once.
type Reading struct {
	// Answer is the answer to "is it down?": "No, the OpenAI API is working".
	Answer string
	// Detail is the sentence under it: what our checks or the official page
	// found, and when we last looked.
	Detail string
	// Source is where the headline comes from: "from the official status
	// page", "from our checks that its API server answers", "measured with real calls".
	Source string
	// CheckedBy lists every signal the service's page is built from.
	CheckedBy string
	// Verdict says whether the official page and our checks agree. It is
	// empty when there is only one of the two.
	Verdict string
	// Ours names what our own signal is: "real calls", "endpoint checks", both, or
	// "" when we have none. An endpoint that answers is not a model call,
	// and this never says it is.
	Ours string
	// Covers says what the official page reports on, when that is not exactly
	// the service and Answer has not said it.
	Covers string
	// Whose is the sentence that says whose status this is, when the service
	// was asked for by the name of an app ("Claude is part of Anthropic").
	Whose string
	// ComingSoon is set for a service we have no source of a status for.
	ComingSoon bool
	// Unseen is set when the slug asked about a product that the official
	// page leaves out and nothing of ours reaches. Name is then that
	// product, and Answer says that its status cannot be seen.
	Unseen bool
	// Name is the name the answer is about.
	Name string
	// Status is the status the answer gives.
	Status status.Status
}

// Listed reports whether a service is one the site lists with a status: it
// has something to show and a source to show it from. llms.txt lists the
// same services.
func Listed(v *engine.Service) bool { return v != nil && present(v) && !noSource(v) }

// Asked is the service as an answer to asked may tell of it: of a product that
// the official page leaves out, nothing the page says is left, no incident of
// the page's own product either.
func Asked(v *engine.Service, asked string) *engine.Service {
	if asked == "" {
		return v
	}

	view, _ := askedView(v, asked)

	return view
}

// ReadingOf is a service's reading at now. asked is the slug it was asked
// for by, which may name an app of the provider; "" is the service itself.
func ReadingOf(c *catalog.Catalog, v *engine.Service, asked string, now time.Time, monitoringDegraded bool) Reading {
	// Without an address asked for, the reading is the service's own.
	if asked != "" {
		view, e := askedView(v, asked)
		if e != nil {
			return Reading{Unseen: true, Name: e.Name, Status: status.NoData, Answer: unseenAnswer(e), Detail: unseenDetail(v.Def, e)}
		}

		v = view
	}

	r := Reading{
		Name:       v.Def.Name,
		Status:     v.Status,
		Answer:     answerFor(v, v.Def.Name, monitoringDegraded),
		Detail:     answerDetail(v, now, monitoringDegraded),
		Source:     sourceLine(v),
		CheckedBy:  checkedBy(v),
		Verdict:    verdictOf(v).Text,
		ComingSoon: noSource(v),
	}

	switch measuredHow(v) {
	case howCalls:
		r.Ours = "real calls"
		if loneCalls(v) != "" && v.Reached {
			r.Ours = "that its API server answers, and " + loneCalls(v)
		}
	case howEndpoint:
		r.Ours = "endpoint checks"
	}

	r.Covers = strings.TrimSpace(coversBeside(v, r.Answer))

	if c != nil && asked != "" {
		if n := c.Named(asked); n != nil && n.Of.Slug == v.Def.Slug {
			r.Whose = namedFrom(n, v)
		}
	}

	return r
}

// ReportsNow is what is known of a service now, as one line of a list beside
// somebody's own project: "OpenAI’s status page reports a problem, since 24
// Dec 10:02 UTC". It says whose word it is, and never what it means for
// anybody else.
func ReportsNow(v *engine.Service, now time.Time, monitoringDegraded bool) string {
	name := v.Def.Name
	if monitoringDegraded {
		return name + ": our own monitoring is late, so we can’t tell right now"
	}

	line := capital(readingClause(v, name))
	if !strings.Contains(line, name) {
		line = name + ": " + line
	}

	if inc := v.Open; v.Status.Bad() && inc != nil {
		if at, known := inc.Began(); known && at.Before(now) {
			line += ", since " + at.UTC().Format("2 Jan 15:04 UTC")
		}
	}

	return line
}
