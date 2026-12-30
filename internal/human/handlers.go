package human

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gofr.dev/pkg/gofr"
	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/notify"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/web"
)

type view struct {
	snapshot
	stale   bool
	minutes int // every how many the times are read; see off
	known   bool
}

// off reports whether an admin turned the reading off. Before the job ran once
// nobody knows.
func (v *view) off() bool { return v.known && v.minutes == 0 }

// old reports whether a reading is overdue, which this visit then asks for.
func (v *view) old(now time.Time) bool {
	return !v.stale && now.Sub(v.Checked) > max(15*time.Minute, time.Duration(v.minutes+5)*time.Minute)
}

type Handler struct {
	accounts                 *account.Handlers
	payments                 *account.HumanPayments
	db                       *store.Store
	budget                   *notify.Dispatcher
	site                     *web.Web
	log                      account.Logger
	base                     string
	reads, writes, checkouts *httpx.Limiter
	client                   *http.Client
	standIn                  string
	// only says whose page this is while it is for the admins of the site: for
	// anybody else it does not exist. nil: it is everybody's.
	only    func(email string) bool
	visited atomic.Int64
	view    atomic.Pointer[view]
}

// Register adds the page. standIn is "", or a made-up provider on this machine
// that is read in place of Superhealth (StandIn). With admins it is a page for the
// people on ADMIN_EMAILS, and there is no such page for anybody else.
func Register(app *gofr.App, a *account.Handlers, db *store.Store, budget *notify.Dispatcher, site *web.Web, base, standIn string, admins bool) *Handler {
	h := &Handler{accounts: a, db: db, budget: budget, site: site, log: app.Logger(), base: strings.TrimRight(base, "/"),
		payments: a.Billing.HumanPayments(db, app.Config.Get("DODO_PRODUCT_HUMAN")),
		client:   account.GuardedClient(10 * time.Second), reads: httpx.NewLimiter(60, time.Minute),
		writes: httpx.NewLimiter(30, time.Minute), checkouts: httpx.NewLimiter(1, 15*time.Minute)}
	h.view.Store(&view{})
	if standIn != "" {
		h.standIn, h.client = standIn, &http.Client{Timeout: 10 * time.Second}
	}
	if admins {
		h.only = func(email string) bool { return a.IsAdmin(&account.Session{Email: email}) }
		app.UseMiddleware(unlisted)
	}
	// The privacy page then says what is kept for this one.
	site.Appointments = !admins
	app.GET("/human", h.page)
	app.POST("/human", h.change)
	return h
}

// theirs reports whether there is such a page for this session.
func (h *Handler) theirs(s *account.Session) bool {
	return h.only == nil || s != nil && h.only(s.Email)
}

// elsewhere are the methods of an address where there is nothing: the page that
// says so answers GET.
const elsewhere = "GET, HEAD, OPTIONS"

// unlisted keeps the one thing that would tell a page for admins from an address
// where there is nothing: the methods that the router lists for it.
func unlisted(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/human" {
			w = plainAllow{w}
		}
		next.ServeHTTP(w, r)
	})
}

type plainAllow struct{ http.ResponseWriter }

func (w plainAllow) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w plainAllow) WriteHeader(code int) {
	if h := w.Header(); h.Get("Allow") != "" {
		h.Set("Allow", elsewhere)
	}
	w.ResponseWriter.WriteHeader(code)
}

type day struct {
	Label string
	Times []slot
}

type listing struct {
	doctor
	Days []day
}

type choice struct{ Value, Label string }

// specialtyTarget is what the name of a specialty follows in a watch. No doctor's
// ID holds a slash.
const specialtyTarget = "specialty/"

var schedules = []choice{{anytime, "Any time"}, {saturday, "Saturdays"}, {morning, "9 to 9:45 am"}, {preferred, "Saturdays or 9 to 9:45 am"}}

// paces are how often the times can be read, in minutes, for the admins to choose
// from. Nothing is faster than the job, which runs each minute.
var paces = []choice{{"1", "1 minute"}, {"2", "2 minutes"}, {"5", "5 minutes"}, {"10", "10 minutes"}, {"15", "15 minutes"}, {"30", "30 minutes"}, {"60", "60 minutes"}, {"0", "Off"}}

// quiet is the least time between two readings that only visits ask for.
const quiet = 10 * time.Minute

func (v *view) choices() ([]choice, []string) {
	var targets []choice
	var specialties []string
	for _, d := range v.Doctors {
		if !slices.Contains(specialties, d.Specialty) {
			specialties = append(specialties, d.Specialty)
		}
	}
	slices.Sort(specialties)
	for _, s := range specialties {
		targets = append(targets, choice{specialtyTarget + s, "All doctors in " + s})
	}
	for _, d := range v.Doctors {
		targets = append(targets, choice{d.ID, d.Name})
	}
	return targets, specialties
}

// from is the moment after which a time counts as opened for somebody who follows
// now: the reading that is on their screen, or this moment when that is old and
// the next one would bring times that opened long before.
func (v *view) from(now time.Time) time.Time {
	if v.stale || v.old(now) {
		return now
	}
	return v.Checked
}

func label(list []choice, key string) string {
	for _, c := range list {
		if c.Value == key {
			return c.Label
		}
	}
	return ""
}

func (v *view) listings(now time.Time) []listing {
	byDoctor := map[string][]day{}
	var order []string
	for _, s := range v.Slots {
		if !s.Start.After(now) {
			continue
		}
		days := byDoctor[s.Doctor]
		if len(days) == 0 {
			order = append(order, s.Doctor)
		}
		date := s.Start.In(ist).Format("Mon 2 Jan")
		if len(days) == 0 || days[len(days)-1].Label != date {
			days = append(days, day{Label: date})
		}
		days[len(days)-1].Times = append(days[len(days)-1].Times, s)
		byDoctor[s.Doctor] = days
	}
	var out []listing
	for _, d := range v.Doctors {
		out = append(out, listing{d, byDoctor[d.ID]})
	}
	slices.SortStableFunc(out, func(a, b listing) int {
		if len(a.Days) == 0 && len(b.Days) == 0 {
			return 0
		}
		if len(a.Days) == 0 {
			return 1
		}
		if len(b.Days) == 0 {
			return -1
		}
		return slices.Index(order, a.ID) - slices.Index(order, b.ID)
	})
	return out
}

// mails reports whether an alert reaches a mailbox. A trial with a stand-in
// reads its emails in the log.
func (h *Handler) mails() bool { return h.standIn != "" || h.accounts.Capabilities().Delivers() }

func (h *Handler) selling(s *account.Session) bool {
	return h.only == nil && h.site.Selling() && h.accounts.Capabilities().Delivers() && h.payments.Ready() && (!h.accounts.Billing.DodoTesting() || h.accounts.IsAdmin(s))
}

func (h *Handler) page(ctx *gofr.Context) (any, error) {
	s, err := h.accounts.Session(ctx)
	// Before anything that would tell the page from one that is not there.
	if !h.theirs(s) {
		return h.site.NotHere(ctx)
	}
	if !h.reads.AllowFrom(httpx.From(ctx).IP) {
		return nil, httpx.TooMany("Please wait a minute before refreshing.")
	}
	now := time.Now()
	h.visited.Store(now.Unix())
	if err != nil && !errors.Is(err, account.ErrNoSession) {
		return nil, err
	}
	v := h.view.Load()
	if !v.known {
		// Just started: the job has not run yet, and the times are in the database.
		if _, _, _, err := h.last(ctx); err != nil {
			return nil, err
		}
		v = h.view.Load()
	}
	targets, specialties := v.choices()
	data := map[string]any{"Title": "Find a doctor in Koramangala", "Session": s, "Google": h.accounts.Capabilities().Google,
		"Mail": h.mails(), "Targets": targets, "Schedules": schedules, "Specialties": specialties, "Doctors": v.listings(now),
		"Selling": h.selling(s), "Test": h.accounts.Billing.DodoTesting(), "Paused": v.stale, "Refused": v.Refused, "NoList": len(targets) == 0, "Off": v.off(), "Admins": h.only != nil,
		// With nobody here nothing is read. This visit asks for a new reading.
		"Old": v.old(now)}
	if h.accounts.IsAdmin(s) {
		reader, err := h.db.HumanReader(ctx)
		if err != nil {
			return nil, err
		}
		pace := strconv.Itoa(reader.Minutes)
		data["Paces"], data["Pace"], data["Reads"] = paces, pace, label(paces, pace)
		data["Off"] = reader.Minutes == 0
		data["Visits"] = label(paces, strconv.Itoa(max(reader.Minutes, int(quiet/time.Minute))))
		// What the provider asked for, or a failure, goes before what was chosen.
		if reader.Failures > 0 && reader.Next.After(now) {
			data["WaitsUntil"] = reader.Next.In(ist).Format("2 Jan at 3:04 pm")
		}
	}
	if !v.Checked.IsZero() {
		data["Checked"] = v.Checked.In(ist).Format("2 Jan at 3:04 pm")
	}
	if s != nil {
		expires, _, limit, used, err := h.plan(ctx, s.UserID, now)
		if err != nil {
			return nil, err
		}
		data["Remaining"] = limit - len(used)
		// Nobody is offered an alert that no email could follow.
		data["CanFollow"] = h.mails() && len(targets) > 0 && (len(used) < limit || limit > 1 || h.selling(s))
		if expires.After(now) {
			data["Until"] = expires.In(ist).Format("2 Jan 2006 at 3:04 pm")
		}
		watches, err := h.db.HumanWatches(ctx, s.UserID)
		if err != nil {
			return nil, err
		}
		var rows []struct{ Target, Name, When string }
		for _, w := range watches {
			name := label(targets, w.Target)
			if specialty, ok := strings.CutPrefix(w.Target, specialtyTarget); ok && name == "" {
				name = "All doctors in " + specialty
			} else if name == "" {
				name = "A doctor who is not listed right now"
			}
			rows = append(rows, struct{ Target, Name, When string }{w.Target, name, label(schedules, w.Schedule)})
		}
		data["Watches"] = rows
	}
	// With no-referrer an older Safari sends "Origin: null" with the forms, and
	// SameOrigin turns it away. The links to the hospital are noreferrer.
	httpx.From(ctx).SetHeader("Referrer-Policy", "strict-origin")
	if data["Selling"] == true {
		httpx.From(ctx).SetHeader("Content-Security-Policy", leadsToCheckout(h.site.CSP(false)))
	}
	return h.site.Page(ctx, "app_human", data)
}

// leadsToCheckout lets the form of the pass lead to Dodo's checkout: a browser
// holds a form to form-action through every redirect.
func leadsToCheckout(policy string) string {
	const self = "form-action 'self'"
	return strings.Replace(policy, self, self+" https://checkout.dodopayments.com https://test.checkout.dodopayments.com", 1)
}

func (h *Handler) change(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	s, err := h.accounts.Session(ctx)
	if !h.theirs(s) {
		// What the router says of an address that takes no form.
		ex.SetHeader("Allow", elsewhere)
		return nil, gofrHTTP.ErrorMethodNotAllowed{}
	}
	if err != nil || s == nil || !s.CheckCSRF(ex.Form.Get("csrf")) || !ex.SameOrigin(h.base) {
		return nil, httpx.Forbidden("Sign in again to change your alerts.")
	}
	key := strconv.FormatUint(s.UserID, 10)
	if !h.writes.Allow(key) {
		return nil, httpx.TooMany("Please try again in a minute.")
	}
	target, when := ex.Form.Get("target"), ex.Form.Get("schedule")
	switch ex.Form.Get("action") {
	case "buy":
		if !h.selling(s) {
			return nil, httpx.Forbidden("Checkout is closed.")
		}
		expiry, err := h.db.HumanExpiry(ctx, s.UserID, h.accounts.Billing.DodoTesting())
		if err != nil {
			return nil, err
		}
		if expiry.After(time.Now()) {
			return nil, httpx.BadRequest("Your pass is still active.")
		}
		if !h.checkouts.Allow(key) {
			return nil, httpx.TooMany("A checkout was just opened. Please wait 15 minutes before starting another.")
		}
		to, err := h.payments.Checkout(ctx, s)
		if err != nil {
			return nil, httpx.Unavailable("Checkout is unavailable. Please try again later.")
		}
		return response.Redirect{URL: to}, nil
	case "pace":
		minutes, err := strconv.Atoi(ex.Form.Get("minutes"))
		if !h.accounts.IsAdmin(s) || err != nil || label(paces, strconv.Itoa(minutes)) == "" {
			return nil, httpx.BadRequest("Unknown action.")
		}
		if err = h.db.SetHumanMinutes(ctx, minutes); err != nil {
			return nil, err
		}
		return response.Redirect{URL: "/human"}, nil
	case "stop":
		when = ""
	case "watch":
		targets, _ := h.view.Load().choices()
		if !h.mails() || label(targets, target) == "" || label(schedules, when) == "" {
			return nil, httpx.BadRequest("Choose an available doctor and time.")
		}
	default:
		return nil, httpx.BadRequest("Unknown action.")
	}
	if err = h.db.SaveHumanWatch(ctx, s.UserID, target, when, h.view.Load().from(time.Now())); err != nil {
		return nil, err
	}
	return response.Redirect{URL: "/human#alerts"}, nil
}
