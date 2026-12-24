// Package finder looks for the official status page of companies we do not
// watch yet, reads it with the same readers the site uses, and says which
// could be added to the catalog.
//
// It never guesses. A page is a company's only when it is on the company's
// own domain or the company's own site leads to it, and when the page's data
// names the company. What it cannot settle goes to a list for a person.
package finder

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// UserAgent says who is asking.
const UserAgent = "opensi-health/1.0 (+status finder)"

// Limits of a look-up.
const (
	pageLimit = 1 << 20 // a home page
	dataLimit = 4 << 20 // a status document, as the official reader allows
	robotsMax = 256 << 10

	// maxHops is how many moves to another host are followed for one address.
	maxHops = 5

	// clockSlack is how far a feed's clock may run ahead of ours, as the
	// official reader allows.
	clockSlack = 10 * time.Minute

	// FeedFresh is how old the newest entry of a feed may be. A feed that
	// has said nothing for a year may have been left behind, and would read
	// as "operational" for ever.
	FeedFresh = 365 * 24 * time.Hour
)

// Name is one company to look up.
type Name struct {
	Name     string
	Domain   string           // the company's own site, "example.com"
	Category catalog.Category // empty: worked out from the home page
	// Test is why the company belongs here: "A" its product is AI, "B" AI
	// products run on it. A person sets it; empty means it is worked out, and
	// B is never worked out.
	Test string
	// Whole marks a company whose status page covers many places or many
	// products, so an incident in one of them is not all of it being down.
	// A platform under infra is one without saying.
	Whole bool
	// Guessed is set for a name that is not on our own list: its category and
	// AI test are guesses, so a person settles it.
	Guessed bool
}

// Result is what one look at one company found.
type Result struct {
	Name     Name
	Slug     string
	Category catalog.Category
	Test     string
	Format   string
	URL      string // the data
	Page     string // the page a person reads
	State    string // what the page says now
	// Review is why a person has to look. Empty means everything was settled.
	Review string
	// Missing is set when no readable page was found.
	Missing string
}

// OK reports whether the look settled everything.
func (r Result) OK() bool { return r.Review == "" && r.Missing == "" }

// Finder looks companies up.
type Finder struct {
	Client *probe.Client
	Reader probe.Prober // the site's own reader of official pages
	Now    func() time.Time
}

type format struct{ name, path string }

// formats are the addresses to try on a status host, in order: a summary
// says the state outright, a feed has to be read for it.
var formats = []format{
	{"statuspage", "/api/v2/summary.json"}, // incident.io answers here too
	{"instatus", "/summary.json"},
	{"betterstack", "/index.json"},
	{"rss", "/history.rss"},
	{"rss", "/feed.rss"},
	{"rss", "/rss"},
}

// Look looks one company up.
func (f *Finder) Look(ctx context.Context, n Name) Result {
	r := Result{Name: n, Slug: Slug(n.Name), Category: n.Category, Test: n.Test}

	if r.Slug == "" || !publicHost(n.Domain) {
		r.Missing = "no usable name or domain"

		return r
	}

	home, homeAt, homeErr := f.home(ctx, n.Domain)
	hosts := f.candidates(ctx, n.Domain, home, homeAt)

	for _, h := range hosts {
		if f.read(ctx, h, &r) {
			break
		}
	}

	if r.URL == "" {
		if r.Missing == "" {
			r.Missing = "no status page that we can read"
		}

		return r
	}

	if r.Test == "" || r.Category == "" {
		cat, sure := Judge(home)
		if r.Category == "" {
			r.Category = cat
		}

		if r.Test == "" && sure {
			r.Test = "A"
		}
	}

	switch {
	case r.Review != "":
	case r.Test == "":
		r.Review = "not clear that it is AI, runs AI products or connects to assistants"
		if homeErr != nil {
			r.Review = "its own site did not open, so the AI test is open"
		}
	case r.Category == "":
		r.Review = "no clear category"
	case platform(r) && !readsWhole(r.Format):
		r.Review = "a platform's page in this format may read one region as all of it"
	case n.Guessed:
		r.Review = "not on our list: check its category and AI test, then add it to data/finder/names.csv"
	}

	return r
}

// platform reports whether the page is of a whole platform.
func platform(r Result) bool { return r.Category == catalog.CatInfra || r.Name.Whole }

// readsWhole reports whether the catalog can mark a source of this format as
// the page of a whole platform (OfficialSpec.Whole).
func readsWhole(format string) bool {
	return format == "statuspage" || format == "incidentio" || format == "rss"
}

// sharedStatus are hosts that serve many companies' status pages, one under
// each first part of the path.
var sharedStatus = map[string]bool{"statuspage.incident.io": true}

// siteOf is what tells one status page from another: the host, and on a
// shared host the first part of the path as well. "" when there is none.
func siteOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}

	h := strings.ToLower(u.Host)
	if !sharedStatus[h] {
		return h
	}

	first, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")

	return h + "/" + first
}

// host is a status page's address and how we came to it.
type host struct {
	base   string // scheme and host, and on a shared host the company's path
	reason string
}

// candidates are the hosts that are the company's by its own doing: a page
// under its own domain, where that sends us, and what its home page links to.
// An address made up from the name ("example.statuspage.io") is never tried:
// it could be anybody's.
func (f *Finder) candidates(ctx context.Context, domain, home, homeAt string) []host {
	var out []host

	seen := map[string]bool{}
	add := func(raw, why string) {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || !publicHost(u.Host) || u.Scheme != "https" {
			return
		}

		// A shared host with no path is its owner's page, not the company's.
		site := siteOf(raw)
		if seen[site] || strings.HasSuffix(site, "/") {
			return
		}

		seen[site] = true

		base := u.Host
		if _, first, ok := strings.Cut(site, "/"); ok {
			base += "/" + first
		}

		out = append(out, host{u.Scheme + "://" + base, why})
	}

	served := domain
	if u, err := url.Parse(homeAt); err == nil && u.Host != "" {
		served = u.Host
	} else {
		homeAt = "https://" + domain
	}

	// A link is read from where the home page was served.
	for _, l := range statusLinks(home, homeAt) {
		if !sameHost(l, domain) && !sameHost(l, served) {
			add(l, "linked from its home page")
		}
	}

	// A status address that ends on the company's own site is no status page:
	// it was moved there, or every name under the domain serves that site.
	own := "https://status." + domain
	if to := f.lands(ctx, own); to != "" && !sameHost(to, domain) && !sameHost(to, served) {
		add(to, "its status address")
	}

	return out
}

// lands follows an address and gives where it ends, or "". An address whose
// robots.txt asks us not to open it is still where it ends.
func (f *Finder) lands(ctx context.Context, raw string) string {
	resp, release, err := f.visit(ctx, raw, true)

	var no stayOut
	if errors.As(err, &no) {
		return no.at
	}

	if err != nil {
		return ""
	}
	defer release()

	if resp.StatusCode != http.StatusOK {
		return ""
	}

	return resp.Request.URL.String()
}

// home reads the company's home page and says where it was served from.
func (f *Finder) home(ctx context.Context, domain string) (page, at string, err error) {
	resp, release, err := f.visit(ctx, "https://"+domain+"/", true)
	if err != nil {
		return "", "", err
	}
	defer release()

	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	b, err := io.ReadAll(io.LimitReader(resp.Body, pageLimit))

	return string(b), resp.Request.URL.String(), err
}

// stayOut is an address that robots.txt asks us not to open.
type stayOut struct{ at string }

func (s stayOut) Error() string { return "its robots.txt asks us not to" }

// visit asks for a page and goes where it says it has moved. The shared
// client stays on the host it was asked for, so a move to another host is
// followed here: at most maxHops times, https only, to a public name, each
// time as a new request that says who we are and nothing else. With rules
// set, the robots.txt of the host about to serve the page is read first.
func (f *Finder) visit(ctx context.Context, raw string, rules bool) (*http.Response, func(), error) {
	for hop := 0; hop <= maxHops; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return nil, nil, err
		}

		if req.URL.Scheme != "https" || !publicHost(req.URL.Host) {
			return nil, nil, fmt.Errorf("%q is not a public https address", raw)
		}

		if rules {
			ok, err := f.robots(ctx, "https://"+req.URL.Host, req.URL.RequestURI())
			if err != nil {
				return nil, nil, err
			}

			if !ok {
				return nil, nil, stayOut{raw}
			}
		}

		req.Header.Set("User-Agent", UserAgent)

		resp, release, err := f.Client.Do(req)
		if err != nil {
			return nil, nil, err
		}

		to := resp.Header.Get("Location")
		if !moved(resp.StatusCode) || to == "" {
			// The client follows a move within the host by itself.
			if rules && resp.Request.URL.String() != req.URL.String() {
				return f.landed(ctx, resp, release)
			}

			return resp, release, nil
		}

		next, err := resp.Request.URL.Parse(to)

		release()

		if err != nil {
			return nil, nil, err
		}

		raw = next.String()
	}

	return nil, nil, errors.New("it moved too many times")
}

// landed holds back a page the client was moved to until robots.txt has been
// read for its path. The page is taken in first and the host's slot given
// back, so that asking for robots.txt cannot wait on it.
func (f *Finder) landed(ctx context.Context, resp *http.Response, release func()) (*http.Response, func(), error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, pageLimit))

	release()

	if err != nil {
		return nil, nil, err
	}

	at := resp.Request.URL

	ok, err := f.robots(ctx, "https://"+at.Host, at.RequestURI())
	if err != nil {
		return nil, nil, err
	}

	if !ok {
		return nil, nil, stayOut{at.String()}
	}

	resp.Body = io.NopCloser(bytes.NewReader(body))

	return resp, func() {}, nil
}

func moved(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}

	return false
}

// read tries the formats on one host. It reports whether it found data, and
// fills r with it, sure or not.
func (f *Finder) read(ctx context.Context, h host, r *Result) bool {
	for _, fm := range formats {
		target := h.base + fm.path

		if !f.readable(ctx, target) {
			r.Missing = "its robots.txt keeps programs out of the data"

			continue
		}

		body, at, err := f.get(ctx, target, dataLimit)
		if err != nil || !sameSite(at, target) {
			continue
		}

		// Moved within the host: the rules are for the path that answered.
		if at != target && !f.readable(ctx, at) {
			r.Missing = "its robots.txt keeps programs out of the data"

			continue
		}

		m := &catalog.Monitor{ID: catalog.Hash("finder", target), Kind: catalog.KindOfficial, Mode: catalog.ModeOfficial, Target: target, Format: fm.name}

		got := f.Reader.Probe(ctx, m)
		if got.Class != probe.OK || got.Official == nil {
			continue
		}

		title, pageURL := titleOf(fm.name, body)
		r.URL, r.Page, r.Format, r.State, r.Missing = target, h.base, fm.name, got.Official.State, ""

		// The two hosts share one address and one reader; only the label
		// differs, and Atlassian's is the one that carries a time zone.
		if fm.name == "statuspage" && !strings.Contains(string(body), `"time_zone"`) {
			r.Format = "incidentio"
		}

		r.Review = f.doubt(r.Name, fm.name, title, pageURL, got.Official.State, body)

		return true
	}

	return false
}

// readable reports whether robots.txt allows a data document's path.
func (f *Finder) readable(ctx context.Context, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}

	return f.allowed(ctx, "https://"+u.Host, u.RequestURI())
}

// doubt is the reason a page that was read is still a person's to settle.
func (f *Finder) doubt(n Name, format, title, pageURL, state string, body []byte) string {
	if !names(title, n) {
		if partly(title, n) {
			return fmt.Sprintf("the page is %s's; does it cover %s?", owner(title), n.Name)
		}

		if !names(pageURL, n) {
			return fmt.Sprintf("the page calls itself %q", clip(title))
		}
	}

	if state == probe.OfficialUnknown || state == "" {
		return "the page answered and its state is not one we know"
	}

	if format != "rss" {
		return ""
	}

	// A blog has a feed too, and it would read as "operational".
	if !statusFeed(title, body) {
		return "the feed does not read like a status feed: it may be a blog or a list of releases"
	}

	newest := newestEntry(body, f.Now())

	switch {
	case newest.IsZero():
		return "the feed has no dated entry, so it may not be in use"
	case f.Now().Sub(newest) > FeedFresh:
		return "the feed's newest entry is over a year old"
	}

	return ""
}

var (
	statusTitle = regexp.MustCompile(`(?i)\b(status|incidents?|uptime)\b`)
	// The step of an incident as status pages write it: a label on its own in
	// bold, or at the start of a line before a dash or a colon. The same words
	// inside a sentence are a blog's too.
	incidentUpdate = regexp.MustCompile(`(?im)(<(b|strong)>\s*(status:\s*)?|^\s*(status:\s*)?)` +
		`(investigating|identified|monitoring|resolved|scheduled|in progress|completed)\s*(</(b|strong)>|[-:\x{2013}])`)
)

// statusFeed reports whether a feed says it is about status, by its title or
// by an entry worded as an incident's update.
func statusFeed(title string, body []byte) bool {
	if statusTitle.MatchString(title) {
		return true
	}

	type entry struct {
		Title   string `xml:"title"`
		Summary string `xml:"summary"`
		Text    string `xml:"description"`
		Content struct {
			XML string `xml:",innerxml"`
		} `xml:"content"`
		Encoded string `xml:"http://purl.org/rss/1.0/modules/content/ encoded"`
	}

	var f struct {
		Items   []entry `xml:"channel>item"`
		Entries []entry `xml:"entry"`
	}

	if xml.Unmarshal(body, &f) != nil {
		return false
	}

	for _, e := range append(f.Items, f.Entries...) {
		said := strings.Join([]string{e.Title, e.Summary, e.Text, e.Content.XML, e.Encoded}, "\n")
		if incidentUpdate.MatchString(html.UnescapeString(said)) {
			return true
		}
	}

	return false
}

// get reads a data document. It has to be served by the host asked: the
// shared client does not leave it, and a move elsewhere is the answer itself.
func (f *Finder) get(ctx context.Context, raw string, limit int64) (body []byte, at string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, "", err
	}

	req.Header.Set("User-Agent", UserAgent)

	resp, release, err := f.Client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer release()

	at = resp.Request.URL.String()
	if !publicHost(resp.Request.URL.Host) {
		return nil, "", errors.New("it leads to a private address")
	}

	if resp.StatusCode != http.StatusOK {
		return nil, at, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	body, err = io.ReadAll(io.LimitReader(resp.Body, limit))

	return body, at, err
}

// publicHost refuses an address that is no company's: a bare word, an IP
// address, a local name. The names come from open lists, so they are not
// trusted.
func publicHost(h string) bool {
	if strings.ContainsAny(h, "/@? ") || strings.Contains(h, ":") || !strings.Contains(h, ".") {
		return false
	}

	low := strings.ToLower(strings.TrimSuffix(h, "."))

	// A public name ends in letters: a number there is another way to write
	// an address, and one label alone is a local name.
	end := low[strings.LastIndex(low, ".")+1:]
	if !strings.Contains(low, ".") || end == "" || end[0] < 'a' || end[0] > 'z' {
		return false
	}

	return net.ParseIP(low) == nil && !strings.HasSuffix(low, ".local") && !strings.HasSuffix(low, ".internal") && !strings.HasSuffix(low, ".localhost")
}

// allowed reports whether robots.txt lets us read a path of a host.
func (f *Finder) allowed(ctx context.Context, base, path string) bool {
	ok, err := f.robots(ctx, base, path)

	return err == nil && ok
}

// robots reads robots.txt for the rules that apply to us, from
// where it has moved to if it has. A file that is not there allows; one that
// cannot be read does not, and err says it could not be asked for at all.
func (f *Finder) robots(ctx context.Context, base, path string) (bool, error) {
	resp, release, err := f.visit(ctx, base+"/robots.txt", false)
	if err != nil {
		return false, err
	}
	defer release()

	switch {
	case resp.StatusCode >= 500:
		return false, nil
	case resp.StatusCode != http.StatusOK:
		return true, nil
	}

	b, err := io.ReadAll(io.LimitReader(resp.Body, robotsMax))
	if err != nil {
		return false, err
	}

	return RobotsAllow(string(b), path), nil
}

// robotsName is the name a robots.txt group can call us by.
const robotsName = "opensi-health"

// RobotsAllow reports whether a robots.txt allows us a path. The group that
// names us decides if there is one, else the rules for every program ("*").
// The longest rule that matches decides, and an even match allows.
func RobotsAllow(robots, path string) bool {
	type rules struct {
		best  int
		allow bool
		named bool // a group of this name is there
	}

	ours, all := rules{best: -1, allow: true}, rules{best: -1, allow: true}
	forUs, forAll, inAgents := false, false, false

	// A file may open with a byte-order mark, and may end its lines with CR
	// alone.
	robots = strings.ReplaceAll(strings.TrimPrefix(robots, "\ufeff"), "\r", "\n")

	for _, line := range strings.Split(robots, "\n") {
		line, _, _ = strings.Cut(line, "#")

		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}

		key, val = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(val)

		switch key {
		case "user-agent":
			if !inAgents {
				forUs, forAll = false, false
			}

			inAgents = true
			forAll = forAll || val == "*"

			if token, _, _ := strings.Cut(val, "/"); strings.EqualFold(token, robotsName) {
				forUs, ours.named = true, true
			}
		case "allow", "disallow":
			inAgents = false

			if val == "" || !robotsMatch(val, path) {
				continue
			}

			for _, g := range []struct {
				in bool
				r  *rules
			}{{forUs, &ours}, {forAll, &all}} {
				if n := len(val); g.in && (n > g.r.best || (n == g.r.best && key == "allow")) {
					g.r.best, g.r.allow = n, key == "allow"
				}
			}
		default:
			inAgents = false
		}
	}

	if ours.named {
		return ours.allow
	}

	return all.allow
}

func robotsMatch(rule, path string) bool {
	end := strings.HasSuffix(rule, "$")
	parts := strings.Split(strings.TrimSuffix(rule, "$"), "*")

	if !strings.HasPrefix(path, parts[0]) {
		return false
	}

	rest := path[len(parts[0]):]
	mid := parts[1:]

	// With "$" the last part ends the path, wherever else it is found too.
	last := ""
	if end {
		if len(mid) == 0 {
			return rest == ""
		}

		last, mid = mid[len(mid)-1], mid[:len(mid)-1]
	}

	for _, p := range mid {
		i := strings.Index(rest, p)
		if i < 0 {
			return false
		}

		rest = rest[i+len(p):]
	}

	return strings.HasSuffix(rest, last)
}

var linkRE = regexp.MustCompile(`(?is)<a\s[^>]*href\s*=\s*["']([^"'\s>]+)["'][^>]*>(.*?)</a>`)

// statusLinks are the links of a page that lead to a status page: the host
// says status, or the link's words do.
func statusLinks(home, base string) []string {
	b, err := url.Parse(base)
	if err != nil {
		return nil
	}

	var out []string

	for _, m := range linkRE.FindAllStringSubmatch(home, -1) {
		u, err := b.Parse(m[1])
		if err != nil || u.Host == "" {
			continue
		}

		words := strings.ToLower(strings.Join(strings.Fields(tagRE.ReplaceAllString(m[2], " ")), " "))

		switch words {
		case "status", "system status", "service status", "status page", "api status", "platform status":
		default:
			if !strings.HasPrefix(u.Host, "status.") {
				continue
			}
		}

		out = append(out, u.String())
	}

	return out
}

var tagRE = regexp.MustCompile(`<[^>]*>`)

func sameHost(raw, domain string) bool {
	u, err := url.Parse(raw)

	return err == nil && strings.TrimPrefix(u.Host, "www.") == strings.TrimPrefix(domain, "www.")
}

func sameSite(a, b string) bool {
	x, err1 := url.Parse(a)
	y, err2 := url.Parse(b)

	return err1 == nil && err2 == nil && x.Host == y.Host && siteOf(a) == siteOf(b)
}

// titleOf is what a status document calls itself, and the address it gives.
func titleOf(format string, body []byte) (name, link string) {
	switch format {
	case "rss":
		var f struct {
			RSS  string `xml:"channel>title"`
			Atom string `xml:"title"`
		}

		_ = xml.Unmarshal(body, &f)

		return strings.TrimSpace(f.RSS + f.Atom), ""
	case "betterstack":
		var b struct {
			Data struct {
				Attributes struct {
					Name string `json:"company_name"`
					URL  string `json:"company_url"`
				} `json:"attributes"`
			} `json:"data"`
		}

		_ = json.Unmarshal(body, &b)

		return b.Data.Attributes.Name, b.Data.Attributes.URL
	}

	var p struct {
		Page struct {
			Name string `json:"name"`
		} `json:"page"`
		Title string `json:"page_title"`
	}

	_ = json.Unmarshal(body, &p)

	return p.Page.Name + p.Title, ""
}

// names reports whether a title, or an address the page gives as the
// company's, is this company. The page's own address is not evidence: it
// says "status" for everybody.
func names(s string, n Name) bool {
	if s == "" {
		return false
	}

	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return strings.TrimPrefix(strings.ToLower(u.Host), "www.") == strings.TrimPrefix(strings.ToLower(n.Domain), "www.")
	}

	title := strings.Fields(words(strings.ReplaceAll(s, "'s", "")))

	// The whole name, as words of the title, or written as one or as several.
	full := squash(n.Name)
	if len(full) < 2 {
		return false
	}

	if strings.Contains(" "+strings.Join(title, " ")+" ", " "+words(n.Name)+" ") || run(title, full) {
		return true
	}

	// "Acme AI" is "Acme" on its own page as often as not, and the domain may
	// say how a name is written. Then the title says nothing else: "Acme
	// Protocol" is another company.
	rest := ""

	for _, w := range title {
		if !generic[w] {
			rest += w
		}
	}

	short := squash(strings.TrimSuffix(strings.TrimSuffix(n.Name, ".ai"), " AI"))
	if len(short) > 1 && rest == short {
		return true
	}

	label := labelOf(n.Domain)

	bare := label
	for _, p := range []string{"get", "use", "try"} {
		bare = strings.TrimPrefix(strings.TrimPrefix(bare, p+"-"), p)
		if bare != label {
			break
		}
	}

	ours := func(l string) bool { return l == short || strings.TrimSuffix(l, "ai") == short }

	return len(short) > 1 && (ours(squash(label)) || ours(squash(bare))) && (rest == squash(label) || rest == squash(bare))
}

// generic are the words a status page puts around a company's name.
var generic = map[string]bool{
	"ai": true, "api": true, "inc": true, "the": true, "status": true, "page": true, "system": true, "systems": true,
	"service": true, "services": true, "uptime": true, "health": true, "incident": true, "incidents": true, "history": true,
}

// partly reports whether a title holds some of the name, or the name the
// domain goes by, as a word: a parent's page, or a namesake's.
func partly(title string, n Name) bool {
	said := " " + words(title) + " "

	for _, w := range append(strings.Fields(words(n.Name)), labelOf(n.Domain)) {
		if len(w) > 2 && !generic[w] && strings.Contains(said, " "+w+" ") {
			return true
		}
	}

	return false
}

var titleTail = regexp.MustCompile(`(?i)([\s|:\x{2013}\x{2014}-]+(system |service )?(status( page)?|incident history))+\s*$`)

// owner is a page's title without the words that only say it is a status page.
func owner(title string) string {
	return clip(strings.TrimSuffix(titleTail.ReplaceAllString(title, ""), "'s"))
}

func labelOf(domain string) string {
	label, _, _ := strings.Cut(strings.TrimPrefix(strings.ToLower(domain), "www."), ".")

	return label
}

func squash(s string) string { return strings.ReplaceAll(words(s), " ", "") }

// run reports whether some words of a title, one after another, spell want.
func run(title []string, want string) bool {
	for i := range title {
		got := ""

		for _, w := range title[i:] {
			if got += w; got == want {
				return true
			}

			if len(got) >= len(want) {
				break
			}
		}
	}

	return false
}

var notWord = regexp.MustCompile(`[^a-z0-9]+`)

func words(s string) string {
	return strings.TrimSpace(notWord.ReplaceAllString(strings.ToLower(s), " "))
}

func clip(s string) string {
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "…"
	}

	return s
}

// Slug is a name as the catalog writes it.
func Slug(name string) string {
	return strings.ReplaceAll(words(strings.ReplaceAll(name, "'", "")), " ", "-")
}

var feedDates = []string{
	time.RFC1123Z, time.RFC1123, time.RFC3339, time.RFC822Z, time.RFC822,
	"Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST", "Mon, 02 Jan 2006 15:04:05 Z",
}

// newestEntry is the date of a feed's newest entry that has begun, or zero.
// The official reader leaves out entries dated later than now, so they say
// nothing about whether the feed is in use.
func newestEntry(body []byte, now time.Time) (newest time.Time) {
	var f struct {
		Items []struct {
			Date string `xml:"pubDate"`
		} `xml:"channel>item"`
		Entries []struct {
			Updated   string `xml:"updated"`
			Published string `xml:"published"`
		} `xml:"entry"`
	}

	if xml.Unmarshal(body, &f) != nil {
		return newest
	}

	var raw []string
	for _, i := range f.Items {
		raw = append(raw, i.Date)
	}

	for _, e := range f.Entries {
		if e.Updated == "" {
			e.Updated = e.Published
		}

		raw = append(raw, e.Updated)
	}

	for _, s := range raw {
		for _, l := range feedDates {
			if t, err := time.Parse(l, strings.TrimSpace(s)); err == nil {
				if t.After(newest) && !t.After(now.Add(clockSlack)) {
					newest = t
				}

				break
			}
		}
	}

	return newest
}
