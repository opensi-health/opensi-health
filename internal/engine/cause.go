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
	e.heard, e.heardLast = nil, nil // what other names said

	return e.causes
}

// heardKey is a text of a status page, and whose page it is.
type heardKey struct{ self, text string }

// heard is what the cause rule says of one text.
type heard struct {
	found    cause.Match
	mentions []cause.Match
	denials  []string // of each mention, "" for none
	back     string
}

// hear reads a text by the cause rule. A page's words are the same from one
// minute to the next, and an incident's are read for as long as the page
// lists it, so a text that the last step read is not read again. e.mu held.
func (e *Engine) hear(m *cause.Matcher, text, self string) heard {
	k := heardKey{self: self, text: text}

	h, ok := e.heard[k]
	if !ok {
		h, ok = e.heardLast[k]
	}

	if !ok {
		h = heard{found: m.Find(text, self), mentions: m.Mentions(text, self)}

		for _, x := range h.mentions {
			h.denials = append(h.denials, m.Denies(text, x.Slug))
		}

		if h.found.Slug == "" {
			h.back = cause.TakesBack(text)
		}
	}

	if e.heard == nil {
		e.heard = map[heardKey]heard{}
	}

	e.heard[k] = h

	return h
}

// remarks is what a page's words about one incident say of other providers:
// its title, dated by the incident's start, and then each update, oldest
// first. e.mu held.
func (e *Engine) remarks(c *catalog.Catalog, s *catalog.Service, title string, started time.Time, words probe.Words) []incident.Remark {
	m := e.matcher(c)

	texts := make([]probe.Said, 0, len(words.Updates)+1)
	texts = append(texts, probe.Said{At: started, Text: title})
	texts = append(texts, words.Updates...)

	var out []incident.Remark

	for _, t := range texts {
		link := t.URL
		if link == "" {
			link = s.OfficialPage()
		}

		add := func(kind incident.RemarkKind, slug, sentence string) {
			out = append(out, incident.Remark{Kind: kind, Upstream: slug, Name: c.NameOf(slug), Sentence: cause.Cut(sentence), URL: link, At: t.At})
		}

		h := e.hear(m, t.Text, s.Slug)

		for i, x := range h.mentions {
			if h.denials[i] != "" {
				add(incident.RemarkDenial, x.Slug, h.denials[i])
			}
		}

		if h.found.Slug != "" {
			add(incident.RemarkCause, h.found.Slug, h.found.Sentence)
		} else if h.back != "" {
			add(incident.RemarkTakenBack, "", h.back)
		}

		for _, x := range h.mentions {
			if x.Slug != h.found.Slug {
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
