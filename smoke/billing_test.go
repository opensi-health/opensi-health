package smoke

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/chromedp"
)

// billingOn says that the server has made-up Dodo settings and no way to any
// other machine: run.sh --billing. In every other run billing is unconfigured.
var billingOn = os.Getenv("SMOKE_BILLING") == "1"

// answers stands in, inside the browser, for our server's answer at each path
// (a redirect to the address given) and for Dodo's page there. The page before
// it, and the policy that page came with, are the server's own.
func (p *tab) answers(leadsTo map[string]string) {
	p.t.Helper()

	var asked []*fetch.RequestPattern
	for path := range leadsTo {
		asked = append(asked, &fetch.RequestPattern{URLPattern: baseURL + path + "*"})
	}

	asked = append(asked, &fetch.RequestPattern{URLPattern: "https://*.dodopayments.com/*"})
	paused := chromedp.Events(p.ctx, fetch.RequestPaused)

	go func() {
		for e, err := range paused {
			if err != nil {
				return
			}

			to := fetch.FulfillRequestParams{RequestID: e.RequestID, ResponseCode: 200, Body: []byte("<title>Dodo</title><h1>Dodo’s page</h1>"),
				ResponseHeaders: []*fetch.HeaderEntry{{Name: "Content-Type", Value: "text/html; charset=utf-8"}}}

			path, _, _ := strings.Cut(strings.TrimPrefix(e.Request.URL, baseURL), "?")
			if at := leadsTo[path]; at != "" {
				to.ResponseCode, to.Body, to.ResponseHeaders = 303, nil, []*fetch.HeaderEntry{{Name: "Location", Value: at}}
			}

			_ = chromedp.Do(p.ctx, command(fetch.FulfillRequest, to))
		}
	}()

	p.run("stand in for Dodo", waitFor, command(fetch.Enable, fetch.EnableParams{Patterns: asked}))
}

// subscribe gives the team of addr a plan that is paid through Dodo, which only
// a signed event of Dodo's can do.
func subscribe(t *testing.T, addr string) {
	t.Helper()
	promote(t, addr, "pro")

	stmt := fmt.Sprintf(`INSERT INTO subscriptions (team_id, provider, external_id, customer_id, plan, status, current_period_end, updated_at)
		SELECT t.id, 'dodo', '', 'cus_smoke', 'pro', 'active', UTC_TIMESTAMP(3) + INTERVAL 20 DAY, UTC_TIMESTAMP(3) FROM teams t JOIN users u ON u.id = t.owner_id WHERE u.email = '%s'`, addr)

	out, err := exec.Command("mysql", "--protocol=TCP", "-h", os.Getenv("SMOKE_DB_HOST"), "-P", os.Getenv("SMOKE_DB_PORT"),
		"-u", os.Getenv("SMOKE_DB_USER"), "-D", os.Getenv("SMOKE_DB_NAME"), "-e", stmt).CombinedOutput()
	if err != nil {
		t.Fatalf("subscribe %s: %v: %s", addr, err, out)
	}
}

// What leads to Dodo gets there in a real browser. A browser holds a form to the
// page's form-action through every redirect, and where the policy doesn't name
// the site it stays on the page without a word; it holds no link.
func TestBillingLeadsToDodo(t *testing.T) {
	need(t)

	if !billingOn {
		t.Skip("billing is unconfigured, as in every other run; run `bash smoke/run.sh --billing`")
	}

	const portal, checkout = "https://customer.dodopayments.com/session/smoke", "https://checkout.dodopayments.com/session/smoke"

	leads := map[string]string{"/app/billing/portal": portal, "/app/billing/checkout": checkout}
	named := regexp.MustCompile(`form-action ([^;]*)`)

	for path, want := range map[string]string{"/signin": "'self'", "/pricing": "'self'"} {
		if got := named.FindStringSubmatch(get(t, path).Header.Get("Content-Security-Policy")); len(got) != 2 || got[1] != want {
			failf(t, "%s: its forms may lead to %q, want %s only", path, got, want)
		}
	}

	press := func(who, what, sel, want string, paid bool) {
		t.Helper()

		p := open(t, phone())
		addr := email(who)
		p.signIn(addr)

		if paid {
			subscribe(t, addr)
		}

		p.see("/app/billing", p.goTo("/app/billing"), 200, "Billing")
		p.shot("billing, " + what)
		p.answers(leads)
		p.click(what, sel)

		if !p.soon(`location.href === `+q(want)+` && document.title === "Dodo"`, waitFor) {
			failf(t, "%s pressed: the browser is at %s, want %s. Does the page's policy name that site?", what, p.location(), want)
		}
	}

	press("portal", "Manage subscription", `form[action="/app/billing/portal"] button`, portal, true)
	press("checkout", "Upgrade to Pro", `a[href^="/app/billing/checkout"]`, checkout, false)
}
