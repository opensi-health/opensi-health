package web

import (
	"regexp"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
)

// I113: the page a weekly email link opens has the token in its address, so it
// loads no analytics script and is not indexed. It has one button, which works
// without scripts.
func TestI113TheWeeklyEmailLinkPageLoadsNoAnalytics(t *testing.T) {
	t.Parallel()

	off, _ := site(t)
	w := withPostHog(t, off, phIngestUS, phAssetsUS)
	w.AhrefsKey, w.GoogleTagID = "abcdefgh12345678", "G-ABCDE12345"

	render := func(name string, data map[string]any) string {
		return do(t, func(ctx *gofr.Context) (any, error) { return w.Page(ctx, name, data) }, in{}).body
	}

	analytics := regexp.MustCompile(`data-posthog|pulse\.js|ahrefs|googletagmanager|gtag\.js|consent\.js|id="consent"`)

	if watch := render("app_watch", map[string]any{"Title": "Watch", "Address": ""}); !analytics.MatchString(watch) {
		t.Fatal("no page loads analytics, so this test proves nothing")
	}

	page := render("app_newsletter", map[string]any{
		"Title": "Unsubscribe from the weekly email", "Action": "/newsletter/unsubscribe", "Token": "t0k3n", "Button": "Unsubscribe",
	})

	if found := analytics.FindString(page); found != "" {
		t.Errorf("the page has %q", found)
	}

	for _, want := range []string{
		`<meta name="robots" content="noindex">`, `<form method="post" action="/newsletter/unsubscribe">`,
		`<input type="hidden" name="token" value="t0k3n">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}

	if n := strings.Count(page, "<button"); n != 1 {
		t.Errorf("%d buttons, want 1", n)
	}
}

// A link that does not work shows the contact address, when one is configured.
func TestABadWeeklyEmailLinkShowsTheContactAddress(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	render := func() string {
		return do(t, func(ctx *gofr.Context) (any, error) {
			return w.Page(ctx, "app_newsletter", map[string]any{"Title": "Link not recognised", "Write": "To stop the email, write to"})
		}, in{}).body
	}

	w.MakerName, w.ContactEmail = "", ""
	if page := render(); strings.Contains(page, "write to") {
		t.Errorf("with none configured the page says %q", page)
	}

	w.MakerName, w.ContactEmail = "A Maker", "hello@health.example"
	if page := render(); !strings.Contains(page, `To stop the email, write to <a href="mailto:hello@health.example">hello@health.example</a>.`) {
		t.Errorf("the page lacks the address: %q", page)
	}
}

// A confirmation link that does not work leads to the form that sends a new
// one.
func TestABadConfirmLinkLeadsToTheForm(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	render := func(again string) string {
		return do(t, func(ctx *gofr.Context) (any, error) {
			return w.Page(ctx, "app_newsletter", map[string]any{"Title": "Link not recognised", "Again": again})
		}, in{}).body
	}

	mustHave(t, "confirm", render("/weekly"), `href="/weekly">Sign up again</a>`)
	mustHave(t, "/weekly", with(t, w, capsMail, w.weekly, nil), `<form method="post" action="/newsletter"`)
	mustLack(t, "unsubscribe", render(""), "Sign up again")
}

// The address of a website somebody has watched is nobody else's: a page that
// shows it, or whose own address holds it sealed, loads no analytics script.
func TestNoStatisticsOnTheWayToAWatchedWebsite(t *testing.T) {
	t.Parallel()

	off, _ := site(t)
	w := withPostHog(t, off, phIngestUS, phAssetsUS)
	w.AhrefsKey, w.GoogleTagID = "abcdefgh12345678", "G-ABCDE12345"

	analytics := regexp.MustCompile(`data-posthog|pulse\.js|ahrefs|googletagmanager|gtag\.js|consent\.js|id="consent"`)
	next := "/app/services/start?w=c2VhbGVk"

	for what, c := range map[string]struct {
		name string
		data map[string]any
	}{
		"the sign-in":         {"app_signin", map[string]any{"Title": "Sign in", "Next": next}},
		"any sign-in":         {"app_signin", map[string]any{"Title": "Sign in"}},
		"signing up":          {"app_signin", map[string]any{"Title": "Create your account", "Signup": true}},
		"passkeys":            {"app_passkeys", map[string]any{"Title": "Passkeys", "Proved": true}},
		"a password":          {"app_password", map[string]any{"Title": "Choose a password", "Proved": true}},
		"a link opened":       {"app_signin", map[string]any{"Confirm": true, "Next": next}},
		"check your inbox":    {"app_signin_sent", map[string]any{"Email": "ada@example.com", "Next": next}},
		"what the check saw":  {"app_watch", map[string]any{"Title": "Watch x.dev", "Head": "x.dev answers", "Address": "https://x.dev", "Next": next}},
		"the form, filled in": {"app_watch", map[string]any{"Title": "Watch", "Address": "https://x.dev"}},
	} {
		page := do(t, func(ctx *gofr.Context) (any, error) { return w.Page(ctx, c.name, c.data) }, in{}).body
		if found := analytics.FindString(page); found != "" {
			t.Errorf("%s has %q", what, found)
		}
	}
}
