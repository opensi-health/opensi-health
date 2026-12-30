package web

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
)

// menuLinks are the addresses a piece of a page leads to, in their order.
func menuLinks(html string) []string {
	var got []string

	for _, m := range regexp.MustCompile(`<a [^>]*href="([^"]*)"`).FindAllStringSubmatch(html, -1) {
		got = append(got, m[1])
	}

	return got
}

// piece is what one of the templates of the signed-in shell writes for a page.
func piece(t *testing.T, w *Web, name string, p *Page) string {
	t.Helper()

	var b bytes.Buffer
	if err := w.sets["app_message"].ExecuteTemplate(&b, name, p); err != nil {
		t.Fatal(err)
	}

	return b.String()
}

// An admin has two menus, one for their own pages and one for those of
// /admin, and a switch between them. Each page shows the menu it belongs to.
func TestAnAdminSwitchesBetweenTwoMenus(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	admin := Viewer{SignedIn: true, Admin: true, Email: "a@example.com", Team: "a@example.com", Services: true}
	all := []string{"admin", "admin-issues", "admin-waitlist", "admin-sites", "admin-owners", "admin-write", "admin-digest",
		"admin-usage", "admin-free-pro", "admin-offers", "admin-spend", "admin-config", "admin-audit", "admin-agents", "admin-storage"}

	for _, section := range adminSections {
		if section != "admin-sponsors" && !slices.Contains(all, section) {
			t.Errorf("%s is a page of /admin that this test doesn't know", section)
		}
	}

	for _, section := range append(all, "admin-none") {
		p := &Page{Viewer: admin, Section: section, Issues: true, Sites: true, AgentSignup: true, HasUsage: true, HasStorage: true}
		side, bar := piece(t, w, "sidebar", p), piece(t, w, "shell-bar", p)

		mustHave(t, section, side, `<a href="/app">User</a><a href="/admin" aria-current="true">Admin</a>`, `action="/signout"`)
		mustLack(t, section, side, `href="/app/`, `class="ws"`, "/docs/api", "/contact")
		mustLack(t, section, bar, `href="/app`)

		want := 1
		if section == "admin-none" {
			want = 0
		}

		if n := strings.Count(side, `aria-current="page"`); n != want {
			t.Errorf("%s: %d current links in the menu, want %d", section, n, want)
		}

		// The bar marks the page's own place, or More when it has none there.
		if n := strings.Count(bar, "aria-current") + strings.Count(bar, `class="on"`); n != 1 {
			t.Errorf("%s: %d places marked in the bar, want 1:\n%s", section, n, bar)
		}
	}

	for _, section := range []string{"overview", "alerts", "channels", "history", "services", "keys", "billing", "settings", "none"} {
		p := &Page{Viewer: admin, Section: section, Issues: true, Sites: true, HasUsage: true}
		side, bar := piece(t, w, "sidebar", p), piece(t, w, "shell-bar", p)

		mustHave(t, section, side, `<a href="/app" aria-current="true">User</a><a href="/admin">Admin</a>`, `class="ws"`)
		mustLack(t, section, side, `href="/admin/`)
		mustLack(t, section, bar, `href="/admin`)
	}

	// What is used every day comes first, and the bar leads to it.
	p := &Page{Viewer: admin, Section: "admin", Issues: true, Sites: true}
	if got := menuLinks(piece(t, w, "sidebar", p)); !slices.Equal(got, []string{"/admin", "#", "/app", "/admin",
		"/admin", "/admin/issues", "/admin/waitlist", "/admin/sites", "/admin/owners",
		"/admin/write", "/admin/digest", "/admin/free-pro", "/admin/offers",
		"/admin/spend", "/admin/config", "/admin/audit", "/"}) {
		t.Errorf("the admin's menu leads to %v", got)
	}

	if got := menuLinks(piece(t, w, "shell-bar", p)); !slices.Equal(got, []string{"/admin", "/admin/issues", "/admin/waitlist", "/admin/sites", "#menu"}) {
		t.Errorf("the admin's bar leads to %v", got)
	}

	// With the messages and the websites off, neither leads to them.
	p.Issues, p.Sites = false, false
	if got := menuLinks(piece(t, w, "shell-bar", p)); !slices.Equal(got, []string{"/admin", "/admin/write", "/admin/waitlist", "/admin/spend", "#menu"}) {
		t.Errorf("with both off the admin's bar leads to %v", got)
	}

	mustLack(t, "with both off the menu", piece(t, w, "sidebar", p), "/admin/issues", "/admin/sites")
}

// Whoever is not an admin sees no sign that there is another side, on no page
// and whatever its section says.
func TestOnlyAnAdminSeesTheSwitch(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	who := Viewer{SignedIn: true, Email: "ann@example.com", Team: "ann@example.com"}
	w.Viewer = func(*gofr.Context) Viewer { return who }

	show := func(url, section string) string {
		return do(t, func(ctx *gofr.Context) (any, error) {
			return w.Page(ctx, "app_message", map[string]any{"Section": section, "Heading": "Hello"})
		}, in{url: url}).body
	}

	for _, url := range []string{"/app", "/admin", "/admin/write"} {
		for _, section := range []string{"overview", "settings", "", "admin"} {
			body := show(url, section)
			mustHave(t, url, body, `class="side"`, `<nav class="bbar" aria-label="Dashboard, phone">`)
			mustLack(t, url+" "+section, body, `href="/admin`, "User</a>", "Admin", "sides")
		}
	}

	// The same pages for an admin: the switch is in the menu and in the top
	// bar of a phone, and works with no script, as two plain links.
	who.Admin = true

	for url, on := range map[string]string{"/app": "User", "/app/settings": "User", "/admin": "Admin", "/admin/write": "Admin"} {
		body := show(url, "")
		if n := strings.Count(body, ` aria-current="true">`+on+`</a>`); n != 2 {
			t.Errorf("%s shows the %s side %d times, want it in the menu and in the top bar", url, on, n)
		}
	}
}
