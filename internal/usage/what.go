package usage

import (
	"net/http"
	"slices"
	"strings"
)

// Unit is what one count of a feature stands for.
type Unit int

const (
	// Visits: a browser that a person used, on one day.
	Visits Unit = iota
	// Callers: a program that asked us something, on one day.
	Callers
)

// Feature is a part of the site whose use is counted here. What the database
// knows by itself (an alert set, a service added) is not among them.
type Feature struct {
	Key  string // in usage_days; it never changes once it shipped
	Name string // as the site calls it
	Unit Unit
}

// The features counted from requests. A new one goes at the end: the place is
// a bit of what is held for a visitor, and there are 64.
var Features = []Feature{
	{"service", "A service’s page", Visits},
	{"list", "The list of services", Visits},
	{"search", "Search", Visits},
	{"incidents", "Incidents", Visits},
	{"errors", "Error help", Visits},
	{"limit", "Down, a limit, or you?", Visits},
	{"speed", "Speed", Visits},
	{"compare", "Compare", Visits},
	{"days", "Problem days", Visits},
	{"history", "Outages and uptime of a service", Visits},
	{"reports", "Monthly reports", Visits},
	{"city", "The city on the home page", Visits},
	{"map", "Who depends on whom", Visits},
	{"guides", "Guides", Visits},
	{"ai", "The pages for AI apps", Visits},
	{"docs", "API docs", Visits},
	{"weekly", "The weekly email’s page", Visits},
	{"tell", "Report a problem", Visits},
	{"add", "Add your app", Visits},
	{"try", "Trying an address of your own", Visits},
	{"pricing", "Pricing", Visits},
	{"api", "The API", Callers},
	{"mcp", "MCP, asked from an AI app", Callers},
	{"badge", "Badges and widgets on other sites", Callers},
	{"feed", "RSS feeds", Callers},
}

// VisitKey is the measure of a visit by a person, whatever they did.
const VisitKey = "visit"

// fullKey counts the visitors of a day that were too many to hold.
const fullKey = "full"

// Step is one step of a way through the site.
type Step struct{ Name string }

// Way is a way through the site: the steps one visit can take. A visit counts
// at the furthest step it came to, and so at each before it.
type Way struct {
	Key   string
	Name  string
	Steps []Step
}

// The ways. The last step of each happens later or elsewhere and is read from
// the database: see store.Usage.
var Ways = []Way{
	{"alerts", "Get alerts", []Step{{"Came to the site"}, {"Looked at a service"}, {"Opened alerts"}, {"Signed in, or picked a chat"}, {"Saved an alert"}}},
	{"pay", "Buy a plan", []Step{{"Looked at the prices"}, {"Went to pay"}}},
	{"add", "Add your app", []Step{{"Opened Add your app"}, {"Sent an address"}, {"Got a page"}}},
	{"ai", "Connect an AI app", []Step{{"Opened the page of AI apps"}, {"Opened an app’s page"}, {"Was asked to allow it"}, {"Allowed it"}}},
	{"own", "Watch your own service", []Step{{"Opened Watch"}, {"Tried an address"}, {"Signed in"}, {"Saved it"}}},
}

// StepKey is the measure of a step, counted from 1.
func StepKey(way string, step int) string { return way + "." + string(rune('0'+step)) }

// Keys is every measure, for the day each began to be counted.
func Keys() []string {
	out := []string{VisitKey}
	for _, f := range Features {
		out = append(out, f.Key)
	}

	for _, w := range Ways {
		for i := range w.Steps {
			out = append(out, StepKey(w.Key, i+1))
		}
	}

	return out
}

const (
	wayAlerts = iota
	wayPay
	wayAdd
	wayAI
	wayOwn
	wayCount
)

// move is a step of a way. needs is the step that has to come before it: a
// sign-in is a step on the way to alerts only for who was on that way.
type move struct{ way, step, needs uint8 }

// did is what one request amounts to.
type did struct {
	page     bool // a page a person looks at: it makes a visit
	features uint64
	moves    []move
	calls    uint64 // features used by a program
}

var place = func() map[string]int {
	m := make(map[string]int, len(Features))
	for i, f := range Features {
		m[f.Key] = i
	}

	return m
}()

func bit(keys ...string) uint64 {
	var b uint64
	for _, k := range keys {
		b |= 1 << place[k]
	}

	return b
}

// firsts are the first parts of the addresses that belong to one feature.
var firsts = map[string]string{
	"status": "service", "tools": "list", "incidents": "incidents", "errors": "errors", "down-or-me": "limit",
	"fastest-llm-api": "speed", "fastest": "speed", "latency": "speed", "compare": "compare", "alternatives": "compare",
	"problem-days": "days", "outages": "history", "uptime": "history", "reports": "reports", "map": "map", "affected-by": "map",
	"guides": "guides", "guide": "guides", "use-cases": "guides", "use-case": "guides", "ai": "ai", "docs": "docs", "weekly": "weekly", "add": "add", "watch": "try",
	"pricing": "pricing",
}

// silent are the parts of the site that are never counted, not even as a
// visit: the operators' own, and those where the address says something about
// the person.
var silent = map[string]bool{"admin": true, "human": true, "static": true, "internal": true, "webhooks": true, "og": true, "oauth": true, "alert-email": true, "owner": true, "newsletter": true, "waitlist": true}

// answer is how a request ended.
type answer struct {
	status   int
	html     bool
	location string
}

// led reports whether a form did what it is for: every form of the site that
// did leads on, to a page other than the sign-in, and one that did not shows
// itself again.
func (a answer) led() bool {
	return a.status >= 300 && a.status < 400 && a.location != "/signin" && !strings.HasPrefix(a.location, "/signin?")
}

// read says what a request amounts to. Nothing of the address is kept but
// the feature it belongs to.
func read(method, path string, asked bool, a answer) did {
	first, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if silent[first] {
		return did{}
	}

	// Programs: an answer they got, whatever asked.
	if a.status == http.StatusOK || a.status == http.StatusNotModified {
		switch {
		case first == "api" && strings.HasPrefix(rest, "v1/") && rest != "v1/openapi.json" && !strings.HasPrefix(rest, "v1/checks/"):
			return did{calls: bit("api")}
		case first == "badge", first == "embed", first == "site" && strings.HasSuffix(rest, "/badge.svg"):
			return did{calls: bit("badge")}
		case first == "rss":
			return did{calls: bit("feed")}
		}
	}

	switch method {
	case http.MethodGet:
		return opened(first, rest, asked, a)
	case http.MethodPost:
		return sent(first, rest, a)
	}

	return did{}
}

// opened is a page that was asked for.
func opened(first, rest string, asked bool, a answer) did {
	d := did{page: a.status == http.StatusOK && a.html}

	// Two pages lead on before they are seen.
	switch {
	case first == "alerts" && rest == "" && (d.page || a.led()):
		d.moves = append(d.moves, move{wayAlerts, 3, 0})

		// Only somebody signed in is led on, to their own alerts.
		if !d.page {
			d.moves = append(d.moves, move{wayAlerts, 4, 0})
		}

		return d
	case first == "app" && rest == "billing/checkout" && a.led() && strings.HasPrefix(a.location, "https://"):
		d.moves = append(d.moves, move{wayPay, 2, 0})

		return d
	}

	if !d.page {
		return did{}
	}

	key := firsts[first]

	switch {
	case first == "" && rest == "", first == "app":
	case strings.HasPrefix(first, "is-") && strings.HasSuffix(first, "-down"):
		key = "service"
	case first == "status" && (rest == "" || strings.HasSuffix(rest, "/owner")), first == "oauth":
		key = ""
	}

	if key != "" {
		d.features = bit(key)
	}

	if first == "tools" && asked {
		d.features |= bit("search")
	}

	// Where the short address shows its own page, it is the page of alerts.
	if first == "start" && rest == "" {
		d.moves = append(d.moves, move{wayAlerts, 3, 0})
	}

	switch key {
	case "service":
		d.moves = append(d.moves, move{wayAlerts, 2, 0})
	case "pricing":
		d.moves = append(d.moves, move{wayPay, 1, 0})
	case "add":
		if rest == "" {
			d.moves = append(d.moves, move{wayAdd, 1, 0})
		} else {
			// The answer about an address: sending it was counted.
			d.features = 0
		}
	case "ai":
		step := uint8(1)
		if rest != "" {
			step = 2
		}

		d.moves = append(d.moves, move{wayAI, step, 0})
	case "try":
		// Opening the page is a step, and trying an address is the feature.
		d.features = 0
		d.moves = append(d.moves, move{wayOwn, 1, 0})
	}

	return d
}

// sent is a form that was sent.
func sent(first, rest string, a answer) did {
	ok := a.led()

	switch {
	case first == "report" && !strings.HasSuffix(rest, "/undo") && (ok || a.status == http.StatusOK):
		return did{features: bit("tell")}
	case first == "add" && rest == "" && ok && a.status != http.StatusTemporaryRedirect:
		return did{features: bit("add"), moves: []move{{wayAdd, 2, 0}}}
	// "Alert me" on the overview saves one too.
	case first == "app" && (rest == "alerts" || rest == "start/services") && ok:
		return did{moves: []move{{wayAlerts, 5, 0}}}
	case first == "app" && rest == "services" && ok:
		return did{moves: []move{{wayOwn, 4, 0}}}
	}

	return did{}
}

// Events that a request alone does not show; see Counter.Did.
const (
	SignedIn    = "signed_in"
	Tried       = "address_tried"
	AlertsSet   = "alerts_connected" // without an account
	PageMade    = "page_made"
	AppAsked    = "app_asked"
	AppAllowed  = "app_connected"
	ServiceKept = "private_service_added"
)

var events = map[string]did{
	SignedIn:    {moves: []move{{wayAlerts, 4, 3}, {wayOwn, 3, 2}}},
	Tried:       {features: bit("try"), moves: []move{{wayOwn, 2, 0}}},
	AlertsSet:   {moves: []move{{wayAlerts, 5, 0}}},
	PageMade:    {moves: []move{{wayAdd, 3, 0}}},
	AppAsked:    {moves: []move{{wayAI, 3, 0}}},
	AppAllowed:  {moves: []move{{wayAI, 4, 0}}},
	ServiceKept: {moves: []move{{wayOwn, 4, 0}}},
}

// touches are what a page's script can say was used, beside that a person is
// there: things that ask nothing of the server.
var touches = map[string]did{"city": {features: bit("city")}}

// bots are parts of a User-Agent that is no person's browser, in lower case:
// search engines, previews, scripts, and the assistants that read a page for
// somebody.
var bots = []string{"bot", "crawl", "spider", "slurp", "preview", "monitor", "curl", "wget", "python", "go-http-client", "headless", "claude-", "gpt", "perplexity", "opensi"}

// browser reports whether an agent can be a person's browser.
func browser(agent string) bool {
	agent = strings.ToLower(agent)

	return strings.HasPrefix(agent, "mozilla/") && !slices.ContainsFunc(bots, func(b string) bool { return strings.Contains(agent, b) })
}

// crawler reports whether a program is one that reads the whole web.
func crawler(agent string) bool {
	agent = strings.ToLower(agent)

	return slices.ContainsFunc([]string{"bot", "crawl", "spider", "slurp", "preview"}, func(b string) bool { return strings.Contains(agent, b) })
}
