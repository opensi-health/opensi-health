package smoke

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

// walkAAdmin walks the operators' pages with a session already signed in.
func walkAAdmin(t *testing.T, v walkAView, session, pass string) {
	p := walkAOpen(t, v)
	p.walkACookie(session)

	at := func(s string) string { return "admin " + pass + " " + s }

	for _, pg := range [][2]string{
		{"overview", "/app"},
		{"operations", "/admin"},
		{"spend", "/admin/spend"},
		{"config", "/admin/config"},
		{"waitlist", "/admin/waitlist"},
		{"emails", "/admin/write"},
		{"free-pro", "/admin/free-pro"},
		{"offers", "/admin/offers"},
		{"corrections", "/admin/owners"},
		{"audit", "/admin/audit"},
		{"digest", "/admin/digest"},
		{"signed in home", "/"},
	} {
		p.visit(at(pg[0]), pg[1])
	}

	// The switch and the sidebar's links, through the menu.
	p.goTo("/app")
	p.sidebar()
	p.press(at("the switch to Admin"), `.side .sides a[href="/admin"]`)
	p.sidebar()
	p.press(at("sidebar to Waitlist"), `.side a[href="/admin/waitlist"]`)

	p.goTo("/admin/config")
	p.press(at("config reloaded"), `form[action="/admin/reload"] button[type="submit"]`)
	p.noticed(at("reload"), "Done. The new config")

	p.goTo("/admin")

	if p.has(`form[action^="/admin/cause/"] button`) {
		p.press(at("cause hidden"), `form[action^="/admin/cause/"] button`)
	} else {
		walkANotCovered(t, v, "admin Hide: no incident names a cause")
	}

	// Waitlist: open a list, export it.
	p.goTo("/admin/waitlist")

	if p.has("details.wl summary") {
		if !p.has("details.wl[open]") {
			p.click("open a list", `details.wl summary`)
		}

		p.look(at("waitlist open"))

		csv, err := eval[string](p.tab, `fetch(document.querySelector('a[href^="/admin/waitlist/export"]').getAttribute("href")).then(async r => r.status + " " + r.headers.get("content-type") + " " + await r.text())`)
		if err != nil || !strings.HasPrefix(csv, "200 text/csv") || !strings.Contains(csv, "@") {
			failf(t, "%s: the waitlist export answered %q (%v), want a CSV with addresses", v, firstLine(csv), err)
		}
	} else {
		walkANotCovered(t, v, "admin waitlist list and CSV export: nobody is waiting (every feature is on in MODE=dev)")
	}

	// Free Pro: the form, then the email itself, whole, before anything is
	// given. Nothing is sent: the walk goes back.
	p.visit(at("free Pro form"), "/admin/free-pro?do=give")
	p.fill("who gets it", "#fp-email", "walk-"+pass+"@example.com")
	p.click("one month", `[data-spans="fp-last"] [data-day]`)
	p.fill("words", "#fp-words", "Thank you for the bug report.")
	p.press(at("free Pro email"), `#give button[value="review"]`)

	if got := p.str(`(() => {
		const f = document.querySelector("iframe[data-fit]"), d = f && f.contentDocument;
		if (!d) return "no email";
		if (!d.body.textContent.includes("Thank you for the bug report.")) return "the words are not in it";
		if (d.querySelector("[href]")) return "a link in it leads somewhere";
		const e = d.documentElement;
		if (e.scrollHeight > f.clientHeight + 1) return "cut off: " + e.scrollHeight + " in " + f.clientHeight;
		return e.scrollWidth > f.clientWidth + 1 ? "too wide: " + e.scrollWidth + " in " + f.clientWidth : "";
	})()`); got != "" {
		failf(t, "%s: the preview of the free Pro email: %s", v, got)
	}

	p.press(at("free Pro form again"), `#review button[value="edit"]`)

	// Audit: the filters panel, a result, nothing found, a bad value.
	p.goTo("/admin/audit")
	p.reveal(at("audit filters"), `.ph a[href="#filters"]`, "#filters .drawer")
	p.pick("outcome", "#audit-outcome", "refused")
	p.press(at("audit filtered"), `#filters button[type="submit"]`)

	refused := p.ops("#rows")
	if other := p.str(`[...document.querySelectorAll('#rows .op')].map(e => (e.querySelector(':scope > .pill') || {textContent: 'done'}).textContent.trim()).filter(t => t.toLowerCase() !== "refused").join(", ")`); other != "" {
		failf(t, "%s: the audit log filtered to refused shows the outcomes %q", v, other)
	}

	if len(refused) == 0 {
		walkANotCovered(t, v, "admin audit outcome filter: no refused row to show")
	}

	p.visit(at("audit no match"), "/admin/audit?action=no.such.action")

	if got := p.ops("#rows"); len(got) != 0 {
		failf(t, "%s: an action nobody took lists %d rows", v, len(got))
	}

	p.says(at("audit no match"), "Nothing matches")
	p.visit(at("audit bad date"), "/admin/audit?from=yesterday", "HTTP 400")
	p.goTo("/admin/audit")

	if older := `#rows .pane-f a[href*="before="]`; p.has(older) {
		p.press(at("audit older"), older)
	} else {
		walkANotCovered(t, v, "admin audit Older: one page of rows")
	}

	p.visit(at("audit of a team that is not there"), "/admin/audit?team=999999")

	if got := p.ops("#rows"); len(got) != 0 {
		failf(t, "%s: a team that does not exist lists %d audit rows", v, len(got))
	}
}

// walkAAdminSession signs the admin in. One address gets three sign-in links
// a window and earlier tests of a whole-suite run take them all; then the
// one-time link is made here, as the server would have stored it.
func walkAAdminSession(t *testing.T) string {
	t.Helper()

	if adminEmail == "" {
		t.Error("the admin pages cannot be walked: SMOKE_ADMIN_EMAIL is not set")

		return ""
	}

	a := walkAOpen(t, walkAViews()[0])
	a.goTo("/signin/link")
	a.fill("/signin", "#signin-email", adminEmail)

	switch st := a.clickThrough("/signin as admin", `form[action="/signin"] button[type="submit"]`); st {
	case 200:
		a.useLink(adminEmail, mail(t, adminEmail, "/auth/magic?token="))
	case 429:
		t.Logf("/signin answered 429: opening a sign-in link this test stored in the smoke database instead")
		a.useLink(adminEmail, walkAMagicLink(t, adminEmail))
	default:
		fatalf(t, "/signin as admin: HTTP %d, alert %q", st, a.alert())
	}

	return a.cookies()[sessionCookie]
}

// walkAMagicLink stores a sign-in link for addr in the smoke database: the
// token's SHA-256 in hex, good for 15 minutes (internal/account/auth.go).
func walkAMagicLink(t *testing.T, addr string) string {
	t.Helper()

	name := os.Getenv("SMOKE_DB_NAME")
	if !regexp.MustCompile(`^opensi_smoke_[0-9]+$`).MatchString(name) {
		t.Fatalf("the admin pages cannot be walked: SMOKE_DB_NAME is %q, not a smoke database", name)
	}

	if !regexp.MustCompile(`^[a-z0-9@.\-]+$`).MatchString(addr) {
		t.Fatalf("refusing to build SQL from %q", addr)
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("make a token: %v", err)
	}

	token := hex.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))

	if n := smokeSQL(t, fmt.Sprintf(`INSERT INTO magic_links (token_hash, email, created_at, expires_at) VALUES ('%s', '%s', UTC_TIMESTAMP(3), UTC_TIMESTAMP(3) + INTERVAL 15 MINUTE); SELECT ROW_COUNT();`, hex.EncodeToString(sum[:]), addr)); n != "1" {
		t.Fatalf("store the admin's sign-in link: %q rows, want 1", n)
	}

	return baseURL + "/auth/magic?token=" + token
}

// TestWalkApp walks the signed-in app and the admin pages in every variant:
// SMOKE_WALK=1 for all six, one otherwise.
func TestWalkApp(t *testing.T) {
	discover(t)
	t.Cleanup(func() { walkAReport(t) })

	// One sign-in, and its session is shared by every variant.
	session := walkAAdminSession(t)

	if session != "" {
		// Before this walk adds rows of its own. In a whole-suite run earlier
		// tests have already added theirs.
		walkAAdmin(t, walkAViews()[0], session, "before")
	}

	t.Run("variants", func(t *testing.T) {
		for _, v := range walkAViews() {
			t.Run(v.String(), func(t *testing.T) {
				t.Parallel()
				t.Run("free", func(t *testing.T) { walkAFree(t, v) })
				t.Run("pro", func(t *testing.T) { walkAPro(t, v) })
				t.Run("team", func(t *testing.T) { walkATeam(t, v) })

				if session != "" {
					t.Run("admin", func(t *testing.T) { walkAAdmin(t, v, session, "filled") })
				}
			})
		}
	})
}
