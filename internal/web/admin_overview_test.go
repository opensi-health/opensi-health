package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/vitals"
)

// part is the text between an element's id and the end of its box.
func part(t *testing.T, body, id string) string {
	t.Helper()

	_, after, ok := strings.Cut(body, `id="`+id+`"`)
	if !ok {
		t.Fatalf("no part %q", id)
	}

	end := strings.Index(after, "</section>")
	if end < 0 {
		t.Fatalf("part %q has no end", id)
	}

	return after[:end]
}

// What waits for the operator is told apart from what only goes on, and a day
// with nothing to do says so.
func TestTheOverviewAsksOnlyForWhatAPersonCanDo(t *testing.T) {
	w, now := site(t)
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Admin: true, CSRF: "tok"} }

	var (
		view = vitals.View{Started: now.Add(-3 * time.Hour),
			Processor: vitals.Processor{Known: true, Cores: 0.03, Limit: 0.15, Share: 0.2},
			Memory:    vitals.Memory{Known: true, Used: 142 << 20, Limit: 250 << 20, Share: 0.57},
			Pages:     vitals.Pages{Read: 412, Half: 30 * time.Millisecond, Most: 300 * time.Millisecond}}
		work    = store.OperatorWork{Claims: 4, Websites: 12, WebsitesDown: 1, NoAccount: 7, Weekly: 31, Places: map[string]int{"email": 20, "slack": 3, "discord": 1}}
		workErr error
	)

	w.PostHogKey, w.PostHogHost, w.PostHogAssets = "phc_test", "https://ph.example.test", "https://pa.example.test"
	w.Vitals = func(time.Time) vitals.View { return view }
	w.Work = func(context.Context, time.Time) (store.OperatorWork, error) { return work, workErr }
	w.Launch = func(*gofr.Context) ([]Switch, []WaitCount, error) {
		// An open one has no list on /admin/waitlist, so it is not counted.
		return nil, []WaitCount{{Waiting: 2}, {Waiting: 3}, {Live: true, Open: true, Waiting: 40}}, nil
	}

	get := func() string {
		page := do(t, w.admin, in{url: "/admin"})
		if page.code != 200 || leaks(page.body) != "" {
			t.Fatalf("%d %q", page.code, leaks(page.body))
		}

		return page.body
	}

	body := get()
	needs := part(t, body, "attention")

	mustHave(t, "a quiet day", body, "Nothing needs you right now.")
	mustHave(t, "a quiet day", needs, "All clear")
	mustLack(t, "a quiet day", needs, "pill-")
	mustHave(t, "going on", part(t, body, "going-on"), "Nothing here needs you", "No incident is open")
	mustHave(t, "the server", part(t, body, "server"), "20% in use", "57% in use", "142 of 250 MB", "30 ms", "19 of 20 within 300 ms, from 412 pages in the last hour", "Started 3 hours ago")
	mustLack(t, "the server", part(t, body, "server"), "At its limit", "Nearly full", "Slow")
	mustHave(t, "in use", part(t, body, "use"), "20 email, 3 Slack, 1 Discord", "Alerts without an account</dt><dd>7<", "12, 1 not answering", `<a href="/admin/digest">31</a>`, `<a href="/admin/waitlist">5</a>`)

	// A bad evening: each thing once, and each with what to do.
	view.Processor = vitals.Processor{Known: true, Cores: 0.149, Limit: 0.15, Share: 0.993, High: true, Since: now.Add(-83 * time.Minute)}
	view.Memory = vitals.Memory{Known: true, Used: 236 << 20, Limit: 250 << 20, Share: 0.944, High: true}
	view.Pages = vitals.Pages{Read: 412, Half: 500 * time.Millisecond, Most: 5 * time.Second, Slow: true}
	work.PaymentsLate, work.LateWho = 1, []string{"ann@example.com"}
	work.PaymentsStopped, work.StoppedWho = 2, []string{"bob@example.com", "cy@example.com"}
	work.Corrections, work.AlertsFailed, work.AlertsCapped = 2, map[string]int{"webhook": 2, "email": 1}, 4

	body = get()
	mustHave(t, "a bad evening", body, "6 things need you.")
	mustHave(t, "a bad evening", part(t, body, "attention"), "The processor is at its limit", "It has been for 83 min. Pages are slow because of it.",
		"Memory is nearly used up", "236 of 250 MB", "1 payment failed", "2 owners ask for a correction", `href="/admin/owners"`,
		"3 alerts did not go out", "1 email, 2 webhook or other chat", "the server log says why", "4 alert emails not sent", "From a***@example.com. The payment company tries again by itself.", `href="https://app.dodopayments.com"`,
		"2 plans stopped over a failed payment", "From b***@example.com, c***@example.com. The paid plan has stopped until they pay.")
	mustLack(t, "masked addresses", body, "ann@example.com", "bob@example.com")
	mustLack(t, "a page with an address", body, "phc_test")
	mustLack(t, "a bad evening", part(t, body, "attention"), "All clear", ">Pages are slow<", "Incident")
	mustHave(t, "the server", part(t, body, "server"), "At its limit", "Nearly full", "Slow")

	// Memory only and slow pages only are told by themselves.
	view.Processor.High = false
	mustHave(t, "slow pages", part(t, get(), "attention"), "Pages are slow", "One in twenty took longer than a second")

	// What cannot be counted is not called clear.
	workErr = errors.New("Error 1146 (42S02): Table 'opensi.owner_requests' doesn't exist")
	view.Memory.High, view.Pages.Slow = false, false

	body = get()
	mustHave(t, "no database", part(t, body, "attention"), "could not be counted")
	mustLack(t, "no database", body, "All clear", `id="use"`)

	// An instance with neither shows neither.
	w.Vitals, w.Work = nil, nil
	mustLack(t, "neither", get(), `id="server"`, `id="use"`)
}

// A status page out of reach is a person's to look at after an hour, not
// before, and not in the first hour of a start.
func TestTheOverviewNamesStatusPagesOutOfReach(t *testing.T) {
	w, now := siteFrom(t, fixture{silent: []string{"huggingface", "groq"}})
	s := w.Engine.Build(now)

	if n := pagesNeed(s, now.Add(-10*time.Minute), now); n != nil {
		t.Errorf("ten minutes after the start: %+v", n)
	}

	n := pagesNeed(s, now.Add(-2*time.Hour), now)
	if n == nil || !strings.HasSuffix(n.Title, "status pages can’t be read") && !strings.HasSuffix(n.Title, "status page can’t be read") || len(n.Links) == 0 {
		t.Fatalf("two hours after the start: %+v", n)
	}

	if len(n.Links) > namedMost || n.Title != Count(len(n.Links)+n.More, "status page", "status pages")+" can’t be read" {
		t.Errorf("%q names %d and leaves out %d", n.Title, len(n.Links), n.More)
	}

	for _, l := range n.Links {
		if !strings.HasPrefix(l.URL, "/status/") {
			t.Errorf("%+v", l)
		}
	}
}

// A provider's own incident is told as going on, never as something to do.
func TestAProvidersIncidentNeedsNobody(t *testing.T) {
	w, now := siteFrom(t, fixture{silent: []string{"huggingface", "groq"}})
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Admin: true, CSRF: "tok"} }

	named(t, w, now, "groq", "This is due to an ongoing Supabase outage.")

	body := do(t, w.admin, in{url: "/admin"}).body
	mustHave(t, "going on", part(t, body, "going-on"), "Incident</span>", "Groq: ", `href="/incidents/`)
	mustHave(t, "needs", part(t, body, "attention"), "All clear")
	mustLack(t, "needs", part(t, body, "attention"), "Groq")
}

func TestLateChecksAreSaidOnTheOverview(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)

	if n := serverNeeds(vitals.View{}, sched.Punctual{Checks: 900, Late: 3, Worst: 12 * time.Second}, now); len(n) != 0 {
		t.Errorf("a few late checks need nobody: %+v", n)
	}

	n := serverNeeds(vitals.View{}, sched.Punctual{Checks: 900, Late: 300, Worst: 75 * time.Second, Often: true}, now)
	if len(n) != 1 || n[0].Text != "300 checks in the last hour began more than 10 seconds late, the latest by 75 s." {
		t.Errorf("%+v", n)
	}

	busy := vitals.View{Processor: vitals.Processor{Known: true, High: true, Cores: 0.15, Limit: 0.15, Since: now.Add(-time.Minute)}}
	if n = serverNeeds(busy, sched.Punctual{Often: true}, now); len(n) != 1 || !strings.Contains(n[0].Text, "Checks start late because of it.") {
		t.Errorf("one cause is told twice, or not: %+v", n)
	}
}

func TestSpendIsSummedByProvider(t *testing.T) {
	got := byProvider([]adminDay{
		{Day: "2026-12-25", Rows: []adminSpend{{Service: "OpenAI", Kind: "llm", Calls: 2, USD: 0.1}, {Service: "Groq", Kind: "llm", Calls: 1, USD: 0.3}}},
		{Day: "2026-12-24", Rows: []adminSpend{{Service: "OpenAI", Kind: "llm", Calls: 3, USD: 0.4}}},
	})

	if len(got) != 2 || got[0].Service != "OpenAI" || got[0].Calls != 5 || got[0].USD != 0.5 || got[1].Calls != 1 {
		t.Errorf("%+v", got)
	}
}

// Model checks that the day's budget keeps from running are something for a
// person. Where no model is called, the page does not speak of them.
func TestTheOverviewSaysWhenTheBudgetIsSpent(t *testing.T) {
	w, now := site(t)
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Admin: true, CSRF: "tok"} }

	cost := w.Config.Get().Cost
	shipped := cost.Cost.DailyBudgetUSD

	t.Cleanup(func() { cost.Cost.DailyBudgetUSD = shipped })

	keyed := func(string) string { return "key" }
	cheapest := sched.Ceiling(sched.New(sched.Options{Config: w.Config, Getenv: keyed}).CheapestModel(), cost)
	// Room for a hundred of the cheapest calls, so that a part of it is not
	// already too little for one.
	budget := 100 * cheapest

	for _, c := range []struct {
		name          string
		getenv        func(string) string
		budget, spent float64
		says          string
	}{
		{"nothing spent", keyed, budget, 0, ""},
		{"most of it", keyed, budget, 0.9 * budget, "Today’s budget for calls is nearly used up"},
		// Under the whole budget, and still no call fits what is left.
		{"no room for a call", keyed, budget, budget - cheapest/2, "Today’s budget for calls is used up"},
		{"all of it", keyed, budget, budget, "Today’s budget for calls is used up"},
		{"too small for a call", keyed, cheapest / 2, 0, "The day’s budget is too small for one call to a model"},
		{"no model is called", nil, budget, budget, ""},
	} {
		cost.Cost.DailyBudgetUSD = c.budget
		w.Sched = sched.New(sched.Options{Config: w.Config, Getenv: c.getenv})
		w.Sched.Guard().Load([]sched.Spend{{Day: now.UTC().Format("2006-01-02"), Service: 1, Kind: "k", Calls: 1, USD: c.spent}}, now)

		body := do(t, w.admin, in{url: "/admin"}).body
		needs := part(t, body, "attention")

		if c.says == "" {
			mustLack(t, c.name, needs, "/admin/spend", "half as often")

			continue
		}

		mustHave(t, c.name, needs, c.says, `href="/admin/spend"`)
		mustLack(t, c.name, body, "Nothing needs you right now.", "All clear")
	}
}
