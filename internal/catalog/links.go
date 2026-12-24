package catalog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// The files of catalog/ that are not lists of services. They are read by
// name.
const (
	LinksFile     = "links.yaml"
	SuppliersFile = "suppliers.yaml"
	PastFile      = "past.yaml"
)

// Link is one entry of links.yaml: a service uses another, or a supplier,
// by the words of one of them.
type Link struct {
	Service  string `yaml:"service"`
	Uses     string `yaml:"uses"`
	Kind     string `yaml:"kind"`     // hosting | model-provider | gateway | sign-in | cdn | data-store | other
	Strength string `yaml:"strength"` // whole | part | one-of-several
	Part     string `yaml:"part"`
	Region   string `yaml:"region"`  // only as the source states it
	SeenIn   string `yaml:"seen_in"` // the only proof is this one incident
	Source   string `yaml:"source"`
	SaidBy   string `yaml:"said_by"` // service | upstream | partner
	Dated    string `yaml:"dated"`
	Checked  string `yaml:"checked"`
	Quote    string `yaml:"quote"`
	// CanUse says that the source shows only that the service can use it,
	// not that it does: the words then say "can". Note is our own sentence
	// beside the quote, for what a reader needs to read it.
	CanUse bool   `yaml:"can"`
	Note   string `yaml:"note"`

	CheckedAt time.Time `yaml:"-"`
}

// The values of Link.Strength.
const (
	StrengthWhole = "whole"
	StrengthPart  = "part"
	StrengthOneOf = "one-of-several"
)

// kindModelProvider is the Link.Kind that is rechecked twice as often.
const kindModelProvider = "model-provider"

var linkKinds = []string{"hosting", kindModelProvider, "gateway", "sign-in", "cdn", "data-store", "other"}

// quoteMax bounds a quote, in characters.
const quoteMax = 300

// RecheckAfter is how long after Checked the link is due for another look.
func (l *Link) RecheckAfter() time.Duration {
	if l.Kind == kindModelProvider {
		return 90 * 24 * time.Hour
	}

	return 180 * 24 * time.Hour
}

// Due reports whether the link is due for a check.
func (l *Link) Due(now time.Time) bool { return now.Sub(l.CheckedAt) > l.RecheckAfter() }

// Expired reports whether the link is too old to be shown.
func (l *Link) Expired(now time.Time) bool { return now.Sub(l.CheckedAt) > 2*l.RecheckAfter() }

// Supplier is a supplier whose status we can't read.
type Supplier struct {
	Slug        string   `yaml:"slug"`
	Name        string   `yaml:"name"`
	Called      []string `yaml:"called"`
	WhyNoStatus string   `yaml:"why_no_status"`
}

// Past is an outage from before our records, in the providers' own words.
type Past struct {
	Uses    string `yaml:"uses"`
	Service string `yaml:"service"`
	Date    string `yaml:"date"`
	Text    string `yaml:"text"`
	Quote   string `yaml:"quote"`
	Source  string `yaml:"source"`
	Checked string `yaml:"checked"`
}

// Supplier looks a supplier up by slug, or gives nil.
func (c *Catalog) Supplier(slug string) *Supplier {
	for _, s := range c.Suppliers {
		if s.Slug == slug {
			return s
		}
	}

	return nil
}

// NameOf is the name of a service or a supplier, or "".
func (c *Catalog) NameOf(slug string) string {
	if s := c.bySlug[slug]; s != nil {
		return s.CallsName() // links are about the Gemini API, not the app
	}

	if s := c.Supplier(slug); s != nil {
		return s.Name
	}

	return ""
}

// CalledNames are the names a vendor may use for a service or a supplier in
// an incident: its `called` list, else its name.
func (c *Catalog) CalledNames(slug string) []string {
	var called []string

	if s := c.bySlug[slug]; s != nil {
		called = s.Called
	} else if s := c.Supplier(slug); s != nil {
		called = s.Called
	}

	if len(called) > 0 {
		return called
	}

	if name := c.NameOf(slug); name != "" {
		return []string{name}
	}

	return nil
}

// Upstreams are the slugs of every service and supplier, in catalog order.
func (c *Catalog) Upstreams() []string {
	out := make([]string, 0, len(c.Services)+len(c.Suppliers))

	for _, s := range c.Services {
		out = append(out, s.Slug)
	}

	for _, s := range c.Suppliers {
		out = append(out, s.Slug)
	}

	return out
}

// strictList reads a YAML list, refusing a field it does not know.
func strictList[T any](raw []byte) ([]*T, error) {
	var out []*T

	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)

	if err := dec.Decode(&out); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}

	return out, nil
}

// addLinks reads and checks suppliers.yaml, links.yaml and past.yaml against
// the services already read.
func (c *Catalog) addLinks(files map[string][]byte) []error {
	var errs []error

	fail := func(file, format string, args ...any) {
		errs = append(errs, fmt.Errorf(file+": "+format, args...))
	}

	suppliers, err := strictList[Supplier](files[SuppliersFile])
	if err != nil {
		fail(SuppliersFile, "%w", err)
	}

	for _, s := range suppliers {
		switch {
		case !validSlug(s.Slug) || s.Name == "":
			fail(SuppliersFile, "a supplier needs a slug and a name: %q", s.Slug)
		case c.taken(s.Slug) || c.Supplier(s.Slug) != nil:
			fail(SuppliersFile, "%s: duplicate slug or alias", s.Slug)
		default:
			c.Suppliers = append(c.Suppliers, s)
		}
	}

	calledBy := map[string]string{}

	for _, slug := range c.Upstreams() {
		for _, name := range c.CalledNames(slug) {
			key := strings.ToLower(strings.TrimSpace(name))
			if key == "" {
				fail("catalog", "%s: a called name is empty", slug)
			} else if other, ok := calledBy[key]; ok && other != slug {
				fail("catalog", "%s: called %q is also a name of %s", slug, name, other)
			}

			calledBy[key] = slug
		}
	}

	known := func(slug string) bool { return c.bySlug[slug] != nil || c.Supplier(slug) != nil }

	links, err := strictList[Link](files[LinksFile])
	if err != nil {
		fail(LinksFile, "%w", err)
	}

	seen := map[[2]string]bool{}

	for _, l := range links {
		bad := func(format string, args ...any) {
			fail(LinksFile, "%s uses %s: "+format, append([]any{l.Service, l.Uses}, args...)...)
		}

		if c.bySlug[l.Service] == nil {
			bad("unknown service %q", l.Service)
		}

		if !known(l.Uses) {
			bad("unknown upstream %q", l.Uses)
		}

		if l.Service == l.Uses {
			bad("a service cannot use itself")
		}

		pair := [2]string{l.Service, l.Uses}
		if seen[pair] {
			bad("the same pair is listed twice")
		}

		seen[pair] = true

		if !slices.Contains(linkKinds, l.Kind) {
			bad("unknown kind %q", l.Kind)
		}

		switch l.Strength {
		case StrengthWhole, StrengthOneOf:
		case StrengthPart:
			if strings.TrimSpace(l.Part) == "" {
				bad("strength part needs a part")
			}
		default:
			bad("unknown strength %q", l.Strength)
		}

		if n := utf8.RuneCountInString(l.Quote); strings.TrimSpace(l.Quote) == "" || n > quoteMax {
			bad("the quote must be 1 to %d characters, not %d", quoteMax, n)
		}

		if !strings.HasPrefix(l.Source, "https://") || checkURL(l.Source) != nil {
			bad("the source must be an https address")
		}

		at, err := time.Parse(time.DateOnly, l.Checked)
		if err != nil {
			bad("it needs a checked date (2006-01-02)")
		}

		l.CheckedAt = at
		c.Links = append(c.Links, l)
	}

	past, err := strictList[Past](files[PastFile])
	if err != nil {
		fail(PastFile, "%w", err)
	}

	for _, p := range past {
		if c.bySlug[p.Service] == nil {
			fail(PastFile, "unknown service %q", p.Service)
		}

		if !known(p.Uses) {
			fail(PastFile, "unknown upstream %q", p.Uses)
		}

		if p.Quote == "" || !strings.HasPrefix(p.Source, "https://") {
			fail(PastFile, "%s: it needs a quote and an https source", p.Service)
		}

		c.Past = append(c.Past, p)
	}

	return errs
}
