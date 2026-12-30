package account

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/usage"
)

// Setting up alerts, from the first press to the first message: pick the
// services, press the place, and a test is there. Slack, Discord, Google
// Chat and a webhook need no account. An account is asked for only where
// there is no other way: email, because the address has to be shown to be the
// visitor's, and more services than Free covers.

const (
	// SetupPath is the page. Signed in, it leads to the dashboard's alerts.
	SetupPath   = "/alerts"
	connectPath = SetupPath + "/connect"
	codePath    = SetupPath + "/code"
	managePath  = "/alerts/manage"

	// GuestPath and a token make the link that manages alerts set up without
	// an account. The token is a query parameter named "token", which the
	// request log blanks (httpx.ForLog).
	GuestPath = managePath + "?token="

	pageConnect = "app_connect"

	// codeTTL is how long the code sent to a webhook works, and codeTries
	// how many wrong ones are taken.
	codeTTL   = 15 * time.Minute
	codeTries = 5

	// addressMax is the longest address taken: with the link beside it, it
	// has to fit the column that holds a channel's secret.
	addressMax = 2000

	// askedMax is how many service values of one request are read.
	askedMax = 200

	// connectWindow is the longest window of the limits of these pages.
	connectWindow = time.Hour
)

// ErrNoGuest is a link that manages nothing: mistyped, or already stopped.
var ErrNoGuest = httpx.NotFound("This link no longer works. The alerts it managed were stopped or set up again.")

// GuestInput is what Connect needs. Kind is set when Slack or Discord gave
// the address, Place is what the page calls it ("#alerts"), and Key names the
// same place however often it is connected; both are read from the address
// when empty. Ours: the webhook was made through Discord's approval page.
type GuestInput struct {
	Kind, URL, Place, Key, Secret string
	Ours, Serious                 bool
	Services                      []ServiceRef
}

// GuestView is what a link manages. Stopped: its address is gone, so nothing
// is sent until a test arrives again.
type GuestView struct {
	TeamID           uint64
	Kind, Place      string
	Services         []uint32
	Serious, Stopped bool
}

// Guests sets up and manages alerts without an account. notify.Guests
// implements it.
type Guests interface {
	Address(ctx context.Context, raw string) (kind string, err error)
	SendCode(ctx context.Context, target, code string) error
	SendAccountCode(ctx context.Context, target, code string) error
	Greet(ctx context.Context, kind, target string) error
	Connect(ctx context.Context, in GuestInput) (token string, teamID uint64, err error)
	Guest(ctx context.Context, token string) (GuestView, error)
	Set(ctx context.Context, token string, services []uint32, serious bool) error
	Test(ctx context.Context, token string) error
	Disconnect(ctx context.Context, token string) error
	DropWebhook(ctx context.Context, target string)
}

// HostOf is the host of an address, written one way.
func HostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}

	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

// PlaceOf is what a page may show of a webhook address: its host and the end
// of it.
func PlaceOf(raw string) string {
	if _, err := url.Parse(raw); err != nil {
		return Mask(raw)
	}

	return HostOf(raw) + " " + Mask(raw)
}

// connector is the state of the setup pages.
type connector struct {
	guests Guests
	apps   map[string]*ApprovalApp
	http   *http.Client
	// Setups are bounded by visitor, and for IPv6 by the /48 the visitor is
	// in too. Codes are bounded by the address they go to, by one visitor's
	// asking for one host, by host and, in sent, for the instance.
	// perInstance counts set-ups that connected. codes bounds the codes one
	// visitor enters, tries those for one webhook, used lets each form
	// connect once, and manage bounds one visitor's posts to the managing
	// page.
	perVisitor, perSite, perInstance, sent, codes, tries, used, manage *httpx.Limiter
	perAddress, perAsker, perHost                                      *httpx.Limiter
	// waiting are the codes sent for an account's own places (AddPlace), and
	// places bounds how many of those one account tries.
	waiting *placeCodes
	places  *httpx.Limiter
}

func newConnector(d Deps) *connector {
	return &connector{
		apps: d.Approvals, http: &http.Client{Timeout: 10 * time.Second},
		perVisitor: httpx.NewLimiter(10, connectWindow), perSite: httpx.NewLimiter(30, connectWindow),
		perAddress: httpx.NewLimiter(5, connectWindow), perAsker: httpx.NewLimiter(5, connectWindow), perHost: httpx.NewLimiter(60, connectWindow),
		perInstance: httpx.NewLimiter(300, connectWindow), sent: httpx.NewLimiter(300, connectWindow), manage: httpx.NewLimiter(60, connectWindow),
		waiting: newPlaceCodes(d.Now), places: httpx.NewLimiter(placesPerHour, connectWindow),
		codes: httpx.NewLimiter(60, connectWindow), tries: httpx.NewLimiter(codeTries, codeTTL), used: httpx.NewLimiter(1, codeTTL),
	}
}

// SetGuests turns the setup page on. The dispatcher behind it is built after
// the handlers, so it is set here rather than in Deps.
func (h *Handlers) SetGuests(g Guests) { h.connect.guests = g }

// guestsOn reports whether alerts can be set up without an account here:
// alerts are live, and an address can be stored, which needs ENCRYPTION_KEY.
func (h *Handlers) guestsOn() bool {
	return h.connect.guests != nil && h.d.Cipher.Enabled() && h.caps.Live(FeatureAlerts) && h.d.Services != nil && h.d.ServiceList != nil
}

func (h *Handlers) registerConnect(app *gofr.App) {
	app.GET(SetupPath, h.Setup)
	app.POST(connectPath, h.Connect)
	app.POST(codePath, h.ConnectCode)
	app.GET(managePath, h.Manage)
	app.POST(managePath, h.ManageDo)
	app.GET("/connect/{kind}", h.Approve)
	app.GET("/connect/{kind}/callback", h.Approved)
}

// ---- the page ----

// popular are the services shown first, in this order, by slug. One the
// catalog does not have, or that nothing gives a status, is left out.
var popular = []string{"openai", "anthropic", "cursor", "gemini-api", "github-copilot", "openrouter", "perplexity-api", "deepseek"}

type setupPick struct {
	Slug, Name, Terms string
	Picked            bool
}

// place is one way to be told, as a button.
type place struct{ Kind, Mark, Name, Does string }

func (h *Handlers) places() []place {
	out := []place{
		{ChannelSlack, "Sl", "Slack", "Paste a Slack webhook address."},
		{ChannelDiscord, "Di", "Discord", "Paste a Discord webhook address."},
		{ChannelWebhook, "Wh", "Webhook", "Paste one address. Google Chat works too."},
		{ChannelEmail, "Em", "Email", "Needs your email address."},
	}

	if !InstantEmail(Free) {
		out[3].Does = "One email a day. Needs your email address."
	}

	if h.approval(ChannelSlack) != nil {
		out[0].Does = "Pick a channel in Slack and press Allow."
	}

	if h.approval(ChannelDiscord) != nil {
		out[1].Does = "Pick a channel in Discord and press Authorize."
	}

	return out
}

// serviceList is the list of services, built once for a request.
func (h *Handlers) serviceList(ctx *gofr.Context) []ServiceRef {
	list, _ := httpx.From(ctx).Once("services", func() any { return h.d.ServiceList() }).([]ServiceRef)

	return list
}

// watched is the service of a slug, if an alert about it can be sent.
func (h *Handlers) watched(ctx *gofr.Context, slug string) (ServiceRef, bool) {
	id, name, ok := h.d.Services(strings.TrimSpace(slug))
	if !ok || h.unwatched(slug) {
		return ServiceRef{}, false
	}

	for _, ref := range h.serviceList(ctx) {
		if ref.ID == id {
			return ref, !h.unwatched(ref.Slug)
		}
	}

	return ServiceRef{ID: id, Slug: slug, Name: name}, true
}

// asked are the services of a form or an address: each once, and only those
// an alert can be sent for. A value that repeats is looked up once, and only
// the first askedMax values are read.
func (h *Handlers) asked(ctx *gofr.Context, values []string) []ServiceRef {
	var out []ServiceRef

	seen := map[string]bool{}

	for _, slug := range values[:min(len(values), askedMax)] {
		if slug = strings.TrimSpace(slug); seen[slug] {
			continue
		}

		seen[slug] = true

		if ref, ok := h.watched(ctx, slug); ok && !slices.ContainsFunc(out, func(r ServiceRef) bool { return r.ID == ref.ID }) {
			out = append(out, ref)
		}
	}

	return out
}

// picks lists every service that can be picked: the popular ones and the
// picked ones first, the rest by name.
func (h *Handlers) picks(ctx *gofr.Context, picked map[uint32]bool) (first, rest []setupPick) {
	byID := map[uint32]int{}

	for i, slug := range popular {
		if ref, ok := h.watched(ctx, slug); ok {
			byID[ref.ID] = i + 1
		}
	}

	rank := map[string]int{}

	for _, ref := range h.serviceList(ctx) {
		if h.unwatched(ref.Slug) {
			continue
		}

		p := setupPick{Slug: ref.Slug, Name: ref.label(), Terms: searchTerms(ref.Name, ref.Aliases), Picked: picked[ref.ID]}

		if n := byID[ref.ID]; n > 0 || p.Picked {
			rank[p.Slug] = n
			first = append(first, p)
		} else {
			rest = append(rest, p)
		}
	}

	// A picked one that is not popular has rank 0: it comes first.
	sort.SliceStable(first, func(i, j int) bool { return rank[first[i].Slug] < rank[first[j].Slug] })
	sort.SliceStable(rest, func(i, j int) bool { return strings.ToLower(rest[i].Name) < strings.ToLower(rest[j].Name) })

	return first, rest
}

// Known is the name people know a service by.
func (r ServiceRef) Known() string { return r.label() }

func (r ServiceRef) label() string {
	if r.Label != "" {
		return r.Label
	}

	return r.Name
}

func (h *Handlers) setupPage(ctx *gofr.Context, refs []ServiceRef, serious bool, data map[string]any, failure error) (any, error) {
	picked := map[uint32]bool{}
	for _, r := range refs {
		picked[r.ID] = true
	}

	if data == nil {
		data = map[string]any{"Step": "setup"}
	}

	first, rest := h.picks(ctx, picked)
	data["Title"], data["First"], data["Rest"], data["Serious"] = "Set up alerts", first, rest, serious
	data["Back"] = SetupPath + "?" + url.Values{"service": slugs(refs)}.Encode()
	data["Free"], data["Places"], data["Services"] = LimitsFor(Free).MaxAlertServices, h.places(), refs
	data["Slack"], data["Discord"] = h.approval(ChannelSlack) != nil, h.approval(ChannelDiscord) != nil

	if data["Step"] == "setup" {
		slug := ""
		if len(refs) > 0 {
			slug = refs[0].Slug
		}

		if e := h.exampleFor(slug, nil); e != nil {
			data["Example"] = e
		}
	}

	// That one complaint is done with once a service is ticked (site.js).
	data["PickOne"] = errors.Is(failure, errPickOne)

	return h.page(ctx, pageConnect, nil, data, failure)
}

// Setup is GET /alerts. With services and a place in the address
// (?service=openai&to=slack) it goes straight on to that place, so a link on
// another page is the only press here: it stores nothing and sends nothing.
func (h *Handlers) Setup(ctx *gofr.Context) (any, error) {
	if s, _ := h.Session(ctx); s != nil || !h.guestsOn() {
		return h.alias("/app/alerts")(ctx)
	}

	q := httpx.From(ctx).Query
	refs, to := h.asked(ctx, q["service"]), q.Get("to")

	if !slices.ContainsFunc(h.places(), func(p place) bool { return p.Kind == to }) || overFree(refs) != nil {
		return h.setupPage(ctx, refs, false, nil, nil)
	}

	return h.goTo(ctx, refs, false, to)
}

// goTo leads to where a place is given: Slack's or Discord's own page, the
// field for an address, or, for email, signing in.
func (h *Handlers) goTo(ctx *gofr.Context, refs []ServiceRef, serious bool, to string) (any, error) {
	if to == ChannelEmail {
		// The picks are carried through the sign-in, and the picker of the
		// dashboard opens with them ticked.
		return redirect(signinPath + "?next=" + url.QueryEscape("/app/alerts?"+url.Values{"service": slugs(refs)}.Encode()))
	}

	if h.approval(to) != nil {
		return h.startApproval(ctx, approvalState{Kind: to, Services: slugs(refs), Serious: serious})
	}

	return h.setupPage(ctx, refs, serious, map[string]any{"Step": "paste", "To": to}, nil)
}

var (
	errPickOne      = httpx.BadRequest("Pick at least one service first.")
	errThisSite     = httpx.Forbidden("Please submit the form from this site.")
	errSetups       = httpx.TooMany("That is a lot of setups from here in an hour. Try again later, or sign in.")
	errBusy         = httpx.TooMany("Many people are setting up alerts right now. Try again in a few minutes, or sign in.")
	errAddressCodes = httpx.TooMany("We have sent several codes to that address in the past hour. Try again later.")
	errAskerCodes   = httpx.TooMany("You have asked for several codes for that host in the past hour. Try again later.")
	errHostCodes    = httpx.TooMany("We have sent many codes to that host in the past hour. Try again later, or sign in.")
	errManage       = httpx.TooMany("That is a lot of changes from here in an hour. Try again later.")
	errCodeWrong    = httpx.BadRequest("That is not the code we sent.")
	errCodeOld      = httpx.BadRequest("That code no longer works. Paste the address again and we send a new one.")
)

// overFree says that a pick is more than Free covers, or nil.
func overFree(refs []ServiceRef) error {
	if len(refs) == 0 {
		return errPickOne
	}

	if free := LimitsFor(Free).MaxAlertServices; len(refs) > free {
		return httpx.BadRequest("Free covers " + quantity(free, "service", "services") + ", and you picked " + strconv.Itoa(len(refs)) + ". Take some off to go on.")
	}

	return nil
}

// Connect is POST /alerts/connect: the services, and the place that was
// pressed, or the address that was pasted for it.
func (h *Handlers) Connect(ctx *gofr.Context) (any, error) {
	if !h.guestsOn() {
		return redirect(signinPath)
	}

	ex := httpx.From(ctx)
	form := ex.Form
	refs, serious, to := h.asked(ctx, form["service"]), form.Get("serious") != "", form.Get("to")

	if !ex.SameOrigin(h.d.BaseURL) {
		return h.setupPage(ctx, refs, serious, nil, errThisSite)
	}

	if to == ChannelEmail {
		return h.goTo(ctx, refs, serious, to)
	}

	if err := overFree(refs); err != nil {
		return h.setupPage(ctx, refs, serious, nil, err)
	}

	raw := strings.TrimSpace(form.Get("url"))

	if raw == "" && (h.approval(to) != nil || !form.Has("url")) {
		return h.goTo(ctx, refs, serious, to)
	}

	paste := func(err error) (any, error) {
		return h.setupPage(ctx, refs, serious, map[string]any{"Step": "paste", "To": to, "URL": raw}, err)
	}

	if raw == "" {
		return paste(httpx.BadRequest("Paste the address first."))
	}

	if len(raw) > addressMax {
		return paste(httpx.BadRequest("That address is too long."))
	}

	if !h.connect.allowVisitor(ex.IP) {
		return paste(errSetups)
	}

	kind, err := h.connect.guests.Address(ctx, raw)
	if err != nil {
		return paste(err)
	}

	// Only what is about to be sent counts against everybody's limit, so
	// nobody can use it up with addresses that are refused.
	//
	// An address of Slack, Discord or Google Chat is a secret that only
	// somebody of that channel has. An address of one's own is not: anyone
	// can type anyone's, so a code sent to it has to come back.
	if kind == ChannelWebhook && !IsGoogleChat(raw) {
		if err := h.connect.allowCode(httpx.Network(ex.IP), raw); err != nil {
			return paste(err)
		}

		return h.askCode(ctx, refs, serious, raw, paste)
	}

	if h.connect.perInstance.Full("all") {
		return paste(errBusy)
	}

	return h.connected(ctx, GuestInput{URL: raw, Serious: serious, Services: refs}, paste)
}

// allowCode counts one code, and says which limit it is over.
func (c *connector) allowCode(visitor, raw string) error {
	host := HostOf(raw)

	switch {
	case !c.perAsker.Allow(visitor + " " + host):
		return errAskerCodes
	case !c.perAddress.Allow(addressOf(raw)):
		return errAddressCodes
	case !c.perHost.Allow(host):
		return errHostCodes
	case !c.sent.Allow("all"):
		return errBusy
	}

	return nil
}

// addressOf writes a whole address one way, for counting.
func addressOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}

	port := u.Port()
	if port == "443" {
		port = ""
	}

	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}

	return HostOf(raw) + ":" + port + path + "?" + u.RawQuery
}

// allowVisitor counts one setup of a visitor: by network, and for IPv6 by
// the /48 around it too, with a higher allowance.
func (c *connector) allowVisitor(ip string) bool {
	if !c.perVisitor.Allow(httpx.Network(ip)) {
		return false
	}

	a, err := netip.ParseAddr(ip)
	if err != nil || a.Unmap().Is4() {
		return true
	}

	site, err := a.WithZone("").Prefix(48)

	return err != nil || c.perSite.Allow(site.String())
}

func slugs(refs []ServiceRef) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.Slug
	}

	return out
}

// connected sets the alerts up and leads to the page that manages them. For
// a webhook the page is shown at once, because its signing secret is shown
// only this time.
func (h *Handlers) connected(ctx *gofr.Context, in GuestInput, fail func(error) (any, error)) (any, error) {
	named := in
	named.Services = slices.Clone(in.Services)

	for i := range named.Services {
		named.Services[i].Name = named.Services[i].label()
	}

	token, team, err := h.connect.guests.Connect(ctx, named)
	if err != nil {
		return fail(err)
	}

	// Counted only now: the address has taken the first message.
	h.connect.perInstance.Allow("all")

	if h.statusAlertAdded != nil {
		for _, r := range in.Services {
			h.statusAlertAdded(ctx, team, r.ID)
		}
	}

	h.did(ctx, usage.AlertsSet)
	h.trackVisitor(httpx.From(ctx), "alerts_connected", map[string]any{"services": len(in.Services), "approved": in.Kind != ""})

	if in.Secret == "" {
		return redirect(GuestPath + token + "&new=1")
	}

	return h.managePage(ctx, token, map[string]any{"New": true, "Secret": in.Secret, "Link": h.d.BaseURL + GuestPath + token}, nil)
}

// ---- the code sent to a webhook ----

// pending is a webhook that has been sent a code. It travels sealed in the
// form, so nothing is stored for an address nobody has confirmed, and the
// page cannot be read for the code.
// ID names the form for the limits: the sealed text itself can be written in
// more than one way.
type pending struct {
	ID        string
	URL, Code string
	Services  []string
	Serious   bool
	Until     time.Time
}

func (h *Handlers) seal(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}

	b, err := h.d.Cipher.Seal(raw)

	return base64.RawURLEncoding.EncodeToString(b), err
}

func (h *Handlers) open(sealed string, v any) bool {
	b, err := base64.RawURLEncoding.Strict().DecodeString(sealed)
	if err != nil {
		return false
	}

	raw, err := h.d.Cipher.Open(b)

	return err == nil && json.Unmarshal(raw, v) == nil
}

// sixDigits is a new code.
func sixDigits() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(900000))
	if err != nil {
		return "", err
	}

	return n.Add(n, big.NewInt(100000)).String(), nil
}

func (h *Handlers) askCode(ctx *gofr.Context, refs []ServiceRef, serious bool, raw string, fail func(error) (any, error)) (any, error) {
	code, err := sixDigits()
	if err != nil {
		return fail(err)
	}

	p := pending{ID: httpx.Token(16), URL: raw, Code: code, Services: slugs(refs), Serious: serious, Until: h.d.Now().Add(codeTTL)}

	sealed, err := h.seal(p)
	if err != nil {
		return fail(err)
	}

	if err := h.connect.guests.SendCode(ctx, raw, p.Code); err != nil {
		return fail(err)
	}

	return h.codePage(ctx, raw, sealed, nil)
}

func (h *Handlers) codePage(ctx *gofr.Context, raw, sealed string, failure error) (any, error) {
	u, _ := url.Parse(raw)

	return h.page(ctx, pageConnect, nil, map[string]any{
		"Title": "Is this address yours?", "Step": "code", "Host": u.Hostname(), "Pending": sealed,
		"Minutes": int(codeTTL / time.Minute),
	}, failure)
}

// ConnectCode is POST /alerts/code: the code that a webhook was sent.
func (h *Handlers) ConnectCode(ctx *gofr.Context) (any, error) {
	if !h.guestsOn() {
		return redirect(signinPath)
	}

	ex := httpx.From(ctx)
	sealed := ex.Form.Get("pending")

	var p pending
	if !ex.SameOrigin(h.d.BaseURL) || !h.open(sealed, &p) {
		return h.setupPage(ctx, nil, false, nil, errThisSite)
	}

	refs := h.asked(ctx, p.Services)
	again := func(err error) (any, error) {
		return h.setupPage(ctx, refs, p.Serious, map[string]any{"Step": "paste", "To": ChannelWebhook, "URL": p.URL}, err)
	}

	// Every try counts, so a code cannot be found by trying them all.
	if !h.connect.codes.Allow(httpx.Network(ex.IP)) || h.d.Now().After(p.Until) || !h.connect.tries.Allow(p.ID) {
		return again(errCodeOld)
	}

	typed := digits(ex.Form.Get("code"))

	if subtle.ConstantTimeCompare([]byte(typed), []byte(p.Code)) != 1 {
		return h.codePage(ctx, p.URL, sealed, errCodeWrong)
	}

	if err := overFree(refs); err != nil {
		return again(err)
	}

	// Asked before the form is spent, so that it can be tried again.
	if h.connect.perInstance.Full("all") {
		return h.codePage(ctx, p.URL, sealed, errBusy)
	}

	if !h.connect.used.Allow(p.ID) {
		return again(errCodeOld)
	}

	return h.connected(ctx, GuestInput{URL: p.URL, Secret: httpx.Token(32), Serious: p.Serious, Services: refs}, again)
}

// ---- the page behind the link ----

// managePage is what a link opens. Its address holds the token, so it is
// kept from caches, from the Referer of the pages it links to, and from the
// analytics scripts (web.Page).
func (h *Handlers) managePage(ctx *gofr.Context, token string, data map[string]any, failure error) (any, error) {
	httpx.From(ctx).SetHeader("Referrer-Policy", "strict-origin")

	g, err := h.connect.guests.Guest(ctx, token)
	if err != nil {
		return h.gonePage(ctx, err)
	}

	picked := map[uint32]bool{}
	for _, id := range g.Services {
		picked[id] = true
	}

	var names []string

	for _, ref := range h.serviceList(ctx) {
		if picked[ref.ID] {
			names = append(names, ref.label())
		}
	}

	if data == nil {
		data = map[string]any{}
	}

	if _, ok := data["Step"]; !ok {
		data["Step"] = "manage"
	}

	where := g.Place
	if data["New"] == true {
		data["Title"] = "Connected to " + where
	} else {
		data["Title"] = "Alerts in " + where
	}

	first, rest := h.picks(ctx, picked)
	data["First"], data["Rest"], data["Serious"] = first, rest, g.Serious
	data["Free"], data["Token"], data["Guest"], data["Names"] = LimitsFor(Free).MaxAlertServices, token, g, names
	data["Kind"] = ChannelLabel(g.Kind, g.Place)

	return h.page(ctx, pageConnect, nil, data, failure)
}

func (h *Handlers) gonePage(ctx *gofr.Context, err error) (any, error) {
	if !errors.Is(err, ErrNoGuest) {
		return nil, err
	}

	return h.page(ctx, pageConnect, nil, map[string]any{"Title": "This link no longer works", "Step": "nolink"}, err)
}

// Manage is GET /alerts/manage?token=. Opening it changes nothing: Slack,
// Discord and mail systems open links by themselves.
func (h *Handlers) Manage(ctx *gofr.Context) (any, error) {
	if !h.guestsOn() {
		return redirect(signinPath)
	}

	q := httpx.From(ctx).Query

	data := map[string]any{"New": q.Get("new") != ""}
	switch q.Get("did") {
	case "saved":
		data["Notice"] = "Saved."
	case "tested":
		data["Notice"] = "Sent. Look in your channel."
	}

	return h.managePage(ctx, q.Get("token"), data, nil)
}

// ManageDo is POST /alerts/manage. The token in the form is the permission:
// it is what the link carries, and no other site can know it.
func (h *Handlers) ManageDo(ctx *gofr.Context) (any, error) {
	if !h.guestsOn() {
		return redirect(signinPath)
	}

	form := httpx.From(ctx).Form
	token := form.Get("token")
	g := h.connect.guests

	if !h.connect.manage.Allow(httpx.Network(httpx.From(ctx).IP)) {
		return h.failed(ctx, token, errManage)
	}

	switch form.Get("do") {
	case "test":
		var worded httpx.Error
		if err := g.Test(ctx, token); err != nil {
			if !errors.As(err, &worded) {
				err = httpx.BadRequest("The test did not go through: " + strings.TrimSuffix(err.Error(), ".") + ".")
			}

			return h.failed(ctx, token, err)
		}

		return redirect(GuestPath + url.QueryEscape(token) + "&did=tested")
	case "ask":
		return h.managePage(ctx, token, map[string]any{"Step": "ask"}, nil)
	case "stop":
		was, err := g.Guest(ctx, token)
		if err == nil {
			err = g.Disconnect(ctx, token)
		}

		if err != nil {
			return h.failed(ctx, token, err)
		}

		return h.page(ctx, pageConnect, nil, map[string]any{"Title": "Disconnected", "Step": "stopped", "Guest": was,
			"Kind": ChannelLabel(was.Kind, was.Place)}, nil)
	}

	before, err := g.Guest(ctx, token)
	if err != nil {
		return h.gonePage(ctx, err)
	}

	refs := h.asked(ctx, form["service"])
	if err := overFree(refs); err != nil {
		return h.failed(ctx, token, err)
	}

	ids := make([]uint32, len(refs))
	for i, r := range refs {
		ids[i] = r.ID
	}

	if err := g.Set(ctx, token, ids, form.Get("serious") != ""); err != nil {
		return h.failed(ctx, token, err)
	}

	// A service that already has a problem is told about at once, as when it
	// is added on the dashboard.
	if h.statusAlertAdded != nil {
		for _, id := range ids {
			if !slices.Contains(before.Services, id) {
				h.statusAlertAdded(ctx, before.TeamID, id)
			}
		}
	}

	return redirect(GuestPath + url.QueryEscape(token) + "&did=saved")
}

func (h *Handlers) failed(ctx *gofr.Context, token string, err error) (any, error) {
	if errors.Is(err, ErrNoGuest) {
		return h.gonePage(ctx, err)
	}

	return h.managePage(ctx, token, nil, err)
}
