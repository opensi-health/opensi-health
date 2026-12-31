package web

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/usage"
)

// /admin/usage: what people use, how far they come, and whether they come
// back. The figures are of package usage and of the database (store.Usage);
// here they get their words. A small number is written as it is: "2 of 3", and
// never 67%.

const usagePath = "/admin/usage"

// UsageDays and UsageActive are how long the counts and the days on which an
// account was used are kept, for the privacy page.
func (p *Page) UsageDays() int   { return usage.Keep }
func (p *Page) UsageActive() int { return usage.KeepActive }

// usageDays are the lengths the page offers.
var usageDays = []int{7, 30, 90}

const (
	// shareFrom is how many it takes for a share to say more than the two
	// numbers, and stopFrom for a place where most stop to be no accident.
	shareFrom = 20
	stopFrom  = 10
	// usedShown is how many features the list shows at first.
	usedShown = 8
)

// usageFigure is a number with the one of the period before.
type usageFigure struct {
	Name, Value, Before string
}

// usageRow is a feature that was used.
type usageRow struct {
	Name, Value, Change, Note string
	N                         int
	Bar                       int // percent of the most used
}

// usageStep is a step of a way.
type usageStep struct {
	Name, Value, Went string
	Bar               int
	Stop              bool // most who stop, stop before it
	Later             bool // counted from accounts, not visits
}

type usageWay struct {
	Name  string
	Steps []usageStep
	Few   bool // too few to say where most stop
	Empty bool
}

type usageWeek struct {
	Label, Value string
}

// besideBefore says how a figure stands to the one before: "5 before", or that
// there is none.
func besideBefore(before int, known bool) string {
	if !known {
		return ""
	}

	return Num(before) + " before"
}

// change is the difference in a list, where "before" stands over the column.
func change(p store.Pair, known bool) string {
	switch d := p.Now - p.Before; {
	case !known:
		return ""
	case d == 0:
		return "same"
	case d > 0:
		return "+" + Num(d)
	default:
		return "−" + Num(-d)
	}
}

// went says how many of the step before went on, beside their number: the
// share, or of how few they are.
func went(got, of int) string {
	switch {
	case of == 0:
		return ""
	case of < shareFrom:
		return "of " + Num(of)
	}

	return fmt.Sprintf("%.0f%%", 100*float64(got)/float64(of))
}

// backOf is "3 of 8".
func backOf(wk store.UsageWeek) string {
	if wk.Active == 0 {
		return ""
	}

	return Num(wk.Back) + " of " + Num(wk.Active)
}

func barOf(n, of int) int {
	if of <= 0 || n <= 0 {
		return 0
	}

	return max(1, min(100, n*100/of))
}

var usageUnits = map[usage.Unit][2]string{usage.Visits: {"visit", "visits"}, usage.Callers: {"program", "programs"}}

// adminUsage is GET /admin/usage.
func (w *Web) adminUsage(ctx *gofr.Context) (any, error) {
	v, page, err := w.adminViewer(ctx)
	if page != nil || err != nil {
		return page, err
	}

	if w.Usage == nil {
		return w.fail(ctx, httpx.NotFound("There is nothing here."))
	}

	days := usageDays[0]
	if n, _ := strconv.Atoi(httpx.From(ctx).Query.Get("days")); slices.Contains(usageDays, n) {
		days = n
	}

	p := w.page(titled("Admin: Usage"), "What people use on OpenSI Health.", usagePath)
	p.Viewer, p.Nav, p.Section = v, "admin", "admin-usage"
	noStats(p)

	data := map[string]any{"Days": days, "Ranges": usageDays}
	p.D = data

	if w.ChatView != nil {
		if chat, err := w.ChatView(ctx); err == nil {
			data["Chat"] = chat
		} else {
			ctx.Logger.Errorf("admin: the chat: %v", err)
		}
	}

	u, err := w.Usage(ctx, days)
	if err != nil {
		ctx.Logger.Errorf("admin: usage: %v", err)
		httpx.From(ctx).SetStatus(http.StatusServiceUnavailable)

		data["Error"] = "The numbers could not be read just now. Try again in a minute."

		return w.private(ctx, "admin_usage", p)
	}

	w.usageData(p, data, u, days)

	return w.private(ctx, "admin_usage", p)
}

func (w *Web) usageData(p *Page, data map[string]any, u store.Usage, days int) {
	began := u.Counts[usage.VisitKey].Since
	// The period before is there to compare with only when all of it was counted.
	known := func(c store.UsageCount) bool { return !c.Since.IsZero() && !c.Since.After(u.From.AddDate(0, 0, -days)) }

	visits := u.Counts[usage.VisitKey]
	figures := []usageFigure{
		{"Visits by people", Num(visits.Now), besideBefore(visits.Before, known(visits))},
		{"New accounts", Num(u.Accounts.Now), besideBefore(u.Accounts.Before, true)},
		{"Accounts that set an alert", Num(u.AlertTeams.Now), besideBefore(u.AlertTeams.Before, true)},
		{"Own services added", Num(u.Own.Added.Now), besideBefore(u.Own.Added.Before, true)},
		{"Paying accounts", Num(u.Paying), ""},
	}

	switch pay := &figures[4]; {
	case u.Sold.Now > 0:
		pay.Before = "+" + Num(u.Sold.Now) + " in this time"
	case !p.Can("plan_pro") && u.Paying == 0:
		pay.Before = "Pro isn’t on sale yet"
	default:
		pay.Before = "none new"
	}

	used, unused := usedFeatures(u, known, days)

	data["Figures"], data["Used"], data["Unused"] = figures, used, unused
	data["Shown"] = min(usedShown, len(used))
	data["Began"] = began
	// How many whole or begun days of the period were counted.
	if !began.IsZero() && began.After(u.From) {
		data["Counted"] = int(p.Now.UTC().Truncate(24*time.Hour).Sub(began)/(24*time.Hour)) + 1
	}

	data["Ways"] = usageWays(u)
	data["Left"] = u.Left
	data["PerNetwork"] = usage.PerNetwork
	data["Full"] = u.Counts["full"].Now > 0

	// The newest week that has had its next is the answer, and the ones
	// before stand under it.
	if n := len(u.Weeks) - 1; n >= 0 {
		data["Active"], data["Back"], data["Week"] = u.Weeks[n].Active, u.Weeks[n].Back, u.Weeks[n].From.Format("2 January")

		var weeks []usageWeek
		for _, wk := range slices.Backward(u.Weeks[:n]) {
			weeks = append(weeks, usageWeek{Label: wk.From.Format("2 Jan"), Value: backOf(wk)})
		}

		data["Weeks"] = weeks
	}

	uses, unnamed := w.usesNamed(u.Own.Uses)
	data["Own"], data["OwnEvery"], data["OwnUses"], data["OwnOthers"] = u.Own, everyOf(u.Own.Every), uses, unnamed+u.Own.OtherUses
	data["Nothing"] = visits.Now == 0 && len(used) == 0 && u.Accounts.Now == 0 && u.Own.Services == 0
}

// usedFeatures ranks what was used by how many used it, and names the rest.
func usedFeatures(u store.Usage, known func(store.UsageCount) bool, days int) (used []usageRow, unused []string) {
	add := func(name string, n store.Pair, one, more, note string, before bool) {
		if n.Now == 0 {
			unused = append(unused, name)

			return
		}

		used = append(used, usageRow{Name: name, N: n.Now, Value: Count(n.Now, one, more), Change: change(n, before), Note: note})
	}

	for _, f := range usage.Features {
		c, note := u.Counts[f.Key], ""
		if f.Unit == usage.Callers {
			if n := u.Counts[f.Key+usage.AnswersSuffix].Now; n > c.Now {
				note = Count(n, "answer", "answers")
			}
		}

		// Not one day of it was counted: that is not "nobody".
		if c.Since.IsZero() {
			continue
		}

		add(f.Name, c.Pair, usageUnits[f.Unit][0], usageUnits[f.Unit][1], note, known(c))
	}

	for _, k := range [][2]string{{"email", "Alerts by email"}, {"slack", "Alerts in Slack"}, {"discord", "Alerts in Discord"}, {"webhook", "Alerts in Google Chat or to a webhook"}} {
		add(k[1], u.Places[k[0]], "account", "accounts", "", true)
	}

	on := func(n int, words string) string {
		if n == 0 {
			return ""
		}

		return Num(n) + " " + words
	}

	// The days on which a service was checked are kept for a time: of a longer
	// period than half of it, the one before is not all there.
	add("My services", u.OwnTeams, "account", "accounts", "", time.Duration(2*days)*24*time.Hour <= myservices.Keep)
	add("SI apps connected", u.Apps, "person", "people", on(u.AppsOn, "have one now"), true)
	add("The weekly email", u.Weekly, "sign-up", "sign-ups", on(u.WeeklyOn, "get it now"), true)
	add("Report an issue or Talk to us", u.Letters, "message", "messages", "", true)
	add("Waitlists", u.Waitlist, "person", "people", "", true)

	slices.SortStableFunc(used, func(a, b usageRow) int { return cmp.Compare(b.N, a.N) })

	for i := range used {
		used[i].Bar = barOf(used[i].N, used[0].N)
	}

	return used, unused
}

// usageWays writes the ways: the steps of visits, and the last one, which
// happens later or elsewhere and is of accounts.
func usageWays(u store.Usage) []usageWay {
	later := map[string]usageStep{
		"alerts": {Name: "Got a first alert", Value: Num(u.Alerted.Got), Went: ofAccounts(u.Alerted, "account that set one", "accounts that set one")},
		"pay":    {Name: "Paid", Value: Num(u.Sold.Now)},
		"add":    {Name: "Showed that it is theirs", Value: Num(u.SiteMine.Got), Went: ofAccounts(u.SiteMine, "new page", "new pages")},
		"ai":     {Name: "Used it since", Value: Num(u.AppUsed.Got), Went: ofAccounts(u.AppUsed, "app connected", "apps connected")},
		"own":    {Name: "First check done", Value: Num(u.Checked.Got), Went: ofAccounts(u.Checked, "service added", "services added")},
	}

	out := make([]usageWay, 0, len(usage.Ways))

	for _, way := range usage.Ways {
		w := usageWay{Name: way.Name}
		n := make([]int, len(way.Steps))

		for i := range way.Steps {
			n[i] = u.Counts[usage.StepKey(way.Key, i+1)].Now
		}

		// Where most of those who stop do.
		stop := 0

		for i := 1; i < len(n); i++ {
			if lost := n[i-1] - n[i]; lost > 0 && (stop == 0 || lost > n[stop-1]-n[stop]) {
				stop = i
			}
		}

		for i, s := range way.Steps {
			step := usageStep{Name: s.Name, Value: Num(n[i]), Bar: barOf(n[i], n[0]), Stop: i == stop && stop > 0 && n[0] >= stopFrom}
			if i > 0 {
				step.Went = went(n[i], n[i-1])
			}

			w.Steps = append(w.Steps, step)
		}

		last := later[way.Key]
		last.Later = true
		w.Steps = append(w.Steps, last)
		w.Few = n[0] > 0 && n[0] < stopFrom
		w.Empty = n[0] == 0 && last.Value == "0"

		out = append(out, w)
	}

	return out
}

func ofAccounts(t store.Then, one, more string) string {
	if t.Of == 0 {
		return ""
	}

	return "of " + Count(t.Of, one, more)
}

// everyOf writes how often people's own services are checked: "3 every 5 min".
func everyOf(m map[time.Duration]int) string {
	keys := make([]time.Duration, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}

	slices.Sort(keys)

	out := ""

	for i, k := range keys {
		if i > 0 {
			out += ", "
		}

		every := "every " + Span(k)
		if k == time.Minute {
			every = "every minute"
		}

		out += Num(m[k]) + " " + every
	}

	return out
}

// usesNamed gives the listed services their names, and says how many are not
// listed any more.
func (w *Web) usesNamed(uses []store.UsageUse) (out string, gone int) {
	for _, x := range uses {
		name := ""
		if s := w.Config.Get().Catalog.ServiceByID(x.Service); s != nil {
			name = s.Name
		}

		if name == "" {
			gone++

			continue
		}

		if out != "" {
			out += ", "
		}

		out += name + " (" + Num(x.Accounts) + ")"
	}

	return out, gone
}
