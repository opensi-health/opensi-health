package smoke

// Every page a signed-out visitor can open, at every width and colour scheme.

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type walkVPage struct {
	path   string
	status int
}

// walkVFamily groups a sitemap path with the others one template serves.
func walkVFamily(path string) string {
	if strings.HasPrefix(path, "/is-") {
		return "/is-*-down"
	}

	path, _, _ = strings.Cut(path, "?")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 1 {
		return path
	}

	if parts[0] == "status" && len(parts) == 3 {
		return "/status/*/*"
	}

	return "/" + parts[0] + "/*"
}

// walkVPages is one page of every family in the sitemap (every guide and use
// case, whose words differ), and the pages the sitemap leaves out.
func walkVPages(t *testing.T) []walkVPage {
	t.Helper()

	s := discover(t)
	seen := map[string]bool{}

	var out []walkVPage

	add := func(status int, paths ...string) {
		for _, p := range paths {
			if !seen[p] {
				seen[p], seen[walkVFamily(p)] = true, true
				out = append(out, walkVPage{p, status})
			}
		}
	}

	add(200, "/", "/status/"+s.slug, "/status/"+s.slug+"/"+s.model, "/is-"+s.slug+"-down", "/tools", "/tools/"+s.category,
		"/incidents", "/incidents/"+s.incident, "/compare/"+s.slug+"-vs-"+s.other, "/reports/"+s.month,
		"/is-chatgpt-down", "/weekly", "/tools?q=zzznothing", "/tools?suggested=1", "/contribute", "/contribute?sent=1",
		"/contact", "/contact?about=custom", "/report-an-issue", "/report-an-issue?about=website&name=Acme", "/report-an-issue?about=security",
		"/report?q=open", "/report?q=zzznothing", "/embed/"+s.slug, "/signin", "/signin?next=%2Fapp%2Falerts",
		// The other ways in. The last two are where a form posts, opened.
		"/signin/link", "/signin/forgot", "/signup", "/signin/password", "/signin/passkey",
		"/waitlist?feature=plan_pro", "/waitlist?feature=plan_team", "/waitlist?feature=alerts&service="+s.slug, "/status/"+s.slug+"/owner",
		// The hubs, the refund policy and the addresses people type for a
		// part of the account: the sitemap need not list them.
		"/status", "/outages", "/uptime", "/latency", "/errors", "/alternatives", "/compare", "/refund", "/alerts", "/account",
		// Alerts set up without an account, and the example shown there.
		"/start", "/alerts/example?service="+s.slug)

	// The page of an agent's claim link, where no agent has an account and
	// none can open one.
	add(404, "/claim")

	for _, m := range regexp.MustCompile(`<loc>([^<]+)</loc>`).FindAllStringSubmatch(get(t, "/sitemap.xml").Body, -1) {
		path := strings.TrimPrefix(m[1], baseURL)
		if path == "" {
			path = "/"
		}

		if strings.HasPrefix(path, "/guides/") || strings.HasPrefix(path, "/use-cases/") {
			add(200, path)
		} else if !seen[walkVFamily(path)] {
			add(200, path)
		}
	}

	// A sign-in link that does not work (expired and used ones get the same
	// page), and the confirm page opened with no link behind it, say so.
	add(400, "/auth/magic?token=walk", "/auth/magic/confirm")
	// So does the link that moves the alert email.
	add(400, "/alert-email?token=walk", "/alert-email/confirm")
	add(404, "/walk-no-such-page", "/status/walk-no-such", "/incidents/999999999", "/waitlist?feature=walk", "/waitlist/leave?token=walk",
		"/newsletter/confirm?token=walk", "/newsletter/unsubscribe?token=walk", "/owner/stop?token=walk", "/alert-email/stop?token=walk",
		// A link that manages nothing, and Slack's approval without its keys.
		"/alerts/manage?token=walk", "/connect/slack", "/connect/slack/callback")

	return out
}

// walkVRoutes reads the GET routes from the source: the literal ones, and
// those registered from a table (hubs, how-tos, page families, the static
// pages, the account's aliases). A registration of any other shape fails the
// test, so that a new one cannot go unwalked. families are those whose pages
// exist only where there is data.
func walkVRoutes(t *testing.T) (routes []string, families map[string]bool) {
	t.Helper()

	read := func(path string) string {
		b, err := os.ReadFile(filepath.Join("..", "internal", filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}

		return string(b)
	}

	all := func(src, pattern string) []string {
		var out []string
		for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(src, -1) {
			out = append(out, m[1])
		}

		if len(out) == 0 {
			t.Fatalf("nothing in the source matches %q: the route tables moved", pattern)
		}

		return out
	}

	// Registrations whose path is not a string literal, and where each one's
	// paths are read from below. sec.Path is the signed-in app's sections.
	known := map[string]bool{
		"h.Path": true, "k.Path": true, `k.Path+"/{slug}"`: true, "f.Pattern": true, `"/"+s`: true, "path": true,
		"magicPath": true, "confirmPath": true, "alertEmailPath": true, "alertEmailConfirmPath": true,
		// The page where operators write, and the way off a waitlist.
		"writePath": true, "leavePath": true,
		// The signed-in app's and the operator's pages, and GitHub's redirects.
		"githubPath": true, "githubCallback": true, "githubManage": true, "agentsPath": true, "freeProPath": true, "offersPath": true, "passkeysPath": true, `passkeysPath+"/new"`: true, "alertStopPath": true, "sec.Path": true, `servicesPath+"/{id}"`: true, `AIPath+"/{app}"`: true, `resourceMeta+mcpPath`: true, "authorizePath": true, "consentPath": true, "startPath": true, "statePath": true, "tellPath": true, `"/"+w.IndexNowKey+".txt"`: true,
	}

	for _, dir := range []string{"web", "account"} {
		files, err := filepath.Glob(filepath.Join("..", "internal", dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no source in internal/%s: %v", dir, err)
		}

		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}

			src := read(dir + "/" + filepath.Base(f))

			// A path named by a constant in the same file reads as that path.
			consts := map[string]string{}
			for _, m := range regexp.MustCompile(`(?m)^\s*(?:const\s+)?(\w+)\s*=\s*"(/[^"]*)"`).FindAllStringSubmatch(src, -1) {
				consts[m[1]] = m[2]
			}

			for _, m := range regexp.MustCompile(`app\.GET\(([^,\n]+),`).FindAllStringSubmatch(src, -1) {
				arg := m[1]

				switch lit := regexp.MustCompile(`^"([^"]*)"$`).FindStringSubmatch(arg); {
				case lit != nil:
					routes = append(routes, lit[1])
				case consts[arg] != "" && !known[arg]:
					routes = append(routes, consts[arg])
				case !known[arg] && !strings.HasPrefix(arg, `"/{path:`):
					t.Errorf("internal/%s/%s registers GET %s, which the walk does not know how to read", dir, filepath.Base(f), arg)
				}
			}
		}
	}

	families = map[string]bool{}
	for _, p := range all(read("web/seo_pages.go"), `\{"[a-z-]+", "(/[^"]+)", \(\*Web\)`) {
		families[p] = true
		routes = append(routes, p)
	}

	for _, p := range all(read("web/guides.go"), `Path: "(/[a-z-]+)", Name:`) {
		routes = append(routes, p, p+"/{slug}")
	}

	for _, p := range all(read("web/aiapps.go"), `AIPath = "(/[a-z]+)"`) {
		routes = append(routes, p+"/{app}")
	}

	routes = append(routes, all(read("web/hubs.go"), `\{"(/[a-z-]+)", "`)...)

	for _, list := range all(read("web/web.go"), `range \[\]string\{([^}]*)\} \{\s*app\.GET\("/"\+s`) {
		for _, m := range all(list, `"([a-z]+)"`) {
			routes = append(routes, "/"+m)
		}
	}

	routes = append(routes, all(read("account/handlers.go"), `"(/[a-z]+)":\s+"/app`)...)

	for _, c := range []string{"magicPath", "confirmPath", "alertEmailPath", "alertEmailConfirmPath", "alertStopPath"} {
		src := read("account/handlers.go") + read("account/auth.go") + read("account/profile.go") + read("account/alertstop.go")
		routes = append(routes, all(src, c+`\s*=\s*"([^"]+)"`)[0])
	}

	for _, p := range all(read("account/write.go"), `leavePath = waitlistPath \+ "(/[^"]+)"`) {
		routes = append(routes, "/waitlist"+p)
	}

	sort.Strings(routes)

	return routes, families
}

// TestWalkVisitorRoutes: every GET route registered in the source has a page
// in the walk, or is named here as not a visitor's page.
func TestWalkVisitorRoutes(t *testing.T) {
	need(t)

	// Not pages, the signed-in app and the operator's, and redirects.
	skip := regexp.MustCompile(`^/(static|badge|og|rss|app|admin|auth/google|auth/github|\.well-known|oauth)(/|$)|\.(xml|txt|csv|svg|png|ico)$|^/\{path`)
	// Walked by a task, or a redirect the walk lands on.
	other := map[string]bool{
		// Not a page: the challenge passkey.js asks for.
		"/signin/passkey/ask": true,
		"/reports":            true, "/use-cases": true, "/report": true, "/newsletter/confirm": true, "/newsletter/unsubscribe": true,
		// Only where SITES_PRIVATE is on, which it is not here.
		"/watch": true, "/watch/state": true,
		// Only where SITES_PUBLIC is on, which it is not here.
		"/add": true, "/add/{host}": true, "/bot": true, "/site/{host}": true, "/site/{host}/owner": true, "/suggest": true, "/track": true,
		// Only where DODO_PRODUCT_SPONSOR is set, and with an order. The tests of
		// internal/account open them.
		"/sponsor": true, "/sponsor/order": true, "/sponsor/pay": true, "/sponsor/logo/{file}": true}

	pages := walkVPages(t)
	routes, families := walkVRoutes(t)

	for _, r := range routes {
		if skip.MatchString(r) || other[r] {
			continue
		}

		re := regexp.MustCompile("^" + regexp.MustCompile(`\\\{[^}]*\\\}`).ReplaceAllString(regexp.QuoteMeta(r), `[^/?]+`) + `(\?.*)?$`)
		found := false

		for _, pg := range pages {
			found = found || re.MatchString(pg.path)
		}

		switch {
		case found:
		case families[r]:
			// The sitemap lists a family's pages; with none, there is no page.
			walkVNotCovered(t, "no page of "+r+" exists on the sample data")
		default:
			t.Errorf("GET %s is registered and the visitor walk opens no page of it", r)
		}
	}

	walkVNotCovered(t, "/refund as it reads while paid plans are sold")
}

// TestWalkVisitorPages loads every visitor page in each variant.
func TestWalkVisitorPages(t *testing.T) {
	pages := walkVPages(t)
	variants := walkVVariants()

	if !walkVFull() {
		variants = []walkVVariant{{390, 844, true}}
	}

	t.Cleanup(func() { walkVWrite(t) })

	for _, v := range variants {
		t.Run(v.tag(), func(t *testing.T) {
			t.Parallel()

			var p *tab

			for i, pg := range pages {
				// A tab lives for minutes, not for the whole walk.
				if i%12 == 0 {
					p = walkVOpen(t, v)
				}

				status := p.goTo(pg.path)
				if status != pg.status {
					failf(t, "%s at %s: HTTP %d, want %d", pg.path, v.tag(), status, pg.status)
				}

				// What the script asks for is JSON, with nothing to look at.
				if strings.HasPrefix(pg.path, "/alerts/example") {
					if !strings.Contains(p.body(), `"title"`) {
						failf(t, "%s at %s: no alert in %q", pg.path, v.tag(), p.body())
					}

					continue
				}

				if p.h1() == "" && !strings.HasPrefix(pg.path, "/embed/") {
					failf(t, "%s at %s: no <h1>", pg.path, v.tag())
				}

				path, _ := url.PathUnescape(pg.path)
				walkVLook(t, p, v, path)

				allow := []string{}
				if pg.status >= 400 {
					allow = append(allow, "HTTP "+strconv.Itoa(pg.status))
				}

				p.clean(pg.path+" at "+v.tag(), allow...)
			}
		})
	}
}
