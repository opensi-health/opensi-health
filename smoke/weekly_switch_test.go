package smoke

import "testing"

// The weekly email's switch works on every page that shows it.
func TestWeeklySwitchOnEveryPage(t *testing.T) {
	p := open(t)
	p.signIn(email("weekly-switch"))

	for _, c := range []struct{ page, value, notice string }{
		{"/app/alerts", "on", "The weekly email is on."},
		{"/app/settings", "off", "The weekly email is off."},
		{"/app/alerts", "on", "The weekly email is on."},
	} {
		p.goTo(c.page)
		p.clickThrough("weekly "+c.value+" on "+c.page, `form[action="`+c.page+`/weekly"] button[value="`+c.value+`"]`)

		if got := p.notice(); got != c.notice {
			failf(t, "%s: after turning the weekly email %s the notice is %q, want %q", c.page, c.value, got, c.notice)
		}
	}
}
