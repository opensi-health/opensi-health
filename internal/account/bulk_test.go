package account

import (
	"context"
	"fmt"
	stdhtml "html"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// listRig is a dashboard with n services, "Service 001" on. Every third one
// is an LLM API, a gateway or a coding tool in turn.
type listRig struct {
	*auditRig
	refs   []ServiceRef
	state  map[uint32]status.Status
	cookie string
	s      *Session
}

func newListRig(t *testing.T, n int, plan Plan) *listRig {
	t.Helper()

	r := &listRig{auditRig: newAuditRig(t, 365), state: map[uint32]status.Status{}}
	cats := []catalog.Category{catalog.CatLLM, catalog.CatGateway, catalog.CatCoding}

	for i := 1; i <= n; i++ {
		r.refs = append(r.refs, ServiceRef{ID: uint32(100 + i), Slug: fmt.Sprintf("svc-%03d", i),
			Name: fmt.Sprintf("Service %03d", i), Category: cats[(i-1)%3]})
		r.state[uint32(100+i)] = status.Operational
	}

	r.h.d.ServiceList = func() []ServiceRef { return r.refs }
	r.h.d.Services = func(slug string) (uint32, string, bool) {
		for _, ref := range r.refs {
			if ref.Slug == slug {
				return ref.ID, ref.Name, true
			}
		}

		return 0, "", false
	}
	r.h.d.Shown = func(id uint32) (status.Status, bool) { st, ok := r.state[id]; return st, ok }

	r.cookie, r.s = r.signIn("ada@example.com")
	r.plan(r.s.TeamID, plan)
	r.s = r.look(r.cookie)

	return r
}

// watch gives the team a status alert for each of the first n services.
func (r *listRig) watch(n int) {
	for _, ref := range r.refs[:n] {
		r.alerts.next++
		r.alerts.rules = append(r.alerts.rules, store.AlertRule{ID: r.alerts.next, TeamID: r.s.TeamID,
			ServiceID: ref.ID, Kind: store.RuleStatus, MinSeverity: uint8(status.Degraded)})
	}
}

func (r *listRig) view(address string) string {
	r.t.Helper()

	out, err := r.page(address, r.cookie)
	if err != nil {
		r.t.Fatalf("%s: %v", address, err)
	}

	return html(r.t, out)
}

// bulk posts the bulk form to an address of the alerts page.
func (r *listRig) bulk(query string, form url.Values) (any, error) {
	r.t.Helper()

	if form.Get("csrf") == "" {
		form.Set("csrf", r.s.CSRF)
	}

	ex := exchange(r.cookie, form)
	ex.Path = "/app/alerts/bulk"
	ex.Query, _ = url.ParseQuery(query)

	return r.req(r.h.AlertBulk, ex, "")
}

var rowName = regexp.MustCompile(`<span class="svc">(Service \d+)</span></td>\s*<td data-l="Status now"`)

// listed are the services of the alerts table, in order.
func listed(page string) []string {
	var out []string
	for _, m := range rowName.FindAllStringSubmatch(page, -1) {
		out = append(out, m[1])
	}

	return out
}

func ids(n ...int) []string {
	var out []string
	for _, i := range n {
		out = append(out, strconv.Itoa(i))
	}

	return out
}

func span(from, to int) []string {
	var out []int
	for i := from; i <= to; i++ {
		out = append(out, i)
	}

	return ids(out...)
}

// 25 alerts a page, problems first and the worst first, then by name. A page
// past the end shows the last one, and a page under 1 the first.
func TestI50TheAlertsTableIsPagedProblemsFirst(t *testing.T) {
	r := newListRig(t, 62, Pro)
	r.watch(62)
	r.state[150], r.state[140] = status.Degraded, status.Major

	first := listed(r.view("/app/alerts"))
	if len(first) != 25 || !slices.Equal(first[:4], []string{"Service 040", "Service 050", "Service 001", "Service 002"}) {
		t.Fatalf("page 1 holds %d rows starting %v", len(first), first[:min(4, len(first))])
	}

	if page := r.view("/app/alerts"); !strings.Contains(page, "1 to 25 of 62") {
		t.Error("page 1 does not say 1 to 25 of 62")
	}

	for _, past := range []string{"3", "4", "99999"} {
		page := r.view("/app/alerts?page=" + past)
		if got := listed(page); len(got) != 12 || got[11] != "Service 062" || !strings.Contains(page, "51 to 62 of 62") {
			t.Errorf("page=%s shows %d rows ending %v", past, len(got), got[max(0, len(got)-1):])
		}
	}

	for _, under := range []string{"0", "-3", "x"} {
		if got := listed(r.view("/app/alerts?page=" + under)); !slices.Equal(got, first) {
			t.Errorf("page=%s is not the first page", under)
		}
	}
}

// Search by name, filter by status and category; unknown values are ignored,
// and every link and form keeps the filters.
func TestI50TheFiltersNarrowTheListAndStayInItsLinks(t *testing.T) {
	r := newListRig(t, 90, Pro)
	r.watch(90)
	r.state[104] = status.Partial

	page := r.view("/app/alerts?q=service+0&category=llm-api&status=operational&nope=1")
	for _, got := range listed(page) {
		n, _ := strconv.Atoi(strings.TrimPrefix(got, "Service "))
		if (n-1)%3 != 0 || n == 4 || n > 99 {
			t.Errorf("%s is in a list of operational LLM APIs", got)
		}
	}

	page = stdhtml.UnescapeString(page)
	for _, want := range []string{
		`href="/app/alerts?category=llm-api&page=2&q=service+0&status=operational"`,
		`action="/app/alerts/bulk?category=llm-api&q=service+0&status=operational"`,
		`action="/app/alerts?category=llm-api&q=service+0&status=operational"`,
		`/delete?category=llm-api&q=service+0&status=operational"`,
		"1 to 25 of 29",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}

	if got := listed(r.view("/app/alerts?status=problem")); !slices.Equal(got, []string{"Service 004"}) {
		t.Errorf("status=problem lists %v", got)
	}

	if got := listed(r.view("/app/alerts?status=bogus&category=bogus")); len(got) != 25 {
		t.Errorf("unknown values narrowed the list to %d rows", len(got))
	}

	// The categories offered are the ones /tools uses that are on the list.
	all := r.view("/app/alerts")
	if !strings.Contains(all, `<option value="gateway">Gateways</option>`) || strings.Contains(all, `value="media"`) {
		t.Error("the category filter does not list the categories present, by /tools' names")
	}
}

// A search is shown back escaped, and one that finds nothing says so and
// offers the way out.
func TestI50ASearchIsEscapedAndAnEmptyOneSaysSo(t *testing.T) {
	r := newListRig(t, 3, Pro)
	r.watch(3)

	page := r.view("/app/alerts?q=" + url.QueryEscape(`"><script>alert(1)</script>`))
	if strings.Contains(page, "<script>alert(1)") {
		t.Fatal("the search text is on the page unescaped")
	}

	if !strings.Contains(page, "No alert matches") || !strings.Contains(page, `href="/app/alerts">Clear the search`) {
		t.Errorf("an empty result does not say so with a link that clears it")
	}
}

// The overview shows ten services, problems first, then the way to the rest.
func TestI50TheOverviewShowsTenRows(t *testing.T) {
	r := newListRig(t, 30, Pro)
	r.watch(30)
	r.state[129] = status.Major

	page := r.view("/app")
	if got := listed(page); len(got) != 10 || got[0] != "Service 029" {
		t.Fatalf("the overview lists %d rows starting %v", len(got), got[:min(1, len(got))])
	}

	if !strings.Contains(page, "See all 30 alerts") {
		t.Error("the overview does not link to all 30")
	}

	r.alerts.rules = r.alerts.rules[:10]
	if strings.Contains(r.view("/app"), "See all") {
		t.Error("ten alerts need no link to more")
	}
}

// The sentence on top of the Alerts page is true for the plan and the
// channels the team has.
func TestI51TheAlertsPageSaysWhereAlertsGo(t *testing.T) {
	email := store.AlertChannel{ID: 901, Kind: ChannelEmail, Target: "ada@example.com"}
	slack := store.AlertChannel{ID: 902, Kind: ChannelSlack, Target: "hooks.slack.com x"}
	chat := store.AlertChannel{ID: 903, Kind: ChannelWebhook, Target: "chat.googleapis.com x"}

	for name, c := range map[string]struct {
		plan  Plan
		chans []store.AlertChannel
		rules int
		want  string
	}{
		"Free, nothing yet":  {Free, nil, 0, "Your first alert adds your sign-in email. We email you one digest a day about problems with the services you pick."},
		"Pro, nothing yet":   {Pro, nil, 0, "Your first alert adds your sign-in email. We email you when a service you pick has a problem and when it recovers."},
		"alerts, no channel": {Pro, nil, 1, "You have no channel, so no alert is sent. Add one under Channels."},
		"Free, email":        {Free, []store.AlertChannel{email}, 1, "We email you one digest a day about problems with the services you pick."},
		"Pro, email":         {Pro, []store.AlertChannel{email}, 1, "We email you when a service you pick has a problem and when it recovers."},
		"Free, both":         {Free, []store.AlertChannel{email, slack}, 1, "When a service you pick has a problem or recovers, we send an alert to Slack as it happens, and email you one digest a day."},
		"Pro, three":         {Pro, []store.AlertChannel{email, slack, chat}, 1, "When a service you pick has a problem or recovers, we send an alert to your email, Slack and Google Chat as it happens."},
		"Free, no email":     {Free, []store.AlertChannel{slack}, 1, "When a service you pick has a problem or recovers, we send an alert to Slack as it happens."},
	} {
		t.Run(name, func(t *testing.T) {
			r := newListRig(t, 3, c.plan)
			r.watch(c.rules)

			for _, ch := range c.chans {
				ch.TeamID = r.s.TeamID
				r.alerts.channels = append(r.alerts.channels, ch)
			}

			if page := stdhtml.UnescapeString(r.view("/app/alerts")); !strings.Contains(page, c.want+" Your plan covers") {
				_, after, _ := strings.Cut(page, "<h1>Alerts</h1><p>")
				after, _, _ = strings.Cut(after, "</p>")
				t.Errorf("the page says %q, want %q", after, c.want)
			}
		})
	}
}

// Adding many is one batch, and neither the rules nor the channels are read
// once per service.
func TestI52AddingManyIsOneBatch(t *testing.T) {
	r := newListRig(t, 71, Pro)

	var told []uint32

	r.h.SetStatusAlertAdded(func(_ context.Context, _ uint64, id uint32) { told = append(told, id) })

	var slugs []string
	for _, ref := range r.refs {
		slugs = append(slugs, ref.Slug)
	}

	r.alerts.ruleReads, r.alerts.channelReads = 0, 0

	out, err := r.post(r.h.AlertAdd, r.cookie, "/app/alerts", url.Values{"service": slugs}, "")
	if err != nil {
		t.Fatal(err)
	}

	if got := location(t, out); got != "/app/alerts?msg=alerts_added" {
		t.Errorf("sent to %s", got)
	}

	if !slices.Equal(r.alerts.batches, []int{71}) || r.alerts.ruleReads > 1 || r.alerts.channelReads > 2 {
		t.Errorf("batches %v, rules read %d times, channels %d", r.alerts.batches, r.alerts.ruleReads, r.alerts.channelReads)
	}

	if len(r.alerts.rules) != 71 || len(r.alerts.channels) != 1 || len(told) != 71 {
		t.Errorf("%d rules, %d channels, told of %d", len(r.alerts.rules), len(r.alerts.channels), len(told))
	}

	// One audit row per alert, in one insert, and one for the channel.
	rows := r.audit.all()
	added := 0

	for _, row := range rows {
		if row.Action == ActAlertAdd && row.Outcome == OutcomeOK && row.TargetID != "" && strings.Contains(row.Detail, "Service ") {
			added++
		}
	}

	if added != 71 || !slices.Contains(r.audit.batches, 71) {
		t.Errorf("%d alert rows in batches %v", added, r.audit.batches)
	}
}

// The first channel cannot be added: no alert of the batch stays behind.
func TestI52ABatchIsRolledBackWithoutAChannel(t *testing.T) {
	r := newListRig(t, 5, Pro)
	r.h.d.Alerts = scopedAlerts{fakeAlerts: r.alerts, fail: map[string]error{"add channel": errDown}}

	_, err := r.post(r.h.AlertAdd, r.cookie, "/app/alerts", url.Values{"service": {"svc-001", "svc-002", "svc-003"}}, "")
	if statusOf(err) != http.StatusInternalServerError || len(r.alerts.rules) != 0 {
		t.Fatalf("%v, %d rules left", err, len(r.alerts.rules))
	}
}

// A bulk action reaches the team's own alerts and no other team's.
func TestI53ABulkActionCannotTouchAnotherTeamsAlert(t *testing.T) {
	r := newListRig(t, 3, Pro)
	r.watch(2)
	theirs := store.AlertRule{ID: 500, TeamID: r.s.TeamID + 1000, ServiceID: 101, Kind: store.RuleStatus, MinSeverity: 1}
	r.alerts.rules = append(r.alerts.rules, theirs)

	for _, form := range []url.Values{
		{"action": {"remove"}, "id": {"500"}},
		{"action": {"severity"}, "id": {"500"}, "min_severity": {"major-outage"}},
		{"action": {"remove"}, "id": {"999999"}},
	} {
		if _, err := r.bulk("", form); statusOf(err) != http.StatusNotFound {
			t.Errorf("%v: %v, want 404", form, err)
		}
	}

	out, err := r.bulk("", url.Values{"action": {"remove"}, "id": {"1", "500"}, "confirm": {"1"}})
	if err != nil {
		t.Fatal(err)
	}

	if got := location(t, out); !strings.HasPrefix(got, "/app/alerts?msg=alerts_removed&n=1&undo=") {
		t.Errorf("sent to %s", got)
	}

	if !slices.ContainsFunc(r.alerts.rules, func(x store.AlertRule) bool { return reflect.DeepEqual(x, theirs) }) || len(r.alerts.rules) != 2 {
		t.Errorf("rules left: %+v", r.alerts.rules)
	}

	if _, err := r.bulk("", url.Values{"action": {"severity"}, "id": {"2", "500"}, "min_severity": {"major-outage"}}); err != nil {
		t.Fatal(err)
	}

	for _, rule := range r.alerts.rules {
		want := uint8(1)
		if rule.ID == 2 {
			want = uint8(status.Major)
		}

		if rule.TeamID == theirs.TeamID && rule.MinSeverity != 1 || rule.TeamID == r.s.TeamID && rule.MinSeverity != want {
			t.Errorf("rule %d now alerts from %d", rule.ID, rule.MinSeverity)
		}
	}
}

// Without the form's token nothing happens.
func TestI53ABulkActionNeedsTheToken(t *testing.T) {
	r := newListRig(t, 3, Pro)
	r.watch(3)

	_, err := r.bulk("", url.Values{"action": {"remove"}, "id": span(1, 3), "confirm": {"1"}, "csrf": {"forged"}})
	if statusOf(err) != http.StatusForbidden || len(r.alerts.rules) != 3 {
		t.Fatalf("%v, %d rules left", err, len(r.alerts.rules))
	}

	if rows := r.audit.all(); len(rows) == 0 || rows[len(rows)-1].TargetID != "/app/alerts/bulk" {
		t.Errorf("the refusal is not in the audit log by its route: %+v", rows)
	}
}

// Removing more than one asks first, says how many and names up to five.
func TestI54RemovingMoreThanOneAsksFirst(t *testing.T) {
	r := newListRig(t, 30, Pro)
	r.watch(30)

	out, err := r.bulk("page=2&q=service", url.Values{"action": {"remove"}, "id": span(1, 8)})
	if err != nil {
		t.Fatal(err)
	}

	page := stdhtml.UnescapeString(html(t, out))
	_, dialog, ok := strings.Cut(page, `id="confirm-remove"`)
	dialog, _, _ = strings.Cut(dialog, "</form>")

	for _, want := range []string{"Remove 8 alerts?", "Service 001", "Service 005", "and 3 more", `name="confirm" value="1"`,
		`name="id" value="8"`, `action="/app/alerts/bulk?page=2&q=service"`, `href="/app/alerts?page=2&q=service"`} {
		if !ok || !strings.Contains(dialog, want) {
			t.Errorf("the confirmation lacks %q", want)
		}
	}

	if strings.Contains(dialog, "Service 006") || len(r.alerts.rules) != 30 || len(r.audit.all()) != 0 {
		t.Errorf("more than five names, or something was done: %d rules", len(r.alerts.rules))
	}

	// One is asked about too, and goes when that is confirmed.
	out, err = r.bulk("", url.Values{"action": {"remove"}, "id": {"3"}})
	if err != nil {
		t.Fatal(err)
	}

	if page := html(t, out); !strings.Contains(page, "Remove 1 alert?") || len(r.alerts.rules) != 30 {
		t.Errorf("one alert was not asked about; %d rules left", len(r.alerts.rules))
	}

	out, err = r.bulk("page=2&q=service", url.Values{"action": {"remove"}, "id": {"3"}, "confirm": {"1"}})
	if err != nil {
		t.Fatal(err)
	}

	if got := location(t, out); !strings.HasPrefix(got, "/app/alerts?page=2&q=service&msg=alerts_removed&n=1&undo=") || len(r.alerts.rules) != 29 {
		t.Errorf("sent to %s with %d rules left", got, len(r.alerts.rules))
	}

	if page := r.view("/app/alerts?msg=alerts_removed&n=4"); !strings.Contains(page, "4 alerts removed.") {
		t.Error("the notice does not give the count")
	}
}

// "All matching" is resolved on the server with the filters of the address,
// and is confirmed by the IDs it found: what matches later is not removed.
func TestI54AllMatchingIsConfirmedByItsIDs(t *testing.T) {
	r := newListRig(t, 30, Pro)
	r.watch(30)

	out, err := r.bulk("category=gateway", url.Values{"action": {"remove"}, "scope": {"all"}, "shown": {"9"}, "confirm": {"1"}})
	if err != nil {
		t.Fatal(err)
	}

	page := stdhtml.UnescapeString(html(t, out))
	if !strings.Contains(page, "Remove 10 alerts?") || !strings.Contains(page, "10 alerts match now, not 9.") || len(r.alerts.rules) != 30 {
		t.Fatalf("the confirmation does not give the count now:\n%s", page)
	}

	got := regexp.MustCompile(`name="id" value="(\d+)"`).FindAllStringSubmatch(page[strings.Index(page, `id="confirm-remove"`):], -1)
	form := url.Values{"action": {"remove"}, "confirm": {"1"}}

	for _, m := range got[:10] {
		form.Add("id", m[1])
	}

	if _, err := r.bulk("category=gateway", form); err != nil {
		t.Fatal(err)
	}

	for _, rule := range r.alerts.rules {
		if (rule.ServiceID-101)%3 == 1 {
			t.Errorf("a gateway is left: %d", rule.ServiceID)
		}
	}

	if len(r.alerts.rules) != 20 {
		t.Errorf("%d rules left, want 20", len(r.alerts.rules))
	}

	// Severity needs no confirmation.
	if _, err := r.bulk("category=coding", url.Values{"action": {"severity"}, "scope": {"all"}, "min_severity": {"partial-outage"}}); err != nil {
		t.Fatal(err)
	}

	changed := 0

	for _, rule := range r.alerts.rules {
		if rule.MinSeverity == uint8(status.Partial) {
			changed++
		}
	}

	if changed != 10 {
		t.Errorf("%d changed, want the 10 coding tools", changed)
	}
}

// What the bulk form refuses: more than 500 IDs, no pick, no such action.
func TestI53WhatTheBulkFormRefuses(t *testing.T) {
	r := newListRig(t, 3, Pro)
	r.watch(3)

	for name, form := range map[string]url.Values{
		"501 ids":     {"action": {"remove"}, "id": span(1, 501), "confirm": {"1"}},
		"nothing":     {"action": {"remove"}},
		"no action":   {"id": {"1"}},
		"no severity": {"action": {"severity"}, "id": {"1"}, "min_severity": {"operational"}},
	} {
		if _, err := r.bulk("", form); statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s: %v, want 400", name, err)
		}
	}

	if len(r.alerts.rules) != 3 {
		t.Errorf("%d rules left", len(r.alerts.rules))
	}
}

// One audit row per alert changed, written as one insert, and none lost to
// the limit on refused rows.
func TestI55ABulkActionWritesARowPerAlert(t *testing.T) {
	r := newListRig(t, 40, Pro)
	r.watch(40)
	r.alerts.rules[0].MinSeverity = uint8(status.Major)

	if _, err := r.bulk("", url.Values{"action": {"severity"}, "id": span(1, 40), "min_severity": {"major-outage"}}); err != nil {
		t.Fatal(err)
	}

	// The one that already was from a major outage did not change.
	if !slices.Equal(r.audit.batches, []int{39}) {
		t.Fatalf("batches %v", r.audit.batches)
	}

	if got := describe(r.audit.all()[0]); got != `Changed “Alert me from” of the alert "Service 002, status" to Major outage.` {
		t.Errorf("worded %q", got)
	}

	if _, err := r.bulk("", url.Values{"action": {"remove"}, "id": span(1, 40), "confirm": {"1"}}); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(r.audit.batches, []int{39, 40}) || r.a.Dropped() != 0 {
		t.Fatalf("batches %v, %d dropped", r.audit.batches, r.a.Dropped())
	}

	if got := describe(r.audit.all()[39]); got != `Removed the alert "Service 001, status".` {
		t.Errorf("worded %q", got)
	}
}

// A pick past the plan's limit is refused whole, with the room left.
func TestI56ABatchPastTheFreeLimitAddsNothing(t *testing.T) {
	r := newListRig(t, 6, Free)
	r.watch(2)

	_, err := r.post(r.h.AlertAdd, r.cookie, "/app/alerts", url.Values{"service": {"svc-003", "svc-004"}}, "")
	if statusOf(err) != http.StatusForbidden || !strings.Contains(err.Error(), "You can add 1 more service.") || len(r.alerts.rules) != 2 {
		t.Fatalf("%v, %d rules", err, len(r.alerts.rules))
	}

	if rows := r.audit.all(); len(rows) != 1 || rows[0].Outcome != OutcomeRefused {
		t.Errorf("rows %+v", rows)
	}
}

// The panel marks each service with its category, and the buttons script
// needs are on the page but hidden without it.
func TestI57TheAddPanelHasCategoriesAndSelectAll(t *testing.T) {
	r := newListRig(t, 6, Free)

	page := r.view("/app/alerts")
	for _, want := range []string{`data-cat="gateway"`, `id="pick-cat"`, `<option value="coding">`,
		`id="pick-all"`, `id="pick-clear"`, `id="pick-selected" aria-live="polite"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the panel lacks %s", want)
		}
	}

	if !regexp.MustCompile(`id="pick-tools"[^>]* hidden`).MatchString(page) {
		t.Error("the panel's script controls are shown without script")
	}
}

// Activity and the audit log have a way back one page.
func TestI58ActivityAndAuditGoBackOnePage(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	root, _ := r.signIn("root@example.com")
	r.seed(s.TeamID, s.UserID, 170, ActKeyCreate)

	newer := regexp.MustCompile(`href="([^"]*)" rel="prev"`)
	older := regexp.MustCompile(`href="(/[^"]*before=\d+)"[^>]*>Older`)

	walk := func(name string, view func(url.Values) string) {
		var seen []string

		q := url.Values{}
		for range 3 {
			page := stdhtml.UnescapeString(view(q))
			seen = append(seen, q.Get("before"))

			m := older.FindStringSubmatch(page)
			if m == nil {
				t.Fatalf("%s: no Older link", name)
			}

			u, _ := url.Parse(m[1])
			q = u.Query()
		}

		// q is page 4. Newer leads to page 3, then 2, then 1.
		for i := 2; i >= 0; i-- {
			m := newer.FindStringSubmatch(stdhtml.UnescapeString(view(q)))
			if m == nil {
				t.Fatalf("%s: no Newer link", name)
			}

			u, _ := url.Parse(m[1])
			q = u.Query()

			if q.Get("before") != seen[i] {
				t.Fatalf("%s: Newer leads to before=%q, want %q", name, q.Get("before"), seen[i])
			}
		}

		if newer.MatchString(view(q)) {
			t.Errorf("%s: the first page has a Newer link", name)
		}
	}

	walk("activity", func(q url.Values) string { return r.activity(cookie, q) })
	walk("audit", func(q url.Values) string {
		out, err := r.get(r.h.AdminAudit, root, q)
		if err != nil {
			t.Fatal(err)
		}

		return section(html(t, out), "rows")
	})
}

// A service with no status is not counted among those without a problem.
func TestTheOverviewCountsOnlyWhatWasRead(t *testing.T) {
	r := newListRig(t, 4, Pro)
	r.watch(4)

	read := r.h.d.Shown
	// No answer, and an answer that there is no data.
	for _, unread := range []struct {
		st status.Status
		ok bool
	}{{0, false}, {status.NoData, true}} {
		r.h.d.Shown = func(id uint32) (status.Status, bool) {
			if id == 101 {
				return unread.st, unread.ok
			}

			return read(id)
		}

		if page := r.view("/app"); !strings.Contains(page, "of 3, 1 with no data</small>") {
			t.Errorf("the overview does not say that one of four has no data: %v, %v", unread.st, unread.ok)
		}
	}

	r.h.d.Shown = read
	if page := r.view("/app"); !strings.Contains(page, "<small>of 4</small>") || strings.Contains(page, "with no data</small>") {
		t.Error("the overview does not count four when all are read")
	}
}
