package account

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// "Get started": from a new account to a first alert that arrived, while the
// product itself is on the screen. It is a small card in the corner of every
// signed-in page with the next step only, and it leads to the page where that
// step is done. Behind it the overview of an account with nothing in it shows
// popular services as they are right now, each with its own "Alert me".
//
// What is done is read from the account, never from what was pressed: a step
// done on any page, by a teammate or by an AI app counts as well.

const (
	// GuidePath opens the card again after it was closed. StartPath is the
	// short address for a link: signed out, it is where alerts are set up.
	GuidePath = "/app/start"
	StartPath = "/start"

	// examplePath is the alert somebody would have had about a service, for
	// the picture of one (static/guide.js).
	examplePath = "/alerts/example"

	// guideCookie says that the card was closed, or made small, in this
	// browser.
	guideCookie = "opensi_guide"
	guideTTL    = 365 * 24 * time.Hour

	guideClosed = "closed"
	guideSmall  = "small"
	guideOpen   = "open"
)

// The steps, in order.
const (
	guideServices = "services"
	guidePlace    = "place"
	guideApp      = "app"
	guideAI       = "ai"
)

// guideHere is the step that is done on a page: there the card is about it,
// if it is still to do.
var guideHere = map[string]string{"alerts": guideServices, "channels": guidePlace, "services": guideApp, "keys": guideAI}

// Problem is the last problem of a service, for the example of an alert. The
// words are those of a real one.
type Problem struct {
	Name, State, Has, Title string
	Level                   status.Status
	// From is where we know it from.
	From string
	// Began is when it began by the provider's own page, zero where that is
	// not known. Seen is when we read it, and is zero where it was there
	// before we began to look. Length is how long it lasted, "" where that is
	// not known.
	Began, Seen time.Time
	Length      string
	// Open: it is going on. Recovering: it is still open and showed no
	// problem at the last reading, which is not "going on".
	Open, Recovering bool
}

// exampleView is that alert as the page shows it. guide.js asks for it as
// JSON for another service.
type exampleView struct {
	Slug  string          `json:"slug"`
	Label string          `json:"label"`
	Title string          `json:"title"`
	Text  string          `json:"text"`
	Level string          `json:"level"`
	From  string          `json:"from"`
	Line  []exampleMoment `json:"line"`
}

type exampleMoment struct {
	At   string `json:"at"`
	What string `json:"what"`
}

type guideStep struct {
	Key  string
	N    int
	Done bool
	// On: the card shows this one.
	On bool
}

// popularRow is one popular service on the overview: how it is now, and what
// went wrong last.
type popularRow struct {
	Slug, Name, Mark string
	Category         any
	Status           *status.Status
	// From is where that comes from: no status is shown without it.
	From, Last string
	// Watched: it has an alert. Paused: it has one, and none that is on.
	Watched, Paused bool
}

type guideView struct {
	// Step is the one the card shows, "" for no card.
	Step  string
	Steps []guideStep
	Done  int
	// Small: made small in this browser. Open: opened just now by somebody
	// without scripts, also on a phone, where it is one line to begin with.
	Small, Open bool
	// Empty: nothing at all is set up. Closed: this browser closed the card.
	Empty, Closed bool

	// At is the page the card is on, and where its forms come back to.
	At string

	// Email is where the test goes, Tried why the last one did not arrive.
	// CanTest: there is somebody here to send it. EmailNote is how often an
	// email comes on this plan where that is not at once.
	Email, Tried, EmailNote string
	CanTest                 bool
	// Paused: the team's email is paused, so no test can go to it.
	Paused bool
	// Slack is one press from the card. Other chats are added on Channels.
	Slack bool

	// Popular is on the overview alone.
	Popular []popularRow
	Total   int
	Example *exampleView
}

// Todo are the steps that are left.
func (g *guideView) Todo() []guideStep {
	return slices.DeleteFunc(slices.Clone(g.Steps), func(s guideStep) bool { return s.Done })
}

// guideOn reports whether there is a guide for this session: alerts are here,
// and the account is a person's.
func (h *Handlers) guideOn(s *Session) bool {
	return h.d.Alerts != nil && h.d.Services != nil && h.d.ServiceList != nil && !s.Unclaimed
}

// registerGuide has the addresses in full: itest reads them here to ask each
// of them for somebody else's services.
func (h *Handlers) registerGuide(app *gofr.App) {
	app.GET(StartPath, h.GuideStart)
	app.GET(examplePath, h.GuideExample)
	app.GET(GuidePath, h.GuideReopen)
	app.GET("/app/start/{do}", h.guideBack)
	app.POST("/app/start/services", h.GuideServices)
	app.POST("/app/start/test", h.GuideTest)
	app.POST("/app/start/began", h.GuideBegan)
	app.POST("/app/start/close", h.GuideClose)
}

// GuideStart is GET /start.
func (h *Handlers) GuideStart(ctx *gofr.Context) (any, error) {
	if s, _ := h.Session(ctx); s != nil || !h.guestsOn() {
		return redirect(GuidePath)
	}

	return h.alias(SetupPath)(ctx)
}

// GuideReopen is GET /app/start: the overview, with the card on it again.
func (h *Handlers) GuideReopen(ctx *gofr.Context) (any, error) {
	h.guideKeep(ctx, "")

	return redirect("/app")
}

// guideBack is where the address of a form leads when it is opened.
func (h *Handlers) guideBack(*gofr.Context) (any, error) { return redirect("/app") }

// guideStepOf is the step a word names, or "".
func guideStepOf(word string) string {
	switch word {
	case guideServices, guidePlace, guideApp, guideAI:
		return word
	}

	return ""
}

// guideAt is the page a form of the card was on: one of the signed-in pages,
// or the overview for anything else.
func (h *Handlers) guideAt(ctx context.Context) string {
	at := httpx.From(ctx).Form.Get("at")
	if sec := h.sectionOf(at); sec.Path == at {
		return at
	}

	return "/app"
}

// guideKeep remembers in this browser how the card is, "" for as it was.
func (h *Handlers) guideKeep(ctx context.Context, state string) {
	c := &http.Cookie{Name: guideCookie, Value: state, Path: "/app", HttpOnly: true, Secure: h.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(guideTTL / time.Second)}
	if state == "" {
		c.MaxAge = -1
	}

	httpx.From(ctx).SetCookie(c)
}

// ---- the page ----

// guide puts the card on the page being built, and the popular services on
// the overview of somebody who has just begun. What the page already read is
// not read again.
func (h *Handlers) guide(ctx *gofr.Context, s *Session, sec appPage, data map[string]any, rules []store.AlertRule, note func(error)) {
	if !h.guideOn(s) {
		return
	}

	ex := httpx.From(ctx)
	kept := ex.Cookie(guideCookie)
	home := sec.Key == "overview"
	g := &guideView{Closed: kept == guideClosed, Small: kept == guideSmall, Open: ex.Query.Get("guide") == guideOpen, At: sec.Path}

	if g.Closed && !home {
		return
	}

	chans, _ := data["Channels"].([]channelView)
	probes, _ := data["Probes"].([]probeView)
	placed := placeDone(chans)

	// Whether anything is set up, by what the page has read anyway.
	bare := len(rules) == 0 && !placed && len(probes) == 0

	var (
		own  []myservices.View
		apps []appView
		err  error
	)

	// A card that is closed, or has nothing left, reads nothing: the overview
	// has popular services only for an account with nothing set up.
	whose := [2]uint64{s.TeamID, s.UserID}
	if _, done := h.guided.Load(whose); (g.Closed || done) && !bare {
		return
	}

	// A read that fails takes the card away, not the page.
	failed := func(err error) bool {
		if err != nil {
			h.d.Logger.Errorf("account: Get started: %v", err)
		}

		return err != nil
	}

	if own, err = h.ownList(ctx, s, data); failed(err) {
		return
	}

	if !g.Closed {
		if apps, err = h.appViews(ctx, s); failed(err) {
			return
		}
	}

	g.add(guideServices, len(rules) > 0)
	g.add(guidePlace, placed)

	if h.d.My != nil {
		g.add(guideApp, len(own) > 0)
	}

	g.add(guideAI, len(apps) > 0)

	if !g.Closed && g.Done == len(g.Steps) {
		h.guided.Store(whose, true)

		return
	}

	g.Empty = bare && len(own) == 0 && len(apps) == 0

	if g.Closed && !g.Empty {
		return
	}

	if home {
		h.guidePopular(ctx, s, g, rules)
	}

	if !g.Closed {
		g.pick(sec.Key)
		// On a page that has nothing to do with the step it keeps out of the way.
		g.Small = g.Small || !home && g.Step != guideHere[sec.Key]
		h.guideMail(s, g, chans)
	}

	data["Guide"] = g

	// Once per visit to the overview, not on every page.
	if home && g.Step != "" {
		as := "card"
		if g.Small {
			as = guideSmall
		}

		h.guideShown(ctx, s, g.Step, as)
	}
}

func (g *guideView) add(key string, done bool) {
	g.Steps = append(g.Steps, guideStep{Key: key, N: len(g.Steps) + 1, Done: done})

	if done {
		g.Done++
	}
}

// ownList is the team's own services, read once for a page.
func (h *Handlers) ownList(ctx context.Context, s *Session, data map[string]any) ([]myservices.View, error) {
	if h.d.My == nil {
		return nil, nil
	}

	if read, ok := data[ownRead].(ownResult); ok {
		return read.list, read.err
	}

	list, err := h.d.My.List(ctx, s.TeamID, string(s.Plan))
	data[ownRead] = ownResult{list, err}

	return list, err
}

const ownRead = "OwnRead"

type ownResult struct {
	list []myservices.View
	err  error
}

// pick sets the step the card shows: the one that is done on this page, or
// the first that is left.
func (g *guideView) pick(section string) {
	at := slices.IndexFunc(g.Steps, func(s guideStep) bool { return !s.Done && s.Key == guideHere[section] })
	if at < 0 {
		at = slices.IndexFunc(g.Steps, func(s guideStep) bool { return !s.Done })
	}

	if at >= 0 {
		g.Steps[at].On, g.Step = true, g.Steps[at].Key
	}
}

// placeDone reports whether alerts reach the team where they look: a place
// other than email, or an email that something has arrived at. What has
// arrived once stays so, whatever waits or is paused now.
func placeDone(chans []channelView) bool {
	return slices.ContainsFunc(chans, func(c channelView) bool {
		return !c.Left && (c.Delivered || !c.Paused && (c.Kind != ChannelEmail || c.Pill == "pill-ok"))
	})
}

// guideMail fills the step that sends a test to their email.
func (h *Handlers) guideMail(s *Session, g *guideView, chans []channelView) {
	g.Email, g.CanTest, g.Slack = s.AlertAddress(), h.channelTest != nil, h.approval(ChannelSlack) != nil

	if !InstantEmail(s.Plan) {
		g.EmailNote = "On " + Name(s.Plan) + ", email comes once a day and a chat hears at once."
	}

	for _, c := range chans {
		switch {
		case c.Kind != ChannelEmail || c.Left:
		case c.Paused:
			g.Email, g.Paused = c.Target, true
		default:
			g.Email, g.Tried, g.Paused = c.Target, c.LastError, false

			return
		}
	}
}

// popularShown is how many alerts an account has at most for the popular
// services to be on its overview: with more it has a list of its own.
const popularShown = 3

// guidePopular lists the popular services as they are now, those with a
// problem first, and an alert as it would have come.
func (h *Handlers) guidePopular(ctx *gofr.Context, s *Session, g *guideView, rules []store.AlertRule) {
	// By service: whether an alert of it is on.
	watched := map[uint32]bool{}

	for _, r := range rules {
		if r.Kind == store.RuleStatus {
			watched[r.ServiceID] = watched[r.ServiceID] || r.Enabled
		}
	}

	// With the plan's last place taken there is nothing to press.
	if most := LimitsFor(s.Plan).MaxAlertServices; len(watched) >= popularShown || most != Unlimited && len(watched) >= most {
		return
	}

	list := h.serviceList(ctx)
	refs := map[string]ServiceRef{}

	for _, r := range list {
		refs[r.Slug] = r
	}

	for _, slug := range popular {
		r, ok := refs[slug]
		if !ok {
			continue
		}

		row := popularRow{Slug: slug, Name: r.Name, Mark: r.Mark, Category: r.Category, Last: h.lastWords(s, r.ID)}
		on, has := watched[r.ID]
		row.Watched, row.Paused = has, has && !on

		if st, ok := h.shownNow(r.ID); ok && st != status.NoData && h.d.ShownFrom != nil {
			if from := h.d.ShownFrom(r.ID); from != "" {
				row.Status, row.From = &st, from
			}
		}

		g.Popular = append(g.Popular, row)
	}

	slices.SortStableFunc(g.Popular, func(a, b popularRow) int { return troubled(b.Status) - troubled(a.Status) })

	g.Total = len(list)

	if len(g.Popular) > 0 {
		if g.Example = h.exampleFor("", s); g.Example == nil {
			g.Example = h.exampleFor(g.Popular[0].Slug, s)
		}
	}
}

// troubled is 1 for a service with a problem and 0 for any other.
func troubled(st *status.Status) int {
	if st != nil && st.Bad() {
		return 1
	}

	return 0
}

// lastWords is when the last problem of a service was and how long it took,
// or "" where we have seen none: that says little to somebody who is new.
func (h *Handlers) lastWords(s *Session, id uint32) string {
	if h.d.LastProblem == nil {
		return ""
	}

	p, _ := h.d.LastProblem(id)

	switch {
	case p == nil:
		return ""
	case p.Recovering:
		return "Recovering"
	case p.Open:
		return "Going on now"
	case p.Seen.IsZero():
		return ""
	case p.Length == "":
		return s.Day(p.Seen)
	}

	return s.Day(p.Seen) + ", " + p.Length
}

// ---- the example ----

// exampleFor is the alert about the last problem of a service; for "" of the
// first popular one that had one. Nil where there is nothing to show.
func (h *Handlers) exampleFor(slug string, s *Session) *exampleView {
	if h.d.LastProblem == nil || h.d.Services == nil {
		return nil
	}

	if slug != "" {
		if id, name, ok := h.d.Services(slug); ok {
			return h.example(slug, id, name, s)
		}
	}

	for _, p := range popular {
		id, _, ok := h.d.Services(p)
		if !ok {
			continue
		}

		if pr, _ := h.d.LastProblem(id); pr != nil {
			return h.example(p, id, "", s)
		}
	}

	return nil
}

func (h *Handlers) example(slug string, id uint32, name string, s *Session) *exampleView {
	if s == nil {
		s = &Session{} // its times are in UTC
	}

	p, since := h.d.LastProblem(id)
	if p == nil {
		// Nothing seen is no reading: the dot says no status.
		e := &exampleView{Slug: slug, Title: name, Level: "none",
			Text: "We tell you when it has a problem, and again when that is over."}
		if !since.IsZero() {
			e.Text = "We have seen no problem since " + s.Day(since) + ". You hear from us when that changes, and again when it is over."
		}

		return e
	}

	e := &exampleView{Slug: slug, Title: p.Name + ": " + p.State, Text: p.Name + " " + p.Has + ".", Level: p.Level.Slug(), From: p.From}
	if p.Title != "" {
		e.Text = p.Title + "."
	}

	switch e.Label = "Its last problem"; {
	case p.Recovering:
		e.Label = "Recovering"
	case p.Open:
		e.Label = "Happening now"
	}

	if !p.Began.IsZero() {
		e.Line = append(e.Line, exampleMoment{s.When(p.Began), "It began, by their own page"})
	}

	if !p.Seen.IsZero() {
		e.Line = append(e.Line, exampleMoment{s.When(p.Seen), "We saw it"})
	}

	switch {
	case p.Recovering:
		e.Line = append(e.Line, exampleMoment{"Recovering", "No problem at the last reading"})
	case p.Open:
		e.Line = append(e.Line, exampleMoment{"Now", "Still going on"})
	case p.Length != "":
		e.Line = append(e.Line, exampleMoment{"After " + p.Length, "It was over. We tell you that too"})
	}

	return e
}

// GuideExample is GET /alerts/example?service=...: the same as JSON.
func (h *Handlers) GuideExample(ctx *gofr.Context) (any, error) {
	slug := strings.TrimSpace(httpx.From(ctx).Query.Get("service"))

	if h.d.Services != nil && h.d.LastProblem != nil {
		if id, name, ok := h.d.Services(slug); ok {
			s, _ := h.Session(ctx)

			return jsonAnswer(ctx, http.StatusOK, h.example(slug, id, name, s))
		}
	}

	return jsonAnswer(ctx, http.StatusNotFound, map[string]string{"error": "No such service."})
}

// ---- the forms ----

// GuideServices is POST /app/start/services: "Alert me" on the overview.
func (h *Handlers) GuideServices(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	n, err := h.AddAlerts(ctx, s, AlertPick{Services: httpx.From(ctx).Form["service"]})
	if err != nil {
		return h.dashboard(ctx, s, map[string]any{"At": "/app"}, err)
	}

	h.guideDid(ctx, s, "alert_rule_created", map[string]any{"services": n})

	return redirect("/app?msg=guide_services")
}

// GuideTest is POST /app/start/test: a real message to their own email, which
// becomes a place for alerts if it is not one yet.
func (h *Handlers) GuideTest(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	at := h.guideAt(ctx)
	refused := func(err error) (any, error) { return h.dashboard(ctx, s, map[string]any{"At": at}, err) }

	id, paused, err := h.mailPlace(ctx, s)
	if err != nil {
		return refused(err)
	}

	if id == 0 && paused {
		return refused(httpx.BadRequest("Your email is paused. Resume it on Channels, then send a test."))
	}

	if id == 0 {
		if _, err := h.AddChannel(ctx, s, NewChannel{Kind: ChannelEmail}); err != nil {
			return refused(err)
		}

		h.guideDid(ctx, s, "alert_channel_added", map[string]any{"kind": ChannelEmail})

		if id, _, err = h.mailPlace(ctx, s); err != nil {
			return refused(err)
		}
	}

	if err := h.TestChannel(ctx, s, id); err != nil {
		return refused(err)
	}

	h.guideDid(ctx, s, "test_alert_sent", map[string]any{"kind": ChannelEmail})

	return redirect(at + "?msg=mail_tested")
}

// mailPlace is the team's email among the places its alerts go to, or 0; one
// that is paused is not it, and paused says that there is such a one.
func (h *Handlers) mailPlace(ctx context.Context, s *Session) (id uint64, paused bool, err error) {
	chans, err := h.d.Alerts.Channels(ctx, s.TeamID)

	for _, c := range chans {
		switch {
		case c.Kind != ChannelEmail || c.Left:
		case !c.Enabled:
			paused = true
		default:
			return c.ID, false, err
		}
	}

	return 0, paused, err
}

// GuideBegan is POST /app/start/began: guide.js says that a step was begun,
// when its button is pressed. It holds the step and nothing else.
func (h *Handlers) GuideBegan(ctx *gofr.Context) (any, error) {
	s, err := h.Session(ctx)
	if err != nil || s == nil || !s.CheckCSRF(httpx.From(ctx).Form.Get("csrf")) {
		return jsonAnswer(ctx, http.StatusForbidden, map[string]bool{"ok": false})
	}

	if step := guideStepOf(httpx.From(ctx).Form.Get("step")); step != "" && !automated(ctx) {
		h.track(s, "guide_step_started", map[string]any{"step": step})
	}

	return jsonAnswer(ctx, http.StatusOK, map[string]bool{"ok": true})
}

// GuideClose is POST /app/start/close: it closes the card, or with "do" makes
// it small or opens it again.
func (h *Handlers) GuideClose(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	at := h.guideAt(ctx)

	switch httpx.From(ctx).Form.Get("do") {
	case guideSmall:
		h.guideKeep(ctx, guideSmall)
	case guideOpen:
		h.guideKeep(ctx, "")

		at += "?guide=" + guideOpen
	default:
		h.guideKeep(ctx, guideClosed)

		if !automated(ctx) {
			h.track(s, "guide_closed", map[string]any{"step": guideStepOf(httpx.From(ctx).Form.Get("step"))})
		}
	}

	return redirect(at)
}

// ---- what is counted ----

// guideShown counts the step the card showed on the overview.
func (h *Handlers) guideShown(ctx context.Context, s *Session, step, as string) {
	if step == "" || httpx.From(ctx).Method != http.MethodGet || automated(ctx) {
		return
	}

	h.track(s, "guide_shown", map[string]any{"step": step, "as": as})
}

// guideDid counts what was done, under the name it has wherever it is done.
func (h *Handlers) guideDid(ctx context.Context, s *Session, event string, props map[string]any) {
	if automated(ctx) {
		return
	}

	if props == nil {
		props = map[string]any{}
	}

	props["from"] = "guide"

	h.track(s, event, props)
}
