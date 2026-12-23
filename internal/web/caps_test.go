package web

import (
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
)

// Capability sets of real configurations. The pages are rendered with the
// account package's own type, so what flips a page is the type and nothing in
// this package.
var (
	capsNone    = account.Deps{}.Capabilities()
	capsMail    = account.Deps{ResendAPIKey: "re_1", SessionSecret: "s"}.Capabilities()
	capsGoogle  = account.Deps{GoogleClientID: "id", GoogleClientSecret: "x"}.Capabilities()
	capsNoLinks = account.Deps{ResendAPIKey: "re_1"}.Capabilities()
	capsPaid    = account.Deps{
		ResendAPIKey: "re_1", SessionSecret: "s",
		Billing: account.BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro", StripePriceTeam: "price_team"},
		// Pro is sold only where the buyer's key can be kept.
		Cipher: testVault(),
	}.Capabilities()
)

// testVault is a cipher for the capability sets that sell Pro.
func testVault() *account.Cipher {
	c, _ := account.NewCipher(strings.Repeat("ab", 32))

	return c
}

// with renders one page of the same site under a capability set.
func with(t *testing.T, w *Web, caps Capabilities, h gofr.Handler, path map[string]string) string {
	t.Helper()

	w.Caps = caps

	w.mu.Lock()
	w.cache = map[string]cached{}
	w.mu.Unlock()

	body, code, _ := call(t, h, path, "")
	if code != 200 {
		t.Fatalf("status %d", code)
	}

	return body
}

func mustHave(t *testing.T, name, body string, want ...string) {
	t.Helper()

	for _, s := range want {
		if !strings.Contains(body, s) {
			t.Errorf("%s: lacks %q", name, s)
		}
	}
}

func mustLack(t *testing.T, name, body string, gone ...string) {
	t.Helper()

	for _, s := range gone {
		if strings.Contains(body, s) {
			t.Errorf("%s: still has %q", name, s)
		}
	}
}

// Every entry point of the public site, with its capability present and
// absent. Present is what the page showed before; absent is "coming soon"
// with the waitlist and no link that ends nowhere. The only thing that
// differs between the two renders is the capability set.
func TestEntryPointsAreLiveOrComingSoon(t *testing.T) {
	w, now := site(t)

	var incidentID string

	for _, i := range w.Engine.Snapshot().Incidents {
		if i.Service == "anthropic" {
			incidentID = jsonNumber(i.ID)
		}
	}

	if incidentID == "" {
		t.Fatal("the fixture has no incident")
	}

	t.Run("header and footer", func(t *testing.T) {
		live := with(t, w, capsMail, w.static_("methodology"), nil)
		mustHave(t, "live", live,
			`<a href="/signin" class="px-3.5 py-3 text-body text-ink-2 no-underline">Sign in</a>`,
			`<a href="/alerts" class="rounded-full bg-accent`, `>Get alerts</a>`, `href="/pricing"`,
			`<a href="/#weekly" class="py-3 text-ink-2 no-underline">Weekly email</a>`)
		mustLack(t, "live", live, "/waitlist")

		// Nothing connected: no link to a sign-in that cannot complete, and
		// "Get alerts" leads to the hero's form, where an address is taken.
		soon := with(t, w, capsNone, w.static_("methodology"), nil)
		mustHave(t, "coming soon", soon,
			`<a href="/#hero-alerts" class="rounded-full bg-accent`, `>Join alerts waitlist</a>`, `href="/pricing"`,
			// The footer's weekly email says it is coming soon and leads to
			// its own waitlist, not to the alerts form.
			`<a href="/waitlist?feature=weekly_email" class="py-3 text-ink-2 no-underline">Weekly email (coming soon)</a>`)
		mustLack(t, "coming soon", soon, `"/alerts"`, `href="/signin"`, ">Sign in<", ">Get alerts<", `href="/#hero-alerts" class="py-3`)

		// Google only: sign-in is live, alert mail is not.
		google := with(t, w, capsGoogle, w.static_("methodology"), nil)
		mustHave(t, "Google only", google, `href="/signin"`, `<a href="/#hero-alerts" class="rounded-full bg-accent`)
	})

	t.Run("home block", func(t *testing.T) {
		live := with(t, w, capsMail, w.home, nil)
		mustHave(t, "live", live, `id="weekly"`, `<form method="post" action="/newsletter"`, ">Subscribe</button>", `href="/pricing"`)
		mustLack(t, "live", live, `action="/waitlist"`, "The weekly email is coming soon", "Join the waitlist")

		// Nothing connected: the box is gone, and the one form the page
		// has is the hero's, for alerts.
		soon := with(t, w, capsNone, w.home, nil)
		mustHave(t, "coming soon", soon, `action="/waitlist"`, `<input type="hidden" name="feature" value="alerts">`, `<input type="hidden" name="source" value="/">`, `href="/pricing"`)
		mustLack(t, "coming soon", soon, `id="weekly"`, `action="/newsletter"`, ">Subscribe</button>", "one email a week", "and Pro alerts tell you", `value="weekly_email"`)

		// Mail without a session secret: alerts work, so the box is there.
		// No unsubscribe link, so no promise of the weekly email.
		noLinks := with(t, w, capsNoLinks, w.home, nil)
		mustHave(t, "no unsubscribe links", noLinks, `id="weekly"`, "The weekly email is coming soon.", `name="feature" value="weekly_email"`, `<input type="hidden" name="source" value="/">`, "Join the waitlist")
		mustLack(t, "no unsubscribe links", noLinks, `action="/newsletter"`)

		// The notice after signing up carries the promise.
		w.Caps = capsMail
		w.mu.Lock()
		w.cache = map[string]cached{}
		w.mu.Unlock()

		subscribed, _, _ := call(t, w.home, nil, "subscribed=1")
		mustHave(t, "subscribed", subscribed, "Check your inbox to confirm. We send one email a week.")

		// Drift alerts are named only where Pro can be bought.
		matureDrift(t, w, now)
		mustHave(t, "paid", with(t, w, capsPaid, w.home, nil), "and Pro alerts tell you")
		mustLack(t, "mail only", with(t, w, capsMail, w.home, nil), "and Pro alerts tell you")
	})

	t.Run("status page", func(t *testing.T) {
		path := map[string]string{"slug": "openai"}

		mustHave(t, "live", with(t, w, capsMail, w.status, path), `<a href="/signin?next=%2Fapp%2Falerts%3Fservice%3Dopenai" class="btn">Alert me about OpenAI</a>`)
		soon := with(t, w, capsNone, w.status, path)
		// The button leads to the page's own form, which carries the service.
		mustHave(t, "coming soon", soon, `<a href="#waitlist-alerts-openai" class="btn">Tell me when alerts start</a>`, `<input type="hidden" name="service" value="openai">`)
		mustLack(t, "coming soon", soon, `<a href="/signin`)
	})

	t.Run("is it down", func(t *testing.T) {
		// The page of a named alias: the alert is about the provider's service.
		path := map[string]string{"slug": "chatgpt"}

		live := with(t, w, capsMail, w.isDown, path)
		mustHave(t, "live", live, `<a href="/signin?next=%2Fapp%2Falerts%3Fservice%3Dopenai" class="no-underline">Turn on alerts</a> to hear when it recovers: as it happens on Slack, Discord or a webhook, and by email once a day on the Free plan.`)
		mustLack(t, "live", live, "so you hear the moment it recovers")
		mustLack(t, "live", live, "/waitlist")

		soon := with(t, w, capsNone, w.isDown, path)
		mustHave(t, "coming soon", soon, "Alerts are coming soon.", `<a href="/waitlist?feature=alerts&amp;service=openai" class="no-underline">Join the waitlist</a>`)
		mustLack(t, "coming soon", soon, "Turn on alerts", "so you hear the moment it recovers")
	})

	t.Run("incident pages", func(t *testing.T) {
		for name, h := range map[string]gofr.Handler{"incidents": w.incidents, "incident": w.incident} {
			path := map[string]string{"id": incidentID}

			live := with(t, w, capsMail, h, path)
			if !alertsLink.MatchString(live) || (name == "incident") != strings.Contains(live, `<a href="/alerts?service=`) {
				t.Errorf("%s live: the link to alerts does not carry the service the page is about", name)
			}

			// The address is taken on the page; no link leads to a box
			// that is not there.
			soon := with(t, w, capsNone, h, path)
			mustHave(t, name+" coming soon", soon, `action="/waitlist"`, `<input type="hidden" name="feature" value="alerts">`)
			mustLack(t, name+" coming soon", soon, `<a href="/alerts" class="tap`, "Get an alert next time", `href="/waitlist?feature=alerts"`)
		}
	})

	t.Run("data API keys", func(t *testing.T) {
		live := with(t, w, capsPaid, w.static_("docs_api"), nil)
		mustHave(t, "live", live, `Create keys in <a href="/app/keys">your account</a>; a key is shown once.`)
		mustLack(t, "live", live, "/waitlist?feature=api")

		// Sign-in works but no plan with keys can be bought: a key cannot be made.
		for name, caps := range map[string]Capabilities{"nothing": capsNone, "mail only": capsMail} {
			soon := with(t, w, caps, w.static_("docs_api"), nil)
			mustHave(t, name, soon, "API keys are coming soon.", `<a href="/waitlist?feature=api">Join the waitlist</a>`)
			mustLack(t, name, soon, `Create keys in <a href="/app">`)
		}
	})

	t.Run("pricing questions and sitemap", func(t *testing.T) {
		live := with(t, w, capsMail, w.static_("pricing"), nil)
		mustHave(t, "live", live, "the RSS feed and the weekly digest are free and stay free.")
		mustLack(t, "live", live, "The weekly email is coming soon.")

		soon := with(t, w, capsNone, w.static_("pricing"), nil)
		mustHave(t, "coming soon", soon, ">Pricing</h1>", "The weekly email is coming soon.")
		mustLack(t, "coming soon", soon, "and the weekly digest are free")

		// The page exists in both states, so it is listed in both.
		for name, caps := range map[string]Capabilities{"nothing": capsNone, "mail": capsMail, "nil": nil} {
			w.Caps = caps

			found := false
			for _, p := range w.SitemapPaths(w.Engine.Snapshot().Public()) {
				found = found || p == "/pricing"
			}

			if !found {
				t.Errorf("%s: the sitemap does not list /pricing", name)
			}
		}
	})

	t.Run("no dead link in the coming-soon state", func(t *testing.T) {
		// Without any capability no page links to the dashboard or to a
		// checkout, which both end at a sign-in that cannot complete.
		for name, body := range map[string]string{
			"home":     with(t, w, capsNone, w.home, nil),
			"status":   with(t, w, capsNone, w.status, map[string]string{"slug": "openai"}),
			"docs api": with(t, w, capsNone, w.static_("docs_api"), nil),
			"pricing":  with(t, w, capsNone, w.static_("pricing"), nil),
		} {
			mustLack(t, name, body, `href="/app"`, `href="/app/`, `action="/newsletter"`, `action="/signin"`)
		}
	})
}

// The privacy page says what the waitlist keeps, in both states.
func TestPrivacyPageDescribesTheWaitlist(t *testing.T) {
	w, _ := site(t)

	for name, caps := range map[string]Capabilities{"nothing": capsNone, "everything": capsPaid} {
		body := with(t, w, caps, w.static_("privacy"), nil)
		mustHave(t, name, body, "<strong>Waitlist:</strong>", "the feature you asked about", "one email", "Our operators can read the list")
		mustLack(t, name, body, "mailto:")
	}
}

// /admin shows the capability set, the waitlist per feature, and the links to
// the waitlist, the audit log and the weekly email.
func TestAdminShowsCapabilitiesAndWaitlist(t *testing.T) {
	w, _ := site(t)
	w.Viewer = func(*gofr.Context) Viewer {
		return Viewer{SignedIn: true, Admin: true, Email: "root@example.com", CSRF: "t"}
	}
	w.Launch = func(*gofr.Context) ([]Switch, []WaitCount, error) {
		return []Switch{{"mail", false}, {"sign-in", true}, {"payments", false}},
			[]WaitCount{
				{Key: "signin", Name: "Sign-in", Live: true, Total: 12, Waiting: 0},
				{Key: "plan_pro", Name: "Pro plan", Total: 31, Waiting: 29, Stuck: 2},
			}, nil
	}

	// Every admin page links the waitlist, the audit log and the weekly
	// email from its sidebar.
	body := do(t, w.admin, in{}).body
	mustHave(t, "admin", body, `href="/admin/waitlist"`, `href="/admin/audit"`, `href="/admin/digest"`)

	page := do(t, w.admin, in{url: "/admin/config"})
	if page.code != 200 {
		t.Fatalf("status %d", page.code)
	}

	mustHave(t, "admin config", page.body,
		"mail: off", "sign-in: on", "payments: off",
		`<td data-l="Feature"><a href="/admin/waitlist?feature=plan_pro">Pro plan</a></td><td class="n" data-l="Signed up">31</td><td class="n" data-l="Waiting">29</td>`,
		`<td data-l="Feature"><a href="/admin/waitlist?feature=signin">Sign-in</a></td><td class="n" data-l="Signed up">12</td><td class="n" data-l="Waiting">0</td>`,
		"2 claimed, not sent")

	// Without the account numbers the section is left out, not drawn empty.
	w.Launch = nil

	mustLack(t, "admin without launch", do(t, w.admin, in{url: "/admin/config"}).body, "Capabilities", `id="waitlist"`)
}

// testCaps is the capability set the shared fixture runs with: everything
// connected, which is what `Accounts: true` used to stand for.
var testCaps = capsPaid
