package engine

import (
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/cause"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// matcher is the cause rule with the names of the providers that others use
// (links.yaml), of the suppliers and of every service with a called list. The
// rest are left out: names such as Continue and Amp are everyday words, and
// nothing says that anyone runs on them. e.mu held.
func (e *Engine) matcher(c *catalog.Catalog) *cause.Matcher {
	if e.causesOf == c {
		return e.causes
	}

	var names []cause.Name

	used := map[string]bool{}
	for _, l := range c.Links {
		used[l.Uses] = true
	}

	for _, slug := range c.Upstreams() {
		if s := c.Resolve(slug); !used[slug] && s != nil && len(s.Called) == 0 {
			continue
		}

		for _, n := range c.CalledNames(slug) {
			names = append(names, cause.Name{Slug: slug, Name: n})
		}
	}

	e.causes, e.causesOf = cause.New(names), c

	return e.causes
}

// remarks is what a page's words about one incident say of other providers:
// its title, dated by the incident's start, and then each update, oldest
// first. e.mu held.
func (e *Engine) remarks(c *catalog.Catalog, s *catalog.Service, title string, started time.Time, words probe.Words) []incident.Remark {
	m := e.matcher(c)

	texts := make([]probe.Said, 0, len(words.Updates)+1)
	texts = append(texts, probe.Said{At: started, Text: title})
	texts = append(texts, words.Updates...)

	var (
		out   []incident.Remark
		named string // the provider the words named last
	)

	for _, t := range texts {
		link := t.URL
		if link == "" {
			link = s.OfficialPage()
		}

		add := func(kind incident.RemarkKind, slug, sentence string) {
			out = append(out, incident.Remark{Kind: kind, Upstream: slug, Name: c.NameOf(slug), Sentence: cause.Cut(sentence), URL: link, At: t.At})
		}

		found := m.Find(t.Text, s.Slug)
		mentions := m.Mentions(t.Text, s.Slug)

		for _, x := range mentions {
			if denial := m.Denies(t.Text, x.Slug); denial != "" {
				add(incident.RemarkDenial, x.Slug, denial)
			}
		}

		if found.Slug != "" {
			named = found.Slug
			add(incident.RemarkCause, found.Slug, found.Sentence)
		} else if back := m.TakesBack(t.Text, named); back != "" {
			add(incident.RemarkTakenBack, "", back)
		}

		for _, x := range mentions {
			if x.Slug != found.Slug {
				add(incident.RemarkMention, x.Slug, x.Sentence)
			}
		}
	}

	return out
}

// HideCause takes the cause off an incident on every page, on an operator's
// word, and returns the incident for the caller to save. The provider's later
// words do not bring it back.
func (e *Engine) HideCause(id uint64) (incident.Incident, bool) {
	// Not while a step is applying a reading: its events would carry the
	// cause as it was.
	e.stepping.Lock()
	defer e.stepping.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()

	for i, old := range e.incidents {
		if old.ID != id {
			continue
		}

		inc := *old
		if !inc.HideCause() {
			return incident.Incident{}, false
		}

		// The manager holds the live copy of an open one.
		if live, ok := e.o.Incidents.HideCause(id); ok {
			inc = live
		}

		e.incidents[i] = &inc
		e.slowAt = time.Time{}

		return inc, true
	}

	return incident.Incident{}, false
}
