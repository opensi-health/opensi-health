package web

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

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

// ImpactNode is one service or supplier.
type ImpactNode struct {
	Slug, Name, Status, StatusLabel string
	Floor                           int
	Count                           string // on /map
}

// ImpactRow is one link as a list shows it.
type ImpactRow struct {
	// Slug uses Upstream. Name is of the service, UpName of what it uses.
	Slug, Upstream, Name, UpName string
	Claim, Strength              string
	// The row's title is the whole relation, from the user to what it uses:
	// Before, Name, Verb, UpName, After.
	Before, Verb, After string
	// Label and URL name the end the row is about: the user (AboutUser) or
	// what it uses.
	Label, URL          string
	AboutUser           bool
	Status, StatusLabel string

	Can    bool   // the source shows only that the user can use it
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
type PastOutage struct{ Service, Date, Text, Quote, Source string }

// ImpactPage is what is said of one provider.
type ImpactPage struct {
	Slug, Name string
	Heading    string
	// The line under the heading: Lead, then what the provider's page
	// reports, quoted, then LeadAfter.
	Lead, Reports, LeadAfter string
	Long                     []LongEvent

	Named, Uses, Above []ImpactRow
	Past               []PastOutage
	// The headings of Uses and Above, which say "can" where that is all.
	UsesTitle, AboveTitle string

	Chooser []ImpactNode
	View    *Outage3D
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

	b.WriteString(r.Title())

	if r.Part != "" {
		b.WriteString(": " + r.Part)
	}

	if r.StatusLabel != "" {
		b.WriteString(" (" + r.Label + ": " + r.StatusLabel + ")")
	}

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

	if r.Statement != "" {
		b.WriteString(" “" + r.Statement + "” " + r.From + ": " + r.StatementURL)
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

// Title is the row's title as plain text.
func (r *ImpactRow) Title() string { return r.Before + r.Name + r.Verb + r.UpName + r.After }

// relation words the title of a link. It says no more than the link: a part is
// "Part of", one of several is "among others", and a source that only shows a
// link to be possible is "can". A link no file holds rests on the service's own
// notice, so it says that and no more.
func relation(c *catalog.Catalog, l engine.ImpactLink) (before, verb, after string) {
	if !l.Listed {
		return "", " says its trouble was caused by ", ""
	}

	use, send := " uses ", " sends "
	if canOnly(l) {
		use, send = " can use ", " can send "
	}

	// A gateway does not run on a model's maker: it passes requests to it.
	if def := c.Service(l.Service); def != nil && def.Category == catalog.CatGateway && l.Kind == "model-provider" {
		what := "requests"
		if model, ok := strings.CutSuffix(l.Part, " models"); ok {
			what = model + " requests"
		}

		if l.Strength != catalog.StrengthWhole {
			what = "some " + what
		}

		return "", send + what + " to ", ""
	}

	switch l.Strength {
	case catalog.StrengthPart:
		return "Part of ", use, ""
	case catalog.StrengthOneOf:
		return "", use, ", among others"
	}

	return "", use, ""
}

// canOnly says that all a link shows is that the service can use it. A
// service that named the provider as the cause did use it.
func canOnly(l engine.ImpactLink) bool { return l.CanUse && l.Claim != engine.ClaimNamed }

// usesVerb is the verb for n links of which can show only that they can.
func usesVerb(n, can int) string {
	one := n == 1

	switch {
	case can == 0 && one:
		return "uses"
	case can == 0:
		return "use"
	case can == n:
		return "can use"
	case one:
		return "uses or can use"
	}

	return "use or can use"
}

func canCount(links []engine.ImpactLink) int {
	n := 0

	for _, l := range links {
		if canOnly(l) {
			n++
		}
	}

	return n
}

func canRows(rows []ImpactRow) int {
	n := 0

	for i := range rows {
		if rows[i].Can {
			n++
		}
	}

	return n
}

// whatItUses heads the list of what one service uses.
func whatItUses(who string, n, can int) string {
	verb := "uses"

	switch {
	case can > 0 && can == n:
		verb = "can use"
	case can > 0:
		verb = "uses or can use"
	}

	return "What " + who + " " + verb
}

// floorOf is the floor of the picture a service or a supplier stands on, from
// the bottom: clouds and suppliers, models, gateways, apps and tools. No
// service stands below one it uses (TestNoLinkPointsUpTheFloors).
func floorOf(c *catalog.Catalog, slug string) int {
	def := c.Service(slug)
	// GitHub is filed under coding tools, but here it is what others run on.
	if def == nil || slug == "github" {
		return 0
	}

	// Hugging Face's product here passes requests on, to a gateway among
	// others, so it stands with the gateways.
	if slug == "huggingface" {
		return 2
	}

	switch def.Category {
	case catalog.CatInfra:
		return 0
	case catalog.CatLLM, catalog.CatInference:
		return 1
	case catalog.CatGateway:
		return 2
	}

	return 3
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
		return "For " + part
	case catalog.StrengthOneOf:
		if part != "" {
			return "For " + part
		}

		return ""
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

// oldAfter is how old the date printed on a source may be before the words of
// its link say what that date is.
const oldYears = 1

// linkWords is strengthWords, with the source's date when it is more than a
// year old. A link seen in one incident already says when.
func linkWords(l engine.ImpactLink, now time.Time) string {
	words := strengthWords(l.Strength, l.Part)
	if canOnly(l) {
		words = strings.Replace(words, "it uses", "it can use", 1)
		words = strings.Replace(words, "One part uses it", "One part can use it", 1)
	}

	at, err := time.Parse(time.DateOnly, l.Dated)
	if words == "" || l.SeenIn != "" || err != nil || !at.Before(now.AddDate(-oldYears, 0, 0)) {
		return words
	}

	return words + ", as of " + dayOrRaw(l.Dated)
}

// linkRow words one link. about is the slug of the end the row names. A
// status stands beside it only where the service's own notice names the
// provider: else a row would set one company's trouble beside another's.
func linkRow(s *engine.Snapshot, upstream string, l engine.ImpactLink, about string, now time.Time) ImpactRow {
	c := s.Catalog()
	upName := c.NameOf(upstream)

	r := ImpactRow{
		Slug: l.Service, Upstream: upstream, Name: l.ServiceName, UpName: upName, AboutUser: about == l.Service,
		Claim: string(l.Claim), Strength: l.Strength,
		Label: c.NameOf(about), URL: pageOfService(s, about),
		Words: linkWords(l, now), Region: l.Region, Quote: l.Quote, Source: l.Source,
		According: accordingTo(l, upName),
	}

	r.Before, r.Verb, r.After = relation(c, l)
	r.Can = canOnly(l)

	if l.Note != "" {
		r.Notes = []string{l.Note}
	}

	if l.Claim == engine.ClaimNamed {
		st := serviceStatus(s, about)
		r.Status, r.StatusLabel = st.Slug(), st.Label()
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

	p := ImpactPage{Slug: u.Slug, Name: u.Name}
	v := s.Linked(u.Slug)

	for _, l := range u.Links {
		r := linkRow(s, u.Slug, l, l.Service, now)

		if l.Claim == engine.ClaimNamed {
			r.Part, r.Words, r.Source, r.Quote = l.Part, "", "", ""
			p.Named = append(p.Named, r)

			continue
		}

		r.Notes = append(r.Notes, sameIncidentNote(u.Name, l)...)
		p.Uses = append(p.Uses, r)
	}

	p.Above = UsedBy(s, u.Slug, now)

	// Its "Use X" list is of the links that are not named.
	n, can := len(p.Uses), canRows(p.Uses)

	switch {
	case n > 0 && can == n:
		p.UsesTitle = "Can use "
	case can > 0:
		p.UsesTitle = "Use or can use "
	default:
		p.UsesTitle = "Use "
		if n == 1 {
			p.UsesTitle = "Uses "
		}
	}

	p.UsesTitle += u.Name
	p.AboveTitle = whatItUses(u.Name+" itself", len(p.Above), canRows(p.Above))

	p.headline(s, u, v)
	p.Past = pastOutages(s, u)

	return p, true
}

// pastNotices is the notices of outages from before our records that name a
// provider as the cause. Whether its page is offered to search engines turns
// on these, whatever is going on (affectedIndexed).
func pastNotices(s *engine.Snapshot, slug string) []PastOutage {
	var out []PastOutage

	for _, x := range s.Catalog().Past {
		if x.Uses == slug {
			out = append(out, PastOutage{Service: x.Service, Date: dayOrRaw(x.Date), Text: x.Text, Quote: x.Quote, Source: x.Source})
		}
	}

	return out
}

// noticesChecked is the newest day a provider's past notices were checked,
// never later than now, or zero when it has none.
func noticesChecked(s *engine.Snapshot, slug string, now time.Time) time.Time {
	var newest time.Time

	for _, x := range s.Catalog().Past {
		if at, err := time.Parse(time.DateOnly, x.Checked); x.Uses == slug && err == nil && at.After(newest) {
			newest = at
		}
	}

	if newest.After(now) {
		return now
	}

	return newest
}

// pastOutages is what the page quotes of them this minute: none while a
// service names the provider or the provider is in trouble.
func pastOutages(s *engine.Snapshot, u engine.Upstream) []PastOutage {
	v := s.Linked(u.Slug)
	if u.IncidentID != 0 || (v != nil && v.Status.Bad()) ||
		slices.ContainsFunc(u.Links, func(l engine.ImpactLink) bool { return l.Claim == engine.ClaimNamed }) {
		return nil
	}

	out := pastNotices(s, u.Slug)

	// A service named here and not among those that use the provider would
	// look like a mistake: say why it is not there.
	for i, x := range out {
		if !slices.ContainsFunc(u.Links, func(l engine.ImpactLink) bool { return l.Service == x.Service }) {
			out[i].Text += " It is not in the list above: we have no page that says which of its parts use " + s.Catalog().NameOf(u.Slug) + "."
		}
	}

	return out
}

// UsedBy are the rows of what one service or supplier itself uses.
func UsedBy(s *engine.Snapshot, slug string, now time.Time) []ImpactRow {
	var out []ImpactRow

	for _, up := range s.Impact() {
		for _, l := range up.Links {
			if l.Service != slug {
				continue
			}

			r := linkRow(s, up.Slug, l, up.Slug, now)
			// An unlisted link's title is already that sentence.
			if l.Claim == engine.ClaimNamed && l.Listed {
				r.Notes = append(r.Notes, s.Catalog().NameOf(slug)+" says "+up.Name+" caused its trouble.")
			}

			out = append(out, r)
		}
	}

	return out
}

// UsedHeading heads UsedBy's rows.
func UsedHeading(name string, rows []ImpactRow) string {
	return whatItUses(name+" itself", len(rows), canRows(rows))
}

// sameIncidentNote is what is noted of a link whose two ends report one
// incident on one status page.
func sameIncidentNote(upName string, l engine.ImpactLink) []string {
	if !l.SameIncident {
		return nil
	}

	return []string{"Reported in the same incident, on " + upName + "’s page."}
}

// headline is the heading and the line under it for this moment. It never
// calls a provider healthy: at most its page reports no broad incident.
func (p *ImpactPage) headline(s *engine.Snapshot, u engine.Upstream, v *engine.Service) {
	name := u.Name
	quietHeading := "What is affected when " + name + " goes down?"
	trouble := u.IncidentID != 0 || (v != nil && v.Status.Bad() && !s.MonitoringDegraded)
	unread := "We can’t read " + name + "’s status. We show what the services we track say about it."

	if v != nil {
		p.Long = longEventsOf(v)
	}

	switch n := len(p.Named); {
	case n > 0:
		// "AWS incident" is said only when the provider reports one itself.
		p.Heading = "Who names " + name + " as the cause"
		if trouble {
			p.Heading = name + " incident: who names it as the cause"
		}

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
		p.Heading = name + " incident"
		p.Lead = usedBy(u) + "No service we track names " + name + " as the cause of a problem."
		p.reported(u, v)
	case u.Supplier:
		p.Heading, p.Lead = quietHeading, unread
	default:
		p.Heading = quietHeading
		uses := len(u.Links)
		verb := usesVerb(uses, canCount(u.Links))
		p.Lead = count(uses, "1 service we track "+verb+" "+name+", by its own word or a supplier’s or partner’s. Using it does not mean it fails with it.",
			"services we track "+verb+" "+name+", by their own word or a supplier’s or partner’s. Using it does not mean they fail with it.")
		p.LeadAfter = ownReport(s, u, v)
	}
}

// usedBy is how many services use a provider, as a sentence before another,
// or "".
func usedBy(u engine.Upstream) string {
	n := len(u.Links)
	if n == 0 {
		return ""
	}

	return count(n, "1 service we track ", "services we track ") + usesVerb(n, canCount(u.Links)) + " " + u.Name + ". "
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
	case stillListed(v):
		return u.Name + "’s status page " + stillOpen + "."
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
		verb := usesVerb(len(u.Links), canCount(u.Links))
		n.Count = count(len(u.Links), "1 service "+verb+" it", "services "+verb+" it")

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
		// A name too long for the question asks the shorter one.
		title := titled("What is affected when " + u.Name + " goes down?")
		if utf8.RuneCountInString(title) > TitleGuide {
			title = titled("Who uses " + u.Name + "?")
		}

		p := w.page(title, affectedDesc(u.Name, usesVerb(max(2, len(u.Links)), canAll(u.Links))), "/affected-by/"+slug)

		view, ok := ImpactPageOf(p.S, slug, p.Now)
		if !ok {
			return "", nil, httpx.NotFound("We know of no service that uses “" + slug + "”.")
		}

		view.Chooser, _ = impactNodes(p.S)
		view.View = outage3D(p.S, p.Now)
		view.View.Start, view.View.Rest = view.Slug, &view
		p.Outage3D = true

		now, _ := p.S.ImpactOf(slug)
		p.NoIndex = !affectedIndexed(p.S, now)
		p.Nav, p.Live, p.LiveURL = "map", true, "/affected-by/"+slug
		p.crumbs(Crumb{"Map", "/map"}, Crumb{u.Name, ""})
		p.D = &view

		return "impact", p, nil
	})
}

// canAll is canCount for a description, which speaks of services in the
// plural also where there is one.
func canAll(links []engine.ImpactLink) int {
	switch n := canCount(links); {
	case n == len(links):
		return max(2, len(links))
	case n > 0:
		return 1
	}

	return 0
}

// affectedDesc is the page's description, as long as a search result shows.
func affectedDesc(name, verb string) string {
	ask := "Which AI services " + verb + " " + name + ", with a source for each."
	during := " During an incident: who names it as the cause."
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
// that names it as the cause, or zero.
func impactUpdated(s *engine.Snapshot, slug string, byService map[uint32]time.Time) time.Time {
	u, ok := s.ImpactOf(slug)
	if !ok {
		return time.Time{}
	}

	slugs := []string{u.Slug}
	for _, l := range u.Links {
		if l.Claim == engine.ClaimNamed {
			slugs = append(slugs, l.Service)
		}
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
		p := w.page(titled("Who uses whom"),
			"Which AI services use AWS, Azure, Cloudflare and other providers, with sources. Super Intelligence status by OpenSI Health.", "/map")
		p.Nav, p.Live, p.LiveURL = "map", true, "/map"
		p.crumbs(Crumb{"Map", "/map"})

		providers, _ := impactNodes(p.S)
		p.Outage3D = true
		p.D = map[string]any{"Providers": providers, "View": outage3D(p.S, p.Now)}

		return "map", p, nil
	})
}

// RunsOn is what one service runs on, for its own pages.
type RunsOn struct {
	Title string
	List  []RunsOnRow
	Named []NamedLine
}

// RunsOnRow is one provider a service uses.
type RunsOnRow struct {
	Name, URL, Status, StatusLabel, Words, Region string
	// Seen is the month an old source is of: what it says is of then.
	Seen string
	// The title is Before, User, Verb, Name, After, as ImpactRow's is.
	Before, User, Verb, After, Note string
}

// NamedLine says that a service's status page names a provider as the cause,
// in its own sentence.
type NamedLine struct{ Line, Part, Quote, Source string }

func runsOn(s *engine.Snapshot, v *engine.Service) RunsOn {
	var out RunsOn

	can := 0

	for _, u := range s.Impact() {
		for _, l := range u.Links {
			if l.Service != v.Def.Slug {
				continue
			}

			row := RunsOnRow{Name: u.Name, URL: "/affected-by/" + u.Slug, Words: linkWords(l, s.At), Region: l.Region, User: v.Def.Name, Note: l.Note}
			row.Before, row.Verb, row.After = relation(s.Catalog(), l)

			if l.SeenIn != "" {
				row.Seen = monthOf(l.SeenIn)
			}

			if l.Claim == engine.ClaimNamed {
				st := serviceStatus(s, u.Slug)
				row.Status, row.StatusLabel = st.Slug(), st.Label()
			}

			if canOnly(l) {
				can++
			}

			out.List = append(out.List, row)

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

	out.Title = whatItUses("it", len(out.List), can)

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

	return &Strip{
		Text: count(most, "1 service names "+top.Name+" as the cause of its trouble.", "services name "+top.Name+" as the cause of their trouble."),
		URL:  "/affected-by/" + top.Slug,
	}
}
