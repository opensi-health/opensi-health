// Package web renders the public site. Every page is server-rendered from the
// engine's snapshot with html/template, cached in memory for 15 seconds per
// URL, and readable with JavaScript off; HTMX only refreshes the live parts.
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"maps"
	"mime"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gofr.dev/pkg/gofr"
	gofrHTTP "gofr.dev/pkg/gofr/http"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/busy"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/indexnow"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/sites"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/vendor"
	"github.com/opensi-health/opensi-health/internal/vitals"
)

// CacheTTL is how long a rendered page is reused.
const CacheTTL = 15 * time.Second

// Plan is one card of the pricing section. The values come from
// account/entitlements, the only place plans are defined.
type Plan struct {
	Name   string
	Price  string // "$9"
	Suffix string // " /mo"
	// A paid plan sold a year at a time also has a yearly price, the button
	// that buys it, and what it saves ("Save 27%"). The pricing page opens
	// on the monthly price.
	YearPrice  string // "$79"
	YearSuffix string // " /yr"
	YearHref   string
	Save       string
	Trial      string // "14-day free trial", on a plan that starts with one
	// Offer and YearOffer say where a lower price comes from, until when it
	// can be had, how long it stays and what the full price is.
	Offer, YearOffer string
	Features         []string
	CTA              string
	Href             string
	Featured         bool
	Contact          bool // sold by conversation, not self-serve
	// Quota is the plan's keyed API allowance in words ("10,000 calls a
	// month, history window 90 days"). It comes from account/entitlements
	// and is what /docs/api lists.
	Quota string
}

// Capabilities is what the site asks before it shows an entry point: is the
// feature live, or "coming soon" with the waitlist. account.Capabilities
// implements it; the feature keys are that package's (signin, alerts,
// weekly_email, plan_pro, plan_team, api, private_probes).
type Capabilities interface {
	Live(feature string) bool
	// WeeklyPromise is the one sentence about the weekly email.
	WeeklyPromise() string
	// KeepsKeys reports whether a customer can have us run a check with
	// their own key: paid plans and a vault to keep the key in.
	KeepsKeys() bool
}

// Switch is one capability as /admin shows it.
type Switch struct {
	Name string
	On   bool
}

// WaitCount is one feature's waitlist as /admin shows it.
type WaitCount struct {
	Key, Name             string
	Live                  bool
	Total, Waiting, Stuck int
	// Open: the configuration opens the feature, so it has no list to work.
	Open bool
}

// Viewer is who is looking at a page.
type Viewer struct {
	SignedIn bool
	ID       string // opaque analytics identity, never the email address
	Email    string
	Admin    bool
	NoAds    bool
	CSRF     string
	// Team and Plan are the team the visitor is acting in (its owner's
	// email on a one-seat plan) and its plan's name; Pro is set when that plan has the Pro features. The sidebar of
	// the signed-in pages shows them.
	Team string
	Plan string
	Pro  bool
	// Services: My services is on, and has its place in the sidebar.
	Services bool
	// TestMode: payments run in the provider's test mode. Only admins see
	// it, as a bar over the signed-in pages.
	TestMode bool
	// Times knows the time zone the visitor reads times in; nil is UTC.
	Times *account.Session
}

// When is a moment in the visitor's own time zone: "26 Dec 14:35 IST".
func (v Viewer) When(t time.Time) string { return v.Times.When(t) }

// Day is a date in the visitor's own time zone.
func (v Viewer) Day(t time.Time) string { return v.Times.Day(t) }

// Deps is everything the site needs.
type Deps struct {
	Engine *engine.Engine
	Config *config.Holder
	Sched  *sched.Scheduler // nil when this instance does not probe
	Store  *store.Store
	Writer *store.Writer
	// Vendor holds the incidents as the vendors' own pages tell them. Nil
	// shows none.
	Vendor  *vendor.Book
	Files   fs.FS // holds web/templates and web/static
	BaseURL string
	Region  string
	Now     func() time.Time
	Plans   []Plan
	// Quote is what Pro costs now, for everybody or through the link with a
	// code. Nil is the full price.
	Quote func(ctx context.Context, code string) account.Quote
	// Provider names who takes the payment of a link on the pricing page; nil
	// names nobody.
	Provider func(yearly bool) string
	// Viewer resolves the session, if any. It is only called on pages that
	// are not cached.
	Viewer func(ctx *gofr.Context) Viewer
	// SessionCookie is the name of the session cookie; a request without it
	// is served from the shared cache without looking anything up.
	SessionCookie string
	// Admin supplies the account numbers shown on /admin.
	Admin func(ctx *gofr.Context) (users int, mrr float64, byPlan map[string]int, err error)
	// LeftOut counts the paying teams that Admin's revenue does not; nil
	// counts none.
	LeftOut func(ctx *gofr.Context) int
	// Vitals says how the server itself is doing, and Work what waits for a
	// person and how much of the site is in use. Both are shown on /admin; nil
	// shows neither.
	Vitals func(now time.Time) vitals.View
	Work   func(ctx context.Context, now time.Time) (store.OperatorWork, error)
	// Launch supplies the capability set and the waitlist counts shown on
	// /admin.
	Launch func(ctx *gofr.Context) ([]Switch, []WaitCount, error)
	// Busy is the newest look at what kept this instance busy, shown on
	// /admin. Nil: nobody looks.
	Busy func() busy.Report
	// CauseHidden records in the audit log that an operator hid the cause
	// an incident names. Nil records nothing.
	CauseHidden func(ctx *gofr.Context, incident uint64)
	// Owned says who can confirm a service's page, and who did: the domain
	// its owner has to show ("" for none), and since when somebody has. It
	// reads memory only. Nil: the feature is off.
	Owned func(serviceID uint32) (domain string, confirmed time.Time)
	// Sponsors says what the home page shows of the sponsor's sign, to an
	// operator or to anybody else. It reads memory only. Nil: the feature is off.
	Sponsors func(admin bool) SponsorSpot
	// Issues stores what visitors report at /report-an-issue; nil takes
	// none, and no page then links to the form. IssuesChanged records in the
	// audit log that an operator "closed", "opened" or "removed" n of them.
	Issues IssueRepo
	// IssueMailbox is where a copy of a message for a person goes, or "" where
	// no email goes out.
	IssueMailbox  string
	IssuesChanged func(ctx *gofr.Context, n int, what string)
	// SitesChanged records in the audit log that an operator "kept" or
	// "removed" n submitted websites. Nil records nothing.
	SitesChanged func(ctx *gofr.Context, n int, what string)
	// Ads: empty Provider means no ads at all.
	AdsProvider, AdsID string
	Sponsor            string
	// MakerName and ContactEmail say who makes this instance and where to
	// write. The footer, the about page and the privacy page show them when
	// both are set and the address is one.
	MakerName, ContactEmail string
	// HostedBy names who hosts this instance (HOSTED_BY), and MailVia the
	// service that delivers its email. The privacy page names each one
	// that is set.
	HostedBy, MailVia string
	// Seller is who sells the paid plans (SELLER); empty sells nothing
	// (see offer.go).
	Seller string
	// LaunchURL is the address of a launch listing. While it is set, every
	// page carries one strip that links to it. Empty means no strip.
	LaunchURL string
	// LogosOff names the logos that are not shown (LOGOS_OFF); see logos.go.
	LogosOff string

	// AhrefsKey is the site key of Ahrefs Web Analytics. While it is set,
	// every page loads the Ahrefs script; empty means no script.
	AhrefsKey string

	// IndexNowKey is the key of the IndexNow protocol. While it is set, the
	// site serves it at /<key>.txt, which is how a search engine checks that
	// a submission comes from the owner of the site.
	IndexNowKey string
	// DirectoryProof is what OpenAI's plugin directory asks a site to show at
	// /.well-known/openai-apps-challenge. Empty, there is no such page.
	DirectoryProof string
	// RegistryProof is the public key line of the MCP Registry, at
	// /.well-known/mcp-registry-auth.
	RegistryProof string

	// GoogleTagID is a Google Analytics 4 tag ID (G-...). While it is set,
	// every page loads Google's library; empty means none.
	GoogleTagID string
	// Caps says which entry points are live. Nil means none is: every one of
	// them is shown as "coming soon".
	Caps         Capabilities
	IngestSecret string
	// PrivateChecks is how many checks a minute the teams' own services ask
	// for. Nil: My services is off.
	PrivateChecks func() float64
	// AgentSignup: an agent can open an account by itself at /mcp
	// (AGENT_SIGNUP).
	AgentSignup bool
	// Analytics: empty PostHogKey means no analytics script and no events.
	// PostHogHost is where events go, PostHogAssets where the browser library
	// is loaded from; New reduces both to plain addresses (browserAnalytics).
	PostHogKey, PostHogHost, PostHogAssets string
	// PostHogProxy is the path under which this site serves PostHog itself
	// (see analytics.Proxy). Empty: the browser talks to PostHog's hosts.
	PostHogProxy string
	Track        func(distinctID, event string, props map[string]any)
	Simulated    bool
	Reports      *Reports
	// Interest counts page opens and searches, a number per service per day.
	// The home board is ranked by it. Nil: nothing is counted.
	Interest *engine.Interest
	// Usage reads /admin/usage, for so many days; nil: there is no such page.
	// Did is told what a visitor did that the address does not show (package
	// usage).
	Usage func(ctx context.Context, days int) (store.Usage, error)
	Did   func(ctx context.Context, event string)
	// Storage is the bucket that /admin/storage checks; nil: there is no such
	// page.
	Storage *Storage
	// Visitor is what the privacy page states about cookies and retention,
	// filled by the program from the constants that enforce it.
	Visitor VisitorFacts
	Logf    func(format string, args ...any)
	// Sites is the websites visitors submitted; nil on an instance that has
	// none. SitesPublic is SITES_PUBLIC: visitors can submit one. SitesPrivate
	// is SITES_PRIVATE: teams can watch addresses of their own.
	Sites                     *sites.Service
	SitesPublic, SitesPrivate bool
	// Appointments: the page at /human is on (HUMAN_APPOINTMENTS).
	Appointments bool
	// Chat reports whether the visitor chat can answer now (package ask), and
	// ChatView is what Admin shows of it. Nil: the chat is switched off.
	Chat     func() bool
	ChatView func(ctx context.Context) (ChatAdmin, error)
	// ChatRules is what the privacy page says of it, from the constants that
	// hold it. Nil: there is no chat, open or away.
	ChatRules *ChatRules
	// Root ends when the program does. Work that goes on after an answer
	// runs under it.
	Root context.Context //nolint:containedctx // handed over once, at the start
	// CompareMinDays is the days of our own data a service needs before a
	// comparison or a list of alternatives ranks it. The program sets it to
	// RankMinDays. Zero ranks a service with any figure of ours.
	CompareMinDays int
}

// Web is the site.
type Web struct {
	Deps

	hosts atomic.Pointer[pageHosts]

	storageBusy sync.Mutex // one check of the bucket at a time

	// sets names every page. They all share one set of templates: a set for
	// each page held its own copy of every shared part, which was most of the
	// memory this program used.
	sets   map[string]*template.Template
	static fs.FS

	mu      sync.Mutex
	cache   map[string]cached
	making  map[string]chan struct{} // pages being made now, closed when done
	sweptAt time.Time

	pictures pictures

	reportLimit  *httpx.Limiter
	suggestLimit *httpx.Limiter
	// contributeLimit bounds the offers one visitor can send from /contribute.
	contributeLimit *httpx.Limiter
	// issueLimit bounds the reports one visitor can send from
	// /report-an-issue, issueLimitAll those of all visitors together.
	issueLimit, issueLimitAll *httpx.Limiter
	// sentIssues knows a report that is sent twice.
	sentIssues onlyOnce
	// ownerLimit bounds how often one visitor can have us look for a value
	// that proves a website is theirs.
	ownerLimit *httpx.Limiter
	// sent is the reports that may still be taken back.
	sent     sentReports
	apiLimit *httpx.Limiter

	ingestSeen replayGuard
	versions   sync.Map        // asset name -> content hash
	logos      map[string]bool // name -> its logo is shown; see logos.go

	// The origins the policy names when PostHog is on; see browserAnalytics.
	cspIngest, cspAssets string
	postHogUI            string
}

// cached is a page (page) or a picture (body) as it was at a time.
type cached struct {
	page httpx.Packed
	body []byte
	at   time.Time
	ttl  time.Duration // how long a page is reused
}

// keptFor is how long the cache holds what it does not hold for longer (ttl): a
// picture is reused for that long. What is older is dropped, or a crawler that
// reads every page once would leave every page in memory.
const keptFor = time.Minute

// keep puts c in the cache. The caller holds w.mu.
func (w *Web) keep(key string, c cached) {
	if c.at.Sub(w.sweptAt) >= CacheTTL || c.at.Before(w.sweptAt) {
		maps.DeleteFunc(w.cache, func(_ string, old cached) bool { return c.at.Sub(old.at) >= max(keptFor, old.ttl) })
		w.sweptAt = c.at
	}

	// The cache is keyed by URL; cap it so that junk URLs cannot grow it
	// without bound.
	if len(w.cache) > 4000 {
		w.cache = map[string]cached{}
	}

	w.cache[key] = c
}

// New parses the templates. It fails at boot, not on the first request, if a
// template does not parse.
func New(d Deps) (*Web, error) {
	if d.Now == nil {
		d.Now = time.Now
	}

	if d.Track == nil {
		d.Track = func(string, string, map[string]any) {}
	}

	if d.Logf == nil {
		d.Logf = func(string, ...any) {}
	}

	if d.Root == nil {
		d.Root = context.Background()
	}

	d.BaseURL = strings.TrimRight(d.BaseURL, "/")

	w := &Web{
		Deps: d, sets: map[string]*template.Template{}, cache: map[string]cached{}, making: map[string]chan struct{}{},
		reportLimit:     httpx.NewLimiter(1, 10*time.Minute),
		suggestLimit:    httpx.NewLimiter(3, time.Hour),
		contributeLimit: httpx.NewLimiter(3, time.Hour),
		ownerLimit:      httpx.NewLimiter(20, time.Hour),
		apiLimit:        httpx.NewLimiter(60, time.Minute),
		issueLimit:      httpx.NewLimiter(5, time.Hour),
		issueLimitAll:   httpx.NewLimiter(300, time.Hour),
	}

	w.browserAnalytics()

	tfs, err := fs.Sub(d.Files, "web/templates")
	if err != nil {
		return nil, err
	}

	if w.static, err = fs.Sub(d.Files, "web/static"); err != nil {
		return nil, err
	}

	if err = w.readLogos(); err != nil {
		return nil, err
	}

	names, err := fs.Glob(tfs, "*.html")
	if err != nil {
		return nil, err
	}

	fm := funcs()
	for name, f := range lookFuncs() {
		fm[name] = f
	}

	fm["asset"], fm["logo"] = w.assetURL, w.logo

	shared := []string{"layout.html", "partials.html", "impact_parts.html", "look_layout.html", "look_parts.html", "look_tower.html", "logo.html", "app_profile.html", "services_parts.html", "app_password_parts.html", "app_mail_preview.html", "app_guide.html", "ask_box.html"}

	set := template.New("pages").Funcs(fm)
	defined := map[string]string{} // template -> the file that defines it

	for _, n := range names {
		if n == "placeholder.html" {
			continue
		}

		src, err := fs.ReadFile(tfs, n)
		if err != nil {
			return nil, err
		}

		name, text := strings.TrimSuffix(n, ".html"), string(src)

		// Every page calls its own part "content", or "bare" where it is the
		// whole answer: in the one set each goes by the page's name.
		page := !slices.Contains(shared, n)
		if page {
			text = strings.NewReplacer(`{{define "content"}}`, `{{define "`+contentOf(name)+`"}}`, `{{define "bare"}}`, `{{define "`+bareOf(name)+`"}}`).Replace(text)
		}

		// Templates of the signed-in app define "app_<name>" and are wrapped
		// in the page chrome here.
		if page && strings.HasPrefix(name, "app_") {
			text += `{{define "` + contentOf(name) + `"}}{{if or .Section .Auth}}{{template "` + name + `" .D}}{{else}}<div class="wrap text">{{template "` + name + `" .D}}</div>{{end}}{{end}}`
		}

		// Of two templates with one name the set would keep the last, on every
		// page.
		for _, m := range defineRE.FindAllStringSubmatch(text, -1) {
			if in, ok := defined[m[1]]; ok {
				return nil, fmt.Errorf("template %s: %q is defined in %s already", n, m[1], in)
			}

			defined[m[1]] = n
		}

		if _, err := set.New(n).Parse(text); err != nil {
			return nil, fmt.Errorf("template %s: %w", n, err)
		}

		if !page {
			continue
		}

		if set.Lookup(contentOf(name)) == nil && set.Lookup(bareOf(name)) == nil {
			return nil, fmt.Errorf("template %s defines neither content nor bare", n)
		}

		w.sets[name] = set
	}

	return w, nil
}

// PublicLimit is the per-address limit of the endpoints that need no key. The
// API uses this very limiter, and /docs/api states its numbers.
func (w *Web) PublicLimit() *httpx.Limiter { return w.apiLimit }

// Page is what every template receives.
type Page struct {
	Title     string
	Desc      string
	Canonical string
	OG        string // share image URL
	OGAlt     string // the share image in words
	ShareDesc string // the line under the title where a link is shared; "" is Desc
	Nav       string // which nav item is current
	OwnSearch bool   // the page has its own search field, so the header shows none
	NoIndex   bool
	// Markdown is the address of the same page as text, "" when it has none.
	Markdown string
	// Section is set on the pages of the signed-in app and of /admin: they
	// render in the sidebar shell, and Section is the sidebar item that is
	// current. Auth renders a page on its own, centred, with no site chrome:
	// the sign-in pages.
	Section string
	Auth    bool
	JSONLD  []template.HTML
	Crumbs  []Crumb

	S    *engine.Snapshot
	Base string
	Now  time.Time
	D    any

	// Content is the page's own part, rendered; the layout puts it in place.
	Content template.HTML

	Viewer                                 Viewer
	Live                                   bool   // refresh the #live region with HTMX every 30 seconds
	LiveURL                                string // the URL HTMX refetches
	Ads                                    bool
	AdsProvider, AdsID                     string
	LaunchURL                              string // the launch listing the strip links to; empty for no strip
	AhrefsKey                              string // the Ahrefs Web Analytics site key; empty for no script
	GoogleTagID                            string // the Google Analytics 4 tag ID; empty for no script
	MyServices                             bool   // teams can add their own services here (SITES_PRIVATE)
	AgentSignup                            bool   // an agent can open an account by itself (AGENT_SIGNUP)
	Consent                                bool   // an analytics library that can set a cookie is on: show the cookie choice
	MakerName, ContactEmail                string // who makes this instance and where to write; both or neither
	Selling                                bool   // the paid plans are sold: the refund policy is linked
	Seller                                 string // who sells; set while Selling
	PostHogKey, PostHogHost, PostHogAssets string
	PostHogUI                              string // the PostHog app, named when events go through our proxy

	// A page that would open empty is not linked: these say which exist.
	HasReports, HasFastest bool
	// HasSpeed is true where /fastest-llm-api has something to show: the
	// ranking (HasFastest) or the cards of the providers we call.
	HasSpeed bool
	// HasCompare is true where two services can be put side by side.
	HasCompare  bool
	ReportsHref string // the newest report; set with HasReports
	// Guided: the page has the guide, or its example of an alert, in it.
	Guided bool
	// Issues: visitors can report an issue here (/report-an-issue).
	Issues bool

	// Track: visitors can submit a website here. Sites: the operators' list
	// of them exists.
	Track, Sites bool

	// Appointments: people can follow a doctor here (/human).
	Appointments bool

	// Chat puts the box of the visitor chat into the page: see askPages.
	Chat      bool
	ChatRules *ChatRules

	// Outage3D loads the 3D view's script and styles, City the picture and the
	// chooser of the home page.
	Outage3D, City bool

	// Look is set on a page of the new look: it loads look.css in place of
	// app.css and stands in "look-layout" (lookPages).
	Look bool

	// AuthCity is the city of the home page beside a sign-in form.
	AuthCity *authCity

	// Plain is set on a page about one of the big services that are outside
	// the subject of the site: nothing on it calls that a Super Intelligence
	// service (plain.go).
	Plain bool

	// Service is the slug of the one service a page is about, or "". The
	// header's "Get alerts" carries it to the waitlist.
	Service string

	owned    func(serviceID uint32) (domain string, confirmed time.Time)
	sponsors func(admin bool) SponsorSpot

	// HasUsage: there is a page of what people use.
	HasUsage bool
	// HasStorage: there is a page that checks the storage bucket.
	HasStorage bool

	described bool // the WebPage structured data has been added
	caps      Capabilities
	indexed   bool // an account page that a search engine may list
}

// Can reports whether a feature is live on this instance. A template asks it
// for every entry point: live, or "coming soon" with the waitlist.
func (p *Page) Can(feature string) bool { return p.caps != nil && p.caps.Live(feature) }

// KeepsKeys reports whether this instance runs checks with a customer's own
// key, which it then stores.
func (p *Page) KeepsKeys() bool { return p.caps != nil && p.caps.KeepsKeys() }

// NoAccount reports whether alerts can be set up here without an account:
// they are live, and a webhook address can be stored.
func (p *Page) NoAccount() bool { return p.Can("alerts") && storesSecrets(p.caps) }

// OwnApp reports whether a visitor can have their own website watched from
// this page: the switch is on (SITES_PRIVATE) and there is a way to sign in.
func (p *Page) OwnApp() bool { return p.MyServices && p.Can("signin") }

// AgentRules are the limits of accounts that agents open, as the pages state
// them.
type AgentRules struct {
	Hour, Day, Range, All, Places, Services, Changes, ChangesDay, Kept, NewPlaces int
	IdleDays, KeptDays, NoticeDays, ClaimMinutes                                  int
	ClaimCookie                                                                   string
}

// Agents are those limits, taken from the code that enforces them.
func (*Page) Agents() AgentRules {
	days := func(d time.Duration) int { return int(d / (24 * time.Hour)) }
	k := account.Kept()

	return AgentRules{
		Hour: account.SignupsPerHour, Day: account.SignupsPerDay, Range: account.SignupsPerRange, All: account.SignupsInAll,
		Places: account.UnclaimedPlaces, Services: account.LimitsFor(account.Free).MaxAlertServices, Changes: account.UnclaimedChanges, ChangesDay: account.UnclaimedChangesDay, Kept: account.MaxUnclaimed, NewPlaces: account.PlacesPerHour,
		IdleDays: days(account.UnclaimedIdle), KeptDays: days(account.UnclaimedKept), NoticeDays: days(account.UnclaimedNotice),
		ClaimCookie: k.ClaimCookie, ClaimMinutes: int(k.ClaimTTL / time.Minute),
	}
}

// AlertChannels names the places an alert can be sent to from here: a chat or
// webhook address is kept only where it can be stored encrypted.
func (p *Page) AlertChannels() string {
	if storesSecrets(p.caps) {
		return "Email, Slack, Discord or Google Chat."
	}

	return "Email."
}

// OnServices reports whether the menu marks Services: the list, and every page
// of one service. The home page is under the logo.
func (p *Page) OnServices() bool {
	return p.Nav == "tools" || (p.Nav == "status" && p.Canonical != p.Base+"/")
}

// DriftReady reports whether the drift leaderboard is put forward: linked
// from the header (driftReady).
func (p *Page) DriftReady() bool { return p.S != nil && driftReady(p.S) }

// AlertsHref is where "Get alerts" leads from this page. With alerts live it
// is where they are set up (/alerts), never the weekly email's form. While they
// are coming soon it is their waitlist, with this page's service.
func (p *Page) AlertsHref() string {
	switch {
	case p.Appointments && p.Canonical == p.Base+appointmentsPath:
		return "#alerts" // its own: whoever looks for a doctor is not after an API
	case p.Can("alerts") && p.Service != "":
		return "/alerts?service=" + p.Service
	case p.Can("alerts"):
		return "/alerts"
	case p.Service != "":
		return "/waitlist?feature=alerts&service=" + p.Service
	}

	return "/waitlist?feature=alerts"
}

// appointmentsPath is the page of internal/human. Nothing links to it.
const appointmentsPath = "/human"

// weeklyPath is the page that takes an address for the weekly email.
const weeklyPath = "/weekly"

// WeeklyHref is where the footer's "Weekly email" leads: its own page while the
// email is sent; while it is coming soon, its waitlist.
func (p *Page) WeeklyHref() string {
	if p.Can("weekly_email") {
		return weeklyPath
	}

	return "/waitlist?feature=weekly_email"
}

// Popular is the footer's short row of "is it down" pages.
func (p *Page) Popular() []quickCheck {
	if p.S == nil {
		return nil
	}

	return quickChecks(p.S, 5)
}

// RepoURL is the project's one public repository: the code, its issues and
// its releases. No page links to any other.
const RepoURL = "https://github.com/opensi-health/opensi-health"

// Repo is RepoURL, for the templates.
func (*Page) Repo() string { return RepoURL }

// WeeklyPromise is the one sentence about the weekly email.
func (p *Page) WeeklyPromise() string {
	if p.caps == nil {
		return ""
	}

	return p.caps.WeeklyPromise()
}

// contactRE is an email address plain enough to put in a mailto link.
var contactRE = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}$`)

// maker returns the maker's name and contact address as the pages show them:
// both, or neither. A name alone gives a reader nowhere to write, and a value
// that is not an address is never put in a link.
func maker(name, email string) (string, string) {
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	if name == "" || len(email) > 254 || !contactRE.MatchString(email) {
		return "", ""
	}

	return name, email
}

// launchLink is the address the launch strip links to: the setting when it
// is an https address with a host, and nothing otherwise. A value of any
// other shape is never put in a link.
func launchLink(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}

	return u.String()
}

// Crumb is one breadcrumb.
type Crumb struct {
	Name, URL string
}

func (w *Web) page(title, desc, canonical string) *Page {
	p := &Page{
		Title: title, Desc: desc, Canonical: w.BaseURL + canonical, Base: w.BaseURL,
		S: w.Engine.Snapshot().Public(), Now: w.Now().UTC(),
		Ads: w.AdsProvider != "", AdsProvider: w.AdsProvider, AdsID: w.AdsID,
		LaunchURL:   launchLink(w.LaunchURL),
		AhrefsKey:   w.ahrefsKey(),
		GoogleTagID: w.googleTagID(),
		Consent:     w.setsCookies(),
		caps:        w.Caps, Issues: w.Issues != nil, MyServices: w.PrivateChecks != nil, AgentSignup: w.AgentSignup,
		owned: w.Owned, sponsors: w.Sponsors, HasUsage: w.Usage != nil, HasStorage: w.Storage != nil,
		PostHogKey: w.PostHogKey, PostHogHost: w.PostHogHost, PostHogAssets: w.PostHogAssets, PostHogUI: w.postHogUI,
		Track: w.SitesOn(), Sites: w.SitesOn(), Appointments: w.Appointments,
		Chat: w.ChatOpen(), ChatRules: w.ChatRules,
	}

	worst := status.Operational
	if v := p.S.Totals.Worst; v != nil {
		worst = v.Status
	}

	p.share("site", "OpenSI Health: "+heroHeadline+".", worst)

	p.MakerName, p.ContactEmail = maker(w.MakerName, w.ContactEmail)

	if p.Selling = w.Selling(); p.Selling {
		p.Seller = w.Seller
	}

	// The links go to the newest month itself: /reports only redirects there,
	// and a link to a redirect costs a crawler a hop on every page.
	if w.Reports != nil {
		if months := w.Reports.Months(p.S, p.Now); len(months) > 0 {
			p.HasReports, p.ReportsHref = true, "/reports/"+months[0]
		}
	}

	p.HasFastest = FastestReady(p.S)

	p.HasSpeed = p.HasFastest || hasGrid(p.S)

	p.HasCompare = len(w.comparable(p.S)) >= 2

	return p
}

// ownerLine is what a service's page says about the people who run it: the
// domain they can show is theirs, and since when somebody has.
type ownerLine struct{ Domain, Since string }

// Claims reports whether people can claim the page of their service.
func (p *Page) Claims() bool { return p.owned != nil }

// OwnerOf is the ownerLine of a service, or nil where claims are off.
func (p *Page) OwnerOf(id uint32) *ownerLine {
	if p.owned == nil {
		return nil
	}

	domain, at := p.owned(id)

	l := &ownerLine{Domain: domain}
	if !at.IsZero() {
		l.Since = at.UTC().Format("2 Jan 2006")
	}

	return l
}

func (p *Page) crumbs(c ...Crumb) *Page {
	p.Crumbs = c

	items := make([]map[string]any, 0, len(c))
	for i, x := range c {
		item := map[string]any{"@type": "ListItem", "position": i + 1, "name": x.Name}
		if x.URL != "" {
			item["item"] = p.Base + x.URL
		}

		items = append(items, item)
	}

	p.JSONLD = append(p.JSONLD, JSONLD(map[string]any{
		"@context": "https://schema.org", "@type": "BreadcrumbList", "itemListElement": items,
	}))

	return p
}

// describe adds the page's own description to its structured data, so that
// what a search engine reads as data carries both terms, as the head does.
// It is added once, when the page is rendered.
func (p *Page) describe() {
	// Every page passes here once before it is rendered: the description is
	// made to fit a search result, whatever built it.
	p.plain()
	p.Desc = clipDesc(p.Desc)

	if p.Desc == "" || p.NoIndex || p.described {
		return
	}

	p.described = true
	p.JSONLD = append(p.JSONLD, JSONLD(map[string]any{
		"@context": "https://schema.org", "@type": "WebPage", "name": p.Title, "url": p.Canonical, "description": p.Desc,
		"isPartOf": map[string]any{"@type": "WebSite", "name": "OpenSI Health", "url": p.Base + "/"},
	}))
}

// authCity is what the picture beside a sign-in form reads: every service with
// its status, as on the home page.
type authCity struct {
	City  []cityLight
	Signs string
	Host  *catalog.Service
}

// authCity is nothing while our own monitoring runs late: a lit city would say
// that all is well.
func (w *Web) authCity(p *Page) *authCity {
	if p.S == nil || p.S.MonitoringDegraded {
		return nil
	}

	c := &authCity{City: w.cityOf(p.S.AI(), p.Now), Signs: w.signsURL(), Host: w.hostOf()}
	if len(c.City) == 0 {
		return nil
	}

	return c
}

// defineRE finds the names a template file defines.
var defineRE = regexp.MustCompile(`\{\{-?\s*define\s+"([^"]+)"`)

// contentOf and bareOf are what a page's "content" and "bare" are called in
// the set that all pages share.
func contentOf(page string) string { return "content of " + page }
func bareOf(page string) string    { return "bare " + page }

// html renders a named template inside the layout.
func (w *Web) html(name string, p *Page) ([]byte, error) {
	t := w.sets[name]
	if t == nil {
		return nil, fmt.Errorf("no template %q", name)
	}

	p.describe()

	if !askPages[name] {
		p.Chat = false
	}

	entry := "layout"

	switch {
	case t.Lookup(bareOf(name)) != nil:
		entry = bareOf(name)
	case p.Section != "":
		entry = "shell"
	case p.Auth:
		entry, p.Look, p.AuthCity = "look-auth", true, w.authCity(p)
	case lookPages[name]:
		entry, p.Look = "look-layout", true
	}

	var buf bytes.Buffer

	// The page's own part comes first: the layout, one for every page, puts it
	// in its place as it is.
	if part := contentOf(name); t.Lookup(part) != nil {
		if err := t.ExecuteTemplate(&buf, part, p); err != nil {
			return nil, fmt.Errorf("render %s: %w", name, err)
		}

		p.Content = template.HTML(buf.String()) //nolint:gosec // our own template wrote and escaped it
		buf.Reset()
	}

	if err := t.ExecuteTemplate(&buf, entry, p); err != nil {
		return nil, fmt.Errorf("render %s: %w", name, err)
	}

	return buf.Bytes(), nil
}

// public serves a cached public page. build is only run on a cache miss.
func (w *Web) public(ctx *gofr.Context, key string, build func() (string, *Page, error)) (any, error) {
	return w.publicFor(ctx, CacheTTL, key, build)
}

// publicFor is public for a page that is reused for ttl. A page that shows the
// status of anything is reused for CacheTTL and no longer.
func (w *Web) publicFor(ctx *gofr.Context, ttl time.Duration, key string, build func() (string, *Page, error)) (any, error) {
	ex := httpx.From(ctx)
	now := w.Now()

	// The cache is shared between visitors, so a signed-in visitor gets a
	// page of their own: their navigation, and no ads on a paid plan.
	if w.Viewer != nil && w.SessionCookie != "" && ex.Cookie(w.SessionCookie) != "" {
		if v := w.Viewer(ctx); v.SignedIn {
			name, p, err := build()
			if err != nil {
				return w.fail(ctx, err)
			}

			p.Viewer = v

			body, err := w.html(name, p)
			if err != nil {
				ctx.Logger.Errorf("%v", err)

				return w.fail(ctx, err)
			}

			ex.SetHeader("Cache-Control", "private, no-store")

			return httpx.HTML(body), nil
		}
	}

	c, done := w.kept(ctx, key, now)
	if done == nil {
		return w.answer(ctx, c.page, "hit")
	}

	defer done()

	name, p, err := build()
	if err != nil {
		return w.fail(ctx, err)
	}

	body, err := w.html(name, p)
	if err != nil {
		ctx.Logger.Errorf("%v", err)

		return w.fail(ctx, err)
	}

	page := httpx.Pack(body)

	w.mu.Lock()
	w.keep(key, cached{page: page, at: now, ttl: ttl})
	w.mu.Unlock()

	return w.answer(ctx, page, "miss")
}

// answer sends a page of the cache.
func (w *Web) answer(ctx *gofr.Context, page httpx.Packed, x string) (any, error) {
	ex := httpx.From(ctx)

	f, err := ex.Page(page)
	if err != nil {
		return w.fail(ctx, err)
	}

	ex.SetHeader("Cache-Control", "public, max-age=15")
	ex.SetHeader("X-Cache", x)

	return f, nil
}

// kept is the page the cache holds for key, and a nil done. With none it is
// the caller's to make, and to call done after. Many visitors who come for
// one page at once, as in an outage, wait for the first one's.
func (w *Web) kept(ctx context.Context, key string, now time.Time) (c cached, done func()) {
	for waited := false; ; waited = true {
		w.mu.Lock()

		if c, ok := w.cache[key]; ok && now.Sub(c.at) < c.ttl {
			w.mu.Unlock()

			return c, nil
		}

		made := w.making[key]

		// The one we waited for has made no page to keep, an unknown service
		// for one: everybody who waited goes on alone.
		if waited {
			w.mu.Unlock()

			return cached{}, func() {}
		}

		if made == nil {
			made = make(chan struct{})
			w.making[key] = made
			w.mu.Unlock()

			return cached{}, func() {
				w.mu.Lock()
				delete(w.making, key)
				w.mu.Unlock()

				close(made)
			}
		}

		w.mu.Unlock()

		select {
		case <-made:
		case <-ctx.Done():
			return cached{}, func() {}
		}
	}
}

// private renders a page that must not be cached or shared.
func (w *Web) private(ctx *gofr.Context, name string, p *Page) (any, error) {
	p.NoIndex = !p.indexed

	body, err := w.html(name, p)
	if err != nil {
		ctx.Logger.Errorf("%v", err)

		return w.fail(ctx, err)
	}

	httpx.From(ctx).SetHeader("Cache-Control", "no-store")

	return httpx.HTML(body), nil
}

// fail renders the error page with the right status.
func (w *Web) fail(ctx *gofr.Context, err error) (any, error) {
	code := 500
	msg := "Something went wrong on our side."

	if he, ok := err.(httpx.Error); ok { //nolint:errorlint // httpx.Error is returned unwrapped
		code, msg = he.Code, he.Message
	}

	p := w.page(titled(strconv.Itoa(code)), msg, "/")
	path := httpx.From(ctx).Path

	// The name of a submitted website, right or wrong, goes no further.
	if httpx.NamesSite(path) {
		p, path = w.quiet(ctx, titled(strconv.Itoa(code)), msg, "/"), "/"
	}

	// Somebody signed in keeps their way back.
	if code == 404 && !p.Viewer.SignedIn && w.Viewer != nil && w.SessionCookie != "" && httpx.From(ctx).Cookie(w.SessionCookie) != "" {
		p.Viewer = w.Viewer(ctx)
	}

	p.NoIndex = true
	// Path is the page the alerts form of a 404 says it was on.
	p.D = map[string]any{"Code": code, "Message": msg, "Path": path}

	p.OwnSearch = true // a page that is not here has the search in its middle
	body, rerr := w.html("error", p)
	if rerr != nil {
		return nil, err
	}

	httpx.From(ctx).SetHeader("Cache-Control", "no-store")

	return httpx.HTML(body), httpx.Error{Code: code, Message: msg}
}

// unrouted is the path parameter of the catch-all: every path except the ones
// GoFr answers itself, which it registers after ours and so behind this one:
// everything under /.well-known. /favicon.ico has a route of its own, and the
// pattern leaves it out as well. The router's regexp has no "not", so the
// pattern lists every way of not being that word.
var unrouted = func() string {
	const word = "favicon.ico"

	alt := []string{"[^." + word[:1] + "].*", regexp.QuoteMeta(word) + ".+"}

	for i := 1; i < len(word); i++ {
		head := regexp.QuoteMeta(word[:i])
		alt = append(alt, head, head+"[^"+word[i:i+1]+"].*")
	}

	return strings.Join(alt, "|")
}()

// notFound answers a GET that no other route matched with the site's 404
// page. Under /api the answer stays the JSON an API client can read.
func (w *Web) notFound(ctx *gofr.Context) (any, error) {
	if p := ctx.PathParam("path"); p == "api" || strings.HasPrefix(p, "api/") {
		return nil, gofrHTTP.ErrorInvalidRoute{}
	}

	return w.fail(ctx, httpx.NotFound("Look for a service, or go to the live status."))
}

// NotHere is what a page answers a visitor for whom there is no such page: the
// same as an address where there is nothing.
func (w *Web) NotHere(ctx *gofr.Context) (any, error) { return w.notFound(ctx) }

// RegisterNotFound adds the catch-all. The router serves the first route that
// matches, so this is called after every other route of the program is added.
func (w *Web) RegisterNotFound(app *gofr.App) {
	app.GET("/{path:"+unrouted+"}", w.notFound)
}

// Page implements account.Renderer: it wraps a content template of the
// signed-in app in the site layout.
func (w *Web) Page(ctx *gofr.Context, name string, data map[string]any) (any, error) {
	title := "OpenSI Super Intelligence health check"
	if t, ok := data["Title"].(string); ok && t != "" {
		title = titled(t)
	} else if n := PageName(name); n != "" {
		title = titled(n)
	}

	p := w.page(title, pageDescs[name], httpx.From(ctx).Path)
	p.D = data
	p.Nav = "app"

	if w.Viewer != nil {
		p.Viewer = w.Viewer(ctx)
	}

	// Signed in, a page is in the app's shell: the dashboard says which
	// section it is, and an admin page is its own section. Signed out, an
	// account page stands on its own, as the sign-in page always does.
	switch {
	case name == "app_waitlist":
		// The waitlist form is a public page, whoever opens it. Its first
		// sentence is its description.
		p.Desc, _ = data["Lead"].(string)

		// The page to leave it from has a link's token in its address.
		if data["Leave"] != nil {
			p.Auth = true
			p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent = "", "", "", false
		}
	case name == "app_connect":
		// So is setting up alerts without an account. Only its first step
		// loads the analytics scripts: every later one shows a secret, or has
		// the link's token in its address, and a script would send it on.
		if data["Step"] != "setup" {
			p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent = "", "", "", false
		}
	case name == "app_owner":
		// So is the page for the people behind a service. Once somebody is
		// signed in it shows their address and what they wrote, so no
		// analytics script is loaded.
		if data["Session"] != nil {
			p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent = "", "", "", false
		}

		data["Contact"] = p.ContactEmail
	case name == "app_signin" || name == "app_signin_sent" || name == "app_password" || name == "app_passkeys" || name == "app_github" || name == "app_alert_email":
		// Signing in, and confirming an alert address from an email, stand
		// on their own, signed in or not: they carry nothing of the
		// visitor's account. A password or a code is typed there, so no
		// script but our own is on the page.
		p.Auth = true
		data["Issues"] = p.Issues
		p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent = "", "", "", false
	case name == "app_watch":
		// A public page. Once an address was typed it holds that address.
		if p.indexed = data["Address"] == ""; !p.indexed {
			p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent = "", "", "", false
		}
	case name == "app_human":
		noStats(p)
	case name == "app_sponsor":
		// A public page. Once the form was sent it holds an address.
		if p.indexed = data["Error"] == nil && data["Test"] != true; !p.indexed {
			noStats(p)
		}

		data["Contact"], data["Seller"] = p.ContactEmail, p.Seller
	case name == "app_sponsor_order":
		// Whoever has its link can open it, so nothing sends the link on.
		noStats(p)

		data["Contact"] = p.ContactEmail
	case name == "app_claim":
		// Whoever has its link can take the account over, so no script that
		// counts a visit runs here.
		p.Auth = true
		p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent = "", "", "", false
	case name == "app_consent" || name == "app_connected":
		// Connecting an app stands on its own too, and one of its pages
		// holds a code for the app: no script that counts a visit runs here.
		p.Auth = true
		p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent = "", "", "", false
	case name == "app_newsletter":
		// A link of the weekly email has its token in the address, so no
		// analytics script is loaded: each would send the address on.
		p.Auth = true
		p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent = "", "", "", false
		data["Contact"] = p.ContactEmail
	case p.Viewer.SignedIn && adminSections[name] != "" && p.Viewer.Admin:
		p.Section = adminSections[name]

		// Other people's words and addresses are on them.
		if name == "app_owners_admin" || name == "app_waitlist_admin" || name == "app_free_pro" || name == "app_offers" || name == "app_sponsors" || name == "app_write" || name == "app_agents_admin" {
			noStats(p)
		}
	case p.Viewer.SignedIn:
		p.Section, _ = data["Section"].(string)
		if p.Section == "" {
			p.Section = "none"

			// An answer to something sent from a page of /admin.
			if at := httpx.From(ctx).Path; p.Viewer.Admin && (at == "/admin" || strings.HasPrefix(at, "/admin/")) {
				p.Section = "admin-none"
			}
		}
	default:
		p.Auth = true
	}

	// The page Slack or Discord sends people back to, whichever it is, has
	// their code in its address.
	if strings.HasPrefix(httpx.From(ctx).Path, "/connect/") {
		p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent = "", "", "", false
	}

	if p.Section == "services" {
		// Names and addresses that are nobody else's: no script that counts
		// or records a visit runs on these pages.
		p.PostHogKey, p.AhrefsKey, p.GoogleTagID, p.Consent = "", "", "", false
	}

	// The card in the corner, or the picture of an alert, is on it.
	p.Guided = data["Guide"] != nil || data["Example"] != nil

	return w.private(ctx, name, p)
}

// version is the short content hash an asset's URL carries, or "" for a file
// that does not exist.
func (w *Web) version(name string) string {
	if v, ok := w.versions.Load(name); ok {
		return v.(string)
	}

	b, err := fs.ReadFile(w.static, name)
	if err != nil {
		return ""
	}

	sum := sha256.Sum256(b)
	v := hex.EncodeToString(sum[:6])

	w.versions.Store(name, v)

	return v
}

// assetURL is the address of a static file. It carries a hash of the file, so
// a new build is never served from a browser's cache of the old one.
func (w *Web) assetURL(name string) string {
	v := w.version(name)
	if v == "" {
		return "/static/" + name
	}

	return "/static/" + name + "?v=" + v
}

// asset serves an embedded static file.
func (w *Web) asset(ctx *gofr.Context) (any, error) {
	name := path.Clean("/" + ctx.PathParam("path"))[1:]

	b, err := fs.ReadFile(w.static, name)
	if err != nil || w.hiddenLogo(name) {
		return nil, httpx.NotFound("no such file")
	}

	ct := mime.TypeByExtension(path.Ext(name))
	if ct == "" {
		ct = "application/octet-stream"
	}

	// A year, but only for a URL that names the content it returns: a font
	// (never replaced under the same name) or the file's own hash. Any other
	// ?v= would pin whatever this build serves to a URL of someone's choosing.
	ex := httpx.From(ctx)
	if v := ex.Query.Get("v"); strings.HasPrefix(name, "fonts/") || (v != "" && v == w.version(name)) {
		ex.SetHeader("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		ex.SetHeader("Cache-Control", "public, max-age=3600")
	}

	return httpx.Bytes(ct, b), nil
}

// favicon answers the address a browser, a feed reader or a search engine asks
// for by itself. Without it GoFr answers with its own icon.
func (w *Web) favicon(ctx *gofr.Context) (any, error) {
	b, err := fs.ReadFile(w.static, "favicon.ico")
	if err != nil {
		return nil, httpx.NotFound("no such file")
	}

	httpx.From(ctx).SetHeader("Cache-Control", "public, max-age=3600")

	return httpx.Bytes("image/x-icon", b), nil
}

// Register adds every route of the public site.
func (w *Web) Register(app *gofr.App) {
	app.GET("/static/{path:.*}", w.asset)
	app.GET("/favicon.ico", w.favicon)

	app.GET("/", w.home)
	app.GET(weeklyPath, w.weekly)
	app.GET("/status/{slug}", w.status)
	app.GET("/status/{slug}/{model}", w.model)
	app.GET("/is-{slug}-down", w.isDown)
	app.GET("/tools", w.tools)
	app.GET("/tools/{category}", w.tools)
	app.GET("/incidents", w.incidents)
	app.GET("/incidents/{id}", w.incident)
	app.GET("/compare/{a}-vs-{b}", w.compare)
	app.GET("/fastest-llm-api", w.fastest)
	w.registerFamilies(app)
	w.registerHubs(app)
	app.GET("/drift", w.drift)
	app.GET("/map", w.impactMap)
	app.GET("/problem-days", w.problemDays)
	app.GET("/down-or-me", w.downOrMe)
	app.GET("/reports", w.report)
	// Before the page: {month} alone also matches "2026-12.csv".
	app.GET("/reports/{month}.csv", w.reportCSV)
	app.GET("/reports/{month}", w.report)

	for _, s := range []string{"methodology", uptimeCounted, "pricing", "about", "privacy", "terms", "refund"} {
		app.GET("/"+s, w.static_(s))
	}

	app.GET("/docs/api", w.static_("docs_api"))
	w.registerHowtos(app)

	app.GET("/badge/{slug}.svg", w.badge)
	app.GET("/embed/{slug}", w.embed)
	app.GET("/og/{slug}.png", w.og)
	app.GET("/sitemap.xml", w.sitemap)
	app.GET("/robots.txt", w.robots)
	app.GET("/llms.txt", w.llms)

	if w.DirectoryProof != "" {
		app.GET("/.well-known/openai-apps-challenge", siteProof(w.DirectoryProof))
	}

	if w.RegistryProof != "" {
		app.GET("/.well-known/mcp-registry-auth", siteProof(w.RegistryProof))
	}

	if indexnow.Valid(w.IndexNowKey) {
		app.GET("/"+w.IndexNowKey+".txt", w.indexNowKey)
	}
	app.GET("/rss/incidents.xml", w.rss)
	app.GET("/rss/{slug}.xml", w.rssService)

	app.GET("/report", w.reportFind)
	app.POST("/report/{slug}", w.reportProblem)
	app.POST("/report/{slug}/undo", w.reportUndo)
	app.POST("/suggest", w.suggest)
	app.GET("/contribute", w.contribute)
	w.registerAI(app)
	app.POST("/contribute/send", w.contributeSend)

	w.registerIssues(app)
	w.registerSites(app)

	app.GET("/admin", w.admin)
	app.GET("/admin/spend", w.admin)
	app.GET("/admin/config", w.admin)
	app.GET("/admin/usage", w.adminUsage)
	app.GET("/admin/storage", w.adminStorage)
	app.POST("/admin/storage", w.adminStorageCheck)
	app.POST("/admin/reload", w.adminReload)
	app.POST("/admin/cause/{incident}/hide", w.adminHideCause)

	app.POST("/internal/ingest", w.ingest)
}

// sortedKeys is a small helper for stable iteration in templates' data.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	sort.Strings(out)

	return out
}

// PageName is the name an account page carries in its title when the handler
// gave none: a tab then says which page it is.
func PageName(template string) string { return pageNames[template] }

// pageDescs is the meta description of an account page. The pages are not
// indexed, but a shared link and a browser's history still show it.
var pageDescs = map[string]string{
	"app_signin":      "Sign in to OpenSI Health to choose the services you get alerts for.",
	"app_signin_sent": "We emailed you a sign-in link for OpenSI Health.",
	"app_alert_email": "Confirm the address that OpenSI Health alerts go to.",
	"app_password":    "Choose the password of your OpenSI Health account.",
	"app_passkeys":    "The passkeys that sign in to your OpenSI Health account.",
	"app_github":      "GitHub as a way to sign in to your OpenSI Health account.",
	"app_claim":       "Take over an OpenSI Health account that an agent opened for you.",
	"app_consent":     "Let an app watch your own projects in your OpenSI Health account.",
	"app_connected":   "An app and your OpenSI Health account.",
	"app_human":       "Find appointment times at Superhealth Koramangala and get an email when a matching slot opens.",
	"app_watch":       "Type the address of your website or API. We check it and email you when it stops answering. Free, and only you see it.",
	"app_connect":     "Get told in Slack, Discord or a webhook when a Super Intelligence service has trouble. No account needed.",
	"app_sponsor":     "Get a lit sign with your logo in the 3D city on the home page of OpenSI Health. There are three places. What it costs, the rules, and how to ask.",
	"app_owner":       "For the people who run a service listed on OpenSI Health: confirm its page and send corrections.",
	"app_newsletter":  "Confirm or stop the OpenSI Health weekly email.",
	"app_dashboard":   "Your OpenSI Health alerts, channels, API keys, checks of your own calls and plan.",
}

// AdminSide says whether a page of the sidebar shell shows the admin's menu
// and not the user's own: the page is one of /admin, and an admin asked.
func (p *Page) AdminSide() bool {
	return p.Viewer.Admin && (p.Section == "admin" || strings.HasPrefix(p.Section, "admin-"))
}

// adminSections is the sidebar item of each account page that is an
// operators' page.
var adminSections = map[string]string{
	"app_audit":          "admin-audit",
	"app_waitlist_admin": "admin-waitlist",
	"app_digest":         "admin-digest",
	"app_owners_admin":   "admin-owners",
	"app_free_pro":       "admin-free-pro",
	"app_offers":         "admin-offers",
	"app_sponsors":       "admin-sponsors",
	"app_write":          "admin-write",
	"app_agents_admin":   "admin-agents",
}

var pageNames = map[string]string{
	"app_signin":      "Sign in",
	"app_signin_sent": "Check your inbox",
	"app_alert_email": "Confirm your alert address",
	"app_password":    "Your password",
	"app_passkeys":    "Your passkeys",
	"app_github":      "GitHub sign-in",
	"app_claim":       "Take over an account",
	"app_consent":     "Connect an app",
	"app_connected":   "Connect an app",
	"app_connect":     "Set up alerts",
	"app_watch":       "Watch your website or API",
	"app_newsletter":  "Weekly email",
	"app_dashboard":   "Dashboard",
}
