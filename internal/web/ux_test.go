package web

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

func gofrContext(ctx context.Context) *gofr.Context {
	return &gofr.Context{Context: ctx, Request: request{}}
}

// The usability review of the site: one rendering test per
// change. The browser half of each is in smoke/ux_test.go.

// builtCSS is the stylesheet the pages are served with.
func builtCSS(t *testing.T) string {
	t.Helper()

	b, err := os.ReadFile("../../web/static/app.css")
	if err != nil {
		t.Fatalf("read the built stylesheet: %v", err)
	}

	return string(b)
}

// lookCSS is the stylesheet of the new look, which is served as it is written.
func lookCSS(t *testing.T) string {
	t.Helper()

	b, err := os.ReadFile("../../web/static/look.css")
	if err != nil {
		t.Fatalf("read the stylesheet: %v", err)
	}

	return string(b)
}

func siteJS(t *testing.T) string {
	t.Helper()

	b, err := os.ReadFile("../../web/static/site.js")
	if err != nil {
		t.Fatalf("read site.js: %v", err)
	}

	return string(b)
}

// U2. On a phone the first screen holds the answer and the two actions: the
// header and the hero are tightened below 760px.
func TestPhoneHeaderAndHeroAreTightened(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	home, _, _ := call(t, w.home, nil, "")

	for _, want := range []string{`<header class="top"`, `<section class="first night"`, `class="hero-title"`, `id="now"`} {
		if !strings.Contains(home, want) {
			t.Errorf("the home page has no %s", want)
		}
	}

	// What the stylesheet has for a phone, from each of its phone blocks.
	phone := ""

	for _, b := range strings.Split(lookCSS(t), "@media (max-width: 759px) {")[1:] {
		end, depth := len(b), 1

		for i, c := range b {
			if c == '{' {
				depth++
			} else if c == '}' {
				if depth--; depth == 0 {
					end = i

					break
				}
			}
		}

		phone += b[:end]
	}

	for _, rule := range []string{".top > div { height: 56px;", ".top .nav, .top .signin { display: none; }", ".first {"} {
		if !strings.Contains(phone, rule) {
			t.Errorf("the phone blocks of the stylesheet have no %q", rule)
		}
	}
}

// U3. The 30-second refresh replaces the block the search box and the box for
// the visitor's own address sit in. What the visitor typed and opened is put
// back or stays.
func TestLiveRefreshKeepsWhatTheVisitorTypedAndOpened(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.PrivateChecks = func() float64 { return 0 }

	home, _, _ := call(t, w.home, nil, "")

	for _, kept := range []string{`<section id="watch" hx-preserve="true"`, `<div id="city" hx-preserve="true"`} {
		if !strings.Contains(section(home, `id="live"`), kept) {
			t.Errorf("the block that is refreshed does not keep %s", kept)
		}
	}

	if !strings.Contains(home, `<input id="provider-search"`) {
		t.Error("the search box has no id")
	}

	js := siteJS(t)
	for _, want := range []string{"htmx:beforeSwap", "htmx:afterSwap", "details[id]", "input[id]"} {
		if !strings.Contains(js, want) {
			t.Errorf("site.js does not handle %q", want)
		}
	}
}

// U4. The search box forgives a space, a hyphen and a typing slip, and a
// search that finds nothing says so instead of showing the directory as if
// nothing had been asked.
func TestSearchForgivesSlipsAndSaysWhenNothingMatches(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	for q, want := range map[string]string{
		"opnai": "openai", "open ai": "openai", "Open-AI": "openai", "antropic": "anthropic", "anthropc": "anthropic",
		"openai": "openai", "OPENAI": "openai",
	} {
		v := find(s, q)
		if v == nil || v.Def.Slug != want {
			got := "nothing"
			if v != nil {
				got = v.Def.Slug
			}

			t.Errorf("searching %q finds %s, want %s", q, got, want)
		}
	}

	// A slip is forgiven only when it is small: a word that is not a
	// service finds nothing.
	for _, q := range []string{"notathing", "zzzz", "qq", "weather"} {
		if v := find(s, q); v != nil {
			t.Errorf("searching %q finds %s, want nothing", q, v.Def.Slug)
		}
	}

	page, code, ex := call(t, w.tools, nil, "q=notathing <b>")
	if code != 200 {
		t.Fatalf("/tools?q=notathing: HTTP %d", code)
	}

	for _, want := range []string{`role="status"`, "We don’t track “notathing &lt;b&gt;”", `href="#suggest"`, `name="robots" content="noindex"`, `value="notathing &lt;b&gt;"`} {
		if !strings.Contains(page, want) {
			t.Errorf("/tools?q=notathing does not carry %s", want)
		}
	}

	if got := ex.ResponseHeader("Cache-Control"); got != "no-store" {
		t.Errorf("a search that found nothing is cached: Cache-Control %q", got)
	}

	// The directory without a search says nothing of the kind.
	plain, _, _ := call(t, w.tools, nil, "")
	if strings.Contains(plain, "We don’t track") {
		t.Error("/tools without a search says that nothing matches")
	}
}

// U5. A tab names its page: the sign-in page, the "check your inbox" page and
// the dashboard no longer share the bare product name.
func TestAccountPagesNameThemselvesInTheTitle(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	title := func(name string, data map[string]any) string {
		t.Helper()

		ctx := httpx.With(t.Context(), &httpx.Exchange{Method: "GET", Path: "/app"})

		out, err := w.Page(gofrContext(ctx), name, data)
		if err != nil {
			t.Fatalf("render %s: %v", name, err)
		}

		body := string(out.(response.File).Content)

		return regexp.MustCompile(`<title>([^<]*)</title>`).FindStringSubmatch(body)[1]
	}

	for name, want := range map[string]string{
		"app_signin":      "Sign in · OpenSI Super Intelligence health check",
		"app_signin_sent": "Check your inbox · OpenSI Super Intelligence health check",
	} {
		if got := title(name, map[string]any{}); got != want {
			t.Errorf("%s: title %q, want %q", name, got, want)
		}
	}

	if got := PageName("app_dashboard"); got != "Dashboard" {
		t.Errorf("the dashboard is named %q in its title, want Dashboard", got)
	}

	// A page that names itself keeps its own name; one nobody named keeps
	// the product's.
	if got := title("app_message", map[string]any{"Title": "That form has expired", "Body": "x"}); got != "That form has expired · OpenSI Super Intelligence health" && got != "That form has expired · OpenSI Super Intelligence health check" {
		t.Errorf("app_message: title %q", got)
	}

	if got := PageName("app_audit"); got != "" {
		t.Errorf("a page with no name of its own got %q", got)
	}
}

// U6. From a status the meaning of the word is one click away: the status
// page links to "What the statuses mean", and the home page to the method.
func TestStatusPagesLinkToWhatAStatusMeans(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	page, _, _ := call(t, w.status, map[string]string{"slug": "openai"}, "")

	live := page[strings.Index(page, `<div id="live"`):]
	live = live[:strings.Index(live, `<section id="uptime"`)]

	if !strings.Contains(live, `<a href="/methodology#statuses"`) || !strings.Contains(live, "What “") {
		t.Errorf("the status page does not link its status to /methodology#statuses beside it")
	}

	method, _, _ := call(t, w.static_("methodology"), nil, "")
	if !strings.Contains(method, `<h2 id="statuses"`) {
		t.Error("/methodology has no #statuses for the link to land on")
	}

	home, _, _ := call(t, w.home, nil, "")

	if !strings.Contains(section(home, `id="what"`), `<a href="/methodology">How we measure</a>`) {
		t.Error("the home page does not link to the methodology where it says what we do")
	}
}

// U7. No page sends a reader to an address that is not there.
func TestPrivacyDoesNotPointAtAnAddressThatIsNotThere(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	about, _, _ := call(t, w.static_("about"), nil, "")
	privacy, _, _ := call(t, w.static_("privacy"), nil, "")

	hasAddress := strings.Contains(about, "mailto:") || regexp.MustCompile(`[a-z0-9.]+@[a-z0-9-]+\.[a-z]{2,}`).MatchString(about)

	if !hasAddress && strings.Contains(privacy, "address on the") {
		t.Error("/privacy sends the reader to an address on the about page, and the about page has none")
	}

	for _, want := range []string{"Deleting your data", "Remove", "dashboard", "Delete account", "What stays"} {
		if !strings.Contains(privacy, want) {
			t.Errorf("/privacy does not say %q under Deleting your data", want)
		}
	}
}

// U8. A link in a table row is a full-size touch target without making the
// row taller.
func TestTableLinksAreFullSizeTouchTargets(t *testing.T) {
	t.Parallel()

	for name, css := range map[string]string{"app.css": builtCSS(t), "look.css": strings.ReplaceAll(strings.ReplaceAll(lookCSS(t), ": ", ":"), " > a", ">a")} {
		rule := regexp.MustCompile(`\.table td>a[^{},]*\{[^}]*\}`).FindString(css)
		if !strings.Contains(rule, "min-height:44px") || !(strings.Contains(rule, "margin-block:-12px") || strings.Contains(rule, "margin-top:-12px") && strings.Contains(rule, "margin-bottom:-12px")) {
			t.Errorf("%s: links in table cells are not 44px targets inside the row: %q", name, rule)
		}
	}

	w, _ := site(t)

	// /reports answers with a redirect to the latest month.
	month := regexp.MustCompile(`/reports/([0-9-]+)`).FindStringSubmatch(first(call(t, w.report, nil, "")))
	if month == nil {
		t.Fatal("/reports does not lead to a month")
	}

	for name, page := range map[string]string{
		"drift":  first(call(t, w.drift, nil, "")),
		"report": first(call(t, w.report, map[string]string{"month": month[1]}, "")),
		"status": first(call(t, w.status, map[string]string{"slug": "openai"}, "")),
	} {
		if !regexp.MustCompile(`<table class="table[ "]`).MatchString(page) {
			t.Errorf("/%s: its table is not a .table, so its links stay 20px tall", name)
		}
	}
}

// U9. The API page sends a reader to the API keys, not to the top of the
// dashboard.
func TestAPIDocsLinkStraightToTheKeys(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	docs, _, _ := call(t, w.static_("docs_api"), nil, "")
	if !strings.Contains(docs, `<a href="/app/keys">your account</a>`) {
		t.Error("/docs/api does not link to /app/keys")
	}
}

// U10. The note under a provider whose models we cannot call is in plain
// words: no "endpoint", no "probe".
func TestEndpointOnlyNoteIsInPlainWords(t *testing.T) {
	t.Parallel()

	for _, jargon := range []string{"ndpoint", "probe", "key"} {
		if strings.Contains(EndpointOnlyNote, jargon) {
			t.Errorf("the note says %q: %s", jargon, EndpointOnlyNote)
		}
	}

	for _, want := range []string{"reach", "not testing its models"} {
		if !strings.Contains(EndpointOnlyNote, want) {
			t.Errorf("the note does not say %q: %s", want, EndpointOnlyNote)
		}
	}
}

func first(s string, _ int, _ *httpx.Exchange) string { return s }
