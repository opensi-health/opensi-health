package web

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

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
	Mono         bool    // the title is a setting's name
	Links        []Crumb // the services it is about
	More         int     // how many Links leave out
	Href, Action string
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
			Text: fmt.Sprintf("%s in use, for %s. ", coresOf(p), Span(max(now.Sub(p.Since), time.Minute).Truncate(time.Minute)))}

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
			Text: fmt.Sprintf("%s of the last hour started more than 10 s after their time, the latest by %s.", Count(on.Late, "check", "checks"), Span(on.Worst.Round(time.Second)))})
	}

	if m := v.Memory; m.High {
		out = append(out, need{Pill: "Server", Tone: "major", Title: "Memory is nearly used up",
			Text: memoryOf(m) + " in use. The system stops the server when it passes the limit."})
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
		return fmt.Sprintf("%d MiB", m.Used/mib)
	}

	return fmt.Sprintf("%d of %d MiB", m.Used/mib, m.Limit/mib)
}

// pagesNeed names the status pages out of reach for longer than unreadFor.
// started is when this program did: before a page was read once, its silence
// is counted from there.
func pagesNeed(s *engine.Snapshot, started, now time.Time) *need {
	n := need{Pill: "Unread", Tone: "degraded", Text: "Out of reach for more than an hour. The site says so on each of them.", Href: "/tools", Action: "Services"}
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

// workNeeds is what waits in the database for a person.
func workNeeds(w store.OperatorWork) []need {
	var out []need

	if n := w.PaymentsStuck; n > 0 {
		out = append(out, need{Pill: "Payment", Tone: "major", Title: Count(n, "payment", "payments") + " failed",
			Text: "The provider tries again by itself, and the owner can pay under Billing. Write to them if it stays."})
	}

	if n := w.Corrections; n > 0 {
		out = append(out, need{Pill: "Correction", Tone: "degraded", Title: Count(n, "correction", "corrections") + " from an owner to answer",
			Text: "Sent by people who showed that the service is theirs.", Href: "/admin/owners", Action: "Answer"})
	}

	if n := w.SponsorAsks; n > 0 {
		out = append(out, need{Pill: "Sponsor", Tone: "degraded", Title: Count(n, "company", "companies") + " asking to sponsor the city",
			Text: "Look at the logo and the website. They pay only after your yes.", Href: "/admin/sponsors", Action: "Answer"})
	}

	if n := w.SponsorOwed; n > 0 {
		out = append(out, need{Pill: "Refund", Tone: "major", Title: Count(n, "refund", "refunds") + " to a sponsor to send",
			Text: "Nothing is sent by itself. Dodo Payments takes a refund for 30 days after the payment.", Href: "/admin/sponsors#refunds", Action: "Open"})
	}

	if line, n := byPlace(w.AlertsFailed); n > 0 {
		text := "In the last 24 hours, by place: " + line + "."
		if w.AlertsFailed["email"] > 0 {
			text += " A failed email is ours to look into: the server log has the reason."
		} else {
			text += " Usually the chat or address is gone on their side."
		}

		out = append(out, need{Pill: "Alerts", Tone: "major", Title: Count(n, "alert", "alerts") + " did not go out", Text: text})
	}

	if n := w.AlertsCapped; n > 0 {
		out = append(out, need{Pill: "Alerts", Tone: "major", Title: Count(n, "alert email", "alert emails") + " left out by the day’s limit",
			Text: "The site’s emails for the last day were used up, so these people were not told by email."})
	}

	if n := w.WrittenFailed; n > 0 {
		out = append(out, need{Pill: "Emails", Tone: "degraded", Title: Count(n, "email", "emails") + " from you did not arrive",
			Text: "Or we can’t tell whether they did. Written in the last two weeks; each one says why.", Href: "/admin/write", Action: "Open"})
	}

	return out
}

// used is one line of what people use: a name, a figure and where it leads.
type used struct{ Name, Value, Href, Action string }

// inUse lists how much of the site is used.
func inUse(w store.OperatorWork, waiting int) []used {
	line, places := byPlace(w.Places)
	if places == 0 {
		line = "None yet"
	}

	sites := Num(w.Websites)
	if w.WebsitesDown > 0 {
		sites += ", " + Num(w.WebsitesDown) + " not answering now"
	}

	return []used{
		{"Alerts go to", line, "", ""},
		{"Set up without an account", Count(w.NoAccount, "place", "places"), "", ""},
		{"People’s own websites", sites, "", ""},
		{"Pages claimed by their owner", Num(w.Claims), "/admin/owners", "Corrections"},
		{"Weekly email", Count(w.Weekly, "reader", "readers"), "/admin/digest", "See the mail"},
		{"On the waitlist", Count(waiting, "address", "addresses"), "/admin/waitlist", "Open"},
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
			text := "The last round began " + Ago(hb, now) + ". The public pages say “Monitoring degraded” until the next one."
			if hb.IsZero() {
				text = "No round of checks has run since the start."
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
		needs = append(needs, need{Pill: "Database", Tone: "major", Title: "Results are not being saved", Text: "The last try to write them failed: " + why})
	}

	if keys, ok := data["KeyProblems"].([]adminKey); ok {
		for _, k := range keys {
			needs = append(needs, keyNeed(k))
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
			needs = append(needs, need{Pill: "Sites", Tone: "degraded", Title: Count(n, "submitted website", "submitted websites") + " to review",
				Text: "Reported, held for its name, or asked to be looked at again.", Href: "/admin/sites", Action: "Review"})
		}
	}

	needs = append(needs, w.waiting(ctx, data, now)...)

	data["Needs"] = needs
	data["Open"], data["OpenMore"] = openNow(p.S)
	data["LinksOpen"] = httpx.From(ctx).Query.Get("links") == "open"
	data["Causes"], data["Unlinked"], data["DueLinks"] = adminLinks(p.S, now)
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
	goOn := " Endpoint and status-page checks go on. The budget is set in the config file."

	switch {
	case !sched.Affordable(m, cost):
		n.Title, n.Text = "No model check fits the day’s budget", "One call could cost more than the whole budget, so no model is called."+goOn
	case !w.Sched.Guard().Fits(sched.Ceiling(m, cost), cost, now):
		n.Title, n.Text = "Today’s check budget is used up", "No model is called until midnight UTC."+goOn
	case w.Sched.Guard().State(cost, now) == sched.GuardThrottled:
		n.Tone, n.Title, n.Text = "degraded", "Today’s check budget is nearly used up", "Model checks run half as often. The budget is set in the config file."
	default:
		return nil
	}

	return &n
}

// keyNeed is a key whose calls are refused. It carries the setting's name and
// never its value.
func keyNeed(k adminKey) need {
	back := "not backed off yet (after 3 refusals in a row)"
	if k.Backoff {
		back = "backed off to one call every " + Span(k.Every) + " per monitor"
	}

	return need{Pill: "Key refused", Tone: "major", Title: k.Key, Mono: true, Text: fmt.Sprintf("HTTP %d · %s · %s · since %s · %s",
		k.HTTP, k.What, Count(k.Monitors, "monitor", "monitors"), k.Since.UTC().Format("2 Jan 2006, 15:04 UTC"), back)}
}

// issueNeeds is the messages from visitors nobody has closed.
func (w *Web) issueNeeds(ctx *gofr.Context) []need {
	if w.Issues == nil {
		return nil
	}

	n := need{Pill: "Messages", Tone: "degraded", Href: issuesPath, Action: "Open"}

	open, err := w.Issues.OpenIssues(ctx)

	switch {
	case err != nil:
		ctx.Logger.Errorf("admin: open reports: %v", err)

		n.Tone, n.Title, n.Text = "major", "Messages from visitors could not be counted", "The database did not answer."
	case open.Open == 0:
		return nil
	default:
		n.Title, n.Text = Count(open.Open, "message", "messages")+" from visitors open", "Nobody waits for an answer."
		if open.Waiting > 0 {
			n.Text, n.Href = Count(open.Waiting, "person waits", "people wait")+" for an answer.", issuesPath+"?state=waiting"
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
			left += r.Waiting
		}
	}

	lines := inUse(work, left)
	if w.Sites != nil {
		lines = append(lines, used{"Submitted websites", Num(w.Sites.Overview().Sites), "/admin/sites", "Sites"})
	}

	data["InUse"] = lines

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
