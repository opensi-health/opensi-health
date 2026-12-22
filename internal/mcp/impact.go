package mcp

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/web"
)

// upstreamSlug resolves what an agent typed to a service or a supplier.
func upstreamSlug(snap *engine.Snapshot, name string) string {
	c, q := snap.Catalog(), strings.TrimSpace(name)

	for _, slug := range c.Upstreams() {
		if strings.EqualFold(slug, q) || strings.EqualFold(c.NameOf(slug), q) {
			return slug
		}
	}

	if def := c.Resolve(strings.ToLower(q)); def != nil {
		return def.Slug
	}

	if v, _ := find(snap, q); v != nil {
		return v.Def.Slug
	}

	return ""
}

// ImpactOut is get_impact's structured content.
type ImpactOut struct {
	engine.ImpactJSON
	Heading string   `json:"heading"`
	Answer  string   `json:"answer"`
	Uses    []UseOut `json:"uses"`
	URL     string   `json:"url,omitempty"`
}

// UseOut is one thing the provider itself uses.
type UseOut struct {
	Upstream string `json:"upstream"`
	engine.LinkJSON
}

func (s *Server) getImpact(raw json.RawMessage) toolResult {
	var a struct {
		Provider string `json:"provider"`
	}

	if err := args(raw, &a); err != nil || strings.TrimSpace(a.Provider) == "" {
		return toolError("get_impact needs provider, a slug or a name such as aws")
	}

	snap := s.snapshot()

	slug := upstreamSlug(snap, a.Provider)
	if slug == "" {
		return toolError("OpenSI Health does not know a provider called " + a.Provider + ".")
	}

	now := s.Now().UTC()
	page, listed := web.ImpactPageOf(snap, slug, now)
	name := snap.Catalog().NameOf(slug)
	out := ImpactOut{ImpactJSON: engine.ImpactJSON{Slug: slug, Name: name, Status: "no-data", Links: []engine.LinkJSON{}}, Uses: []UseOut{}}

	for _, u := range snap.Impact() {
		j := u.JSON()
		if u.Slug == slug {
			out.ImpactJSON = j
		}

		for _, l := range j.Links {
			if l.Service == slug {
				out.Uses = append(out.Uses, UseOut{u.Slug, l})
			}
		}
	}

	var b strings.Builder

	section := func(title, intro string, rows []web.ImpactRow) {
		if len(rows) == 0 {
			return
		}

		fmt.Fprintf(&b, "\n%s:\n", title)

		if intro != "" {
			b.WriteString(intro + "\n")
		}

		for i := range rows {
			b.WriteString("- " + rows[i].Line() + "\n")
		}
	}

	if listed {
		out.Heading, out.Answer, out.URL = page.Heading, page.LeadLine(), s.BaseURL+"/affected-by/"+slug
		b.WriteString(page.Heading + "\n" + out.Answer + "\n")

		if l := page.Long; l != nil {
			b.WriteString("Long-running regional event, not counted as down: " + l.Title + ". " + l.Since + ".\n")
		}

		section("Say "+name+" caused it", "", page.Named)
		section("Also have trouble", "They use "+name+" and have an open incident too. We haven’t found "+name+" named as the cause on their status pages.", page.Both)
		section("Also use "+name, "", page.Also)
		section(page.QuietTitle, "", page.Quiet)
		section("What "+name+" itself uses", "", page.Above)

		if len(page.Past) > 0 {
			b.WriteString("\nWhat past outages showed, from the providers’ own reports, before we kept records:\n")

			for _, p := range page.Past {
				fmt.Fprintf(&b, "- %s: %s “%s” Source: %s\n", p.Date, p.Text, p.Quote, p.Source)
			}
		}
	} else {
		b.WriteString("No service we track is listed as using " + name + ".\n")

		if len(out.Uses) > 0 {
			fmt.Fprintf(&b, "\nWhat %s itself uses:\n", name)

			for _, u := range out.Uses {
				fmt.Fprintf(&b, "- %s. “%s” Source: %s\n", snap.Catalog().NameOf(u.Upstream), u.Quote, u.Source)
			}
		}
	}

	b.WriteString("\nEach link rests on words published by the company, its supplier or a partner. We never guess a cause. " +
		"Many companies don’t publish what they run on, so this list is not complete.\n")

	if out.URL != "" {
		b.WriteString("Page: " + out.URL + "\n")
	}

	if snap.Sample {
		b.WriteString("This instance shows sample data, not real readings.\n")
	}

	return text(b.String(), out)
}
