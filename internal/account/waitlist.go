package account

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	htmlesc "html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The waitlist: where a feature is not connected yet the site says "coming
// soon" and takes an address. A row is an address and a feature, and nothing
// about the visitor. When the feature turns live each row gets one mail.

// Feature is one thing a visitor can wait for.
type Feature struct {
	Key  string
	Name string // as the operators' pages name it
	Soon string // the heading of the coming-soon page
	Lead string // the one sentence under it
	// Subject, Heading and Ready are the go-live notice; Path is where its link goes
	// and where a visitor is sent when the feature is already live.
	Subject string
	Heading string
	Ready   string
	Path    string
}

// features is the fixed list, in the order pages show it.
var features = []Feature{
	{
		FeatureSignin, "Sign-in", "Sign-in is coming soon",
		"Accounts are not open yet. Leave your email address and we will send an email when you can sign in.",
		"You can now sign in to OpenSI Health", "Accounts are open", "Sign in with this address and pick the services you want to hear about.", "/signin",
	},
	{
		FeatureAlerts, "Alerts", "Alerts are coming soon",
		"We cannot send alert email yet. Leave your email address and we will send an email when alerts are ready.",
		"Alerts are ready on OpenSI Health", "We can write to you now", "Sign in and pick the services you depend on. We write to you when one has a problem.", "/signin",
	},
	{
		FeatureWeeklyEmail, "Weekly email", "The weekly email is coming soon",
		"Leave your email address. When the weekly email starts we send one confirmation link, and nothing more unless you confirm it.",
		"", "", "", newsFormPath,
	},
	{
		FeaturePlanPro, "Pro plan", "The Pro plan is coming soon",
		"You can’t buy Pro yet. Leave your email address and we will send you an email when you can.",
		"You can now get OpenSI Health Pro", "Pro is open", "See what it adds to the free plan and what it costs, and start when you like.", "/pricing",
	},
	{
		FeaturePlanTeam, "Team plan", "The Team plan is coming soon",
		"You can’t buy the Team plan yet. Leave your email address and we will send you an email when you can.",
		"You can now get the OpenSI Health Team plan", "The Team plan is open", "See what it adds and what it costs, and start when you like.", "/pricing",
	},
	{
		FeatureAPI, "API keys", "API keys are coming soon",
		"Keys for the data API are not available yet. Leave your email address and we will send an email when they are.",
		"API keys are ready on OpenSI Health", "Read live status from your code", "The API docs show how to start. Keys are part of the paid plans.", "/docs/api",
	},
	{
		FeatureProbes, "Checks of your own calls", "Checking your own calls is coming soon",
		"You can’t check your own calls here yet. Leave your email address and we will send an email when you can.",
		"You can now check your own calls", "We can check your own calls now", "Give us a key and a model, and we tell you when your calls start to fail. It is part of the paid plans.", "/pricing",
	},
}

// FeatureOf returns a feature by its key.
func FeatureOf(key string) (Feature, bool) {
	for _, f := range features {
		if f.Key == key {
			return f, true
		}
	}

	return Feature{}, false
}

// WaitlistRepo is the storage the waitlist needs. *store.Store implements it.
type WaitlistRepo interface {
	InsertWaitlist(ctx context.Context, email, feature, source, service string, news bool, now time.Time) error
	WaitlistCounts(ctx context.Context) ([]store.WaitlistCount, error)
	WaitlistFeatures(ctx context.Context, email string, features []string) (map[string]bool, error)
	WaitlistList(ctx context.Context, feature string, before uint64, limit int) ([]store.WaitlistRow, bool, error)
	WaitlistPending(ctx context.Context, features []string, after uint64, limit int) ([]store.WaitlistRow, error)
	ClaimWaitlist(ctx context.Context, id uint64, now time.Time) (bool, error)
	ReleaseWaitlist(ctx context.Context, id uint64) error
	MarkWaitlistNotified(ctx context.Context, id uint64, now time.Time) error
}

// Limits of the public form and of the notice job.
const (
	waitlistPerVisitor  = 10   // joins per visitor IP per hour
	waitlistPerInstance = 1000 // joins per hour, whoever sends them
	waitlistFormMax     = 1024 // bytes of the encoded form
	serviceMax          = 64   // bytes of a service slug, as the column holds it
	waitlistPage        = 50   // rows of the operators' list
	noticeBatch         = 20   // rows read per statement
	noticeCap           = 100  // mails per run
	mailGap             = 50 * time.Millisecond
)

// ErrWaitlistLive is returned for a join to a feature that is already live:
// there is nothing to wait for, and nothing is stored.
var ErrWaitlistLive = httpx.BadRequest("That is already available.")

// Waitlist stores joins and sends the one go-live notice per row.
type Waitlist struct {
	repo    WaitlistRepo
	mail    Mailer
	news    *Newsletter
	caps    Capabilities
	baseURL string
	secret  string // SESSION_SECRET: a notice carries the link to leave with
	now     func() time.Time
	log     Logger
	sleep   func(time.Duration)

	// services and serviceList are the catalog, as Deps gives it: they say
	// which service an alerts row may name.
	services    func(slug string) (id uint32, name string, ok bool)
	serviceList func() []ServiceRef
	// unwatched says which service we have no source of a status for.
	unwatched func(slug string) bool

	perVisitor  *httpx.Limiter
	perInstance *httpx.Limiter

	// running lets one Notify of this process work at a time; after is the
	// last row the previous run tried.
	running sync.Mutex
	after   uint64
}

// NewWaitlist builds the service.
func NewWaitlist(repo WaitlistRepo, mail Mailer, news *Newsletter, caps Capabilities, baseURL string,
	now func() time.Time, log Logger) *Waitlist {
	w := &Waitlist{
		repo: repo, mail: mail, news: news, caps: caps, baseURL: strings.TrimRight(baseURL, "/"), now: now,
		log: orNop(log), sleep: time.Sleep,
		perVisitor:  httpx.NewLimiter(waitlistPerVisitor, time.Hour),
		perInstance: httpx.NewLimiter(waitlistPerInstance, time.Hour),
	}

	w.perVisitor.SetClock(now)
	w.perInstance.SetClock(now)

	return w
}

// About resolves the service a form or a link names: its slug as the catalog
// spells it, and its name. Only alerts are about a service. Anything the
// catalog does not know is no service, so neither the column nor a page can
// carry text a visitor chose.
func (w *Waitlist) About(feature, raw string) (slug, name string) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if feature != FeatureAlerts || w.services == nil || raw == "" || len(raw) > serviceMax {
		return "", ""
	}

	id, name, ok := w.services(raw)
	if !ok {
		return "", ""
	}

	// An alias is stored as the slug it stands for.
	if w.serviceList != nil {
		for _, ref := range w.serviceList() {
			if ref.ID == id {
				return ref.Slug, name
			}
		}
	}

	return raw, name
}

// Coverage reports whether a join names a service we do not watch yet. Such
// a join is not for the alerts feature but for the service: it is taken on
// the alerts list whether or not alerts are live, and its one mail waits
// until the service is watched.
func (w *Waitlist) Coverage(feature, service string) bool {
	slug, _ := w.About(feature, service)

	return slug != "" && w.unwatched != nil && w.unwatched(slug)
}

// Join puts an address on one feature's list. It answers the same way for a
// new address and for one that is already there, and it creates no account.
// service is the service the visitor asked about, if any: an unknown one is
// stored as none and is never an error. A second join by the same address
// for another service keeps the first row. ip is the key of the limit and
// goes nowhere else.
func (w *Waitlist) Join(ctx context.Context, rawEmail, feature, source, service, ip string) error {
	return w.join(ctx, rawEmail, feature, source, service, ip, true)
}

// join is Join. news is false where the words of the join promise one email,
// whatever the feature.
func (w *Waitlist) join(ctx context.Context, rawEmail, feature, source, service, ip string, news bool) error {
	f, ok := FeatureOf(feature)
	if !ok {
		return httpx.BadRequest("That is not something we have a waitlist for.")
	}

	email, ok := NormalizeEmail(rawEmail)
	if !ok {
		return ErrBadEmail
	}

	if w.caps.Live(f.Key) && !w.Coverage(f.Key, service) {
		return ErrWaitlistLive
	}

	if !w.perVisitor.Allow(ip) || !w.perInstance.Allow("*") {
		return httpx.TooMany("That is a lot of sign-ups. Please try again in an hour.")
	}

	slug, _ := w.About(f.Key, service)

	return w.repo.InsertWaitlist(ctx, email, f.Key, sourceOf(source), slug, news && w.caps.news(f.Key, w.Coverage(f.Key, slug)), w.now())
}

// Counts is the size of every feature's list, in the order of features, with
// a line for a feature nobody waits for.
func (w *Waitlist) Counts(ctx context.Context) ([]store.WaitlistCount, error) {
	got, err := w.repo.WaitlistCounts(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]store.WaitlistCount, 0, len(features))

	for _, f := range features {
		c := store.WaitlistCount{Feature: f.Key}

		for _, g := range got {
			if g.Feature == f.Key {
				c = g
			}
		}

		out = append(out, c)
	}

	return out, nil
}

func stopped(ctx context.Context, stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// Notify sends the go-live notices that are owed: one mail for every row
// whose feature is live now and that has had none. It does nothing unless a
// mail really leaves (Capabilities.Unlocked), so nothing is claimed or marked
// in dev mode or without a transport.
//
// A row is claimed, mailed, then marked. A failed send gives the claim back
// and the next run takes the row again. A run attempts at most noticeCap
// rows; the next one continues behind the last row this one tried, so rows
// that keep failing cannot hold up the rest.
func (w *Waitlist) Notify(ctx context.Context, stop <-chan struct{}) (sent int, err error) {
	unlocked := w.caps.Unlocked()
	if len(unlocked) == 0 {
		return 0, nil
	}

	// The cron starts a run every minute; a slow one is not doubled here.
	// Runs of another process are kept apart by the claim.
	if !w.running.TryLock() {
		return 0, nil
	}
	defer w.running.Unlock()

	for tried := 0; tried < noticeCap; {
		rows, err := w.repo.WaitlistPending(ctx, unlocked, w.after, min(noticeBatch, noticeCap-tried))
		if err != nil {
			return sent, err
		}

		if len(rows) == 0 {
			// The end of the list: the next run starts from the top again.
			w.after = 0

			return sent, nil
		}

		for _, r := range rows {
			if stopped(ctx, stop) {
				return sent, nil
			}

			tried++
			w.after = r.ID

			// Alerts are no use for a service we do not watch: its row
			// waits, unclaimed, for a run after the service is watched.
			if w.Coverage(r.Feature, r.Service) {
				continue
			}

			won, err := w.repo.ClaimWaitlist(ctx, r.ID, w.now())
			if err != nil {
				return sent, err
			}

			if !won {
				continue
			}

			if err := w.notice(ctx, r); err != nil {
				w.log.Errorf("waitlist: notice to %s for %s was not sent and will be tried again: %v", MaskEmail(r.Email), r.Feature, err)

				if rerr := w.repo.ReleaseWaitlist(context.WithoutCancel(ctx), r.ID); rerr != nil {
					w.log.Errorf("waitlist: row %d could not be released: %v", r.ID, rerr)
				}

				continue
			}

			// The mail is out: the mark must not be lost to a cancelled context.
			if err := w.repo.MarkWaitlistNotified(context.WithoutCancel(ctx), r.ID, w.now()); err != nil {
				return sent, err
			}

			sent++

			w.sleep(mailGap)
		}
	}

	return sent, nil
}

// notice sends the one mail of a row. Someone waiting for the weekly email
// gets the normal confirmation link instead: nobody is subscribed without
// confirming it.
func (w *Waitlist) notice(ctx context.Context, r store.WaitlistRow) error {
	f, ok := FeatureOf(r.Feature)
	if !ok {
		return nil
	}

	if f.Key == FeatureWeeklyEmail {
		return w.news.Invite(ctx, r.Email)
	}

	return w.mail.Send(ctx, waitlistMail(r.Email, f, w.baseURL+f.Path, leaveURL(w.baseURL, w.secret, r.ID, r.Email)))
}

// sourceWords are the path words of our own pages that a waitlist form or a
// link to it can sit on.
var sourceWords = map[string]bool{
	"signin": true, "pricing": true, "docs": true, "api": true, "waitlist": true, "incidents": true, "app": true,
	"drift": true, "tools": true, "about": true, "status": true, "outages": true, "latency": true, "uptime": true,
	"alternatives": true, "fastest": true, "compare": true, "reports": true, "methodology": true,
}

// sourceOf reduces the page a form was on to a route pattern: no query, and
// every segment that is not one of our own words replaced, so that the column
// cannot carry text a visitor chose. A path that is not one of ours is "".
func sourceOf(raw string) string {
	path, _, _ := strings.Cut(raw, "?")
	path, _, _ = strings.Cut(path, "#")

	if path == "/" {
		return path
	}

	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return ""
	}

	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) > 3 {
		return ""
	}

	for i, p := range parts {
		switch {
		case sourceWords[p]:
		case i == 0 && len(parts) == 1 && strings.HasPrefix(p, "is-") && strings.HasSuffix(p, "-down") && !strings.ContainsAny(p, " <>\"'"):
			parts[i] = "is-{id}-down"
		case i == 0:
			return ""
		default:
			parts[i] = "{id}"
		}
	}

	return "/" + strings.Join(parts, "/")
}

// ---- pages ----

const (
	pageWaitlist      = "app_waitlist"
	pageWaitlistAdmin = "app_waitlist_admin"
	waitlistPath      = "/waitlist"
)

// news reports whether the words of a public join allow news before the
// notice that it is ready: see thanks and coverageThanks. Those of the weekly
// email promise one confirmation link and nothing more.
func (c Capabilities) news(feature string, unwatched bool) bool {
	return c.Unsubscribe && !unwatched && feature != FeatureWeeklyEmail
}

// thanks is what a visitor is told after joining. Operators can write to the
// list only where every email has a link to leave it (Outbox.Problem).
func (c Capabilities) thanks(f Feature) string {
	if f.Key == FeatureWeeklyEmail {
		return "When the weekly email starts we will send one confirmation link to your address."
	}

	if !c.Unsubscribe {
		return "We will send one email when it is ready, and nothing else."
	}

	return "We will email you when it is ready, and before that only with news about it. A link in every email takes you off the list."
}

// coverageThanks is what a join about a service we do not watch is told.
const coverageThanks = "We will send one email when we watch it, and nothing else."

// feedPath is the incident feed: what a visitor waiting for alerts can
// follow today.
const feedPath = "/rss/incidents.xml"

// joined is the answer to a join, as the fragment HTMX puts in place of the
// form. For alerts it names the service the form was about, when the catalog
// knows it, and offers what works today while alerts do not: the service's
// badge for a README and the incident feed. It follows the form, never the
// stored row, so it is the same for a new address and a known one.
func (c Capabilities) joined(f Feature, slug, name string, unwatched bool) string {
	const open, shut = `<p class="notice notice-ok" role="status">`, `</p>`

	if f.Key != FeatureAlerts {
		return open + "You are on the list. " + htmlesc.EscapeString(c.thanks(f)) + shut
	}

	said, links := "You are on the list. ", ""

	if unwatched {
		return open + "You are on the list for " + htmlesc.EscapeString(name) + ". " + coverageThanks + shut
	}

	if slug != "" {
		said = "You are on the list for " + htmlesc.EscapeString(name) + " alerts. "
		links = `<a href="/status/` + htmlesc.EscapeString(slug) + `#badge">Add its badge to your README</a> · `
	}

	links += `<a href="` + feedPath + `">Follow incidents by RSS</a>`

	// One child: the notice is a flex row, and the words and the links
	// are one sentence in it.
	return open + "<span>" + said + htmlesc.EscapeString(c.thanks(f)) + " " + links + "</span>" + shut
}

// comingSoon renders the coming-soon page of a feature: a heading, one
// sentence and the waitlist form. source is the page the form is on. With a
// service (see Waitlist.About) the page is about alerts for that service: it
// names it, says honestly that alerts are not sent yet, and its form carries
// the service on.
func (h *Handlers) comingSoon(ctx *gofr.Context, f Feature, source, service string, failure error) (any, error) {
	data := map[string]any{"Title": f.Soon, "Heading": f.Soon, "Lead": f.Lead, "Feature": f, "Source": source, "FormID": "waitlist-" + f.Key,
		"News": h.caps.news(f.Key, false)}

	if slug, name := h.Waitlist.About(f.Key, service); slug != "" {
		data["Title"] = "Get an email the next time " + name + " goes down"
		data["Heading"] = data["Title"]
		data["Lead"] = "Alerts are coming soon. Leave your email address and we will send an email when you can turn on alerts for " + name + "."
		data["Service"], data["FormID"] = slug, answerID(f, slug)
	}

	// Who would pay today is not sent away with nothing: what is free works.
	if f.Key == FeaturePlanPro && h.caps.Live(FeatureAlerts) {
		data["FreeNow"] = LimitsFor(Free).MaxAlertServices
	}

	return h.page(ctx, pageWaitlist, nil, data, failure)
}

// answerID is the id of a waitlist form's wrapper; its answer slot is the
// same id with "-answer". A form about one service has the slug in it, so
// that two alerts forms never share an id.
func answerID(f Feature, service string) string {
	if service == "" {
		return "waitlist-" + f.Key
	}

	return "waitlist-" + f.Key + "-" + service
}

// WaitlistPage is GET /waitlist?feature=…: the coming-soon page of one
// feature, and with ?joined=… its thanks state. A feature that is live has
// no waitlist; the visitor is sent to it.
func (h *Handlers) WaitlistPage(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if f, ok := FeatureOf(ex.Query.Get("joined")); ok {
		data := map[string]any{"Title": "You are on the list", "Feature": f, "Joined": true, "Thanks": h.caps.thanks(f)}

		// After an alerts join the page offers the feed, and names the
		// service when the catalog knows the one in the link.
		if f.Key == FeatureAlerts {
			data["Feed"] = feedPath

			if slug, name := h.Waitlist.About(f.Key, ex.Query.Get("service")); slug != "" {
				data["Service"], data["ServiceName"] = slug, name

				// A service we do not watch has no alerts and no badge of
				// a status to offer: the page says what will be sent.
				if h.Waitlist.Coverage(f.Key, slug) {
					data["Unwatched"], data["Thanks"] = true, coverageThanks
					delete(data, "Feed")
				}
			}
		}

		return h.page(ctx, pageWaitlist, nil, data, nil)
	}

	// /waitlist on its own, typed or shared without its feature, leads to
	// the pricing page, which says what is live and what is coming.
	if !ex.Query.Has("feature") && !ex.Query.Has("joined") {
		return redirect("/pricing")
	}

	f, ok := FeatureOf(ex.Query.Get("feature"))
	if !ok {
		return h.notHere(ctx)
	}

	if h.caps.Live(f.Key) {
		return redirect(f.Path)
	}

	// The page that linked here is the source, when it is one of ours.
	source := waitlistPath

	if ref, err := url.Parse(ex.Header.Get("Referer")); err == nil && ref.Host != "" && h.d.BaseURL == ref.Scheme+"://"+ref.Host {
		if s := sourceOf(ref.Path); s != "" {
			source = s
		}
	}

	return h.comingSoon(ctx, f, source, ex.Query.Get("service"), nil)
}

// WaitlistJoin is POST /waitlist, the public form. Like the other public
// forms it has no CSRF token (it sits on cached pages) and checks the origin
// instead. The answer is the thanks state: a fragment for HTMX, a redirect
// otherwise, the same whether or not the address was already on the list.
func (h *Handlers) WaitlistJoin(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	ex.SetHeader("Cache-Control", "no-store")

	f, known := FeatureOf(ex.Form.Get("feature"))
	email := ex.Form.Get("email")

	refuse := func(err error) (any, error) {
		switch {
		case !known:
			return h.message(ctx, nil, "Not added to the waitlist", "", err)
		case ex.IsHTMX():
			// HTMX shows only a 2xx answer. The refusal goes into the form's
			// answer slot and the form stays.
			ex.SetStatus(http.StatusOK)
			slug, _ := h.Waitlist.About(f.Key, ex.Form.Get("service"))
			ex.SetHeader("HX-Retarget", "#"+answerID(f, slug)+"-answer")
			ex.SetHeader("HX-Reswap", "innerHTML")

			return httpx.HTML([]byte(`<p class="notice notice-warn" role="alert">` + htmlesc.EscapeString(h.visible(err)) + `</p>`)), nil
		}

		// The address is not written back into the page: a refusal looks the
		// same whatever was typed.
		return h.comingSoon(ctx, f, sourceOf(ex.Form.Get("source")), ex.Form.Get("service"), err)
	}

	if !ex.SameOrigin(h.d.BaseURL) {
		return refuse(httpx.Forbidden("Please use the form on this site."))
	}

	if len(ex.Form.Encode()) > waitlistFormMax {
		return refuse(httpx.Error{Code: http.StatusRequestEntityTooLarge, Message: "That form is too large."})
	}

	err := h.Waitlist.Join(ctx, email, ex.Form.Get("feature"), ex.Form.Get("source"), ex.Form.Get("service"), ex.IP)

	switch {
	case errors.Is(err, ErrWaitlistLive):
		return redirect(f.Path)
	case err != nil:
		return refuse(err)
	}

	// Which feature, never who: the id is the browser's anonymous one.
	h.trackVisitor(ex, "waitlist_joined", map[string]any{"feature": f.Key})

	slug, name := h.Waitlist.About(f.Key, ex.Form.Get("service"))

	if ex.IsHTMX() {
		ex.SetStatus(http.StatusOK)

		return httpx.HTML([]byte(h.caps.joined(f, slug, name, h.Waitlist.Coverage(f.Key, slug)))), nil
	}

	if slug != "" {
		return redirect(waitlistPath + "?joined=" + f.Key + "&service=" + url.QueryEscape(slug))
	}

	return redirect(waitlistPath + "?joined=" + f.Key)
}

// OnList is which of features the address is on the list for. A read that
// fails is logged and answers none: the page then offers the button again,
// and pressing it twice adds no second row.
func (w *Waitlist) OnList(ctx context.Context, rawEmail string, features ...string) map[string]bool {
	email, ok := NormalizeEmail(rawEmail)
	if !ok {
		return map[string]bool{}
	}

	on, err := w.repo.WaitlistFeatures(ctx, email, features)
	if err != nil {
		w.log.Errorf("reading the waitlist of a signed-in user: %v", err)

		return map[string]bool{}
	}

	return on
}

// inApp are the features the signed-in app offers a waitlist for, and the
// part of the page each button sits in.
var inApp = map[string]string{
	FeatureProbes:   "#probes",
	FeatureAPI:      "#keys",
	FeaturePlanPro:  "#plans-soon",
	FeaturePlanTeam: "#plans-soon",
}

// AppWaitlistJoin is POST /app/waitlist: the one-press waitlist of the
// signed-in app. The address is the session's, so the form holds none, and
// the answer is the page the button was on, with a toast and the button
// replaced by "You're on the list".
func (h *Handlers) AppWaitlistJoin(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	ex := httpx.From(ctx)
	feature := ex.Form.Get("feature")
	sec := h.sectionOf(ex.Form.Get("from"))

	anchor, ok := inApp[feature]
	if !ok {
		return h.message(ctx, s, "Not added to the waitlist", "", httpx.BadRequest("That is not something we have a waitlist for."))
	}

	// The button and its answer promise one email when it is ready.
	err = h.Waitlist.join(ctx, s.Email, feature, "/app", "", ex.IP, false)

	switch {
	case errors.Is(err, ErrWaitlistLive):
		return redirect(sec.Path + anchor)
	case err != nil:
		return h.message(ctx, s, "Not added to the waitlist", "", err)
	}

	h.track(s, "waitlist_joined", map[string]any{"feature": feature})

	return redirect(sec.Path + "?msg=waitlist_joined" + anchor)
}

// waitCountView is one line of the counts on the operators' pages.
type waitCountView struct {
	Key, Name string
	Live      bool
	// Open: the configuration opens it (Live is true for all of them in
	// development mode).
	Open                  bool
	Total, Waiting, Stuck int
}

type waitRowView struct {
	ID                                                uint64
	Email, Feature, Source, Service, Joined, Notified string
	Asks                                              uint32
	// Wrote is the last email an operator wrote to them, and WroteID its text.
	Wrote   string
	WroteID uint64
	// Free is the last day of the Pro this address has for free, or "".
	Free string
	// News: they may be written to before the notice.
	News bool
}

// WaitlistCounts is the waitlist per feature, for /admin.
func (h *Handlers) WaitlistCounts(ctx context.Context) ([]WaitlistLine, error) {
	counts, err := h.Waitlist.Counts(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]WaitlistLine, 0, len(counts))

	for _, c := range counts {
		f, _ := FeatureOf(c.Feature)
		out = append(out, WaitlistLine{Key: f.Key, Name: f.Name, Live: h.caps.Live(f.Key), Open: h.caps.Open(f.Key), Total: c.Total, Waiting: c.Waiting, Stuck: c.Stuck})
	}

	return out, nil
}

// WaitlistLine is one feature's list as the operators' pages show it.
type WaitlistLine = waitCountView

// waitListView is one feature's list on /admin/waitlist: a row that opens
// to its newest addresses, an export and a way to write to them.
type waitListView struct {
	waitCountView
	Rows []waitRowView
	// More: the list is longer than the rows shown; the export has it all.
	More bool
	// Pro: the feature is part of Pro, which can be given for free here.
	Pro bool
	// Services: some address here waits for one service, so the list has a
	// column for it.
	Services bool
	// Untold is how many have had no email from the list, neither the notice
	// nor one written here.
	Untold int
	// Nobody: there is no one on the list to write to, and Only may say why.
	Nobody bool
	// Only says who is left out because they were promised one email, or "".
	Only string
	// Can is how many of them can be ticked to be given Pro for free: those
	// who don't have it. 0 where nobody can, and on every other list.
	Can int
}

// adminLists are the features an operator can still act on: not open by
// the configuration (development mode opens everything, and would hide
// them all), and not the Team plan, which is sold by talking to us.
func (h *Handlers) adminLists(ctx context.Context) ([]waitCountView, error) {
	counts, err := h.WaitlistCounts(ctx)
	if err != nil {
		return nil, err
	}

	out := counts[:0]

	for _, c := range counts {
		if !h.caps.Open(c.Key) && c.Key != FeaturePlanTeam {
			out = append(out, c)
		}
	}

	return out, nil
}

// AdminWaitlist is GET /admin/waitlist: one row per feature that is not live
// yet, with how many wait and how many were not emailed. A row opens to its
// newest addresses, an export and the page to write to them. Addresses are shown
// in full: it is the list the operators will write to.
func (h *Handlers) AdminWaitlist(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) {
		return h.notHere(ctx)
	}

	feature := strings.TrimSpace(httpx.From(ctx).Query.Get("feature"))
	data := map[string]any{"Title": "Waitlist", "Feature": feature}

	if _, ok := FeatureOf(feature); feature != "" && !ok {
		data["Feature"] = ""

		return h.page(ctx, pageWaitlistAdmin, s, data, httpx.BadRequest("That is not a feature with a waitlist."))
	}

	counts, err := h.adminLists(ctx)
	if err != nil {
		return h.page(ctx, pageWaitlistAdmin, s, data, err)
	}

	free := map[string]string{}

	open, err := h.FreePros.repo.FreeProOpen(ctx)
	if err != nil {
		return h.page(ctx, pageWaitlistAdmin, s, data, err)
	}

	for _, f := range open {
		free[f.Email] = shortDay(throughDay(f.EndsAt))
	}

	untold, err := h.Outbox.repo.WaitlistUntold(ctx)
	if err != nil {
		return h.page(ctx, pageWaitlistAdmin, s, data, err)
	}

	promised, err := h.Outbox.repo.WaitlistPromised(ctx)
	if err != nil {
		return h.page(ctx, pageWaitlistAdmin, s, data, err)
	}

	var lists []waitListView

	for _, c := range counts {
		if c.Total == 0 {
			continue
		}

		wrote, err := h.Outbox.repo.WrittenToList(ctx, c.Key)
		if err != nil {
			return h.page(ctx, pageWaitlistAdmin, s, data, err)
		}

		rows, more, err := h.d.Store.WaitlistList(ctx, c.Key, 0, waitlistPage)
		if err != nil {
			return h.page(ctx, pageWaitlistAdmin, s, data, err)
		}

		l := waitListView{waitCountView: c, More: more, Untold: untold[c.Key], Only: onlyOne(promised[c.Key])}
		l.Pro = c.Key == FeaturePlanPro || c.Key == FeatureAPI || c.Key == FeatureProbes

		if l.Nobody, err = h.nobody(ctx, c.Key); err != nil {
			return h.page(ctx, pageWaitlistAdmin, s, data, err)
		}

		if c.Key == FeaturePlanPro {
			hopes, err := h.FreePros.repo.FreeProHopes(ctx, c.Key, nil, payingStatuses)
			if err != nil {
				return h.page(ctx, pageWaitlistAdmin, s, data, err)
			}

			for _, p := range hopes {
				if !p.Has {
					l.Can++
				}
			}
		}

		for _, r := range rows {
			v := h.waitRow(r)
			v.Wrote, v.WroteID = wroteWord(wrote[r.Email], s.Day)
			// The day is enough on the page. The export has the time.
			if v.Joined = s.Day(r.CreatedAt); !r.NotifiedAt.IsZero() {
				v.Notified = s.Day(r.NotifiedAt)
			}

			if l.Pro {
				v.Free = free[r.Email]
			}

			l.Rows = append(l.Rows, v)
			l.Services = l.Services || v.Service != ""
		}

		lists = append(lists, l)
	}

	data["Lists"] = lists

	return h.page(ctx, pageWaitlistAdmin, s, data, nil)
}

// nobody reports whether /admin/write has no one of a list to offer.
func (h *Handlers) nobody(ctx context.Context, list string) (bool, error) {
	for _, untold := range []bool{true, false} {
		if rows, err := h.Outbox.repo.WaitlistPeople(ctx, list, untold, 1); err != nil || len(rows) > 0 {
			return false, err
		}
	}

	return true, nil
}

// wroteWord says how the last email written to somebody stands.
func wroteWord(w store.WrittenTo, when func(time.Time) string) (string, uint64) {
	switch w.State {
	case "":
		return "", 0
	case store.WrittenSent:
		return when(w.At), w.Message
	case store.WrittenFailed:
		return "not sent", w.Message
	}

	return "on its way", w.Message
}

// waitRow is one address as the operators' page shows it.
func (h *Handlers) waitRow(r store.WaitlistRow) waitRowView {
	f, _ := FeatureOf(r.Feature)
	v := waitRowView{ID: r.ID, Email: r.Email, Feature: f.Name, Source: r.Source, Service: r.Service, Asks: r.Asks, News: r.News, Joined: r.CreatedAt.UTC().Format(auditLayout)}

	// A row stored under an alias (an app that is now a name of its
	// provider) is shown as the service it stands for. A service the
	// catalog no longer knows keeps what was stored.
	if slug, _ := h.Waitlist.About(f.Key, r.Service); slug != "" {
		v.Service = slug
	}

	switch {
	case !r.NotifiedAt.IsZero():
		v.Notified = r.NotifiedAt.UTC().Format(auditLayout)
	case !r.ClaimedAt.IsZero():
		v.Notified = "claimed, not sent"
	}

	return v
}

// AdminWaitlistExport is GET /admin/waitlist/export?feature=…: every address
// on one feature's list as CSV, newest first.
func (h *Handlers) AdminWaitlistExport(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) {
		return h.notHere(ctx)
	}

	f, ok := FeatureOf(strings.TrimSpace(httpx.From(ctx).Query.Get("feature")))
	if !ok {
		return nil, httpx.BadRequest("That is not a feature with a waitlist.")
	}

	wrote, err := h.Outbox.repo.WrittenToList(ctx, f.Key)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer

	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"email", "joined_utc", "service", "from_page", "times_asked", "emailed_utc", "written_utc", "news"})

	for before := uint64(0); ; {
		rows, more, err := h.d.Store.WaitlistList(ctx, f.Key, before, waitlistPage)
		if err != nil {
			return nil, err
		}

		for _, r := range rows {
			v := h.waitRow(r)
			v.Wrote, _ = wroteWord(wrote[r.Email], func(t time.Time) string { return t.UTC().Format(auditLayout) })
			news := "no"
			if v.News {
				news = "yes"
			}

			_ = w.Write([]string{cell(v.Email), v.Joined, cell(v.Service), cell(v.Source), strconv.FormatUint(uint64(v.Asks), 10), v.Notified, v.Wrote, news})
		}

		if !more || len(rows) == 0 {
			break
		}

		before = rows[len(rows)-1].ID
	}

	w.Flush()

	if err := w.Error(); err != nil {
		return nil, err
	}

	return httpx.Bytes("text/csv; charset=utf-8", buf.Bytes()), nil
}

// cell keeps a spreadsheet from reading a value as a formula: text people
// typed is data, never something a sheet runs.
func cell(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}

	return v
}
