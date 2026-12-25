package web

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"html"
	"os/exec"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/notify"
	"github.com/opensi-health/opensi-health/internal/wording"
)

var (
	useCaseSlugs = []string{"model-teams", "on-call", "support", "agents", "providers", "everyday"}
	guideSlugs   = []string{"first-alert", "channels", "mcp", "api-key", "badge-embed", "own-calls"}
)

func howtoPaths() []string {
	out := []string{"/use-cases", "/guides"}
	for _, s := range useCaseSlugs {
		out = append(out, "/use-cases/"+s)
	}

	for _, s := range guideSlugs {
		out = append(out, "/guides/"+s)
	}

	return out
}

// howtoPage renders one of the pages under a capability set.
func howtoPage(t *testing.T, w *Web, caps Capabilities, path string) string {
	t.Helper()

	h, params := route(w, path)
	if h == nil {
		t.Fatalf("%s: no route", path)
	}

	return with(t, w, caps, h, params)
}

// mainOf is the page's own content, without the site's header and footer.
func mainOf(t *testing.T, body string) string {
	t.Helper()

	m := regexp.MustCompile(`(?s)<main\b.*</main>`).FindString(body)
	if m == "" {
		t.Fatal("no main element")
	}

	return m
}

func steps(body string) int { return strings.Count(body, `data-step`) }

func TestI60EveryUseCaseAndGuideAnswersWithItsOwnTitle(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	titles, descs, h1s := map[string]string{}, map[string]string{}, map[string]string{}

	for _, path := range howtoPaths() {
		body := howtoPage(t, w, testCaps, path)

		title := meta(body, `<title>([^<]*)</title>`)
		desc := meta(body, `<meta name="description" content="([^"]*)">`)
		h1 := strings.TrimSpace(visible(meta(body, `(?s)<h1[^>]*>(.*?)</h1>`)))

		if title == "" || utf8.RuneCountInString(title) > 60 {
			t.Errorf("%s: title %q", path, title)
		}

		if n := utf8.RuneCountInString(desc); n < 70 || n > 160 {
			t.Errorf("%s: description of %d characters: %q", path, n, desc)
		}

		if strings.Count(body, "<h1") != 1 || h1 == "" {
			t.Errorf("%s: want one h1, got %q", path, h1)
		}

		for what, m := range map[string]map[string]string{"title": titles, "description": descs, "h1": h1s} {
			v := map[string]string{"title": title, "description": desc, "h1": h1}[what]
			if other, ok := m[v]; ok {
				t.Errorf("%s and %s share the %s %q", path, other, what, v)
			}

			m[v] = path
		}

		if c := meta(body, `<link rel="canonical" href="([^"]*)">`); c != w.BaseURL+path {
			t.Errorf("%s: canonical %q", path, c)
		}

		if _, ok := ld(t, path, body)["BreadcrumbList"]; !ok {
			t.Errorf("%s: no breadcrumbs", path)
		}

		if s := wording.Slips(visible(body), thirdParty(w)...); len(s) > 0 {
			t.Errorf("%s: %q", path, s)
		}
	}

	// A step is something to do: it names a page or gives a command.
	step := regexp.MustCompile(`(?s)<li data-step.*?</li>`)

	for _, path := range howtoPaths()[2:] {
		body := howtoPage(t, w, testCaps, path)
		list := step.FindAllString(body, -1)

		if len(list) < 2 {
			t.Errorf("%s: %d steps", path, len(list))
		}

		for _, s := range list {
			if !strings.Contains(s, "<a ") && !strings.Contains(s, "<pre") {
				t.Errorf("%s: a step with no page and no command: %s", path, visible(s))
			}
		}

		if n := strings.Count(body, `data-next`); n != 1 {
			t.Errorf("%s: %d next steps, want 1", path, n)
		}
	}
}

func TestI60AnUnknownGuideIsTheSites404(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, path := range []string{"/use-cases/nope", "/guides/nope"} {
		h, params := route(w, path)

		body, code, _ := call(t, h, params, "")
		if code != 404 || !strings.Contains(body, "</html>") || !strings.Contains(body, `href="/tools"`) {
			t.Errorf("%s: %d %.200s", path, code, body)
		}
	}
}

func TestI60GuidesAreInTheSitemapLLMsAndFooter(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	listed := map[string]bool{}
	for _, p := range w.SitemapPaths(w.Engine.Snapshot().Public()) {
		listed[p] = true
	}

	llms := do(t, w.llms, in{}).body
	if !strings.Contains(llms, "\n## Guides\n") {
		t.Error("llms.txt has no Guides section")
	}

	for _, p := range howtoPaths() {
		if !listed[p] {
			t.Errorf("the sitemap does not list %s", p)
		}

		if !strings.Contains(llms, "("+w.BaseURL+p+")") {
			t.Errorf("llms.txt does not list %s", p)
		}
	}

	for name, h := range map[string]struct {
		body string
		want []string
	}{
		"footer":    {footOf(t, do(t, w.home, in{}).body), []string{`href="/use-cases"`, `href="/guides"`}},
		"/docs/api": {do(t, w.static_("docs_api"), in{}).body, []string{`href="/guides/api-key"`, `href="/guides/mcp"`}},
	} {
		mustHave(t, name, h.body, h.want...)
	}
}

// Every internal link of every one of these pages leads somewhere, and so
// does the path of every command.
func TestI60EveryLinkAndCommandPathOfAGuideResolves(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	// Addresses that other packages serve. Their tests own them: the
	// account pages, the API, the MCP server and the waitlist.
	others := regexp.MustCompile(`^/(alerts|app(/(alerts|channels|history|keys|checks))?|signin|waitlist|mcp|api/v1/(status|services/openai|incidents|openapi\.json|checks/results))$`)

	link := regexp.MustCompile(`<a[^>]*\shref="([^"]*)"`)
	pre := regexp.MustCompile(`(?s)<pre[^>]*>(.*?)</pre>`)
	url := regexp.MustCompile(regexp.QuoteMeta(w.BaseURL) + `(/[A-Za-z0-9_./{}-]*)`)

	resolves := func(from, target string) {
		p, _, _ := strings.Cut(target, "#")
		p, _, _ = strings.Cut(p, "?")

		if p == "" || others.MatchString(p) {
			return
		}

		if slug, ok := strings.CutPrefix(p, "/badge/"); ok {
			body, code, _ := call(t, w.badge, map[string]string{"slug": strings.TrimSuffix(slug, ".svg")}, "")
			if code != 200 || !strings.Contains(body, "<svg") {
				t.Errorf("%s: %s answers %d", from, target, code)
			}

			return
		}

		var h, params = route(w, p)

		switch {
		case strings.HasPrefix(p, "/embed/"):
			h, params = w.embed, map[string]string{"slug": strings.TrimPrefix(p, "/embed/")}
		case p == "/rss/incidents.xml":
			h = w.rss
		case strings.HasPrefix(p, "/rss/"):
			h, params = w.rssService, map[string]string{"slug": strings.TrimSuffix(strings.TrimPrefix(p, "/rss/"), ".xml")}
		case p == "/alternatives":
			for _, hb := range hubs {
				if hb.Path == p {
					h, params = w.hubPage(hb), nil
				}
			}
		case p == "/llms.txt":
			h, params = w.llms, nil
		}

		if h == nil {
			t.Errorf("%s: nothing answers %s", from, target)

			return
		}

		if _, code, _ := call(t, h, params, ""); code != 200 {
			t.Errorf("%s: %s answers %d", from, target, code)
		}
	}

	for _, path := range howtoPaths() {
		body := howtoPage(t, w, testCaps, path)
		main := mainOf(t, body)

		for _, m := range link.FindAllStringSubmatch(main, -1) {
			href := html.UnescapeString(m[1])

			switch {
			case strings.HasPrefix(href, "/"):
				resolves(path, href)
			case strings.HasPrefix(href, RepoURL), strings.HasPrefix(href, w.BaseURL):
			// The apps' own install links: installs_test.go reads each back.
			case strings.Contains(m[0], "data-install="):
			default:
				t.Errorf("%s: an unexpected link %q", path, href)
			}
		}

		for _, m := range pre.FindAllStringSubmatch(main, -1) {
			// The addresses in the example body are made up.
			if strings.Contains(m[0], `data-block="payload"`) {
				continue
			}

			for _, u := range url.FindAllStringSubmatch(html.UnescapeString(m[1]), -1) {
				resolves(path, u[1])
			}
		}
	}
}

// What is not live is said to be coming soon, with its waitlist, and no step
// that needs it is left.
func TestI60AFeatureThatIsOffIsComingSoonAndHasNoSteps(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	const alerts, api, checks = `href="/waitlist?feature=alerts"`, `href="/waitlist?feature=api"`, `href="/waitlist?feature=private_probes"`

	for path, c := range map[string]struct {
		soon []string
		gone []string
	}{
		"/guides/first-alert":    {[]string{"Alerts are coming soon.", alerts}, []string{`href="/app/`, `href="/signin`}},
		"/guides/channels":       {[]string{"Alerts are coming soon.", alerts}, []string{`href="/app/`, "hooks.slack.com"}},
		"/guides/api-key":        {[]string{"API keys are coming soon.", api}, []string{`href="/app/`, "X-API-Key"}},
		"/guides/own-calls":      {[]string{"Paid plans are coming soon.", checks}, []string{`href="/app/`, "OPENSI_REPORT_TOKEN"}},
		"/use-cases/model-teams": {[]string{alerts, checks}, []string{`href="/app/`, `href="/guides/own-calls"`}},
		"/use-cases/on-call":     {[]string{alerts, api}, []string{`href="/app/`, "X-OpenSI-Signature"}},
		"/use-cases/everyday":    {[]string{alerts}, []string{`href="/app/`}},
	} {
		body := mainOf(t, howtoPage(t, w, capsNone, path))
		mustHave(t, path, body, c.soon...)
		mustLack(t, path, body, c.gone...)

		live := mainOf(t, howtoPage(t, w, testCaps, path))
		mustLack(t, path+" live", live, "/waitlist")

		if steps(live) <= steps(body) {
			t.Errorf("%s: %d steps live, %d with nothing connected", path, steps(live), steps(body))
		}
	}

	// What needs nothing stays, and the page is named after what is left.
	mustHave(t, "api-key", mainOf(t, howtoPage(t, w, capsNone, "/guides/api-key")), "/api/v1/status", "<h1>Use the API</h1>")
	mustHave(t, "model-teams", mainOf(t, howtoPage(t, w, capsNone, "/use-cases/model-teams")), "Is it you or the provider?", "Neither proves a cause.")

	// Sign-in and mail work, nothing is sold: the alert guide is live, and
	// holds no step that nobody can do yet.
	body := mainOf(t, howtoPage(t, w, capsMail, "/guides/first-alert"))
	mustHave(t, "mail only", body, `href="/app/alerts`, "The Free plan covers up to")
	mustLack(t, "mail only", body, "Pro ", "Paid plans", "/pricing", "/waitlist")
}

// A guide none of whose steps can be done yet is in no list, the sitemap or
// llms.txt. Its address answers, says what it will do and is not indexed.
func TestI60AGuideWithNoStepIsInNoList(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, tc := range []struct {
		name string
		caps Capabilities
		path string
		says string
		soon bool
	}{
		{"mail only", capsMail, "/guides/own-calls", "a script you run will report your own calls", true},
		{"mail only", capsMail, "/guides/first-alert", "", false},
		{"nothing", capsNone, "/guides/first-alert", "how to get an email when a service has trouble", true},
		{"nothing", capsNone, "/guides/channels", "how to send alerts to your team’s chat", true},
		{"everything", capsPaid, "/guides/own-calls", "", false},
	} {
		page := howtoPage(t, w, tc.caps, tc.path)

		if got := steps(page) == 0; got != tc.soon {
			t.Fatalf("%s, %s: no step = %v, want %v", tc.name, tc.path, got, tc.soon)
		}

		if tc.soon {
			mustHave(t, tc.path, page, tc.says, `name="robots" content="noindex`, "/waitlist?feature=")
			mustLack(t, tc.path, mainOf(t, page), "<ol", "team’s chat →")
		}

		listed := map[string]bool{}
		for _, p := range w.SitemapPaths(w.Engine.Snapshot().Public()) {
			listed[p] = true
		}

		for where, in := range map[string]bool{
			"the sitemap": listed[tc.path],
			"llms.txt":    strings.Contains(do(t, w.llms, in{}).body, "("+w.BaseURL+tc.path+")"),
			"/guides":     strings.Contains(howtoPage(t, w, tc.caps, "/guides"), `href="`+tc.path+`"`),
		} {
			if in == tc.soon {
				t.Errorf("%s, %s: in %s = %v, want %v", tc.name, tc.path, where, in, !tc.soon)
			}
		}
	}
}

// An event that only Pro sends is named only where Pro can be bought.
func TestTheWebhookGuideNamesTheEventsSentHere(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	caps := capsMail
	caps.Vault = true

	body := mainOf(t, howtoPage(t, w, caps, "/guides/channels"))
	mustHave(t, "mail only", body, "incident.ongoing", "or test.")
	mustLack(t, "mail only", body, "drift.detected", "check.failing", "Pro")
}

// The list of alternatives is linked only while it has a page.
func TestTheAgentsPageLinksAlternativesOnlyWhenThereAreSome(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	some := len(w.alternativePaths(w.Engine.Snapshot().Public())) > 0
	if got := strings.Contains(howtoPage(t, w, testCaps, "/use-cases/agents"), `href="/alternatives"`); got != some {
		t.Errorf("the link is there = %v, there are alternatives = %v", got, some)
	}
}

// Without ENCRYPTION_KEY no webhook address can be stored, so only email is
// described.
func TestI60ChannelsThatCannotBeStoredAreNotDescribed(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	caps := account.Deps{ResendAPIKey: "re_1", SessionSecret: "s"}.Capabilities()
	body := mainOf(t, howtoPage(t, w, caps, "/guides/channels"))

	mustHave(t, "no vault", body, "does not store webhook addresses", `href="/app/channels`)
	mustLack(t, "no vault", body, "hooks.slack.com", "X-OpenSI-Signature")
}

// The numbers are the plan's own.
func TestI60TheLimitsAreThePlansOwn(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	free, pro := account.LimitsFor(account.Free), account.LimitsFor(account.Pro)

	for path, want := range map[string][]string{
		"/guides/first-alert": {"up to " + strconv.Itoa(free.MaxAlertServices) + " services"},
		"/use-cases/everyday": {"up to " + strconv.Itoa(free.MaxAlertServices) + " services"},
		"/guides/api-key":     {"10,000 calls a month", strconv.Itoa(pro.HistoryDays) + " days"},
		"/guides/own-calls":   {strconv.Itoa(pro.PrivateProbes) + " checks"},
	} {
		mustHave(t, path, mainOf(t, howtoPage(t, w, testCaps, path)), want...)
	}

	if pro.APICallsPerMonth != 10_000 {
		t.Fatal("the test's words for the quota are out of date")
	}
}

// The example body of the webhook guide has the fields a webhook really
// carries, and its signature example accepts what the code signs.
func TestI60TheWebhookExampleIsWhatTheCodeSends(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	body := mainOf(t, howtoPage(t, w, testCaps, "/guides/channels"))
	blocks := map[string]string{}

	for _, m := range regexp.MustCompile(`(?s)<pre[^>]*data-block="([^"]+)"[^>]*>(.*?)</pre>`).FindAllStringSubmatch(body, -1) {
		blocks[m[1]] = html.UnescapeString(m[2])
	}

	var got notify.Payload
	if err := json.Unmarshal([]byte(blocks["payload"]), &got); err != nil {
		t.Fatalf("the example does not parse: %v: %q", err, blocks["payload"])
	}

	if got.Event != "incident.opened" || got.Incident == nil {
		t.Fatalf("the example is %+v", got)
	}

	var raw struct {
		Incident map[string]any `json:"incident"`
	}

	if err := json.Unmarshal([]byte(blocks["payload"]), &raw); err != nil {
		t.Fatal(err)
	}

	keys := make([]string, 0, len(raw.Incident))
	for k := range raw.Incident {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	// Every field of the struct that is not left out when empty, and models.
	var want []string

	typ := reflect.TypeOf(notify.IncidentPayload{})
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")

		// Said beside the example: most incidents have none.
		if name == "vendor_statement" {
			continue
		}

		want = append(want, name)
	}

	sort.Strings(want)

	if !reflect.DeepEqual(keys, want) {
		t.Errorf("the example has %v, the struct %v", keys, want)
	}

	mustHave(t, "channels", body, "X-OpenSI-Signature", "X-OpenSI-Timestamp", "vendor_statement", "already_open", "first_seen_at",
		"incident.opened", "incident.updated", "incident.resolved", "incident.ongoing", "check.failing", "check.recovered", "drift.detected")

	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3 to run the example")
	}

	random := make([]byte, 16)
	_, _ = rand.Read(random)

	secret, payload := hex.EncodeToString(random), []byte(blocks["payload"])
	now := strconv.FormatInt(time.Now().Unix(), 10)
	old := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)

	program := blocks["verify"] + `
import sys
secret, ts, sig = sys.argv[1], sys.argv[2], sys.argv[3]
print(verify(secret, ts, sig, sys.stdin.buffer.read()))
`
	run := func(ts, sig string, body []byte) string {
		cmd := exec.Command(python, "-I", "-c", program, secret, ts, sig)
		cmd.Stdin = strings.NewReader(string(body))

		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}

		return strings.TrimSpace(string(out))
	}

	sig := notify.Sign(secret, now, payload)

	for name, c := range map[string]struct {
		got, want string
	}{
		"a signed body":  {run(now, sig, payload), "True"},
		"a changed body": {run(now, sig, append([]byte(" "), payload...)), "False"},
		"another secret": {run(now, notify.Sign("not-the-secret-at-all", now, payload), payload), "False"},
		"an old request": {run(old, notify.Sign(secret, old, payload), payload), "False"},
		"no timestamp":   {run("", sig, payload), "False"},
	} {
		if c.got != c.want {
			t.Errorf("%s: %s, want %s", name, c.got, c.want)
		}
	}
}

// Both index pages say what is covered, in the site's term.
func TestI60TheIndexPagesSayWhatIsCovered(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, path := range howtoPaths()[:2] {
		mustHave(t, path, visible(mainOf(t, howtoPage(t, w, testCaps, path))), "covers Super Intelligence services and what they run on.")
	}
}

// The use cases never say that one vendor's trouble made another's.
func TestI60NoPageSaysWhatCausedAnOutage(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	body := visible(mainOf(t, howtoPage(t, w, testCaps, "/use-cases/model-teams")))
	mustHave(t, "model-teams", body, "Neither proves a cause.")

	for _, path := range howtoPaths() {
		text := strings.ToLower(visible(mainOf(t, howtoPage(t, w, testCaps, path))))
		mustLack(t, path, text, "caused by", "because of an outage at", "customers love", "trusted by")
	}
}
