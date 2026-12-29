package account

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

const (
	// WatchPath is the page with one field on it: the address of a website
	// or an API of your own.
	WatchPath = "/watch"
	// startPath adds the address typed there, once the visitor is signed in.
	startPath = servicesPath + "/start"

	// statePath tells the page of an app what became of it.
	statePath = WatchPath + "/state"
	// tellPath shows what the first check saw, and asks where to tell you.
	tellPath = WatchPath + "/tell"

	// watchCookie carries that address through the sign-in. It is set only
	// by the form, which has to come from this site, and it is never put in
	// an address: what a person watches is private.
	watchCookie = "opensi_watch"

	pageWatch = "app_watch"

	// looksMax is how many first checks one visitor gets in looksPer.
	looksMax = 10
	looksPer = 10 * time.Minute

	// watchTTL outlasts a sign-in link that was asked for twice.
	watchTTL = 2 * MagicLinkTTL
)

func (h *Handlers) registerWatch(app *gofr.App) {
	app.GET(WatchPath, h.WatchPage)
	app.POST(WatchPath, h.WatchPost)
	app.GET(tellPath, h.WatchTell)
	app.GET(startPath, h.WatchStart)
	app.GET(statePath, h.WatchState)
}

func (h *Handlers) watchPage(ctx *gofr.Context, address string, failure error) (any, error) {
	lim := LimitsFor(Free)

	return h.page(ctx, pageWatch, nil, map[string]any{
		"Title": "Watch your website or API", "Address": address, "Free": lim.Services, "Every": everyWords(lim.FastestCheck),
		"Emails": lim.OwnEmails, "Apps": h.AppsOn(),
	}, failure)
}

// WatchPage is GET /watch.
func (h *Handlers) WatchPage(ctx *gofr.Context) (any, error) { return h.watchPage(ctx, "", nil) }

// WatchPost is POST /watch. Signed in, the address is watched right away;
// signed out, it waits in a cookie for the sign-in.
//
// The box on the home page asks for JSON, and shows the same in its place.
func (h *Handlers) WatchPost(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	if ex.Header.Get("Accept") == "application/json" {
		return h.watchBox(ctx)
	}

	typed := ex.Form.Get("address")

	if !ex.SameOrigin(h.d.BaseURL) {
		return h.watchPage(ctx, "", httpx.Forbidden("Please submit the form from this site."))
	}

	if s, _ := h.Session(ctx); s != nil {
		return h.watchNow(ctx, s, typed, func(err error) (any, error) { return h.watchPage(ctx, cut(typed, 200), err) })
	}

	// What is wrong with an address is said before anybody signs in for it.
	address, err := checkAddress(typed)
	if err != nil {
		return h.watchPage(ctx, cut(typed, 200), err)
	}

	if _, err = h.firstLook(ctx, typed, address); err != nil {
		return h.watchPage(ctx, cut(typed, 200), err)
	}

	return redirect(tellPath)
}

// firstLook is the first check of an address. It is shown before anybody is
// asked for anything. A visitor gets a few; after that the page goes on
// without one. The address waits in a cookie for the sign-in.
func (h *Handlers) firstLook(ctx *gofr.Context, typed, address string) (myservices.Seen, error) {
	var (
		ex   = httpx.From(ctx)
		seen myservices.Seen
		err  error
	)

	if h.looks.Allow(httpx.Network(ex.IP)) {
		if seen, err = h.d.My.Look(ctx, typed); err != nil {
			return seen, err
		}
	}

	// What the check saw goes along with the address, for this visitor's own
	// page alone, so that going back to it asks nothing again.
	saw := ""
	if seen.Checked {
		saw = "|" + strings.Join([]string{strconv.Itoa(int(seen.Verdict)), seen.Reason, strconv.Itoa(seen.Code), strconv.Itoa(seen.MS)}, "|")
	}

	ex.SetCookie(&http.Cookie{
		Name: watchCookie, Value: url.QueryEscape(address) + saw, Path: "/", HttpOnly: true, Secure: h.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(watchTTL / time.Second),
	})

	return seen, nil
}

// watchAnswer is what the box on the home page gets: what is wrong with the
// address, a page to go to, or what the first check saw and where a sign-in
// from there comes back to.
type watchAnswer struct {
	Error string `json:"error,omitempty"`
	Go    string `json:"go,omitempty"`
	Name  string `json:"name,omitempty"`
	Up    bool   `json:"up"`
	MS    int    `json:"ms,omitempty"`
	Why   string `json:"why,omitempty"`
	Next  string `json:"next,omitempty"`
}

func (h *Handlers) watchBox(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	typed := ex.Form.Get("address")
	refuse := func(err error) (any, error) {
		return jsonAnswer(ctx, http.StatusOK, watchAnswer{Error: h.visible(err)})
	}

	if !ex.SameOrigin(h.d.BaseURL) {
		return refuse(httpx.Forbidden("Please submit the form from this site."))
	}

	if s, _ := h.Session(ctx); s != nil {
		w, err := h.Watch(ctx, s, WatchInput{Address: typed})
		if err != nil {
			return refuse(err)
		}

		return jsonAnswer(ctx, http.StatusOK, watchAnswer{Go: watchedURL(w)})
	}

	address, err := checkAddress(typed)
	if err != nil {
		return refuse(err)
	}

	seen, err := h.firstLook(ctx, typed, address)
	if err != nil {
		return refuse(err)
	}

	// With no clear yes or no the page of the second step says why.
	if !seen.Checked || seen.Verdict != netguard.OK && seen.Verdict != netguard.Failed {
		return jsonAnswer(ctx, http.StatusOK, watchAnswer{Go: tellPath})
	}

	out := watchAnswer{Name: hostName(address), Up: seen.Verdict == netguard.OK, MS: seen.MS, Next: h.startNext(address)}
	if !out.Up {
		out.Why = myservices.Why(seen.Reason, seen.Code)
	}

	return jsonAnswer(ctx, http.StatusOK, out)
}

// WatchTell is GET /watch/tell: the second step, for the browser that typed
// the address.
func (h *Handlers) WatchTell(ctx *gofr.Context) (any, error) {
	address, seen := watchTyped(ctx)

	if s, _ := h.Session(ctx); s != nil || address == "" {
		return redirect(WatchPath)
	}

	return h.page(ctx, pageWatch, nil, h.seenData(address, seen), nil)
}

// seenData is the second step of the page: what the first check saw, and the
// one question left.
func (h *Handlers) seenData(address string, s myservices.Seen) map[string]any {
	host := hostName(address)
	head, line := "Watch "+host, "We check it as soon as you are signed in, and then every "+everyWords(LimitsFor(Free).FastestCheck)+"."

	if s.Checked {
		switch s.Verdict {
		case netguard.OK:
			head, line = host+" answers", "It took "+strconv.Itoa(s.MS)+" ms at our first check."
		case netguard.Failed:
			head, line = host+" did not answer our check", myservices.Why(s.Reason, s.Code)
		case netguard.NoReading:
			head, line = "We can’t read "+host, myservices.Why(s.Reason, s.Code)
		}
	}

	return map[string]any{
		"Title": "Watch " + host, "Host": host, "Address": address, "Head": head, "Line": line, "Seen": s.Checked, "OK": s.Checked && s.Verdict == netguard.OK,
		"Google": h.Auth.GoogleEnabled(), "GitHub": h.Auth.GitHubEnabled(), "NoMail": !h.caps.Mail, "Next": h.startNext(address),
	}
}

// startMark sets the sealed address in a link apart from anything else sealed
// with the same key.
const startMark = "watch|"

// startNext is where the sign-in goes back to. It carries the address sealed
// and with the time, for a link that is opened in another browser: an app
// that reads mail has one of its own.
func (h *Handlers) startNext(address string) string {
	b, err := h.d.Cipher.Seal([]byte(startMark + strconv.FormatInt(h.d.Now().Unix(), 10) + "|" + address))
	if err != nil {
		return startPath
	}

	if next := startPath + "?w=" + base64.RawURLEncoding.EncodeToString(b); SafeNext(next) != "" {
		return next
	}

	return startPath
}

// startSealed is the address that such a link carries, or "" when there is
// none or the link is older than the sign-in it was made for.
func (h *Handlers) startSealed(ctx *gofr.Context) string {
	b, err := base64.RawURLEncoding.DecodeString(httpx.From(ctx).Query.Get("w"))
	if err != nil || len(b) == 0 {
		return ""
	}

	if b, err = h.d.Cipher.Open(b); err != nil {
		return ""
	}

	rest, marked := strings.CutPrefix(string(b), startMark)
	at, address, timed := strings.Cut(rest, "|")

	unix, err := strconv.ParseInt(at, 10, 64)
	if !marked || !timed || err != nil || h.d.Now().Sub(time.Unix(unix, 0)) > watchTTL {
		return ""
	}

	return address
}

// WatchStart is GET /app/services/start, where that sign-in comes back to.
// It adds only what this browser's own form put in the cookie.
func (h *Handlers) WatchStart(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	address, _ := watchTyped(ctx)

	// The link was opened in another browser, by somebody who may not be the
	// one who typed the address, or another address was typed here since: they
	// see the one the link is about, and press.
	if sealed := h.startSealed(ctx); sealed != "" && sealed != address {
		return h.watchPage(ctx, sealed, nil)
	}

	if address == "" {
		return redirect(servicesPath + "#add-service")
	}

	h.clearCookie(ctx, watchCookie, "/")

	return h.watchNow(ctx, s, address, func(err error) (any, error) {
		return h.withView(ctx, s, err, func(v *servicesView) {
			v.Add.Address, v.Add.Error, v.Open = address, h.visible(err), true
		})
	})
}

// watchTyped is the address this browser typed on the page, or "", and what
// the first check of it saw.
func watchTyped(ctx *gofr.Context) (string, myservices.Seen) {
	typed, saw, _ := strings.Cut(httpx.From(ctx).Cookie(watchCookie), "|")

	address, err := url.QueryUnescape(typed)
	if err != nil {
		return "", myservices.Seen{}
	}

	seen := myservices.Seen{Address: address}

	if f := strings.Split(saw, "|"); len(f) == 4 {
		verdict, _ := strconv.Atoi(f[0])
		seen.Reason = f[1]
		seen.Code, _ = strconv.Atoi(f[2])
		seen.MS, _ = strconv.Atoi(f[3])
		seen.Verdict, seen.Checked = netguard.Verdict(min(max(verdict, 0), int(netguard.Failed))), true
	}

	return address, seen
}

func (h *Handlers) watchNow(ctx *gofr.Context, s *Session, address string, fail func(error) (any, error)) (any, error) {
	w, err := h.Watch(ctx, s, WatchInput{Address: address})
	if err != nil {
		return fail(err)
	}

	return redirect(watchedURL(w))
}

// watchedURL is the page of what was just watched.
func watchedURL(w Watched) string {
	notice := "service_added"
	if !w.Added {
		notice = "service_known"
	}

	return servicesPath + "/" + idText(w.View.ID) + "?msg=" + notice
}

// watchHost is the host a visitor is signing in to have watched, or "".
func (h *Handlers) watchHost(ctx *gofr.Context, next string) string {
	if h.d.My == nil || next != startPath && !strings.HasPrefix(next, startPath+"?") {
		return ""
	}

	address, _ := watchTyped(ctx)
	if _, err := netguard.Address(address); err != nil {
		return ""
	}

	return hostName(address)
}

// ServiceUses is POST /app/services/{id}/uses: which AI services it uses.
func (h *Handlers) ServiceUses(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	id, err := pathID(ctx)
	if err != nil {
		return h.noService(ctx, s)
	}

	refs := h.asked(ctx, httpx.From(ctx).Form["uses"])
	if len(refs) > store.MaxUses {
		return h.servicePage(ctx, s, httpx.BadRequest("Pick up to 20 services."))
	}

	// Another team's service is not there, for this one.
	if _, err = h.d.My.Get(ctx, s.TeamID, string(s.Plan), id); err != nil {
		return h.servicePage(ctx, s, err)
	}

	err = h.d.Store.SetServiceUses(ctx, s.TeamID, id, idsOfRefs(refs))
	h.audit(ctx, s, ActServiceEdit, targetService, id, "", err)

	if err != nil {
		return h.servicePage(ctx, s, err)
	}

	return redirect(servicesPath + "/" + idText(id) + "?msg=service_uses")
}

// usesView is what a service's page shows of the AI services it uses.
type usesView struct {
	Names       []string
	First, Rest []setupPick
}

func (h *Handlers) usesOf(ctx *gofr.Context, s *Session, id uint64) (usesView, error) {
	all, err := h.d.Store.TeamUses(ctx, s.TeamID)
	picked := map[uint32]bool{}

	var u usesView

	for _, r := range h.usedRefs(all[id]) {
		picked[r.ID] = true
		u.Names = append(u.Names, r.label())
	}

	u.First, u.Rest = h.picks(ctx, picked)

	return u, err
}

// mailView says how a service's alerts reach the team, on its page.
type mailView struct {
	OwnMail
	Emails []string
	// Others are the channels with no limit a day, by name.
	Others []string
	// Paused are the channels it would go to that are paused.
	Paused []string
}

func (h *Handlers) mailOf(ctx *gofr.Context, s *Session, v myservices.View, chans []store.AlertChannel) mailView {
	m := mailView{OwnMail: h.ownMail(ctx, s)}

	for _, c := range chans {
		switch n := ChannelLabel(c.Kind, c.Target); {
		case len(v.Channels) > 0 && !slices.Contains(v.Channels, c.ID) || c.Left:
		case !c.Enabled:
			if !slices.Contains(m.Paused, n) {
				m.Paused = append(m.Paused, n)
			}
		case c.Kind == ChannelEmail:
			m.Emails = append(m.Emails, c.Target)
		case !slices.Contains(m.Others, n):
			m.Others = append(m.Others, n)
		}
	}

	return m
}

// watchState is what a page that waits for an app may know: the newest
// connected app and the newest project of whoever is signed in in this
// browser, each with its age. It is empty for anybody else.
type watchState struct {
	App       string `json:"app,omitempty"`
	AppS      int    `json:"app_s,omitempty"`
	Watching  string `json:"watching,omitempty"`
	WatchingS int    `json:"watching_s,omitempty"`
	Says      string `json:"says,omitempty"`
}

// WatchState is GET /watch/state.
func (h *Handlers) WatchState(ctx *gofr.Context) (any, error) {
	var out watchState

	s, err := h.Session(ctx)
	if err != nil || s == nil {
		return jsonAnswer(ctx, http.StatusOK, out)
	}

	now := h.d.Now()

	list, err := h.d.My.List(ctx, s.TeamID, string(s.Plan))
	if err != nil {
		return h.appFailed(ctx, err)
	}

	if len(list) > 0 {
		v := slices.MaxFunc(list, func(a, b myservices.View) int { return a.CreatedAt.Compare(b.CreatedAt) })
		out.Watching, out.WatchingS = hostName(v.Address), max(1, int(now.Sub(v.CreatedAt).Seconds()))
		out.Says = "The first check is on its way. We tell you when it stops answering, and again when it is back."

		if v.Shown() == "answering" {
			out.Says = "It answers now. We tell you when it stops, and again when it is back."
		}
	}

	if !h.AppsOn() {
		return jsonAnswer(ctx, http.StatusOK, out)
	}

	apps, err := h.d.Store.AppGrants(ctx, s.UserID, now)
	if err != nil {
		return h.appFailed(ctx, err)
	}

	for _, g := range apps {
		if age := max(1, int(now.Sub(g.CreatedAt).Seconds())); g.TeamID == s.TeamID && (out.App == "" || age < out.AppS) {
			out.App, out.AppS = g.Name, age
		}
	}

	return jsonAnswer(ctx, http.StatusOK, out)
}
