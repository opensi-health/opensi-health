package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/web"
)

// The tools of a person's own projects. They need a sign-in, which the app
// starts by itself when we answer 401: every other tool works without one.
// What they say is for that person alone, and nothing of it is in any other
// tool's answer.

// Account is what those tools ask. *account.Handlers implements it.
type Account interface {
	AppsOn() bool
	AppSession(ctx context.Context, token string) (*account.Session, error)
	Watch(ctx context.Context, s *account.Session, in account.WatchInput) (account.Watched, error)
	WatchList(ctx context.Context, s *account.Session) (account.WatchList, error)
	StopWatching(ctx context.Context, s *account.Session, what string) (myservices.View, error)
	TestAlerts(ctx context.Context, s *account.Session) ([]account.Tested, error)
	AlertMe(ctx context.Context, s *account.Session, names []string, serious *bool) (account.AlertsSet, error)
	MyAlerts(ctx context.Context, s *account.Session) (account.AlertsNow, error)
	AddPlace(ctx context.Context, s *account.Session, address, name, code string) (account.PlaceAdded, error)
	StopAlertsAbout(ctx context.Context, s *account.Session, name string) (account.ServiceRef, error)
	StopPlace(ctx context.Context, s *account.Session, what string) (string, error)
	AgentSignupOn() bool
	AgentsHere(ctx context.Context) bool
	OpenAgentAccount(ctx context.Context, name string) (account.AgentOpened, error)
	Unclaimed(ctx context.Context, s *account.Session) (claim string, ends time.Time, err error)
	MayChange(s *account.Session) bool
	AppPeek(ctx context.Context, token string) (*account.Session, error)
	ProApp(s *account.Session) (operator, allowed bool)
	ProAppEnded(ctx context.Context, token string) bool
	ProWaits(ctx context.Context, s *account.Session, page int) (account.ProWaitlist, error)
	AskPro(ctx context.Context, s *account.Session, g account.ProGift) (account.ProAsked, error)
	GivePro(ctx context.Context, s *account.Session, code string) (*account.ProGiven, *account.ProAsked, error)
}

var _ Account = (*account.Handlers)(nil)

const (
	toolWatch = "watch"
	toolMine  = "my_services"
	toolStop  = "stop_watching"
	toolTest  = "send_test_alert"
)

// writes is a tool that changes something in the person's own account, and
// nothing that cannot be taken back. open is set for one that reaches outside
// it: a public website, or where the alerts go.
func writes(title string, idempotent, open bool) annotations {
	return annotations{Title: title, IdempotentHint: idempotent, OpenWorldHint: open}
}

// needsSignIn is how a tool says so to apps that ask before they call.
var (
	needsSignIn = []map[string]any{{"type": "oauth2", "scopes": []string{account.AppScope}}}
	needsAlerts = []map[string]any{{"type": "oauth2", "scopes": []string{account.AlertScope}}}
	anybody     = []map[string]any{{"type": "noauth"}}
)

var mine = []tool{
	{
		Name:  toolWatch,
		Title: "Watch my website or API",
		Description: "Watch a website or an API of the user's own and email them when it stops answering. Use it when they say " +
			"\"watch myapp.com\" or \"tell me when my site breaks\". Only the address is needed. In a code project, find the address it is deployed at " +
			"and the services it calls in the code, and pass both. Watching the same address again only updates it. " +
			"The user signs in once; do not ask them for an email address or a key.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"address": map[string]any{"type": "string", "description": "A public https address of the user's own, such as myapp.com or https://api.myapp.com/health. Nothing after a question mark."},
				"name":    map[string]any{"type": "string", "description": "What to call it. Leave out to use the address."},
				"uses": map[string]any{
					"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 20,
					"description": "The model APIs, gateways and platforms it depends on, such as openai, anthropic, vercel. An alert then says what each of them reports at that moment. Only what the user said or the code shows.",
				},
			},
			"required":             []string{"address"},
			"additionalProperties": false,
		},
		Annotations: writes("Watch my website or API", true, true),
		Security:    needsSignIn,
	},
	{
		Name:  toolMine,
		Title: "How are my projects doing?",
		Description: "The websites and APIs the user watches, how each is doing now, what the services it uses report, and where the alerts go. " +
			"Use it for \"is my app up?\" and for \"is it my app or OpenAI?\".",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Annotations: reads("How are my projects doing?"),
		Security:    needsSignIn,
	},
	{
		Name:  toolStop,
		Title: "Stop watching",
		Description: "Pause one thing: a project of the user's own, the alerts about a service, or a place alerts go to. Give exactly one of the three. " +
			"Nothing is deleted: watch, alert_me or add_alert_place starts it again, but a paused email place is resumed by the user on the website. Removing is done there too.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"project": map[string]any{"type": "string", "description": "A project, by its address or its name in my_services."},
				"service": map[string]any{"type": "string", "description": "A service with an alert in my_alerts, such as claude."},
				"place":   map[string]any{"type": "string", "description": "A place in my_alerts, by its number."},
			},
			"additionalProperties": false,
		},
		Annotations: writes("Stop watching", true, false),
		Security:    needsSignIn,
	},
	{
		Name:  toolTest,
		Title: "Send me a test alert",
		Description: "Send a test to every place the user's alerts go, so that they see that it works. " +
			"Other people may read some of those places, such as a Slack channel: call it only when the user asks for a test.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Annotations: writes("Send me a test alert", false, true),
		Security:    needsSignIn,
	},
}

// ownTool is what runs one of them, and what the person has to have allowed.
type ownTool struct {
	scopes []string // one of them is enough
	run    func(*Server, context.Context, *account.Session, json.RawMessage) toolResult
}

var ownHandlers = map[string]ownTool{
	toolWatch:   {[]string{account.AppScope}, (*Server).watch},
	toolMine:    {[]string{account.AppScope}, (*Server).myServices},
	toolStop:    {[]string{account.AppScope, account.AlertScope}, (*Server).stopWatching},
	toolTest:    {[]string{account.AppScope, account.AlertScope}, (*Server).testAlert},
	toolAlertMe: {[]string{account.AlertScope}, (*Server).alertMe},
	toolPlace:   {[]string{account.AlertScope}, (*Server).addPlace},
	toolAlerts:  {[]string{account.AlertScope}, (*Server).myAlerts},
}

func (s *Server) ownOn() bool { return s.Account != nil && s.Account.AppsOn() }

// tools are the tools this server offers.
func (s *Server) tools(ctx context.Context) []tool {
	if !s.ownOn() {
		return tools
	}

	out := make([]tool, 0, len(tools)+len(mine)+len(alerting))

	for _, t := range tools {
		t.Security = anybody
		out = append(out, t)
	}

	signup := s.signupOn()
	keys := signup || s.Account.AgentsHere(ctx)

	for _, t := range append(append([]tool(nil), mine...), alerting...) {
		if keys {
			t = takingKey(t)
		}

		out = append(out, t)
	}

	if signup {
		out = append(out, createTool)
	}

	for i := range out {
		out[i].Meta = map[string]any{"securitySchemes": out[i].Security}
	}

	return out
}

// bearer is the token a request carries, or "".
func bearer(ex *httpx.Exchange) string {
	kind, token, _ := strings.Cut(strings.TrimSpace(ex.Header.Get("Authorization")), " ")
	if !strings.EqualFold(kind, "Bearer") {
		return ""
	}

	return strings.TrimSpace(token)
}

// errSignIn asks the app to sign the person in.
var errSignIn = errors.New("sign in to OpenSI Health to use this tool")

// errAllowMore asks the app to have the person allow more.
var errAllowMore = errors.New("the connection does not cover this tool")

// challenge is the header that starts it (RFC 6750 and RFC 9728). kind and why
// are empty for a call that carried no token.
func (s *Server) challenge(ex *httpx.Exchange, kind, why string) {
	s.challengeFor(ex, account.AllScopes, kind, why)
}

func (s *Server) challengeFor(ex *httpx.Exchange, scopes, kind, why string) {
	parts := []string{
		`resource_metadata="` + strings.TrimRight(s.BaseURL, "/") + `/.well-known/oauth-protected-resource` + Path + `"`,
		`scope="` + scopes + `"`,
	}

	if kind != "" {
		parts = append([]string{`error="` + kind + `"`, `error_description="` + why + `"`}, parts...)
	}

	ex.SetHeader("WWW-Authenticate", "Bearer "+strings.Join(parts, ", "))
}

// signInResult is the same in the body, for apps that read it there
// (developers.openai.com/plugins/build/auth): the tool failed, and _meta holds
// the challenge.
func signInResult(challenge, say string) toolResult {
	r := toolError(say)
	r.Meta = map[string]any{"mcp/www_authenticate": []string{challenge}}

	return r
}

// said is an error a person may read. Anything else is logged by its kind
// alone: the text could hold what they typed.
func (s *Server) said(err error) toolResult {
	var (
		he httpx.Error
		re account.Refusal
	)

	switch {
	case errors.As(err, &re):
		return toolError(re.Message)
	case errors.As(err, &he):
		return toolError(he.Message)
	}

	if s.Errorf != nil {
		s.Errorf("mcp: a tool of a person's own projects failed: %T", err)
	}

	return toolError("Something went wrong on our side. Please try again in a minute.")
}

// Project is one of the person's projects in structured content.
type Project struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Address   string     `json:"address"`
	State     string     `json:"state"`
	Says      string     `json:"says"`
	Since     *time.Time `json:"since,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	AnswerMS  int        `json:"answer_ms,omitempty"`
	EveryMin  int        `json:"checked_every_minutes"`
	Uses      []Use      `json:"uses,omitempty"`
	// GoesTo are the working places its own alerts go to.
	GoesTo []string `json:"alerts_go_to,omitzero"`
	URL    string   `json:"url"`
}

// Use is an AI service a project uses, with what it reports now.
type Use struct {
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Says   string `json:"says"`
	URL    string `json:"url"`
}

func (s *Server) use(snap *engine.Snapshot, ref account.ServiceRef) Use {
	u := Use{Slug: ref.Slug, Name: ref.Name, Status: "no-data", Says: ref.Name + ": we can’t read its status right now", URL: s.BaseURL + "/status/" + ref.Slug}

	if v := snap.Service(ref.Slug); v != nil {
		u.Status, u.Says = v.Status.Slug(), web.ReportsNow(v, s.Now().UTC(), snap.MonitoringDegraded)
	}

	return u
}

// says is how a project is doing, in one sentence without its name.
func says(v myservices.View, now time.Time) string {
	why := lower(myservices.Why(v.Live.Reason, v.Live.Code))

	switch v.Shown() {
	case "answering":
		if v.Live.Reason != string(netguard.Answered) {
			return "it answers, but the last check failed: " + why
		}

		return fmt.Sprintf("it answers, in %d ms at the last check %s", v.Live.MS, web.Ago(v.Live.LastAt, now))
	case "down":
		since := "it has not answered since " + v.Live.Since.UTC().Format("2 Jan 15:04 UTC")
		if v.Live.Reason == string(netguard.Answered) {
			return since + ", and the last check got an answer again"
		}

		return since + ": " + why
	case "unread":
		return why
	case "paused":
		return "paused, so nothing is checked and nothing is sent"
	case "plan":
		return "not checked: your plan does not include it any more"
	case "owner":
		return "not checked: " + lower(myservices.ErrOwnerRefused.Message)
	}

	if v.Live.LastAt.IsZero() {
		return "the first check is under way and usually takes less than a minute"
	}

	return "the first check failed, and we are checking again: " + why
}

func lower(s string) string {
	s = strings.TrimSuffix(s, ".")
	if s == "" {
		return s
	}

	return strings.ToLower(s[:1]) + s[1:]
}

func (s *Server) project(snap *engine.Snapshot, w account.Watched) Project {
	v := w.View
	p := Project{
		ID: strconv.FormatUint(v.ID, 10), Name: v.Name, Address: v.Address, State: v.Shown(), Says: says(v, s.Now()),
		EveryMin: int(v.Live.Every / time.Minute), URL: s.BaseURL + "/app/services/" + strconv.FormatUint(v.ID, 10),
	}

	if !v.Live.LastAt.IsZero() {
		p.CheckedAt, p.AnswerMS = ptr(v.Live.LastAt.UTC()), v.Live.MS
	}

	if !v.Live.Since.IsZero() && (p.State == "down" || p.State == "answering") {
		p.Since = ptr(v.Live.Since.UTC())
	}

	for _, ref := range w.Uses {
		p.Uses = append(p.Uses, s.use(snap, ref))
	}

	return p
}

func usesLines(b *strings.Builder, uses []Use, indent string) {
	for _, u := range uses {
		fmt.Fprintf(b, "%s- %s\n", indent, u.Says)
	}
}

func every(d time.Duration) string {
	if d <= time.Minute {
		return "every minute"
	}

	return fmt.Sprintf("every %d minutes", int(d/time.Minute))
}

// goTo names the places of the alerts, an only address of email with it.
func goTo(l account.WatchList) []string {
	places := append([]string{}, l.Channels...)
	for i, p := range places {
		if p == "Email" && len(l.Emails) == 1 {
			places[i] = "email to " + l.Emails[0]
		}
	}

	return places
}

// howResumed says how one of these paused places starts again. A paused email
// place is resumed on the site.
func howResumed(paused []string, base string) string {
	if !slices.ContainsFunc(paused, func(p string) bool { return p != "Email" }) {
		return "The user resumes it at " + base + "/app/channels."
	}

	return "add_alert_place with the same address starts one again, but not an email place: the user resumes one at " + base + "/app/channels."
}

// only is the list with the places of one project in place of the account's.
func only(l account.WatchList, p account.Places) account.WatchList {
	l.Channels, l.Emails, l.Paused, l.MailOnly = p.Channels, p.Emails, p.Paused, p.MailOnly

	return l
}

// projectGoes says where the alerts about one project go.
func projectGoes(l account.WatchList, base string) string {
	switch places := goTo(l); {
	case len(places) > 0:
		return "Its alerts go by " + strings.Join(places, " and ") + "."
	case len(l.Paused) > 0:
		return "Nothing is sent about it: every place it goes to is paused. " + howResumed(l.Paused, base)
	}

	return "Nothing is sent about it: it goes to no place. " + base + "/app/channels has them."
}

// didYouMean offers the names that unknown ones nearly spell.
func (s *Server) didYouMean(unknown []string) string {
	snap, out := s.snapshot(), ""

	for _, name := range unknown {
		if near := web.NearName(snap, name); near != "" {
			out += " Did you mean " + near + " for " + name + "?"
		}
	}

	return out
}

// alertsGo says where the alerts go and what a day's email holds.
func alertsGo(l account.WatchList, base string) string {
	places := goTo(l)

	if len(places) == 0 && len(l.Paused) > 0 {
		return "No alert is sent: every place is paused. " + howResumed(l.Paused, base)
	}

	if len(places) == 0 {
		return "No alert goes anywhere yet. Add a place at " + base + "/app/channels."
	}

	out := "Alerts go by " + strings.Join(places, " and ") + "."

	if len(l.Emails) == 0 {
		return out
	}

	if l.Mail.Out {
		out += " Email is used up for today: until 00:00 UTC an alert by email waits for one mail tomorrow."
		if l.MailOnly {
			out += " Connect Slack or Discord to hear at once: " + base + "/app/channels"
		} else {
			out += " The other places still hear at once."
		}

		return out
	}

	out += fmt.Sprintf(" Up to %d emails a day go out at once", l.Mail.Limit)
	if l.MailOnly {
		return out + "; Slack and Discord have no such limit: " + base + "/app/channels"
	}

	return out + "; the other places have no such limit."
}

func (s *Server) watch(ctx context.Context, who *account.Session, raw json.RawMessage) toolResult {
	var a struct {
		Address string   `json:"address"`
		Name    string   `json:"name"`
		Uses    []string `json:"uses"`
	}

	if err := args(raw, &a); err != nil {
		return toolError("watch takes address, name and uses (a list of names): " + err.Error())
	}

	if strings.TrimSpace(a.Address) == "" {
		return toolError("watch needs an address, such as myapp.com")
	}

	w, err := s.Account.Watch(ctx, who, account.WatchInput{Address: a.Address, Name: a.Name, Uses: a.Uses})
	if err != nil {
		return s.said(err)
	}

	list, err := s.Account.WatchList(ctx, who)
	if err != nil {
		return s.said(err)
	}

	p := s.project(s.snapshot(), w)

	// The places of this project, not of the account.
	var mine account.Places
	for _, x := range list.Projects {
		if x.View.ID == w.View.ID {
			mine = x.Places
		}
	}

	its := only(list, mine)
	p.GoesTo = append([]string{}, goTo(its)...)

	var b strings.Builder

	head := "Already watching "
	if w.Added {
		head = "Now watching "
	} else if w.Resumed {
		head = "Watching again: "
	}

	fmt.Fprintf(&b, "%s%s, %s: %s.\n", head, p.Address, every(w.View.Live.Every), p.Says)
	goes := alertsGo(its, s.BaseURL)
	if len(goTo(its)) == 0 {
		// The account may have places that this website does not go to.
		goes = projectGoes(its, s.BaseURL)
	}

	fmt.Fprintf(&b, "An alert goes out after %d failed checks in a row, and again when it answers.\n%s\n", w.View.FailAfter, goes)

	if len(p.Uses) > 0 {
		b.WriteString("\nAn alert will also say what these report at that moment. Right now:\n")
		usesLines(&b, p.Uses, "")
	}

	if len(w.Unknown) > 0 {
		b.WriteString("\nWe have no status for: " + strings.Join(w.Unknown, ", ") + "." + s.didYouMean(w.Unknown) + "\n")
	}

	if len(p.Uses) == 0 {
		b.WriteString("\nNext, ask the user: which SI services does it use? Call watch again with uses, and each alert says what those report at that moment.\n")
	}

	return told(b.String(), map[string]any{"project": p, "added": w.Added, "unknown_services": w.Unknown, "watching": len(list.Projects), "limit": list.Limit, "email_used_up_today": list.Mail.Out, "alerts_go_to": goTo(its)})
}

func (s *Server) myServices(ctx context.Context, who *account.Session, raw json.RawMessage) toolResult {
	if err := args(raw, &struct{}{}); err != nil {
		return toolError("my_services takes no arguments")
	}

	list, err := s.Account.WatchList(ctx, who)
	if err != nil {
		return s.said(err)
	}

	if len(list.Projects) == 0 {
		return told("You are not watching anything yet. Name a website or an API of yours, such as myapp.com, and call watch.", map[string]any{"projects": []Project{}, "limit": list.Limit})
	}

	var (
		b    strings.Builder
		out  = make([]Project, 0, len(list.Projects))
		down int
		snap = s.snapshot()
	)

	for _, w := range list.Projects {
		p := s.project(snap, w)
		its := only(list, w.Places)
		// Of a website that is not checked, no alert is told of.
		checked := p.State != "paused" && p.State != "plan" && p.State != "owner"
		if checked {
			p.GoesTo = append([]string{}, goTo(its)...)
		}

		out = append(out, p)

		if p.State == "down" {
			down++
		}

		name := p.Name
		if short := strings.TrimPrefix(p.Address, "https://"); short != name {
			name += " (" + short + ")"
		}

		fmt.Fprintf(&b, "- %s: %s.\n", name, p.Says)
		if checked {
			fmt.Fprintf(&b, "  %s\n", projectGoes(its, s.BaseURL))
		}

		usesLines(&b, p.Uses, "  ")
	}

	head := fmt.Sprintf("%d of your %d projects not answering.", down, len(out))

	switch {
	case down == 0 && len(out) == 1:
		head = "You watch one project."
	case down == 0:
		head = fmt.Sprintf("You watch %d projects. None is failing its checks.", len(out))
	case len(out) == 1:
		head = "Your project is not answering."
	}

	// What holds for all of them is said of the account only where each goes to
	// all of its places.
	data := map[string]any{"projects": out, "not_answering": down, "limit": list.Limit, "email_used_up_today": list.Mail.Out, "alerts_go_to": goTo(list)}
	tail := "\n" + alertsGo(list, s.BaseURL) + "\n"
	if slices.ContainsFunc(out, func(p Project) bool { return p.GoesTo != nil && !slices.Equal(p.GoesTo, goTo(list)) }) {
		tail = "\nEach line above says where its alerts go.\n"
		delete(data, "alerts_go_to")
		switch {
		case list.Mail.Out:
			tail += "Email is used up for today: until 00:00 UTC an alert by email waits for one mail tomorrow.\n"
		case len(list.Emails) > 0:
			tail += fmt.Sprintf("Up to %d emails a day go out at once; Slack and Discord have no such limit: %s/app/channels\n", list.Mail.Limit, s.BaseURL)
		}
	}
	if down > 0 {
		tail = "\nWhat a service reports does not show why a project fails.\n" + tail
	}

	return told(head+"\n\n"+b.String()+tail, data)
}

func (s *Server) stopWatching(ctx context.Context, who *account.Session, raw json.RawMessage) toolResult {
	var a struct {
		Project string `json:"project"`
		Service string `json:"service"`
		Place   string `json:"place"`
	}

	if err := args(raw, &a); err != nil {
		return toolError("stop_watching takes one of project, service or place: " + err.Error())
	}

	given := 0

	for _, v := range []string{a.Project, a.Service, a.Place} {
		if strings.TrimSpace(v) != "" {
			given++
		}
	}

	if given != 1 {
		return toolError("stop_watching needs exactly one of: project (an address or a name from my_services), service (from my_alerts), or place (its number in my_alerts)")
	}

	if a.Project == "" {
		return s.stopAlerts(ctx, who, a.Service, a.Place)
	}

	if who.Unclaimed {
		return s.needsPerson(ctx, who)
	}

	v, err := s.Account.StopWatching(ctx, who, a.Project)
	if err != nil {
		return s.said(err)
	}

	return told(fmt.Sprintf("Paused %s. Nothing is checked or sent, and its history is kept. Say \"watch %s\" to start again, or remove it at %s/app/services/%d.",
		v.Name, strings.TrimPrefix(v.Address, "https://"), s.BaseURL, v.ID), map[string]any{"id": strconv.FormatUint(v.ID, 10), "state": "paused"})
}

func (s *Server) testAlert(ctx context.Context, who *account.Session, raw json.RawMessage) toolResult {
	if err := args(raw, &struct{}{}); err != nil {
		return toolError("send_test_alert takes no arguments")
	}

	list, err := s.Account.TestAlerts(ctx, who)
	if err != nil {
		return s.said(err)
	}

	var b strings.Builder

	out := make([]map[string]any, 0, len(list))

	for _, t := range list {
		row := map[string]any{"place": t.Name, "target": t.Target, "sent": t.Err == nil}

		if t.Err != nil {
			row["error"] = t.Err.Error()
			fmt.Fprintf(&b, "- %s (%s): not sent. %s\n", t.Name, t.Target, t.Err)
		} else {
			fmt.Fprintf(&b, "- %s (%s): sent. It should be there now.\n", t.Name, t.Target)
		}

		out = append(out, row)
	}

	return told(b.String(), map[string]any{"tests": out})
}
