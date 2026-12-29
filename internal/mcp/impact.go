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
	// Notes are what else the text says: what past outages showed, and what
	// the list can and cannot tell.
	Notes []string `json:"notes"`
	URL   string   `json:"url,omitempty"`
}

// note says a line in the text and in the structured content.
func (o *ImpactOut) note(b *strings.Builder, line string) {
	b.WriteString(line + "\n")
	o.Notes = append(o.Notes, line)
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

	if err := args(raw, &a); err != nil {
		return toolError("get_impact takes only provider, as text: " + err.Error())
	}

	if strings.TrimSpace(a.Provider) == "" {
		return toolError("get_impact needs provider, a slug or a name such as aws")
	}

	snap := s.snapshot()

	slug := upstreamSlug(snap, a.Provider)
	if slug == "" {
		msg := "OpenSI Health does not know a provider called " + strings.TrimSpace(a.Provider) + "."
		if near := web.NearName(snap, a.Provider); near != "" {
			msg += " Did you mean " + near + "? If so, call again with that name."
		}

		return toolError(msg)
	}

	now := s.Now().UTC()
	page, listed := web.ImpactPageOf(snap, slug, now)
	name := snap.Catalog().NameOf(slug)
	out := ImpactOut{ImpactJSON: engine.ImpactJSON{Slug: slug, Name: name, Status: "no-data", Links: []engine.LinkJSON{}}, Uses: []UseOut{}, Notes: []string{}}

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

			// Where a service names the provider, the line holds how that one
			// is doing now, which the link in the data doesn't.
			if rows[i].Claim == string(engine.ClaimNamed) {
				out.Notes = append(out.Notes, title+": "+rows[i].Line())
			}
		}
	}

	if listed {
		out.Heading, out.Answer, out.URL = page.Heading, page.LeadLine(), s.BaseURL+"/affected-by/"+slug
		b.WriteString(page.Heading + "\n" + out.Answer + "\n")

		for _, l := range page.Long {
			out.note(&b, "Long-running regional event, not counted as down: "+l.Title+". "+l.Since+".")
		}

		section("Say "+name+" caused it", "", page.Named)
		section(page.UsesTitle, "", page.Uses)
		section(page.AboveTitle, "", page.Above)

		if len(page.Past) > 0 {
			b.WriteString("\nWhat past outages showed, from the providers’ own reports, before we kept records:\n")

			for _, p := range page.Past {
				line := fmt.Sprintf("%s: %s “%s” Source: %s", p.Date, p.Text, p.Quote, p.Source)
				b.WriteString("- " + line + "\n")

				out.Notes = append(out.Notes, "Before we kept records, "+line)
			}
		}
	} else {
		out.Answer = "No service we track is listed as using " + name + "."
		b.WriteString(out.Answer + "\n")

		above := web.UsedBy(snap, slug, now)
		section(web.UsedHeading(name, above), "", above)
	}

	b.WriteString("\n")
	out.note(&b, "Each link rests on words published by the company, its supplier or a partner. We never guess a cause. "+
		"Many companies don’t publish what they run on, so this list is not complete.")

	if out.URL != "" {
		b.WriteString("Page: " + out.URL + "\n")
	}

	if snap.Sample {
		out.note(&b, "This instance shows sample data, not real readings.")
	}

	return text(b.String(), out)
}
