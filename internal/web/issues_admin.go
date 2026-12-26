package web

import (
	"cmp"
	"net/url"
	"strconv"
	"strings"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The operators' side of /report-an-issue: read, filter, close, open again,
// and remove for good what somebody wants removed.

const (
	issuesPath = "/admin/issues"
	// issuesPerPage is the rows on one page of the list.
	issuesPerPage = 25
	// issuesAtOnce is the most reports one press may name.
	issuesAtOnce = 500
)

// registerIssues adds the form and the operators' list.
func (w *Web) registerIssues(app *gofr.App) {
	app.GET("/report-an-issue", w.issue)
	app.POST("/report-an-issue", w.issueSend)
	app.GET("/contact", w.talk)
	app.POST("/contact", w.talkSend)
	app.GET("/admin/issues", w.adminIssues)
	app.POST("/admin/issues", w.adminIssuesSwitch)
}

// issueRow is one report as the list shows it.
type issueRow struct {
	store.Issue
	Kind    string
	Private bool
	// Lines is the text line by line, and Short its beginning when it is
	// long: the rest is folded.
	Lines []string
	Short string
	// PageLink is set when the page is a path of this site.
	PageLink string
	// Waits is set while somebody is to be answered.
	Waits bool
	// Reply is the page that an answer is written on, and Answer the one that
	// was written there: its page, and how it stands where it has not gone.
	Reply, Answer, Stands string
}

// issueShort is how much of a long report shows before it is opened.
const issueShort = 180

func issueRowOf(i store.Issue) issueRow {
	r := issueRow{Issue: i, Kind: i.About}

	if k, ok := issueKindOf(i.About); ok {
		r.Kind, r.Private = k.Name, k.Private
	}

	if i.Text != "" {
		r.Lines = strings.Split(i.Text, "\n")
	}

	if t := []rune(i.Text); len(t) > issueShort || len(r.Lines) > 3 {
		r.Short = clip(oneLine(i.Text, 0), issueShort)
	}

	if pagePath.MatchString(i.Page) {
		r.PageLink = i.Page
	}

	r.Waits = i.Direct && i.Email != "" && i.Closed.IsZero()

	if i.Email != "" && i.Answered.IsZero() {
		r.Reply = writeURL("issue", i.ID)
	}

	return r
}

// writeURL is an address of the page that operators write emails on.
func writeURL(key string, id uint64) string {
	return "/admin/write?" + key + "=" + strconv.FormatUint(id, 10)
}

// answered adds how the answer to a report stands.
func (r *issueRow) answered(to store.WrittenTo) {
	switch r.Answer = writeURL("id", to.Message); to.State {
	case store.WrittenSent:
	case store.WrittenFailed:
		r.Stands = "Answer not sent"
	default:
		// Another one is not taken before this one has gone or failed.
		r.Reply, r.Stands = "", "Answer on its way"
	}
}

// issueQuery is the list's filter and page, as its address holds them. A
// value it does not know is ignored.
type issueQuery struct {
	State, About, Q string
	Page            int
}

func readIssueQuery(q url.Values) issueQuery {
	out := issueQuery{State: "open", Q: oneLine(q.Get("q"), 80), Page: 1}

	switch s := q.Get("state"); s {
	case "closed", "all", "waiting":
		out.State = s
	}

	if k, ok := issueKindOf(q.Get("about")); ok {
		out.About = k.Key
	}

	if n, err := strconv.Atoi(q.Get("p")); err == nil && n > 1 {
		out.Page = min(n, 1_000_000)
	}

	return out
}

func (q issueQuery) filter() store.IssueFilter {
	f := store.IssueFilter{State: q.State, About: q.About, Query: q.Q}
	if f.State == "all" {
		f.State = ""
	}

	return f
}

// url is the list's address for this filter, with one more value if done is
// not empty.
func (q issueQuery) url(page int, done string) string {
	v := url.Values{}

	if q.State != "open" {
		v.Set("state", q.State)
	}

	if q.About != "" {
		v.Set("about", q.About)
	}

	if q.Q != "" {
		v.Set("q", q.Q)
	}

	if page > 1 {
		v.Set("p", strconv.Itoa(page))
	}

	if done != "" {
		v.Set("done", done)
	}

	if len(v) == 0 {
		return issuesPath
	}

	return issuesPath + "?" + v.Encode()
}

func (w *Web) adminIssues(ctx *gofr.Context) (any, error) {
	v, page, err := w.adminViewer(ctx)
	if page != nil || err != nil {
		return page, err
	}

	// A search can hold somebody's address: it is not sent on to a next page.
	httpx.From(ctx).SetHeader("Referrer-Policy", "strict-origin")

	if w.Issues == nil {
		return w.fail(ctx, httpx.NotFound("There is nothing here."))
	}

	values := httpx.From(ctx).Query
	q := readIssueQuery(values)

	p := w.page(titled("Admin: Messages"), "What visitors wrote to OpenSI Health.", issuesPath)
	p.Viewer, p.Nav, p.Section = v, "admin", "admin-issues"
	noStats(p)

	rows, count, err := w.Issues.Issues(ctx, q.filter(), issuesPerPage, (q.Page-1)*issuesPerPage)
	total := count.Total

	// A page past the end shows the last one.
	if last := (total + issuesPerPage - 1) / issuesPerPage; err == nil && total > 0 && q.Page > last {
		q.Page = last
		rows, _, err = w.Issues.Issues(ctx, q.filter(), issuesPerPage, (q.Page-1)*issuesPerPage)
	}

	var open store.IssuesOpen
	if err == nil {
		open, err = w.Issues.OpenIssues(ctx)
	}

	data := map[string]any{"Q": q, "Kinds": issueKinds, "Total": total, "Open": open, "Mailbox": w.IssueMailbox, "MailsADay": account.LettersDay, "Filtered": q.About != "" || q.Q != ""}

	if err != nil {
		ctx.Logger.Errorf("admin: reports: %v", err)

		data["Error"] = "The messages could not be read just now. Try again in a minute."
	}

	ids := make([]uint64, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
	}

	// Without them the list still says what was written and who is answered.
	answers, err := w.Issues.AnswersTo(ctx, ids)
	if err != nil {
		ctx.Logger.Errorf("admin: the answers to reports: %v", err)
	}

	views := make([]issueRow, 0, len(rows))

	for _, i := range rows {
		r := issueRowOf(i)
		if to, ok := answers[i.ID]; ok {
			r.answered(to)
		}

		views = append(views, r)
	}

	data["Rows"] = views

	if len(rows) > 0 {
		from := (q.Page - 1) * issuesPerPage
		data["From"], data["To"] = from+1, from+len(rows)

		// What "all" means is what the operator could see: a report that
		// arrives after the page was drawn is not closed unread.
		data["Upto"] = count.Newest

		if from+len(rows) < total {
			data["Older"] = q.url(q.Page+1, "")
		}

		if q.Page > 1 {
			data["Newer"] = q.url(q.Page-1, "")
		}
	}

	data["Tabs"] = []map[string]any{
		{"Name": "Open", "URL": issueQuery{State: "open", About: q.About, Q: q.Q}.url(1, ""), "On": q.State == "open"},
		{"Name": "To answer", "URL": issueQuery{State: "waiting", About: q.About, Q: q.Q}.url(1, ""), "On": q.State == "waiting", "N": open.Waiting},
		{"Name": "Closed", "URL": issueQuery{State: "closed", About: q.About, Q: q.Q}.url(1, ""), "On": q.State == "closed"},
		{"Name": "All", "URL": issueQuery{State: "all", About: q.About, Q: q.Q}.url(1, ""), "On": q.State == "all"},
	}
	data["Back"] = q.url(q.Page, "")

	if n, verb, ok := strings.Cut(values.Get("done"), "-"); ok {
		data["Done"] = issuesDone(n, verb)
	}

	p.D = data

	return w.private(ctx, "admin_issues", p)
}

// issuesDone is the line after a press: what changed.
func issuesDone(count, verb string) string {
	n, err := strconv.Atoi(count)
	if err != nil || n < 0 || (verb != "closed" && verb != "opened" && verb != "answered" && verb != "removed" && verb != "none") {
		return ""
	}

	if verb == "none" {
		return "Nothing changed. Pick a message first."
	}

	if n == 0 {
		// Something was picked, and it stood so already.
		done := map[string]string{"closed": "closed", "opened": "open", "answered": "closed", "removed": "deleted"}

		return "Nothing changed. It was " + done[verb] + " already."
	}

	what := "messages"
	if n == 1 {
		what = "message"
	}

	switch verb {
	case "opened":
		return Num(n) + " " + what + " opened again."
	case "answered":
		return Num(n) + " " + what + " marked as answered and closed."
	case "removed":
		return Num(n) + " " + what + " deleted for good."
	}

	return Num(n) + " " + what + " closed."
}

// adminIssuesSwitch is POST /admin/issues: close the picked reports, open them
// again, or remove them. Removing is asked about first, on a page of its own.
func (w *Web) adminIssuesSwitch(ctx *gofr.Context) (any, error) {
	v, page, err := w.adminViewer(ctx)
	if page != nil || err != nil {
		return page, err
	}

	ex := httpx.From(ctx)
	if v.CSRF == "" || !httpx.Equal(ex.Form.Get("csrf"), v.CSRF) {
		return w.fail(ctx, httpx.Forbidden("This form has expired. Go back, refresh and try again."))
	}

	if w.Issues == nil {
		return w.fail(ctx, httpx.NotFound("There is nothing here."))
	}

	q, action := readIssueQuery(ex.Query), ex.Form.Get("action")

	verb := map[string]string{"close": "closed", "open": "opened", "answer": "answered", "remove": "", "remove-now": "removed"}
	if _, ok := verb[action]; !ok {
		// Enter on a tick presses a button that changes nothing.
		return response.Redirect{URL: q.url(q.Page, "")}, nil
	}

	// What is deleted is what the step before named, one by one: a report
	// that joined the list since is not in it.
	picked, err := pickedIssues(ex.Form, q, action != "remove-now")
	if err != nil {
		return w.fail(ctx, err)
	}

	if action == "remove" {
		return w.askToRemove(ctx, v, q, picked)
	}

	n, err := w.changeIssues(ctx, action, picked)
	if err != nil {
		ctx.Logger.Errorf("admin: %s reports: %v", action, err)

		return w.fail(ctx, err)
	}

	if n > 0 && w.IssuesChanged != nil {
		w.IssuesChanged(ctx, n, verb[action])
	}

	done := verb[action]
	if !picked.All && len(picked.IDs) == 0 {
		done = "none"
	}

	return response.Redirect{URL: q.url(q.Page, strconv.Itoa(n)+"-"+done)}, nil
}

// issuePick is the reports a press is about: those ticked, or, with All, every
// one that matched the list's filter when it was drawn.
type issuePick struct {
	IDs    []uint64
	All    bool
	Filter store.IssueFilter
}

// pickedIssues reads them from a form. all says whether it may pick by filter.
func pickedIssues(form url.Values, q issueQuery, all bool) (issuePick, error) {
	pick := issuePick{All: all && form.Get("scope") == "all", Filter: q.filter()}

	if pick.All {
		var err error

		// Without the newest report that was on screen, "all" has no end.
		if pick.Filter.Upto, err = strconv.ParseUint(form.Get("upto"), 10, 64); err != nil || pick.Filter.Upto == 0 {
			return pick, httpx.BadRequest("This form is not complete. Go back, refresh and try again.")
		}

		return pick, nil
	}

	for _, raw := range form["id"] {
		if id, err := strconv.ParseUint(raw, 10, 64); err == nil && id != 0 && len(pick.IDs) < issuesAtOnce {
			pick.IDs = append(pick.IDs, id)
		}
	}

	return pick, nil
}

func (w *Web) changeIssues(ctx *gofr.Context, action string, pick issuePick) (int, error) {
	switch {
	case action == "remove-now":
		return w.Issues.RemoveIssues(ctx, pick.IDs)
	case action == "answer" && (pick.All || len(pick.IDs) > 0):
		f := pick.Filter
		if !pick.All {
			f = store.IssueFilter{IDs: pick.IDs}
		}

		return w.Issues.AnswerIssues(ctx, f, w.Now().UTC())
	case action == "answer":
		return 0, nil
	case pick.All:
		return w.Issues.SwitchMatching(ctx, pick.Filter, action == "close", w.Now().UTC())
	}

	return w.Issues.SwitchIssues(ctx, pick.IDs, action == "close", w.Now().UTC())
}

// issuesNamed is how many reports the step before removing shows.
const issuesNamed = 10

// askToRemove is the step before reports are removed. It changes nothing. It
// holds the number of each report it is about, so what is removed is exactly
// that: with "all", the newest issuesAtOnce.
func (w *Web) askToRemove(ctx *gofr.Context, v Viewer, q issueQuery, pick issuePick) (any, error) {
	f := pick.Filter
	if !pick.All {
		f = store.IssueFilter{IDs: pick.IDs}
	}

	var (
		rows  []store.Issue
		count store.IssueCount
	)

	// Without a report named there is nothing to look up: an empty filter
	// would match every one.
	if pick.All || len(pick.IDs) > 0 {
		var err error

		if rows, count, err = w.Issues.Issues(ctx, f, issuesAtOnce, 0); err != nil {
			ctx.Logger.Errorf("admin: reports to remove: %v", err)

			return w.fail(ctx, err)
		}
	}

	if len(rows) == 0 {
		return response.Redirect{URL: q.url(q.Page, "0-removed")}, nil
	}

	var (
		ids   = make([]uint64, 0, len(rows))
		names []string
	)

	for _, i := range rows {
		if ids = append(ids, i.ID); len(ids) > issuesNamed {
			continue
		}

		names = append(names, "#"+strconv.FormatUint(i.ID, 10)+" "+cmp.Or(clip(i.Name+oneLine(i.Text, 0), 90), "no text"))
	}

	p := w.page(titled("Admin: Remove messages"), "Remove messages for good.", issuesPath)
	p.Viewer, p.Nav, p.Section = v, "admin", "admin-issues"
	noStats(p)
	httpx.From(ctx).SetHeader("Referrer-Policy", "strict-origin")
	p.D = map[string]any{"Remove": len(ids), "IDs": ids, "Names": names, "More": len(ids) - len(names), "Later": count.Total - len(ids), "Back": q.url(q.Page, ""), "Mailbox": w.IssueMailbox}

	return w.private(ctx, "admin_issues", p)
}
