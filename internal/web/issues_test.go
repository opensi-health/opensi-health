package web

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// issueBook is an IssueRepo in memory. It filters as the store does.
type issueBook struct {
	mu   sync.Mutex
	rows []store.Issue
	err  error
	slow time.Duration
	// answers is how our answers stand, by the message.
	answers map[uint64]store.WrittenTo
}

func (b *issueBook) AnswersTo(context.Context, []uint64) (map[uint64]store.WrittenTo, error) {
	return b.answers, nil
}

func (b *issueBook) SaveIssue(_ context.Context, i store.Issue) error {
	time.Sleep(b.slow)

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.err != nil {
		return b.err
	}

	i.ID = uint64(len(b.rows) + 1)
	b.rows = append(b.rows, i)

	return nil
}

func (b *issueBook) match(f store.IssueFilter, i store.Issue) bool {
	all := strings.ToLower(strings.Join([]string{i.Name, i.Link, i.Page, i.Text, i.Email}, "\n"))

	return (f.State == "" || (f.State == "closed") == !i.Closed.IsZero()) && (f.State != "waiting" || i.Direct && i.Email != "") && (f.About == "" || f.About == i.About) && (f.IDs == nil || slices.Contains(f.IDs, i.ID)) &&
		strings.Contains(all, strings.ToLower(f.Query)) && (f.Upto == 0 || i.ID <= f.Upto)
}

func (b *issueBook) Issues(_ context.Context, f store.IssueFilter, limit, offset int) ([]store.Issue, store.IssueCount, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	var (
		out []store.Issue
		n   store.IssueCount
	)

	for _, i := range slices.Backward(b.rows) {
		if !b.match(f, i) {
			continue
		}

		if n.Total++; n.Total > offset && len(out) < limit {
			out = append(out, i)
		}

		n.Newest = max(n.Newest, i.ID)
	}

	return out, n, b.err
}

func (b *issueBook) OpenIssues(_ context.Context) (n store.IssuesOpen, err error) {
	for _, i := range b.rows {
		if i.Closed.IsZero() {
			n.Open++

			if i.Direct && i.Email != "" {
				n.Waiting++
			}

			if i.Email != "" {
				n.Addressed++
			}
		}
	}

	return n, b.err
}

func (b *issueBook) flip(closed bool, now time.Time, pick func(store.Issue) bool) (int, error) {
	n := 0

	for k, i := range b.rows {
		if i.Closed.IsZero() == closed && pick(i) {
			n++

			b.rows[k].Closed, b.rows[k].Answered = time.Time{}, time.Time{}
			if closed {
				b.rows[k].Closed = now
			}
		}
	}

	return n, b.err
}

func (b *issueBook) SwitchIssues(_ context.Context, ids []uint64, closed bool, now time.Time) (int, error) {
	return b.flip(closed, now, func(i store.Issue) bool { return slices.Contains(ids, i.ID) })
}

func (b *issueBook) SwitchMatching(_ context.Context, f store.IssueFilter, closed bool, now time.Time) (int, error) {
	return b.flip(closed, now, func(i store.Issue) bool { return b.match(f, i) })
}

func (b *issueBook) AnswerIssues(_ context.Context, f store.IssueFilter, now time.Time) (int, error) {
	n := 0

	for k, i := range b.rows {
		if i.Answered.IsZero() && b.match(f, i) {
			n++

			b.rows[k].Closed, b.rows[k].Answered = now, now
		}
	}

	return n, b.err
}

func (b *issueBook) RemoveIssues(_ context.Context, ids []uint64) (int, error) {
	n := len(b.rows)
	b.rows = slices.DeleteFunc(b.rows, func(i store.Issue) bool { return slices.Contains(ids, i.ID) })

	return n - len(b.rows), b.err
}

func issueSite(t *testing.T) (*Web, *issueBook) {
	t.Helper()

	w, _ := site(t)
	b := &issueBook{}
	w.Issues, w.Caps = b, allLive{}

	return w, b
}

// allLive is an instance where every feature is on.
type allLive struct{}

func (allLive) Live(string) bool      { return true }
func (allLive) WeeklyPromise() string { return "" }
func (allLive) KeepsKeys() bool       { return true }

func as(v Viewer) func(*gofr.Context) Viewer { return func(*gofr.Context) Viewer { return v } }

func send(t *testing.T, w *Web, ip string, form map[string]string) out {
	t.Helper()

	return do(t, w.issueSend, in{method: "POST", url: issuePath, ip: ip, form: form})
}

// thanked reports whether the answer says that the report is stored.
func thanked(o out) bool { return o.code == 200 && strings.Contains(o.body, "Thank you, we have it") }

func TestN1TheFormIsReachableFromEveryPage(t *testing.T) {
	t.Parallel()

	w, _ := issueSite(t)

	for name, page := range map[string]out{
		"home": do(t, w.home, in{}), "tools": do(t, w.tools, in{}), "privacy": do(t, w.static_("privacy"), in{}),
		"a status page": do(t, w.status, in{path: map[string]string{"slug": "openai"}}), "a 404": do(t, w.notFound, in{}),
		"the report search": do(t, w.reportFind, in{query: map[string]string{"q": ""}}),
	} {
		if !strings.Contains(page.body, `href="/report-an-issue"`) {
			t.Errorf("%s has no link to the form", name)
		}
	}

	w.SessionCookie = "s"
	w.Viewer = as(Viewer{SignedIn: true, Email: "ann@example.com"})

	if app := do(t, func(ctx *gofr.Context) (any, error) {
		return w.Page(ctx, "app_message", map[string]any{"Section": "alerts", "Heading": "Hello"})
	}, in{url: "/app"}); !strings.Contains(app.body, `class="side"`) || !strings.Contains(app.body, `href="/contact"`) {
		t.Errorf("the signed-in sidebar has no way to write to us")
	}

	// A search that finds nothing leads to the form with the name filled in.
	if page := do(t, w.reportFind, in{query: map[string]string{"q": "zzyzx & co"}}); !strings.Contains(page.body, `/report-an-issue?about=website&amp;name=zzyzx&#43;%26&#43;co`) {
		t.Error("a search with no match does not lead to the form")
	}

	// The pages of a build without a store have no form and no link to one.
	w.Issues = nil
	w.cache = map[string]cached{}

	if do(t, w.issue, in{url: issuePath}).code != 404 || send(t, w, "", map[string]string{"about": "other", "text": "x"}).code != 404 {
		t.Error("the form answers with nowhere to keep a report")
	}

	if strings.Contains(do(t, w.static_("about"), in{}).body, "report-an-issue") {
		t.Error("a page links to a form that is not there")
	}
}

// One box and one button: the page the visitor was on is filled in, and they
// are asked nothing they need not answer.
func TestTheFormIsOneBoxWithThePageFilledIn(t *testing.T) {
	t.Parallel()

	w, _ := issueSite(t)
	from := func(page string) string {
		return do(t, w.issue, in{url: issuePath, header: map[string]string{"Referer": "https://opensi.health" + page}}).body
	}

	body := from("/status/openai?token=abc")
	for _, want := range []string{
		`name="page" value="/status/openai" checked> <span>About this page: <b>OpenAI status</b>`, "You don’t need an account", `content="noindex"`,
		`Is OpenAI down for you right now? <a href="/report?q=OpenAI">`, `href="/report-an-issue?about=security"`, `name="about" value="status"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the form has no %q", want)
		}
	}

	form := body[strings.Index(body, `<form id="issue-form"`):]
	form = form[:strings.Index(form, "</form>")]

	if n := strings.Count(form, "required"); n != 1 || strings.Count(form, "<textarea") != 1 || strings.Count(form, "<button") != 1 || strings.Contains(form, "<select") {
		t.Errorf("the form asks for %d things: %s", n, form)
	}

	if strings.Contains(body, "abc") {
		t.Error("the query of the page they came from is on the page")
	}

	for page, want := range map[string]string{
		"/is-openai-down": "<b>OpenAI status</b>", "/incidents/12": "<b>Incident 12</b>", "/pricing": "<b>Pricing</b>", "/latency/openai": "<b>/latency/openai</b>", "/status/nobody": "<b>/status/nobody</b>",
	} {
		if !strings.Contains(from(page), want) {
			t.Errorf("from %s: no %s", page, want)
		}
	}

	// A bare "/" is what a page that hides its name sends, so it names no page.
	if strings.Contains(from("/"), "About this page") {
		t.Error("the form is about the home page for a referrer that names no page")
	}

	if body := do(t, w.issue, in{url: issuePath}).body; strings.Contains(body, "About this page") || strings.Contains(body, "down for you") {
		t.Error("the form is about a page nobody came from")
	}

	// With the counter off, nothing leads to it.
	b := *w.Config.Get()
	cost := *b.Cost
	cost.Flags.Crowd = false
	b.Cost = &cost
	w.Config = config.Static(&b)

	if strings.Contains(from("/status/openai"), "/report?q=") {
		t.Error("the form leads to a counter this instance does not have")
	}
}

// The subject comes from the link or from the page, never from a question.
func TestThePageSaysWhatAReportIsAbout(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ named, page, want string }{
		{"", "", "other"}, {"", "/", "other"}, {"", "/map", "other"}, {"bribe", "/map", "other"},
		{"", "/status/openai", "status"}, {"", "/is-openai-down", "status"}, {"", "/incidents/12", "status"}, {"", "/incidents", "status"},
		{"", "/app/billing", "billing"}, {"", "/pricing", "billing"}, {"", "/signin", "billing"},
		{"website", "", "website"}, {"security", "/status/openai", "security"}, {"billing", "", "billing"},
		// The form of one page, with "About this page" unticked.
		{"status", "", "other"},
	} {
		if got := issueSubject(tc.named, tc.page).Key; got != tc.want {
			t.Errorf("%q on %q is about %q, want %q", tc.named, tc.page, got, tc.want)
		}
	}
}

func TestAMissingServiceIsOneBox(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)

	page := do(t, w.issue, in{url: issuePath, query: map[string]string{"about": "website", "name": "Acme"}, header: map[string]string{"Referer": "https://opensi.health/report"}})
	if !strings.Contains(page.body, `value="Acme"`) || strings.Contains(page.body, `name="email"`) || strings.Contains(page.body, "<textarea") || strings.Contains(page.body, `name="page"`) {
		t.Error("the form asks for more than a name")
	}

	for n, tc := range []struct{ typed, link string }{{"Acme", ""}, {"acme.example/docs", "acme.example/docs"}, {"https://acme.example", "https://acme.example"}, {"javascript:alert(1)", ""}} {
		res := send(t, w, "", map[string]string{"about": "website", "name": tc.typed})
		if !thanked(res) || len(b.rows) != n+1 || b.rows[n].Name != tc.typed || b.rows[n].Link != tc.link || b.rows[n].About != "website" {
			t.Errorf("%q: %d, stored %+v", tc.typed, res.code, b.rows)
		}
	}
}

func TestEachSubjectIsStoredAsItWasTyped(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)

	for n, tc := range []struct {
		form map[string]string
		want store.Issue
	}{
		{
			map[string]string{"about": "status", "page": " /status/openai ", "text": "It is up.\r\nSee https://status.example/incidents/elevated-errors-on-many-models-2026-12-22 ", "email": "ann@example.com"},
			store.Issue{About: "status", Page: "/status/openai", Text: "It is up.\nSee https://status.example/incidents/elevated-errors-on-many-models-2026-12-22", Email: "ann@example.com"},
		},
		{map[string]string{"about": "website", "name": "Приклад 例え"}, store.Issue{About: "website", Name: "Приклад 例え"}},
		{map[string]string{"page": "/map", "text": "<script>alert(1)</script>"}, store.Issue{About: "other", Page: "/map", Text: "<script>alert(1)</script>"}},
		{
			map[string]string{"text": "चार्ज दो बार हुआ 🙏 مرحبا", "name": "not asked for", "page": "/app/billing"},
			store.Issue{About: "billing", Page: "/app/billing", Text: "चार्ज दो बार हुआ 🙏 مرحبا", Direct: true},
		},
		{map[string]string{"text": strings.Repeat("ß", store.IssueText)}, store.Issue{About: "other", Text: strings.Repeat("ß", store.IssueText)}},
		{map[string]string{"about": "security", "page": "/map", "text": "a\u202Eb\x00c"}, store.Issue{About: "security", Text: "abc", Direct: true}},
		// Only a page of ours is one.
		{map[string]string{"text": "x", "page": `"><script>`}, store.Issue{About: "other", Text: "x"}},
	} {
		res := send(t, w, fmt.Sprintf("198.51.100.%d", n+1), tc.form)
		if !thanked(res) || strings.Contains(res.body, "within") || strings.Contains(res.body, "<script>alert") {
			t.Fatalf("%s: %d, or the thanks are wrong", tc.want.About, res.code)
		}

		got := b.rows[len(b.rows)-1]
		tc.want.ID, tc.want.At = got.ID, w.Now().UTC()

		if got != tc.want {
			t.Errorf("stored %+v\nwant   %+v", got, tc.want)
		}

		if back := strings.Contains(res.body, `class="btn">Back to `); back != (tc.want.Page != "") {
			t.Errorf("%s: a way back: %v", tc.want.About, back)
		}

		if says := strings.Contains(res.body, "we write to ann@example.com"); says != (tc.want.Email != "") {
			t.Errorf("%s: says where an answer goes: %v", tc.want.About, says)
		}

		if res.ex.ResponseHeader("Cache-Control") != "no-store" {
			t.Errorf("%s: the thanks can be stored", tc.want.About)
		}
	}
}

// There is no address that thanks somebody who sent nothing.
func TestNobodyIsThankedForNothing(t *testing.T) {
	t.Parallel()

	w, _ := issueSite(t)

	for _, q := range []map[string]string{nil, {"sent": "other"}, {"sent": "1", "page": "/map"}} {
		if res := do(t, w.issue, in{url: issuePath, query: q}); strings.Contains(res.body, "Thank you") || !strings.Contains(res.body, "issue-form") {
			t.Errorf("%v: thanks for nothing", q)
		}
	}
}

func TestARefusedReportKeepsWhatWasTyped(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)

	for why, tc := range map[string]struct {
		form map[string]string
		says string
		kept string
	}{
		"no text":            {map[string]string{"text": " \n ", "page": "/status/groq"}, "Write a few words", `value="/status/groq" checked`},
		"too long":           {map[string]string{"text": strings.Repeat("x", 2001)}, "This is 2,001", "xxxx</textarea>"},
		"no name":            {map[string]string{"about": "website"}, "Give the name", ""},
		"a name too long":    {map[string]string{"about": "website", "name": strings.Repeat("n", 121)}, "Keep it to 120", "nnn"},
		"not an address":     {map[string]string{"text": "hello", "email": "ann@"}, "email address doesn’t look right", ">hello</textarea>"},
		"two addresses":      {map[string]string{"text": "hello", "email": "Ann <a@b.example>"}, "email address doesn’t look right", ">hello</textarea>"},
		"a program":          {map[string]string{"text": "hello", issueTrap: "x"}, "hidden from people", ">hello</textarea>"},
		"a key":              {map[string]string{"text": "my key sk-proj-abc123abc123abc123 fails"}, "looked like a key or a card number", "my key [removed] fails"},
		"a long token":       {map[string]string{"text": "use " + strings.Repeat("A1b2", 12)}, "looked like a key or a card number", "use [removed]"},
		"a key in a name":    {map[string]string{"about": "website", "name": "https://acme.example/v1?api_key=sk-ant-api03-abc123abc1231234567890"}, "looked like a key or a card number", `value="https://acme.example/v1?api_key=[removed]"`},
		"only blanks":        {map[string]string{"text": "\u200b\u3164\u00ad"}, "Write a few words", ""},
		"a card number":      {map[string]string{"page": "/app/billing", "text": "card 4242 4242-4242 4242 was charged"}, "looked like a key or a card number", "card [removed] was charged"},
		"script in the text": {map[string]string{"text": `</textarea><script>alert(1)</script>`, "email": "x"}, "email address", "&lt;script&gt;alert(1)"},
	} {
		// Far more tries than the limit: a refusal does not use it up.
		res := send(t, w, "198.51.100.77", tc.form)
		if res.code != 400 || !strings.Contains(res.body, tc.says) || !strings.Contains(res.body, tc.kept) || !strings.Contains(res.body, `role="alert"`) {
			t.Errorf("%s: %d, or it does not say %q and keep %q", why, res.code, tc.says, tc.kept)
		}

		if strings.Contains(res.body, "<script>alert") || strings.Contains(res.body, "abc123abc123") || strings.Contains(res.body, "4242") {
			t.Errorf("%s: the page repeats what it must not", why)
		}

		if res.ex.ResponseHeader("Cache-Control") != "no-store" || res.ex.ResponseHeader("Referrer-Policy") != "strict-origin" {
			t.Errorf("%s: the page can be stored, or its address is sent on", why)
		}
	}

	if len(b.rows) != 0 {
		t.Errorf("%d refused reports were stored", len(b.rows))
	}

	if res := do(t, w.issueSend, in{method: "POST", form: map[string]string{"about": "other", "text": "x"}, header: map[string]string{"Origin": "https://evil.example"}}); res.code != 403 {
		t.Errorf("from another site: %d, want 403", res.code)
	}

	// What the form took out is not a secret the next time.
	for n, text := range []string{"see https://opensi.health/auth/magic?token=0123456789abcdef", "https://acme.example/v1?api_key=abcdefgh1234 fails", "code https://acme.example/cb?code=abcdefgh"} {
		clean, took := withoutSecrets(issueForm{Text: text})
		if !took || !strings.Contains(clean.Text, "=[removed]") {
			t.Errorf("%q was taken as it is: %q", text, clean.Text)
		}

		if res := send(t, w, fmt.Sprintf("198.51.101.%d", n), map[string]string{"text": clean.Text}); !thanked(res) {
			t.Errorf("%q is refused again", clean.Text)
		}
	}

	// What only looks like a secret passes.
	for n, text := range []string{
		"https://github.com/o/r/commits?author=octocat-bot", "https://acme.example/?keyword=anthropic&error_code=rate_limit_exceeded&tokens=100000000",
		"image sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"incident /incidents/176641200004242 and https://opensi.health/incidents/4242424242424242", "call 2026-12-22 14:05 to 15:10",
		"phc-is-not-a-key-in-this-long-sentence", "order 4242424242424241",
	} {
		if res := send(t, w, fmt.Sprintf("198.51.100.%d", 100+n), map[string]string{"about": "other", "text": text}); !thanked(res) {
			t.Errorf("%q was refused", text)
		}
	}
}

func TestN2AReportIsKeptOnceAndWithinLimits(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)
	b.slow = 20 * time.Millisecond

	// A double press: both requests are on their way at once.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if res := send(t, w, "203.0.113.5", map[string]string{"about": "other", "text": "hello"}); !thanked(res) {
				t.Errorf("a second press: %d", res.code)
			}
		})
	}

	wg.Wait()

	b.slow = 0

	if len(b.rows) != 1 {
		t.Fatalf("a double press stored %d reports", len(b.rows))
	}

	for i := range 5 {
		res := send(t, w, "203.0.113.5", map[string]string{"about": "other", "text": fmt.Sprint("another ", i)})
		if want := i < 4; thanked(res) != want {
			t.Errorf("report %d in an hour: %d", i+2, res.code)
		}

		if i == 4 && (res.code != 429 || !strings.Contains(res.body, "another 4</textarea>") || !strings.Contains(res.body, "This was not sent")) {
			t.Errorf("over the limit: %d, or the text is lost", res.code)
		}
	}

	// Everybody together: 300 an hour, five of which are used.
	for i := range 296 {
		res := send(t, w, fmt.Sprintf("198.51.%d.%d", i/200, i%200), map[string]string{"about": "other", "text": "x"})
		if thanked(res) != (i < 295) {
			t.Fatalf("report %d of all visitors: %d", i+6, res.code)
		}
	}

	// That does not shut out who writes about a payment or security.
	if res := send(t, w, "192.0.2.1", map[string]string{"about": "billing", "text": "x"}); !thanked(res) {
		t.Errorf("billing, with the site's limit used up: %d", res.code)
	}

	// One IPv6 connection is one visitor, whatever address it picks.
	for i := range 6 {
		res := send(t, w, fmt.Sprintf("2001:db8:1:2::%d", i), map[string]string{"about": "security", "text": fmt.Sprint(i)})
		if thanked(res) != (i < 5) {
			t.Errorf("report %d from one IPv6 network: %d", i+1, res.code)
		}
	}
}

// The browser drops the first request when the button is pressed again. What
// was being stored is stored, and the second press adds nothing.
func TestAReportIsKeptWhenThePressIsDropped(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)
	w.Issues = dropped{b}

	for range 2 {
		ctx, drop := context.WithCancel(context.Background())
		drop()

		err := w.saveIssue(&gofr.Context{Context: httpx.With(ctx, &httpx.Exchange{IP: "203.0.113.5"})}, store.Issue{About: "other", Text: "x"}, "issue_reported")
		if err != nil {
			t.Fatal(err)
		}
	}

	if len(b.rows) != 1 {
		t.Errorf("%d stored, want 1", len(b.rows))
	}
}

// dropped fails as a database does when the request behind a query is gone.
type dropped struct{ *issueBook }

func (d dropped) SaveIssue(ctx context.Context, i store.Issue) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	return d.issueBook.SaveIssue(ctx, i)
}

// A press that waits for one that fails tries itself, and a third finds what
// the second stored.
func TestOnlyOnceAfterAFailure(t *testing.T) {
	t.Parallel()

	var (
		o     onlyOnce
		n     int
		wg    sync.WaitGroup
		begun = make(chan struct{})
		fail  = make(chan struct{})
	)

	wg.Go(func() {
		if o.once("k", func() error { close(begun); <-fail; return errors.New("away") }) == nil {
			t.Error("the first said it worked")
		}
	})

	<-begun

	for range 3 {
		wg.Go(func() { _ = o.once("k", func() error { n++; return nil }) })
	}

	time.Sleep(20 * time.Millisecond)
	close(fail)
	wg.Wait()

	if _ = o.once("k", func() error { n++; return nil }); n != 1 {
		t.Errorf("stored %d times", n)
	}

	_ = o.once("other", func() error { return errors.New("away") })

	if len(o.m) != 1 {
		t.Errorf("%d keys are held, want the one that worked", len(o.m))
	}
}

func TestWhatLooksLikeASecret(t *testing.T) {
	t.Parallel()

	hex := strings.Repeat("0123456789abcdef", 4)
	spaced := strings.TrimSpace(strings.Repeat("4242 ", 4)) // a test card, as printed on one

	for _, tc := range []struct{ text, want string }{
		{spaced + " 12/28 123", "[removed] 12/28 123"},
		{spaced + " 123", "[removed] 123"},
		{"4242.4242.4242.4242", "[removed]"},
		{"visa/" + strings.ReplaceAll(spaced, " ", ""), "visa/[removed]"},
		{"4242  4242\u00a04242 4242", "[removed]"},
		{"amex 3782 " + "822463 10005", "amex [removed]"},
		{"https://opensi.health/auth/magic?token=" + hex + "&next=/app", "https://opensi.health/auth/magic?token=[removed]&next=/app"},
		{"https://api.acme.example/v1?api_key=abcdefgh1", "https://api.acme.example/v1?api_key=[removed]"},
		{"hook https://hooks.slack.com/services/T000/B000/abc", "hook [removed]"},
		{"whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", "[removed]"},
		{"id AKIAIOSFODNN7EXAMPLE", "id [removed]"},
		{"glpat-abcdefgh12345678abcd", "[removed]"},
		{"token " + hex, "token [removed]"},
	} {
		if got, took := withoutSecrets(issueForm{Text: tc.text}); !took || got.Text != tc.want {
			t.Errorf("%q\n got %q (%v)\nwant %q", tc.text, got.Text, took, tc.want)
		}
	}

	for _, text := range []string{
		"from 2026-12-01 2026-12-03", "at 20261222000600", "commit 43d4d9f1aa6cb1a940cbe7c907b905ff4a5ec2e4 broke it",
		"traceparent 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", "meta-llama-Llama-4-Maverick-17B-128E-Instruct-FP8",
		"hf-inference-endpoints-v2", "https://status.example/sk-telecom-outage-2026-12-22", "+91 98765 43210", "₹4,242 on 4242",
		"https://docs.example/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit", "/incidents/176641200004242", "/status/openai?window=7d",
	} {
		if got, took := withoutSecrets(issueForm{Text: text}); took {
			t.Errorf("%q was taken for a secret: %q", text, got.Text)
		}
	}

	// The most a request can hold is refused at once, not searched.
	w, _ := issueSite(t)

	var long strings.Builder
	for i := range 24000 {
		fmt.Fprintf(&long, "%040d ", i)
	}

	begun := time.Now()
	if res := send(t, w, "", map[string]string{"about": "other", "text": long.String()}); res.code != 400 || time.Since(begun) > 2*time.Second {
		t.Errorf("a megabyte of text: %d after %v", res.code, time.Since(begun))
	}
}

// The pages that hold what people wrote load no visit statistics.
func TestReportsAreNotSentToStatistics(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)
	fill(b, 3, w.Now().UTC())

	w.PostHogKey, w.PostHogHost, w.PostHogAssets = "phc_x", "https://ph.example", "https://ph.example"
	w.AhrefsKey, w.GoogleTagID = "abcdefghijklmnopqrstuv", "G-ABCDEF1234"
	w.Viewer = as(Viewer{SignedIn: true, Admin: true})

	pages := map[string]string{
		"form": do(t, w.issue, in{url: issuePath, query: map[string]string{"about": "other"}}).body, "refused": send(t, w, "", map[string]string{"about": "other"}).body,
		"list": do(t, w.adminIssues, in{url: issuesPath}).body,
		"waitlist": do(t, func(ctx *gofr.Context) (any, error) {
			return w.Page(ctx, "app_waitlist_admin", map[string]any{"Title": "Waitlist"})
		}, in{url: "/admin/waitlist"}).body,
	}

	if !strings.Contains(do(t, w.static_("about"), in{}).body, "phc_x") {
		t.Fatal("no page loads the statistics: the test shows nothing")
	}

	for name, body := range pages {
		if strings.Contains(body, "phc_x") || strings.Contains(body, "ahrefs") || strings.Contains(body, "googletagmanager") {
			t.Errorf("the %s page loads visit statistics", name)
		}
	}
}

func TestAReportThatCannotBeKeptIsNotSaidToBe(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)
	b.err = errors.New("Error 1146 (42S02): Table 'opensi.issue_reports' doesn't exist")
	form := map[string]string{"about": "other", "text": "hello"}

	res := send(t, w, "", form)
	if res.code != 500 || !strings.Contains(res.body, "it was not sent") || !strings.Contains(res.body, ">hello</textarea>") || leaks(res.body) != "" || strings.Contains(res.body, "issue_reports") {
		t.Errorf("%d: %s", res.code, leaks(res.body))
	}

	// The same report sent again, once the database is back, is stored.
	b.err = nil

	for range 9 {
		b.err = errors.New("away")
		_ = send(t, w, "", form)
	}

	b.err = nil

	if res := send(t, w, "", form); !thanked(res) || len(b.rows) != 1 {
		t.Errorf("sent again: %d, %d stored", res.code, len(b.rows))
	}
}

func TestASignedInVisitorIsAnsweredAtTheirAddress(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)
	w.Viewer = as(Viewer{SignedIn: true, Email: "ann@example.com"})

	if page := do(t, w.issue, in{url: issuePath}); !strings.Contains(page.body, `value="ann@example.com"`) {
		t.Error("the form does not hold the account's address")
	}

	if page := send(t, w, "", map[string]string{"text": ""}); !strings.Contains(page.body, `value="ann@example.com"> <span>Answer me at`) {
		t.Error("a refused form ticks what was unticked")
	}

	send(t, w, "", map[string]string{"about": "billing", "text": "a", "email": "Ann@example.com"})
	send(t, w, "", map[string]string{"about": "billing", "text": "b", "email": "bob@example.com"})
	send(t, w, "", map[string]string{"about": "other", "text": "c"})

	if len(b.rows) != 3 || !b.rows[0].Known || b.rows[1].Known || b.rows[2].Known {
		t.Errorf("stored %+v", b.rows)
	}
}

func TestOnlyAPageOfOursIsFilledIn(t *testing.T) {
	t.Parallel()

	w, _ := issueSite(t)

	for _, tc := range []struct{ query, referer, want string }{
		{"", "https://opensi.health/status/openai?token=secret#x", "/status/openai"},
		// A page that hides its name sends the bare origin: not "Home page".
		{"", "https://opensi.health/", ""},
		{"", "https://evil.example/status/openai", ""},
		{"", "https://opensi.health/report-an-issue", ""},
		{"", "", ""},
		{"", "https://opensi.health/a%3Cscript%3E", ""},
		{"", "https://opensi.health/" + strings.Repeat("a", 300), ""},
		// An address cannot say what the report is about.
		{"/incidents/12", "", ""},
	} {
		r := in{url: issuePath, query: map[string]string{}, header: map[string]string{"Referer": tc.referer}}
		if tc.query != "" {
			r.query["page"] = tc.query
		}

		body := do(t, w.issue, r).body
		if strings.Contains(body, `name="page"`) != (tc.want != "") || !strings.Contains(body, `name="page" value="`+tc.want) && tc.want != "" || strings.Contains(body, "secret") || strings.Contains(body, "evil.example") {
			t.Errorf("%q from %q: want %q filled in", tc.query, tc.referer, tc.want)
		}
	}
}

func fill(b *issueBook, n int, at time.Time) {
	kinds := []string{"status", "website", "other", "billing", "other", "security"}

	for i := range n {
		r := store.Issue{ID: uint64(i + 1), At: at.Add(time.Duration(i) * time.Minute), About: kinds[i%len(kinds)], Text: fmt.Sprint("report number ", i+1)}
		if r.About == "website" {
			r.Text, r.Name, r.Link = "", fmt.Sprint("Acme ", i+1), "javascript:alert(1)"
		}

		b.rows = append(b.rows, r)
	}
}

func TestTheOperatorsList(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)
	admin := as(Viewer{SignedIn: true, Admin: true, CSRF: "tok", Email: "op@example.com"})
	list := func(q map[string]string) out { return do(t, w.adminIssues, in{url: issuesPath, query: q}) }

	// Who may see it.
	w.Viewer = as(Viewer{})
	if res := list(nil); res.location != "/signin?next=%2Fadmin%2Fissues" {
		t.Errorf("signed out: %d %q", res.code, res.location)
	}

	w.Viewer = as(Viewer{SignedIn: true, Email: "ann@example.com"})
	if res := list(nil); res.code != 404 {
		t.Errorf("a customer: %d, want 404", res.code)
	}

	w.Viewer = admin

	// None.
	if res := list(nil); res.code != 200 || !strings.Contains(res.body, "Nothing open") || strings.Contains(res.body, "bulk-form") {
		t.Errorf("no reports: %d", res.code)
	}

	if body := do(t, w.admin, in{url: "/admin"}).body; strings.Contains(body, "from visitors") || !strings.Contains(body, `href="/admin/issues"`) {
		t.Error("the overview speaks of open reports where there are none, or has no link to the list")
	}

	// One, with everything in it that must not run or break the page.
	b.rows = []store.Issue{{
		ID: 1, At: w.Now().UTC(), About: "billing", Page: "/status/openai", Email: "ann+x@example.com", Known: true,
		Text: "line one\n<img src=x onerror=alert(1)>\n" + strings.Repeat("long ", 100) + "the end",
	}}

	one := list(nil)
	for _, want := range []string{"Billing or account", ", private<", "who was signed in", "ann&#43;x@example.com", `href="/admin/write?issue=1">Answer</a>`, `href="/status/openai"`, "&lt;img src=x", "<details>", "the end", "1 to 1 of 1"} {
		if !strings.Contains(one.body, want) {
			t.Errorf("one report: no %q", want)
		}
	}

	if strings.Contains(one.body, "<img src=x") || strings.Contains(one.body, "Older") || strings.Contains(one.body, "Newer") {
		t.Error("one report: its text is markup, or there is a second page")
	}

	if body := do(t, w.admin, in{url: "/admin"}).body; !strings.Contains(body, "1 open message from visitors") || !strings.Contains(body, "1 of them left an address for an answer.") || strings.Contains(body, "Nobody waits for an answer") || strings.Contains(body, "All clear") {
		t.Error("the overview does not count the open report")
	}

	// 500: a page at a time, in the address, with the filters kept.
	b.rows = nil
	fill(b, 500, w.Now().UTC())

	first := list(nil)
	if n := strings.Count(first.body, `name="id"`); n != 25 || !strings.Contains(first.body, "1 to 25 of 500") || !strings.Contains(first.body, `data-total="500"`) || !strings.Contains(first.body, "#500<") {
		t.Errorf("the first page of 500 has %d rows", n)
	}

	if strings.Contains(first.body, `href="javascript:`) || strings.Contains(first.body, `href="#ZgotmplZ"`) {
		t.Error("an address a visitor gave is a link")
	}

	last := list(map[string]string{"p": "999"})
	if !strings.Contains(last.body, "476 to 500 of 500") || strings.Contains(last.body, ">Older<") || !strings.Contains(last.body, `href="/admin/issues?p=19"`) {
		t.Error("a page past the end is not the last one")
	}

	some := list(map[string]string{"about": "billing", "q": "number 1"})
	if !strings.Contains(some.body, `value="number 1"`) || !strings.Contains(some.body, `<option value="billing" selected>`) || !strings.Contains(some.body, "about=billing&amp;q=number&#43;1") {
		t.Error("the filter is not kept")
	}

	if res := list(map[string]string{"q": "no such words"}); !strings.Contains(res.body, "No message matches") {
		t.Error("a search with no match says nothing")
	}

	b.err = errors.New("Error 1146 (42S02): Table 'opensi.issue_reports' doesn't exist")

	if res := list(nil); res.code != 200 || !strings.Contains(res.body, "could not be read") || strings.Contains(res.body, "Nothing open") || leaks(res.body) != "" {
		t.Error("a list that cannot be read is not said to be")
	}

	if body := do(t, w.admin, in{url: "/admin"}).body; !strings.Contains(body, "could not be counted") || strings.Contains(body, "All clear") {
		t.Error("the overview says all is clear when it cannot know")
	}
}

func TestN3ClosingIsASwitchForOperators(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)
	fill(b, 60, w.Now().UTC())

	type change struct {
		n    int
		what string
	}

	var logged []change

	w.IssuesChanged = func(_ *gofr.Context, n int, what string) { logged = append(logged, change{n, what}) }

	press := func(query, form string) out {
		t.Helper()

		f, err := url.ParseQuery(form)
		if err != nil {
			t.Fatal(err)
		}

		q, _ := url.ParseQuery(query)

		return do(t, func(ctx *gofr.Context) (any, error) {
			ex := httpx.From(ctx)
			ex.Form, ex.Query = f, q

			return w.adminIssuesSwitch(ctx)
		}, in{method: "POST", url: issuesPath})
	}

	closed := func() (n int) {
		for _, r := range b.rows {
			if !r.Closed.IsZero() {
				n++
			}
		}

		return n
	}

	w.Viewer = as(Viewer{SignedIn: true, CSRF: "tok"})
	if res := press("", "csrf=tok&action=close&id=1"); res.code != 404 || closed() != 0 {
		t.Errorf("a customer: %d, %d closed", res.code, closed())
	}

	w.Viewer = as(Viewer{SignedIn: true, Admin: true, CSRF: "tok"})
	if res := press("", "csrf=no&action=close&id=1"); res.code != 403 || closed() != 0 {
		t.Errorf("without the token: %d, %d closed", res.code, closed())
	}

	for _, tc := range []struct {
		query, form, to string
		closed          int
	}{
		{"p=2", "csrf=tok&action=close&id=1&id=2&id=x&id=999", "/admin/issues?done=2-closed&p=2", 2},
		{"", "csrf=tok&action=close&id=1", "/admin/issues?done=0-closed", 2}, // closed already
		{"", "csrf=tok&action=keep&id=5", "/admin/issues", 2},                // Enter on a tick
		{"", "csrf=tok&action=close", "/admin/issues?done=0-none", 2},        // nothing picked
		{"state=closed", "csrf=tok&action=open&id=2", "/admin/issues?done=1-opened&state=closed", 1},
		{"about=billing", "csrf=tok&action=close&scope=all&upto=60", "/admin/issues?about=billing&done=10-closed", 11},
		// What came in after the page was drawn stays open.
		{"", "csrf=tok&action=close&scope=all&upto=58&id=3", "/admin/issues?done=47-closed", 58},
		{"state=all", "csrf=tok&action=open&scope=all&upto=60", "/admin/issues?done=58-opened&state=all", 0},
	} {
		if res := press(tc.query, tc.form); res.location != tc.to || closed() != tc.closed {
			t.Errorf("%s: to %q with %d closed, want %q and %d", tc.form, res.location, closed(), tc.to, tc.closed)
		}
	}

	if res := press("", "csrf=tok&action=close&scope=all"); res.code != 400 || closed() != 0 {
		t.Errorf("all, with no end: %d, %d closed", res.code, closed())
	}

	if len(b.rows) != 60 {
		t.Errorf("%d reports are left of 60: closing deletes", len(b.rows))
	}

	if want := []change{{2, "closed"}, {1, "opened"}, {10, "closed"}, {47, "closed"}, {58, "opened"}}; !slices.Equal(logged, want) {
		t.Errorf("the audit log got %v, want %v", logged, want)
	}

	if body := do(t, w.adminIssues, in{url: issuesPath, query: map[string]string{"done": "1-closed"}}).body; !strings.Contains(body, "1 message closed.") {
		t.Error("the page does not say what changed")
	}

	if body := do(t, w.adminIssues, in{url: issuesPath, query: map[string]string{"done": "<b>-closed"}}).body; strings.Contains(body, `class="toast"`) {
		t.Error("the address can put words on the page")
	}
}

// Removing deletes, so it is asked about first, and "all" ends at the newest
// report that was on screen.
func TestN3RemovingIsAskedAboutFirst(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)
	fill(b, 60, w.Now().UTC())

	var logged []string

	w.IssuesChanged = func(_ *gofr.Context, n int, what string) { logged = append(logged, fmt.Sprint(n, " ", what)) }
	w.Viewer = as(Viewer{SignedIn: true, Admin: true, CSRF: "tok"})

	press := func(query, form string) out {
		t.Helper()

		f, _ := url.ParseQuery(form)
		q, _ := url.ParseQuery(query)

		return do(t, func(ctx *gofr.Context) (any, error) {
			ex := httpx.From(ctx)
			ex.Form, ex.Query = f, q

			return w.adminIssuesSwitch(ctx)
		}, in{method: "POST", url: issuesPath})
	}

	ask := press("p=2", "csrf=tok&action=remove&id=1&id=2")
	if ask.code != 200 || len(b.rows) != 60 || !strings.Contains(ask.body, "Delete 2 messages for good?") || !strings.Contains(ask.body, `name="action" value="remove-now"`) ||
		!strings.Contains(ask.body, `name="id" value="2"`) || !strings.Contains(ask.body, "#1 report number 1") || !strings.Contains(ask.body, `href="/admin/issues?p=2"`) || !strings.Contains(ask.body, `action="/admin/issues?p=2"`) {
		t.Errorf("asking first: %d, %d left", ask.code, len(b.rows))
	}

	if res := press("p=2", "csrf=no&action=remove-now&id=1&id=2"); res.code != 403 || len(b.rows) != 60 {
		t.Errorf("without the token: %d, %d left", res.code, len(b.rows))
	}

	if res := press("p=2", "csrf=tok&action=remove-now&id=1&id=2"); res.location != "/admin/issues?done=2-removed&p=2" || len(b.rows) != 58 {
		t.Errorf("removed: %q, %d left", res.location, len(b.rows))
	}

	// "All" is worked out once, when it is asked about.
	all := press("about=billing", "csrf=tok&action=remove&scope=all&upto=58")
	if !strings.Contains(all.body, "Delete 10 messages for good?") || strings.Count(all.body, `name="id"`) != 10 || strings.Contains(all.body, `name="scope"`) || len(b.rows) != 58 {
		t.Errorf("asking about all: %d", all.code)
	}

	if res := press("about=billing", "csrf=tok&action=remove-now&scope=all&upto=58&id=4&id=10"); res.location != "/admin/issues?about=billing&done=2-removed" || len(b.rows) != 56 {
		t.Errorf("only the named ones go: %q, %d left", res.location, len(b.rows))
	}

	if res := press("", "csrf=tok&action=remove&scope=all"); res.code != 400 || len(b.rows) != 56 {
		t.Errorf("all, with no end: %d, %d left", res.code, len(b.rows))
	}

	if res := press("", "csrf=tok&action=remove"); res.location != "/admin/issues?done=0-removed" {
		t.Errorf("nothing picked: %q", res.location)
	}

	if want := []string{"2 removed", "2 removed"}; !slices.Equal(logged, want) {
		t.Errorf("the audit log got %q, want %q", logged, want)
	}

	w.Viewer = as(Viewer{SignedIn: true, CSRF: "tok"})
	if res := press("", "csrf=tok&action=remove-now&id=3"); res.code != 404 || len(b.rows) != 56 {
		t.Errorf("a customer: %d, %d left", res.code, len(b.rows))
	}
}

// A report is read by operators only: no public page, feed or status takes
// anything from it.
func TestN4AReportIsOnNoPublicPageAndChangesNoStatus(t *testing.T) {
	t.Parallel()

	w, _ := issueSite(t)
	w.Viewer = nil

	before := w.Engine.Snapshot().Public().Service("openai").Status
	hour := w.Engine.Crowd().View(w.Engine.Snapshot().Public().Service("openai").Def.ID, w.Now()).LastHour

	if res := send(t, w, "", map[string]string{"page": "/status/openai", "text": "zebra crossing", "email": "ann@example.com"}); !thanked(res) {
		t.Fatalf("not sent: %d", res.code)
	}

	w.Engine.Build(w.Now())

	for name, page := range map[string]out{
		"home": do(t, w.home, in{}), "status": do(t, w.status, in{path: map[string]string{"slug": "openai"}}), "tools": do(t, w.tools, in{}),
		"incidents": do(t, w.incidents, in{}), "rss": do(t, w.rss, in{}), "llms": do(t, w.llms, in{}), "sitemap": do(t, w.sitemap, in{}),
		"the form": do(t, w.issue, in{url: issuePath}),
	} {
		if strings.Contains(page.body, "zebra") || strings.Contains(page.body, "ann@example.com") {
			t.Errorf("%s shows a report", name)
		}
	}

	if s := w.Engine.Snapshot().Public().Service("openai"); s.Status != before || w.Engine.Crowd().View(s.Def.ID, w.Now()).LastHour != hour {
		t.Error("a report moved a status or a count")
	}
}

func TestThePrivacyPageSaysWhatAReportHolds(t *testing.T) {
	t.Parallel()

	w, _ := issueSite(t)

	if body := do(t, w.static_("privacy"), in{}).body; !strings.Contains(body, `id="issues"`) || !strings.Contains(body, "suggestions, written reports, the public API") {
		t.Error("/privacy does not describe the reports")
	}

	w.Issues = nil
	w.cache = map[string]cached{}

	if body := do(t, w.static_("privacy"), in{}).body; strings.Contains(body, "report-an-issue") || strings.Contains(body, "written reports") {
		t.Error("/privacy describes a form that is not there")
	}
}

func TestTheFormsWords(t *testing.T) {
	t.Parallel()

	w, b := issueSite(t)
	fill(b, 6, w.Now().UTC())
	w.Viewer = as(Viewer{SignedIn: true, Admin: true})

	pages := []out{do(t, w.issue, in{url: issuePath}), send(t, w, "", map[string]string{"text": "hello", "email": "ann@example.com"}), do(t, w.adminIssues, in{url: issuesPath})}
	for _, k := range issueKinds {
		pages = append(pages, do(t, w.issue, in{url: issuePath, query: map[string]string{"about": k.Key}}))
	}

	for i, p := range pages {
		if p.code != 200 {
			t.Errorf("page %d: %d", i, p.code)
		}

		main := p.body[strings.Index(p.body, "<main"):strings.Index(p.body, "</main>")]
		if slips := wording.Slips(main); len(slips) > 0 {
			t.Errorf("page %d: %q", i, slips)
		}
	}
}

func TestNothingChangedSaysWhy(t *testing.T) {
	t.Parallel()

	for done, want := range map[string]string{
		"0-none":   "Nothing changed. Pick a message first.",
		"0-closed": "Nothing changed. It was closed already.",
		"0-opened": "Nothing changed. It was open already.",
	} {
		n, verb, _ := strings.Cut(done, "-")
		if got := issuesDone(n, verb); got != want {
			t.Errorf("%s: %q, want %q", done, got, want)
		}
	}
}
