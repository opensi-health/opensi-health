package smoke

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// bug reports behaviour that looks wrong in the product. The assertion stays
// as the correct behaviour; the prefix is what the report is collected from.
func bug(t *testing.T, format string, args ...any) {
	t.Helper()
	failf(t, "PRODUCT BUG: "+format, args...)
}

// TestHeaderAndFooterNavigation clicks every link of the header and the
// footer and checks where it leads.
func TestHeaderAndFooterNavigation(t *testing.T) {
	discover(t)
	p := open(t)

	p.goTo("/about")

	// The menus are exactly the ones this test clicks: a new item fails here
	// until it is given a destination to check.
	// The rest is under "More", which TestMoreHoldsTheRest opens.
	if got, want := p.str(`[...document.querySelectorAll('nav[aria-label="Main"] a')].filter(a => a.offsetParent !== null && !a.closest("details:not([open])")).map(a => a.textContent.trim()).join("|")`),
		"Services|Incidents|Error help|Pricing"; got != want {
		failf(t, "header: the main menu is %q, want %q", got, want)
	}

	// "Get alerts" is the header's one filled button, shown once; it is
	// clicked below.
	if got := p.str(`[...document.querySelectorAll('header a[data-alerts]')].filter(a => a.offsetParent !== null).map(a => a.getAttribute("href")).join("|")`); got != "/alerts" {
		failf(t, "header: Get alerts leads to %q, want one button to /alerts", got)
	}

	// GitHub's mark stands before "Sign in" where the row has room for it; on a
	// narrower screen the same link is a line of the "More" menu. Nothing of the
	// header is cut off or pushed out at the widths where it changes.
	for _, width := range []int64{320, 390, 768, 800, 899, 900, 1024, 1060, 1239, 1240, 1280, 1440} {
		where := fmt.Sprintf("header at %dpx", width)
		resize(p, width)

		if got := p.is(`document.querySelector('header .source[aria-label="Source on GitHub"]').offsetParent !== null`); got != (width >= 900) {
			failf(t, "%s: GitHub's mark is shown: %v, want %v", where, got, width >= 900)
		}

		if over := p.str(`(row => { const b = row.getBoundingClientRect(); return [...row.children].filter(e => e.offsetParent).filter(e => { const r = e.getBoundingClientRect(); return r.left < b.left - 9 || r.right > b.right + 1; }).map(e => e.className).join(" "); })(document.querySelector("header.top > div"))`); over != "" {
			failf(t, "%s: %s stands outside the row", where, over)
		}
	}

	resize(p, 1280)

	// The footer's lists, and the small print on its last line.
	if got, want := p.str(`[...document.querySelectorAll('nav[aria-label^="Footer"] a, footer .foot-end a')].map(a => a.textContent.trim()).join("|")`),
		"Services|Incidents|Error help|Problem days|Monthly report|Who uses whom|Fastest API|Compare two|Model changes|Connect your AI|API|Guides|Weekly email|RSS|Pricing|About|How we measure|Contribute|Source on GitHub|Talk to us|Report an issue|"+
			"Is ChatGPT down?|Is Claude down?|Is Gemini down?|Is GitHub Copilot down?|Is Cursor down?|Privacy|Terms|Built with GoFr"; got != want {
		failf(t, "footer: the menu is %q, want %q", got, want)
	}

	header := []struct{ label, href, lands, heading string }{
		{"Services", "/tools", "/tools", "Every service we track"},
		{"Incidents", "/incidents", "/incidents", "Incidents we recorded"},
		{"Error help", "/down-or-me", "/down-or-me", "Is it down, a limit, or you?"},
		{"Pricing", "/pricing", "/pricing", "Pricing"},
	}

	for _, l := range header {
		where := "header link " + l.label
		sel := `nav[aria-label="Main"] a[href="` + l.href + `"]`

		p.see(where, p.clickThrough(where, sel), 200, l.heading)
		p.shot(where)

		if loc := p.location(); loc != l.lands {
			failf(t, "%s: landed on %s, want %s", where, loc, l.lands)
		}

		if cur := p.str(`document.querySelector('nav[aria-label="Main"] a[aria-current="page"]').textContent.trim()`); cur != l.label {
			failf(t, "%s: the menu marks %q as the current page, want %q", where, cur, l.label)
		}

		p.clean(where)
	}

	// "Talk to us" is a line of the "More" menu at every width.
	p.goTo("/about")
	p.click("header More", `header details.more summary`)
	p.see("header link Talk to us", p.clickThrough("header link Talk to us", `nav[aria-label="Main"] a[href="/contact"]`), 200, "Talk to us")

	if cur := p.str(`document.querySelector('nav[aria-label="Main"] a[aria-current="page"]').textContent.trim()`); cur != "Talk to us" {
		failf(t, "header link Talk to us: the menu marks %q as the current page", cur)
	}

	p.clean("header link Talk to us")

	footer := []struct{ label, href, heading string }{
		{"How we measure", "/methodology", ""},
		{"API", "/docs/api", "Data API"},
		{"Guides", "/guides", "Guides"},
		{"Fastest API", "/fastest-llm-api", "Fastest LLM API"},
		{"Is ChatGPT down?", "/is-chatgpt-down", "Is ChatGPT down"},
		{"Problem days", "/problem-days", ""},
		{"Compare two", "/compare", "Compare two services"},
		{"Connect your AI", "/ai", "Which AI do you use?"},
		{"About", "/about", ""},
		{"Contribute", "/contribute", "Help us measure more"},
		{"Talk to us", "/contact", "Talk to us"},
		{"Report an issue", "/report-an-issue", "Report an issue"},
		{"Privacy", "/privacy", ""},
		{"Terms", "/terms", ""},
	}

	for _, l := range footer {
		where := "footer link " + l.label
		p.see(where, p.clickThrough(where, `footer :is(nav[aria-label^="Footer"], .foot-end) a[href="`+l.href+`"]`), 200, l.heading)
		p.shot(where)

		if loc := p.location(); loc != l.href {
			failf(t, "%s: landed on %s, want %s", where, loc, l.href)
		}

		p.clean(where)
	}

	// RSS opens the feed itself.
	if st := p.clickThrough("footer link RSS", `nav[aria-label^="Footer"] a[href="/rss/incidents.xml"]`); st != 200 || p.location() != "/rss/incidents.xml" {
		failf(t, "footer link RSS: HTTP %d at %s, want the feed", st, p.location())
	}

	p.clean("footer link RSS")

	// Weekly email leads to its form, on a page of its own; "Get alerts" to
	// the alerts of an account, which start with signing in.
	where := "footer link Weekly email"
	p.goTo("/about")
	p.see(where, p.clickThrough(where, `nav[aria-label^="Footer"] a[href="/weekly"]`), 200, "One email a week")

	if loc := p.location(); loc != "/weekly" {
		failf(t, "%s: landed on %s, want /weekly", where, loc)
	}

	p.until(where+": the newsletter form is in view",
		`(function(){ var r = document.querySelector('form[action="/newsletter"]').getBoundingClientRect(); return r.top >= 0 && r.bottom <= innerHeight; })()`)
	p.clean(where)

	where = "header button Get alerts"
	p.goTo("/about")
	p.see(where, p.clickThrough(where, `header a[data-alerts][href="/alerts"]`), 200, "Set up alerts")
	p.clean(where)

	// Sign in, and the logo.
	p.goTo("/about")
	p.see("header link Sign in", p.clickThrough("header link Sign in", `header a[href="/signin"]`), 200, "Sign in")
	// Sign-in stands on its own: no site header, its logo leads home.
	p.see("sign-in logo", p.clickThrough("sign-in logo", `.auth > a.brand[href="/"]`), 200, "See which AI services are down")
	p.see("header logo", p.clickThrough("header logo", `header a.brand[href="/"]`), 200, "See which AI services are down")
	p.clean("header")

	// The links that leave the site, the source and GoFr, are checked, not
	// followed.
	if got, want := p.str(`[...document.querySelectorAll('footer a[href^="http"]')].map(a => a.getAttribute("href") + " " + a.rel).join("|")`),
		"https://github.com/opensi-health/opensi-health noopener|https://github.com/opensi-health/opensi-health noopener|https://gofr.dev noopener"; got != want {
		failf(t, "footer links that leave the site: %q, want %q", got, want)
	}

	// The skip link points at the content.
	if !p.is(`document.querySelector('a[href="#main"]') && document.getElementById("main")`) {
		failf(t, "layout: the \"Skip to content\" link has no #main to go to")
	}
}

// TestLiveRegionsRefresh watches the "every 30s" refresh happen on every page
// that has one. The tab runs 30-second timers in 300 ms; the polling itself is
// the page's own. The tab is visible throughout, so the poll is not the one
// site.js skips for a hidden tab.
func TestLiveRegionsRefresh(t *testing.T) {
	s := discover(t)
	p := open(t, fastPoll())

	for _, path := range []string{
		"/", "/tools", "/status/" + s.slug, "/status/" + s.slug + "/" + s.model, "/is-" + s.slug + "-down",
		"/incidents", "/incidents/" + s.incident, "/fastest-llm-api", "/compare/" + s.slug + "-vs-" + s.other,
	} {
		where := path + " live region"

		p.goTo(path)

		got := p.str(`(function(){ var l = document.getElementById("live"); return [l.getAttribute("hx-get"), l.getAttribute("hx-trigger"), l.getAttribute("hx-select"), l.getAttribute("hx-swap")].join(" "); })()`)
		// An incident page refreshes while the incident is open and is a
		// fixed record once it is resolved.
		if strings.HasPrefix(path, "/incidents/") && strings.TrimSpace(got) == "" && strings.Contains(p.text("#live"), "Resolved") {
			p.clean(where)

			continue
		}

		// "live-refresh" is the second trigger: site.js fires it when a tab
		// the visitor had left comes back, after the timed poll was skipped
		// while the tab was hidden.
		if want := path + " every 30s, live-refresh #live outerHTML"; got != want {
			failf(t, "%s: its HTMX attributes are %q, want %q", where, got, want)

			continue
		}

		born := p.born()
		before := p.num(`document.getElementById("live").querySelectorAll("*").length`)

		p.requests()
		p.run(where, waitFor, chromedp.Evaluate[chromedp.Void](`document.getElementById("live").setAttribute("data-smoke", "old")`))
		p.until(where+": the region is replaced by a fresh copy", `document.getElementById("live") && !document.getElementById("live").hasAttribute("data-smoke")`)
		p.shot(where + " refreshed by its own poll")

		if p.born() != born {
			failf(t, "%s: the whole page reloaded; only #live should be swapped", where)
		}

		if after := p.num(`document.getElementById("live").querySelectorAll("*").length`); after < before/2 || after == 0 {
			failf(t, "%s: the refreshed region has %v elements, it had %v", where, after, before)
		}

		if got := p.str(`document.getElementById("live").getAttribute("hx-trigger")`); got != "every 30s, live-refresh" {
			failf(t, "%s: after a refresh the region no longer refreshes (hx-trigger=%q)", where, got)
		}

		polled := false

		for _, h := range p.requests() {
			if h.HTMX && h.Method == "GET" && strings.TrimPrefix(h.URL, baseURL) == path && h.Status == 200 {
				polled = true
			}
		}

		if !polled {
			failf(t, "%s: no HTMX GET %s answered 200", where, path)
		}

		p.clean(where)
	}
}

// TestOpenTabTakesNewVersion: a tab that was open when a new version went live
// does not get the new page's markup under the old styles. The old version is
// this page with another hash on its stylesheet.
func TestOpenTabTakesNewVersion(t *testing.T) {
	discover(t)

	const (
		sheet = `document.querySelector('link[rel="stylesheet"][href*="look.css"]')`
		older = `loadedFiles["/static/look.css"].v = "older"; ` + sheet + `.setAttribute("href", "/static/look.css?v=older")`
		fresh = sheet + ` && !` + sheet + `.getAttribute("href").endsWith("older")`
	)

	p := open(t, fastPoll())
	p.goTo("/")

	born := p.born()

	p.run("/ becomes an older version", waitFor, chromedp.Evaluate[chromedp.Void](older))
	p.until("/ after a release: the open tab loads the new version", `window.__smokeBorn && window.__smokeBorn !== `+q(born)+` && `+fresh)
	p.clean("/ after a release")

	// With an address typed the page stays, and only its styles are new.
	p.goTo("/")

	born = p.born()

	p.fill("/ your app's address", "#watch-url", "yourapp.example")
	p.run("/ becomes an older version, address typed", waitFor, chromedp.Evaluate[chromedp.Void](older))
	p.until("/ after a release, address typed: the styles are the new ones", fresh)

	if p.born() != born {
		failf(t, "/ after a release: the page loaded again under a visitor who was typing")
	}

	if got := p.str(`document.getElementById("watch-url").value`); got != "yourapp.example" {
		failf(t, "/ after a release: the typed address is %q, want it kept", got)
	}
}

// TestHomeSearch: the search box goes straight to a service it knows and to
// the directory otherwise.
func TestHomeSearch(t *testing.T) {
	discover(t)
	p := open(t)

	p.goTo("/")

	name := p.text("#watched .wall-of b")
	if name == "" {
		fatalf(t, "/: the page lists no service to search for")
	}

	box := p.homeSearch()

	p.fill("/ search", box, name)
	p.see("/ search for "+name, p.enter("/ search", box), 200, name)
	p.shot("home search lands on the service")

	if loc := p.location(); !strings.HasPrefix(loc, "/status/") {
		failf(t, "/ search for %q: landed on %s, want that service's status page", name, loc)
	}

	// Lower case, and an app's name for its provider's.
	p.goTo("/")
	p.fill("/ search", box, "claude")
	p.enter("/ search", box)

	if loc := p.location(); !strings.HasPrefix(loc, "/status/") {
		failf(t, "/ search for \"claude\": landed on %s with heading %q, want a status page", loc, p.h1())
	}

	p.goTo("/")
	p.fill("/ search", box, "no such service zz")
	p.see("/ search for an unknown name", p.enter("/ search", box), 200, "Every service we track")

	if loc := p.location(); !strings.HasPrefix(loc, "/tools?q=") {
		failf(t, "/ search for an unknown name: landed on %s, want the directory", loc)
	}

	p.clean("/ search")
}

// swap clicks an HTMX control and checks that only its target was replaced:
// the URL is pushed, the document is the same one, and the request was HTMX's.
func swap(t *testing.T, p *tab, where, sel, wantLoc, done string) {
	t.Helper()

	born := p.born()

	p.requests()
	p.click(where, sel)
	p.until(where+": the browser URL becomes "+wantLoc, `location.pathname + location.search === `+q(wantLoc))
	p.until(where, done)

	if p.born() != born {
		failf(t, "%s: the whole page reloaded; HTMX should swap the target only", where)
	}

	viaHTMX := false

	for _, h := range p.requests() {
		if h.HTMX && strings.TrimPrefix(h.URL, baseURL) == wantLoc && h.Status == 200 {
			viaHTMX = true
		}
	}

	if !viaHTMX {
		failf(t, "%s: no HTMX request for %s answered 200", where, wantLoc)
	}

	p.shot(where + " swapped in place")
}

// tilesPerPage is internal/web's perPage.
const tilesPerPage = 18

// pagerTotal reads how many a paged list holds from its pager, "1–18 of 24".
var pagerTotal = regexp.MustCompile(`\d+–\d+ of (\d+)<`)

// TestToolsDirectoryFilter: the category tabs, each a page of its own, and
// the filter of the whole list, which asks the server for nothing.
func TestToolsDirectoryFilter(t *testing.T) {
	discover(t)
	p := open(t)

	p.see("/tools", p.goTo("/tools"), 200, "Every service we track")

	// The rows of #live: on All every service, grouped, a long group folded to
	// its first eight; on a category page that category, a page at a time.
	count := `document.querySelectorAll("#directory #live a[data-service]").length`
	all := p.num(count)

	// A tile is one service: each names its own, and none is there twice.
	services := p.num(`new Set([...document.querySelectorAll("#directory #live a[data-service]")].map(a => a.dataset.service).filter(s => s && !s.includes(" "))).size`)
	if services != all || all == 0 {
		fatalf(t, "/tools: %v tiles hold %v services, want one service on each tile", all, services)
	}

	// At 1280 the categories are the side menu; the chips are for a narrower
	// screen (smoke/mobile_test.go walks the page there).
	chips := p.str(`[...document.querySelectorAll("#directory .side a")].map(a => a.getAttribute("href")).join(" ")`)
	hrefs := strings.Fields(chips)

	if len(hrefs) < 3 || hrefs[0] != "/tools" {
		fatalf(t, "/tools: the category chips are %q, want All plus at least two categories", chips)
	}

	total := 0.0

	for _, href := range hrefs[1:] {
		where := "/tools chip " + href
		label := p.str(`document.querySelector('#directory .side a[href="` + href + `"]').firstChild.textContent.trim()`)

		p.goTo("/tools")
		p.see(where, p.clickThrough(where, `#directory .side a[href="`+href+`"]`), 200, "")

		if got := p.str(`document.querySelector('#directory .side a[aria-current="page"]').getAttribute("href")`); got != href || p.location() != href {
			failf(t, "%s: landed on %s, with the tab of %s marked", where, p.location(), got)
		}

		n := p.num(count)
		if n == 0 || n > float64(tilesPerPage) {
			failf(t, "%s: shows %v services, want some and at most a page of %d", where, n, tilesPerPage)
		}

		// Every card left is of the chosen category. The cards are the
		// tiles of #live.
		direct := get(t, href)
		wantCards := float64(strings.Count(between(direct.Body, `id="live"`, `</section>`), `<a href="/status/`))

		if n != wantCards {
			failf(t, "%s: the list has %v services, the page loaded directly has %v", where, n, wantCards)
		}

		// How many the category holds: the pager says, or the one page
		// shows them all.
		inCat := n
		if m := pagerTotal.FindStringSubmatch(direct.Body); m != nil {
			inCat, _ = strconv.ParseFloat(m[1], 64)
		}

		total += inCat

		// A category page has no word of the services with no status source.
		if p.has(`#coming-soon, [data-soon]`) {
			failf(t, "%s: the page lists services with no status source", where)
		}

		if title := p.str(`document.title`); !strings.HasPrefix(title, label) {
			failf(t, "%s: the tab title is %q, want it to start with %q", where, title, label)
		}

		// The heading of the page a visitor gets by loading this URL.
		if want := textOf(direct.Body, "h1"); p.h1() != want {
			failf(t, "%s: the heading reads %q; the same URL loaded directly reads %q", where, p.h1(), want)
		}

		if !p.has(`#suggest form[action="/suggest"]`) {
			failf(t, "%s: the suggest form is gone", where)
		}

		p.clean(where)
	}

	// Every service is in exactly one category, and All holds every one.
	if total != all {
		failf(t, "/tools: All holds %v rows, the categories hold %v services", all, total)
	}

	p.see("/tools tab All", p.clickThrough("/tools tab All", `#directory .side a[href="/tools"]`), 200, "")

	if listed := p.num(`[...document.querySelectorAll("#directory #live section[id^='cat-']")].length`); listed < 3 {
		failf(t, "/tools: %v category sections: All does not group them", listed)
	}

	// A long group shows twelve until it is asked for all.
	const shownRows = `[...document.querySelectorAll("#directory #live a[data-service]")].filter(a => a.offsetParent !== null).length`

	folded := p.num(shownRows)
	if folded >= all || folded == 0 {
		failf(t, "/tools: %v of %v rows show at first, want the long groups folded", folded, all)
	}

	p.click("/tools Show all", `#live .all`)
	p.until("/tools Show all: the group shows its rest", shownRows+` > `+fmt.Sprint(folded))

	// Typing filters the whole list in the page, folded rows included.
	born := p.born()

	p.requests()
	p.run("/tools filter: type", waitFor, chromedp.SendKeys(chromedp.CSS("#tools-q"), "zilliz"))
	p.until("/tools filter: one row is left", shownRows+` === 1`)

	if p.born() != born || p.location() != "/tools" {
		failf(t, "/tools filter: the page moved to %s", p.location())
	}

	p.shot("tools filtered as you type")
	p.goTo("/tools")

	// A service with no status source is on no list. Typing its name says so
	// and leads to its page, and the page does not say that nothing matches.
	if p.has(`#coming-soon`) {
		failf(t, "/tools: the Coming soon group is still there")
	}

	soon := p.str(`document.querySelector("[data-soon] a")?.getAttribute("href") || ""`)
	name := p.str(`document.querySelector("[data-soon] a")?.textContent.replace(" page →", "") || ""`)

	if soon == "" || name == "" {
		fatalf(t, "/tools: no line for a service with no status source")
	}

	const shownLines = `[...document.querySelectorAll("[data-soon]")].filter(l => l.offsetParent !== null).length`

	if n := p.num(shownLines); n != 0 {
		failf(t, "/tools: %v lines about services with no source show before anything is typed", n)
	}

	p.run("/tools filter: a service with no source", waitFor, chromedp.SendKeys(chromedp.CSS("#tools-q"), name))
	p.until("/tools filter: the line shows", shownLines+` >= 1`)

	if !p.is(`document.querySelector('[data-soon]:not([hidden]) a').getAttribute("href") === "`+soon+`"`) || !p.is(`document.querySelector("#none").hidden`) {
		failf(t, "/tools filter %q: want the line leading to %s and no \"No match\"", name, soon)
	}

	p.shot("tools filtered to a service with no status source")

	// Spaces and marks do not count, as in the search on the server.
	p.run("/tools filter: the name with a space in it", waitFor, script(`(function(){ var q = document.getElementById("tools-q"); q.value = `+q(name[:3]+" "+name[3:])+`; q.dispatchEvent(new Event("input", {bubbles: true})); })()`))
	p.until("/tools filter: the line still shows", shownLines+` >= 1`)

	p.goTo("/tools?q=" + url.QueryEscape(name))

	if !p.has(`#matches .no-source a[href="`+soon+`"]`) || strings.Contains(p.body(), "We don’t track") {
		failf(t, "/tools?q=%s: the page does not say we have no status source for it", name)
	}

	p.goTo("/tools")

	// A card leads to the service.
	first := p.str(`document.querySelector("#directory #live a[data-service]").getAttribute("href")`)
	p.see("/tools first card", p.clickThrough("/tools first card", `#directory #live a[data-service]`), 200, "")

	if p.location() != first {
		failf(t, "/tools first card: landed on %s, want %s", p.location(), first)
	}

	p.clean("/tools")
}

func between(s, from, to string) string {
	i := strings.Index(s, from)
	if i < 0 {
		return ""
	}

	s = s[i:]
	if j := strings.Index(s, to); j >= 0 {
		s = s[:j]
	}

	return s
}

// textOf is the text of the first <tag> in an HTML document.
func textOf(html, tag string) string {
	i := strings.Index(html, "<"+tag)
	if i < 0 {
		return ""
	}

	html = html[i:]
	html = html[strings.Index(html, ">")+1:]

	if j := strings.Index(html, "</"+tag+">"); j >= 0 {
		html = html[:j]
	}

	return strings.TrimSpace(html)
}

// TestSegmentedTabs: gateway tabs on the home page, range tabs on a status
// page and a model page, region tabs on the home page and the speed ranking.
func TestSegmentedTabs(t *testing.T) {
	s := discover(t)
	p := open(t)

	// tabs clicks every tab of one segmented control that is not current.
	tabs := func(path, group, target string, changes string) {
		t.Helper()

		p.goTo(path)

		sel := `[role="group"][aria-label="` + group + `"] a`

		// A tab appears once it has data. The region tabs need live results
		// from the other regions, which a server has about 90 s after it
		// starts, and this test may be the first of its part to look.
		deadline := time.Now().Add(4 * time.Minute)
		for p.num(`document.querySelectorAll(`+q(sel)+`).length`) < 2 && time.Now().Before(deadline) {
			time.Sleep(time.Second)
			p.goTo(path)
		}

		labels := strings.Split(p.str(`[...document.querySelectorAll(`+q(sel)+`)].map(a => a.textContent.trim()).join("|")`), "|")
		if len(labels) < 2 {
			failf(t, "%s: the %s control has the tabs %q; nothing to switch between", path, group, labels)

			return
		}

		for i := len(labels) - 1; i >= 0; i-- {
			where := fmt.Sprintf("%s %s tab %q", path, group, labels[i])
			nth := fmt.Sprintf(`%s:nth-child(%d)`, sel, i+1)

			if p.is(`document.querySelector(` + q(nth) + `).getAttribute("aria-current") === "true"`) {
				continue
			}

			href := p.str(`document.querySelector(` + q(nth) + `).getAttribute("hx-get")`)
			before := p.str(changes)

			// On a status page the tabs are in a part that is folded at first.
			p.unfold(nth)

			swap(t, p, where, nth, href,
				`document.querySelector(`+q(sel+`[aria-current="true"]`)+`).textContent.trim() === `+q(labels[i]))

			// What was opened to choose in stays open for the choice.
			if !p.soon(`document.querySelector(`+q(nth)+`).checkVisibility()`, 2*time.Second) {
				failf(t, "%s: the part with the tabs folded itself when one was chosen", where)
			}

			if !p.has(target) {
				failf(t, "%s: the target %s is gone", where, target)
			}

			if after := p.str(changes); after == before || after == "" {
				failf(t, "%s: the content did not change (%s is still %q)", where, changes, firstLine(after))
			}

			p.clean(where)
		}
	}

	tabs("/fastest-llm-api", "Gateway", "#live", `document.querySelector("#routes h3").textContent`)
	tabs("/status/"+s.slug, "Range", "#ttft", `document.querySelector("#ttft [data-chart]").getAttribute("data-chart")`)
	tabs("/status/"+s.slug+"/"+s.model, "Range", "#ttft", `document.querySelector("#ttft [data-chart]").getAttribute("data-chart")`)
	tabs("/fastest-llm-api", "Region", "#live", `document.querySelector("#live h2").textContent`)
}

// TestLiveRefreshKeepsTheChosenTab: a visitor picks a tab inside a region
// that refreshes itself; the next refresh must not put the first tab back.
func TestLiveRefreshKeepsTheChosenTab(t *testing.T) {
	discover(t)

	// A region is a tab once three services were measured there. Each is called
	// every five minutes, in a minute of its own: all have been after one round.
	deadline := time.Now().Add(6 * time.Minute)

	for _, c := range []struct{ path, group, target string }{
		{"/fastest-llm-api", "Gateway", "#live"},
		{"/fastest-llm-api", "Region", "#live"},
	} {
		p := open(t, fastPoll())
		sel := `[role="group"][aria-label="` + c.group + `"] a`

		p.goTo(c.path)

		for p.num(`document.querySelectorAll(`+q(sel)+`).length`) < 2 && time.Now().Before(deadline) {
			time.Sleep(time.Second)
			p.goTo(c.path)
		}

		if !p.is(`document.getElementById("live").contains(document.querySelector(` + q(sel) + `))`) {
			continue // the tabs are outside the refreshing region; nothing to lose
		}

		label := p.str(`document.querySelector(` + q(sel+":not([aria-current])") + `).textContent.trim()`)
		if label == "" {
			failf(t, "%s: the %s control has no second tab to choose", c.path, c.group)

			continue
		}

		where := fmt.Sprintf("%s %s tab %q", c.path, c.group, label)
		current := `document.querySelector(` + q(sel+`[aria-current="true"]`) + `).textContent.trim()`

		p.click(where, sel+":not([aria-current])")
		p.until(where+": becomes the current tab", current+` === `+q(label))

		chosen := p.location()

		// Two refreshes of the region later.
		for range 2 {
			p.run(where, waitFor, script(`document.getElementById("live").setAttribute("data-smoke", "old")`))
			p.until(where+": the live region refreshes", `document.getElementById("live") && !document.getElementById("live").hasAttribute("data-smoke")`)
		}

		if got := p.str(current); got != label {
			bug(t, "%s: the visitor chooses %q, and at the next 30-second refresh the page is back on %q while the address bar still says %s (the region's hx-get is %q, without the chosen tab's query)", where, label, got, chosen, p.str(`document.getElementById("live").getAttribute("hx-get")`))
		}

		p.clean(where)
	}
}

type chartData struct {
	X     []float64   `json:"x"`
	Y     [][]float64 `json:"y"`
	Label []string    `json:"label"`
	Value [][]string  `json:"value"`
	Name  []string    `json:"name"`
}

func (p *tab) chart(where, sel string) chartData {
	p.t.Helper()

	var d chartData

	raw := p.str(`document.querySelector(` + q(sel) + `).getAttribute("data-chart")`)
	if err := json.Unmarshal([]byte(raw), &d); err != nil || len(d.X) < 2 || len(d.Value) == 0 || len(d.Value[0]) != len(d.X) || len(d.Label) != len(d.X) {
		fatalf(p.t, "%s: data-chart of %s is not a usable series (%v): %s", where, sel, err, firstLine(raw))
	}

	return d
}

// nearest is the index charts.js picks for a pointer at fraction f.
func (d chartData) nearest(f float64) int {
	best, gap := 0, math.Inf(1)

	for i, x := range d.X {
		if g := math.Abs(x - f); g < gap {
			best, gap = i, g
		}
	}

	return best
}

// hovered asserts that the chart shows the crosshair and the values of the
// point under fraction f of its width.
func (p *tab) hovered(where, sel string, d chartData, f float64) {
	p.t.Helper()

	i := d.nearest(f)
	host := `document.querySelector(` + q(sel) + `)`

	p.until(where+": the chart gets .chart-on", host+`.classList.contains("chart-on")`)

	if got := p.str(host + `.querySelector(".chart-tip-head").textContent`); got != d.Label[i] {
		failf(p.t, "%s: the tooltip is headed %q, want the label of point %d, %q", where, got, i, d.Label[i])
	}

	for series := range d.Value {
		got := p.str(fmt.Sprintf(`%s.querySelectorAll(".chart-tip-val")[%d].textContent`, host, series))
		if got != d.Value[series][i] || got == "" {
			failf(p.t, "%s: the tooltip shows %q for series %d, want %q", where, got, series, d.Value[series][i])
		}
	}

	if !p.is(`getComputedStyle(` + host + `.querySelector(".chart-tip")).opacity === "1" && getComputedStyle(` + host + `.querySelector(".chart-line")).opacity > 0`) {
		failf(p.t, "%s: the tooltip and the crosshair are in the DOM but not visible", where)
	}

	if !p.is(`(function(){ var b = ` + host + `.getBoundingClientRect(), t = ` + host + `.querySelector(".chart-tip").getBoundingClientRect(); return t.width > 0 && t.left >= b.left - 1 && t.right <= b.right + 1; })()`) {
		failf(p.t, "%s: the tooltip sticks out of the chart", where)
	}

	if !p.is(`(function(){ var b = ` + host + `.getBoundingClientRect(), l = ` + host + `.querySelector(".chart-line").getBoundingClientRect(); return Math.abs((l.left + l.width / 2 - b.left) / b.width - ` + fmt.Sprint(d.X[i]) + `) < 0.02; })()`) {
		failf(p.t, "%s: the crosshair is not on point %d", where, i)
	}

	p.shot(where + " tooltip showing")
}

func (p *tab) notHovered(where, sel string) {
	p.t.Helper()

	host := `document.querySelector(` + q(sel) + `)`
	if !p.soon(`!`+host+`.classList.contains("chart-on") && (!`+host+`.querySelector(".chart-tip") || getComputedStyle(`+host+`.querySelector(".chart-tip")).opacity === "0")`, 3*time.Second) {
		failf(p.t, "%s: the tooltip is still showing", where)
	}
}

// TestChartHover moves a real pointer over a sparkline and a tall chart.
func TestChartHover(t *testing.T) {
	s := discover(t)
	p := open(t)

	cases := []struct{ path, sel, kind string }{
		{"/fastest-llm-api", `#measured .chart[data-chart]`, "sparkline"},
		{"/status/" + s.slug, `#ttft .chart[data-chart]`, "tall chart"},
		{"/compare/" + s.slug + "-vs-" + s.other, `.chart[data-chart]`, "sparkline"},
	}

	cases = append(cases,
		struct{ path, sel, kind string }{"/incidents/" + s.incident, `main [data-chart]`, "tall chart"},
		struct{ path, sel, kind string }{"/status/" + s.slug + "/" + s.model, `main [data-chart]:not(#ttft [data-chart])`, "sparkline"},
	)

	for i, c := range cases {
		where := c.path + " " + c.kind

		p.goTo(c.path)

		// The incident chart and the drift trend exist only when the data does.
		if i >= 3 && !p.has(c.sel) {
			t.Logf("%s: not on the page with this sample data; not exercised", where)

			continue
		}

		p.unfold(c.sel)

		d := p.chart(where, c.sel)

		if p.has(c.sel + ` .chart-tip`) {
			failf(t, "%s: a tooltip exists before the pointer came near", where)
		}

		for _, f := range []float64{0.31, 0.78, 0.02} {
			x, y := p.point(where, c.sel, f, 0.5)
			p.mouseTo(where, x, y)
			p.hovered(fmt.Sprintf("%s at %.0f%%", where, f*100), c.sel, d, f)
		}

		tall := p.is(`document.querySelector(` + q(c.sel) + `).getBoundingClientRect().height >= 90`)
		if tall != (c.kind == "tall chart") {
			failf(t, "%s: its height makes it tall=%v", where, tall)
		}

		// Pointer leaves for the heading: the overlay clears.
		x, y := p.point(where, "h1", 0.5, 0.5)
		p.mouseTo(where, x, y)
		p.notHovered(where+" after the pointer left for the heading", c.sel)

		p.clean(where)
	}

	// From one chart to the next: only the second one is lit.
	p.goTo("/fastest-llm-api")

	if p.num(`document.querySelectorAll("#measured .chart[data-chart]").length`) >= 2 {
		p.run("mark charts", waitFor, chromedp.Evaluate[chromedp.Void](`document.querySelectorAll("#measured .chart[data-chart]").forEach(function (c, i) { c.id = "smoke-chart-" + i; })`))

		x, y := p.point("/fastest-llm-api first sparkline", "#smoke-chart-0", 0.5, 0.5)
		p.mouseTo("/fastest-llm-api first sparkline", x, y)
		p.hovered("/fastest-llm-api first sparkline", "#smoke-chart-0", p.chart("/fastest-llm-api", "#smoke-chart-0"), 0.5)

		x, y = p.point("/fastest-llm-api second sparkline", "#smoke-chart-1", 0.5, 0.5)
		p.mouseTo("/fastest-llm-api second sparkline", x, y)
		p.hovered("/fastest-llm-api second sparkline", "#smoke-chart-1", p.chart("/fastest-llm-api", "#smoke-chart-1"), 0.5)
		p.notHovered("/ first sparkline after the pointer moved to the second", "#smoke-chart-0")
	}

	// Pointer leaves the window straight from a chart.
	p.goTo("/status/" + s.slug)

	sel := `#ttft .chart[data-chart]`
	p.unfold(sel)

	x, y := p.point("tall chart", sel, 0.5, 0.5)
	p.mouseTo("tall chart", x, y)
	p.hovered("/status/"+s.slug+" tall chart", sel, p.chart("tall chart", sel), 0.5)
	p.mouseTo("pointer out of the window", -20, y)

	host := `document.querySelector(` + q(sel) + `)`
	if !p.soon(`!`+host+`.classList.contains("chart-on")`, 2*time.Second) {
		failf(t, "/status/%s tall chart: the pointer left the window from the chart and the tooltip and crosshair stay on screen", s.slug)
	}

	p.clean("chart hover")
}

// TestHoverTips: the CSS tooltips of the uptime bars and the reports per hour.
// A source tag says its words on the page and has no tooltip: see
// tooltip_test.go.
func TestHoverTips(t *testing.T) {
	s := discover(t)
	p := open(t)

	for _, c := range []struct{ path, sel, what string }{
		{"/status/" + s.slug, `[role="img"] > [data-tip]`, "uptime day bar"},
		{"/is-" + s.slug + "-down", `[role="img"] > [data-tip]`, "reports-per-hour bar"},
	} {
		where := c.path + " " + c.what

		p.goTo(c.path)

		// The bars are drawn only when somebody reported in the last 24 hours.
		if c.what == "reports-per-hour bar" && !p.has(c.sel) {
			t.Logf("%s: no reports in the sample data; not exercised", where)

			continue
		}

		tip := p.str(`document.querySelector(` + q(c.sel) + `).getAttribute("data-tip")`)
		if tip == "" {
			failf(t, "%s: no element with a data-tip", where)

			continue
		}

		after := `getComputedStyle(document.querySelector(` + q(c.sel) + `), "::after").content`

		if got := p.str(after); got != "none" {
			failf(t, "%s: the tip shows before the pointer is over it (::after content %q)", where, got)
		}

		x, y := p.point(where, c.sel, 0.5, 0.5)
		p.mouseTo(where, x, y)
		p.until(where+": the tip shows its text", after+` === `+q(q(tip)))
		p.shot(where + " tip showing")

		x, y = p.point(where, "h1", 0.5, 0.5)
		p.mouseTo(where, x, y)
		p.until(where+": the tip hides when the pointer leaves", after+` === "none"`)
		p.clean(where)
	}
}

// pasteboard reads the macOS clipboard, which headless Chrome shares.
func pasteboard() (string, bool) {
	out, err := exec.Command("pbpaste").Output()

	return string(out), err == nil
}

// TestCopyButtons clicks every data-copy button and reads the clipboard back.
func TestCopyButtons(t *testing.T) {
	s := discover(t)
	p := open(t)

	// Chrome writes to the real clipboard; whatever the developer had on it
	// is put back.
	if saved, ok := pasteboard(); ok {
		t.Cleanup(func() {
			cmd := exec.Command("pbcopy")
			cmd.Stdin = strings.NewReader(saved)
			_ = cmd.Run()
		})
	}

	p.allowClipboard()

	cases := []struct{ path, done, want string }{
		{"/docs/api", "Copied", ""},
		{"/status/" + s.slug, "Copied", fmt.Sprintf("[![%%s](%s/badge/%s.svg)](%s/status/%s?utm_source=badge)", baseURL, s.slug, baseURL, s.slug)},
		{"/incidents/" + s.incident, "Link copied", baseURL + "/incidents/" + s.incident},
	}

	for _, c := range cases {
		where := c.path + " copy button"

		p.goTo(c.path)

		if n := p.num(`document.querySelectorAll("button[data-copy]").length`); n != 1 {
			failf(t, "%s: the page has %v copy buttons, want 1", where, n)

			continue
		}

		text := p.str(`document.querySelector("button[data-copy]").getAttribute("data-copy")`)
		label := p.text("button[data-copy]")

		switch {
		case c.path == "/docs/api":
			slug := between(text, "/badge/", ".svg")
			slug = strings.TrimPrefix(slug, "/badge/")

			name, _, _ := strings.Cut(strings.TrimPrefix(text, "[!["), " status](")

			if want := fmt.Sprintf("[![%s status](%s/badge/%s.svg)](%s/status/%s?utm_source=badge)", name, baseURL, slug, baseURL, slug); text != want || slug == "" || name == "" {
				failf(t, "%s: it would copy %q, want %q", where, text, want)
			}

			if shown := p.text("#badge-snippet .code"); !strings.Contains(text, shown) || shown == "" {
				failf(t, "%s: the snippet on the page (%q) is not what is copied (%q)", where, shown, text)
			}
		case strings.Contains(c.want, "%s"):
			if want := fmt.Sprintf(c.want, p.h1()); text != want {
				failf(t, "%s: it would copy %q, want %q", where, text, want)
			}
		default:
			if text != c.want {
				failf(t, "%s: it would copy %q, want %q", where, text, c.want)
			}
		}

		if p.str(`document.querySelector("button[data-copy]").getAttribute("data-event")`) == "" {
			failf(t, "%s: the button names no analytics event (data-event)", where)
		}

		p.click(where, "button[data-copy]")
		p.until(where+": the button reads "+c.done, `document.querySelector("button[data-copy]").textContent.trim() === `+q(c.done))
		p.shot(where + " shows its done state")

		if label == c.done {
			failf(t, "%s: the button read %q before it was clicked", where, label)
		}

		got, err := eval[string](p, `navigator.clipboard.readText()`)
		if err != nil {
			failf(t, "%s: cannot read the clipboard: %v", where, err)
		} else if got != text {
			failf(t, "%s: the clipboard holds %q, want %q", where, got, text)
		}

		p.clean(where)
	}
}

// TestCopyButtonWhenClipboardRefuses: a button must not claim success when
// the browser refused the write.
func TestCopyButtonWhenClipboardRefuses(t *testing.T) {
	s := discover(t)
	p := open(t)

	p.goTo("/status/" + s.slug)

	// Denying the permission does not refuse a write that a real click
	// starts in this Chrome, so the refusal is staged where the page meets
	// it: writeText answers with the rejection a browser gives.
	if _, err := eval[bool](p, `(function () {
		navigator.clipboard.writeText = function () {
			return Promise.reject(new DOMException("Write permission denied.", "NotAllowedError"));
		};
		return true;
	})()`); err != nil {
		fatalf(t, "/status/%s: staging a refused clipboard write: %v", s.slug, err)
	}

	p.click("/status copy button", "button[data-copy]")

	if p.soon(`document.querySelector("button[data-copy]").textContent.trim() === "Copied"`, 1500*time.Millisecond) {
		bug(t, "/status/%s \"Copy snippet\": with the clipboard write refused the button still changes to \"Copied\"", s.slug)
	}

	p.until("/status copy button: a refused write is said", `document.querySelector("button[data-copy]").textContent.trim() === "Couldn’t copy"`)

	p.clean("/status copy button with the clipboard refused", "NotAllowedError", "permission denied", "Write permission")
}

// steadyHour waits until no five-minute step begins or has just begun. "The
// last hour" moves on in those steps: across one, an old report can leave the
// count as a new one joins it, and a before and after look the same. The
// server works its numbers out every 10 seconds, so a count read right after
// a step may still be of the hour before it.
func steadyHour() {
	const step, settle, room = 5 * time.Minute, 15 * time.Second, 45 * time.Second

	switch into := time.Duration(time.Now().UnixNano()) % step; {
	case into < settle:
		time.Sleep(settle - into)
	case into > step-room:
		time.Sleep(step - into + settle)
	}
}

// reports reads how many problem reports the API counts for a service.
func reports(t *testing.T, slug string) int {
	t.Helper()

	var st struct {
		Data struct {
			Services []struct {
				Slug    string `json:"slug"`
				Reports struct {
					LastHour int `json:"last_hour"`
				} `json:"user_reports"`
			} `json:"services"`
		} `json:"data"`
	}

	if err := json.Unmarshal([]byte(get(t, "/api/v1/status").Body), &st); err != nil {
		fatalf(t, "/api/v1/status: %v", err)
	}

	for _, s := range st.Data.Services {
		if s.Slug == slug {
			return s.Reports.LastHour
		}
	}

	fatalf(t, "/api/v1/status: no service %s", slug)

	return 0
}

// TestReportProblem: the "I'm having a problem" button, with HTMX and without.
func TestReportProblem(t *testing.T) {
	s := discover(t)
	p := open(t)

	path := "/is-" + s.slug + "-down"
	form := `form[action="/report/` + s.slug + `"]`

	steadyHour()

	before := reports(t, s.slug)

	p.goTo(path)

	if !p.has(form + `[hx-post="/report/` + s.slug + `"] button[type="submit"]`) {
		fatalf(t, "%s: no \"I’m having a problem\" form", path)
	}

	born := p.born()

	p.requests()
	p.click(path+" report button", form+` button[type="submit"]`)
	p.until(path+" report button: the form becomes the thanks pill", `!document.querySelector(`+q(form)+`) && document.querySelector('.pill.ok[role="status"]')`)
	p.shot("report a problem, thanks pill")

	if got := p.text(`.pill.ok[role="status"]`); got != "Thanks, your report is counted" {
		failf(t, "%s report button: the pill reads %q, want \"Thanks, your report is counted\"", path, got)
	}

	if p.born() != born || p.location() != path {
		failf(t, "%s report button: the page reloaded or moved (now %s); HTMX should swap the form in place", path, p.location())
	}

	posted := false

	for _, h := range p.requests() {
		if h.Method == "POST" && h.HTMX && h.Status == 200 && strings.HasSuffix(h.URL, "/report/"+s.slug) {
			posted = true
		}
	}

	if !posted {
		failf(t, "%s report button: no HTMX POST /report/%s answered 200", path, s.slug)
	}

	p.clean(path + " report")

	// The report is really counted: the public numbers go up.
	counted := false

	for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if reports(t, s.slug) > before {
			counted = true

			break
		}
	}

	if !counted {
		failf(t, "%s report button: 25s after \"your report is counted\" /api/v1/status still shows %d reports in the last hour for %s", path, before, s.slug)
	}

	// The same visitor again: the form is back after a reload. A second
	// click must be acknowledged without being counted again.
	const already = "Already counted, thank you"

	const answered = `main .pill[role="status"]`

	said := 0

	for click := 2; click <= 5 && said == 0; click++ {
		where := fmt.Sprintf("%s report button, click %d by the same visitor", path, click)

		p.goTo(path)
		p.click(where, form+` button[type="submit"]`)
		p.until(where+": the form becomes a pill", `!document.querySelector(`+q(form)+`) && document.querySelector(`+q(answered)+`)`)
		p.shot(where)

		switch got := p.text(answered); got {
		case already:
			said = click
		case "Thanks, your report is counted":
		default:
			failf(t, "%s: the pill reads %q", where, got)
		}

		p.clean(where)
	}

	switch {
	case said == 0:
		failf(t, "%s report button: five clicks by one visitor and never %q", path, already)
	case said != 2:
		bug(t, "%s \"I’m having a problem\": one visitor is counted %d times before the button answers %q; the second click should already say so (the limiter in internal/web/web.go allows 3 reports per visitor and service in 10 minutes, so one person moves the crowd signal three times)", path, said-1, already)
	}

	// The status page carries the same control, in its User reports row.
	p.goTo("/status/" + s.slug)

	if !p.has(`form[action="/report/` + s.slug + `"]`) {
		failf(t, "/status/%s: no report control; the page someone lands on when they think a service is broken cannot report it", s.slug)
	}

	// The control posts with HTMX and swaps itself for the pill in place, as
	// the cards do; the page does not navigate.
	p.click("/status report button", `form[action="/report/`+s.slug+`"] button[type="submit"]`)
	p.until("/status report button: the form becomes a pill",
		`!document.querySelector(`+q(`form[action="/report/`+s.slug+`"]`)+`) && document.querySelector("#report-status-`+s.slug+` .pill")`)
	p.shot("status page report counted")
	p.clean("/status report button")

	p.goTo("/status/" + s.slug)
	p.see("/status link to the is-down page", p.clickThrough("/status link to the is-down page", `a[href="/is-`+s.slug+`-down"]`), 200, "down right now?")

	// Without JavaScript: a plain POST, a redirect, and the same thanks.
	plainTab := open(t, noScript())
	other := "/is-" + s.other + "-down"

	plainTab.goTo(other)

	st := plainTab.clickThrough(other+" report button without JavaScript", `form[action="/report/`+s.other+`"] button[type="submit"]`)
	plainTab.shot("report without javascript, redirected with reported=1")
	if st != 200 || plainTab.location() != other+"?reported=1" {
		failf(t, "%s report button without JavaScript: HTTP %d at %s, want a redirect to %s?reported=1", other, st, plainTab.location(), other)
	}

	// Scripts are off in this tab, so the page is read from the server.
	if a := get(t, other+"?reported=1"); !strings.Contains(a.Body, "Thanks, your report is counted") || strings.Contains(a.Body, `action="/report/`+s.other+`"`) || !strings.Contains(a.Body, `action="/report/`+s.other+`/undo"`) {
		failf(t, "%s?reported=1: want the thanks pill and Undo in place of the form", other)
	}

	if a := call(t, "POST", "/report/"+s.other, url.Values{}, nil); (a.Status != 302 && a.Status != 303) || a.Location != other+"?reported=1" {
		failf(t, "plain POST /report/%s: HTTP %d to %q, want a redirect to %s?reported=1", s.other, a.Status, a.Location, other)
	}

	// The same visitor over and over, without HTMX: told so on a page. (How
	// many reports one visitor gets is the question raised above.)
	who := map[string]string{clientHeader: address()}

	var last answer

	for range 5 {
		if last = call(t, "POST", "/report/"+s.other, url.Values{}, who); last.Status == 429 {
			break
		}
	}

	if last.Status != 429 || !strings.Contains(last.Body, "already reported") || !strings.Contains(last.Body, "<h1") {
		failf(t, "five plain POSTs /report/%s by one visitor: the last is HTTP %d, want the 429 page saying it is already counted", s.other, last.Status)
	}

	if a := call(t, "POST", "/report/no-such-service", url.Values{}, nil); a.Status != 404 {
		failf(t, "POST /report/no-such-service: HTTP %d, want 404", a.Status)
	}

	// The API twin of the button.
	if a := call(t, "POST", "/api/v1/report/"+s.other, url.Values{}, nil); a.Status < 200 || a.Status > 299 {
		failf(t, "POST /api/v1/report/%s: HTTP %d %s, want 2xx", s.other, a.Status, firstLine(a.Body))
	}
}

// TestSuggestAService: validation in the browser, validation on the server,
// and the thanks state.
func TestSuggestAService(t *testing.T) {
	discover(t)
	p := open(t)

	submit := `form[action="/suggest"] button[type="submit"]`

	// Empty: the browser stops the form and says why.
	p.goTo("/tools")
	born := p.born()
	p.click("/tools suggest form, empty", submit)
	p.shot("suggest form, empty name held back by the browser")

	if msg := p.str(`document.querySelector("#suggest-name").validationMessage`); msg == "" || !p.is(`document.querySelector("#suggest-name").matches(":invalid") && document.querySelector("#suggest-name").validity.valueMissing`) {
		failf(t, "/tools suggest form, empty name: the field shows no validation message (%q)", msg)
	}

	if p.born() != born || p.location() != "/tools" {
		failf(t, "/tools suggest form, empty name: the form was submitted (now at %s)", p.location())
	}

	// Only spaces passes the browser; the server refuses with a message.
	p.fill("/tools suggest form", "#suggest-name", "   ")

	if st := p.clickThrough("/tools suggest form, blank name", submit); st != 400 || p.h1() != "That didn’t look right" || !strings.Contains(p.body(), "Please give the service a name") {
		failf(t, "/tools suggest form, blank name: HTTP %d, heading %q, want the 400 page asking for a name", st, p.h1())
	}

	p.shot("suggest form, blank name refused")
	p.clean("/tools suggest form, blank name", "HTTP 400")

	// A link that is not a web address.
	p.goTo("/tools")
	p.fill("/tools suggest form", "#suggest-name", "Smoke Service")
	p.fill("/tools suggest form", "#suggest-url", "ftp://example.test/files")

	if st := p.clickThrough("/tools suggest form, ftp link", submit); st != 400 || !strings.Contains(p.body(), "does not look like a web address") {
		failf(t, "/tools suggest form, ftp link: HTTP %d, heading %q, want the 400 page about the link", st, p.h1())
	}

	p.clean("/tools suggest form, ftp link", "HTTP 400")

	// A good one.
	p.goTo("/tools")
	p.fill("/tools suggest form", "#suggest-name", unique("Smoke Service"))
	p.fill("/tools suggest form", "#suggest-url", "https://example.test/")
	p.see("/tools suggest form, valid", p.clickThrough("/tools suggest form, valid", submit), 200, "Every service we track")

	if loc := p.location(); loc != "/tools?suggested=1#suggest" {
		failf(t, "/tools suggest form, valid: landed on %s, want /tools?suggested=1#suggest", loc)
	}

	if got := p.text(`#suggest [role="status"]`); got != "Thanks, we’ve got it" || p.has(`form[action="/suggest"]`) {
		failf(t, "/tools suggest form, valid: the section shows %q and form=%v, want the thanks pill and Undo in place of the form", got, p.has(`form[action="/suggest"]`))
	}

	p.shot("suggest form, thanks")
	p.clean("/tools suggest form, valid")
}

// TestNewsletter: subscribe on /weekly, open the link of the mail and
// press its button, then the same to unsubscribe. Opening a link, by GET or by
// HEAD, changes nothing.
func TestNewsletter(t *testing.T) {
	discover(t)
	p := open(t)
	addr := email("digest")
	submit := `form[action="/newsletter"] button[type="submit"]`

	p.see("/weekly", p.goTo("/weekly"), 200, "One email a week")

	// Empty: stopped by the browser.
	p.click("/weekly form, empty", submit)

	if !p.is(`document.querySelector("#weekly-email").validity.valueMissing && document.querySelector("#weekly-email").validationMessage`) || p.location() != "/weekly" {
		failf(t, "/weekly form, empty: the field shows no validation message, or the form was sent (at %s)", p.location())
	}

	p.fill("/weekly form", "#weekly-email", addr)

	st := p.clickThrough("/weekly form: Subscribe", submit)
	if st != 200 || p.h1() != "Check your inbox" || !strings.Contains(p.body(), "confirmation link") {
		fatalf(t, "/weekly form: HTTP %d, heading %q, alert %q; want \"Check your inbox\" and a word about the confirmation link", st, p.h1(), p.text(`[role="alert"]`))
	}

	p.shot("newsletter, check your inbox")
	p.clean("/weekly form")

	confirm := mail(t, addr, "/newsletter/confirm?token=")

	// The link's button, on a phone 320 wide with no scripts.
	small := open(t, noScript(), func(c *tabConfig) { c.width, c.height, c.mobile = 320, 700, true })
	row := func() string {
		return smokeSQL(t, `SELECT CONCAT(confirmed_at IS NOT NULL, ' ', unsubscribed_at IS NOT NULL) FROM newsletter_subscribers WHERE email = '`+addr+`'`)
	}
	press := func(link, heading, button, done, want string) {
		t.Helper()

		path := strings.TrimPrefix(link, baseURL)
		before := row()

		if a := call(t, "HEAD", path, nil, nil); a.Status != 200 {
			failf(t, "HEAD %s: HTTP %d, want 200", heading, a.Status)
		}

		st := small.goTo(link)
		if st != 200 || small.h1() != heading || small.text(`main form button[type="submit"]`) != button {
			fatalf(t, "%s link: HTTP %d, heading %q, want 200 %q with the button %q", heading, st, small.h1(), heading, button)
		}

		if after := row(); after != before {
			failf(t, "%s link: opening it changed the row from %q to %q", heading, before, after)
		}

		if over := small.overflow(); over > 0 {
			failf(t, "%s link: %v pixels wider than a 320 screen", heading, over)
		}

		small.shot(heading)

		if st := small.clickThrough(button, `main form button[type="submit"]`); st != 200 || small.h1() != done {
			failf(t, "%s: HTTP %d, heading %q, want %q", button, st, small.h1(), done)
		}

		if got := row(); got != want {
			failf(t, "%s: the row is %q, want %q", button, got, want)
		}

		small.clean(heading)
	}

	press(confirm, "Confirm the weekly email", "Confirm my address", "You are subscribed", "1 0")

	if st := p.goTo(confirm); st != 200 {
		failf(t, "newsletter confirm link again: HTTP %d", st)
	}

	if st := p.clickThrough("Confirm my address again", `main form button[type="submit"]`); st != 200 || p.h1() != "You are subscribed" {
		failf(t, "Confirm my address again: HTTP %d, heading %q, want \"You are subscribed\"", st, p.h1())
	}

	p.shot("newsletter confirmed")
	p.see("message page: Go to the status page", p.clickThrough("message page: Go to the status page", `main a[href="/"]`), 200, "See which AI services are down")
	p.clean("newsletter confirm")

	// An address already subscribed is answered the same way and is not mailed again.
	sent := mailCount(addr)

	p.goTo("/weekly")
	p.fill("/weekly form", "#weekly-email", addr)

	if st := p.clickThrough("/weekly form, same address again", submit); st != 200 || p.h1() != "Check your inbox" {
		failf(t, "/weekly form, same address again: HTTP %d, heading %q, want the same \"Check your inbox\"", st, p.h1())
	}

	if now := mailCount(addr); now != sent {
		failf(t, "/weekly form, same address again: %d more mail was sent to a confirmed subscriber", now-sent)
	}

	// The digest carries the unsubscribe link; it is the same token on the
	// unsubscribe path (internal/account/newsletter.go, UnsubscribeURL).
	unsub := strings.Replace(confirm, "/newsletter/confirm?", "/newsletter/unsubscribe?", 1)

	press(unsub, "Unsubscribe from the weekly email", "Unsubscribe", "You are unsubscribed", "1 1")

	if st := p.goTo(unsub); st != 200 {
		failf(t, "newsletter unsubscribe link again: HTTP %d", st)
	}

	if st := p.clickThrough("Unsubscribe again", `main form button[type="submit"]`); st != 200 || p.h1() != "You are unsubscribed" {
		failf(t, "Unsubscribe again: HTTP %d, heading %q, want \"You are unsubscribed\"", st, p.h1())
	}

	p.shot("newsletter unsubscribed")
	p.clean("newsletter unsubscribe")

	// Links that are not ours.
	for path, want := range map[string]string{
		"/newsletter/confirm?token=nope": "Link not recognised", "/newsletter/unsubscribe?token=nope": "Link not recognised",
		"/newsletter/confirm": "Link not recognised", "/newsletter/unsubscribe": "Link not recognised",
	} {
		if st := p.goTo(path); st != 404 || p.h1() != want {
			failf(t, "%s: HTTP %d, heading %q, want 404 %q", path, st, p.h1(), want)
		}

		if p.has(`main button`) {
			failf(t, "%s: a link that is not ours offers a button", path)
		}

		p.clean(path, "HTTP 404")
	}

	// Not an address: the server says so on a page.
	p.goTo("/")

	if r := p.post("/newsletter", url.Values{"email": {"not-an-address"}}); r.Status != 400 || r.Title != "Not subscribed" || !strings.Contains(r.Alert, "does not look like an email address") {
		failf(t, "POST /newsletter with \"not-an-address\": HTTP %d, heading %q, alert %q; want 400 \"Not subscribed\"", r.Status, r.Title, r.Alert)
	}

	p.clean("/newsletter refusal", "HTTP 400")
}

// TestDisclosures: the FAQ rows open and close.
func TestDisclosures(t *testing.T) {
	s := discover(t)
	p := open(t)

	for _, path := range []string{"/methodology", "/about", "/pricing", "/is-" + s.slug + "-down"} {
		p.goTo(path)

		n := int(p.num(`document.querySelectorAll(".faq details").length`))
		if n == 0 {
			failf(t, "%s: no FAQ rows", path)

			continue
		}

		p.run("mark", waitFor, chromedp.Evaluate[chromedp.Void](`document.querySelectorAll(".faq details").forEach(function (d, i) { d.id = "smoke-faq-" + i; })`))

		for _, i := range []int{0, n - 1} {
			where := fmt.Sprintf("%s FAQ row %d", path, i+1)
			row := fmt.Sprintf("#smoke-faq-%d", i)
			open := `document.querySelector("` + row + `").open`
			shown := `document.querySelector("` + row + ` p").checkVisibility()`

			if p.is(open) || p.is(shown) {
				failf(t, "%s: open before it was clicked", where)
			}

			p.click(where, row+" summary")
			p.until(where+": opens and shows its answer", open+` && `+shown+` && document.querySelector("`+row+` p").textContent.trim().length > 20`)
			p.shot(where + " open")
			p.click(where, row+" summary")
			p.until(where+": closes again", `!`+open+` && !(`+shown+`)`)
		}

		p.clean(path + " FAQ")
	}
}

// TestLiveRefreshStopsWhileTheTabIsHidden: the timed refresh asks for the
// whole page every 30 seconds, so a tab left open in the background was
// fetching over 100 KB twice a minute for nobody. site.js drops the poll
// while the tab is hidden and asks for one refresh when it comes back.
func TestLiveRefreshStopsWhileTheTabIsHidden(t *testing.T) {
	p := open(t, fastPoll())
	p.goTo("/")

	// Chrome will not report a headless tab as hidden, so document.hidden is
	// answered for it. That is the one thing site.js reads.
	p.run("hide the tab", waitFor, script(`Object.defineProperty(document, "hidden", {configurable: true, get: function () { return true; }});`))

	p.requests()
	p.run("mark the live block", waitFor, script(`document.getElementById("live").setAttribute("data-smoke", "old")`))

	// Long enough for several of the sped-up polls to have come round.
	p.run("let the polls pass", 3*time.Second, script(`1`))

	for _, h := range p.requests() {
		if h.HTMX && h.Method == "GET" && strings.TrimPrefix(h.URL, baseURL) == "/" {
			failf(t, "a hidden tab still polled: %s %s", h.Method, h.URL)
		}
	}

	if !p.is(`document.getElementById("live").hasAttribute("data-smoke")`) {
		failf(t, "the live block was replaced while the tab was hidden")
	}

	// Back in view: one refresh, without waiting for the next poll.
	p.run("show the tab", waitFor, script(
		`Object.defineProperty(document, "hidden", {configurable: true, get: function () { return false; }});`+
			`document.dispatchEvent(new Event("visibilitychange"));`))

	p.until("the live block is refreshed once the tab is back",
		`document.getElementById("live") && !document.getElementById("live").hasAttribute("data-smoke")`)

	p.clean("/ live refresh after a hidden tab")
}
