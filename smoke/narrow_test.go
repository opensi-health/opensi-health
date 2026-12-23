package smoke

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/emulation"
)

// TestNarrowLongWords signs in on the Free plan at phone width with an address
// that has no place to break, and checks that no page it is named on scrolls
// sideways. The addresses email() makes are full of hyphens, where a line may
// break, so no other test can see this: real addresses often have none.
func TestNarrowLongWords(t *testing.T) {
	s := discover(t)

	addr := fmt.Sprintf("alexandramargaretrichardson%s%d@engineeringexamplecompany.test", runID, serial.Add(1))

	p := open(t, phone())

	// fits checks the pages at each width. heading is not asserted: see()
	// only wants the page to have loaded with one.
	fits := func(state string, widths []int64, paths ...string) {
		t.Helper()

		for _, w := range widths {
			p.run("resize", waitFor, command(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
				Width: w, Height: 844, DeviceScaleFactor: 1, Mobile: w < 1000,
			}))

			for _, path := range paths {
				where := fmt.Sprintf("%s, %s at %dpx", path, state, w)
				p.see(where, p.goTo(path), 200, "")

				if over := p.overflow(); over > 0 {
					failf(t, "%s: the page scrolls sideways by %vpx", where, over)
				}

				p.clean(where)
			}
		}
	}
	phones := []int64{390, 360, 320}

	// add adds an alert for the first service the panel still offers, and
	// reports whether the plan had room for one.
	add := func() bool {
		t.Helper()
		p.goTo("/app/alerts#add-alert")

		const free = `#add-alert input[name="service"]:not([disabled])`
		if !p.has(free) {
			return false
		}

		p.click("Add alert: pick a service", `#add-alert label.popt:has(input[name="service"]:not([disabled]))`)
		p.submit("Add alert", `#alert-form button[type="submit"]`, 200)

		return true
	}

	// --- signed out, the page that says where the link went ---
	p.requestLink(addr)

	if over := p.overflow(); over > 0 {
		failf(t, "\"Check your inbox\" at 390px: the page scrolls sideways by %vpx", over)
	}

	p.signIn(addr)

	// --- Free, the weekly email offered ---
	p.goTo("/app")

	if !p.has("#weekly-offer") || !strings.Contains(p.text("#weekly-offer"), addr) {
		fatalf(t, "/app: the weekly email is not offered to %s", addr)
	}

	fits("offered, no alerts", phones, "/app", "/app/alerts", "/app/channels", "/app/checks", "/app/keys", "/app/billing", "/app/settings", "/app/settings?tab=team")

	if !add() {
		fatalf(t, "/app/alerts: a new Free team cannot add %s or any service", s.slug)
	}

	fits("offered, one alert", phones, "/app", "/app/alerts", "/app/channels")

	// --- answered: /app/alerts keeps the switch ---
	p.goTo("/app")
	p.clickThrough("turn on the weekly email", `#weekly-offer button[value="on"]`)
	fits("weekly email on", phones, "/app", "/app/alerts", "/app/settings")

	// --- at the plan's limit ---
	for n := 0; add(); n++ {
		if n > 20 {
			fatalf(t, "/app/alerts: the Free plan has no limit on alerts")
		}
	}

	fits("at the Free limit", phones, "/app", "/app/alerts", "/app/channels")

	// --- a name with no place to break, in the tables of a paid plan ---
	promote(t, addr, "pro")

	name := strings.Repeat("unbrokenname", 8)

	p.goTo("/app/keys#add-key")
	p.fill("Add key", "#key-name", name)
	p.submit("Add key", `#add-key button[type="submit"]`, 200)
	p.goTo("/app/checks#add-check")
	p.fill("Add check", "#check-name", name)
	p.fill("Add check", "#check-model", name)
	p.submit("Add check", `#add-check button[type="submit"]`, 200)

	for path, sel := range map[string]string{"/app/keys": `td[data-l="Name"]`, "/app/checks": `td[data-l="Check"]`} {
		p.goTo(path)

		if !strings.Contains(p.text(sel), name[:12]) {
			fatalf(t, "%s: the long name is not in the table", path)
		}
	}

	fits("long names", []int64{390, 320, 1280}, "/app/keys", "/app/checks")
}
