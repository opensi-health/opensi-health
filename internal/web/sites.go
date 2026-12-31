package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/proof"
	"github.com/opensi-health/opensi-health/internal/sites"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/usage"
)

// The pages of the websites anyone may add: /add, /site/{host}, its
// owner's page, /bot and /admin/sites. They are there only while SITES_PUBLIC
// is on. What a visitor typed is shown again only as the host we read in it,
// or in the field they typed it in, when it held none.

// ownerCookie holds the random part of an owner's value.
const (
	ownerCookie = "opensi_owner"
	ownerFor    = 365 * 24 * time.Hour
)

// router is where pages are added: the app, or a list of a test.
type router interface {
	GET(pattern string, handler gofr.Handler)
	POST(pattern string, handler gofr.Handler)
}

// registerSites adds the routes. Without the switch there are none, and each
// address is the site's 404.
func (w *Web) registerSites(app router) {
	// Whoever runs a website we ask may read what asks it: also while only
	// the private checks are on.
	if w.SitesOn() || w.SitesPrivate {
		app.GET("/bot", w.bot)
	}

	if !w.SitesOn() {
		return
	}

	app.GET("/admin/sites", w.adminSites)
	app.POST("/admin/sites", w.adminSitesPost)

	app.GET("/add", w.addForm)
	app.POST("/add", w.addPost)
	app.GET("/add/{host}", w.addResult)
	app.POST("/add/{host}/again", w.addAgain)
	app.GET("/site/{host}", w.site)
	app.GET("/site/{host}/badge.svg", w.siteBadge)
	app.POST("/site/{host}/remove", w.siteRemove)
	app.POST("/site/{host}/start", w.siteStart)
	app.POST("/site/{host}/report", w.siteReport)
	app.GET("/site/{host}/owner", w.siteOwner)
	app.POST("/site/{host}/owner", w.siteOwnerPost)

	// Where other pages of ours lead with a host in the cookie.
	toAdd := func(*gofr.Context) (any, error) { return response.Redirect{URL: "/add"}, nil }
	app.GET("/track", toAdd)
	app.GET("/suggest", toAdd)
}

// SitesOn reports whether visitors can submit websites.
func (w *Web) SitesOn() bool { return w.Sites != nil && w.SitesPublic }

// quiet is a page that names a website somebody submitted: no analytics
// script loads on it, no other site or page of ours learns its address from
// the referrer, and no search engine lists it.
func (w *Web) quiet(ctx *gofr.Context, title, desc, path string) *Page {
	p := w.page(title, desc, path)
	p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent, p.Ads = "", "", "", false, false
	p.NoIndex = true

	ex := httpx.From(ctx)
	if w.Viewer != nil && w.SessionCookie != "" && ex.Cookie(w.SessionCookie) != "" {
		p.Viewer = w.Viewer(ctx)
	}

	ex.SetHeader("Referrer-Policy", "origin")

	return p
}

// siteVisitor is who asks, for the limits.
func (w *Web) siteVisitor(ctx *gofr.Context) sites.Visitor {
	ex := httpx.From(ctx)
	v := sites.Visitor{Addr: ex.IP}

	if w.Viewer != nil && w.SessionCookie != "" && ex.Cookie(w.SessionCookie) != "" {
		v.SignedIn = w.Viewer(ctx).SignedIn
	}

	return v
}

// addData is what the template of /add shows.
type addData struct {
	State string // the row of the table of answers, below
	Host  string
	Site  string
	Typed string          // what stood in the field, when it was no address
	Yours []string        // the pages this browser added
	Waits []sites.Waiting // the names it sent in that have no page
	R     sites.Result
	// Reason is in words.
	Reason       string
	Contact      string
	Private      bool // teams can watch addresses of their own here
	Prove        bool // an owner can show that a site is theirs
	HasOfficial  bool // the service has an official status page
	SignedIn     bool
	Removed      bool // a page was just taken down
	PerDay, More int
}

// typed is what goes back into the field: one line, as long as the field takes.
func typed(s string) string {
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "")), " ")
	if r := []rune(s); len(r) > 500 {
		s = string(r[:500])
	}

	return s
}

// curly writes an apostrophe as the pages do.
func curly(s string) string { return strings.ReplaceAll(s, "'", "’") }

var addStates = map[sites.Outcome]string{
	sites.NoResult: "form", sites.Checking: "checking", sites.AlreadyCatalog: "catalog", sites.NotReached: "not-reached",
	sites.TurnsAway: "turns-away", sites.NotAddress: "not-address", sites.DoesntFit: "no-fit", sites.Held: "held", sites.Refused: "refused",
	sites.SaidNo: "said-no", sites.Lapsed: "lapsed", sites.OwnerNo: "owner-no", sites.LimitDay: "limit-day", sites.LimitHour: "limit-hour",
	sites.FullVisitors: "full-visitors", sites.FullHour: "full-hour", sites.FullSite: "full-site", sites.FullDomain: "full-domain",
	sites.FullDay: "full-day", sites.FullAsked: "full-asked",
}

// addPage renders one answer. code is the HTTP status, 200 for none.
func (w *Web) addPage(ctx *gofr.Context, r sites.Result, code int) (any, error) {
	path := "/add"
	if r.Host != "" {
		path += "/" + r.Host
	}

	p := w.quiet(ctx, titled("Add your app"), "Give your app a page that shows whether it answers, and a badge for your site.", path)
	p.Nav = "add"

	d := addData{
		State: addStates[r.Outcome], Host: r.Host, Site: r.Site, R: r, Contact: p.ContactEmail, Private: w.SitesPrivate,
		Prove: w.Sites.CanProve(), SignedIn: p.Viewer.SignedIn, PerDay: sites.VisitorDay, More: sites.SignedInDay,
		Removed: httpx.From(ctx).Query.Get("said") == "removed",
	}

	switch r.Outcome {
	case sites.NoResult:
		marks := addedMarks(httpx.From(ctx))
		d.Yours, d.Waits = w.Sites.Yours(marks), w.Sites.Waits(marks)
	case sites.NotAddress:
		d.Typed = typed(httpx.From(ctx).Form.Get("address"))
	}

	switch {
	case r.Reason != netguard.Answered:
		d.Reason = curly(r.Reason.Text())
	case r.Outcome == sites.NotReached:
		d.Reason = "It answered with an error (" + strconv.Itoa(r.Code) + ")."
	}

	// Not every service of the catalog has an official page.
	if r.Outcome == sites.AlreadyCatalog {
		if v := p.S.Service(r.Service); v != nil {
			d.HasOfficial = v.HasO
		}
	}

	p.D = d

	if r.Outcome == sites.Checking {
		httpx.From(ctx).SetHeader("Refresh", "2")
	}

	body, err := w.private(ctx, "add", p)
	if err != nil || code == http.StatusOK {
		return body, err
	}

	return body, httpx.Error{Code: code, Message: "not added"}
}

func (w *Web) addForm(ctx *gofr.Context) (any, error) {
	// A host picked on another page ("Make public") is filled in.
	// So is one to put right.
	ex := httpx.From(ctx)

	host := sites.Draft(ex.Cookie(sites.DraftCookie))
	if h, err := netguard.Host(ex.Query.Get("site")); err == nil {
		host = h
	}

	return w.addPage(ctx, sites.Result{Host: host}, http.StatusOK)
}

func (w *Web) addPost(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !ex.SameOrigin(w.BaseURL) {
		return w.fail(ctx, httpx.Forbidden("cross-site request refused"))
	}

	raw := ex.Form.Get("address")

	if ex.Form.Get("where") == "private" {
		// A form from before they went off: it asked for no public page.
		if !w.SitesPrivate {
			return response.Redirect{URL: "/add"}, nil
		}

		// The page that watches an address privately takes the same form.
		return w.passOn(ex, "/watch")
	}

	r := w.Sites.Submit(ctx, raw, w.siteVisitor(ctx))

	return w.submitted(ctx, r)
}

// passOn has the browser send the same form to another page of ours.
func (w *Web) passOn(ex *httpx.Exchange, path string) (any, error) {
	ex.SetHeader("Location", path)
	ex.SetStatus(http.StatusTemporaryRedirect)

	return httpx.HTML(nil), nil
}

// submitted leads to the answer about a host that was just sent in.
func (w *Web) submitted(ctx *gofr.Context, r sites.Result) (any, error) {
	// What is about the visitor, or about today, is not kept for the host:
	// it is answered here.
	switch r.Outcome {
	case sites.NotAddress:
		return w.addPage(ctx, r, http.StatusBadRequest)
	case sites.LimitDay, sites.LimitHour, sites.FullVisitors, sites.FullHour, sites.FullSite, sites.FullDay, sites.FullAsked:
		return w.addPage(ctx, r, http.StatusTooManyRequests)
	case sites.Already:
		return response.Redirect{URL: "/site/" + r.Site + "?said=already"}, nil
	case sites.Checking, sites.Held:
		w.keepAdded(httpx.From(ctx), w.Sites.AddedMark(r))
	}

	return response.Redirect{URL: "/add/" + r.Host}, nil
}

func (w *Web) addResult(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	r := w.Sites.Look(ctx.PathParam("host"))

	// The home page is under another name, and the answer is about that one.
	// Whoever sent the name in keeps the way there.
	switch r.Outcome {
	case sites.Held, sites.Lapsed, sites.SaidNo:
		if r.Site != "" && r.Site != r.Host {
			marks := addedMarks(ex)
			// Once: the page is read again every few seconds.
			if w.Sites.MovedTo(marks, r.Host) != r.Site {
				w.keepAdded(ex, strings.Join(w.Sites.Moved(marks, r.Host, r.Site), "~"))
			}
		}
	case sites.NoResult:
		if to := w.Sites.MovedTo(addedMarks(ex), r.Host); to != "" && w.answersItself(to) {
			return response.Redirect{URL: "/add/" + to}, nil
		}
	}

	switch r.Outcome {
	case sites.Started, sites.StartedPage, sites.Already:
		// The page is there. It may be under another name than was sent in:
		// whoever sent it added that one.
		said := ""

		if marks := addedMarks(ex); w.Sites.AddedHere(marks, r.Site) {
			said = "?said=new"
		} else if m := w.Sites.Passed(marks, r.Host, r.Site); m != "" {
			w.keepAdded(ex, m)

			said = "?said=new"
		}

		if said != "" && w.Did != nil {
			w.Did(ctx, usage.PageMade)
		}

		return response.Redirect{URL: "/site/" + r.Site + said}, nil
	case sites.Held:
		// The home page is under another name, and that is the one looked at.
		if r.Site != "" && r.Site != r.Host && w.answersItself(r.Site) {
			return response.Redirect{URL: "/add/" + r.Site}, nil
		}
	case sites.NotAddress:
		// Something that is no address, in an address of ours, is not shown.
		return w.addPage(ctx, r, http.StatusNotFound)
	}

	return w.addPage(ctx, r, http.StatusOK)
}

// answersItself reports whether there is an answer about a host under its own
// name. A browser is sent on only to such a one, so that it is sent on once.
func (w *Web) answersItself(host string) bool {
	r := w.Sites.Look(host)

	return r.Outcome != sites.NoResult && (r.Site == "" || r.Site == host)
}

func (w *Web) addAgain(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !ex.SameOrigin(w.BaseURL) {
		return w.fail(ctx, httpx.Forbidden("cross-site request refused"))
	}

	return w.submitted(ctx, w.Sites.Again(ctx, ctx.PathParam("host"), ex.Form.Get("said"), w.siteVisitor(ctx)))
}

// cookie sets a cookie of these pages.
func (w *Web) cookie(ex *httpx.Exchange, name, value, path string, last time.Duration) {
	ex.SetCookie(&http.Cookie{
		Name: name, Value: value, Path: path, MaxAge: int(last / time.Second), HttpOnly: true,
		Secure: strings.HasPrefix(w.BaseURL, "https://"), SameSite: http.SameSiteLaxMode,
	})
}

// The cookie of the pages a browser added holds a mark for each, the newest
// first.
const (
	addedCookie = "opensi_added"
	maxMarks    = 10
)

// marks are what one of the two cookies of marks holds.
func marks(ex *httpx.Exchange, cookie string) []string {
	v := ex.Cookie(cookie)
	if v == "" {
		return nil
	}

	return strings.Split(v, "~")
}

func addedMarks(ex *httpx.Exchange) []string { return marks(ex, addedCookie) }

// keepMark puts a mark in front of those a cookie holds.
func (w *Web) keepMark(ex *httpx.Exchange, cookie, mark, path string, last time.Duration) {
	list := append([]string{mark}, marks(ex, cookie)...)

	w.cookie(ex, cookie, strings.Join(list[:min(len(list), maxMarks)], "~"), path, last)
}

func (w *Web) keepAdded(ex *httpx.Exchange, mark string) {
	if mark != "" {
		w.keepMark(ex, addedCookie, mark, "/", sites.AddedFor)
	}
}

// proved reports whether this browser showed, in the last hour, that a site
// is its owner's.
func (w *Web) proved(ex *httpx.Exchange, host string) bool {
	random := ownerRandom(ex)

	return slices.ContainsFunc(marks(ex, provedCookie), func(m string) bool { return w.Sites.Proved(m, host, random) })
}

// siteRemove takes a page down for the browser that added it.
func (w *Web) siteRemove(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !ex.SameOrigin(w.BaseURL) {
		return w.fail(ctx, httpx.Forbidden("cross-site request refused"))
	}

	host, ok := w.Sites.Find(ctx.PathParam("host"))
	if !ok {
		return w.fail(ctx, httpx.NotFound("There is no page at this address."))
	}

	if !w.Sites.TakeDown(ctx, addedMarks(ex), host) {
		return response.Redirect{URL: "/site/" + host + "/owner"}, nil
	}

	return response.Redirect{URL: "/add?said=removed"}, nil
}

// siteBadge is the picture of what the page says now, for other sites.
func (w *Web) siteBadge(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	pg, moved, ok := w.Sites.Page(ctx, ctx.PathParam("host"))
	if !ok || moved != "" {
		return nil, httpx.NotFound("unknown website")
	}

	// A badge that is shown somewhere is a page somebody uses.
	w.Sites.Opened(pg.Host)

	label, value, colour := badgeWords(pg)

	ex.SetHeader("Cache-Control", "public, max-age=120")

	return httpx.Bytes("image/svg+xml; charset=utf-8", NamedBadge(label, value, colour, label+": "+value+", as OpenSI Health sees it")), nil
}

// badgeWords are the two halves of a site's badge, and its colour. The host is
// the label: a badge travels, and a name alone could be anybody's.
func badgeWords(pg sites.Page) (label, value, colour string) {
	st := status.Parse(pg.State.Colour())
	value = strings.ToLower(pg.State.Label())

	if !pg.Stopped.IsZero() {
		st, value = status.NoData, "not checked"
	}

	return pg.Host, value, statusHex[st]
}

// siteData is what the template of a site's page shows.
type siteData struct {
	P sites.Page
	// Title is the site's name on the page: the host unless it has one.
	Title     string
	Slug      string // the colour of the state
	Since     string // since when, in words
	Unread    bool   // its status page says nothing we could read
	WithError bool   // it answers, with an error
	Notice    string
	Region    string
	Outs      []siteOutage
	Runs      []siteRun

	Private bool // it can be watched privately here
	Prove   bool // an owner can show that it is theirs
	// Mine: this browser added the page and can take it down until MineUntil.
	// Proved: it showed that the site is its owner's.
	Mine, Proved bool
	MineUntil    time.Time

	BadgeHTML, BadgeMarkdown, BadgeAlt string
}

type siteOutage struct {
	Start, Lasted, Reason string
	Open                  bool
}

// siteRun is a service the owner says the site uses.
type siteRun struct {
	Def    *catalog.Service
	Status status.Status
}

// siteNotices are what a page says after something was done on it.
var siteNotices = map[string]string{
	"reported": "Thank you. We’ll look at it.",
	"started":  "Checks have started again.",
	"already":  "This app has a page already.",
	"new":      "The page is ready. You find it again under “Add your app” in this browser.",
	"saved":    "Saved.",
	"slow":     "That’s a lot of tries in an hour. Please wait a little.",
}

func (w *Web) site(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	pg, moved, ok := w.Sites.Page(ctx, ctx.PathParam("host"))
	if !ok {
		return w.fail(ctx, httpx.NotFound("There is no page at this address."))
	}

	if moved != "" {
		return w.moved(ctx, "/status/"+moved)
	}

	path := "/site/" + pg.Host

	// "www.", capitals and the like lead to the one address of the page.
	if ctx.PathParam("host") != pg.Host {
		return w.moved(ctx, path)
	}

	// The page's own refresh.
	if ex.IsHTMX() {
		w.Sites.Opened(pg.Host)
	}

	name := pg.Host
	if pg.Name != "" {
		name = pg.Name
	}

	title := titled(pg.Host+": is it answering?", pg.Host)
	if pg.Indexable {
		title = "Is " + pg.Name + " answering? Website check"
	}

	p := w.quiet(ctx, title, "Whether the website of "+pg.Host+" answers our check now, and since when.", path)
	if pg.Official {
		p.Desc = "What the status page of " + pg.Host + " says now."
	}

	p.NoIndex = !pg.Indexable
	p.Live, p.LiveURL = true, path

	base := strings.TrimRight(w.BaseURL, "/")
	_, value, _ := badgeWords(pg)
	alt := pg.Host + ": " + value
	d := siteData{
		P: pg, Title: name, Slug: pg.State.Colour(), Since: sinceWords(pg, p.Now), Unread: pg.State == sites.PageUnread || pg.State == sites.Unknown,
		Notice: siteNotices[ex.Query.Get("said")], Region: w.Region, Private: w.SitesPrivate, Prove: w.Sites.CanProve(),
		Proved:        w.proved(ex, pg.Host),
		WithError:     pg.State == sites.AnswersError,
		BadgeAlt:      alt,
		BadgeHTML:     `<a href="` + base + path + `"><img src="` + base + path + `/badge.svg" alt="` + pg.Host + `, checked by OpenSI Health" height="22"></a>`,
		BadgeMarkdown: "[![" + pg.Host + ", checked by OpenSI Health](" + base + path + "/badge.svg)](" + base + path + ")",
	}

	if d.Mine = w.Sites.AddedHere(addedMarks(ex), pg.Host); d.Mine {
		d.MineUntil = pg.Created.Add(sites.AddedFor)
	}

	// Only what the page knows of the service now: one we have no reading of
	// reads "No data", as on its own page.
	for _, slug := range pg.Uses {
		def := w.Config.Get().Catalog.Service(slug)
		if def == nil {
			continue
		}

		run := siteRun{Def: def, Status: status.NoData}
		if v := p.S.Service(slug); v != nil {
			run.Status = v.Status
		}

		d.Runs = append(d.Runs, run)
	}

	for _, o := range pg.Outages {
		row := siteOutage{Start: o.Start.UTC().Format("2 Jan 15:04 UTC"), Open: o.End.IsZero()}

		if row.Open {
			row.Lasted = incident.Human(p.Now.Sub(o.Start)) + " so far"
		} else {
			row.Lasted = incident.Human(o.End.Sub(o.Start))
		}

		// A page can hold both kinds: its source may have changed since.
		page := sites.StateOf(o.Reason)
		quoted := page.Bad() && page != sites.NotAnswering

		switch {
		case quoted && pg.Official:
			row.Reason = page.Label()
		case quoted:
			row.Reason = "Its status page said: " + page.Label()
		case pg.Official:
			row.Reason = "Our own website check then: " + curly(sites.ReasonText(o.Reason))
		default:
			row.Reason = curly(sites.ReasonText(o.Reason))
		}

		d.Outs = append(d.Outs, row)
	}

	p.D = d

	body, err := w.html("site", p)
	if err != nil {
		ctx.Logger.Errorf("%v", err)

		return w.fail(ctx, err)
	}

	ex.SetHeader("Cache-Control", "private, no-store")

	return httpx.HTML(body), nil
}

// sinceWords says since when a site has been in its state. Before the first
// change that is since we began to look, which is all we know.
func sinceWords(pg sites.Page, now time.Time) string {
	if pg.Since.IsZero() || pg.State == sites.Unknown {
		return ""
	}

	at := pg.Since.UTC().Format("2 Jan 2006, 15:04 UTC")

	if !pg.Since.After(pg.Created) {
		return "Since we began to look, " + at
	}

	return "Since " + at + ", for " + incident.Human(now.Sub(pg.Since))
}

func (w *Web) siteStart(ctx *gofr.Context) (any, error) {
	return w.siteAsk(ctx, func(host string) (string, bool) {
		ok, limited := w.Sites.StartAgain(host, w.siteVisitor(ctx))
		if limited {
			return "slow", true
		}

		return "started", ok
	})
}

func (w *Web) siteReport(ctx *gofr.Context) (any, error) {
	return w.siteAsk(ctx, func(host string) (string, bool) {
		ok, limited := w.Sites.Report(ctx, host, httpx.From(ctx).Form.Get("why"), w.siteVisitor(ctx))
		if limited {
			return "slow", true
		}

		return "reported", ok
	})
}

// siteAsk is a form of a site's page: it does one thing and goes back there.
func (w *Web) siteAsk(ctx *gofr.Context, do func(host string) (string, bool)) (any, error) {
	if !httpx.From(ctx).SameOrigin(w.BaseURL) {
		return w.fail(ctx, httpx.Forbidden("cross-site request refused"))
	}

	host, ok := w.Sites.Find(ctx.PathParam("host"))
	if !ok {
		return w.fail(ctx, httpx.NotFound("There is no page at this address."))
	}

	said, ok := do(host)
	if !ok {
		return w.fail(ctx, httpx.BadRequest("Please choose what is wrong with the page."))
	}

	return response.Redirect{URL: "/site/" + host + "?said=" + said}, nil
}

// provedCookie holds, for an hour, that this browser showed a site is theirs.
const provedCookie = "opensi_proved"

// siteOwnerData is what the owner's page shows.
type siteOwnerData struct {
	Host                   string
	Value, Record, File    string
	Meta                   string // the line for the head of the home page
	Ask                    string // the same as a request to whoever builds the site
	Tracked, Gone          bool   // it has a page; its owner said no
	Prove, Proved          bool   // it can be shown here; it has been
	Back                   bool   // this browser has been given its line before
	Contact, Notice, Error string
	Name, NameWrong        string
	MaxName, MaxUses       int
	First, Rest            []usePick
}

// usePick is one service to tick.
type usePick struct {
	Slug, Name, Terms string
	Picked            bool
}

// firstUses is how many services stand before "More services".
const firstUses = 12

// ownerTell is what the owner's page has to say after a form.
type ownerTell struct {
	notice, problem string
	// What was typed and not taken, to go on from.
	name, nameWrong string
	uses            []string
	again           bool
}

func (w *Web) siteOwner(ctx *gofr.Context) (any, error) { return w.ownerPage(ctx, ownerTell{}) }

// ownerPage shows the line to put in place, and then what an owner can do.
func (w *Web) ownerPage(ctx *gofr.Context, t ownerTell) (any, error) {
	ex := httpx.From(ctx)

	host, ok := w.Sites.OwnerHost(ctx.PathParam("host"))
	if !ok {
		return w.fail(ctx, httpx.NotFound("There is no page at this address."))
	}

	// The page also answers its own forms, and is a page then too.
	ex.SetStatus(http.StatusOK)

	random := ownerRandom(ex)
	back := random != ""

	if !back && w.Sites.CanProve() {
		random = httpx.Token(16)
		w.cookie(ex, ownerCookie, random, "/site/", ownerFor)
	}

	pg, _, tracked := w.Sites.Page(ctx, host)

	p := w.quiet(ctx, titled("Your app"), "For whoever runs a website we check.", "/site/"+host+"/owner")
	value := w.Sites.OwnerValue(host, random)
	line := `<meta name="` + sites.OwnerMeta + `" content="` + value + `">`

	d := siteOwnerData{
		Host: host, Value: value, Meta: line, Record: proof.Record(host), File: proof.File(host), Tracked: tracked,
		Ask:  "In the <head> of my site’s home page (" + host + "), add this line exactly as it is, then publish the site:\n" + line,
		Gone: w.Sites.OwnerSaidNo(host), Prove: w.Sites.CanProve(), Proved: w.proved(ex, host),
		Back: back && pg.Owned, Contact: p.ContactEmail, Notice: t.notice, Error: t.problem, Name: pg.Name, MaxName: sites.MaxName, MaxUses: sites.MaxUses,
	}

	uses := pg.Uses
	if t.again {
		d.Name, d.NameWrong, uses = t.name, t.nameWrong, t.uses
	}

	if d.Proved {
		d.First, d.Rest = w.usePicks(uses)
	}

	p.D = d

	return w.private(ctx, "site_owner", p)
}

// usualUses are what small apps are built on most often. They stand first.
var usualUses = []string{"openai", "anthropic", "gemini-api", "openrouter", "vercel", "supabase", "cloudflare", "bedrock",
	"azure-openai", "huggingface", "replicate", "elevenlabs"}

// usePicks are the services of the catalog to tick: the picked ones, then the
// usual ones, then the rest by name.
func (w *Web) usePicks(picked []string) (first, rest []usePick) {
	order := map[string]int{}
	for i, slug := range picked {
		order[slug] = i - len(picked)
	}

	list := slices.Clone(w.Config.Get().Catalog.Services)

	rank := func(v *catalog.Service) int {
		if n, ok := order[v.Slug]; ok {
			return n
		}

		if i := slices.Index(usualUses, v.Slug); i >= 0 {
			return i
		}

		return len(usualUses)
	}

	slices.SortStableFunc(list, func(a, b *catalog.Service) int {
		if x, y := rank(a), rank(b); x != y {
			return x - y
		}

		return strings.Compare(strings.ToLower(a.FullName()), strings.ToLower(b.FullName()))
	})

	for i, v := range list {
		u := usePick{Slug: v.Slug, Name: v.FullName(), Terms: strings.ToLower(v.Name + " " + v.FullName() + " " + v.Slug),
			Picked: order[v.Slug] < 0}

		if i < max(firstUses, len(picked)) {
			first = append(first, u)
		} else {
			rest = append(rest, u)
		}
	}

	return first, rest
}

// ownerRandom is the random part in the visitor's cookie, or "" when it is
// not one of ours.
func ownerRandom(ex *httpx.Exchange) string {
	v := ex.Cookie(ownerCookie)
	if len(v) != 32 || strings.Trim(v, "0123456789abcdef") != "" {
		return ""
	}

	return v
}

func (w *Web) siteOwnerPost(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !ex.SameOrigin(w.BaseURL) {
		return w.fail(ctx, httpx.Forbidden("cross-site request refused"))
	}

	host, ok := w.Sites.OwnerHost(ctx.PathParam("host"))
	if !ok {
		return w.fail(ctx, httpx.NotFound("There is no page at this address."))
	}

	if !w.ownerLimit.Allow(sites.VisitorAddr(ex.IP)) {
		return w.ownerPage(ctx, ownerTell{problem: siteNotices["slow"]})
	}

	random, action := ownerRandom(ex), ex.Form.Get("action")
	own := "/site/" + host + "/owner"

	if action == "prove" {
		owned, busy := w.Sites.Prove(ctx, host, random, ex.IP)
		if busy {
			return w.ownerPage(ctx, ownerTell{problem: "We are still looking for the last one you asked about. Please wait a few seconds, then press the button again."})
		}

		if !owned {
			return w.ownerPage(ctx, ownerTell{problem: "We couldn’t find it yet. Is the new version published? A DNS record can take some minutes; a line on the page or a file works at once."})
		}

		w.Sites.Confirm(ctx, host)
		w.keepMark(ex, provedCookie, w.Sites.ProvedMark(host, random), "/site/", sites.ProvedFor)

		return response.Redirect{URL: own}, nil
	}

	if !w.proved(ex, host) {
		return w.ownerPage(ctx, ownerTell{problem: "Please press “I’ve added it” once more, so that we can look again."})
	}

	switch action {
	case "say":
		return w.ownerSays(ctx, host)
	case "stop":
		if !w.Sites.OwnerStops(ctx, host) {
			return w.ownerPage(ctx, ownerTell{problem: "We stopped for now, but could not save it. Please press the button again in a few minutes."})
		}

		return w.ownerPage(ctx, ownerTell{notice: "Done. We don’t check " + host + " or anything under it, and its page is gone."})
	case "allow":
		if !w.Sites.OwnerAllows(ctx, host) {
			return w.ownerPage(ctx, ownerTell{problem: "You took your no back, but " + host + " still can’t be checked: the owner of a name above it said no, or its robots.txt does."})
		}

		return w.ownerPage(ctx, ownerTell{notice: "Done. " + host + " can be checked again."})
	case "page":
		if _, ok := w.Sites.OwnerStatusPage(ctx, host, ex.Form.Get("page")); !ok {
			return w.ownerPage(ctx, ownerTell{problem: "We couldn’t read a status page there. We read pages made with Statuspage, incident.io, Instatus and Better Stack."})
		}

		return response.Redirect{URL: "/site/" + host}, nil
	}

	return w.ownerPage(ctx, ownerTell{problem: "Please choose what to do."})
}

var nameProblems = map[sites.NameProblem]string{
	sites.NameLength: "Use 40 letters at most.",
	sites.NameSigns:  "Use letters, numbers and spaces, and no other website’s address.",
	sites.NameTaken:  "That is close to the name of a service we track. Pick one that nobody can mix up with it.",
}

// ownerSays takes the name and the services. A site without a page gets one:
// its owner has said what our check of its home page could not read.
func (w *Web) ownerSays(ctx *gofr.Context, host string) (any, error) {
	ex := httpx.From(ctx)
	name, uses := ex.Form.Get("name"), ex.Form["uses"]
	back := ownerTell{name: name, uses: uses, again: true}

	clean, problem := w.Sites.Name(host, name)
	if problem != sites.NameFine {
		back.nameWrong = nameProblems[problem]

		return w.ownerPage(ctx, back)
	}

	if _, ok := w.Sites.Find(host); ok {
		w.Sites.Confirm(ctx, host)

		if _, ok := w.Sites.Say(ctx, host, clean, uses); !ok {
			back.problem = "We could not save that. Please try again."

			return w.ownerPage(ctx, back)
		}

		return response.Redirect{URL: "/site/" + host + "?said=saved"}, nil
	}

	r := w.Sites.OwnerAdds(ctx, host, clean, uses, w.siteVisitor(ctx))
	if r.Outcome == sites.DoesntFit {
		back.problem = "Pick at least one service it runs on."

		return w.ownerPage(ctx, back)
	}

	return w.submitted(ctx, r)
}

// bot says what our checker is and how to stop it or let it in.
func (w *Web) bot(ctx *gofr.Context) (any, error) {
	return w.public(ctx, "bot", func() (string, *Page, error) {
		p := w.page(titled("Our website checker"), "What the OpenSI Health website checker asks for, how often, and how to stop it or let it in.", "/bot")
		p.NoIndex = true
		p.crumbs(Crumb{"Our website checker", ""})
		p.D = map[string]any{"Agent": netguard.UserAgent, "Public": w.SitesOn(), "Private": w.SitesPrivate, "Contact": p.ContactEmail}

		return "bot", p, nil
	})
}

func (w *Web) adminSites(ctx *gofr.Context) (any, error) {
	v, page, err := w.adminViewer(ctx)
	if page != nil || err != nil {
		return page, err
	}

	ex := httpx.From(ctx)

	p := w.quiet(ctx, titled("Admin: Sites"), "Operators' view of submitted websites.", "/admin/sites")
	p.Viewer, p.Nav, p.Section = v, "admin", "admin-sites"

	o := w.Sites.Overview()

	// One that waits for an answer is asked about once, in the first list.
	o.New = slices.DeleteFunc(slices.Clone(o.New), func(n sites.NewSite) bool {
		return slices.ContainsFunc(o.Open, func(a sites.Entry) bool { return a.Host == n.Host })
	})

	p.D = map[string]any{"Address": ex.IP, "O": o, "Done": ex.Query.Get("done"), "Max": o.Max, "PerDay": sites.SiteDay}

	if o.Trial.Running {
		ex.SetHeader("Refresh", "5")
	}

	return w.private(ctx, "admin_sites", p)
}

// siteAsk says what somebody wants looked at, in a sentence.
func siteAsk(e sites.Entry) string {
	many := Count(e.N, "person", "people")

	if e.Why == store.ReviewReport {
		as := map[string]string{"harmful": " as harmful", "off_topic": " as not about SI", "name": " for a name that isn’t theirs", "wrong": " for wrong data"}[e.Said]

		return "Reported by " + many + as + "."
	}

	switch e.Said {
	case "owner":
		return "Its owner showed us that it is theirs. The name or its home page can be mixed up with a company people know."
	case "name":
		return "The name is close to one we know, or is written in another script. It waits for its owner to show that it is theirs."
	case "filter":
		return "The safety filter did not answer. We ask it again every hour."
	case "unsure":
		return "We couldn’t tell from its home page whether it fits here."
	}

	return many + " asked for a page."
}

// siteFits says why a site has a page, in a sentence.
func siteFits(s sites.NewSite) string {
	switch s.Fit {
	case "list":
		return "It is on our list."
	case "owner":
		return "Its owner says it runs on " + strings.Join(s.Uses, ", ") + "."
	case "review":
		return "You gave it a page."
	case "":
		return ""
	}

	return "Its website mentions: " + s.Terms + "."
}

// adminSitesPost keeps or removes one or many, or tries names.
func (w *Web) adminSitesPost(ctx *gofr.Context) (any, error) {
	v, page, err := w.adminViewer(ctx)
	if page != nil || err != nil {
		return page, err
	}

	ex := httpx.From(ctx)
	if v.CSRF == "" || !httpx.Equal(ex.Form.Get("csrf"), v.CSRF) {
		return w.fail(ctx, httpx.Forbidden("This form has expired. Go back, refresh and try again."))
	}

	done, action, hosts := 0, ex.Form.Get("action"), ex.Form["host"]

	// A row's own button names what to do and the site it stands beside.
	one, host, single := strings.Cut(ex.Form.Get("one"), ":")
	if single {
		action, hosts = one, []string{host}
	}

	switch action {
	case "try":
		// It goes on after this answer.
		if w.Sites.Try(w.Root, ex.Form.Get("names")) {
			return response.Redirect{URL: "/admin/sites?done=try#try"}, nil
		}
	case "keep", "remove":
		for _, h := range hosts[:min(len(hosts), 500)] {
			ok := false

			if action == "remove" {
				ok = w.Sites.Remove(ctx, h)
			} else {
				// A name is given to one site at a time.
				name := ""
				if len(hosts) == 1 {
					name = ex.Form.Get("name:" + h)
				}

				ok = w.Sites.Keep(ctx, h, name)
			}

			if ok {
				done++
			}
		}

		if done > 0 && w.SitesChanged != nil {
			w.SitesChanged(ctx, done, map[string]string{"keep": "kept", "remove": "removed"}[action])
		}
	default:
		return w.fail(ctx, httpx.BadRequest("Please choose what to do."))
	}

	q := url.Values{"done": {strconv.Itoa(done)}}

	return response.Redirect{URL: "/admin/sites?" + q.Encode()}, nil
}
