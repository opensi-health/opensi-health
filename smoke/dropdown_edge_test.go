package smoke

import (
	"fmt"
	"os"
	"testing"
)

// A filter near the right edge of a phone opens its list inside the screen.
func TestDropdownStaysOnAPhone(t *testing.T) {
	p := open(t)
	p.wide(390)
	p.goTo(walkAMagicLink(t, fmt.Sprintf("smoke-dropdown-%d@example.test", os.Getpid())))
	p.clickThrough("confirm sign-in", `form[action="/auth/magic/confirm"] button[type="submit"]`)

	// The control itself, put against the edge: which page has one there
	// depends on the sent alerts of the account.
	p.goTo("/app/settings")

	if !p.is(`(() => { const b = document.querySelector('.dd-b'); const w = b.closest('.dd'); w.style.cssText = 'width:120px;margin-left:auto';
		b.click(); const r = w.querySelector('.dd-p').getBoundingClientRect(); return r.width > 120 && r.right <= document.documentElement.clientWidth; })()`) {
		failf(t, "/app/settings at 390: a list opened at the right edge runs off the screen")
	}
}
