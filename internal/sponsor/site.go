package sponsor

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/sites"
)

// The check of a sponsor's website. No person looks at it, so whatever can't be
// checked does not pass.

// Fault says what a failed check means.
type Fault uint8

// The faults.
const (
	// Unsure: we could not look, and it may be us. It says nothing of the site.
	Unsure Fault = iota + 1
	// Closed: the website does not open for us.
	Closed
	// Refused: it is one that can't have the sign.
	Refused
)

// Problem is a check that did not pass, in words its sender reads. It holds
// what to do about it.
type Problem struct {
	Fault Fault
	Text  string
}

func (p *Problem) Error() string { return p.Text }

func problem(f Fault, text string) *Problem { return &Problem{Fault: f, Text: text} }

// Site is what a check read of a website that passed.
type Site struct {
	// URL is what the sign opens: the address as typed, or where it leads when
	// that is another website, without what follows a question mark.
	URL, Host string
	// Name is what it calls itself, as a proposal.
	Name string
	// Body is the home page of its host, for the tag of its owner. It is empty
	// when that leads to another host.
	Body []byte

	icons []icon
	said  string // all its words, to find a name in
}

type icon struct {
	url  string
	side int
}

// Checker looks at websites. All of it is about what somebody typed, so Ask
// must be a client that refuses an address inside our own network.
type Checker struct {
	Ask sites.Asker
	// Tracked names the service of ours that a host belongs to, or whose name
	// it has in it.
	Tracked func(host string) (name string, own, ok bool)
	// Named names the service of ours, or the well-known company, that a name on
	// the sign of a host can be taken for.
	Named func(name, host string) (string, bool)
	// Logos are the logos this site shows, by the name of what they stand for.
	Logos func() map[string][]Mark

	slots, own chan struct{}
}

// NewChecker builds one.
func NewChecker(c Checker) *Checker {
	c.slots, c.own = make(chan struct{}, checksAtOnce), make(chan struct{}, 1)

	return &c
}

const (
	checksAtOnce = 2                // each holds pages and pictures of others in memory
	checkTime    = 30 * time.Second // for the pages of one website
	slotTime     = 10 * time.Second // that somebody waits for others
	filterTime   = 10 * time.Second
	maxAddress   = 300 // of a sign, in signs
	maxHops      = 3   // other websites one may lead to
	maxIcons     = 5   // pictures of a site that are tried
	maxSaid      = 200 << 10
	minSaid      = 20 // letters a page has to say
)

// elsewhere are places where many people have a page. None can be shown to be
// somebody's own, so the form says it at once.
var elsewhere = map[string]string{
	"t.me": "a chat", "telegram.me": "a chat", "telegram.org": "a chat", "discord.gg": "a chat", "discord.com": "a chat", "wa.me": "a chat", "whatsapp.com": "a chat",
	"signal.group": "a chat", "signal.me": "a chat", "slack.com": "a chat", "m.me": "a chat", "line.me": "a chat",
	"bit.ly": "a short link", "tinyurl.com": "a short link", "t.co": "a short link", "goo.gl": "a short link", "ow.ly": "a short link", "is.gd": "a short link",
	"buff.ly": "a short link", "rebrand.ly": "a short link", "cutt.ly": "a short link", "shorturl.at": "a short link", "lnkd.in": "a short link", "dub.sh": "a short link",
	"youtu.be": "a page on another website", "youtube.com": "a page on another website", "x.com": "a page on another website", "twitter.com": "a page on another website",
	"facebook.com": "a page on another website", "instagram.com": "a page on another website", "linkedin.com": "a page on another website", "tiktok.com": "a page on another website",
	"reddit.com": "a page on another website", "threads.net": "a page on another website", "github.com": "a page on another website", "gitlab.com": "a page on another website",
	"linktr.ee": "a page on another website", "producthunt.com": "a page on another website", "apps.apple.com": "a page on another website",
	"play.google.com": "a page on another website", "sites.google.com": "a page on another website", "docs.google.com": "a page on another website",
	"forms.gle": "a page on another website", "notion.so": "a page on another website", "etsy.com": "a page on another website", "amazon.com": "a page on another website",
}

func placed(host string) (string, bool) {
	for h := host; h != ""; {
		if what, ok := elsewhere[h]; ok {
			return what, true
		}

		_, rest, ok := strings.Cut(h, ".")
		if !ok {
			break
		}

		h = rest
	}

	return "", false
}

// Look checks a website for somebody who waits.
func (c *Checker) Look(ctx context.Context, address string) (Site, *Problem) {
	return c.look(ctx, c.slots, address, "")
}

// Still is Look for the website of an order: it has to stay at the domain of its
// address.
func (c *Checker) Still(ctx context.Context, address string) (Site, *Problem) {
	return c.look(ctx, c.slots, address, domainOf(address))
}

// Again is Still for the job that looks at the websites of signs. Visitors can't
// take its turn.
func (c *Checker) Again(ctx context.Context, address string) (Site, *Problem) {
	return c.look(ctx, c.own, address, domainOf(address))
}

func domainOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}

	domain, _ := netguard.Domain(strings.ToLower(u.Hostname()))

	return domain
}

func (c *Checker) look(outer context.Context, slots chan struct{}, address, stay string) (Site, *Problem) {
	turn := time.NewTimer(slotTime)
	defer turn.Stop()

	busy := problem(Unsure, "Many websites are being checked just now. Please try again in a minute.")

	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-turn.C:
		return Site{}, busy
	case <-outer.Done():
		return Site{}, busy
	}

	ctx, cancel := context.WithTimeout(outer, checkTime)
	defer cancel()

	site, p := c.follow(ctx, outer, address, stay)

	// What counts for a page counts for the home page of its host too: many
	// people can have a page at one.
	if u, err := url.Parse(site.URL); p == nil && err == nil && u.Path != "" {
		var home Site

		if home, p = c.follow(ctx, outer, "https://"+site.Host, ""); p == nil {
			site.Body = nil

			if home.Host == site.Host {
				site.Body, site.said = home.Body, site.said+home.said
			}
		}
	}

	// The time that a website takes is its own fault, a stop of ours is not.
	if p != nil && outer.Err() != nil {
		return Site{}, busy
	}

	return site, p
}

// follow checks a website, and each that it leads to. With stay it may lead to no
// other domain, and that is told before anything is asked about the other one.
func (c *Checker) follow(ctx, outer context.Context, address, stay string) (Site, *Problem) {
	for range maxHops + 1 {
		site, next, p := c.page(ctx, outer, address)
		if p != nil || next == "" {
			return site, p
		}

		if to := domainOf(next); stay != "" && to != stay {
			return Site{}, problem(Refused, stay+" leads to another website now, "+to+".")
		}

		address = next
	}

	return Site{}, problem(Closed, "That address leads from one website to the next. Type the one it ends at.")
}

// page checks one website. next is another one that it leads to. The filter's
// time is counted apart from the website's.
func (c *Checker) page(ctx, outer context.Context, address string) (site Site, next string, _ *Problem) {
	u, err := url.Parse(address)

	switch {
	case err != nil:
		return site, "", problem(Refused, "Type the address of your website, like https://acme.com.")
	case len(address) > maxAddress:
		return site, "", problem(Refused, "That address leads to one with over 300 characters. Type a shorter one.")
	}

	host := strings.ToLower(u.Hostname())

	if p := c.mayBe(host); p != nil {
		return site, "", p
	}

	a := c.Ask.Get(ctx, address, netguard.Ask{Body: netguard.MaxBody, Follow: netguard.MaxFollow, Accept: "text/html"})

	switch {
	case a.Reason == netguard.Stopped:
		return site, "", problem(Closed, host+" took too long to answer.")
	case a.Reason != netguard.Answered:
		return site, "", problem(Closed, "We can’t open "+host+". "+a.Reason.Text())
	case a.Next != "":
		return site, plain(a.Next), nil
	case a.Challenged, a.Code == http.StatusUnauthorized, a.Code == http.StatusForbidden, a.Code == http.StatusTooManyRequests:
		return site, "", problem(Closed, host+" turned our check away (answer "+strconv.Itoa(a.Code)+"). Let a visitor whose name begins with “opensi-health” open your home page, then try again.")
	case a.Code >= 300 && a.Code < 400:
		return site, "", problem(Closed, host+" leads to an address that isn’t a public website over https.")
	case a.Code != http.StatusOK:
		return site, "", problem(Closed, host+" answers with an error ("+strconv.Itoa(a.Code)+").")
	}

	// A redirect may have ended at another name of the same domain. That can be
	// somebody else's, so it is looked at as one: only "www" changes nothing.
	if a.Host != "" && bare(a.Host) != bare(host) {
		return site, plain(a.At), nil
	}

	r := readPage(a.Body, a.Type, address, a.Host)

	if r.refresh != "" {
		if to := plain(r.refresh); to != plain(address) && strings.HasPrefix(to, "https://") {
			return site, to, nil
		}
	}

	if len(letters(r.title+r.about+r.text)) < minSaid {
		return site, "", problem(Closed, "We can open "+host+", but its home page has no words we can read. Give it a title and a description that show without scripts.")
	}

	if kind := Banned(r.title, r.about, r.text); kind != "" {
		return site, "", problem(Refused, "The home page of "+host+" reads like "+kind+". We don’t put up signs for that.")
	}

	listed, cancel := context.WithTimeout(outer, filterTime)
	defer cancel()

	for _, name := range hosts(host, a.Host) {
		harmful, ok := sites.Harmful(listed, c.Ask, name)

		switch {
		case !ok:
			return site, "", problem(Unsure, "The list of harmful websites did not answer, so the check isn’t done. Please try again in a minute.")
		case harmful:
			return site, "", problem(Refused, name+" is on Cloudflare’s list of harmful or adult websites. We don’t put up signs for those.")
		}
	}

	return Site{
		URL: plain(address), Host: host, Name: r.name(host), Body: a.Body, icons: r.icons,
		said: letters(r.title + r.site + r.about + r.text + host),
	}, "", nil
}

func bare(host string) string { return strings.TrimPrefix(host, "www.") }

func hosts(a, b string) []string {
	if b == "" || b == a {
		return []string{a}
	}

	return []string{a, b}
}

// askUs ends a refusal for a name, which may be wrong: nothing of a refused
// website is stored.
const askUs = " If it is yours, tell us through Talk to us, at /contact."

// mayBe holds what is known of a name before it is asked.
func (c *Checker) mayBe(host string) *Problem {
	if sites.TooLong(host) {
		return problem(Refused, "The name of that website is too long. Type a shorter one.")
	}

	name, own, ok := c.Tracked(host)

	switch {
	case ok && own:
		return problem(Refused, "We track "+name+", so it can’t sponsor the city: nobody whose status we show can pay us.")
	case ok:
		return problem(Refused, "The address "+host+" has the name of "+name+" in it. A sign must not be taken for "+name+"’s."+askUs)
	}

	if what, ok := placed(host); ok {
		return problem(Refused, "That is "+what+". Type the address of your own website.")
	}

	return nil
}

// plain is an address without what follows a question mark.
func plain(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}

	u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""

	return strings.TrimSuffix(u.String(), "/")
}

// NameProblem says what is wrong with a name for a sign: it is a service's we
// track, or the website doesn't have it. nil is nothing.
func (c *Checker) NameProblem(site Site, name string) *Problem {
	if known, ok := c.Named(name, site.Host); ok {
		return problem(Refused, "That name can be taken for "+known+", so a sign can’t have it."+askUs)
	}

	if n := letters(name); n == "" || !strings.Contains(site.said, n) {
		return problem(Refused, "We don’t find “"+name+"” on the home page of "+site.Host+". Type the name as it stands there.")
	}

	return nil
}

// LogoProblem says whether a logo, as Logo made it, is a copy of one that this
// site shows for a service.
func (c *Checker) LogoProblem(logo []byte) *Problem {
	these := LogoMarks(logo)

	of := ""

	// A company with several entries has one logo for them: name the shortest.
	for name, those := range c.Logos() {
		if Copied(these, those) && (of == "" || len(name) < len(of) || len(name) == len(of) && name < of) {
			of = name
		}
	}

	if of != "" {
		return problem(Refused, "That is the logo of "+of+", which we track, or too close to it. Send your own.")
	}

	return nil
}

// FindLogo reads the logo a website declares, the best first, and gives our own
// picture of it. It is nil when there is none that will do.
func (c *Checker) FindLogo(ctx context.Context, site Site) []byte {
	ctx, cancel := context.WithTimeout(ctx, checkTime/2)
	defer cancel()

	for i, at := range site.icons {
		if i == maxIcons || ctx.Err() != nil {
			break
		}

		a := c.Ask.Get(ctx, at.url, netguard.Ask{Body: netguard.MaxBody, Follow: netguard.MaxFollow, Accept: "image/png,image/webp,image/jpeg,image/x-icon"})
		if a.Reason != netguard.Answered || a.Code != http.StatusOK || a.Cut {
			continue
		}

		logo, err := Logo(insideIcon(a.Body))
		if err == nil && c.LogoProblem(logo) == nil {
			return logo
		}
	}

	return nil
}

// insideIcon takes the largest PNG out of a favicon.ico, which is a case that
// holds pictures of several sizes. Any other file stays as it is.
func insideIcon(b []byte) []byte {
	if len(b) < 6 || !bytes.HasPrefix(b, []byte{0, 0, 1, 0}) {
		return b
	}

	var best []byte

	for i := range int(b[4]) {
		at := 6 + 16*i
		if at+16 > len(b) {
			break
		}

		n := func(p int) int { return int(b[p]) | int(b[p+1])<<8 | int(b[p+2])<<16 | int(b[p+3])<<24 }
		size, from := n(at+8), n(at+12)

		if size > len(best) && from >= 0 && size > 0 && from <= len(b)-size && bytes.HasPrefix(b[from:], []byte("\x89PNG")) {
			best = b[from : from+size]
		}
	}

	return best
}

// read is what is taken from a home page.
type read struct {
	title, site, about, text, refresh string
	icons                             []icon
}

func letters(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}

		return -1
	}, s)
}

// name is what the page calls itself: its own word for it, the part of its
// title that is in its address, or that address.
func (r read) name(host string) string {
	fits := func(s string) bool { n := len([]rune(s)); return n >= 2 && n <= 40 }

	if s := strings.Join(strings.Fields(r.site), " "); fits(s) {
		return s
	}

	domain, _ := netguard.Domain(host)
	label, _, _ := strings.Cut(domain, ".")

	for _, part := range strings.FieldsFunc(r.title, func(c rune) bool { return strings.ContainsRune("|·•–—:-", c) }) {
		part = strings.Join(strings.Fields(part), " ")
		if l := letters(part); fits(part) && l != "" && (strings.Contains(letters(label), l) || strings.Contains(l, letters(label)) && len(l) < 2*len(label)) {
			return part
		}
	}

	return strings.ToUpper(label[:1]) + label[1:]
}

// hidden is what a browser shows none of.
func hidden(a atom.Atom) bool {
	switch a {
	case atom.Script, atom.Style, atom.Noscript, atom.Template, atom.Svg, atom.Iframe, atom.Textarea, atom.Select:
		return true
	}

	return false
}

func attr(t html.Token, key string) string {
	for _, a := range t.Attr {
		if strings.EqualFold(a.Key, key) {
			return strings.TrimSpace(a.Val)
		}
	}

	return ""
}

// readPage takes from a page's HTML what the check goes by.
func readPage(body []byte, kind, address, host string) read {
	base, err := url.Parse(address)
	if err != nil {
		return read{}
	}

	if host != "" {
		base.Host = host
	}

	var (
		out       read
		text      strings.Builder
		into      atom.Atom // the title, or what is hidden
		depth     int
		linked    bool // a script of type ld+json is open
		reader, e = charset.NewReader(bytes.NewReader(body), kind)
	)

	if e != nil {
		reader = bytes.NewReader(body)
	}

	add := func(address string, side int) {
		if u, err := base.Parse(address); err == nil && address != "" && u.Scheme == "https" && len(out.icons) < 40 {
			out.icons = append(out.icons, icon{u.String(), side})
		}
	}

	z := html.NewTokenizer(io.LimitReader(reader, 2*netguard.MaxBody))

	for {
		switch tt := z.Next(); tt {
		case html.ErrorToken:
			out.text = text.String()
			add("/apple-touch-icon.png", 179)
			add("/favicon.ico", 1)
			slices.SortStableFunc(out.icons, func(a, b icon) int { return worth(b.side) - worth(a.side) })

			return out
		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()

			switch {
			case t.DataAtom == atom.Meta:
				out.meta(t, base)
			case t.DataAtom == atom.Link:
				out.link(t, add)
			case tt == html.SelfClosingTagToken:
			case into != 0 && t.DataAtom == into:
				depth++
			case into == 0 && (hidden(t.DataAtom) || t.DataAtom == atom.Title):
				into, depth = t.DataAtom, 1
				linked = t.DataAtom == atom.Script && strings.EqualFold(attr(t, "type"), "application/ld+json")
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); into != 0 && atom.Lookup(name) == into {
				if depth--; depth <= 0 {
					into, linked = 0, false
				}
			}
		case html.TextToken:
			switch {
			case into == atom.Title && out.title == "":
				out.title = short(string(z.Text()))
			case linked:
				for _, l := range logosIn(z.Raw()) {
					add(l, 0)
				}
			case into == 0 && text.Len() < maxSaid:
				text.Write(z.Text())
				text.WriteByte(' ')
			}
		}
	}
}

// worth orders pictures by their side: the nearest above what the sign needs,
// then larger ones, then those that don't say, then small ones.
func worth(side int) int {
	switch {
	case side >= LogoSide:
		return 10_000 - side
	case side >= minLogoSide:
		return 5_000 + side
	case side == 0:
		return 4_000
	}

	return side
}

func short(s string) string {
	s = strings.Join(strings.Fields(html.UnescapeString(s)), " ")
	if r := []rune(s); len(r) > 500 {
		return string(r[:500])
	}

	return s
}

func (r *read) meta(t html.Token, base *url.URL) {
	content := short(attr(t, "content"))

	name := strings.ToLower(attr(t, "name"))
	if name == "" {
		name = strings.ToLower(attr(t, "property"))
	}

	switch name {
	case "og:site_name":
		r.site = content
	case "application-name", "apple-mobile-web-app-title":
		if r.site == "" {
			r.site = content
		}
	case "description", "og:title", "og:description":
		r.about += content + " . "
	}

	if strings.EqualFold(attr(t, "http-equiv"), "refresh") {
		if _, to, ok := strings.Cut(attr(t, "content"), "="); ok {
			if u, err := base.Parse(strings.Trim(to, " '\"")); err == nil {
				r.refresh = u.String()
			}
		}
	}
}

func (r *read) link(t html.Token, add func(string, int)) {
	rel := strings.Fields(strings.ToLower(attr(t, "rel")))
	apple := slices.Contains(rel, "apple-touch-icon") || slices.Contains(rel, "apple-touch-icon-precomposed")

	if !apple && !slices.Contains(rel, "icon") {
		return
	}

	href := attr(t, "href")
	if path, _, _ := strings.Cut(strings.ToLower(href), "?"); strings.HasSuffix(path, ".svg") || strings.Contains(attr(t, "type"), "svg") {
		return
	}

	side := 0

	for _, s := range strings.Fields(strings.ToLower(attr(t, "sizes"))) {
		w, _, _ := strings.Cut(s, "x")
		n, _ := strconv.Atoi(w)
		side = max(side, n)
	}

	if side == 0 {
		side = 16

		if apple {
			side = 180
		}
	}

	add(href, side)
}

// logosIn finds the logos in a page's description of itself for search
// engines.
func logosIn(raw []byte) []string {
	var (
		v    any
		out  []string
		walk func(v any, depth int)
	)

	if json.Unmarshal(raw, &v) != nil {
		return nil
	}

	walk = func(v any, depth int) {
		if depth > 6 || len(out) > 3 {
			return
		}

		switch v := v.(type) {
		case []any:
			for _, x := range v {
				walk(x, depth+1)
			}
		case map[string]any:
			switch l := v["logo"].(type) {
			case string:
				out = append(out, l)
			case map[string]any:
				if s, ok := l["url"].(string); ok {
					out = append(out, s)
				}
			}

			for k, x := range v {
				if k == "@graph" || k == "publisher" {
					walk(x, depth+1)
				}
			}
		}
	}

	walk(v, 0)

	return out
}
