package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/web"
)

// tool is one entry of tools/list.
type tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations annotations    `json:"annotations"`
	// Security says whether a tool needs a sign-in, for apps that read it
	// from the list. Claude learns it from our 401.
	Security []map[string]any `json:"securitySchemes,omitempty"`
	// Meta repeats it, for apps whose reader drops fields it doesn't know.
	Meta map[string]any `json:"_meta,omitempty"`
}

// annotations tell a client what a tool may do. The ones in tools only read
// our own data, and say so; those of a person's own projects are in mine.go.
type annotations struct {
	Title           string `json:"title"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

func reads(title string) annotations {
	return annotations{Title: title, ReadOnlyHint: true, IdempotentHint: true}
}

// The incident window: the snapshot keeps open incidents and those of the
// last 90 days.
const (
	defaultSince  = 7 * 24 * time.Hour
	keptFor       = 90 * 24 * time.Hour
	defaultLimit  = 10
	maxLimit      = 50
	categoryParam = "category"
)

var tools = []tool{
	{
		Name:  "list_services",
		Title: "List services and their status",
		Description: "Every model API, gateway, inference platform and app OpenSI Health watches, each with its status right now " +
			"and where that status comes from (official status page, our own checks, or both). " +
			"A row with only a name, a status and a link is one whose official status page reports no problem. " +
			"Set problems_only to see only what is degraded or down. The whole list is long: for one service call get_status, which takes a name.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"problems_only": map[string]any{"type": "boolean", "description": "Only services that are degraded or have an outage."},
				categoryParam:   map[string]any{"type": "string", "enum": categories(), "description": categoryWords()},
			},
			"additionalProperties": false,
		},
		Annotations: reads("List services and their status"),
	},
	{
		Name:  "get_status",
		Title: "Is this service down?",
		Description: "Is a service down right now? Give its slug or name, for example anthropic, claude, openai, chatgpt, openrouter or cursor. " +
			"Returns the answer, what the official status page says, what our own checks found, whether the two agree, " +
			"and any open incident (its severity is its worst level). Call this before blaming your own code for a provider error.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service": map[string]any{"type": "string", "description": "A slug from list_services, or a name such as Claude or OpenRouter."},
			},
			"required":             []string{"service"},
			"additionalProperties": false,
		},
		Annotations: reads("Is this service down?"),
	},
	{
		Name:  "get_incidents",
		Title: "Recent incidents",
		Description: "Outages and slowdowns, the latest start first: open ones and those first seen since a time, up to 90 days back. " +
			"Each says when it started and ended and whether it came from the official status page or from our own checks. " +
			"Of an incident, severity is its worst level. level is how the pages say it: the level now while it is open " +
			"and shows a problem, else its worst, or that the provider marks it minor.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service": map[string]any{"type": "string", "description": "Only this service (slug or name). Leave out for all."},
				"since":   map[string]any{"type": "string", "description": "RFC 3339 time or YYYY-MM-DD. Default: 7 days ago. At most 90 days back."},
				"limit":   map[string]any{"type": "integer", "minimum": 1, "maximum": maxLimit, "description": "At most this many (default 10)."},
			},
			"additionalProperties": false,
		},
		Annotations: reads("Recent incidents"),
	},
	{
		Name:  "get_impact",
		Title: "Who uses a provider",
		Description: "Which services use or can use a provider, such as aws, cloudflare or anthropic, each by a published quote with its source, " +
			"and which of them say on their own status page that the provider caused a problem of theirs now. " +
			"Using a provider does not mean a service fails with it: call get_status for how one is doing.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"provider": map[string]any{"type": "string", "description": "A slug or a name, such as aws or Cloudflare."},
			},
			"required":             []string{"provider"},
			"additionalProperties": false,
		},
		Annotations: reads("Who uses a provider"),
	},
}

var handlers = map[string]func(*Server, json.RawMessage) toolResult{
	"list_services": (*Server).listServices,
	"get_status":    (*Server).getStatus,
	"get_incidents": (*Server).getIncidents,
	"get_impact":    (*Server).getImpact,
}

// categoryWords says what each category holds, in the words of the site.
func categoryWords() string {
	out := make([]string, 0, len(catalog.Categories))
	for _, c := range catalog.Categories {
		out = append(out, string(c)+" ("+c.Plural()+")")
	}

	return "Only services of this kind: " + strings.Join(out, ", ") + "."
}

func categories() []string {
	out := make([]string, 0, len(catalog.Categories))
	for _, c := range catalog.Categories {
		out = append(out, string(c))
	}

	return out
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// toolResult is the result of tools/call: text for any client, and the same
// facts as structured content for a client that reads it.
type toolResult struct {
	Content    []content `json:"content"`
	Structured any       `json:"structuredContent,omitempty"`
	IsError    bool      `json:"isError,omitempty"`
	Meta       any       `json:"_meta,omitempty"`
}

func text(t string, structured any) toolResult {
	return toolResult{Content: []content{{"text", t}}, Structured: structured}
}

// answerKey is where structured content carries what the text says in
// sentences. Some apps, Claude among them, show the model the structured
// content alone: what is said only in the text is said to nobody there.
const answerKey = "answer"

// told is a short answer whose whole text is in the structured content too.
func told(t string, data map[string]any) toolResult {
	data[answerKey] = strings.TrimSpace(t)

	return text(t, data)
}

// toolError is an error the agent reads and can act on; it is not a protocol
// error.
func toolError(msg string) toolResult {
	return toolResult{Content: []content{{"text", msg}}, IsError: true}
}

func args(raw json.RawMessage, into any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}

	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()

	err := dec.Decode(into)
	if err != nil {
		if _, field, ok := strings.Cut(err.Error(), "unknown field "); ok {
			return errors.New("there is no " + field)
		}
	}

	return err
}

// Signal is one signal of a service in structured content.
type Signal struct {
	Status    string     `json:"status"`
	Detail    string     `json:"detail,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
}

// ServiceOut is a service as the tools return it.
type ServiceOut struct {
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Status   string `json:"status"`
	Answer   string `json:"answer"`
	// Source is where Status comes from, in the pages' words.
	Source string `json:"source"`
	// Official is what the provider's own status page says.
	Official *Signal `json:"official_status_page,omitempty"`
	// Ours is what our own checks found; its Detail says whether they are
	// endpoint checks or real calls.
	Ours   *Signal `json:"our_checks,omitempty"`
	Detail string  `json:"detail,omitempty"`
	// Covers says what the official page reports on, when that is not
	// exactly the service and Answer has not said it.
	Covers      string       `json:"covers,omitempty"`
	Verdict     string       `json:"verdict,omitempty"`
	CheckedBy   string       `json:"checked_by,omitempty"`
	Whose       string       `json:"whose,omitempty"`
	OfficialURL string       `json:"official_page_url,omitempty"`
	Open        *IncidentOut `json:"open_incident,omitempty"`
	// LongRunning is the open long-running regional event: not counted in
	// Status.
	LongRunning *IncidentOut `json:"long_running_event,omitempty"`
	// LongRunningAll is the open ones we follow when there is more than one.
	LongRunningAll []IncidentOut `json:"long_running_events,omitempty"`
	URL            string        `json:"url"`
	Sample         bool          `json:"sample_data,omitempty"`
	// Read says when the reading behind the answer was taken, in the list.
	Read string `json:"read,omitempty"`
}

// IncidentOut is an incident as the tools return it.
type IncidentOut struct {
	ID       uint64 `json:"id"`
	Service  string `json:"service"`
	Name     string `json:"name"`
	Severity string `json:"severity"`
	// Level is the level in words, as the pages say it.
	Level string `json:"level"`
	// SeverityNow is the level now of an open incident; Severity is its worst.
	SeverityNow string `json:"severity_now,omitempty"`
	// Recovering marks an open incident that shows no problem now: it has no
	// level then.
	Recovering bool `json:"recovering,omitempty"`
	// VendorMinor marks an incident the provider itself marks minor.
	VendorMinor bool `json:"vendor_minor,omitempty"`
	Open        bool `json:"open"`
	// StartedAt is the provider's start of an incident that was already open
	// when we started watching (or of a long-running event), when it gives
	// one. FirstSeenAt is always our own first reading of it.
	StartedAt   time.Time  `json:"started_at"`
	FirstSeenAt time.Time  `json:"first_seen_at"`
	AlreadyOpen bool       `json:"already_open"`
	LongRunning bool       `json:"long_running,omitempty"`
	LongRegions string     `json:"long_regions,omitempty"`
	ResolvedAt  *time.Time `json:"resolved_at,omitempty"`
	// From is "official status page" for an incident we learned of from the
	// provider's page, "our checks" for one our checks found first.
	From        string `json:"from"`
	LeadMinutes int    `json:"lead_minutes,omitempty"`
	Summary     string `json:"summary"`
	URL         string `json:"url"`
	Sample      bool   `json:"sample_data,omitempty"`
}

func ptr[T any](v T) *T { return &v }

func (s *Server) snapshot() *engine.Snapshot { return s.Engine.Snapshot().Public() }

// find resolves what an agent typed: a slug, an alias, an app's name, or the
// service's name in any case.
func find(snap *engine.Snapshot, name string) (*engine.Service, string) {
	q := strings.TrimSpace(name)
	key := strings.Join(strings.Fields(strings.ToLower(q)), "-")

	// An app is asked about by its address too: "claude.ai" is claude-ai.
	for _, k := range []string{q, key, strings.ReplaceAll(key, ".", "-")} {
		if v := snap.Service(k); v != nil {
			return v, k
		}
	}

	for _, v := range snap.Services {
		// Found by its name: no other address was asked about.
		if strings.EqualFold(v.Def.Name, q) || strings.EqualFold(v.Def.ShortName(), q) {
			return v, ""
		}

		for _, n := range v.Def.Also {
			if strings.EqualFold(n.Name, q) {
				return v, n.Slug
			}
		}
	}

	return nil, ""
}

// catalogued is a service we know by this name and hold nothing of, such as in
// the first minute after a start.
func catalogued(snap *engine.Snapshot, name string) *catalog.Service {
	c, q := snap.Catalog(), strings.TrimSpace(name)
	if c == nil {
		return nil
	}

	if def := c.Resolve(strings.ToLower(q)); def != nil {
		return def
	}

	for _, def := range c.Services {
		if strings.EqualFold(def.Name, q) || strings.EqualFold(def.ShortName(), q) {
			return def
		}
	}

	return nil
}

// notWatched answers a name we do not know. A likely slip of the keys is
// offered, never answered for: the status of another service would be wrong.
func notWatched(snap *engine.Snapshot, name string) toolResult {
	msg := "OpenSI Health does not watch a service called " + strings.TrimSpace(name)

	if def := catalogued(snap, name); def != nil {
		return toolError("OpenSI Health has no reading of " + def.Name + " yet, so it can’t say how it is doing.")
	}

	if near := web.NearName(snap, name); near != "" {
		return toolError(msg + ". Did you mean " + near + "? If so, call again with that name.")
	}

	return toolError(msg + ", so it can’t say how it is doing. list_services has every service it watches.")
}

// quiet is a service of the list with nothing to say but that its official
// page reports no problem. The list says that once for all of them.
type quiet struct {
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Status   string `json:"status"`
	URL      string `json:"url"`
}

// row is a service in the list's structured content: in full unless its answer
// is the plain one. Whatever an answer adds, such as the one region or the one
// product the page is about, keeps the row full, and so does an open incident.
func row(snap *engine.Snapshot, v *engine.Service, o ServiceOut) any {
	if v.Status == status.Operational && v.Source == engine.SourceOfficial && web.NothingElse(snap, v) && o.Covers == "" && o.LongRunning == nil &&
		o.Answer == o.Name+"’s status page reports no problem" {
		return quiet{o.Slug, o.Name, o.Category, o.Status, o.URL}
	}

	return o
}

func (s *Server) serviceOut(snap *engine.Snapshot, v *engine.Service, asked string, full bool) ServiceOut {
	now := s.Now().UTC()
	r := web.ReadingOf(snap.Catalog(), v, asked, now, snap.MonitoringDegraded)

	out := ServiceOut{
		Slug: v.Def.Slug, Name: v.Def.Name, Category: string(v.Def.Category), Status: v.Status.Slug(),
		Answer: r.Answer, Source: r.Source, URL: s.BaseURL + "/status/" + v.Def.Slug, Sample: v.Sample, Covers: r.Covers,
	}

	// The address asked about a product the official page leaves out: nothing
	// of the service's is said of it.
	if r.Unseen {
		return ServiceOut{
			Slug: v.Def.Slug, Name: r.Name, Category: string(v.Def.Category), Status: r.Status.Slug(),
			Answer: r.Answer, Detail: r.Detail, URL: s.BaseURL + "/is-" + asked + "-down", OfficialURL: v.Def.OfficialPage(),
		}
	}

	if asked != "" {
		out.Name, out.Status = r.Name, r.Status.Slug()
	}

	v = web.Asked(v, asked)

	if v.LongRunning != nil {
		out.LongRunning = ptr(s.incidentOut(snap, v.LongRunning, now))
	}

	if len(v.LongEvents) > 1 {
		for _, inc := range v.LongEvents {
			out.LongRunningAll = append(out.LongRunningAll, s.incidentOut(snap, inc, now))
		}
	}

	// A page may show no problem while its incident is still open.
	if v.Open != nil {
		out.Open = ptr(s.incidentOut(snap, v.Open, now))
	}

	// Of a service that is coming soon there is no source to name.
	if !r.ComingSoon {
		out.CheckedBy = r.CheckedBy
	}

	if !full {
		return out
	}

	out.Detail, out.Verdict, out.Whose = r.Detail, r.Verdict, r.Whose
	out.OfficialURL = v.Def.OfficialPage()

	if v.HasO {
		out.Official = &Signal{Status: v.Official.Slug(), Detail: v.OfficialDetail()}
		if !v.OfficialAt.IsZero() {
			out.Official.CheckedAt = ptr(v.OfficialAt)
		}
	}

	if r.Ours != "" {
		out.Ours = &Signal{Status: v.Measured.Slug(), Detail: r.Ours}
		if v.MeasuredVia != "" {
			out.Ours.Detail += " through " + v.MeasuredVia
		}

		if !v.MeasuredAt.IsZero() {
			out.Ours.CheckedAt = ptr(v.MeasuredAt)
		}
	}

	return out
}

func (s *Server) incidentOut(snap *engine.Snapshot, inc *incident.Incident, now time.Time) IncidentOut {
	started, known := inc.Began()
	if !known {
		started = inc.StartedAt
	}

	out := IncidentOut{
		FirstSeenAt: inc.StartedAt, AlreadyOpen: inc.Detail.AlreadyOpen,
		LongRunning: inc.Detail.LongRunning, LongRegions: inc.Detail.LongRegions,
		ID: inc.ID, Service: inc.Service, Name: inc.ServiceName, Severity: inc.Severity.Slug(), Level: inc.LevelWord(), Open: inc.Open(), VendorMinor: inc.Minor(),
		StartedAt: started, From: "our checks", Summary: web.Summary(inc, now),
		URL: fmt.Sprintf("%s/incidents/%d", s.BaseURL, inc.ID), Sample: inc.Detail.Sample,
	}

	if out.Name == "" {
		if def := snap.Catalog().Resolve(inc.Service); def != nil {
			out.Name = def.Name
		}
	}

	out.Recovering = inc.Recovering()

	if level, ok := inc.LevelNow(); ok {
		out.SeverityNow = level.Slug()
	}

	if !inc.Open() {
		out.ResolvedAt = ptr(inc.Ended())
	}

	if inc.FromOfficial() {
		out.From = "official status page"
	} else if m := web.LeadMinutes(inc); m > 0 {
		out.LeadMinutes = m
	}

	return out
}

func (s *Server) listServices(raw json.RawMessage) toolResult {
	var a struct {
		ProblemsOnly bool   `json:"problems_only"`
		Category     string `json:"category"`
	}

	if err := args(raw, &a); err != nil {
		return toolError("list_services takes problems_only (true or false) and category: " + err.Error())
	}

	if a.Category != "" && !known(a.Category) {
		return toolError("unknown category " + a.Category + "; use one of " + strings.Join(categories(), ", "))
	}

	snap := s.snapshot()

	var (
		b      strings.Builder
		list   = []any{}
		plain  int
		bad, n int
	)

	for _, v := range snap.Services {
		if !web.Listed(v) || (a.Category != "" && string(v.Def.Category) != a.Category) {
			continue
		}

		n++

		if v.Status.Bad() {
			bad++
		}

		if a.ProblemsOnly && !v.Status.Bad() {
			continue
		}

		o := s.serviceOut(snap, v, "", false)
		o.Read = web.ReadAt(v)
		r := row(snap, v, o)
		list = append(list, r)

		if _, ok := r.(quiet); ok {
			plain++
		}

		also := ""
		if v.LongRunning != nil {
			also = " Also a long-running regional event, not counted as down."
		}

		read := o.Read
		if read != "" {
			read = " (" + read + ")"
		}

		covers := o.Covers
		if covers != "" {
			covers = " " + covers
		}

		fmt.Fprintf(&b, "- %s (%s): %s%s.%s Source: %s.%s\n", o.Name, o.Slug, o.Answer, read, covers, o.CheckedBy, also)
	}

	verb := "have"
	if bad == 1 {
		verb = "has"
	}

	// A long-running regional event is not counted as down: while one is open,
	// what is said of every service is that none has a wide problem.
	wide := ""
	if bad == 0 && slices.ContainsFunc(snap.Services, func(v *engine.Service) bool {
		return v.LongRunning != nil && (a.Category == "" || string(v.Def.Category) == a.Category)
	}) {
		wide = "wide "
	}

	// Asked for one category, the count is of that category and says so.
	under := ""
	if a.Category != "" {
		under = " under “" + catalog.Category(a.Category).Plural() + "”"
	}

	unread := web.UnreadIn(snap, catalog.Category(a.Category))

	head := fmt.Sprintf("%d of the %d services OpenSI Health watches%s %s a %sproblem right now.", bad, n, under, verb, wide)

	switch {
	case snap.MonitoringDegraded:
		head = "Our own monitoring is running late, so we can’t tell right now. The official status pages still say what they say."
	case a.ProblemsOnly && bad == 0:
		head = "No service OpenSI Health watches" + under + " has a " + wide + "problem right now."
		if unread > 0 {
			head = "No " + wide + "problem in what we could read" + under + "."
		}
	}

	if unread > 0 && !snap.MonitoringDegraded {
		head += fmt.Sprintf(" We couldn’t read %s.", web.Count(unread, "status page", "status pages"))
	}

	if snap.Sample {
		head += " This instance shows sample data, not real readings."
	}

	says := head
	if plain > 0 {
		says += " Where a row has only a name, a status and a link, its official status page reports no problem; get_status says when we read it."
	}

	return text(head+"\n\n"+b.String(), map[string]any{
		answerKey: says, "watched": n, "generated_at": snap.At, "monitoring_degraded": snap.MonitoringDegraded, "sample_data": snap.Sample,
		"with_problems": bad, "services": list,
	})
}

func known(c string) bool {
	for _, k := range catalog.Categories {
		if string(k) == c {
			return true
		}
	}

	return false
}

func (s *Server) getStatus(raw json.RawMessage) toolResult {
	var a struct {
		Service string `json:"service"`
	}

	if err := args(raw, &a); err != nil {
		return toolError("get_status takes only service, as text: " + err.Error())
	}

	if strings.TrimSpace(a.Service) == "" {
		return toolError("get_status needs service, a slug from list_services or a name such as Claude")
	}

	snap := s.snapshot()

	v, asked := find(snap, a.Service)
	if v == nil {
		return notWatched(snap, a.Service)
	}

	o := s.serviceOut(snap, v, asked, true)
	v = web.Asked(v, asked)
	now := s.Now().UTC()

	var b strings.Builder

	b.WriteString(o.Answer + ".\n")

	if o.Whose != "" {
		b.WriteString(o.Whose + "\n")
	}

	if o.Detail != "" {
		b.WriteString(o.Detail + "\n")
	}

	if o.Covers != "" && !strings.Contains(o.Detail, o.Covers) {
		b.WriteString(o.Covers + "\n")
	}

	b.WriteString("\n")

	if o.CheckedBy != "" {
		b.WriteString("Where this comes from: " + o.CheckedBy + ".\n")
	}

	if o.Official != nil {
		line := "Official status page: " + v.Official.Label()

		switch {
		// Our word for a problem is never given as the page's (I108).
		case v.Official.Bad() && v.PageTitle() != "":
			line = "Official status page: “" + v.PageTitle() + "”, shown here as " + v.Official.Label()
		case v.Official.Bad():
			line = "Official status page: a problem, shown here as " + v.Official.Label()
		case o.Official.Detail != "":
			line += " (" + o.Official.Detail + ")"
		}

		if o.Official.CheckedAt != nil {
			line += ", read " + web.Ago(*o.Official.CheckedAt, now)
		}

		b.WriteString(line + ".\n")
	}

	if o.Ours != nil {
		line := "Our own checks (" + o.Ours.Detail + "): " + v.Measured.Label()
		if o.Ours.CheckedAt != nil {
			line += ", last " + web.Ago(*o.Ours.CheckedAt, now)
		}

		b.WriteString(line + ".\n")
	}

	if o.Verdict != "" {
		b.WriteString(o.Verdict + "\n")
	}

	if o.Open != nil {
		b.WriteString("\nOpen incident: " + o.Open.Summary + " " + o.Open.URL + "\n")
	}

	events := v.LongEvents
	if len(events) == 0 && v.LongRunning != nil {
		events = []*incident.Incident{v.LongRunning}
	}

	// Each long-running event by its own title and start.
	for _, l := range events {
		title := l.Detail.OfficialTitle
		if title == "" {
			title = v.LongRunningMsg
		}

		since := "already open when we started watching on " + l.StartedAt.UTC().Format("2006-01-02")
		if at, known := l.Began(); known {
			since = "open since " + at.UTC().Format("2006-01-02")
		}

		fmt.Fprintf(&b, "\nLong-running regional event, not counted as down: %s, %s. %s\n", title, since, s.incidentOut(snap, l, now).URL)
	}

	b.WriteString("\nPage: " + o.URL + "\n")

	if o.OfficialURL != "" {
		b.WriteString("Official status page address: " + o.OfficialURL + "\n")
	}

	if o.Sample {
		b.WriteString("This instance shows sample data, not real readings.\n")
	}

	return text(b.String(), o)
}

func parseSince(raw string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), nil
		}
	}

	return time.Time{}, fmt.Errorf("since must be an RFC 3339 time or YYYY-MM-DD, got %q", raw)
}

func (s *Server) getIncidents(raw json.RawMessage) toolResult {
	var a struct {
		Service string `json:"service"`
		Since   string `json:"since"`
		Limit   int    `json:"limit"`
	}

	if err := args(raw, &a); err != nil {
		return toolError("get_incidents takes service, since and limit: " + err.Error())
	}

	now := s.Now().UTC()
	since := now.Add(-defaultSince)

	if a.Since != "" {
		t, err := parseSince(a.Since)
		if err != nil {
			return toolError(err.Error())
		}

		since = t
	}

	note := ""
	if oldest := now.Add(-keptFor); since.Before(oldest) {
		since, note = oldest, " (we list 90 days at most)"
	}

	switch {
	case a.Limit == 0:
		a.Limit = defaultLimit
	case a.Limit < 0 || a.Limit > maxLimit:
		return toolError(fmt.Sprintf("limit must be between 1 and %d", maxLimit))
	}

	snap := s.snapshot()
	only, leftOut := "", ""

	if a.Service != "" {
		v, asked := find(snap, a.Service)
		if v == nil {
			return notWatched(snap, a.Service)
		}

		only = v.Def.Slug

		// The address asked about a product the official page leaves out.
		if v.Def.Unseen(asked) != nil {
			leftOut = " The official page we read is for " + v.Def.Official.Covers + "."
		}
	}

	var found []*incident.Incident

	for _, inc := range snap.Incidents {
		if (only != "" && inc.Service != only) || (!inc.Open() && inc.StartedAt.Before(since)) {
			continue
		}

		if v := snap.Service(inc.Service); v == nil || !web.Listed(v) {
			continue
		}

		found = append(found, inc)
	}

	// In the order of the starts the lines give.
	slices.SortStableFunc(found, func(a, b *incident.Incident) int { return b.LongSince().Compare(a.LongSince()) })

	list := []IncidentOut{}

	var b strings.Builder

	for _, inc := range found[:min(a.Limit, len(found))] {
		o := s.incidentOut(snap, inc, now)
		list = append(list, o)

		state := "ended " + o.ResolvedAtText()
		if o.Open {
			state = "ongoing"
			if inc.Recovering() {
				state = "recovering"
			}
		}

		from := "from the official status page"
		if o.From != "official status page" {
			from = "found by our own checks"
			if o.LeadMinutes > 0 {
				from += fmt.Sprintf(", %d min before the official page", o.LeadMinutes)
			}
		}

		started := "started " + o.StartedAt.Format("2006-01-02 15:04 UTC")
		if _, known := inc.Began(); !known {
			started = "already open when we started watching on " + o.FirstSeenAt.UTC().Format("2006-01-02")
		} else if inc.Detail.AlreadyOpen {
			started += " (the provider's time; already open when we started watching)"
		}

		fmt.Fprintf(&b, "- %s, %s, %s, %s, %s: %s %s\n", o.Name, inc.LevelWord(),
			started, state, from, o.Summary, o.URL)
	}

	whose, watched := "any service", web.FirstRead(snap)
	if v := snap.Service(only); v != nil {
		whose, watched = v.Def.Name, v.Since
	}

	count := web.Count(len(found), "incident", "incidents")

	switch {
	case len(list) == len(found):
	case len(list) == 1:
		count = "The newest of " + count
	default:
		count = fmt.Sprintf("The %d newest of %s", len(list), count)
	}

	head := fmt.Sprintf("%s of %s, open now or first seen since %s%s.", count, whose, since.Format("2006-01-02 15:04 UTC"), note)
	if len(list) == 0 {
		head = fmt.Sprintf("No incidents of %s since %s%s.", whose, since.Format("2006-01-02 15:04 UTC"), note)

		// We cannot speak for a time before our first reading.
		if watched.After(since) {
			head = fmt.Sprintf("No incidents of %s since we started watching on %s.", whose, watched.UTC().Format("2006-01-02"))
		}

		if v := snap.Service(only); v != nil {
			switch {
			case web.ComingSoon(v):
				head = "We can’t tell. " + web.NoSourceWhy(v)
			case web.Blind(v):
				head = web.BlindNote(v)
			}
		}
	}

	head += leftOut

	return text(head+"\n\n"+b.String(), map[string]any{answerKey: head, "found": len(found), "since": since, "incidents": list})
}

// ResolvedAtText is when a closed incident ended, for the text answer.
func (o IncidentOut) ResolvedAtText() string {
	if o.ResolvedAt == nil {
		return ""
	}

	return o.ResolvedAt.Format("2006-01-02 15:04 UTC")
}
