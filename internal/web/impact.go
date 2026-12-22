package web

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Who uses whom, as the pages say it. The claims are the engine's
// (engine.Impact): this file only puts words on them. The MCP server takes
// its sentences from here too.

// impactMin is how many links a provider needs before its page is offered to
// a search engine.
const impactMin = 3

// ImpactNode is one service or supplier as a dot of the picture.
type ImpactNode struct {
	Slug, Name, Status, StatusLabel string
	Floor                           int
	Count                           string // on /map
}

// ImpactRow is one link as a list shows it.
type ImpactRow struct {
	// Slug uses Upstream. Name and Floor are of the service.
	Slug, Upstream, Name string
	Floor                int
	Claim, Strength      string
	// Label and URL name the other end, the one the row is about.
	Label, URL          string
	Status, StatusLabel string

	Part   string // beside the name of a service that named the cause
	Words  string // the strength in words
	Seen   string // "March 2025"
	Region string
	Notes  []string

	Statement, StatementURL, From string
	Quote, Source, Dated          string
	According                     string
	Incident                      string
}

// PastOutage is an outage from before our records.
type PastOutage struct{ Date, Text, Quote, Source string }

// ImpactPage is what is said of one provider.
type ImpactPage struct {
	Slug, Name string
	Heading    string
	// The line under the heading: Lead, then what the provider's page
	// reports, quoted, then LeadAfter.
	Lead, Reports, LeadAfter string
	Long                     *LongEvent

	Named, Both, Also, Quiet, Above []ImpactRow
	QuietTitle                      string
	Past                            []PastOutage

	Chooser []ImpactNode
	Picture ImpactPicture
}

// ImpactPicture is the hidden place of the picture.
type ImpactPicture struct {
	Selected string
	Dots     []ImpactNode // the dots that no link of the page's lists names
}

// LeadLine is the line under the heading as plain text.
func (p *ImpactPage) LeadLine() string {
	out := p.Lead
	if p.Reports != "" {
		out += " " + p.Name + " reports: “" + p.Reports + "”."
	}

	if p.LeadAfter != "" {
		out += " " + p.LeadAfter
	}

	return out
}

// Line is one row as plain text, with the same words as the page.
func (r *ImpactRow) Line() string {
	var b strings.Builder

	b.WriteString(r.Label)

	if r.Part != "" {
		b.WriteString(": " + r.Part)
	}

	b.WriteString(" (" + r.StatusLabel + ")")

	if r.Words != "" {
		b.WriteString(". ")

		if r.Seen != "" {
			b.WriteString("In " + r.Seen + " · ")
		}

		b.WriteString(r.Words)

		if r.Region != "" {
			b.WriteString(" (" + r.Region + ")")
		}
	}

	b.WriteString(".")

	for _, n := range r.Notes {
		b.WriteString(" " + n)
	}

	switch {
	case r.Claim == string(engine.ClaimNamed) && r.Statement != "":
		b.WriteString(" “" + r.Statement + "” " + r.From + ": " + r.StatementURL)
	case r.Statement != "":
		b.WriteString(" Its status page says: “" + r.Statement + "” " + r.StatementURL)
	}

	if r.Quote != "" {
		b.WriteString(" “" + r.Quote + "”")
	}

	if r.According != "" {
		b.WriteString(" " + r.According + ".")
	}

	if r.Source != "" {
		b.WriteString(" Source: " + r.Source)
	}

	return b.String()
}

// floorOf is the floor of the picture a service or a supplier stands on:
// clouds and suppliers at the bottom, models in the middle, the rest on top.
func floorOf(c *catalog.Catalog, slug string) int {
	def := c.Service(slug)
	if def == nil {
		return 0
	}

	switch def.Category {
	case catalog.CatInfra:
		return 0
	case catalog.CatLLM, catalog.CatGateway, catalog.CatInference:
		return 1
	}

	return 2
}

func serviceStatus(s *engine.Snapshot, slug string) status.Status {
	if v := s.Linked(slug); v != nil {
		return v.Status
	}

	return status.NoData
}

func nodeOf(s *engine.Snapshot, slug string) ImpactNode {
	st := serviceStatus(s, slug)

	return ImpactNode{Slug: slug, Name: s.Catalog().NameOf(slug), Floor: floorOf(s.Catalog(), slug), Status: st.Slug(), StatusLabel: st.Label()}
}

// pageOfService is the page a row's name links to, or "".
func pageOfService(s *engine.Snapshot, slug string) string {
	if v := s.Service(slug); present(v) {
		return "/status/" + slug
	}

	if _, ok := s.ImpactOf(slug); ok {
		return "/affected-by/" + slug
	}

	return ""
}

// strengthWords says how much of a service stands on the provider.
func strengthWords(strength, part string) string {
	switch strength {
	case catalog.StrengthWhole:
		if part != "" {
			return "The whole service runs on it: " + part
		}

		return "The whole service runs on it"
	case catalog.StrengthPart:
		return "One part uses it: " + part
	case catalog.StrengthOneOf:
		if part != "" {
			return "One of several providers it uses: " + part
		}

		return "One of several providers it uses"
	}

	return ""
}

func accordingTo(l engine.ImpactLink, upstream string) string {
	switch l.SaidBy {
	case "upstream":
		return "According to " + upstream
	case "partner":
		return "According to a partner"
	}

	return ""
}

func dayOrRaw(s string) string {
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t.Format(fullDay)
	}

	return s
}

func monthOf(seen string) string {
	if len(seen) >= 7 {
		if t, err := time.Parse("2006-01", seen[:7]); err == nil {
			return t.Format("January 2006")
		}
	}

	return seen
}

// whenAt is a time of day, with its date unless it is today's.
func whenAt(at, now time.Time) string {
	at, now = at.UTC(), now.UTC()
	if at.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return at.Format("15:04 UTC")
	}

	return at.Format(stampLayout)
}

// linkRow words one link. about is the slug of the end the row names, and
// st the status shown beside it.
func linkRow(s *engine.Snapshot, upstream string, l engine.ImpactLink, about string, now time.Time) ImpactRow {
	c := s.Catalog()
	st := serviceStatus(s, about)
	upName := c.NameOf(upstream)

	r := ImpactRow{
		Slug: l.Service, Upstream: upstream, Name: l.ServiceName, Floor: floorOf(c, l.Service),
		Claim: string(l.Claim), Strength: l.Strength,
		Label: c.NameOf(about), URL: pageOfService(s, about), Status: st.Slug(), StatusLabel: st.Label(),
		Words: strengthWords(l.Strength, l.Part), Region: l.Region, Quote: l.Quote, Source: l.Source,
		According: accordingTo(l, upName),
	}

	if l.SeenIn != "" {
		r.Seen = monthOf(l.SeenIn)
	}

	switch {
	case l.Dated != "":
		r.Dated = dayOrRaw(l.Dated)
	case l.Checked != "":
		r.Dated = "checked " + dayOrRaw(l.Checked)
	}

	if st := l.Statement; st != nil {
		r.Statement, r.StatementURL = st.Text, st.URL
		r.From = "from " + l.ServiceName + "’s status page, " + whenAt(st.At, now)
	}

	if l.IncidentID != 0 {
		r.Incident = fmt.Sprintf("/incidents/%d", l.IncidentID)
	}

	return r
}

func count(n int, one, many string) string {
	if n == 1 {
		return one
	}

	return fmt.Sprintf("%d %s", n, many)
}

// ImpactPageOf is what is said of the provider with this slug or alias. ok is
// false when nothing is linked to it. s is a public snapshot.
func ImpactPageOf(s *engine.Snapshot, slug string, now time.Time) (ImpactPage, bool) {
	u, ok := s.ImpactOf(slug)
	if !ok {
		return ImpactPage{}, false
	}

	c := s.Catalog()
	p := ImpactPage{Slug: u.Slug, Name: u.Name}
	v := s.Linked(u.Slug)

	// The services that have no trouble of their own stand under the spec's
	// heading; one that has, or that we have no status of, is not said to
	// report none.
	p.QuietTitle = "Use " + u.Name + ", no trouble reported"
	if s.MonitoringDegraded {
		p.QuietTitle = "Use " + u.Name
	}

	for _, l := range u.Links {
		r := linkRow(s, u.Slug, l, l.Service, now)

		switch {
		case l.Claim == engine.ClaimNamed:
			r.Part, r.Words, r.Source, r.Quote = l.Part, "", "", ""
			p.Named = append(p.Named, r)

			continue
		case l.Claim == engine.ClaimBoth:
			r.Notes = []string{bothStarted(l, u.Name, now)}
			p.Both = append(p.Both, r)

			continue
		case s.MonitoringDegraded:
		case l.SameIncident:
			r.Notes = []string{"Reported in the same incident, on " + u.Name + "’s page."}
			p.Also = append(p.Also, r)

			continue
		case l.IncidentID != 0:
			note := "It has an open incident."
			if !l.IncidentStartedAt.IsZero() {
				note = "It has an open incident, begun " + whenAt(l.IncidentStartedAt, now) + "."
			}

			r.Notes = []string{note}
			p.Also = append(p.Also, r)

			continue
		case serviceStatus(s, l.Service) != status.Operational:
			if serviceStatus(s, l.Service) == status.NoData {
				r.Notes = []string{"We have no status for it."}
			}

			p.Also = append(p.Also, r)

			continue
		}

		p.Quiet = append(p.Quiet, r)
	}

	// What the provider itself uses.
	for _, up := range s.Impact() {
		for _, l := range up.Links {
			if l.Service != u.Slug {
				continue
			}

			r := linkRow(s, up.Slug, l, up.Slug, now)
			if l.Claim == engine.ClaimNamed {
				r.Notes = []string{u.Name + " says " + up.Name + " caused its trouble."}
			}

			p.Above = append(p.Above, r)
		}
	}

	p.headline(s, u, v)

	if len(p.Named) == 0 && u.IncidentID == 0 && (v == nil || !v.Status.Bad()) {
		for _, x := range c.Past {
			if x.Uses == u.Slug {
				p.Past = append(p.Past, PastOutage{Date: dayOrRaw(x.Date), Text: x.Text, Quote: x.Quote, Source: x.Source})
			}
		}
	}

	return p, true
}

// bothStarted gives both starts, the one that began first first.
func bothStarted(l engine.ImpactLink, upstream string, now time.Time) string {
	own, theirs := whenAt(l.IncidentStartedAt, now), whenAt(l.UpstreamIncidentStartedAt, now)
	if l.IncidentStartedAt.Before(l.UpstreamIncidentStartedAt) {
		return l.ServiceName + "’s incident began " + own + "; " + upstream + "’s began " + theirs + "."
	}

	return upstream + "’s incident began " + theirs + "; " + l.ServiceName + "’s began " + own + "."
}

// headline is the heading and the line under it for this moment. It never
// calls a provider healthy: at most its page reports no broad incident.
func (p *ImpactPage) headline(s *engine.Snapshot, u engine.Upstream, v *engine.Service) {
	name := u.Name
	quietHeading := "What is affected when " + name + " goes down?"
	trouble := u.IncidentID != 0 || (v != nil && v.Status.Bad() && !s.MonitoringDegraded)
	unread := "We can’t read " + name + "’s status. We show what other providers say about it."

	if v != nil {
		p.Long = longEventOf(v)
	}

	switch n := len(p.Named); {
	case n > 0:
		p.Heading = name + " incident: who says it affects them"
		p.Lead = count(n, "1 service we track says "+name+" caused its trouble.", "services we track say "+name+" caused their trouble.")

		// Beside what the services say goes what the provider itself says.
		switch {
		case u.Supplier:
			p.LeadAfter = "We can’t read " + name + "’s status."
		case trouble:
			p.reported(u, v)
		default:
			p.LeadAfter = ownReport(s, u, v)
		}
	case trouble:
		p.Heading = name + " incident: who says it affects them"
		p.Lead = "Nobody we track so far."
		p.reported(u, v)
	case u.Supplier:
		p.Heading, p.Lead = quietHeading, unread
	default:
		p.Heading = quietHeading
		uses := len(u.Links)
		p.Lead = count(uses, "1 service we track uses "+name+", by its own word or a supplier’s. Using it does not mean it fails with it.",
			"services we track use "+name+", by their own word or a supplier’s. Using it does not mean they fail with it.")
		p.LeadAfter = ownReport(s, u, v)
	}
}

// reported is a provider's trouble, in its own words where it has any.
func (p *ImpactPage) reported(u engine.Upstream, v *engine.Service) {
	switch {
	case u.IncidentTitle != "":
		p.Reports = strings.TrimRight(u.IncidentTitle, ".")
	case v != nil && v.HasO && v.Official.Bad():
		p.LeadAfter = u.Name + "’s status page reports a problem."
	default:
		p.LeadAfter = "Our own checks found a problem with " + u.Name + "."
	}
}

// ownReport is what a provider with no trouble says of itself, or why that
// can't be said.
func ownReport(s *engine.Snapshot, u engine.Upstream, v *engine.Service) string {
	def := s.Catalog().Service(u.Slug)

	switch {
	case s.MonitoringDegraded:
		return "Our own checks are running late, so we can’t say how " + u.Name + " is right now."
	case def == nil || def.Official == nil || (v != nil && v.Def.Official == nil):
		return "We read no status page for " + u.Name + "."
	case v == nil || !v.HasO || v.Official != status.Operational:
		return "We can’t read " + u.Name + "’s status page right now."
	default:
		return u.Name + " reports no broad incident right now."
	}
}

// impactNodes are the providers, in catalog order, and every other service
// that a link names.
func impactNodes(s *engine.Snapshot) (providers, others []ImpactNode) {
	seen := map[string]bool{}

	for _, u := range s.Impact() {
		n := nodeOf(s, u.Slug)
		n.Count = count(len(u.Links), "1 service uses it", "services use it")

		named := 0
		for _, l := range u.Links {
			if l.Claim == engine.ClaimNamed {
				named++
			}
		}

		if named > 0 {
			n.Count += ". " + count(named, "1 says it caused its trouble", "say it caused their trouble")
		}

		if u.Supplier {
			n.StatusLabel = "We can’t read its status"
		}

		providers, seen[u.Slug] = append(providers, n), true
	}

	for _, u := range s.Impact() {
		for _, l := range u.Links {
			if !seen[l.Service] {
				others, seen[l.Service] = append(others, nodeOf(s, l.Service)), true
			}
		}
	}

	return providers, others
}

// picture fills the page's chooser and the dots no row of it names.
func (p *ImpactPage) picture(s *engine.Snapshot) {
	providers, others := impactNodes(s)
	p.Chooser = providers
	p.Picture = ImpactPicture{Selected: p.Slug, Dots: others}
}

func (w *Web) affectedBy(ctx *gofr.Context) (any, error) {
	slug := ctx.PathParam("slug")
	s := w.Engine.Snapshot().Public()

	u, ok := s.ImpactOf(slug)
	if !ok {
		return w.fail(ctx, httpx.NotFound("We know of no service that uses “"+slug+"”."))
	}

	if u.Slug != slug {
		return w.moved(ctx, "/affected-by/"+u.Slug)
	}

	return w.public(ctx, "affected|"+slug, func() (string, *Page, error) {
		p := w.page(titled("What is affected when "+u.Name+" goes down?"), affectedDesc(u.Name), "/affected-by/"+slug)

		view, ok := ImpactPageOf(p.S, slug, p.Now)
		if !ok {
			return "", nil, httpx.NotFound("We know of no service that uses “" + slug + "”.")
		}

		view.picture(p.S)

		now, _ := p.S.ImpactOf(slug)
		p.NoIndex = listedLinks(now) < impactMin
		p.Nav, p.Live, p.LiveURL = "map", true, "/affected-by/"+slug
		p.crumbs(Crumb{"Map", "/map"}, Crumb{u.Name, ""})
		p.D = &view

		return "impact", p, nil
	})
}

// affectedDesc is the page's description, as long as a search result shows.
func affectedDesc(name string) string {
	ask := "Which AI services use " + name + ", in their own words, with sources."
	during := " During an incident: who says it affects them."
	by := " Super Intelligence status by OpenSI Health."

	for _, d := range []string{ask + during + by, ask + during + " Super Intelligence status.", ask + by} {
		if len([]rune(d)) <= descMax {
			return d
		}
	}

	return ask + " Super Intelligence status."
}

func listedLinks(u engine.Upstream) int {
	n := 0

	for _, l := range u.Links {
		if l.Listed {
			n++
		}
	}

	return n
}

func (w *Web) affectedPaths(s *engine.Snapshot) []string {
	var out []string

	for _, u := range s.Impact() {
		if listedLinks(u) >= impactMin {
			out = append(out, "/affected-by/"+u.Slug)
		}
	}

	return out
}

// impactUpdated is the newest incident update of a provider or of a service
// that uses it, or zero.
func impactUpdated(s *engine.Snapshot, slug string, byService map[uint32]time.Time) time.Time {
	u, ok := s.ImpactOf(slug)
	if !ok {
		return time.Time{}
	}

	slugs := []string{u.Slug}
	for _, l := range u.Links {
		slugs = append(slugs, l.Service)
	}

	var newest time.Time

	for _, x := range slugs {
		if def := s.Catalog().Service(x); def != nil && byService[def.ID].After(newest) {
			newest = byService[def.ID]
		}
	}

	return newest
}

func (w *Web) impactMap(ctx *gofr.Context) (any, error) {
	return w.public(ctx, "map", func() (string, *Page, error) {
		p := w.page(titled("What runs on what"),
			"Which AI services use AWS, Azure, Cloudflare and other providers, with sources. Super Intelligence status by OpenSI Health.", "/map")
		p.Nav, p.Live, p.LiveURL = "map", true, "/map"
		p.crumbs(Crumb{"Map", "/map"})

		providers, others := impactNodes(p.S)
		picture := ImpactPicture{Selected: "aws", Dots: others}

		if _, ok := p.S.ImpactOf("aws"); !ok && len(providers) > 0 {
			picture.Selected = providers[0].Slug
		}

		var shown *ImpactPage
		if view, ok := ImpactPageOf(p.S, picture.Selected, p.Now); ok {
			shown = &view
		}

		p.D = map[string]any{"Providers": providers, "Picture": picture, "Shown": shown}

		return "map", p, nil
	})
}

// RunsOn is what one service runs on, for its own pages.
type RunsOn struct {
	List  []RunsOnRow
	Named []NamedLine
}

// RunsOnRow is one provider a service uses.
type RunsOnRow struct {
	Name, URL, Status, StatusLabel, Words, Region string
}

// NamedLine says that a service's status page names a provider as the cause,
// in its own sentence.
type NamedLine struct{ Line, Part, Quote, Source string }

func runsOn(s *engine.Snapshot, v *engine.Service) RunsOn {
	var out RunsOn

	for _, u := range s.Impact() {
		for _, l := range u.Links {
			if l.Service != v.Def.Slug {
				continue
			}

			st := serviceStatus(s, u.Slug)
			out.List = append(out.List, RunsOnRow{Name: u.Name, URL: "/affected-by/" + u.Slug, Status: st.Slug(), StatusLabel: st.Label(),
				Words: strengthWords(l.Strength, l.Part), Region: l.Region})

			if l.Claim == engine.ClaimNamed && l.Statement != nil {
				part := ""
				if l.Part != "" {
					part = strengthWords(l.Strength, l.Part)
				}

				out.Named = append(out.Named, NamedLine{Line: v.Def.Name + " says " + u.Name + " caused this", Part: part,
					Quote: l.Statement.Text, Source: l.Statement.URL})
			}
		}
	}

	return out
}

// Strip is the home page's one line about a named cause.
type Strip struct{ Text, URL string }

// impactStrip is about the provider the most services name, or nil when none
// is named.
func impactStrip(s *engine.Snapshot) *Strip {
	var (
		top  engine.Upstream
		most int
	)

	for _, u := range s.Impact() {
		n := 0

		for _, l := range u.Links {
			if l.Claim == engine.ClaimNamed {
				n++
			}
		}

		if n > most {
			top, most = u, n
		}
	}

	if most == 0 {
		return nil
	}

	incident := article(top.Name) + " " + top.Name + " incident"

	return &Strip{
		Text: count(most, "1 service says "+incident+" affects it.", "services say "+incident+" affects them."),
		URL:  "/affected-by/" + top.Slug,
	}
}

// article is "a" or "an" before a provider's name, as it is said aloud.
func article(name string) string {
	if slices.Contains([]string{"AWS", "AWS Bedrock", "xAI"}, name) || strings.ContainsRune("AEIOU", []rune(name + "x")[0]) {
		return "an"
	}

	return "a"
}
