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
	off, _ := site(t)
	w := withPostHog(t, off, phIngestUS, phAssetsUS)
	w.AhrefsKey, w.GoogleTagID = "abcdefgh12345678", "G-ABCDE12345"

	render := func(name string, data map[string]any) string {
		return do(t, func(ctx *gofr.Context) (any, error) { return w.Page(ctx, name, data) }, in{}).body
	}

	analytics := regexp.MustCompile(`data-posthog|pulse\.js|ahrefs|googletagmanager|gtag\.js|consent\.js|id="consent"`)

	if signin := render("app_signin", map[string]any{"Title": "Sign in"}); !analytics.MatchString(signin) {
		t.Fatal("the sign-in page loads no analytics, so this test proves nothing")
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
	w, _ := site(t)

	render := func(again string) string {
		return do(t, func(ctx *gofr.Context) (any, error) {
			return w.Page(ctx, "app_newsletter", map[string]any{"Title": "Link not recognised", "Again": again})
		}, in{}).body
	}

	mustHave(t, "confirm", render("/#weekly"), `href="/#weekly">Sign up again</a>`)
	mustHave(t, "the home page", with(t, w, capsMail, w.home, nil), `id="weekly"`)
	mustLack(t, "unsubscribe", render(""), "Sign up again")
}
