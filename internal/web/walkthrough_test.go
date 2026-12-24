package web

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// The walkthrough of v0.2.1 found these. Each test fails on the build that
// shipped them.

// Finding 9: while alerts are not live, nothing says "Get alerts" and the
// forms say plainly that what a visitor leaves is a waitlist address.
func TestAlertsSayWaitlistUntilTheyAreLive(t *testing.T) {
	w, _ := site(t)

	soon := with(t, w, capsNone, w.home, nil)
	mustHave(t, "home, alerts off", soon, ">Alerts waitlist</a>")
	mustLack(t, "home, alerts off", soon, ">Get alerts</a>")

	live := with(t, w, capsMail, w.home, nil)
	mustHave(t, "home, alerts on", live, ">Get alerts</a>")

	for _, path := range []string{"/status/anthropic", "/is-anthropic-down", "/incidents"} {
		h, params := route(w, path)
		body := with(t, w, capsNone, h, params)
		mustHave(t, path, body, "Alerts aren’t live yet. Leave your email and we’ll send one message when they start.")
		mustLack(t, path, body, ">Alert me about ")
	}
}

// Finding 11: a service with no figure of ours has no Key numbers block of
// dashes.
func TestKeyNumbersOnlyWhenThereAreNumbers(t *testing.T) {
	w, _ := siteFrom(t, fixture{unmeasured: []string{"fireworks"}})

	h, params := route(w, "/status/fireworks")
	body := with(t, w, capsMail, h, params)
	mustLack(t, "unmeasured status page", body, `aria-label="Key numbers"`)

	h, params = route(w, "/status/anthropic")
	body = with(t, w, capsMail, h, params)
	mustHave(t, "measured status page", body, `aria-label="Key numbers"`)
}

// Finding 13: the incident list's lead says where its incidents come from,
// and names lead time only when one of them has one.
func TestIncidentsLeadSaysWhatTheListHolds(t *testing.T) {
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	official := incidentRow{I: &incident.Incident{StartedAt: now, Detail: incident.Detail{Source: incident.SourceOfficial}}}
	measured := incidentRow{I: &incident.Incident{StartedAt: now}}
	ahead := incidentRow{I: &incident.Incident{StartedAt: now, OfficialStartedAt: now.Add(12 * time.Minute)}}

	cases := []struct {
		rows []incidentRow
		want string
	}{
		{nil, "X outages and slowdowns posted on official status pages in the last 90 days. Newest first."},
		{[]incidentRow{official}, "X outages and slowdowns posted on official status pages in the last 90 days. Newest first."},
		{[]incidentRow{official, measured}, "X outages and slowdowns in the last 90 days, from official status pages and from our own checks. Newest first."},
		{[]incidentRow{official, ahead}, "X outages and slowdowns in the last 90 days, from official status pages and from our own checks. Newest first. Lead time is how much earlier our checks saw the problem than the official page."},
	}

	for i, c := range cases {
		if got := incidentsLead("X", "of the last 90 days", c.rows); got != c.want {
			t.Errorf("case %d:\n got %q\nwant %q", i, got, c.want)
		}
	}

	h, params := route(w0(t), "/incidents")
	body, _, _ := call(t, h, params, "")
	mustLack(t, "/incidents", body, "with our lead time where we had one", "of the last 90 days")
}

func w0(t *testing.T) *Web {
	w, _ := site(t)

	return w
}

// Finding 16: both feeds name themselves and say when they were built, as
// feed readers and validators expect.
func TestFeedsNameThemselvesAndTheirBuildTime(t *testing.T) {
	w, _ := site(t)

	date := regexp.MustCompile(`<lastBuildDate>[A-Z][a-z]{2}, \d{2} [A-Z][a-z]{2} \d{4} \d{2}:\d{2}:\d{2} [+-]\d{4}</lastBuildDate>`)

	for _, f := range []struct {
		name, self string
		body       string
	}{
		{"incidents feed", "/rss/incidents.xml", do(t, w.rss, in{}).body},
		{"service feed", "/rss/anthropic.xml", do(t, w.rssService, in{path: map[string]string{"slug": "anthropic"}}).body},
	} {
		mustHave(t, f.name, f.body, `xmlns:atom="http://www.w3.org/2005/Atom"`, `<atom:link href="`+w.BaseURL+f.self+`" rel="self" type="application/rss+xml"`)

		if !date.MatchString(f.body) {
			t.Errorf("%s: no RFC 1123 lastBuildDate", f.name)
		}
	}
}

// Finding 17: while no paid plan can be bought, the pricing page shows the
// free plan and one waitlist line, not cards without a price.
func TestPricingShowsOnlyWhatCanBeHad(t *testing.T) {
	w, _ := site(t)

	w.Plans = append(w.Plans,
		Plan{Name: "Pro", CTA: account.ComingSoon, Href: "/waitlist?feature=plan_pro"},
		Plan{Name: "Team", CTA: account.ComingSoon, Href: "/waitlist?feature=plan_team"},
		Plan{Name: "Enterprise", CTA: "Talk to us", Href: "/about", Contact: true},
	)

	h, params := w.static_("pricing"), map[string]string(nil)

	soon := with(t, w, capsNone, h, params)
	mustHave(t, "pricing, nothing on sale", soon, ">Pricing</h1>", `id="paid-soon"`, "Pro is coming.", `href="/waitlist?feature=plan_pro"`)
	mustLack(t, "pricing, nothing on sale", soon, ">Pro<", ">Team<", ">Enterprise<", `href="/waitlist?feature=plan_team"`, "for teams")

	paid := with(t, w, capsPaid, h, params)
	mustLack(t, "pricing, plans on sale", paid, `id="paid-soon"`)
}

// Finding 7: the first screen answers its own headline with ChatGPT, Claude
// and Cursor's status, and the alerts form waits until after the board.
func TestHomeAnswersItsHeadlineFirst(t *testing.T) {
	w, _ := site(t)
	home := with(t, w, capsNone, w.home, nil)

	if n := strings.Count(home, `class="hero-chips trio"`); n != 1 {
		t.Fatalf("%d hero-chips lists, want 1", n)
	}

	chips := home[strings.Index(home, `class="hero-chips trio"`):]
	chips = chips[:strings.Index(chips, "</ul>")]

	for _, want := range []string{`href="/is-chatgpt-down"`, `href="/is-claude-down"`, `href="/is-cursor-down"`, ">ChatGPT<", ">Claude<", ">Cursor<", "checked "} {
		mustHave(t, "hero chips", chips, want)
	}

	chipsAt, card, alerts := strings.Index(home, `class="hero-chips trio"`), strings.Index(home, `class="verdict `), strings.Index(home, `id="hero-alerts"`)
	if chipsAt > card || alerts < card || alerts < strings.Index(home, `id="watched"`) {
		t.Errorf("order: chips %d, answer card %d, alerts %d; want chips first and alerts after the board", chipsAt, card, alerts)
	}

	// A check older than ten minutes is not repeated as a status.
	s := w.Engine.Snapshot().Public()
	var last time.Time

	for _, v := range s.Services {
		if v.LastCheck.After(last) {
			last = v.LastCheck
		}
	}

	for _, c := range heroChips(s, last.Add(11*time.Minute)) {
		if c.Status != "Status unknown" || c.Checked != "" {
			t.Errorf("%s 11 minutes after the last check: %q %q", c.Name, c.Status, c.Checked)
		}
	}
}

// Finding 19: the header stays one row on a tablet. What does not fit there
// goes under "More", and the search box goes; on a phone the links are the bar
// at the bottom. The alerts button stays in the header at every width.
func TestHeaderKeepsOneRowOnATablet(t *testing.T) {
	w, _ := site(t)

	for _, c := range []struct {
		caps        Capabilities
		label, href string
	}{{capsNone, "Alerts waitlist", "/#hero-alerts"}, {capsMail, "Get alerts", "/alerts"}} {
		head := headOf(t, with(t, w, c.caps, w.home, nil))
		mustHave(t, "header", head, `<a class="btn" data-alerts href="`+c.href+`">`+c.label+"</a>")

		nav := head[strings.Index(head, `aria-label="Main"`):]
		nav = nav[:strings.Index(nav, "</nav>")]
		wide, more, _ := strings.Cut(nav, `<details class="more">`)

		for _, l := range []string{"/reports/", "/docs/api", "/pricing"} {
			mustHave(t, "wide nav", wide, `<a class="opt" href="`+l)
			mustHave(t, "More", more, `<a class="also" href="`+l)
		}
	}

	home := with(t, w, capsMail, w.home, nil)

	bar := home[strings.Index(home, `<nav class="bar" aria-label="Main, mobile"`):]
	bar = bar[:strings.Index(bar, "</nav>")]
	mustHave(t, "phone bar", bar, `href="/tools"`, `href="/incidents"`, `href="/map"`, `href="/pricing"`, `href="/signin"`)

	mustHave(t, "stylesheet", lookCSS(t), "@media (max-width: 1239px) { .nav .opt { display: none; } .nav .more { display: block; }",
		"@media (max-width: 1039px) { .top .find { display: none; } }", ".top .nav, .top .signin { display: none; }")
}
