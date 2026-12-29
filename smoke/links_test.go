package smoke

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"testing"
)

type link struct {
	Href, Text, Rel, Target string
}

// links are the anchors of the page as the browser built it.
func (p *tab) links() []link {
	p.t.Helper()

	raw := p.str(`JSON.stringify([...document.querySelectorAll("a[href]")].map(a => ({Href: a.getAttribute("href"), Text: a.textContent.replace(/\s+/g, " ").trim().slice(0, 60), Rel: a.rel, Target: a.target})))`)

	var out []link
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		fatalf(p.t, "read the links of %s: %v", p.location(), err)
	}

	return out
}

// addsOurServer reports whether a link is one of the two install links with a
// scheme of their app's own, Cursor's or VS Code's, carrying this site's /mcp.
func addsOurServer(href string) bool {
	var config []byte

	if rest, ok := strings.CutPrefix(href, "cursor://anysphere.cursor-deeplink/mcp/install?name=opensi&config="); ok {
		raw, err := url.QueryUnescape(rest)
		if err != nil {
			return false
		}

		if config, err = base64.StdEncoding.DecodeString(raw); err != nil {
			return false
		}
	} else if rest, ok := strings.CutPrefix(href, "vscode:mcp/install?"); ok {
		raw, err := url.PathUnescape(rest)
		if err != nil {
			return false
		}

		config = []byte(raw)
	}

	var server struct {
		URL string `json:"url"`
	}

	return json.Unmarshal(config, &server) == nil && server.URL == baseURL+"/mcp"
}

// TestEveryLinkOnEveryPageResolves reads every <a> of every page, signed out
// and signed in, and asks the server for each destination. Links that leave
// the site are checked for shape and never followed.
func TestEveryLinkOnEveryPageResolves(t *testing.T) {
	s := discover(t)

	public := []string{
		"/", "/status/" + s.slug, "/status/" + s.slug + "/" + s.model, "/is-" + s.slug + "-down", "/tools", "/tools/" + s.category,
		"/incidents", "/incidents/" + s.incident, "/compare/" + s.slug + "-vs-" + s.other, "/fastest-llm-api", "/drift",
		"/reports/" + s.month, "/methodology", "/how-uptime-is-counted", "/pricing", "/about", "/privacy", "/terms", "/docs/api", "/signin", "/alerts",
		"/status/no-such-service", "/newsletter/confirm?token=nope",
	}

	type found struct {
		on   string
		text string
	}

	internal := map[string]found{}
	fragments := map[string]found{} // "/path#id"
	external := map[string]found{}

	collect := func(p *tab, path string) {
		t.Helper()

		for _, l := range p.links() {
			at := found{on: path, text: l.Text}

			switch {
			case strings.HasPrefix(l.Href, "#"):
				fragments[strings.SplitN(path, "?", 2)[0]+l.Href] = at
			case strings.HasPrefix(l.Href, "/"):
				u, frag, _ := strings.Cut(l.Href, "#")
				internal[u] = at

				if frag != "" {
					fragments[l.Href] = at
				}
			case strings.HasPrefix(l.Href, baseURL):
				internal[strings.TrimPrefix(l.Href, baseURL)] = at
			case strings.HasPrefix(l.Href, "https://"), strings.HasPrefix(l.Href, "mailto:"):
				external[l.Href] = at

				if strings.HasPrefix(l.Href, "https://") && !strings.Contains(l.Rel, "noopener") {
					failf(t, "%s: the link %q to %s leaves the site without rel=noopener", path, l.Text, l.Href)
				}
			case (path == "/" || path == "/ signed in") && addsOurServer(l.Href):
				// The list of apps on the home page opens Cursor and VS Code
				// by the links their makers document.
			default:
				failf(t, "%s: the link %q has the href %q, which is neither a page of this site nor an https address", path, l.Text, l.Href)
			}
		}
	}

	p := open(t)

	for _, path := range public {
		p.goTo(path)
		collect(p, path)
	}

	p.clean("public pages", "HTTP 404")

	// The embed widget is a page of its own, without the layout.
	p.goTo("/embed/" + s.slug)

	if ls := p.links(); len(ls) != 1 || ls[0].Href != baseURL+"/status/"+s.slug || ls[0].Target != "_blank" || !strings.Contains(ls[0].Rel, "noopener") {
		failf(t, "/embed/%s: its links are %+v, want one to the status page, opening a new tab with rel=noopener", s.slug, ls)
	}

	// Signed in, with an alert, so the dashboard has rows.
	if adminEmail != "" {
		// The admin sign-in belongs to TestAdmin: one address gets three links per window.
		t.Log("the admin page's links are covered by TestAdmin")
	}

	p.signIn(email("links"))

	// A team's checks are part of My services where the server has it.
	checks := "/app/checks"
	if sitesOn {
		checks = "/app/services"
	}

	for _, page := range []string{"/app", "/app/alerts", "/app/channels", "/app/history", checks, "/app/keys", "/app/billing", "/app/settings", "/app/settings?tab=team", "/app/settings?tab=activity"} {
		p.goTo(page)
		collect(p, page)
	}

	p.goTo("/")
	collect(p, "/ signed in")

	cookie := sessionCookie + "=" + p.cookies()[sessionCookie]

	// --- every destination on the site answers ---
	paths := make([]string, 0, len(internal))
	for u := range internal {
		paths = append(paths, u)
	}

	sort.Strings(paths)

	bodies := map[string]string{}

	for _, u := range paths {
		at := internal[u]
		headers := map[string]string{}

		if strings.HasPrefix(u, "/app") || strings.HasPrefix(u, "/admin") {
			headers["Cookie"] = cookie
		}

		a := call(t, "GET", u, nil, headers)
		for hops := 0; a.Status >= 300 && a.Status < 400 && hops < 3; hops++ {
			a = call(t, "GET", a.Location, nil, headers)
		}

		switch {
		case u == "/auth/google" && sitesOn:
			// MODE=dev offers Google in the box on the home page, and this
			// server has no Google to send anybody to.
		case strings.HasPrefix(u, "/app/billing/checkout"):
			// Billing is unconfigured here; TestCheckoutWithBillingUnconfigured covers the answer.
			if a.Status != 400 && a.Status != 200 {
				failf(t, "link %q on %s -> %s: HTTP %d", at.text, at.on, u, a.Status)
			}
		case a.Status != 200:
			failf(t, "link %q on %s -> %s: HTTP %d, want 200", at.text, at.on, u, a.Status)
		}

		bodies[u] = a.Body
	}

	// --- every fragment has something to land on ---
	for f, at := range fragments {
		path, id, _ := strings.Cut(f, "#")
		path = strings.TrimSuffix(path, " signed in")

		body, ok := bodies[path]
		if !ok {
			headers := map[string]string{}
			if strings.HasPrefix(path, "/app") || strings.HasPrefix(path, "/admin") {
				headers["Cookie"] = cookie
			}

			body = call(t, "GET", path, nil, headers).Body
			bodies[path] = body
		}

		if id != "" && !regexp.MustCompile(`id="`+regexp.QuoteMeta(id)+`"`).MatchString(body) {
			failf(t, "link %q on %s -> %s: the page %s has no element with id=%q", at.text, at.on, f, path, id)
		}
	}

	// --- what leaves the site is https, named, and not followed ---
	for href, at := range external {
		u, err := url.Parse(href)
		if err != nil || (u.Scheme == "https" && u.Host == "") {
			failf(t, "link %q on %s: %q is not a usable address", at.text, at.on, href)
		}
	}

	t.Logf("%d destinations on the site answered, %d fragments have targets, %d links leave the site (not followed)", len(paths), len(fragments), len(external))
}

// TestLinksLeadWhereTheySay clicks one link of every kind and checks the page
// it opens is the one it named.
func TestLinksLeadWhereTheySay(t *testing.T) {
	s := discover(t)
	p := open(t)

	// follow clicks the first link matching sel on path and returns its href.
	follow := func(path, what, sel, heading string) string {
		t.Helper()

		where := path + " " + what

		p.goTo(path)

		if !p.has(sel) {
			failf(t, "%s: no such link (%s)", where, sel)

			return ""
		}

		p.unfold(sel)

		href := p.str(`document.querySelector(` + q(sel) + `).getAttribute("href")`)
		label := p.text(sel)

		p.see(where, p.clickThrough(where, sel), 200, heading)

		// Some links are answered by a redirect: /reports goes to the newest
		// month, and the dashboard and /alerts, with nobody signed in, to the
		// sign-in page, which comes back to them.
		want, _, _ := strings.Cut(href, "#")
		got, _, _ := strings.Cut(p.location(), "#")
		signin, _, _ := strings.Cut(got, "?")

		switch {
		case want == "/reports" && strings.HasPrefix(got, "/reports/"),
			(want == "/app" || strings.HasPrefix(want, "/app/") || strings.HasPrefix(want, "/alerts")) && signin == "/signin":
		case got != want:
			failf(t, "%s (%q): landed on %s, want %s", where, firstLine(label), p.location(), href)
		}

		p.clean(where)

		return href
	}

	// Home.
	name := func(sel string) string { return p.str(`document.querySelector(` + q(sel) + `).textContent.trim()`) }

	p.goTo("/")
	card := name(`#watched a[href^="/status/"] b`)
	follow("/", "provider card", `#watched a[href^="/status/"]`, card)
	follow("/", "link All Super Intelligence services", `#watched a[href="/tools"]`, "Every Super Intelligence service")
	follow("/", "How we measure", `#what a[href="/methodology"]`, "")
	follow("/", "Sign in", `header a[href="/signin"]`, "Sign in")

	// What is wrong now, when something is.
	p.goTo("/")

	if p.has("#now a") {
		follow("/", "the line of now", "#now a", "")
	}

	follow("/tools", "popular check", `nav[aria-label="Footer, popular checks"] a`, "")
	follow("/incidents", "Report a problem", `main a[href="/report?q="]`, "Report a problem")
	follow("/fastest-llm-api", "ranked row", `#live ol a[href^="/status/"]`, "")
	follow("/fastest-llm-api", "provider card", `#measured a[href^="/status/"]`, "")

	// Status page.
	st := "/status/" + s.slug
	follow(st, "breadcrumb", `nav[aria-label="Breadcrumb"] a`, "")
	follow(st, "button Alert me", `main a.btn[href^="/alerts?service="]`, "Set up alerts")
	follow(st, "model row", `table a[href^="`+st+`/"]`, "")
	follow(st, "link Is it down right now", `a[href="/is-`+s.slug+`-down"]`, "down right now?")
	follow(st, "link to a related service", `.svc-page .wall-of a[href^="/status/"]`, "")
	follow(st, "link to a comparison", `main .ways a[href^="/compare/`+s.slug+`-vs-"]`, " vs ")
	follow(st, "link Latest reliability report", `main a[href^="/reports/"]`, monthName(s.month))

	p.goTo(st)

	if p.has(`a[href="#failed-checks"]`) {
		if !p.has(`#failed-checks`) {
			failf(t, "%s: \"See the failed checks\" points at #failed-checks, which is not on the page", st)
		} else {
			// The checks are folded until somebody wants them, and who follows
			// the link does.
			p.click(st+" link See the latest failed checks", `a[href="#failed-checks"]`)
			p.until(st+" link See the latest failed checks: they show", `location.hash === "#failed-checks" && document.querySelector("#failures table").checkVisibility()`)
			p.goTo(st)
		}
	}

	if off := p.str(`(document.querySelector('main a.btn2[rel~="nofollow"]') || {href: ""}).href`); off != "" && !strings.HasPrefix(off, "https://") {
		failf(t, "%s: the official status page link is %q, want an https address", st, off)
	}

	// Model page.
	mp := st + "/" + s.model
	follow(mp, "breadcrumb to the service", `nav[aria-label="Breadcrumb"] a[href="`+st+`"]`, "")

	// Is-it-down page.
	down := "/is-" + s.slug + "-down"
	follow(down, "link Turn on alerts", `main ol a[href^="/alerts?service="]`, "Set up alerts")
	follow(down, "link Full status and history", `main a[href="`+st+`"]`, "")
	follow(down, "chip Is another service down", `main a.tab[href^="/is-"]`, "down right now?")
	follow(down, "link All Super Intelligence services", `main a[href="/tools"]`, "Every Super Intelligence service")

	// Incidents.
	inc := follow("/incidents", "incident row", `main a[href^="/incidents/"]`, "")

	p.goTo("/incidents")

	if st := p.clickThrough("/incidents link Subscribe by RSS", `main a[href="/rss/incidents.xml"]`); st != 200 || p.location() != "/rss/incidents.xml" {
		failf(t, "/incidents link Subscribe by RSS: HTTP %d at %s, want the feed", st, p.location())
	}

	p.clean("/incidents link Subscribe by RSS")

	if inc != "" {
		follow(inc, "breadcrumb", `nav[aria-label="Breadcrumb"] a`, "")
		follow(inc, "button to the service status", `main aside a[href^="/status/"]`, "")
		follow(inc, "link Get an alert next time", `main a[href^="/alerts?service="]`, "Set up alerts")
	}

	// Comparison.
	cmp := "/compare/" + s.slug + "-vs-" + s.other
	follow(cmp, "side heading", `main a[href="/status/`+s.other+`"]`, "")
	follow(cmp, "link Is A down", `main a[href="/is-`+s.slug+`-down"]`, "down right now?")
	follow(cmp, "link fastest", `main a[href="/fastest-llm-api"]`, "Fastest LLM API")
	follow(cmp, "link methodology", `main a[href="/methodology"]`, "")

	// Speed, drift, reports, docs.
	follow("/fastest-llm-api", "ranking row", `#live a[href^="/status/"]`, "")
	follow("/drift", "model row", `main a[href^="/status/"]`, "")
	follow("/drift", "link pricing", `main a[href="/pricing"]`, "Pricing")
	follow("/reports/"+s.month, "service row", `main table a[href^="/status/"]`, "")

	// The month's incidents as a file.
	if file := get(t, "/reports/"+s.month+".csv"); file.Status != 200 || !strings.HasPrefix(file.Body, "service,title,start,end,minutes,") {
		t.Errorf("/reports/%s.csv answered %d: %.200s", s.month, file.Status, file.Body)
	}

	// The other months are linked once there is a second one.
	p.goTo("/reports/" + s.month)

	if p.num(`document.querySelectorAll('main .tab[href^="/reports/"]').length`) > 0 {
		// The heading is that of the month the first link names.
		follow("/reports/"+s.month, "month link", `main .tab[href^="/reports/"]`, p.text(`main .tab[href^="/reports/"]`))
	}

	follow("/docs/api", "link to the dashboard for a key", `main a[href="/app/keys"]`, "Sign in")
	follow("/about", "link methodology", `main a[href="/methodology"]`, "")
	follow("/privacy", "link to the dashboard", `main a[href="/app"]`, "Sign in")

	p.goTo("/docs/api")

	if st := p.clickThrough("/docs/api link OpenAPI", `main a[href="/api/v1/openapi.json"]`); st != 200 || p.location() != "/api/v1/openapi.json" {
		failf(t, "/docs/api link OpenAPI: HTTP %d at %s", st, p.location())
	}

	p.clean("/docs/api link OpenAPI")
}
