package account

import (
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The alerts table: its search, filters and pages, and what can be done to
// many alerts at once.

const (
	// AlertPage is the alerts on one page of the table, OverviewAlerts those
	// the overview shows before it links to the rest.
	AlertPage      = 25
	OverviewAlerts = 5
	// MaxBulkIDs is the most alerts one bulk request may name or reach.
	MaxBulkIDs = 500
	// confirmNames is how many alerts a confirmation names.
	confirmNames = 5
	searchMax    = 100
)

// option is one choice of a filter.
type option struct {
	Value, Label string
	On           bool
}

// statusFilters are the values ?status= takes.
var statusFilters = []option{
	{Value: "problem", Label: "Has a problem"},
	{Value: status.Degraded.Slug(), Label: status.Degraded.Label()},
	{Value: status.Partial.Slug(), Label: status.Partial.Label()},
	{Value: status.Major.Slug(), Label: status.Major.Label()},
	{Value: status.Operational.Slug(), Label: status.Operational.Label()},
	{Value: status.NoData.Slug(), Label: status.NoData.Label()},
}

// alertQuery is what the alerts page is showing, as its address carries it.
type alertQuery struct {
	Q, Status, Category string
	Page                int
}

// alertQueryOf reads the address. A value that means nothing is left out.
func alertQueryOf(v url.Values) alertQuery {
	q := alertQuery{Q: cut(strings.TrimSpace(v.Get("q")), searchMax), Page: 1}

	if st := v.Get("status"); slices.ContainsFunc(statusFilters, func(o option) bool { return o.Value == st }) {
		q.Status = st
	}

	if c := catalog.Category(v.Get("category")); slices.Contains(catalog.Categories, c) {
		q.Category = string(c)
	}

	if n, err := strconv.Atoi(v.Get("page")); err == nil && n > 1 {
		q.Page = n
	}

	return q
}

func (q alertQuery) encode() string {
	v := url.Values{}

	for k, s := range map[string]string{"q": q.Q, "status": q.Status, "category": q.Category} {
		if s != "" {
			v.Set(k, s)
		}
	}

	if q.Page > 1 {
		v.Set("page", strconv.Itoa(q.Page))
	}

	return v.Encode()
}

// at is path with the query on it.
func (q alertQuery) at(path string) string {
	if e := q.encode(); e != "" {
		return path + "?" + e
	}

	return path
}

func (q alertQuery) filtered() bool { return q.Q != "" || q.Status != "" || q.Category != "" }

func (q alertQuery) matches(a alertView) bool {
	if q.Q != "" && !strings.Contains(a.Terms, strings.ToLower(q.Q)) {
		return false
	}

	if q.Category != "" && string(a.Category) != q.Category {
		return false
	}

	st := status.NoData
	if a.Status != nil {
		st = *a.Status
	}

	switch q.Status {
	case "":
		return true
	case "problem":
		return st.Bad()
	}

	return st.Slug() == q.Status
}

// quietRules are the rules, by ID, that a plan keeps but does not send, as the
// dispatcher decides it (store.MatchingRules): a service is as old as its
// first rule, and only the oldest the plan allows alert. sent is the services
// that still do.
func quietRules(p Plan, rules []store.AlertRule) (quiet map[uint64]bool, sent map[uint32]bool) {
	first := map[uint32]uint64{}
	for _, r := range rules {
		if !r.Enabled {
			continue
		}

		if id, ok := first[r.ServiceID]; !ok || r.ID < id {
			first[r.ServiceID] = r.ID
		}
	}

	oldest := make([]uint32, 0, len(first))
	for id := range first {
		oldest = append(oldest, id)
	}

	sort.Slice(oldest, func(i, j int) bool { return first[oldest[i]] < first[oldest[j]] })

	active := map[uint32]bool{}
	for i, id := range oldest {
		active[id] = AlertActive(p, i+1)
	}

	quiet, sent = map[uint64]bool{}, map[uint32]bool{}

	for _, r := range rules {
		if !r.Enabled {
			continue
		}

		if !active[r.ServiceID] || (r.Kind == store.RuleDrift && CanUseDriftAlerts(p) != nil) {
			quiet[r.ID] = true
		} else {
			sent[r.ServiceID] = true
		}
	}

	return quiet, sent
}

// alertViews are a team's rules as the table shows them: those with a problem
// first, the worst first, then by name.
// quiet are the rules, by ID, that the plan does not send.
func (h *Handlers) alertViews(rules []store.AlertRule, chans []store.AlertChannel, quiet map[uint64]bool, names map[uint32]string, services []ServiceRef) []alertView {
	category, mark, slug, other := map[uint32]catalog.Category{}, map[uint32]string{}, map[uint32]string{}, map[uint32][]string{}
	for _, ref := range services {
		category[ref.ID], mark[ref.ID], slug[ref.ID], other[ref.ID] = ref.Category, ref.Mark, ref.Slug, ref.Aliases
	}

	out := make([]alertView, 0, len(rules))

	for _, r := range rules {
		name := names[r.ServiceID]
		if name == "" {
			name = "Service " + strconv.FormatUint(uint64(r.ServiceID), 10)
		}

		v := alertView{ID: r.ID, Service: name, Category: category[r.ServiceID], Mark: mark[r.ServiceID], Slug: slug[r.ServiceID], Kind: r.Kind,
			MinSeverity: alertFrom(status.Status(r.MinSeverity)),
			Quiet:       quiet[r.ID],
			Paused:      !r.Enabled,
			Terms:       searchTerms(name, other[r.ServiceID])}
		if st, ok := h.shownNow(r.ServiceID); ok {
			v.Status = &st
		}

		v.To, v.Nowhere = sentTo(r.Channels, chans)

		// No channel it goes to works: the page says so, and why.
		goes := slices.DeleteFunc(slices.Clone(chans), func(c store.AlertChannel) bool { return r.Channels != nil && !slices.Contains(r.Channels, c.ID) })
		if len(chans) > 0 && len(reached(goes)) == 0 {
			v.To, v.Nowhere = "Nowhere", true

			if slices.ContainsFunc(goes, func(c store.AlertChannel) bool { return !c.Enabled && !c.Left }) {
				v.To = "Nowhere, paused"
			}
		}

		out = append(out, v)
	}

	trouble := func(a alertView) status.Status {
		if a.Status != nil && a.Status.Bad() {
			return *a.Status
		}

		return 0
	}

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if ta, tb := trouble(a), trouble(b); ta != tb {
			return ta > tb
		}

		if na, nb := strings.ToLower(a.Service), strings.ToLower(b.Service); na != nb {
			return na < nb
		}

		// The status alert before the drift alert of one service.
		return a.Kind == store.RuleStatus && b.Kind != store.RuleStatus
	})

	return out
}

// presentCategories are the categories of items, in the order and by the
// names /tools uses.
func presentCategories[T any](items []T, of func(T) catalog.Category) []option {
	var out []option

	for _, c := range catalog.Categories {
		if slices.ContainsFunc(items, func(i T) bool { return of(i) == c }) {
			out = append(out, option{Value: string(c), Label: c.Plural()})
		}
	}

	return out
}

// pageLink is one page number of the pager.
type pageLink struct {
	N   int
	URL string
	On  bool
}

// alertList is the alerts table as it is shown.
type alertList struct {
	Rows []alertView
	// Total is every alert, Matching those the search and filters leave.
	Total, Matching int
	From, To        int
	Page, Pages     int
	Prev, Next      string
	Links           []pageLink
	Q               string
	Filtered        bool
	Statuses        []option
	Categories      []option
	// Query is the address's own, to put on the forms: "?q=…" or "".
	Query string
}

// EditURL is this page of the list with the panel that edits one alert open.
func (l alertList) EditURL(id uint64) string {
	at := "/app/alerts?"
	if l.Query != "" {
		at = "/app/alerts" + l.Query + "&"
	}

	return at + "edit=" + strconv.FormatUint(id, 10)
}

// listAlerts cuts the sorted alerts into what the address asks for. The
// overview shows the first few of them all.
func listAlerts(all []alertView, q alertQuery, overview bool) alertList {
	if overview {
		return alertList{Rows: all[:min(len(all), OverviewAlerts)], Total: len(all)}
	}

	l := alertList{Total: len(all), Q: q.Q, Filtered: q.filtered()}

	var match []alertView

	for _, a := range all {
		if q.matches(a) {
			match = append(match, a)
		}
	}

	l.Matching = len(match)
	l.Pages = max(1, (len(match)+AlertPage-1)/AlertPage)
	// A page past the end is the last one: an alert removed, or an old link.
	q.Page = min(q.Page, l.Pages)
	l.Page = q.Page

	from := (q.Page - 1) * AlertPage
	to := min(from+AlertPage, len(match))
	l.Rows, l.From, l.To = match[from:to], from+1, to

	if l.Pages > 1 {
		at := func(n int) string {
			p := q
			p.Page = n

			return p.at("/app/alerts")
		}

		if q.Page > 1 {
			l.Prev = at(q.Page - 1)
		}

		if q.Page < l.Pages {
			l.Next = at(q.Page + 1)
		}

		for n := 1; n <= l.Pages; n++ {
			l.Links = append(l.Links, pageLink{N: n, URL: at(n), On: n == q.Page})
		}
	}

	if e := q.encode(); e != "" {
		l.Query = "?" + e
	}

	for _, o := range statusFilters {
		o.On = o.Value == q.Status
		l.Statuses = append(l.Statuses, o)
	}

	l.Categories = presentCategories(all, func(a alertView) catalog.Category { return a.Category })
	for i := range l.Categories {
		l.Categories[i].On = l.Categories[i].Value == q.Category
	}

	return l
}

// pausedName is a channel's name, saying when it is paused.
func pausedName(c store.AlertChannel) string {
	if !c.Enabled && !c.Left {
		return ChannelName(c) + " (paused)"
	}

	return ChannelName(c)
}

// reached is the channels something is sent to: all but the paused ones and
// the email of people who left the team.
func reached(chans []store.AlertChannel) []store.AlertChannel {
	return slices.DeleteFunc(slices.Clone(chans), func(c store.AlertChannel) bool { return c.Left || !c.Enabled })
}

// alertDelivery says, for the plan and the channels the team has, what is
// sent when a service's official status changes.
func alertDelivery(s *Session, chans []store.AlertChannel, hasAlerts bool) string {
	had, paused := len(chans), slices.ContainsFunc(chans, func(c store.AlertChannel) bool { return !c.Enabled && !c.Left })
	chans = reached(chans)

	instant := InstantEmail(s.Plan)

	const (
		weEmail  = "We email %s when a service you pick has a problem, and again when it is over."
		weDigest = "Once a day we email %s what happened at the services you pick."
	)

	email := weDigest
	if instant {
		email = weEmail
	}

	if len(chans) == 0 {
		if paused {
			return "Your channels are paused, so no alert is sent. Resume one under Channels."
		}

		if hasAlerts && had > 0 {
			return "No alert is sent: your channels go only to people who left the team. Add one under Channels."
		}

		if hasAlerts {
			return "You have no channel, so no alert is sent. Add one under Channels."
		}

		return fmt.Sprintf(email, s.AlertAddress())
	}

	var (
		hasEmail bool
		names    []string
	)

	for _, c := range chans {
		if c.Kind == ChannelEmail {
			hasEmail = true

			continue
		}

		name := ChannelLabel(c.Kind, c.Target)
		if name == "Webhook" {
			name = "your webhook"
		}

		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	switch {
	case len(names) == 0:
		return fmt.Sprintf(email, "you")
	case hasEmail && instant:
		names = append([]string{"your email"}, names...)
	}

	list := names[0]
	if n := len(names); n > 1 {
		list = strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}

	said := "When a service has a problem we tell " + list + " at once, and again when it is over."
	if hasEmail && !instant {
		said += " Email comes once a day."
	}

	return said
}

// noticeOf is the message a redirect asked for. The two that count take the
// number from the address; the words are ours.
func noticeOf(q url.Values) string {
	msg := q.Get("msg")

	n, err := strconv.Atoi(q.Get("n"))
	if err == nil && n >= 0 && n <= MaxBulkIDs {
		switch msg {
		case "alerts_removed":
			return quantity(n, "alert", "alerts") + " removed."
		case "alerts_back":
			if n == 0 {
				return "You had added it again already."
			}

			return quantity(n, "alert", "alerts") + " put back."
		case "alerts_changed":
			return "“Alert me about” changed for " + quantity(n, "alert", "alerts") + "."
		}
	}

	return notices[msg]
}

// ---- many at once ----

// confirmRemove is the question asked before the alerts that were picked go.
type confirmRemove struct {
	Count, More int
	Names       []string
	IDs         []uint64
	// Changed says that what matches is no longer what the page showed.
	Changed string
	// Query is the address's own, as on alertList.
	Query string
}

// AlertBulk is POST /app/alerts/bulk: remove, or change "Alert me about" of, the
// alerts named by id, or with scope=all every alert the address's search and
// filters match now.
func (h *Handlers) AlertBulk(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	if h.d.Alerts == nil {
		return h.done(ctx, s, "", errNoAlerts)
	}

	form := httpx.From(ctx).Form
	action := form.Get("action")
	sev := status.Parse(form.Get("min_severity"))

	// The form's first button, which Enter on a checkbox presses.
	if action == "keep" {
		return h.done(ctx, s, "", nil)
	}

	switch {
	case action != "remove" && action != "severity":
		return h.done(ctx, s, "", httpx.BadRequest("Choose what to do with the alerts you picked."))
	case action == "severity" && (sev < status.Degraded || sev > status.Major):
		return h.done(ctx, s, "", httpx.BadRequest("Choose what to be alerted about."))
	}

	// The team's own rules are read once; what a request names beyond them,
	// another team's or one already gone, is not touched.
	rules, err := h.d.Alerts.Rules(ctx, s.TeamID)
	if err != nil {
		return h.done(ctx, s, "", err)
	}

	all := form.Get("scope") == "all"

	picked, err := h.pickRules(ctx, rules, all)
	if err != nil {
		return h.done(ctx, s, "", err)
	}

	if action == "severity" {
		return h.changeSeverity(ctx, s, picked, sev)
	}

	// "All matching" is confirmed whatever the form says: the question
	// carries the IDs, so that what goes is what was counted.
	if len(picked) > 0 && (all || form.Get("confirm") != "1") {
		return h.askRemove(ctx, s, picked)
	}

	return h.removeRules(ctx, s, picked)
}

// pickRules are the team's rules a bulk request reaches.
func (h *Handlers) pickRules(ctx *gofr.Context, rules []store.AlertRule, all bool) ([]store.AlertRule, error) {
	want := map[uint64]bool{}

	if all {
		names, services := h.serviceNames()
		q := alertQueryOf(httpx.From(ctx).Query)

		for _, a := range h.alertViews(rules, nil, nil, names, services) {
			if q.matches(a) {
				want[a.ID] = true
			}
		}
	} else {
		ids := httpx.From(ctx).Form["id"]
		if len(ids) > MaxBulkIDs {
			return nil, tooMany()
		}

		if len(ids) == 0 {
			return nil, httpx.BadRequest("Pick at least one alert.")
		}

		for _, v := range ids {
			if id, err := strconv.ParseUint(v, 10, 64); err == nil {
				want[id] = true
			}
		}
	}

	if len(want) > MaxBulkIDs {
		return nil, tooMany()
	}

	var out []store.AlertRule

	for _, r := range rules {
		if want[r.ID] {
			out = append(out, r)
		}
	}

	return out, nil
}

func tooMany() error {
	return httpx.BadRequest("That is more than 500 alerts. Narrow the search, or do it in parts.")
}

var errNoSuchAlert = httpx.NotFound("That alert is not here any more.")

func (h *Handlers) askRemove(ctx *gofr.Context, s *Session, picked []store.AlertRule) (any, error) {
	names, _ := h.serviceNames()
	c := confirmRemove{Count: len(picked)}

	for _, r := range picked {
		c.IDs = append(c.IDs, r.ID)

		if len(c.Names) < confirmNames {
			name := names[r.ServiceID]
			if name == "" {
				name = "Service " + strconv.FormatUint(uint64(r.ServiceID), 10)
			}

			if r.Kind == store.RuleDrift {
				name += " (model drift)"
			}

			c.Names = append(c.Names, name)
		}
	}

	c.More = c.Count - len(c.Names)

	form := httpx.From(ctx).Form
	if shown, err := strconv.Atoi(form.Get("shown")); err == nil && form.Get("scope") == "all" && shown != c.Count {
		c.Changed = quantity(c.Count, "alert matches", "alerts match") + " now, not " + strconv.Itoa(shown) + "."
	}

	if e := alertQueryOf(httpx.From(ctx).Query).encode(); e != "" {
		c.Query = "?" + e
	}

	return h.dashboard(ctx, s, map[string]any{"Confirm": c}, nil)
}

func (h *Handlers) removeRules(ctx *gofr.Context, s *Session, picked []store.AlertRule) (any, error) {
	fits := h.fitsBack(ctx, s, ruleIDs(picked))

	n, undo, err := h.RemoveAlerts(ctx, s, ruleIDs(picked))
	if err != nil {
		return h.done(ctx, s, "", err)
	}

	// No Undo where the plan would refuse it.
	if !fits {
		undo = 0
	}

	if !automated(ctx) {
		h.track(s, "alert_rule_deleted", nil)
	}

	return h.done(ctx, s, undoNotice("alerts_removed&n="+strconv.Itoa(n), undo), nil)
}

func (h *Handlers) changeSeverity(ctx *gofr.Context, s *Session, picked []store.AlertRule, sev status.Status) (any, error) {
	n, err := 0, error(nil)

	if len(picked) > 0 {
		n, err = h.d.Alerts.SetRuleSeverity(ctx, s.TeamID, ruleIDs(picked), sev)
	}

	if err == nil && n == 0 {
		err = errNoSuchAlert
	}

	if err != nil {
		h.audit(ctx, s, ActAlertSeverity, targetAlert, 0, "", err)

		return h.done(ctx, s, "", err)
	}

	// A row for each alert that changed, not for one already set so.
	changed := slices.DeleteFunc(slices.Clone(picked), func(r store.AlertRule) bool { return r.MinSeverity == uint8(sev) })
	h.auditRules(ctx, s, ActAlertSeverity, changed, Detail{To: sev.Label()})
	h.tellOngoing(ctx, s, slices.DeleteFunc(changed, func(r store.AlertRule) bool { return r.MinSeverity < uint8(sev) }))

	return h.done(ctx, s, "alerts_changed&n="+strconv.Itoa(n), nil)
}

func ruleIDs(rules []store.AlertRule) []uint64 {
	ids := make([]uint64, len(rules))
	for i, r := range rules {
		ids[i] = r.ID
	}

	return ids
}
