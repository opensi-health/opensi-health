package web

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/vitals"
)

// The operators' overview: what waits for the person who runs this, how the
// server is doing, and how much of the site is in use. What only goes on, a
// provider's own incident for one, is apart from what needs somebody.

// need is one thing for a person to do something about.
type need struct {
	Pill, Tone   string
	Title, Text  string
	Links        []Crumb // the services it is about
	More         int     // how many Links leave out
	Href, Action string
	// Told: there is nothing to do about it, so it is not counted.
	Told bool
}

// unreadFor is how long a status page is out of reach before it is a person's
// to look at: a page that misses a reading or two comes back by itself.
const unreadFor = time.Hour

// firstRound is how long after a start the first checks may take to begin.
const firstRound = 3 * time.Minute

// namedMost is how many services one line names.
const namedMost = 6

// serverNeeds is what the server itself wants looked at.
func serverNeeds(v vitals.View, on sched.Punctual, now time.Time) []need {
	var out []need

	if p := v.Processor; p.High {
		n := need{Pill: "Server", Tone: "major", Title: "The processor is at its limit",
			Text: fmt.Sprintf("It has been for %s. ", Span(max(now.Sub(p.Since), time.Minute).Truncate(time.Minute)))}

		switch {
		case on.Often:
			n.Text += "Checks start late because of it."
		case v.Pages.Slow:
			n.Text += "Pages are slow because of it."
		default:
			n.Text += "Pages and checks slow down when it stays there."
		}

		out = append(out, n)
	} else if on.Often {
		out = append(out, need{Pill: "Server", Tone: "major", Title: "Checks start late",
			Text: fmt.Sprintf("%s in the last hour began more than 10 seconds late, the latest by %s.", Count(on.Late, "check", "checks"), Span(on.Worst.Round(time.Second)))})
	}

	if m := v.Memory; m.High {
		out = append(out, need{Pill: "Server", Tone: "major", Title: "Memory is nearly used up",
			Text: memoryOf(m) + " in use. If it goes over, the server restarts and the site is away for a moment."})
	}

	if g := v.Pages; g.Slow && !v.Processor.High {
		out = append(out, need{Pill: "Server", Tone: "degraded", Title: "Pages are slow",
			Text: "One in twenty took longer than a second in the last hour."})
	}

	return out
}

// coresOf says the processor's use: "0.14 of 0.15 cores".
func coresOf(p vitals.Processor) string {
	used := fmt.Sprintf("%.2f", p.Cores)
	if p.Cores < 0.1 {
		used = fmt.Sprintf("%.3f", p.Cores)
	}

	if p.Limit == 0 {
		return used + " cores"
	}

	return fmt.Sprintf("%s of %s cores", used, strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", p.Limit), "0"), "."))
}

// memoryOf says the memory's use, in the MiB a limit is set in.
func memoryOf(m vitals.Memory) string {
	const mib = 1 << 20

	if m.Limit == 0 {
		return fmt.Sprintf("%d MB", m.Used/mib)
	}

	return fmt.Sprintf("%d of %d MB", m.Used/mib, m.Limit/mib)
}

// pagesNeed names the status pages out of reach for longer than unreadFor.
// started is when this program did: before a page was read once, its silence
// is counted from there.
func pagesNeed(s *engine.Snapshot, started, now time.Time) *need {
	n := need{Pill: "Unread", Tone: "degraded", Text: "We could not read them for more than an hour, and the site says so on each."}
	count := 0

	for _, v := range append(append([]*engine.Service{}, s.Services...), s.Waiting...) {
		if noSource(v) || !v.HasO || v.Official != status.NoData || unmonitored(v) || now.Sub(started) < unreadFor {
			continue
		}

		if last := v.OfficialLast; !last.IsZero() && now.Sub(last) < unreadFor {
			continue
		}

		if count++; count <= namedMost {
			n.Links = append(n.Links, Crumb{v.Def.Name, "/status/" + v.Def.Slug})
		}
	}

	if count == 0 {
		return nil
	}

	n.Title = Count(count, "status page", "status pages") + " can’t be read"
	n.More = max(0, count-namedMost)

	return &n
}

// placeNames are the kinds of place an alert goes to, in the order they are
// shown.
var placeNames = [][2]string{{"email", "email"}, {"slack", "Slack"}, {"discord", "Discord"}, {"webhook", "webhook or other chat"}}

// byPlace writes counts by kind of place: "3 email, 1 Slack".
func byPlace(counts map[string]int) (line string, total int) {
	var parts []string

	for _, k := range placeNames {
		if n := counts[k[0]]; n > 0 {
			parts, total = append(parts, Num(n)+" "+k[1]), total+n
		}
	}

	return strings.Join(parts, ", "), total
}

// paymentsAt is where the operator sees who pays, with their addresses.
const paymentsAt = "https://app.dodopayments.com"

// paymentNeed is a row about failed payments. The addresses are masked, as
// in the audit log.
func paymentNeed(title string, who []string, text string) need {
	if len(who) > 0 {
		masked := make([]string, len(who))
		for i, email := range who {
			masked[i] = account.MaskEmail(email)
		}

		text = "From " + strings.Join(masked, ", ") + ". " + text
	}

	return need{Pill: "Payment", Tone: "major", Title: title, Text: text, Href: paymentsAt, Action: "Open Dodo Payments"}
}

// workNeeds is what waits in the database for a person.
func workNeeds(w store.OperatorWork) []need {
	var out []need

	if n := w.PaymentsLate; n > 0 {
		out = append(out, paymentNeed(Count(n, "payment", "payments")+" failed", w.LateWho,
			"The payment company tries again by itself. If it is still here in a few days, write to them."))
	}

	if n := w.PaymentsStopped; n > 0 {
		out = append(out, paymentNeed(Count(n, "plan", "plans")+" stopped over a failed payment", w.StoppedWho,
			"The paid plan has stopped until they pay."))
	}

	if n := w.Corrections; n > 0 {
		out = append(out, need{Pill: "Correction", Tone: "degraded", Title: Count(n, "owner asks", "owners ask") + " for a correction",
			Text: "They showed that the service is theirs, and wait for your answer.", Href: "/admin/owners", Action: "Answer"})
	}

	if n := w.SponsorOwed; n > 0 {
		out = append(out, need{Pill: "Refund", Tone: "major", Title: Count(n, "refund", "refunds") + " to a sponsor did not go through",
			Text: "We tried, and it did not work. Dodo Payments takes a refund for 30 days after the payment.", Href: "/admin/sponsors#refunds", Action: "See refunds"})
	}

	if line, n := byPlace(w.AlertsFailed); n > 0 {
		text := "In the last 24 hours: " + line + "."
		if w.AlertsFailed["email"] > 0 {
			text += " A failed email is ours to look into; the server log says why."
		} else {
			text += " Most often the chat or the address is gone on their side, and they see it under Sent alerts."
		}

		out = append(out, need{Pill: "Alerts", Tone: "degraded", Title: Count(n, "alert", "alerts") + " did not go out", Text: text, Told: w.AlertsFailed["email"] == 0})
	}

	if n := w.AlertsCapped; n > 0 {
		out = append(out, need{Pill: "Alerts", Tone: "degraded", Told: true, Title: Count(n, "alert email", "alert emails") + " not sent: the day’s email limit",
			Text: "The site can send only so many alert emails a day, and keeps the last for new and resolved incidents, so these people did not hear by email."})
	}

	if n := w.WrittenFailed; n > 0 {
		out = append(out, need{Pill: "Emails", Tone: "degraded", Title: Count(n, "email you wrote", "emails you wrote") + " may not have arrived",
			Text: "From the last two weeks. Each one says what happened.", Href: "/admin/write", Action: "See which"})
	}

	return out
}

// used is one line of what people use: a name, a figure and where it leads.
type used struct{ Name, Value, Href string }

// inUse lists how much of the site is used.
func inUse(w store.OperatorWork, waiting int) []used {
	line, _ := byPlace(w.Places)

	sites := Num(w.Websites)
	if w.WebsitesDown > 0 {
		sites += ", " + Num(w.WebsitesDown) + " not answering"
	}

	return []used{
		{"Alerts go to", cmp.Or(line, "Nowhere yet"), ""},
		{"Alerts without an account", Num(w.NoAccount), ""},
		{"People’s own services", sites, ""},
		{"Pages confirmed by their owner", Num(w.Claims), ""},
		{"Readers of the weekly email", Num(w.Weekly), "/admin/digest"},
		{"People on the waitlist", Num(waiting), "/admin/waitlist"},
	}
}

// operations adds what only the Operations page shows: what needs a person,
// what only goes on, the server, and what is in use.
func (w *Web) operations(ctx *gofr.Context, p *Page, data map[string]any) {
	var (
		v     vitals.View
		on    sched.Punctual
		needs []need
		now   = p.Now
	)

	if w.Sched != nil {
		hb, _ := data["Heartbeat"].(time.Time)
		ok, _ := data["HeartbeatOK"].(bool)

		// The first round begins within two minutes of a start.
		starting := hb.IsZero() && w.Vitals != nil && now.Sub(w.Vitals(now).Started) < firstRound
		data["Starting"] = starting

		if !ok && !starting {
			text := "The last ones began " + Ago(hb, now) + ". Until they run again the site says “Monitoring degraded”."
			if hb.IsZero() {
				text = "None has run since the server started."
			}

			needs = append(needs, need{Pill: "Checks", Tone: "major", Title: "Checks have stopped", Text: text})
		}

		on = w.Sched.Punctual(now)
		data["Punctual"] = on
	}

	if w.Vitals != nil {
		v = w.Vitals(now)
		data["Server"] = v
	}

	needs = append(needs, serverNeeds(v, on, now)...)

	if w.Sched != nil {
		if n := w.budgetNeed(now); n != nil {
			needs = append(needs, *n)
		}
	}

	if why, _ := data["FlushErr"].(string); why != "" {
		needs = append(needs, need{Pill: "Database", Tone: "major", Title: "Results are not being saved", Text: "The database did not take the last ones: " + why})
	}

	if keys, ok := data["KeyProblems"].([]adminKey); ok {
		for _, k := range keys {
			needs = append(needs, keyNeed(k, p.Viewer))
		}
	}

	if w.Vitals != nil {
		if n := pagesNeed(p.S, v.Started, now); n != nil {
			needs = append(needs, *n)
		}
	}

	needs = append(needs, w.issueNeeds(ctx)...)

	// Websites that visitors submitted: a report, or a name held back.
	if w.Sites != nil {
		if n := len(w.Sites.Overview().Open); n > 0 {
			needs = append(needs, need{Pill: "Sites", Tone: "degraded", Title: Count(n, "website waits", "websites wait") + " for your decision",
				Text: "Somebody reported them, or their names can be mixed up with a big company.", Href: "/admin/sites", Action: "Decide"})
		}
	}

	needs = append(needs, w.waiting(ctx, data, now)...)

	// Somebody's address is on the page: no script that counts a visit.
	if named, _ := data["NamesPeople"].(bool); named {
		noStats(p)
	}

	// What is broken comes before what waits.
	slices.SortStableFunc(needs, func(a, b need) int {
		return cmp.Compare(urgency(a), urgency(b))
	})

	data["Needs"] = needs
	data["NeedsYou"] = len(slices.DeleteFunc(slices.Clone(needs), func(n need) bool { return n.Told }))
	data["Open"], data["OpenMore"] = openNow(p.S)
	data["LinksOpen"] = httpx.From(ctx).Query.Get("links") == "open"
	data["Causes"], data["Unlinked"], data["DueLinks"] = adminLinks(p.S, now)
}

// switchNames are the capabilities in the operators' words.
var switchNames = map[string]string{
	"mail": "Emails", "sign-in": "Sign-in", "Google sign-in": "Sign-in with Google", "GitHub sign-in": "Sign-in with GitHub",
	"payments": "Payments", "buy Pro": "Buying Pro", "buy Team": "Buying Team", "unsubscribe links": "Unsubscribe links",
	"stored credentials": "Stored keys and webhooks", "dev mode": "Development mode", "Dodo test mode (admins only)": "Dodo test mode (admins only)",
	"private services": "People’s own services", "Slack in one press": "Add to Slack", "Discord in one press": "Add to Discord",
}

// switchesOf parts what is on from what is off.
func switchesOf(all []Switch) (on, off []string) {
	for _, s := range all {
		name := cmp.Or(switchNames[s.Name], s.Name)
		if s.On {
			on = append(on, name)
		} else {
			off = append(off, name)
		}
	}

	return on, off
}

// nobodyWaits names the features that are not open and have no list.
func nobodyWaits(all []WaitCount) string {
	var names []string

	for _, c := range all {
		if c.Total == 0 && !c.Live && c.Stuck == 0 {
			names = append(names, c.Name)
		}
	}

	return strings.Join(names, ", ")
}

// openFrom says since when an incident is open, in the operator's own
// time zone.
func openFrom(inc *incident.Incident, v Viewer) string {
	if !apartStart(inc) {
		return "Open since " + v.When(inc.CountStart()) + "."
	}

	return "It was open already when we first read the page, " + v.When(inc.StartedAt) + "."
}

// urgency puts what is broken first.
func urgency(n need) int {
	if n.Told {
		return 2
	}

	if n.Tone == "major" {
		return 0
	}

	return 1
}

// budgetNeed is what the day's check budget keeps from running: model calls
// that no longer fit it, never fit it, or run less often. Where this instance
// calls no model nothing is held back, and a budget of nothing is a choice made
// in the config.
func (w *Web) budgetNeed(now time.Time) *need {
	cost := w.Config.Get().Cost
	m := w.Sched.CheapestModel()

	if m == nil || cost.Cost.DailyBudgetUSD <= 0 {
		return nil
	}

	n := need{Pill: "Budget", Tone: "major", Href: "/admin/spend", Action: "See spend"}
	goOn := " All other checks go on."

	switch {
	case !sched.Affordable(m, cost):
		n.Title, n.Text = "No model costs little enough to call", "One call would cost more than max_call_usd or the day’s budget in cost.yaml allows, so no model is called."+goOn
	case !w.Sched.Guard().Fits(sched.Ceiling(m, cost), cost, now):
		n.Title, n.Text = "Today’s budget for calls is used up", "No model is called until midnight UTC."+goOn
	case w.Sched.Guard().State(cost, now) == sched.GuardThrottled:
		n.Tone, n.Title, n.Text = "degraded", "Today’s budget for calls is nearly used up", "Models are called half as often until midnight UTC."
	default:
		return nil
	}

	return &n
}

// keyNeed is a key whose calls are refused. It carries the setting's name and
// never its value.
func keyNeed(k adminKey, v Viewer) need {
	who := strings.Join(k.Who, " and ")
	if len(k.Who) == 0 || len(k.Who) > 2 {
		who = "A provider"
	}

	again := "We go on calling at the usual pace."
	if k.Backoff {
		again = "We try again every " + Span(k.Every) + "."
	}

	return need{Pill: "Key", Tone: "major", Title: who + " refuses our calls", Text: fmt.Sprintf("%s %s %s since %s. %s The setting is %s, the answer %d.",
		k.What, k.Do, Count(k.Monitors, "check has failed", "checks have failed"), v.When(k.Since), again, k.Key, k.HTTP)}
}

// issueNeeds is the messages from visitors nobody has closed.
func (w *Web) issueNeeds(ctx *gofr.Context) []need {
	if w.Issues == nil {
		return nil
	}

	n := need{Pill: "Messages", Tone: "degraded", Href: issuesPath, Action: "Read"}

	open, err := w.Issues.OpenIssues(ctx)

	switch {
	case err != nil:
		ctx.Logger.Errorf("admin: open reports: %v", err)

		n.Tone, n.Title, n.Text = "major", "Messages from visitors could not be counted", "The database did not answer."
	case open.Open == 0:
		return nil
	default:
		n.Title, n.Text = Count(open.Open, "open message", "open messages")+" from visitors", "Nobody waits for an answer."
		if open.Addressed > 0 {
			n.Text = Count(open.Addressed, "of them left an address", "of them left an address") + " for an answer."
		}

		if open.Waiting > 0 {
			n.Title, n.Text = Count(open.Waiting, "person waits", "people wait")+" for your answer", Count(open.Open, "message is", "messages are")+" open."
			n.Href, n.Action = issuesPath+"?state=waiting", "Answer"
		}
	}

	return []need{n}
}

// waiting reads what waits in the database, and what is in use.
func (w *Web) waiting(ctx *gofr.Context, data map[string]any, now time.Time) []need {
	if w.Work == nil {
		return nil
	}

	work, err := w.Work(ctx, now)
	if err != nil {
		ctx.Logger.Errorf("admin: what waits and what is used: %v", err)

		return []need{{Pill: "Database", Tone: "major", Title: "Payments, alerts and corrections could not be counted", Text: "The database did not answer."}}
	}

	left := 0

	if rows, ok := data["Waitlist"].([]WaitCount); ok {
		for _, r := range rows {
			// As /admin/waitlist: what is open has no list, and the Team plan
			// is sold by talking to us.
			if !r.Open && r.Key != account.FeaturePlanTeam {
				left += r.Waiting
			}
		}
	}

	lines := inUse(work, left)
	if w.Sites != nil {
		lines = append(lines, used{"Websites people added to the site", Num(w.Sites.Overview().Sites), "/admin/sites"})
	}

	data["InUse"], data["NamesPeople"] = lines, len(work.LateWho)+len(work.StoppedWho) > 0

	return workNeeds(work)
}

// openMost is how many open incidents the overview lists.
const openMost = 5

// openNow is the open incidents that count against a service, the newest
// first, and how many more there are. They are the providers' own.
func openNow(s *engine.Snapshot) (open []*incident.Incident, more int) {
	for _, inc := range s.Incidents {
		if inc.Open() {
			open = append(open, inc)
		}
	}

	if more = len(open) - openMost; more > 0 {
		return open[:openMost], more
	}

	return open, 0
}

// byProvider sums the days of the Spend page for each service and kind, the
// dearest first.
func byProvider(days []adminDay) []adminSpend {
	sum := map[[2]string]*adminSpend{}

	for _, d := range days {
		for _, r := range d.Rows {
			k := [2]string{r.Service, r.Kind}
			if sum[k] == nil {
				sum[k] = &adminSpend{Service: r.Service, Kind: r.Kind}
			}

			sum[k].Calls += r.Calls
			sum[k].USD += r.USD
		}
	}

	out := make([]adminSpend, 0, len(sum))
	for _, r := range sum {
		out = append(out, *r)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].USD != out[j].USD {
			return out[i].USD > out[j].USD
		}

		return out[i].Service+out[i].Kind < out[j].Service+out[j].Kind
	})

	return out
}

// callsOf is how many calls the rows hold.
func callsOf(rows []adminSpend) int {
	n := 0
	for _, r := range rows {
		n += int(r.Calls)
	}

	return n
}

// took writes how long something took: "300 ms", "1.5 s", "2 min".
func took(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Milliseconds())
	case d < 10*time.Second:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", d.Seconds()), ".0") + " s"
	}

	return Span(d.Round(time.Second))
}
