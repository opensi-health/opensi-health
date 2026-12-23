package finder

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// What it takes to be offered for the catalog, and to be offered for removal.
const (
	GoodRuns = 2              // looks that settled everything, with the same address
	Apart    = 12 * time.Hour // between the first and the last of them
	DeadRuns = 3              // failed looks in a row at a page we already read
	keepRuns = 8
	// Recent is how old a look may be and still count towards GoodRuns: two
	// runs a week apart count, one from last month does not.
	Recent = 21 * 24 * time.Hour
)

// Run is one look, as it is kept between runs.
type Run struct {
	At     time.Time `json:"at"`
	OK     bool      `json:"ok"`
	URL    string    `json:"url,omitempty"`
	Format string    `json:"format,omitempty"`
	State  string    `json:"state,omitempty"`
	Why    string    `json:"why,omitempty"`
}

// State is what is remembered between runs, by slug. Watched is the same for
// the sources that are in the catalog.
type State struct {
	Found   map[string][]Run `json:"found"`
	Watched map[string][]Run `json:"watched"`
}

// ParseState reads a kept state; nothing is an empty one.
func ParseState(b []byte) (*State, error) {
	s := &State{}
	if len(b) > 0 {
		if err := json.Unmarshal(b, s); err != nil {
			return nil, fmt.Errorf("the kept state: %w", err)
		}
	}

	if s.Found == nil {
		s.Found = map[string][]Run{}
	}

	if s.Watched == nil {
		s.Watched = map[string][]Run{}
	}

	return s, nil
}

func keep(runs []Run, r Run) []Run {
	runs = append(runs, r)
	if len(runs) > keepRuns {
		runs = runs[len(runs)-keepRuns:]
	}

	return runs
}

// Note keeps one look.
func (s *State) Note(r Result, at time.Time) {
	why := r.Review + r.Missing
	s.Found[r.Slug] = keep(s.Found[r.Slug], Run{At: at, OK: r.OK(), URL: r.URL, Format: r.Format, State: r.State, Why: why})
}

// NoteWatched keeps one look at a source we already read.
func (s *State) NoteWatched(slug string, got probe.Result, at time.Time) {
	run := Run{At: at, OK: got.Class == probe.OK && got.Official != nil}
	if run.OK {
		run.State = got.Official.State
	}

	s.Watched[slug] = keep(s.Watched[slug], run)
}

// Ready says whether the kept looks are enough to offer a company for the
// catalog, and if not, why; person is true when waiting will not settle it.
func (s *State) Ready(slug string) (ok bool, why string, person bool) {
	runs := s.Found[slug]
	if len(runs) == 0 {
		return false, "not looked at", false
	}

	last := runs[len(runs)-1]
	if !last.OK {
		return false, last.Why, true
	}

	first, good, well := last.At, 0, false

	for i := len(runs) - 1; i >= 0 && runs[i].OK && runs[i].URL == last.URL && last.At.Sub(runs[i].At) <= Recent; i-- {
		first = runs[i].At
		good++

		well = well || runs[i].State == probe.OfficialOperational || runs[i].State == probe.OfficialMaintenance
	}

	switch {
	case good < GoodRuns || last.At.Sub(first) < Apart:
		return false, "answered once; needs a second look on another run", false
	case !well:
		// A page that is never all right would show the service as broken
		// for ever: it needs narrowing to the parts that count.
		return false, "the page has said there is a problem on every look", true
	}

	return true, "", false
}

// Dead are the catalog's sources that failed the last DeadRuns looks.
func (s *State) Dead() []string {
	var out []string

	for slug, runs := range s.Watched {
		if len(runs) < DeadRuns {
			continue
		}

		dead := true
		for _, r := range runs[len(runs)-DeadRuns:] {
			dead = dead && !r.OK
		}

		if dead {
			out = append(out, slug)
		}
	}

	sort.Strings(out)

	return out
}

// Prune forgets the watched sources that the catalog no longer reads, so one
// that was taken out is not reported as failing for ever.
func (s *State) Prune(c *catalog.Catalog) {
	for slug := range s.Watched {
		if v := c.Service(slug); v == nil || v.Official == nil {
			delete(s.Watched, slug)
		}
	}
}

// Forget drops the looks at companies that are not among those looked up:
// ones now in the catalog, declined, or gone from the list.
func (s *State) Forget(looked map[string]bool) {
	for slug := range s.Found {
		if !looked[slug] {
			delete(s.Found, slug)
		}
	}
}

// Known reports what in the catalog a name or a source already is, or "".
func Known(c *catalog.Catalog, r Result) string {
	if s := c.Resolve(r.Slug); s != nil {
		return s.Slug
	}

	return ""
}

// SharedWith is the service of the catalog that already reads this source.
func SharedWith(c *catalog.Catalog, r Result) string {
	site := siteOf(r.URL)

	for _, s := range c.Services {
		if s.Official != nil && site != "" && (siteOf(s.Official.URL) == site || siteOf(s.Official.Page) == site) {
			return s.Slug
		}
	}

	return ""
}

// YAML writes one catalog entry. Every value is quoted: it comes from outside.
func YAML(r Result) string {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }

	// A platform's page is one of many products and places.
	whole := ""
	if platform(r) && readsWhole(r.Format) {
		whole = ", whole: true"
	}

	return fmt.Sprintf("- slug: %s\n  name: %s\n  short: %s\n  product: %s\n  category: %s\n  official: { format: %s, url: %s, page: %s%s }\n",
		q(r.Slug), q(r.Name.Name), q(r.Name.Name), q(r.Name.Name), r.Category, r.Format, q(r.URL), q(r.Page), whole)
}

// Check loads every ready entry together with the catalog, by the catalog's
// own rules, and hands the ones it refuses to a person.
func (r *Report) Check(files map[string][]byte, kinds map[string]bool) {
	all := map[string][]byte{}
	for k, v := range files {
		all[k] = v
	}

	ready := r.Ready
	r.Ready = nil

	for _, x := range ready {
		name := "zz-" + x.Slug
		all[name] = []byte(YAML(x))

		c, err := catalog.Parse(all, kinds)
		if err == nil {
			err = sameEnding(c, x.Slug)
		}

		if err != nil {
			delete(all, name)

			r.Person = append(r.Person, Row{x, "the catalog refuses it: " + err.Error()})

			continue
		}

		r.Ready = append(r.Ready, x)
	}
}

// sameEnding refuses a service whose ID ends like another's: an old incident
// link finds its service by the last five digits.
func sameEnding(c *catalog.Catalog, slug string) error {
	me := c.Service(slug)

	for _, s := range c.Services {
		if s != me && s.ID%100000 == me.ID%100000 {
			return fmt.Errorf("its ID ends like that of %s; use another slug", s.Slug)
		}
	}

	return nil
}
