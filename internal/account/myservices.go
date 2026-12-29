package account

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

// My services: the pages of the websites and endpoints a team adds for
// itself. A name or an address is never in an address of ours, so it is in no
// log, no history and no referrer: a service goes by its number, and a search
// is posted.

const (
	servicesPath = "/app/services"
	// ServicePage is how many services one page of the list shows.
	ServicePage = 10
	// draftCookie carries a host from the public form to this one, or back,
	// through a sign-in.
	draftCookie = "opensi_draft"
	draftTTL    = 10 * time.Minute

	targetService = "service"
)

var servicesSection = appPage{"services", servicesPath, "My services"}

// ServiceLimits is what a plan includes of My services.
func ServiceLimits(plan string) myservices.Limits {
	l := LimitsFor(ParsePlan(plan))

	days := int(myservices.Keep / (24 * time.Hour))
	if l.HistoryDays != Unlimited {
		days = min(days, l.HistoryDays)
	}

	return myservices.Limits{Services: l.Services, Models: l.PrivateProbes != 0, Fastest: l.FastestCheck, HistoryDays: days}
}

// ModelCallActive reports whether a team's position-th private target (1-based,
// oldest first), a check of a model call, still runs while My services is on.
func ModelCallActive(p Plan, position int) bool {
	l := LimitsFor(p)

	return l.PrivateProbes != 0 && within(l.Services, position-1)
}

// CanAddModelCall reports whether a team with current private targets may add
// a check of a model call while My services is on.
func CanAddModelCall(p Plan, current int) error {
	l := LimitsFor(p)

	switch {
	case l.PrivateProbes == 0:
		return refuse("Checks of your own calls are part of Pro, not of %s.", Name(p))
	case !within(l.Services, current):
		return refuse("The %s plan includes %s, checks of your own calls among them. Remove one to add another.",
			Name(p), quantity(l.Services, "service", "services"))
	}

	return nil
}

// ownSites names what a team adds under My services, with its number.
func ownSites(n int) string {
	return strconv.Itoa(n) + " of your own websites and APIs"
}

// FeaturesOf is a card's lines on this instance (CardFeatures), with what the
// plan includes of My services where that is on.
func (c Capabilities) FeaturesOf(card Card) []string {
	out := c.CardFeatures(card.Features)
	if !c.Services {
		return out
	}

	l := LimitsFor(card.Plan)

	// "Everything in Pro" says it already where a bigger plan adds nothing.
	if p := LimitsFor(Pro); card.Plan != Free && card.Plan != Pro && l.Services == p.Services && l.FastestCheck == p.FastestCheck {
		return out
	}

	line := ownSites(l.Services) + ", checked every " + everyWords(l.FastestCheck)

	own := []string{line}

	// An email about a team's own goes out at once on every plan, up to a
	// number a day; the plan's own line is about the services we track.
	if e := slices.IndexFunc(out, func(f string) bool { return f == DigestEmailFeature || f == InstantEmailFeature }); e >= 0 {
		own = append(own, "Email at once when one of them stops answering, up to "+strconv.Itoa(l.OwnEmails)+" a day")

		if out[e] == DigestEmailFeature {
			out[e] = "Email about the services we track once a day, in one mail"
		}
	}

	i := slices.IndexFunc(out, func(f string) bool { return strings.HasSuffix(f, ownCallsSuffix) })
	if i < 0 {
		// After what the card opens with.
		at := min(1, len(out))
		if card.Plan == Free {
			at = slices.IndexFunc(out, alertLine) + 1
		}

		return slices.Insert(out, at, own...)
	}

	own = append(own, "Checks of your own calls, within those "+strconv.Itoa(l.Services))

	return slices.Replace(out, i, i+1, own...)
}

func everyWords(d time.Duration) string {
	switch {
	case d == time.Minute:
		return "minute"
	case d == time.Hour:
		return "hour"
	}

	return strconv.Itoa(int(d/time.Minute)) + " minutes"
}

// ServicesOn reports whether My services is on.
func (h *Handlers) ServicesOn() bool { return h.d.My != nil }

func (h *Handlers) sectionOf(path string) appPage {
	if h.d.My != nil {
		for _, p := range []string{servicesPath, "/app/checks", "/app/probes"} {
			if path == p || strings.HasPrefix(path, p+"/") {
				return servicesSection
			}
		}
	}

	return sectionOf(path)
}

// registerServices adds the routes, before those of the page this one
// replaces. While My services is off there are none.
func (h *Handlers) registerServices(app *gofr.App) {
	if h.d.My == nil {
		return
	}

	h.registerWatch(app)
	app.GET("/app/checks", h.checksMoved)
	app.GET(servicesPath, h.Dashboard)
	app.POST(servicesPath, h.tracked("private_service_added", h.ServiceAdd))
	app.POST(servicesPath+"/find", h.ServiceFind)
	app.POST(servicesPath+"/bulk", h.ServiceBulk)
	app.GET(servicesPath+"/{id}", h.ServiceShow)
	app.POST(servicesPath+"/{id}", h.ServiceEdit)
	app.POST(servicesPath+"/{id}/pause", h.serviceAct(ActServicePause, "service_paused", h.d.My.Pause))
	app.POST(servicesPath+"/{id}/resume", h.serviceAct(ActServiceResume, "service_resumed", h.d.My.Resume))
	app.POST(servicesPath+"/{id}/delete", h.asks(h.askService(), h.ServiceDelete))
	app.POST(servicesPath+"/{id}/domain", h.ServiceProve)
	app.POST(servicesPath+"/{id}/uses", h.ServiceUses)

	if h.d.Public {
		app.POST(servicesPath+"/{id}/public", h.ServicePublic)
	}
}

// checksMoved keeps the step a new check's token leads to: the browser drops
// the "#" of the old address when the new one has its own.
func (*Handlers) checksMoved(ctx *gofr.Context) (any, error) {
	if id, err := strconv.ParseUint(httpx.From(ctx).Query.Get("setup"), 10, 64); err == nil {
		return redirect(servicesPath + "?setup=" + idText(id) + "#setup-" + idText(id))
	}

	return redirect(servicesPath + "#own-calls")
}

// ---- what the pages show ----

// serviceRow is one service in the list, and at the head of its own page.
type serviceRow struct {
	ID            uint64
	Name, Address string
	// Short is the address without the https:// that each one has.
	Short string
	// Pill and State say how it is doing; Note why, where there is more to
	// say.
	Pill, State, Note string
	// Waiting: no check has come back yet.
	Waiting  bool
	Answered string
	Every    string
	Channels string
	Last     string
	Since    string
	Paused   bool
}

// serviceForm is the form as it is filled in.
type serviceForm struct {
	Action        string
	ID            string // distinguishes the fields of two forms on a page
	Name, Address string
	Status, Text  string
	Every         []option
	FailAfter     []option
	All           bool
	Channels      []channelPick
	Error         string
}

type channelPick struct {
	ID    uint64
	Label string
	On    bool
}

type servicePager struct {
	N  int
	On bool
}

// servicesView is the list.
type servicesView struct {
	Rows                            []serviceRow
	Total, Matching, From, To, Page int
	Pages                           []servicePager
	Prev, Next                      int
	Q, State                        string
	States                          []option
	Filtered                        bool
	Limit                           int
	Used                            int
	// ChecksCount: checks of the team's own calls are part of Used.
	ChecksCount bool
	Full        bool
	MoreOnPro   string
	Fastest     string
	Add         serviceForm
	Open        bool
	Confirm     *serviceConfirm
	EmailNote   string
	Apps        []appView
	One         *serviceView
}

// serviceConfirm is the question asked before something is done to the
// services picked.
type serviceConfirm struct {
	Action      string
	Title, Body string
	Button      string
	Names       []string
	More        int
	IDs         []uint64
	All         bool
	Channels    []channelPick
}

// serviceView is a service's own page.
type serviceView struct {
	Row     serviceRow
	Host    string
	Bars    []serviceBar
	Days    []serviceDay
	Window  string
	Counts  string
	Median  string
	Outages []serviceOutage
	Edit    serviceForm
	Proof   *myservices.Proof
	Proved  bool
	Public  bool
	// Uses are the AI services it uses; Mail, where its alerts go and what
	// is left of the day's email.
	Uses    usesView
	Mail    mailView
	CanTest bool
	// PerDomain is how many checks a minute one domain gets from every team.
	PerDomain int
}

type serviceBar struct{ Class, Tip string }

type serviceDay struct{ Day, Answered, Median string }

type serviceOutage struct{ Started, Lasted, Why string }

var serviceStates = []option{
	{Value: "answering", Label: "Answering"},
	{Value: "down", Label: "Not answering"},
	{Value: "unread", Label: "No reading"},
	{Value: "waiting", Label: "Checking"},
	{Value: "paused", Label: "Paused"},
	{Value: "plan", Label: "Not in your plan"},
	{Value: "owner", Label: "Not checked"},
}

func stateLabel(shown string) string {
	for _, o := range serviceStates {
		if o.Value == shown {
			return o.Label
		}
	}

	return shown
}

func servicePill(shown string) string {
	switch shown {
	case "answering":
		return "pill-ok"
	case "down":
		return "pill-degraded"
	}

	return "pill-nodata"
}

// ago is how long before now something was.
func ago(t, now time.Time) string {
	d := now.Sub(t)

	switch {
	case t.IsZero():
		return "Never"
	case d < time.Minute:
		return strconv.Itoa(max(int(d/time.Second), 0)) + " s ago"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + " min ago"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + " h ago"
	}

	return strconv.Itoa(int(d/(24*time.Hour))) + " days ago"
}

// answered24 is how many checks of the last day were answered. One that is
// paused was checked before, only not lately.
func answered24(v myservices.View, now time.Time) string {
	c := myservices.Last24(v.Live.Hours, now)
	if c.Checks == 0 && !v.Live.LastAt.IsZero() {
		return "No checks"
	}

	return answeredOf(c)
}

func answeredOf(c myservices.Counts) string {
	if c.Checks == 0 {
		return "No checks yet"
	}

	return grouped(c.Answered) + " of " + grouped(c.Checks)
}

// ShortParts is Short in the pieces a narrow column may break it between:
// before a dot and after a slash, so that no word is cut.
func (r serviceRow) ShortParts() []string {
	var parts []string

	for _, step := range strings.SplitAfter(r.Short, "/") {
		for i, label := range strings.Split(step, ".") {
			if i > 0 {
				label = "." + label
			}

			if label != "" {
				parts = append(parts, label)
			}
		}
	}

	return parts
}

func (h *Handlers) serviceRow(v myservices.View, chans []store.AlertChannel, s *Session) serviceRow {
	now, shown := h.d.Now(), v.Shown()

	r := serviceRow{
		ID: v.ID, Name: v.Name, Address: v.Address, Short: strings.TrimPrefix(v.Address, "https://"), Pill: servicePill(shown), State: stateLabel(shown), Paused: !v.PausedAt.IsZero(),
		Answered: answered24(v, now), Every: shortEvery(v.Live.Every), Last: ago(v.Live.LastAt, now),
		Channels: channelNames(v.Channels, chans),
	}

	since := v.Live.Since

	switch shown {
	case "paused":
		since = v.PausedAt
		if v.PausedWhy == myservices.PausedFailing {
			r.Note = "We paused it because it had not answered for 30 days."
		}
	case "plan":
		since = time.Time{}
		r.Note = "Your plan checks " + quantity(LimitsFor(s.Plan).Services, "service", "services") + ", the oldest first. This one waits until your plan includes it."
	case "owner":
		since = time.Time{}
		r.Note = myservices.ErrOwnerRefused.Message
	case "waiting":
		since = time.Time{}
		r.Note = "The first result usually takes under a minute."
		r.Waiting = true
	case "down", "unread":
		r.Note = myservices.Why(v.Live.Reason, v.Live.Code)
		if v.Live.Reason == "" {
			// The last check was answered; one more ends it.
			r.Note = "The last check was answered. One more answer in a row ends this."
		}
	case "answering":
		if v.Live.Reason != "" {
			r.Note = "The last check failed: " + myservices.Why(v.Live.Reason, v.Live.Code)
			if v.Live.Reason == string(myservices.TurnedAway) {
				r.Note = myservices.Why(v.Live.Reason, v.Live.Code)
			}
		}
	}

	if !since.IsZero() {
		r.Since = "since " + s.When(since)
	}

	return r
}

func shortEvery(d time.Duration) string {
	if d >= time.Hour && d%time.Hour == 0 {
		return strconv.Itoa(int(d/time.Hour)) + " h"
	}

	return strconv.Itoa(int(d/time.Minute)) + " min"
}

// channelNames says where a service's alerts go.
func channelNames(picks []uint64, chans []store.AlertChannel) string {
	if len(chans) == 0 {
		return "No channel yet"
	}

	var names, stopped []string

	for _, c := range chans {
		if len(picks) > 0 && !slices.Contains(picks, c.ID) || c.Left {
			continue
		}

		n := ChannelLabel(c.Kind, c.Target)

		switch {
		case !c.Enabled && !slices.Contains(stopped, n+" (paused)"):
			stopped = append(stopped, n+" (paused)")
		case c.Enabled && !slices.Contains(names, n):
			names = append(names, n)
		}
	}

	switch {
	case len(names) > 0:
		return strings.Join(append(names, stopped...), ", ")
	case len(stopped) > 0:
		return "Nowhere, paused"
	}

	return "Nowhere"
}

func pickChannels(chans []store.AlertChannel, on []uint64) []channelPick {
	out := make([]channelPick, 0, len(chans))

	for _, c := range chans {
		label := pausedName(c)
		if c.Target != "" {
			label += " · " + c.Target
		}

		out = append(out, channelPick{ID: c.ID, Label: label, On: slices.Contains(on, c.ID)})
	}

	return out
}

// formOf is the form for a service; the zero View is a new one.
func (h *Handlers) formOf(plan Plan, v myservices.View, chans []store.AlertChannel) serviceForm {
	f := serviceForm{Action: servicesPath, ID: "add", Name: v.Name, Address: v.Address, Text: v.ExpectText, All: len(v.Channels) == 0, Channels: pickChannels(chans, v.Channels)}

	fastest := LimitsFor(plan).FastestCheck
	every, after := max(5*time.Minute, fastest), myservices.FailAfter

	if v.ID != 0 {
		f.Action, f.ID = servicesPath+"/"+idText(v.ID), "edit"
		every, after = time.Duration(v.EveryS)*time.Second, v.FailAfter

		if v.ExpectStatus != 0 {
			f.Status = strconv.Itoa(v.ExpectStatus)
		}
	}

	f.setChoices(every, after, fastest)

	return f
}

func (f *serviceForm) setChoices(every time.Duration, after int, fastest time.Duration) {
	f.Every, f.FailAfter = nil, nil
	known := false

	for _, d := range myservices.Intervals {
		if d >= fastest || d == every {
			known = known || d == every
			f.Every = append(f.Every, option{Value: strconv.Itoa(int(d / time.Minute)), Label: "Every " + everyWords(d), On: d == every})
		}
	}

	if !known && every > 0 {
		// An interval from before the list; it stays until another is picked.
		f.Every = append(f.Every, option{Value: strconv.FormatFloat(every.Minutes(), 'f', -1, 64), Label: "Every " + incident.Human(every), On: true})
	}

	for n := myservices.MinFailAfter; n <= myservices.MaxFailAfter; n++ {
		f.FailAfter = append(f.FailAfter, option{Value: strconv.Itoa(n), Label: strconv.Itoa(n) + " failures in a row", On: n == after})
	}
}

// typed is the form as it was sent, to show it again with what is wrong.
func (f serviceForm) typed(ex *httpx.Exchange, plan Plan, failure string) serviceForm {
	in, _ := serviceInput(ex)

	f.Name, f.Address, f.Status, f.Text, f.Error = in.Name, in.Address, in.Status, in.Text, failure
	f.All = ex.Form.Get("to") != "picked"

	for i := range f.Channels {
		f.Channels[i].On = slices.Contains(ex.Form["channel"], idText(f.Channels[i].ID))
	}

	f.setChoices(in.Every, in.FailAfter, LimitsFor(plan).FastestCheck)

	return f
}

// serviceInput reads the form.
func serviceInput(ex *httpx.Exchange) (myservices.Input, error) {
	form := ex.Form
	in := myservices.Input{Name: form.Get("name"), Address: strings.TrimSpace(form.Get("address")), Status: form.Get("status"), Text: form.Get("text")}

	if m, err := strconv.ParseFloat(form.Get("every"), 64); err == nil && m > 0 && m <= 24*60 {
		in.Every = time.Duration(m * float64(time.Minute))
	}

	in.FailAfter, _ = strconv.Atoi(form.Get("fail_after"))

	picks, err := pickedChannels(ex)
	in.Channels = picks

	return in, err
}

func pickedChannels(ex *httpx.Exchange) ([]uint64, error) {
	if ex.Form.Get("to") != "picked" {
		return nil, nil
	}

	picks := parseIDs(ex.Form["channel"])
	if len(picks) == 0 {
		return nil, httpx.BadRequest("Pick at least one channel, or send the alerts to every channel.")
	}

	return picks, nil
}

func parseIDs(raw []string) []uint64 {
	var out []uint64

	for _, v := range raw {
		if id, err := strconv.ParseUint(v, 10, 64); err == nil && id != 0 && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}

	return out
}

func (h *Handlers) serviceChannels(ctx *gofr.Context, s *Session) ([]store.AlertChannel, error) {
	if h.d.Alerts == nil {
		return nil, nil
	}

	return h.d.Alerts.Channels(ctx, s.TeamID)
}

// servicesData fills the list for a page of the section. The search and the
// filter are read from the form: they are never in the address.
func (h *Handlers) servicesData(ctx *gofr.Context, s *Session, sec appPage, data map[string]any, note func(error)) {
	if h.d.My == nil || sec.Key != servicesSection.Key {
		return
	}

	ex := httpx.From(ctx)
	lim := LimitsFor(s.Plan)

	// The checks of model calls share the page and the allowance.
	data["ModelCalls"] = true
	data["ProProbes"] = LimitsFor(Pro).Services
	data["ProbeLimit"] = quantity(lim.Services, "service", "services")

	chans, err := h.serviceChannels(ctx, s)
	note(err)

	list, err := h.d.My.List(ctx, s.TeamID, string(s.Plan))
	note(err)

	v := &servicesView{
		Total: len(list), Limit: lim.Services, Used: len(list), Fastest: everyWords(lim.FastestCheck),
		Q: cut(strings.TrimSpace(ex.Form.Get("q")), searchMax), Add: h.formOf(s.Plan, myservices.View{}, chans),
	}

	if lim.PrivateProbes != 0 {
		if n, err := h.d.Store.CountPrivateTargets(ctx, s.TeamID); err == nil {
			v.Used, v.ChecksCount = n, n > len(list)
		}
	}

	v.Full = lim.Services != Unlimited && v.Used >= lim.Services

	if s.Plan == Free {
		v.MoreOnPro = strconv.Itoa(LimitsFor(Pro).Services) + " with Pro"
		if !h.caps.Live(FeaturePlanPro) {
			v.MoreOnPro += ", coming soon"
		}
	}

	v.EmailNote = emailNote(s.Plan)

	v.Apps, err = h.appViews(ctx, s)
	note(err)

	v.fill(h, list, chans, s, ex)

	// A host brought along from the public form.
	if host, err := netguard.Host(ex.Cookie(draftCookie)); err == nil && ex.Cookie(draftCookie) != "" {
		v.Add.Address, v.Open = "https://"+host, true

		h.clearCookie(ctx, draftCookie, "/")
	}

	data["My"] = v
}

func (v *servicesView) matches(m myservices.View) bool {
	if v.State != "" && m.Shown() != v.State {
		return false
	}

	q := strings.ToLower(v.Q)

	return q == "" || strings.Contains(strings.ToLower(m.Name), q) || strings.Contains(strings.ToLower(m.Address), q)
}

func (v *servicesView) fill(h *Handlers, list []myservices.View, chans []store.AlertChannel, s *Session, ex *httpx.Exchange) {
	for _, o := range serviceStates {
		if !slices.ContainsFunc(list, func(m myservices.View) bool { return m.Shown() == o.Value }) && ex.Form.Get("state") != o.Value {
			continue
		}

		if o.On = ex.Form.Get("state") == o.Value; o.On {
			v.State = o.Value
		}

		v.States = append(v.States, o)
	}

	v.Filtered = v.Q != "" || v.State != ""

	var match []myservices.View

	for _, m := range list {
		if v.matches(m) {
			match = append(match, m)
		}
	}

	// What needs a look comes first.
	slices.SortStableFunc(match, func(a, b myservices.View) int { return rank(a) - rank(b) })

	v.Matching = len(match)
	pages := max(1, (len(match)+ServicePage-1)/ServicePage)
	v.Page = 1

	if n, err := strconv.Atoi(ex.Form.Get("page")); err == nil {
		v.Page = min(max(n, 1), pages)
	}

	from := (v.Page - 1) * ServicePage
	to := min(from+ServicePage, len(match))
	v.From, v.To = from+1, to

	for _, m := range match[from:to] {
		v.Rows = append(v.Rows, h.serviceRow(m, chans, s))
	}

	if pages > 1 {
		for n := 1; n <= pages; n++ {
			v.Pages = append(v.Pages, servicePager{N: n, On: n == v.Page})
		}

		if v.Page > 1 {
			v.Prev = v.Page - 1
		}

		if v.Page < pages {
			v.Next = v.Page + 1
		}
	}
}

func rank(v myservices.View) int {
	switch v.Shown() {
	case "down":
		return 0
	case "unread":
		return 1
	}

	return 2
}

// withView renders the section with a change to what it shows.
func (h *Handlers) withView(ctx *gofr.Context, s *Session, failure error, change func(*servicesView)) (any, error) {
	data := map[string]any{}
	h.servicesData(ctx, s, servicesSection, data, func(error) {})

	if v, ok := data["My"].(*servicesView); ok {
		change(v)

		// A service's own page is that service alone.
		data["ModelCalls"] = v.One == nil
	}

	return h.dashboard(ctx, s, data, failure)
}

// ---- handlers ----

// ServiceFind is POST /app/services/find: the list, searched and filtered.
// It is a POST so that what was searched for is in no address.
func (h *Handlers) ServiceFind(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	return h.dashboard(ctx, s, nil, nil)
}

// ServiceAdd is POST /app/services.
func (h *Handlers) ServiceAdd(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	ex := httpx.From(ctx)

	var id uint64

	in, err := serviceInput(ex)
	if err == nil {
		id, err = h.addService(ctx, s, in)
	}

	if err != nil {
		// The form stays open, as it was filled in, with what is wrong.
		return h.withView(ctx, s, err, func(v *servicesView) {
			v.Add, v.Open = v.Add.typed(ex, s.Plan, h.visible(err)), true
		})
	}

	// Its page shows the first result, and what to do next.
	if _, err := h.firstCheck(ctx, s, id); err != nil {
		h.d.Logger.Errorf("account: the first check of a service: %v", err)
	}

	return redirect(servicesPath + "/" + idText(id) + "?msg=service_added")
}

// ServiceShow is GET /app/services/{id}.
func (h *Handlers) ServiceShow(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	return h.servicePage(ctx, s, nil)
}

// servicePage renders the page of the service the address names; failure is
// what went wrong with its form.
func (h *Handlers) servicePage(ctx *gofr.Context, s *Session, failure error) (any, error) {
	id, err := pathID(ctx)
	if err != nil {
		return h.noService(ctx, s)
	}

	v, err := h.d.My.Get(ctx, s.TeamID, string(s.Plan), id)
	if errors.Is(err, myservices.ErrNoSuch) {
		return h.noService(ctx, s)
	}

	if err != nil {
		return h.dashboard(ctx, s, nil, err)
	}

	chans, err := h.serviceChannels(ctx, s)
	if err != nil {
		return h.dashboard(ctx, s, nil, err)
	}

	days, outages, err := h.d.My.History(ctx, string(s.Plan), v)
	if err != nil {
		return h.dashboard(ctx, s, nil, err)
	}

	one := &serviceView{
		Row: h.serviceRow(v, chans, s), Host: v.Host(), Edit: h.formOf(s.Plan, v, chans), Proved: v.Live.Proved, Public: h.d.Public, PerDomain: myservices.PerDomain,
	}
	// The page that opens itself again is its own, with nothing typed on it.
	one.Row.Waiting = one.Row.Waiting && failure == nil && httpx.From(ctx).Path == servicesPath+"/"+idText(id)
	one.history(s, days, outages, ServiceLimits(string(s.Plan)).HistoryDays, h.d.Now())

	if p, ok := h.d.My.ProofFor(s.TeamID, v.Address); ok {
		one.Proof = &p
	}

	if one.Uses, err = h.usesOf(ctx, s, id); err != nil {
		return h.dashboard(ctx, s, nil, err)
	}

	one.Mail, one.CanTest = h.mailOf(ctx, s, v, chans), h.channelTest != nil

	ex := httpx.From(ctx)
	if failure != nil && ex.Form.Get("address") != "" {
		one.Edit = one.Edit.typed(ex, s.Plan, h.visible(failure))
	}

	return h.withView(ctx, s, failure, func(l *servicesView) { l.One = one })
}

func (h *Handlers) noService(ctx *gofr.Context, s *Session) (any, error) {
	return h.page(ctx, pageMessage, s, map[string]any{
		"Title": "This service is not here", "Body": "It may have been removed.", "Back": servicesPath, "BackTo": "See my services",
	}, myservices.ErrNoSuch)
}

// history fills the day strip, from the first day with a check, and the list
// of failures.
func (v *serviceView) history(s *Session, days []store.ServiceDay, outages []store.ServiceOutage, window int, now time.Time) {
	v.Window = "last " + strconv.Itoa(window) + " days"

	by, total := map[string]store.ServiceDay{}, myservices.Counts{}

	for _, d := range days {
		if d.Checks == 0 {
			continue
		}

		by[d.Day.UTC().Format(time.DateOnly)] = d
		total.Checks += d.Checks
		total.Answered += d.Answered
		total.NoReading += d.NoReading
	}

	v.Counts = answeredOf(total)

	if len(days) > 0 {
		for d := days[0].Day.UTC(); !d.After(now); d = d.AddDate(0, 0, 1) {
			x, ok := by[d.Format(time.DateOnly)]
			name := d.Format("2 Jan")

			if !ok {
				v.Bars = append(v.Bars, serviceBar{"none", name + ": no checks"})

				continue
			}

			c := myservices.Counts{Checks: x.Checks, Answered: x.Answered, NoReading: x.NoReading}
			v.Bars = append(v.Bars, serviceBar{barClass(c), name + ": " + answeredOf(c) + " answered"})

			row := serviceDay{Day: name, Answered: answeredOf(c), Median: "None"}
			if x.Answered > 0 {
				row.Median = strconv.Itoa(x.MedianMS) + " ms"
				v.Median = row.Median
			}

			v.Days = append(v.Days, row)
		}

		slices.Reverse(v.Days)
	}

	for _, o := range outages {
		x := serviceOutage{Started: s.When(o.StartedAt), Why: myservices.Why(o.Reason, o.Code)}

		switch {
		case o.EndedAt.IsZero():
			x.Lasted = incident.Human(now.Sub(o.StartedAt)) + " so far"
		case o.Cut:
			x.Lasted = "at least " + incident.Human(o.EndedAt.Sub(o.StartedAt)) + ", when we stopped checking it"
		default:
			x.Lasted = incident.Human(o.EndedAt.Sub(o.StartedAt))
		}

		v.Outages = append(v.Outages, x)
	}
}

// barClass colours a day: all answered, some failed, half or more failed, or
// nothing to go on.
func barClass(c myservices.Counts) string {
	failed := c.Checks - c.Answered - c.NoReading

	switch {
	case failed*2 >= c.Checks:
		return "bad"
	case failed > 0:
		return "some"
	case c.Answered == 0:
		return "none"
	}

	return "ok"
}

// ServiceEdit is POST /app/services/{id}.
func (h *Handlers) ServiceEdit(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	id, err := pathID(ctx)
	if err != nil {
		return h.noService(ctx, s)
	}

	in, err := serviceInput(httpx.From(ctx))
	if err == nil {
		err = h.d.My.Edit(ctx, s.TeamID, string(s.Plan), id, in)
	}

	h.audit(ctx, s, ActServiceEdit, targetService, id, "", err)

	if err != nil {
		return h.servicePage(ctx, s, err)
	}

	return redirect(servicesPath + "/" + idText(id) + "?msg=service_saved")
}

// serviceAct is a POST under one service that takes no answer but yes.
func (h *Handlers) serviceAct(action, notice string, do func(ctx context.Context, teamID uint64, ids []uint64) (int, error)) gofr.Handler {
	return func(ctx *gofr.Context) (any, error) {
		s, out, err := h.posted(ctx)
		if s == nil {
			return out, err
		}

		id, err := pathID(ctx)
		if err != nil {
			return h.noService(ctx, s)
		}

		_, err = do(ctx, s.TeamID, []uint64{id})
		h.audit(ctx, s, action, targetService, id, "", err)

		if err != nil {
			return h.servicePage(ctx, s, err)
		}

		return redirect(servicesPath + "/" + idText(id) + "?msg=" + notice)
	}
}

// ServiceDelete is POST /app/services/{id}/delete.
func (h *Handlers) ServiceDelete(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	id, err := pathID(ctx)
	if err == nil {
		_, err = h.d.My.Remove(ctx, s.TeamID, []uint64{id})
	}

	h.audit(ctx, s, ActServiceDelete, targetService, id, "", err)

	return h.done(ctx, s, "service_removed", err)
}

func (h *Handlers) askService() asker {
	return named("service", "Its checks, its alerts and its history go with it.", "Remove",
		func(ctx *gofr.Context, s *Session, id uint64) string {
			v, err := h.d.My.Get(ctx, s.TeamID, string(s.Plan), id)
			if err != nil {
				return ""
			}

			return v.Name
		})
}

// ServiceProve is POST /app/services/{id}/domain: it looks for the record
// that shows the domain is the team's.
func (h *Handlers) ServiceProve(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	id, err := pathID(ctx)
	if err != nil {
		return h.noService(ctx, s)
	}

	if err := h.d.My.Prove(ctx, s.TeamID, string(s.Plan), id); err != nil {
		return h.servicePage(ctx, s, err)
	}

	return redirect(servicesPath + "/" + idText(id) + "?msg=domain_proved")
}

// ServicePublic is POST /app/services/{id}/public: it takes the host, and
// nothing else of the service, to the public form.
func (h *Handlers) ServicePublic(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	id, err := pathID(ctx)
	if err != nil {
		return h.noService(ctx, s)
	}

	v, err := h.d.My.Get(ctx, s.TeamID, string(s.Plan), id)
	if err != nil {
		return h.noService(ctx, s)
	}

	httpx.From(ctx).SetCookie(&http.Cookie{
		Name: draftCookie, Value: v.Host(), Path: "/", HttpOnly: true, Secure: h.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(draftTTL / time.Second),
	})

	return redirect("/track")
}

// ServiceBulk is POST /app/services/bulk: pause, resume, remove, or pick the
// channels of, the services named by id, or with scope=all every one the
// search and the filter match now.
func (h *Handlers) ServiceBulk(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	form := httpx.From(ctx).Form
	action := form.Get("action")

	// The form's first button, which Enter on a checkbox presses.
	if action == "keep" {
		return h.dashboard(ctx, s, nil, nil)
	}

	list, err := h.d.My.List(ctx, s.TeamID, string(s.Plan))
	if err != nil {
		return h.done(ctx, s, "", err)
	}

	picked, err := pickServices(list, form.Get("scope") == "all", form.Get("q"), form.Get("state"), form["id"])
	if err != nil {
		return h.done(ctx, s, "", err)
	}

	ids := make([]uint64, len(picked))
	for i, v := range picked {
		ids[i] = v.ID
	}

	act, notice := "", ""

	switch action {
	case "pause":
		act, notice = ActServicePause, "services_paused"
		_, err = h.d.My.Pause(ctx, s.TeamID, ids)
	case "resume":
		act, notice = ActServiceResume, "services_resumed"
		_, err = h.d.My.Resume(ctx, s.TeamID, ids)
	case "remove", "channels":
		if form.Get("confirm") != "1" {
			return h.confirmServices(ctx, s, action, picked, ids, nil)
		}

		if action == "remove" {
			act, notice = ActServiceDelete, "services_removed"
			_, err = h.d.My.Remove(ctx, s.TeamID, ids)

			break
		}

		picks, perr := pickedChannels(httpx.From(ctx))
		if perr != nil {
			return h.confirmServices(ctx, s, action, picked, ids, perr)
		}

		act, notice = ActServiceEdit, "services_channels"
		_, err = h.d.My.SetChannels(ctx, s.TeamID, ids, picks)
	default:
		return h.done(ctx, s, "", httpx.BadRequest("Choose what to do with the services you picked."))
	}

	h.audit(ctx, s, act, targetService, 0, "", err)

	return h.done(ctx, s, notice, err)
}

// pickServices are the team's services a bulk request reaches.
func pickServices(list []myservices.View, all bool, q, state string, ids []string) ([]myservices.View, error) {
	want := parseIDs(ids)
	v := servicesView{Q: cut(strings.TrimSpace(q), searchMax), State: state}

	out := slices.DeleteFunc(slices.Clone(list), func(m myservices.View) bool {
		if all {
			return !v.matches(m)
		}

		return !slices.Contains(want, m.ID)
	})

	if len(out) == 0 {
		return nil, httpx.BadRequest("Pick at least one service.")
	}

	return out, nil
}

func (h *Handlers) confirmServices(ctx *gofr.Context, s *Session, action string, picked []myservices.View, ids []uint64, failure error) (any, error) {
	n := quantity(len(picked), "service", "services")
	c := &serviceConfirm{Action: action, IDs: ids, All: true}

	if action == "remove" {
		c.Title, c.Button = "Remove "+n+"?", "Remove "+n
		c.Body = "Their checks, alerts and history go with them."
		if len(picked) == 1 {
			c.Body = "Its checks, alerts and history go with it."
		}
	} else {
		c.Title, c.Button = "Where should these alerts go?", "Save"
		if len(picked) == 1 {
			c.Title = "Where should its alerts go?"
		}

		chans, err := h.serviceChannels(ctx, s)
		if err != nil {
			return h.done(ctx, s, "", err)
		}

		c.Channels = pickChannels(chans, nil)
		c.All = httpx.From(ctx).Form.Get("to") != "picked"
	}

	for _, v := range picked[:min(len(picked), confirmNames)] {
		c.Names = append(c.Names, v.Name)
	}

	c.More = len(picked) - len(c.Names)

	return h.withView(ctx, s, failure, func(v *servicesView) { v.Confirm = c })
}

// ---- the API ----

// ServiceJSON is one of a team's own services as the API gives it. There is
// no "status" and no "uptime": a website check knows neither.
type ServiceJSON struct {
	ID          uint64     `json:"id"`
	Name        string     `json:"name"`
	Address     string     `json:"address"`
	State       string     `json:"state"`
	Since       *time.Time `json:"since,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	EveryS      int        `json:"every_seconds"`
	Checks24h   int        `json:"checks_24h"`
	Answered24h int        `json:"answered_24h"`
	LastCheck   *time.Time `json:"last_checked_at,omitempty"`
}

// apiStates are the words of the API for what the pages show.
var apiStates = map[string]string{
	"down": "not_answering", "unread": "no_reading", "plan": "not_in_plan", "owner": "owner_refused",
}

// ServicesJSON lists a team's own services for its API key; ok is false where
// My services is off.
func (h *Handlers) ServicesJSON(ctx context.Context, teamID uint64, plan Plan) (out []ServiceJSON, ok bool, err error) {
	if h.d.My == nil {
		return nil, false, nil
	}

	list, err := h.d.My.List(ctx, teamID, string(plan))
	if err != nil {
		return nil, true, err
	}

	opt := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}

		t = t.UTC()

		return &t
	}

	out = make([]ServiceJSON, 0, len(list))

	for _, v := range list {
		shown := v.Shown()
		c := myservices.Last24(v.Live.Hours, h.d.Now())

		j := ServiceJSON{
			ID: v.ID, Name: v.Name, Address: v.Address, State: shown, EveryS: int(v.Live.Every / time.Second),
			Checks24h: c.Checks, Answered24h: c.Answered, LastCheck: opt(v.Live.LastAt),
		}

		if w, renamed := apiStates[shown]; renamed {
			j.State = w
		}

		switch shown {
		case "answering", "down", "unread":
			j.Since = opt(v.Live.Since)
		case "paused":
			j.Since = opt(v.PausedAt)
		}

		if shown == "down" || shown == "unread" {
			j.Reason = v.Live.Reason
		}

		out = append(out, j)
	}

	return out, true, nil
}

// emailNote is what a day's email holds, said where a service is added.
func emailNote(plan Plan) string {
	return "Alerts go out at once: up to " + strconv.Itoa(LimitsFor(plan).OwnEmails) + " emails a day, and no limit on Slack, Discord, Google Chat and webhooks."
}
