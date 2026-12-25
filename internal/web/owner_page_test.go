package web

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/proof"
	rule "github.com/opensi-health/opensi-health/internal/wording"
)

var ownerCard = regexp.MustCompile(`(?s)<section id="owner".*?</section>`)

// claimed is the site with every service claimable, and those of confirmed
// confirmed.
func claimed(t *testing.T, confirmed bool) (*Web, time.Time) {
	t.Helper()

	w, now := site(t)
	w.Owned = func(uint32) (string, time.Time) {
		if confirmed {
			return "acme.com", now
		}

		return "acme.com", time.Time{}
	}

	return w, now
}

// I160: a claim shows as one line on the page of its service and nowhere
// else. No status, figure, order, badge or description differs with it.
func TestI160AClaimChangesOneLineAndNoStatus(t *testing.T) {
	t.Parallel()

	without, _ := claimed(t, false)
	with, now := claimed(t, true)

	statuses := 0

	for _, v := range without.Engine.Snapshot().Services {
		path := in{url: "/status/" + v.Def.Slug, path: map[string]string{"slug": v.Def.Slug}}

		a, b := do(t, without.status, path).body, do(t, with.status, path).body
		if ownerCard.FindString(a) == "" {
			continue // coming soon: there is no status to confirm
		}

		statuses++

		if ownerCard.ReplaceAllString(a, "") != ownerCard.ReplaceAllString(b, "") {
			t.Errorf("/status/%s differs outside its line", v.Def.Slug)
		}

		line := ownerCard.FindString(b)
		if !strings.Contains(line, "Somebody in control of acme.com confirmed this page on "+now.UTC().Format("2 Jan 2006")+". That changes no status.") ||
			!strings.Contains(line, `href="/status/`+v.Def.Slug+`/owner"`) || strings.Contains(ownerCard.FindString(a), "confirmed") {
			t.Errorf("/status/%s: %s", v.Def.Slug, line)
		}

		badge := in{url: "/badge/" + v.Def.Slug + ".svg", path: map[string]string{"slug": v.Def.Slug}}
		if do(t, without.badge, badge).body != do(t, with.badge, badge).body {
			t.Errorf("the badge of %s differs", v.Def.Slug)
		}
	}

	if statuses < 30 {
		t.Fatalf("only %d pages were compared", statuses)
	}

	for path, h := range map[string][2]gofr.Handler{"/": {without.home, with.home}, "/tools": {without.tools, with.tools}} {
		if do(t, h[0], in{url: path}).body != do(t, h[1], in{url: path}).body {
			t.Errorf("%s differs", path)
		}
	}
}

// Without the feature no page mentions it.
func TestNoClaimsNoLine(t *testing.T) {
	t.Parallel()

	off, _ := site(t)
	on, _ := claimed(t, false)

	status := in{url: "/status/openai", path: map[string]string{"slug": "openai"}}

	if ownerCard.MatchString(do(t, off.status, status).body) || !ownerCard.MatchString(do(t, on.status, status).body) {
		t.Error("the line follows the feature on /status/openai: no")
	}

	for w, want := range map[*Web]bool{off: false, on: true} {
		if got := strings.Contains(do(t, w.static_("privacy"), in{url: "/privacy"}).body, `id="claims"`); got != want {
			t.Errorf("/privacy says what a claim stores: %v, want %v", got, want)
		}
	}
}

type ownerRow struct{ At, Label, Value, State, Answer string }

func ownerData(step string) map[string]any {
	d := map[string]any{
		"Step": step, "Title": "Is OpenAI your service?", "CanSignIn": true, "Next": "/signin?next=%2Fstatus%2Fopenai%2Fowner", "CSRF": "t0k3n",
		"Service": account.OwnedService{ID: 7, Slug: "openai", Name: "OpenAI", Domain: "openai.com", Page: "https://status.openai.com"},
		"Value":   "opensi-verify=0123", "Record": "_opensi.openai.com", "File": "https://openai.com/.well-known/opensi-health.txt",
		"Since": "27 Dec 2026", "Snippet": account.BadgeSnippet("https://opensi.health", "openai", "OpenAI"), "Email": "ada@openai.com", "Mail": true,
		"Fields": []account.CorrectionField{{Key: "name", Label: "Name"}}, "Max": 500, "Form": struct{ Field, Value, Source string }{"name", "", ""},
		"Requests": []ownerRow{{"27 Dec 2026", "Name", "OpenAI <b>", "no", "Because."}, {"26 Dec 2026", "Name", "x", "open", ""}},
	}

	if step != "about" {
		d["Session"] = true
	}

	return d
}

// The page is not for search engines. Signed in it shows an address and what
// somebody wrote, so it loads no script that would send them on; so does the
// operators' list.
func TestTheOwnersPage(t *testing.T) {
	t.Parallel()

	off, _ := site(t)
	w := withPostHog(t, off, phIngestUS, phAssetsUS)
	w.AhrefsKey, w.GoogleTagID = "abcdefgh12345678", "G-ABCDE12345"

	analytics := regexp.MustCompile(`data-posthog|pulse\.js|ahrefs|googletagmanager|gtag\.js|consent\.js|id="consent"`)

	for name, change := range map[string]func(map[string]any){
		"about": nil, "yours": nil,
		"prove": func(d map[string]any) {
			d["Saw"] = proof.Result{Record: "We found no such record yet.", File: "There is no file."}
		},
		"yours leaving": func(d map[string]any) { d["Leaving"] = true },
		"yours sent":    func(d map[string]any) { d["Asked"], d["Sent"] = true, true },
		"yours stopped": func(d map[string]any) { d["Asked"], d["MailOff"] = true, true },
		"yours refused": func(d map[string]any) { d["Error"] = "Pick what is wrong." },
	} {
		step, _, _ := strings.Cut(name, " ")
		data := ownerData(step)

		if change != nil {
			change(data)
		}

		page := do(t, func(ctx *gofr.Context) (any, error) { return w.Page(ctx, "app_owner", data) }, in{url: "/status/openai/owner"}).body

		if loads := analytics.MatchString(page); loads != (step == "about") {
			t.Errorf("%s: analytics loaded %v", name, loads)
		}

		mustHave(t, name, page, `<meta name="robots" content="noindex">`, "<h1>")

		if n := strings.Count(page, "<h1"); n != 1 {
			t.Errorf("%s: %d headings", name, n)
		}

		text := regexp.MustCompile(`(?s)<(script|style).*?</(script|style)>|<[^>]*>`).ReplaceAllString(mainOf(t, page), " ")
		if slips := rule.Slips(text); len(slips) != 0 {
			t.Errorf("%s: %v", name, slips)
		}

		if strings.Contains(page, "OpenAI <b>") {
			t.Errorf("%s: what an owner wrote is not escaped", name)
		}

		if step != "about" && strings.Count(page, `method="post"`) != strings.Count(page, `name="csrf" value="t0k3n"`) {
			t.Errorf("%s: a form has no token", name)
		}
	}
}

// The badge code is one, wherever it is shown, and its link says that the
// visit came from a badge. The page it opens is the same one.
func TestTheBadgeLinkCarriesItsMark(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	want := "[![OpenAI status](https://opensi.health/badge/openai.svg)](https://opensi.health/status/openai?utm_source=badge)"
	if got := account.BadgeSnippet("https://opensi.health", "openai", "OpenAI"); got != want || badgeMarkdown("https://opensi.health") != want {
		t.Errorf("the code is %q", got)
	}

	plain := in{url: "/status/openai", path: map[string]string{"slug": "openai"}}
	marked := in{url: "/status/openai", path: plain.path, query: map[string]string{"utm_source": "badge"}}

	a, b := do(t, w.status, plain).body, do(t, w.status, marked).body
	if a != b || !strings.Contains(b, `<link rel="canonical" href="https://opensi.health/status/openai">`) {
		t.Error("the marked address gives another page or another canonical address")
	}
}
