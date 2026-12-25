package smoke

import (
	"strings"
	"testing"
)

// shownThoughHidden names the elements that are marked hidden and take room
// all the same.
const shownThoughHidden = `[...document.querySelectorAll('body [hidden]:not([hidden="until-found"])')]` +
	`.filter(e => e.getClientRects().length).map(e => e.tagName + '#' + e.id + '.' + e.className).join(' ')`

// hiddenWithAClass hides one element of each class that the styles give a
// display, and names those that stay.
const hiddenWithAClass = `['notice notice-warn','auth-more','line','stack','bt','btn2 big full'].filter(c => {
	const e = document.createElement('div'); e.className = c; e.textContent = 'x'; e.hidden = true;
	(document.querySelector('.auth main') || document.querySelector('main') || document.body).appendChild(e);
	const shown = e.getClientRects().length > 0; e.remove(); return shown;
}).join(', ')`

// What a page marks hidden is not on the screen, whatever class it has: an
// empty warning under a form says that something went wrong.
func TestHidden(t *testing.T) {
	p, addr := open(t), email("hidden")

	check := func(path string) {
		t.Helper()

		if got := p.str(shownThoughHidden); got != "" {
			failf(t, "%s: hidden and on the screen: %s", path, got)
		}

		if got := p.str(hiddenWithAClass); got != "" {
			failf(t, "%s: hidden does not hide the classes %s", path, got)
		}
	}

	p.see("/signin", p.goTo("/signin"), 200, "Sign in")
	check("/signin")

	p.signIn(addr)
	check("/app")

	// Passkeys are there only at a name, not at 127.0.0.1: run.sh --passkeys.
	if !strings.HasPrefix(baseURL, "http://localhost") {
		return
	}

	p.see("/app/password/passkeys", p.goTo("/app/password/passkeys"), 200, "Passkeys")
	p.until("the passkey form", `!document.querySelector('#passkey-new').hidden`)
	check("/app/password/passkeys")

	if p.is(`document.querySelector('#passkey-note').getClientRects().length > 0 || document.querySelector('#passkey-none').getClientRects().length > 0`) {
		failf(t, "/app/password/passkeys: a warning is shown before anything went wrong")
	}

	q := open(t)
	q.see("/signin", q.goTo("/signin"), 200, "Sign in")
	q.until("the passkey button", `!document.querySelector('#passkey-spot').hidden`)

	if q.is(`document.querySelector('#passkey-note').getClientRects().length > 0 || document.querySelector('#passkey-form').getClientRects().length > 0`) {
		failf(t, "/signin: an empty warning or form of the passkeys is shown")
	}
}
