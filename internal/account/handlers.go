package account

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/analytics"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/usage"
)

// Cookie names.
const (
	SessionCookie = "opensi_session"
	oauthCookie   = "opensi_oauth"
	nextCookie    = "opensi_next"
	// linkCookie keeps a sign-in link's token between opening the link and
	// pressing "Sign in", so the token is not in the address of a page.
	linkCookie = "opensi_link"
)

// The sign-in link, and the page where pressing "Sign in" uses it.
const (
	magicPath   = "/auth/magic"
	confirmPath = "/auth/magic/confirm"

	newsConfirmPath     = "/newsletter/confirm"
	newsUnsubscribePath = "/newsletter/unsubscribe"
	newsFormPath        = "/weekly" // the page with its form
)

// Renderer wraps a content template in the site layout. internal/web
// implements it. data always carries .Session and .CSRF when signed in.
type Renderer interface {
	Page(ctx *gofr.Context, name string, data map[string]any) (any, error)
}

// Content templates, in web/templates/app_<name>.html.
const (
	pageSignin     = "app_signin"
	pageSigninSent = "app_signin_sent"
	// halfCookie is the half of a sign-in code that the browser keeps.
	halfCookie     = "opensi_half"
	pageDashboard  = "app_dashboard"
	pageNewsletter = "app_newsletter"
	pageMessage    = "app_message"
)

// ServiceRef names a monitored service.
type ServiceRef struct {
	ID   uint32
	Slug string
	Name string
	// Category is the one /tools files the service under.
	Category catalog.Category
	// Mark is its letters, shown before the name as on the public pages.
	Mark string
	// Aliases are the other names the service is searched by.
	Aliases []string
	// Label is the name people know it by ("OpenAI · ChatGPT"), or "" for Name.
	Label string
	// Drift: drift checks run on the service, so a drift alert can be set.
	Drift bool
	// NoMajor: nothing we read of the service can show a major outage, so an
	// alert for major outages only would never be sent.
	NoMajor bool
	// AllOut: its status page shows a major outage only when every part is
	// out, and we make no check of our own.
	AllOut bool
	// Kind is how a check of the customer's own calls this service: the
	// prober kind of its first model monitor. Empty when it has none, and
	// then the service is not offered for such a check. BaseURL and Model
	// are that monitor's, for the setup the customer copies.
	Kind    string
	BaseURL string
	Model   string
}

// SLARow is one line of the dashboard's SLA section. The caller fills it.
type SLARow struct {
	Service string
	Window  string
	Uptime  string
	URL     string
}

// RuleInput is the "add an alert" form.
type RuleInput struct {
	TeamID      uint64
	UserID      uint64
	Plan        Plan
	ServiceID   uint32
	Kind        string
	MinSeverity status.Status
	// Channels are the channels the alert goes to, by ID. Nil is every
	// channel, those added later too.
	Channels []uint64
}

// ChannelInput is the "add a channel" form. Email is used for the email
// kind; URL and Secret for Slack and webhooks.
type ChannelInput struct {
	TeamID uint64
	Plan   Plan
	Kind   string
	Name   string
	Email  string
	URL    string
	Secret string
	// Place is the channel's own name ("#alerts") when Slack or Discord gave
	// it; the list then shows it in place of a masked address.
	Place string
	// Key names that channel however often it is connected.
	Key string
}

// Alerts is the alert rule and channel management the dashboard uses.
// notify.Manager implements it; it is an interface here because notify
// imports this package for the entitlements.
type Alerts interface {
	Rules(ctx context.Context, teamID uint64) ([]store.AlertRule, error)
	AddRule(ctx context.Context, in RuleInput) error
	// AddRules adds the alerts of one team, kind and severity in one write
	// and returns those it added: a service that has the alert is left as it
	// is, and a pick past the plan's limit is refused whole.
	AddRules(ctx context.Context, in []RuleInput) ([]store.AlertRule, error)
	// DeleteRules takes back alerts that were only just added. A person's
	// removal is RemoveRules, which can be undone. These and SetRuleSeverity
	// reach the team's own rules among ids and say how many those were.
	DeleteRules(ctx context.Context, teamID uint64, ids []uint64) (int, error)
	SetRuleSeverity(ctx context.Context, teamID uint64, ids []uint64, sev status.Status) (int, error)
	Channels(ctx context.Context, teamID uint64) ([]store.AlertChannel, error)
	// AddChannel returns the signing secret when it generated one, so the
	// dashboard can show it once.
	AddChannel(ctx context.Context, in ChannelInput) (secret string, err error)
	SetRule(ctx context.Context, teamID, id uint64, sev status.Status, channels []uint64) error
	RenameChannel(ctx context.Context, teamID, id uint64, name string) error
	// PauseRules and PauseChannel stop sending and start again; nothing is
	// removed. ChannelAt finds the team's channel with an address.
	PauseRules(ctx context.Context, teamID uint64, plan Plan, ids []uint64, paused bool) error
	PauseChannel(ctx context.Context, teamID, id uint64, paused bool) error
	ChannelAt(ctx context.Context, teamID uint64, kind, rawURL string) (store.AlertChannel, bool, error)
	// RemoveRules and RemoveChannel remove, and return what Undo takes the
	// removal back by, for UndoFor.
	RemoveRules(ctx context.Context, teamID uint64, ids []uint64) (n int, undo uint64, err error)
	RemoveChannel(ctx context.Context, teamID, id uint64) (undo uint64, err error)
	CanUndo(ctx context.Context, teamID, undo uint64) (bool, error)
	Undo(ctx context.Context, teamID uint64, plan Plan, undo uint64) (store.Removed, error)
	// Sent lists what was sent for the team, newest first.
	Sent(ctx context.Context, teamID uint64, f store.SentFilter, before uint64, limit int) (list []store.SentAlert, more bool, err error)
}

// UndoFor is how long a removal of alerts or of a channel can be taken back.
const UndoFor = 10 * time.Minute

// TeamRepo is the storage team management needs.
type TeamRepo interface {
	Members(ctx context.Context, teamID uint64) ([]store.Member, error)
	CountMembers(ctx context.Context, teamID uint64) (int, error)
	AddMember(ctx context.Context, teamID, userID uint64, role string, now time.Time) (bool, error)
	RemoveMember(ctx context.Context, teamID, userID uint64) (bool, error)
	DropSessionsIn(ctx context.Context, teamID, userID uint64) error
	UserByEmail(ctx context.Context, email string) (store.User, bool, error)
	CreateUser(ctx context.Context, email, name, googleSub string, now time.Time) (uint64, error)
}

// Repo is everything this package stores. *store.Store implements it.
type Repo interface {
	AuthRepo
	BillingRepo
	KeyRepo
	ProbeRepo
	NewsletterRepo
	TeamRepo
	WaitlistRepo
	WriteRepo
	DigestRepo
	ProfileRepo
	AppRepo
	UsesRepo
	AgentRepo
	FreeProRepo
	OffersRepo
}

var _ Repo = (*store.Store)(nil)

// Deps is what the handlers are built from. Configuration is read once, by
// ConfigFrom, and never from the environment after that.
type Deps struct {
	Store    Repo
	Alerts   Alerts // nil hides the alert sections
	Renderer Renderer
	Mailer   Mailer // nil picks Resend or the log from ResendAPIKey; see Deps.transport
	Logger   Logger
	Cipher   *Cipher // nil disables stored credentials
	Now      func() time.Time

	// Services resolves a service slug. ServiceList, when set, feeds the
	// "add an alert" select and the names shown beside rules.
	Services    func(slug string) (id uint32, name string, ok bool)
	ServiceList func() []ServiceRef
	// Official is a service's official status right now, for the dashboard
	// to show beside a customer's own check. ok is false when we do not read
	// its status page.
	Official func(serviceID uint32) (st status.Status, ok bool)
	// Shown is the status a service's page shows right now, whether it comes
	// from the official status page or from our own calls: what an alert is
	// about. ok is false when nothing gives one.
	Shown func(serviceID uint32) (st status.Status, ok bool)
	// ShownFrom says in a few words where that status comes from.
	ShownFrom func(serviceID uint32) string
	// Unwatched reports whether a service is one we have no source of a
	// status for. An address left for it waits for the day we watch it.
	Unwatched func(slug string) bool
	// HistorySince is the first reading we hold, or zero. Nil: unknown.
	HistorySince func() time.Time
	// DriftScored reports whether a model has a drift score. Nil: none does.
	DriftScored func() bool
	// SLA fills the SLA section for teams whose plan includes it.
	SLA func(ctx context.Context, s *Session) []SLARow

	// LastProblem is the newest problem of a service, for an example of an
	// alert: nil where we have none to show. since: from then on we have read
	// it and seen none. Nil: no example is shown.
	LastProblem func(serviceID uint32) (p *Problem, since time.Time)

	// Track, when set, is told about product events (sign-in, an alert rule
	// created, a checkout started). distinctID is "" for a visitor who is not
	// signed in.
	Track func(distinctID, event string, props map[string]any)
	// Here, when set, is told who is behind a request, and Did what a visitor
	// just did that the address alone does not show (package usage). Neither
	// sends anything anywhere.
	Here func(ctx context.Context, s *Session, app bool)
	Did  func(ctx context.Context, event string)
	// Visitor reads the browser's anonymous analytics id from a request's
	// cookies, or gives "" (analytics.BrowserID). Nil: no event is tied to a
	// visitor who is not signed in.
	Visitor func(cookie func(name string) string) string

	// Audit, when set, is the audit log: the Activity section of the
	// dashboard and /admin/audit. Nil records and shows nothing.
	Audit *Audit

	// Digest, when set, supplies what the weekly email says about the seven
	// days before to. preview lets generated data in, for the operators'
	// page of a simulated instance; a text built that way is never mailed.
	Digest func(from, to time.Time, preview bool) DigestFacts
	// WeeklyAt is when the weekly email goes out (WEEKLY_EMAIL_AT).
	WeeklyAt Schedule

	// My, when set, is My services: the websites and endpoints a team adds
	// for itself (SITES_PRIVATE). Public says that the public side is on too.
	My     *myservices.Manager
	Public bool

	// AgentSignup lets an agent with nobody to sign in open an account of its
	// own (AGENT_SIGNUP).
	AgentSignup bool

	BaseURL            string
	SessionSecret      string
	GoogleClientID     string
	GoogleClientSecret string
	GitHubClientID     string
	GitHubClientSecret string
	// Approvals are our apps at Slack and Discord, by channel kind; one that
	// is not set up is missing.
	Approvals    map[string]*ApprovalApp
	Billing      BillingConfig
	ResendAPIKey string
	Dev          bool // MODE=dev: the sign-in link is written to the log
	EmailFrom    string
	// ContactEmail is where answers to our emails go (CONTACT_EMAIL), or "".
	ContactEmail string
	AdminEmails  []string
	// FreeProLimit is how many accounts can have Pro for free at a time
	// (FREE_PRO_LIMIT).
	FreeProLimit int

	// Resolver looks up the hosts customers give us, and Transport carries
	// every call this package makes to someone else's server. Nil, as in
	// production, is the system's resolver, the guarded transport for an
	// address a customer gave, and the default one for the services we chose
	// ourselves. Tests set both to servers on their own machine.
	Resolver  Resolver
	Transport http.RoundTripper
}

// Getter is the part of GoFr's config this package reads (app.Config).
type Getter interface {
	Get(key string) string
}

// ConfigFrom fills the configuration fields of Deps. A malformed
// ENCRYPTION_KEY is logged and treated as unset: the features that need it
// are off, and nothing crashes.
func ConfigFrom(cfg Getter, log Logger) Deps {
	log = orNop(log)

	cipher, err := NewCipher(cfg.Get("ENCRYPTION_KEY"))
	if err != nil {
		log.Errorf("account: %v; storing credentials is disabled", err)
	}

	d := Deps{
		Logger: log, Cipher: cipher,
		BaseURL:            strings.TrimRight(cfg.Get("BASE_URL"), "/"),
		SessionSecret:      cfg.Get("SESSION_SECRET"),
		AgentSignup:        strings.EqualFold(strings.TrimSpace(cfg.Get("AGENT_SIGNUP")), "on"),
		GoogleClientID:     cfg.Get("GOOGLE_CLIENT_ID"),
		GoogleClientSecret: cfg.Get("GOOGLE_CLIENT_SECRET"),
		GitHubClientID:     cfg.Get("GITHUB_CLIENT_ID"),
		GitHubClientSecret: cfg.Get("GITHUB_CLIENT_SECRET"),
		Approvals:          approvalApps(cfg),
		ResendAPIKey:       cfg.Get("RESEND_API_KEY"),
		Dev:                cfg.Get("MODE") == "dev",
		EmailFrom:          cfg.Get("EMAIL_FROM"),
		ContactEmail:       cfg.Get("CONTACT_EMAIL"),
		WeeklyAt:           weeklyAt(cfg.Get("WEEKLY_EMAIL_AT"), log),
		Billing: BillingConfig{
			StripeSecretKey: cfg.Get("STRIPE_SECRET_KEY"), StripeWebhookSecret: cfg.Get("STRIPE_WEBHOOK_SECRET"),
			StripePricePro: cfg.Get("STRIPE_PRICE_PRO"), StripePriceTeam: cfg.Get("STRIPE_PRICE_TEAM"),
			RazorpayKeyID: cfg.Get("RAZORPAY_KEY_ID"), RazorpayKeySecret: cfg.Get("RAZORPAY_KEY_SECRET"),
			RazorpayWebhookSecret: cfg.Get("RAZORPAY_WEBHOOK_SECRET"),
			RazorpayPlanPro:       cfg.Get("RAZORPAY_PLAN_PRO"), RazorpayPlanTeam: cfg.Get("RAZORPAY_PLAN_TEAM"),
			DodoAPIKey: cfg.Get("DODO_API_KEY"), DodoWebhookSecret: cfg.Get("DODO_WEBHOOK_SECRET"),
			DodoMode:              strings.TrimSpace(cfg.Get("DODO_MODE")),
			DodoProductProMonthly: cfg.Get("DODO_PRODUCT_PRO_MONTHLY"), DodoProductProYearly: cfg.Get("DODO_PRODUCT_PRO_YEARLY"),
			DodoProductSponsor: strings.TrimSpace(cfg.Get("DODO_PRODUCT_SPONSOR")),
		},
	}

	d.FreeProLimit = freeProLimit(cfg.Get("FREE_PRO_LIMIT"), log)

	full, err := ParseFullPrice(cfg.Get("PRO_PRICE_USD"), cfg.Get("PRO_PRICE_YEAR_USD"))
	if err != nil {
		log.Errorf("%v: Pro is sold at %s a month and %s a year", err, dollars(full.Month), dollars(full.Year))
	}

	SetFullPrice(full)

	if d.BaseURL == "" {
		d.BaseURL = "http://localhost:8000"
	}

	if d.EmailFrom == "" {
		d.EmailFrom = defaultSender(d.BaseURL)
	}

	// A mail service refuses a sender on a domain it cannot have verified,
	// and every sign-in link would fail on it. Mail is off instead, and
	// the log says what to set.
	if d.ResendAPIKey != "" && !sendable(d.EmailFrom) {
		log.Errorf("account: EMAIL_FROM %q is not an address on a real domain; mail is off until EMAIL_FROM names one the mail service has verified", d.EmailFrom)

		d.ResendAPIKey = ""
	}

	for _, e := range strings.Split(cfg.Get("ADMIN_EMAILS"), ",") {
		if e, ok := NormalizeEmail(e); ok {
			d.AdminEmails = append(d.AdminEmails, e)
		}
	}

	return d
}

// defaultSender is the From of the mail when EMAIL_FROM is unset: alerts@
// the site's own domain, the one the mail service is most likely to have
// verified. A local BASE_URL gives a sender no service accepts, which
// sendable refuses.
func defaultSender(baseURL string) string {
	host := "localhost"
	if u, err := url.Parse(baseURL); err == nil && u.Hostname() != "" {
		host = strings.TrimPrefix(u.Hostname(), "www.")
	}

	return "OpenSI Health <alerts@" + host + ">"
}

// sendable reports whether from is an address a mail service could send
// from: it parses, and its domain has a dot and is not a local name.
func sendable(from string) bool {
	a, err := mail.ParseAddress(from)
	if err != nil {
		return false
	}

	at := strings.LastIndexByte(a.Address, '@')
	domain := strings.ToLower(a.Address[at+1:])

	if !strings.Contains(domain, ".") || net.ParseIP(domain) != nil {
		return false
	}

	for _, local := range []string{".localhost", ".local", ".internal", ".test", ".example", ".invalid"} {
		if strings.HasSuffix(domain, local) {
			return false
		}
	}

	return true
}

// Handlers are the GoFr handlers of the signed-in app, sign-in, billing
// webhooks and the newsletter.
type Handlers struct {
	// guided holds the accounts whose "Get started" has nothing left, by team
	// and person: for them nothing is read for it again.
	guided sync.Map

	Auth       *Auth
	Billing    *Billing
	Keys       *APIKeys
	Probes     *Probes
	Newsletter *Newsletter
	Mailer     Mailer
	Waitlist   *Waitlist
	Outbox     *Outbox
	FreePros   *FreePros
	Offers     *Offers
	Digest     *Digest
	Profiles   *Profiles

	d Deps
	// channelTest sends a channel's test alert; nil hides the button.
	channelTest func(ctx context.Context, teamID, channelID uint64, plan Plan) error
	// alertRetry sends an alert that did not arrive again; nil hides the
	// button.
	alertRetry func(ctx context.Context, teamID, deliveryID uint64) (daily bool, err error)
	// retryOne and retryTeam limit "Send again", for one alert and for all
	// of a team's.
	retryOne, retryTeam *httpx.Limiter
	// inviteTeam and inviteAddress limit the invitation emails of a day, and
	// takeInviteMail spends one of the site's emails on one; nil knows no
	// limit.
	inviteTeam, inviteAddress *httpx.Limiter
	takeInviteMail            TakeMail
	// statusAlertAdded is told about each status alert that was added, was
	// put back, or now alerts of more or goes to more channels, so a service
	// that already has an open incident is alerted about it now. It must
	// not block, and leaves out a channel that was told of the incident.
	statusAlertAdded func(ctx context.Context, teamID uint64, serviceID uint32)
	caps             Capabilities
	secure           bool
	admins           map[string]bool
	connect          *connector
	apps             *appLimits
	agents           *agentLimits
	// placeNote tells an account's places something about the account.
	placeNote func(ctx context.Context, teamID uint64, subject, body string)
	// mailLeft is a team's email about its own services today.
	mailLeft func(ctx context.Context, teamID uint64, plan Plan) OwnMail
	// firstWait is how long the answer to a new service waits for its
	// first check.
	firstWait time.Duration
	// looks limits the first checks of a visitor who is not signed in.
	looks *httpx.Limiter
	// forms are the create forms already carried out (once.go).
	forms onceForms
	// proAsks are what apps of operators asked to give (freepro_app.go).
	proAsks proAsks
}

// NewHandlers wires the services.
func NewHandlers(d Deps) *Handlers {
	d.Logger = orNop(d.Logger)

	if d.Now == nil {
		d.Now = time.Now
	}

	// The capability set is derived before the log takes the place of a
	// transport that is not there.
	caps := d.Capabilities()

	if d.Mailer = d.transport(); d.Mailer == nil {
		d.Mailer = LogMailer{Log: d.Logger, Dev: d.Dev}
	}

	if d.WeeklyAt == (Schedule{}) {
		d.WeeklyAt = DefaultSchedule
	}

	d.BaseURL = strings.TrimRight(d.BaseURL, "/")

	h := &Handlers{
		Auth:       NewAuth(d.Store, d.Mailer, d.BaseURL, d.GoogleClientID, d.GoogleClientSecret, d.Now, d.Logger),
		Billing:    NewBilling(d.Store, d.Billing, d.BaseURL, d.Now, d.Logger),
		Keys:       NewAPIKeys(d.Store, d.Now),
		Probes:     NewProbes(d.Store, d.Cipher, d.Now, d.Logger),
		Newsletter: NewNewsletter(d.Store, d.Mailer, d.BaseURL, d.SessionSecret, d.Now),
		Mailer:     d.Mailer,
		d:          d,
		caps:       caps,
		secure:     strings.HasPrefix(d.BaseURL, "https://"),
		admins:     map[string]bool{},
		retryOne:   httpx.NewLimiter(1, time.Minute),
		retryTeam:  httpx.NewLimiter(10, time.Hour),
		inviteTeam: httpx.NewLimiter(invitesATeam, mailWindow), inviteAddress: httpx.NewLimiter(invitesAnAddress, mailWindow),
		connect:   newConnector(d),
		apps:      newAppLimits(d.Now),
		agents:    newAgentLimits(d.Now),
		firstWait: firstWait,
		looks:     httpx.NewLimiter(looksMax, looksPer),
	}
	// Without a secret in the settings the marks a browser keeps last until
	// the next start.
	h.Auth.SetGitHub(d.GitHubClientID, d.GitHubClientSecret)

	if h.Auth.SetSecret(d.SessionSecret); d.SessionSecret == "" {
		h.Auth.SetSecret(httpx.Token(32))
	}

	h.retryOne.SetClock(d.Now)
	h.retryTeam.SetClock(d.Now)
	h.inviteTeam.SetClock(d.Now)
	h.inviteAddress.SetClock(d.Now)

	h.Probes.resolver, h.Probes.transport = d.Resolver, d.Transport

	if d.Transport != nil {
		h.Auth.http.Transport, h.Billing.http.Transport = d.Transport, d.Transport

		if r, ok := d.Mailer.(*Resend); ok {
			r.HTTP.Transport = d.Transport
		}
	}

	for _, e := range d.AdminEmails {
		h.admins[strings.ToLower(strings.TrimSpace(e))] = true
	}

	h.Profiles = NewProfiles(d.Store, d.Mailer, d.BaseURL, d.Now, d.Logger)
	h.Profiles.forget = h.Keys.Forget
	h.Profiles.secret = d.SessionSecret
	h.Billing.operators = h.tellOperators
	h.Profiles.confirmCancel = h.Billing.confirmDeletion
	h.Profiles.networkDay, h.Newsletter.networkDay = h.Auth.networkDay, h.Auth.networkDay

	h.Auth.audit, h.Billing.audit, h.Profiles.audit = d.Audit, d.Audit, d.Audit
	h.Auth.signedUp = h.signedUp
	h.Probes.services = d.My != nil

	h.FreePros = &FreePros{repo: d.Store, audit: d.Audit, limit: d.FreeProLimit, now: d.Now, log: d.Logger}
	h.Auth.arrived = h.FreePros.Arrived
	h.Offers = &Offers{repo: d.Store, billing: h.Billing, now: d.Now, log: d.Logger}

	h.Waitlist = NewWaitlist(d.Store, d.Mailer, h.Newsletter, caps, d.BaseURL, d.Now, d.Logger)
	h.Waitlist.services, h.Waitlist.serviceList, h.Waitlist.unwatched = d.Services, d.ServiceList, d.Unwatched
	h.Waitlist.secret = d.SessionSecret
	h.Outbox = NewOutbox(d, caps)
	h.Outbox.Gift = h.sendGift
	h.Digest = NewDigest(d.Store, d.Mailer, h.Newsletter, caps, d.BaseURL, d.WeeklyAt, d.Digest, d.Now, d.Logger)

	return h
}

// tellOperators emails the people on ADMIN_EMAILS. The request it happens in
// may end before the mail service answers, which must not stop it.
func (h *Handlers) tellOperators(ctx context.Context, subject, text string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	for _, to := range h.d.AdminEmails {
		if err := h.Mailer.Send(ctx, Message{To: to, Subject: subject, Text: text}); err != nil {
			h.d.Logger.Errorf("account: an email to an operator was not sent: %v", err)
		}
	}
}

// Register adds the routes.
func (h *Handlers) Register(app *gofr.App) {
	app.GET("/signin", h.SigninPage)
	app.POST("/signin", h.SigninPost)
	app.POST("/signin/code", h.SigninCode)
	h.registerPasswords(app)
	app.GET(magicPath, h.Magic)
	app.GET(confirmPath, h.MagicConfirmPage)
	app.POST(confirmPath, h.MagicConfirm)
	app.GET("/auth/google", h.GoogleStart)
	app.GET(githubPath, h.GitHubStart)
	app.GET(githubCallback, h.GitHubCallback)
	app.GET(githubManage, h.GitHubPage)
	app.POST(githubManage+"/link", h.GitHubLink)
	app.POST(githubManage+"/prove", h.GitHubProve)
	app.POST(githubManage+"/remove", h.GitHubRemove)
	app.GET("/auth/google/callback", h.GoogleCallback)
	app.POST("/signout", h.Signout)

	h.registerConnect(app)
	h.registerGuide(app)

	app.GET("/app", h.Dashboard)
	h.registerServices(app)
	h.registerApps(app)
	h.registerClaim(app)

	for _, sec := range sections {
		if sec.Path != "/app" {
			app.GET(sec.Path, h.Dashboard)
		}
	}

	// The switch of the weekly email, on each page that shows it. Before
	// "/app/alerts/{id}", which would otherwise take "weekly" for an alert.
	for _, page := range []string{"/app", "/app/alerts", "/app/settings"} {
		app.POST(page+"/weekly", h.WeeklySet)
	}

	app.POST("/app/alerts", h.tracked("alert_rule_created", h.AlertAdd))
	app.POST("/app/alerts/bulk", h.AlertBulk)
	app.POST("/app/alerts/undo", h.UndoRemoval)
	app.POST("/app/alerts/{id}", h.AlertEdit)
	app.POST("/app/alerts/{id}/pause", h.AlertPause)
	app.POST("/app/alerts/{id}/resume", h.AlertPause)
	app.POST("/app/alerts/{id}/delete", h.asks(h.askAlert(), h.tracked("alert_rule_deleted", h.AlertDelete)))
	app.POST("/app/channels", h.tracked("alert_channel_added", h.ChannelAdd))
	app.POST("/app/channels/undo", h.UndoRemoval)
	app.POST("/app/channels/{id}", h.ChannelEdit)
	app.POST("/app/channels/{id}/delete", h.asks(h.askChannel(), h.ChannelDelete))
	app.POST("/app/channels/{id}/test", h.ChannelTest)
	app.POST("/app/channels/{id}/pause", h.ChannelPause)
	app.POST("/app/channels/{id}/resume", h.ChannelPause)
	app.POST("/app/history/{id}/retry", h.AlertRetry)
	app.POST("/app/keys", h.tracked("api_key_created", h.KeyAdd))
	app.POST("/app/keys/{id}/revoke", h.asks(h.askKey(), h.KeyRevoke))
	app.POST("/app/probes", h.tracked("private_probe_added", h.ProbeAdd))
	app.POST("/app/probes/{id}/delete", h.asks(h.askProbe(), h.ProbeDelete))
	app.POST("/app/checks", h.tracked("reported_check_added", h.CheckAdd))
	app.POST(ReportPath, h.CheckReport)
	app.POST("/app/team/invite", h.tracked("team_member_invited", h.TeamInvite))
	app.POST("/app/team/switch", h.TeamSwitch)
	app.POST("/app/team/remove", h.asks(h.askMember(), h.TeamRemove))
	app.POST("/app/team/leave", h.asks(askLeave, h.TeamLeave))
	app.POST("/app/team/end", h.asks(h.askEnd, h.TeamEnd))
	app.GET("/app/billing/checkout", h.tracked("checkout_started", h.Checkout))
	app.POST("/app/billing/portal", h.BillingPortal)

	h.registerProfile(app)

	// Addresses people type or guess for a part of the account lead to that
	// part of the dashboard; /app sends a visitor with no session to sign in.
	for path, to := range appAliases {
		app.GET(path, h.alias(to))
	}

	// The operators' view of the audit log. /admin itself belongs to the site.
	app.GET("/admin/audit", h.AdminAudit)
	app.GET("/admin/waitlist", h.AdminWaitlist)
	app.GET("/admin/waitlist/export", h.AdminWaitlistExport)
	app.GET(writePath, h.AdminWrite)
	app.POST(writePath, h.AdminWritePost)
	app.GET("/admin/digest", h.AdminDigest)
	app.GET(freeProPath, h.AdminFreePro)
	app.POST(freeProPath, h.AdminFreeProPost)
	app.GET(agentsPath, h.AdminAgents)
	app.POST(agentsPath, h.AdminAgentsPost)
	app.GET(offersPath, h.AdminOffers)
	app.POST(offersPath, h.AdminOffersPost)

	// "Coming soon": the page and the form of every feature that is not
	// connected yet.
	app.GET("/waitlist", h.WaitlistPage)
	app.POST("/waitlist", h.WaitlistJoin)
	app.GET(leavePath, h.WaitlistLeavePage)
	app.POST(leavePath, h.WaitlistLeave)
	app.POST("/app/waitlist", h.AppWaitlistJoin)

	app.POST("/webhooks/stripe", h.StripeWebhook)
	app.POST("/webhooks/razorpay", h.RazorpayWebhook)
	app.POST("/webhooks/dodo", h.DodoWebhook)

	// While the weekly email is coming soon the form stores the address on
	// the waitlist, which is a waitlist_joined event and not a subscription.
	subscribe := h.NewsletterSubscribe
	if h.caps.Live(FeatureWeeklyEmail) {
		subscribe = h.tracked("newsletter_subscribed", subscribe)
	}

	app.POST("/newsletter", subscribe)
	// The links of the weekly email: opening one shows a button, and the
	// button acts.
	app.GET(newsConfirmPath, h.NewsletterConfirmPage)
	app.POST(newsConfirmPath, h.tracked("newsletter_confirmed", h.NewsletterConfirm))
	app.GET(newsUnsubscribePath, h.NewsletterUnsubscribePage)
	app.POST(newsUnsubscribePath, h.NewsletterUnsubscribe)
}

// Session returns the signed-in visitor, or ErrNoSession.
func (h *Handlers) Session(ctx *gofr.Context) (*Session, error) {
	s, err := h.Auth.Lookup(ctx, httpx.From(ctx).Cookie(SessionCookie))
	if err == nil {
		h.here(ctx, s, false)
	}

	return s, err
}

// here and did tell the count of what is used; see Deps.Here.
func (h *Handlers) here(ctx context.Context, s *Session, app bool) {
	if h.d.Here != nil && s != nil {
		h.d.Here(ctx, s, app)
	}
}

func (h *Handlers) did(ctx context.Context, event string) {
	if h.d.Did != nil {
		h.d.Did(ctx, event)
	}
}

// Capabilities is what this instance can do. The site and the crons ask the
// same value the handlers do.
func (h *Handlers) Capabilities() Capabilities { return h.caps }

// IsAdmin reports whether the session's email is on the ADMIN_EMAILS list.
func (h *Handlers) IsAdmin(s *Session) bool {
	return s != nil && s.Email != "" && h.admins[strings.ToLower(s.Email)]
}

// appAliases are the addresses that lead to a page of the dashboard. /alerts
// does too for someone signed in; for anyone else it is the setup page
// (connect.go).
var appAliases = map[string]string{
	"/account": "/app/settings",
}

// alias leads an address to its page of the dashboard, with the service it
// was asked about.
func (h *Handlers) alias(to string) gofr.Handler {
	return func(ctx *gofr.Context) (any, error) {
		if picked := httpx.From(ctx).Query["service"]; len(picked) > 0 && picked[0] != "" {
			return redirect(to + "?" + url.Values{"service": picked}.Encode())
		}

		return redirect(to)
	}
}

// alertsAsked is what the sign-in page says to a visitor on the way to their
// alerts: what an alert is, what is free, and the service they came from.
type alertsAsked struct {
	Heading string
	Free    int // how many services Free alerts about
	// Setup is where alerts are set up without an account, with the same
	// services ticked, or "" where that is off.
	Setup string
}

// alertsFor is alertsAsked for a sign-in that goes on to next, or nil.
func (h *Handlers) alertsFor(next string) *alertsAsked {
	u, err := url.Parse(next)
	if err != nil || u.Path != "/app/alerts" && u.Path != "/app/channels" || !h.caps.Live(FeatureAlerts) {
		return nil
	}

	a := &alertsAsked{Heading: "Get alerts", Free: LimitsFor(Free).MaxAlertServices}

	// Only a service we know is named: the address is anyone's to write.
	if h.d.Services != nil {
		if _, name, ok := h.d.Services(u.Query().Get("service")); ok {
			a.Heading += " for " + name
		}
	}

	if h.guestsOn() {
		a.Setup = SetupPath
		if picked := u.Query()["service"]; len(picked) > 0 {
			a.Setup += "?" + url.Values{"service": picked}.Encode()
		}
	}

	return a
}

// appPage is one page of the signed-in app.
type appPage struct {
	Key, Path, Title string
}

// sections are the pages of the signed-in app, each with its own address. A
// form posts to an address under its page's, and is answered on that page.
var sections = []appPage{
	{"overview", "/app", "Overview"},
	{"alerts", "/app/alerts", "Alerts"},
	{"channels", "/app/channels", "Channels"},
	{"history", "/app/history", "Sent alerts"},
	{"checks", "/app/checks", "Your own calls"},
	{"keys", "/app/keys", "API keys"},
	{"billing", "/app/billing", "Billing"},
	{"settings", "/app/settings", "Settings"},
}

// sectionOf is the page of the signed-in app a path belongs to: the page
// itself, or a form posted under it. Checks are also added at /app/probes,
// and the team's forms post under /app/team.
func sectionOf(path string) appPage {
	switch {
	case strings.HasPrefix(path, "/app/probes"):
		path = "/app/checks"
	case strings.HasPrefix(path, "/app/team"):
		path = "/app/settings"
	case strings.HasPrefix(path, "/connect/"):
		// The answer of Slack or Discord to "Add to Slack" on Channels.
		path = "/app/channels"
	}

	for _, sec := range sections[1:] {
		if path == sec.Path || strings.HasPrefix(path, sec.Path+"/") {
			return sec
		}
	}

	return sections[0]
}

// ---- helpers ----

// signinPath is where a visitor with no session is sent.
const signinPath = "/signin"

func redirect(to string) (any, error) { return response.Redirect{URL: to}, nil }

// DistinctID is the analytics identity of a signed-in user. It is an opaque
// ID, not the email address.
func DistinctID(s *Session) string {
	if s == nil {
		return ""
	}

	return "user_" + strconv.FormatUint(s.UserID, 10)
}

// trackVisitor counts something a visitor did without signing in. The event
// is tied to the browser's anonymous id when there is one, so it can end a
// funnel that starts at a page view; it never carries who the visitor is.
func (h *Handlers) trackVisitor(ex *httpx.Exchange, event string, props map[string]any) {
	if h.d.Track == nil {
		return
	}

	if ex != nil && analytics.Automated(ex.Header.Get("User-Agent")) {
		return
	}

	id := ""
	if h.d.Visitor != nil && ex != nil {
		id = h.d.Visitor(ex.Cookie)
	}

	h.d.Track(id, event, props)
}

func (h *Handlers) track(s *Session, event string, props map[string]any) {
	if h.d.Track == nil {
		return
	}

	if props == nil {
		props = map[string]any{}
	}

	if s != nil {
		props["plan"] = string(s.Plan)
	}

	h.d.Track(DistinctID(s), event, props)
}

// tracked wraps a handler and records event when it succeeds. A visitor
// who was sent to the sign-in page did not do the thing.
func (h *Handlers) tracked(event string, next gofr.Handler) gofr.Handler {
	return func(ctx *gofr.Context) (any, error) {
		out, err := next(ctx)
		if r, ok := out.(response.Redirect); ok && r.URL == signinPath {
			return out, err
		}

		if err == nil && h.d.Track != nil && !automated(ctx) {
			s, _ := h.Session(ctx)
			h.track(s, event, nil)
		}

		return out, err
	}
}

// automated reports whether the request is from a browser driven by a
// program (analytics.Automated). Its product events are not sent: a release
// walk that signs up is not a new account of a person.
func automated(ctx context.Context) bool {
	return analytics.Automated(httpx.From(ctx).Header.Get("User-Agent"))
}

// signedUp records that a sign-in created an account: the one event that
// counts new accounts, sent once per person and before their user_signed_in.
// Like that event it is tied to the account's id, never to the address.
func (h *Handlers) signedUp(ctx context.Context, userID uint64, method string) {
	if h.d.Track == nil || automated(ctx) {
		return
	}

	h.d.Track("user_"+strconv.FormatUint(userID, 10), "user_signed_up", map[string]any{"method": method})
}

// signedInAs records a completed sign-in, for analytics and in the audit
// log. The session cookie was only just set, so the session is looked up by
// its token.
func (h *Handlers) signedInAs(ctx *gofr.Context, token, method string) {
	h.did(ctx, usage.SignedIn)

	if h.d.Track == nil && !h.d.Audit.Enabled() {
		return
	}

	s, err := h.Auth.Lookup(ctx, token)
	if err != nil {
		return
	}

	if !automated(ctx) {
		h.track(s, "user_signed_in", map[string]any{"method": method})
	}

	h.d.Audit.Record(ctx, Entry{
		TeamID: s.TeamID, Actor: s.UserID, Action: ActSignin, TargetType: targetUser, TargetID: idText(s.UserID),
		Detail: Detail{Method: method},
	})
}

// page renders a content template. Signed-in pages are never cached, and a
// page answering a POST is 200 rather than GoFr's 201.
func (h *Handlers) page(ctx *gofr.Context, name string, s *Session, data map[string]any, failure error) (any, error) {
	ex := httpx.From(ctx)
	ex.SetHeader("Cache-Control", "no-store")
	ex.SetStatus(http.StatusOK)

	if data == nil {
		data = map[string]any{}
	}

	if s != nil {
		data["Session"], data["CSRF"] = s, s.CSRF
	}

	// Every content template can ask what is live.
	data["Caps"] = h.caps

	// On the way to a website being watched the page's address can hold the
	// sealed address of it, which no Referer carries on.
	if next, _ := data["Next"].(string); strings.Contains(next, "?w=") {
		ex.SetHeader("Referrer-Policy", "strict-origin")
	}

	if failure != nil {
		data["Error"] = h.visible(failure)
		failure = httpx.Error{Code: statusOf(failure), Message: h.visible(failure)}
	}

	out, err := h.d.Renderer.Page(ctx, name, data)
	if err != nil {
		return nil, err
	}

	// GoFr writes a File response with the status of the error beside it.
	return out, failure
}

func statusOf(err error) int {
	var sc interface{ StatusCode() int }
	if errors.As(err, &sc) {
		return sc.StatusCode()
	}

	return http.StatusInternalServerError
}

// visible is the text a visitor may see for an error. Only errors written
// for visitors are shown; anything else is logged and replaced.
func (h *Handlers) visible(err error) string {
	var (
		he httpx.Error
		re Refusal
	)

	switch {
	case errors.As(err, &re):
		return re.Message
	case errors.As(err, &he):
		return he.Message
	}

	h.d.Logger.Errorf("account: %v", err)

	return "Something went wrong on our side. Please try again."
}

func (h *Handlers) message(ctx *gofr.Context, s *Session, title, body string, failure error) (any, error) {
	return h.page(ctx, pageMessage, s, map[string]any{"Title": title, "Body": body}, failure)
}

// signedIn is the guard of every GET under /app. The second value is the
// redirect to answer with when nobody is signed in.
func (h *Handlers) signedIn(ctx *gofr.Context) (*Session, any, error) {
	s, err := h.Session(ctx)
	if errors.Is(err, ErrNoSession) {
		out, _ := redirect(signinPath + nextQuery(httpx.From(ctx)))

		return nil, out, nil
	}

	if err != nil {
		return nil, nil, err
	}

	return s, nil, nil
}

// posted is the guard of every signed-in POST: a session, and the session's
// CSRF token in the form.
func (h *Handlers) posted(ctx *gofr.Context) (*Session, any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return nil, out, err
	}

	// The form was written for the page of a team this request's lookup has
	// just moved the session out of. Carrying it out in the team the session
	// fell back to would do something the visitor never asked for.
	if s.LostSeat != "" {
		out, err := h.message(ctx, s, "You are no longer acting in that team",
			"You are now acting in \""+s.TeamName+"\". Nothing was changed.", Refusal{Message: seatReason(s.LostSeat, s.LostPlan)})

		return nil, out, err
	}

	if !s.CheckCSRF(httpx.From(ctx).Form.Get("csrf")) {
		// The route is kept, never the token that was sent.
		h.d.Audit.Record(ctx, Entry{
			TeamID: s.TeamID, Actor: s.UserID, Action: ActCSRFRefused, Outcome: OutcomeRefused,
			TargetType: targetRoute, TargetID: routeOf(httpx.From(ctx).Path), Detail: Detail{Reason: ReasonCSRF},
		})

		out, err := h.message(ctx, s, "That form has expired",
			"Nothing was changed. Go back to the dashboard and try again.", httpx.Forbidden("That form has expired."))

		return nil, out, err
	}

	return s, nil, nil
}

func pathID(ctx *gofr.Context) (uint64, error) {
	id, err := strconv.ParseUint(ctx.PathParam("id"), 10, 64)
	if err != nil || id == 0 {
		return 0, httpx.NotFound("Not found.")
	}

	return id, nil
}

func (h *Handlers) setSession(ctx *gofr.Context, token string) {
	httpx.From(ctx).SetCookie(&http.Cookie{
		Name: SessionCookie, Value: token, Path: "/", HttpOnly: true, Secure: h.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(SessionTTL / time.Second), Expires: h.d.Now().Add(SessionTTL),
	})
}

func (h *Handlers) clearCookie(ctx *gofr.Context, name, path string) {
	httpx.From(ctx).SetCookie(&http.Cookie{
		Name: name, Value: "", Path: path, HttpOnly: true, Secure: h.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: -1, Expires: time.Unix(0, 0),
	})
}

// ---- sign-in ----

func (h *Handlers) signinData(ctx *gofr.Context, email, next string) map[string]any {
	// NoMail hides the email form: without mail a sign-in link reaches nobody.
	// Next is where the visitor was going, carried through the sign-in.
	data := map[string]any{"Google": h.Auth.GoogleEnabled(), "GitHub": h.Auth.GitHubEnabled(), "Email": email, "NoMail": !h.caps.Mail, "Next": next, "Min": PasswordMin, "Passkeys": h.Auth.PasskeysOn()}

	// On the way to alerts the tab says what the page's heading says.
	if a := h.alertsFor(next); a != nil {
		data["Alerts"], data["Title"] = a, a.Heading
	}

	// On the way to connecting an app it says which, and what the address is
	// for.
	if next == consentPath {
		if a, _, ok := h.appAsked(ctx); ok {
			data["Connect"], data["Title"] = a.Name, "Connect "+a.Name
		}
	}

	if host := h.watchHost(ctx, next); host != "" {
		data["Watch"], data["Title"] = host, "Watch "+host
	}

	if name := h.ownerAsked(next); name != "" {
		data["Owner"], data["Title"] = name, "Show us that "+name+" is yours"
	}

	return data
}

// ownerAsked is the service whose people a visitor is signing in to speak
// for, or "". Only one we know is named: the address is anyone's to write.
func (h *Handlers) ownerAsked(next string) string {
	slug, owner := strings.CutSuffix(strings.TrimPrefix(next, "/status/"), "/owner")
	if h.d.Services == nil || !owner || next != ownerPath(slug) {
		return ""
	}

	_, name, _ := h.d.Services(slug)

	return name
}

// inbox is the website where the mail of an address is read.
type inbox struct{ Name, URL string }

// inboxes are the mail services of an address that anybody can have. Mail of
// any other domain is read we don't know where, and the page offers nothing.
var inboxes = map[string]inbox{
	"gmail.com": {"Gmail", "https://mail.google.com/"}, "googlemail.com": {"Gmail", "https://mail.google.com/"},
	"outlook.com": {"Outlook", "https://outlook.live.com/mail/"}, "hotmail.com": {"Outlook", "https://outlook.live.com/mail/"}, "live.com": {"Outlook", "https://outlook.live.com/mail/"},
	"yahoo.com": {"Yahoo Mail", "https://mail.yahoo.com/"}, "icloud.com": {"iCloud Mail", "https://www.icloud.com/mail/"}, "proton.me": {"Proton Mail", "https://mail.proton.me/"},
}

func inboxOf(email string) *inbox {
	_, domain, _ := strings.Cut(strings.ToLower(strings.TrimSpace(email)), "@")
	if in, ok := inboxes[domain]; ok {
		return &in
	}

	return nil
}

// SigninPage is GET /signin.
func (h *Handlers) SigninPage(ctx *gofr.Context) (any, error) {
	if s, _ := h.Session(ctx); s != nil {
		return redirect(landing(httpx.From(ctx).Query.Get("next")))
	}

	if !h.caps.Live(FeatureSignin) {
		return h.signinSoon(ctx)
	}

	return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", SafeNext(httpx.From(ctx).Query.Get("next"))), nil)
}

// signinSoon is the sign-in page while nobody can sign in: "coming soon" and
// the waitlist form.
func (h *Handlers) signinSoon(ctx *gofr.Context) (any, error) {
	f, _ := FeatureOf(FeatureSignin)

	return h.comingSoon(ctx, f, signinPath, "", nil)
}

// SigninPost is POST /signin with an address alone: it emails a magic link.
func (h *Handlers) SigninPost(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	// Without mail a link would reach nobody: none is made. The page says
	// "coming soon", or offers Google when that is how to sign in here.
	if !h.caps.Mail {
		if !h.caps.Live(FeatureSignin) {
			return h.signinSoon(ctx)
		}

		return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", ""), nil)
	}

	// Nobody is signed in yet, so there is no session CSRF token to check;
	// a cross-site form could only make us email the address it names.
	if !ex.SameOrigin(h.d.BaseURL) {
		h.auditRefusal(ctx, ActSigninRefused, ReasonCrossSite)

		return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", ""), httpx.Forbidden("Please submit the form from this site."))
	}

	email := ex.Form.Get("email")
	next := SafeNext(ex.Form.Get("next"))

	form := h.linkData
	if ex.Form.Get("forgot") != "" {
		form = h.forgotData
	}

	// "Send another email" goes back to the form with the address in it,
	// which travels in the body and never in the page's address.
	if ex.Form.Get("again") != "" {
		return h.page(ctx, pageSignin, nil, form(ctx, cut(strings.TrimSpace(email), 254), next), nil)
	}

	half, err := h.Auth.RequestSignIn(ctx, email, ex.IP, next)
	if err != nil {
		// The address is not kept: whose link it was is the visitor's to say.
		if errors.Is(err, ErrTooMany) {
			h.auditRefusal(ctx, ActSigninRefused, ReasonRateLimit)
		}

		return h.page(ctx, pageSignin, nil, form(ctx, email, next), err)
	}

	return h.sentTo(ctx, email, next, half, false)
}

// sentTo keeps the browser's half of the code and says to look at the mail.
// typed says that a password waits in this browser for the address.
func (h *Handlers) sentTo(ctx *gofr.Context, email, next, half string, typed bool) (any, error) {
	h.setHalf(ctx, half)

	return h.signinSent(ctx, email, next, typed, nil)
}

func (h *Handlers) setHalf(ctx *gofr.Context, half string) {
	httpx.From(ctx).SetCookie(&http.Cookie{
		Name: halfCookie, Value: half, Path: "/", HttpOnly: true, Secure: h.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(MagicLinkTTL / time.Second),
	})
}

func (h *Handlers) signinSent(ctx *gofr.Context, email, next string, typed bool, failure error) (any, error) {
	return h.page(ctx, pageSigninSent, nil, h.sentData(email, next, typed), failure)
}

func (h *Handlers) sentData(email, next string, typed bool) map[string]any {
	data := map[string]any{"Email": cut(strings.TrimSpace(email), 254), "Next": next, "Typed": typed, "Forgot": !typed && toPassword(next)}
	// Another email is asked for on the page that asked for this one.
	again := linkPath

	switch {
	case typed:
		again = signupPath
	case toPassword(next):
		again = forgotPath
	}

	if data["Again"] = again; next != "" {
		data["Again"] = again + "?next=" + url.QueryEscape(next)
	}

	if in := inboxOf(email); in != nil {
		data["Inbox"] = in
	}

	return data
}

// SigninCode is POST /signin/code: the code of the email, typed in the
// browser that asked for it.
func (h *Handlers) SigninCode(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	next, typed := SafeNext(ex.Form.Get("next")), ex.Form.Get("typed") != ""

	if !ex.SameOrigin(h.d.BaseURL) {
		h.auditRefusal(ctx, ActSigninRefused, ReasonCrossSite)

		return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", ""), httpx.Forbidden("Please submit the form from this site."))
	}

	session, err := h.Auth.FinishCode(ctx, ex.Cookie(halfCookie), ex.Form.Get("code"), ex.IP)
	if err != nil {
		if errors.Is(err, ErrTooMany) {
			h.auditRefusal(ctx, ActSigninRefused, ReasonRateLimit)

			again := h.linkData

			switch {
			case typed:
				again = h.signupData
			case toPassword(next):
				again = h.forgotData
			}

			return h.page(ctx, pageSignin, nil, again(ctx, cut(ex.Form.Get("email"), 254), next), httpx.TooMany("That was too many wrong codes. Ask for another email."))
		}

		h.auditSigninFailed(ctx, err, ErrBadCode, ReasonLinkInvalid)

		return h.signinSent(ctx, ex.Form.Get("email"), next, typed, err)
	}

	h.githubProved(ctx, session, ex.Cookie(halfCookie))
	h.clearCookie(ctx, halfCookie, "/")
	h.setProved(ctx, session)
	h.signedInAs(ctx, session, "email_code")

	return redirect(landing(next))
}

// Magic is GET /auth/magic: the link in the email. Opening it signs nobody
// in. Many workplaces' mail systems open every link in a message to check it
// before the person sees it, and a link that signed in on opening would be
// used up by them. So opening only checks the link, keeps its token in a
// short-lived cookie, and sends the browser to a page whose address holds no
// token; pressing "Sign in" there is what uses the link.
func (h *Handlers) Magic(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	token := ex.Query.Get("token")

	if err := h.Auth.CheckMagicLink(ctx, token); err != nil {
		h.auditSigninFailed(ctx, err, ErrLinkInvalid, ReasonLinkInvalid)

		return h.linkFailed(ctx, err)
	}

	ex.SetHeader("Cache-Control", "no-store")
	ex.SetHeader("Referrer-Policy", "no-referrer")
	ex.SetCookie(&http.Cookie{
		Name: linkCookie, Value: token, Path: confirmPath, HttpOnly: true, Secure: h.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(MagicLinkTTL / time.Second),
	})

	query := url.Values{}
	if next := SafeNext(ex.Query.Get("next")); next != "" && next != home {
		query.Set("next", next)
	}

	if ex.Query.Get("pw") != "" {
		query.Set("pw", "1")
	}

	to := confirmPath
	if len(query) != 0 {
		to += "?" + query.Encode()
	}

	return redirect(to)
}

// linkFailed is the page for a sign-in link that did not work. While nobody
// can sign in, the sign-in page has no form to request a new link, so the
// visitor gets the coming-soon page and its waitlist form instead of a dead end.
func (h *Handlers) linkFailed(ctx *gofr.Context, failure error) (any, error) {
	if !h.caps.Live(FeatureSignin) {
		f, _ := FeatureOf(FeatureSignin)

		return h.comingSoon(ctx, f, signinPath, "", ErrLinkClosed)
	}

	// The link carries where the visitor was going; the next one must too.
	data := h.signinData(ctx, "", SafeNext(httpx.From(ctx).Query.Get("next")))
	data["Dead"], data["Title"] = errors.Is(failure, ErrLinkInvalid) || errors.Is(failure, ErrLinkOpenAgain), "Sign in"

	return h.page(ctx, pageSignin, nil, data, failure)
}

// MagicConfirmPage is GET /auth/magic/confirm: one "Sign in" button. In the
// browser that asked for the link the page presses it by itself. In any other
// one the person does: somebody else's link, opened for them, must not sign
// them in to that person's account unseen.
func (h *Handlers) MagicConfirmPage(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if ex.Cookie(linkCookie) == "" {
		return h.linkFailed(ctx, ErrLinkOpenAgain)
	}

	return h.page(ctx, pageSignin, nil, map[string]any{
		"Confirm": true, "Next": SafeNext(ex.Query.Get("next")), "Same": ex.Cookie(halfCookie) != "",
		"Typed": ex.Query.Get("pw") != "",
	}, nil)
}

// MagicConfirm is POST /auth/magic/confirm: it uses the link and signs in.
func (h *Handlers) MagicConfirm(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !ex.SameOrigin(h.d.BaseURL) {
		h.auditRefusal(ctx, ActSigninRefused, ReasonCrossSite)

		return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", ""), httpx.Forbidden("Please submit the form from this site."))
	}

	token := ex.Cookie(linkCookie)
	h.clearCookie(ctx, linkCookie, confirmPath)

	if token == "" {
		return h.linkFailed(ctx, ErrLinkOpenAgain)
	}

	session, err := h.Auth.FinishMagicLinkIn(ctx, token, ex.Cookie(halfCookie))
	if err != nil {
		h.auditSigninFailed(ctx, err, ErrLinkInvalid, ReasonLinkInvalid)

		return h.linkFailed(ctx, err)
	}

	if ex.Cookie(halfCookie) == "" {
		// What was typed in this browser goes to no account that this
		// browser did not ask for.
		h.clearCookie(ctx, watchCookie, "/")
	} else {
		h.clearCookie(ctx, halfCookie, "/")
	}

	h.githubProved(ctx, session, ex.Cookie(halfCookie))
	h.setProved(ctx, session)
	h.signedInAs(ctx, session, "magic_link")

	return redirect(landing(ex.Form.Get("next")))
}

// GoogleStart is GET /auth/google.
func (h *Handlers) GoogleStart(ctx *gofr.Context) (any, error) {
	if !h.Auth.GoogleEnabled() {
		return nil, httpx.NotFound("Google sign-in is not configured")
	}

	to, cookie := h.Auth.GoogleStart()
	h.setAway(ctx, oauthCookie, cookie)

	return redirect(to)
}

// GoogleCallback is GET /auth/google/callback.
func (h *Handlers) GoogleCallback(ctx *gofr.Context) (any, error) {
	if !h.Auth.GoogleEnabled() {
		return nil, httpx.NotFound("Google sign-in is not configured")
	}

	ex := httpx.From(ctx)
	cookie := ex.Cookie(oauthCookie)
	next, _ := url.QueryUnescape(ex.Cookie(nextCookie))
	next = SafeNext(next)

	// The state is single use whatever happens next.
	h.clearCookie(ctx, oauthCookie, "/auth")
	h.clearCookie(ctx, nextCookie, "/auth")

	token, err := h.Auth.GoogleFinish(ctx, ex.Query.Get("code"), ex.Query.Get("state"), cookie)
	if err != nil {
		h.auditSigninFailed(ctx, err, ErrGoogle, ReasonGoogle)

		return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", next), err)
	}

	h.setProved(ctx, token)
	h.signedInAs(ctx, token, "google")

	return redirect(landing(next))
}

// Signout is POST /signout.
func (h *Handlers) Signout(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	err = h.Auth.SignOut(ctx, s)
	h.audit(ctx, s, ActSignout, targetUser, s.UserID, "", err)

	if err != nil {
		return nil, err
	}

	h.clearCookie(ctx, SessionCookie, "/")

	return redirect("/")
}

// ---- dashboard ----

// notices are the messages a redirect can ask the dashboard to show. The
// query carries a code, never text, so a link cannot put words on the page.
var notices = map[string]string{
	"alert_added":          "Alert added.",
	"alerts_added":         "Alerts added.",
	"alert_deleted":        "Alert removed.",
	"channel_added":        "Channel added.",
	"channel_connected":    "Connected. We sent a test there.",
	"channel_untested":     "Channel added, but the test did not arrive. The list says why. Press “Send test” to try again.",
	"channel_deleted":      "Channel removed.",
	"alert_changed":        "Alert changed.",
	"channel_changed":      "Channel renamed.",
	"alert_paused":         "Alert paused. Nothing is sent until you resume it.",
	"alert_resumed":        "Alert resumed.",
	"channel_paused":       "Channel paused. Nothing is sent there until you resume it.",
	"channel_resumed":      "Channel resumed. Alerts go there again.",
	"channel_resumed_down": "Channel resumed. A website of yours is not answering now, which this channel is not told of again: see My services.",
	"claimed":              "This account is yours now. The agent stays connected: see My services.",
	"claimed_alone":        "This account is yours now. The agent is no longer connected.",
	"claimed_2":            "That account is yours now, beside the one you use. The agent stays connected to it. Switch here to see it.",
	"claimed_alone_2":      "That account is yours now, beside the one you use. The agent is no longer connected. Switch here to see it.",
	"team_ended":           "Removed. This is your account now.",
	"channel_back":         "Channel put back. Alerts go there again.",
	"alert_resent":         "Sent. Look in your channel.",
	"alert_daily":          "It will be in your next daily email.",
	"mail_tested":          "Sent. Look in your inbox, and in spam if it is not there.",
	"guide_services":       "Alert on. You hear from us when something changes.",
	"channel_tested":       "Sent. Look in your channel.",
	"key_made":             "That key was already made, and it is not shown again. If you did not copy it, revoke it and create another.",
	"key_revoked":          "API key revoked.",
	"probe_added":          "Check added. The first result appears within a few minutes.",
	"probe_deleted":        "Check removed.",
	"service_added":        "We are watching it. You hear from us when it stops answering, and again when it is back.",
	"service_known":        "You were watching this one already.",
	"service_uses":         "Saved. The next alert says what these report at that moment.",
	"service_saved":        "Saved.",
	"service_paused":       "Paused. Its checks have stopped.",
	"service_resumed":      "Resumed. We are checking it now.",
	"service_removed":      "Service removed.",
	"app_disconnected":     "Disconnected. That app can no longer see or change anything here. What it set up is still there: see Alerts and Channels.",
	"services_paused":      "Paused. Their checks have stopped.",
	"services_resumed":     "Resumed. We are checking them now.",
	"services_removed":     "Services removed.",
	"services_channels":    "Channels set.",
	"domain_proved":        "Thank you. We found the record.",
	"invited":              "Added to the team. We emailed them to let them know.",
	"invited_nomail":       "Added to the team. We did not email them, so please tell them to sign in with that address.",
	"switched":             "Team switched.",
	"removed":              "Removed from the team. They keep their own team and anything in it.",
	"left":                 "You left that team. You are now working in your own.",
	"billing_ok":           "Thank you. Your plan updates as soon as the payment is confirmed.",
	"billing_cancel":       "Checkout was cancelled. Nothing was charged.",
	"github_removed":       "GitHub removed. It no longer signs in to this account, and your other browsers were signed out.",
	"github_added":         "GitHub linked. It now signs in to this account.",
	"github_taken":         "Not linked: that GitHub account signs in to another account here.",
	"github_failed":        "GitHub was not linked. Please try again.",
	"password_set":         "Your password is set. Every other browser was signed out.",
	"weekly_on":            "The weekly email is on.",
	"weekly_off":           "The weekly email is off.",
	"zone_saved":           "Time zone saved.",
	"link_sent":            "Link sent. Until you open it and confirm, alerts keep going to the old address.",
	"link_cancelled":       "Cancelled. The link we sent no longer works.",
	"alert_reset":          "Your email alerts go to your sign-in address again.",
	"waitlist_joined":      "You’re on the list. We’ll email you when it’s ready.",
}

type alertView struct {
	ID       uint64
	Service  string
	Category catalog.Category
	Mark     string // "" for a website
	Slug     string // the name of its logo, "" for a website
	Kind     string
	// MinSeverity says which problems alert: "Any problem".
	MinSeverity string
	// To says where it goes, and Nowhere that no channel it was to go to is
	// left.
	To      string
	Nowhere bool
	// NoMajor is ServiceRef's, and Never marks an alert for major outages only
	// about such a service: it is never sent.
	NoMajor, Never bool
	// AllOut is ServiceRef's, and Rare marks an alert for major outages only
	// about such a service.
	AllOut, Rare bool
	// Status is the service's official status now; nil when not read.
	Status *status.Status
	// Quiet marks an alert the plan keeps but does not send, Paused one that
	// somebody stopped.
	Quiet, Paused bool
	// Terms is what the search looks in.
	Terms string
}

// searchTerms are a service's names, lower-cased, for a search to look in.
// The bar keeps a match from running over two names.
func searchTerms(name string, other []string) string {
	return strings.ToLower(strings.Join(append([]string{name}, other...), "|"))
}

// revokedShown is how many revoked keys the API keys page lists.
const revokedShown = 10

// pickView is one service in the alert picker. Added marks one that already
// has a status alert.
type pickView struct {
	Terms      string
	Slug, Name string
	Mark       string
	Category   catalog.Category
	Status     *status.Status
	Added      bool
	Drift      bool // drift checks run on it
	Picked     bool // named in the link that led here ("Alert me about X")
}

type channelView struct {
	ID     uint64
	Kind   string
	Name   string // what the channel is: Slack, Google Chat, ...
	Called string // what the team calls it, "" when it has no name
	Target string
	// Last says how the latest alert or test to the channel went, LastAt
	// when, Pill colours it, and LastError says why it failed.
	Last      string
	LastAt    string
	Pill      string
	LastError string
	Left      bool // to someone who left the team: nothing is sent
	Paused    bool
	Delivered bool // something has arrived there, at any time
}

// leftTeam is why an alert is not sent to a former member's address.
const leftTeam = "This person left the team. Remove the channel if you no longer need it."

// lastDelivery words a channel's latest delivery for the channel list: how it
// went, its time in the reader's zone, and why when it did not go out.
func lastDelivery(s *Session, c store.AlertChannel) channelView {
	v := channelView{LastError: undelivered(c.LastError), Pill: "pill-nodata"}
	if !c.LastAt.IsZero() {
		v.LastAt = s.When(c.LastAt)
	}

	if c.Left {
		v.Left, v.LastAt = true, ""
		v.Last, v.Pill, v.LastError = "Not sent", "pill-degraded", leftTeam

		return v
	}

	if !c.Enabled {
		v.Paused, v.LastAt, v.LastError = true, "", ""
		v.Last = "Paused"

		return v
	}

	switch c.LastStatus {
	case "":
		v.Last, v.LastAt = "Nothing sent yet", ""
	case store.DeliverySent, store.DeliveryDigested:
		v.Last, v.Pill = "Delivered", "pill-ok"
	case store.DeliveryFailed:
		v.Last, v.Pill = "Failed", "pill-major"
	case store.DeliveryCapped:
		v.Last, v.Pill, v.LastError = "Not sent", "pill-degraded", "The day’s email limit was reached."
		if c.LastError == store.CappedKept {
			v.LastError = keptEmails
		}

		if c.LastError == store.CappedPaid {
			v.LastError = paidEmails + " " + otherWays
		}
	case store.DeliveryPaused:
		v.Last, v.Pill = "Not sent", "pill-degraded"
	case store.DeliveryLeft:
		// They are back in the team: the next alert goes out.
		v.Last, v.Pill = "Not sent", "pill-degraded"
	case store.DeliveryDigest:
		v.Last, v.LastAt = "Waiting for the daily email", ""
	default:
		v.Last, v.LastAt = "Sending", ""
	}

	return v
}

type probeView struct {
	ID      uint64
	Name    string
	Kind    string
	Target  string
	Every   string
	Pill    string // pill-* class
	Status  string
	TTFT    string
	Checked string
	// Reported marks a check the customer runs; Setup is what they copy.
	Reported bool
	Setup    *setup
	// Official is the provider's own status, shown beside the check, when
	// the check names a provider whose status page we read.
	Official    *status.Status
	OfficialFor string
	OfficialURL string
}

type keyView struct {
	ID       uint64
	Name     string
	Prefix   string
	Created  string
	LastUsed string
	Revoked  bool
}

// memberView is one row of the Team section. Over marks a member whose seat
// is beyond what the plan includes.
type memberView struct {
	ID    uint64
	Email string
	Role  string
	Over  bool
	// Self marks the visitor's own row, which carries "Leave" rather than
	// the owner's "Remove".
	Self bool
}

type upgradeView struct {
	Card  Card
	Links []linkView
	// Rupees: a provider charges in rupees (Razorpay).
	Rupees bool
}

type linkView struct {
	Label string
	URL   string
	// Year marks the link that pays for a year; Rupees one that pays in
	// rupees.
	Year, Rupees bool
}

// reveal is a secret shown exactly once, straight after it was created.
type reveal struct {
	Label string
	Value string
	// Next is the page of the step after copying it, where there is one.
	Next string
}

func (h *Handlers) serviceNames() (map[uint32]string, []ServiceRef) {
	names := map[uint32]string{}

	var list []ServiceRef
	if h.d.ServiceList != nil {
		list = h.d.ServiceList()
	}

	for _, s := range list {
		names[s.ID] = s.Name
	}

	return names, list
}

func probeStatus(t store.PrivateTarget) (pill, label string) {
	if t.LastClass < 0 {
		return "pill-nodata", "Not checked yet"
	}

	c := probe.ErrClass(t.LastClass)

	switch {
	case c == probe.OK:
		return "pill-ok", "Operational"
	case c.Ours():
		// The endpoint answered; it is the key that was refused or limited.
		return "pill-degraded", callWords(c)
	}

	return "pill-major", callWords(c)
}

// callWords are the words for a call of theirs that did not work.
func callWords(c probe.ErrClass) string {
	switch c.String() {
	case "auth_error":
		return "Key refused"
	case "rate_limited":
		return "Over your rate limit"
	case "server_error":
		return "Provider error"
	case "timeout":
		return "No answer in time"
	case "network":
		return "Could not connect"
	case "bad_response":
		return "Unexpected answer"
	case "inconclusive":
		return "Could not tell"
	}

	return capital(strings.ReplaceAll(c.String(), "_", " "))
}

// count words a limit that may have no ceiling: "10,000", "unlimited".
func count(n int) string {
	if n == Unlimited {
		return "unlimited"
	}

	return grouped(n)
}

// dashboard renders /app. extra adds to the page data; failure, when set,
// is shown on the page and decides the status code.
func (h *Handlers) dashboard(ctx *gofr.Context, s *Session, extra map[string]any, failure error) (any, error) {
	lim := LimitsFor(s.Plan)
	names, services := h.serviceNames()

	at := httpx.From(ctx).Path
	if from, ok := extra["At"].(string); ok {
		at = from // a form of the card in the corner, which is on every page
	}

	sec := h.sectionOf(at)
	used := h.Keys.Usage(s.TeamID)

	data := map[string]any{
		"Section":       sec.Key,
		"Title":         sec.Title,
		"Tab":           settingsTab(httpx.From(ctx).Path, httpx.From(ctx).Query.Get("tab")),
		"PlanName":      Name(s.Plan),
		"Owner":         s.Owner(),
		"Admin":         h.IsAdmin(s),
		"Notice":        noticeOf(httpx.From(ctx).Query),
		"Services":      services,
		"Severities":    severities(status.NoData),
		"CanDrift":      lim.DriftAlerts,
		"AlertLimit":    quantity(lim.MaxAlertServices, "service", "services"),
		"ProbeLimit":    quantity(lim.PrivateProbes, "check", "checks"),
		"ProProbes":     quantity(LimitsFor(Pro).PrivateProbes, "check", "checks"),
		"SeatLimit":     quantity(lim.Seats, "seat", "seats"),
		"HasProbes":     lim.PrivateProbes != 0,
		"HasKeys":       CanCreateAPIKey(s.Plan) == nil,
		"HasSLA":        lim.SLAReports,
		"HasSeats":      lim.Seats != 1,
		"CanStore":      h.d.Cipher.Enabled(),
		"NoKey":         NoKeyMessage,
		"ProbeKinds":    h.Probes.Kinds(),
		"CheckServices": h.checkServices(),
		"ReportURL":     strings.TrimRight(h.d.BaseURL, "/") + ReportPath,
		"BaseURL":       strings.TrimRight(h.d.BaseURL, "/"),
		"HasAlerts":     h.d.Alerts != nil,
		"APIUsed":       grouped(int(used)),
		"APIPct":        apiPct(used, lim.APICallsPerMonth),
		"APIQuota":      count(lim.APICallsPerMonth),
		"ChannelKind":   channelKinds(s.Plan),
		"AddSlack":      h.approval(ChannelSlack) != nil,
		"AddDiscord":    h.approval(ChannelDiscord) != nil,
		"InstantEmail":  InstantEmail(s.Plan),
		"Once":          httpx.Token(16),
	}

	// The waitlists this person is on, for the sections that offer one.
	data["OnList"] = map[string]bool{}
	if h.Waitlist != nil && (sec.Key == "checks" || sec.Key == servicesSection.Key || sec.Key == "keys" || sec.Key == "billing") {
		data["OnList"] = h.Waitlist.OnList(ctx, s.Email, FeatureProbes, FeatureAPI, FeaturePlanPro)
	}

	// A section that fails to load must not take the page down with it; the
	// first such error is shown instead.
	note := func(err error) {
		if err != nil && failure == nil {
			failure = err
		}
	}

	var rules []store.AlertRule

	if h.d.Alerts != nil {
		var err error

		rules, err = h.d.Alerts.Rules(ctx, s.TeamID)
		note(err)

		chans, err := h.d.Alerts.Channels(ctx, s.TeamID)
		note(err)

		quiet, sent := quietRules(s.Plan, rules)
		alerts := h.alertViews(rules, chans, quiet, names, services)
		covered, statusRule := map[uint32]bool{}, map[uint32]bool{}
		troubled, unread := 0, 0

		for _, r := range rules {
			// One that is paused is in the list, and in no count.
			if !r.Enabled {
				continue
			}

			if sent[r.ServiceID] && !covered[r.ServiceID] {
				if st, ok := h.shownNow(r.ServiceID); !ok || st == status.NoData {
					unread++
				} else if st.Bad() {
					troubled++
				}
			}

			covered[r.ServiceID] = true
			statusRule[r.ServiceID] = statusRule[r.ServiceID] || r.Kind == store.RuleStatus
		}

		data["Alerts"] = alerts

		// Said wherever an alert is added on a plan whose email waits.
		if !InstantEmail(s.Plan) {
			data["EmailNote"] = "On " + Name(s.Plan) + ", email comes once a day. Slack, Discord, Google Chat and webhooks hear at once."
		}
		// A drift alert that is not sent needs Pro, whatever the number of
		// services, so it is counted apart from the plan's service limit.
		drift := 0

		for _, r := range rules {
			if quiet[r.ID] && r.Kind == store.RuleDrift {
				drift++
			}
		}

		data["Watched"], data["Troubled"], data["Quiet"], data["QuietDrift"] = len(sent), troubled, len(quiet)-drift, drift
		// A service with no status is in no count of problems.
		data["Read"], data["Unread"] = len(sent)-unread, unread
		data["Now"] = watchNow(slices.DeleteFunc(slices.Clone(alerts), func(a alertView) bool { return a.Paused }))

		// The Free plan's limit, as the picker and the overview show it.
		if lim.MaxAlertServices != Unlimited {
			room := max(lim.MaxAlertServices-len(covered), 0)
			data["Limit"], data["Room"] = lim.MaxAlertServices, room
			data["LimitPct"] = min(100, len(sent)*100/max(lim.MaxAlertServices, 1))
		}

		// The picker lists the services with no status alert yet; the ones
		// that have one fold into a single "Already alerting" line.
		// After a refused add, what was ticked stays ticked.
		picked := map[string]bool{}
		for _, slug := range httpx.From(ctx).Query["service"] {
			picked[slug] = true
		}

		if extra["PickOpen"] == true {
			for _, slug := range httpx.From(ctx).Form["service"] {
				picked[slug] = true
			}
		}

		picks := make([]pickView, 0, len(services))
		var already []string
		anyDrift := false

		for _, ref := range services {
			if statusRule[ref.ID] {
				already = append(already, ref.Name)

				continue
			}

			// Nothing gives it a status, so an alert would never be sent.
			if h.unwatched(ref.Slug) {
				continue
			}

			v := pickView{Slug: ref.Slug, Name: ref.Name, Mark: ref.Mark, Category: ref.Category, Drift: ref.Drift,
				Terms:  searchTerms(ref.Name, ref.Aliases),
				Picked: picked[ref.Slug]}
			if st, ok := h.shownNow(ref.ID); ok {
				v.Status = &st
			}

			// "Alert me about X" opens the picker with X ticked.
			if v.Picked && sec.Key == "alerts" {
				data["PickOpen"] = true
			}

			anyDrift = anyDrift || ref.Drift
			picks = append(picks, v)
		}

		data["Picks"], data["Already"] = picks, already
		data["PickCats"] = presentCategories(picks, func(p pickView) catalog.Category { return p.Category })
		data["DriftBox"] = anyDrift && lim.DriftAlerts && h.driftScored()

		views := make([]channelView, 0, len(chans))
		for _, c := range chans {
			v := lastDelivery(s, c)
			v.Delivered = c.Delivered
			v.ID, v.Kind, v.Name, v.Called, v.Target = c.ID, c.Kind, ChannelLabel(c.Kind, c.Target), c.Name, c.Target
			views = append(views, v)
		}

		data["Channels"] = views
		data["CanTest"] = h.channelTest != nil
		delivery := alertDelivery(s, chans, len(rules) > 0)

		// Where each alert goes is worth a column once it can differ.
		some := slices.ContainsFunc(rules, func(r store.AlertRule) bool { return r.Channels != nil })
		data["ShowTo"] = some || len(chans) > 1

		if some && len(reached(chans)) > 0 {
			delivery += " Some alerts go only to the channels you chose for them."
		}

		data["Delivery"] = delivery

		h.alertPanels(ctx, s, sec.Key, data, extra, alerts, rules, chans, note)

		data["NoMajor"] = pickedNames(alerts, func(a alertView) bool { return a.NoMajor })
		data["AllOut"] = pickedNames(alerts, func(a alertView) bool { return a.AllOut })

		list := listAlerts(alerts, alertQueryOf(httpx.From(ctx).Query), sec.Key == "overview")
		data["List"] = list
	}

	targets, err := h.Probes.List(ctx, s.TeamID)
	note(err)

	probes := make([]probeView, 0, len(targets))

	for _, t := range targets {
		v := probeView{
			ID: t.ID, Name: t.Name, Kind: t.Kind, Target: t.Model,
			Every: (time.Duration(t.EveryS) * time.Second).String(), Checked: "never",
		}

		if v.Target == "" {
			v.Target = t.BaseURL
		}

		v.Pill, v.Status = probeStatus(t)

		if t.LastTTFTMS >= 0 {
			v.TTFT = strconv.Itoa(t.LastTTFTMS) + " ms"
			if !t.Reported {
				v.TTFT += " to first token"
			}
		}

		if !t.LastCheckedAt.IsZero() {
			v.Checked = s.When(t.LastCheckedAt)
		}

		if t.Reported {
			v.Reported, v.Every = true, "when you run it"

			if st, ok := setupFor(h.d.BaseURL, t.Name, t.Kind, t.BaseURL, t.Model); ok {
				v.Setup = &st
			}
		}

		h.official(&v, t.ServiceID)

		probes = append(probes, v)
	}

	data["Probes"] = probes
	data["ProbeMax"] = lim.PrivateProbes
	data["Failing"] = failing(probes)

	keys, err := h.Keys.List(ctx, s.TeamID)
	note(err)

	// Active keys first. The revoked ones are never deleted and have no limit,
	// so the page shows the newest few and says how many more there are.
	sort.SliceStable(keys, func(i, j int) bool { return keys[i].RevokedAt.IsZero() && !keys[j].RevokedAt.IsZero() })

	keyViews := make([]keyView, 0, len(keys))
	revoked := 0

	for _, k := range keys {
		if !k.RevokedAt.IsZero() {
			if revoked++; revoked > revokedShown {
				continue
			}
		}

		used := "Never"
		if !k.LastUsedAt.IsZero() {
			used = s.Day(k.LastUsedAt)
		}

		if k.RevokedAt.IsZero() {
			data["LiveKeys"] = true
		}

		keyViews = append(keyViews, keyView{
			ID: k.ID, Name: k.Name, Prefix: k.Prefix, Created: s.Day(k.CreatedAt), LastUsed: used,
			Revoked: !k.RevokedAt.IsZero(),
		})
	}

	data["Keys"] = keyViews
	data["KeysMore"] = max(revoked-revokedShown, 0)

	members, err := h.d.Store.Members(ctx, s.TeamID)
	note(err)

	rows, over := make([]memberView, 0, len(members)), 0

	for _, m := range members {
		v := memberView{ID: m.UserID, Email: m.Email, Role: m.Role, Self: m.UserID == s.UserID,
			Over: !SeatActive(s.Plan, m.Role, m.Seat)}
		if v.Over {
			over++
		}

		rows = append(rows, v)
	}

	data["Members"] = rows

	switch over {
	case 0:
	case 1:
		data["OverSeats"] = "1 member is"
	default:
		data["OverSeats"] = strconv.Itoa(over) + " members are"
	}

	// The switcher is for someone with a choice: one team, no switcher.
	teams, err := h.Auth.Teams(ctx, s)
	note(err)

	if len(teams) > 1 {
		data["Teams"] = teams
	}

	// An account that an agent opened can be undone after a person took it over.
	canEnd := false

	if s.Owner() && sec.Key == "settings" {
		ms, err := h.d.Store.Memberships(ctx, s.UserID)
		note(err)

		_, canEnd = taken(s, ms)
		data["CanEnd"] = canEnd
	}

	// Free and Pro have one seat: no Team tab and no talk of a team, unless
	// the visitor already shares a team (one bought on Team, or members kept
	// after a downgrade), or can remove the account.
	showTeam := lim.Seats != 1 || len(teams) > 1 || len(rows) > 1 || canEnd
	data["ShowTeam"] = showTeam

	if !showTeam && data["Tab"] == "team" {
		data["Tab"] = "profile"
	}

	if lim.SLAReports && h.d.SLA != nil {
		data["SLA"] = h.d.SLA(ctx, s)
	}

	if sec.Key == "settings" && data["Tab"] == "profile" {
		h.profileData(ctx, s, data, note)
	}

	if sec.Key == "history" {
		h.history(ctx, s, data, note)
	}

	h.billingData(ctx, s, data, note)
	h.activity(ctx, s, data, note)
	h.servicesData(ctx, s, sec, data, note)
	h.ownOverview(ctx, s, sec, data, note)
	h.guide(ctx, s, sec, data, rules, note)

	// The weekly email: its switch, and the one offer of it.
	if h.caps.Live(FeatureWeeklyEmail) && (sec.Key == "overview" || sec.Key == "alerts" || sec.Key == "settings") {
		weekly, err := h.Newsletter.For(ctx, s)
		note(err)

		if err == nil {
			data["Weekly"], data["WeeklyPath"], data["WeeklyDay"] = weekly, sec.Path+"/weekly", h.d.WeeklyAt.Day.String()
		}
	}

	for k, v := range extra {
		data[k] = v
	}

	return h.page(ctx, pageDashboard, s, data, failure)
}

// apiPct is how much of a month's API calls are used, 0 to 100.
func apiPct[N int64 | uint64 | int](used N, quota int) int {
	if quota <= 0 {
		return 0
	}

	return min(100, int(used)*100/quota)
}

// settingsTab is the tab of the Settings page a query asks for: profile,
// team or activity. The team's own forms are answered on the Team tab.
func settingsTab(path, q string) string {
	switch {
	case q == "team", q == "activity":
		return q
	case strings.HasPrefix(path, "/app/team"):
		return "team"
	}

	return "profile"
}

// tabQuery starts the query of the page a form is answered on: the team's
// forms go back to the Team tab of Settings.
func tabQuery(path string) string {
	if strings.HasPrefix(path, "/app/team") {
		return "?tab=team&"
	}

	return "?"
}

func channelKinds(p Plan) []string {
	var out []string

	for _, k := range ChannelKinds {
		if CanUseChannel(p, k) == nil {
			out = append(out, k)
		}
	}

	return out
}

// cards are the plans offered, with what works for somebody with caps. The
// lines are the pricing card's, and drift alerts only once there is a score
// to alert on.
func (h *Handlers) cards(s *Session, caps Capabilities) []Card {
	var out []Card

	for _, c := range Catalogue() {
		// A team on a plan that is not on sale still sees its own.
		if !Offered(c.Plan) && (s == nil || c.Plan != s.Plan) {
			continue
		}

		if !h.driftScored() {
			c.Features = WithoutDriftAlerts(c.Features)
		}

		if h.d.HistorySince != nil {
			c.Features = WithHistorySince(c.Features, h.d.HistorySince(), h.d.Now())
		}

		c.Features = caps.FeaturesOf(c)
		out = append(out, c)
	}

	return out
}

func (h *Handlers) billingData(ctx *gofr.Context, s *Session, data map[string]any, note func(error)) {
	free, err := h.FreePros.view(ctx, s, h.caps)
	note(err)

	// The plans offered, as cards: the Billing page compares them.
	caps := h.caps
	if s.Plan != Free || free != nil && !free.Over {
		caps = caps.Given()
	}

	// What Pro costs now, for somebody who came through an offer's link too.
	code := cleanOfferCode(httpx.From(ctx).Query.Get("offer"))
	quote := h.Offers.Quote(ctx, code)

	testing := h.IsAdmin(s) && s.Owner() && h.Billing.DodoTesting()
	if testing {
		quote = h.Offers.TestQuote(ctx, code)
	}

	if !quote.Known {
		code = ""
	}

	cards := h.cards(s, caps)
	for i := range cards {
		cards[i] = quote.Put(cards[i])
	}

	data["FreePro"] = free
	data["CancelWords"] = CancelWords

	data["Cards"] = cards
	// The prices open on the monthly one, unless the link names the year.
	data["Yearly"] = httpx.From(ctx).Query.Get("period") == "year"
	data["Pro"] = s.Plan != Free
	data["BillingOn"] = h.Billing.Configured()
	data["Trial"] = Trial()
	// No paid plan can be bought on this instance: the section says "coming
	// soon" and points at the waitlist instead of at a provider.
	data["PlansSoon"] = !h.caps.Live(FeaturePlanPro) && !h.caps.Live(FeaturePlanTeam)

	sub, ok, err := h.Billing.Subscription(ctx, s.TeamID)
	note(err)

	if ok {
		if s.Owner() {
			sub = h.Billing.confirmCancel(ctx, sub)
		}

		data["Subscription"] = viewSubscription(s, sub)
		data["Manage"] = s.Owner() && h.Billing.ManagesSubscription(sub)

		pays, err := h.Offers.pays(ctx, sub)
		note(err)

		paid := paying(sub.Status) && ParsePlan(sub.Plan) == Pro
		if paid && Raised() {
			// What they pay was noted at their checkout, or is read now.
			if pays == "" && sub.Provider == Dodo {
				h.Billing.readPrice(ctx, sub.ExternalID)
				pays, err = h.Offers.pays(ctx, sub)
				note(err)
			}

			data["ForNew"] = true
		} else if paid && quote.Month.Offer != nil {
			data["ForNew"] = true
		}

		data["Pays"] = pays
	}

	// Dodo's test mode is for operators: they see a card that opens a
	// test checkout, under a bar that says no money moves. Everyone else
	// sees what the plans' state says.
	if testing {
		data["TestMode"] = true

		if !ok || !h.Billing.OnHold(sub) {
			data["TestUpgrades"] = h.testUpgrades(s, quote, code)
		}
	}

	// The free trial is named on a plan that can be bought, as on /pricing,
	// and to an operator who can try the checkout.
	trials := map[Plan]bool{}
	for _, c := range cards {
		// A trial of a plan below the team's own is not one to offer.
		trials[c.Plan] = (h.caps.Live(PlanFeature(c.Plan)) || data["TestMode"] == true) &&
			slices.Index(Plans, c.Plan) > slices.Index(Plans, ParsePlan(string(s.Plan)))
	}

	data["Trials"] = trials

	// While a subscription is on hold there is nothing to buy: it comes back.
	if !h.Billing.Configured() || !s.Owner() || (ok && h.Billing.OnHold(sub)) {
		return
	}

	var ups []upgradeView

	// Pro that is free and ends soon can be bought, to keep it.
	from := s.Plan
	if free != nil && free.Soon {
		from = Free
	}

	for _, card := range Upgrades(from) {
		card = quote.Put(card)
		u := upgradeView{Card: card}

		for _, p := range h.Billing.Providers() {
			if !h.Billing.Offers(p, card.Plan) {
				continue
			}

			label := "Pay " + card.PriceUSD + " by card"
			if p == Razorpay {
				label, u.Rupees = "Pay in rupees (India)", true
			}

			u.Links = append(u.Links, linkView{Label: label, URL: checkoutPath(card.Plan, p, false, quote, code), Rupees: p == Razorpay})

			if p != Razorpay && h.Billing.OffersYearly(p, card.Plan) {
				u.Links = append(u.Links, linkView{Label: "Pay " + card.PerYear + " a year", URL: checkoutPath(card.Plan, p, true, quote, code), Year: true})
			}
		}

		if len(u.Links) > 0 {
			ups = append(ups, u)
		}
	}

	data["Upgrades"] = ups
}

// testUpgrades is the operator's test-mode card: each plan above the team's
// that Dodo's test mode sells, with a test checkout by the month and, where
// it is sold so, by the year.
func (h *Handlers) testUpgrades(s *Session, quote Quote, code string) []upgradeView {
	var ups []upgradeView

	for _, card := range Upgrades(s.Plan) {
		monthly, yearly := h.Billing.TestOffers(card.Plan)
		if !monthly {
			continue
		}

		card = quote.Put(card)
		u := upgradeView{Card: card}

		u.Links = append(u.Links, linkView{Label: "Test: " + card.PriceUSD + " a month", URL: checkoutPath(card.Plan, Dodo, false, quote, code)})
		if yearly {
			u.Links = append(u.Links, linkView{Label: "Test: " + card.PerYear + " a year", URL: checkoutPath(card.Plan, Dodo, true, quote, code), Year: true})
		}

		ups = append(ups, u)
	}

	return ups
}

// Dashboard is GET /app.
func (h *Handlers) Dashboard(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	req := httpx.From(ctx)
	if to := billingReturn(req.Path, req.Query); to != "" {
		return redirect(to)
	}

	return h.dashboard(ctx, s, nil, nil)
}

// billingReturn is the plain address of Billing when it was opened with more
// than the page reads, or "" when there is nothing to leave out.
func billingReturn(path string, q url.Values) string {
	if path != BillingPath {
		return ""
	}

	kept, more := url.Values{}, false

	for k, vs := range q {
		v := q.Get(k)

		switch k {
		case "msg", "period", "offer", "ours", "guide":
			if v != "" {
				kept.Set(k, v)
			}
		default:
			more = more || strings.Join(vs, "") != ""
		}
	}

	switch {
	case !more:
		return ""
	case len(kept) == 0:
		return BillingPath
	}

	return BillingPath + "?" + kept.Encode()
}

// done ends a POST: back to the page of the dashboard the form is on, with a
// notice, or that page re-rendered with the error.
func (h *Handlers) done(ctx *gofr.Context, s *Session, notice string, err error) (any, error) {
	if err != nil {
		return h.dashboard(ctx, s, nil, err)
	}

	path := httpx.From(ctx).Path

	// The alerts page keeps its search, filters and page, and the history its
	// own: every form on them posts to an address that carries them.
	keep := ""

	switch h.sectionOf(path).Key {
	case "alerts":
		keep = alertQueryOf(httpx.From(ctx).Query).encode()
	case "history":
		keep = sentQueryOf(httpx.From(ctx).Query).encode()
	}

	if keep != "" {
		keep += "&"
	}

	if notice == "" {
		return redirect(h.sectionOf(path).Path + tabQuery(path) + strings.TrimSuffix(keep, "&"))
	}

	return redirect(h.sectionOf(path).Path + tabQuery(path) + keep + "msg=" + notice)
}

// ---- alerts and channels ----

var errNoAlerts = httpx.NotFound("Alerts are not available.")

// AlertAdd is POST /app/alerts. The form can pick several services at once.
func (h *Handlers) AlertAdd(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	form := httpx.From(ctx).Form
	pick := AlertPick{Services: form["service"], Kind: form.Get("kind"), MinSeverity: status.Parse(form.Get("min_severity")),
		Drift: form.Get("drift") != "", Channels: channelsOf(form)}

	// "Only serious problems" makes it partial outages and worse.
	if form.Get("serious") != "" {
		pick.MinSeverity = status.Partial
	}

	n, err := h.AddAlerts(ctx, s, pick)
	if err != nil && !errors.Is(err, errNoAlerts) {
		// The drawer stays open with the picks and the reason in it.
		return h.dashboard(ctx, s, map[string]any{
			"PickOpen": true, "PickSerious": form.Get("serious") != "", "PickDrift": form.Get("drift") != "",
		}, err)
	}

	notice := "alert_added"
	if n > 1 {
		notice = "alerts_added"
	}

	return h.done(ctx, s, notice, err)
}

// driftScored reports whether a model has a drift score to alert on.
func (h *Handlers) driftScored() bool { return h.d.DriftScored != nil && h.d.DriftScored() }

// unwatched reports whether nothing gives a service a status.
func (h *Handlers) unwatched(slug string) bool { return h.d.Unwatched != nil && h.d.Unwatched(slug) }

// addDrift adds a drift alert for each of the services that drift checks
// run on and that has none yet.
func (h *Handlers) addDrift(ctx context.Context, s *Session, ids []uint32, sev status.Status, channels []uint64) error {
	checked := map[uint32]bool{}

	if h.d.ServiceList != nil {
		for _, ref := range h.d.ServiceList() {
			checked[ref.ID] = ref.Drift
		}
	}

	var drifting []uint32

	for _, id := range ids {
		if checked[id] {
			drifting = append(drifting, id)
		}
	}

	if len(drifting) == 0 {
		return nil
	}

	_, err := h.addBatch(ctx, s, drifting, store.RuleDrift, sev, channels)

	return err
}

// addRules adds an alert of one kind for each service picked.
func (h *Handlers) addRules(ctx context.Context, s *Session, ids []uint32, kind string, sev status.Status, channels []uint64) (int, error) {
	// One service is added as it always was: a second alert of the same
	// kind is refused. From a pick of several, a service that already has
	// that alert is left as it is.
	if len(ids) == 1 {
		return 1, h.addAlert(ctx, s, ids[0], kind, sev, channels)
	}

	return h.addBatch(ctx, s, ids, kind, sev, channels)
}

// addBatch adds the alerts of a pick in one write, and says how many it
// added. The rules and channels are read a fixed number of times, however
// many services were picked.
func (h *Handlers) addBatch(ctx context.Context, s *Session, ids []uint32, kind string, sev status.Status, channels []uint64) (int, error) {
	in := make([]RuleInput, len(ids))
	for i, id := range ids {
		in[i] = RuleInput{TeamID: s.TeamID, UserID: s.UserID, Plan: s.Plan, ServiceID: id, Kind: kind, MinSeverity: sev, Channels: channels}
	}

	added, err := h.d.Alerts.AddRules(ctx, in)
	if err != nil {
		h.audit(ctx, s, ActAlertAdd, targetAlert, 0, "", err)

		return 0, err
	}

	if len(added) == 0 {
		return 0, nil
	}

	first, err := h.firstChannel(ctx, s)
	if err != nil {
		// As for one alert: what was just stored is taken back, so that the
		// retry is not answered with alerts that send nowhere.
		taken := make([]uint64, len(added))
		for i, r := range added {
			taken[i] = r.ID
		}

		_, _ = h.d.Alerts.DeleteRules(ctx, s.TeamID, taken)
		h.audit(ctx, s, ActAlertAdd, targetAlert, 0, "", err)

		return 0, err
	}

	h.auditRules(ctx, s, ActAlertAdd, added, Detail{})

	// The channel that came with the alerts is a change of its own.
	if first {
		chanID, hint := h.newChannel(ctx, s, nil)
		h.audit(ctx, s, ActChannelAdd, targetChannel, chanID, hint, nil)
	}

	h.tellOngoing(ctx, s, added)

	return len(added), nil
}

// tellOngoing has the team told of an incident that is open now on the
// service of each status alert among rules.
func (h *Handlers) tellOngoing(ctx context.Context, s *Session, rules []store.AlertRule) {
	if h.statusAlertAdded == nil {
		return
	}

	for _, r := range rules {
		if r.Kind == store.RuleStatus {
			h.statusAlertAdded(ctx, s.TeamID, r.ServiceID)
		}
	}
}

// firstChannel adds email to the visitor's alert address when the team has no
// channel, and reports whether it did. A first alert with nowhere to go
// would be silent, and email is in every plan. A channel that is paused is
// one: somebody chose that.
func (h *Handlers) firstChannel(ctx context.Context, s *Session) (bool, error) {
	// An account an agent opened has no address of anybody's, and never
	// sends email.
	if s.Unclaimed {
		return false, nil
	}

	defer h.addingPlace(s.TeamID)()

	chans, err := h.d.Alerts.Channels(ctx, s.TeamID)
	if err != nil || slices.ContainsFunc(chans, func(c store.AlertChannel) bool { return !c.Left }) {
		return false, err
	}

	_, err = h.d.Alerts.AddChannel(ctx, ChannelInput{TeamID: s.TeamID, Plan: s.Plan, Kind: ChannelEmail, Email: s.AlertAddress()})

	return err == nil, err
}

// addAlert adds one alert rule, and the first channel when the team has
// none.
func (h *Handlers) addAlert(ctx context.Context, s *Session, id uint32, kind string, sev status.Status, channels []uint64) error {
	in := RuleInput{
		TeamID: s.TeamID, UserID: s.UserID, Plan: s.Plan, ServiceID: id,
		Kind: kind, MinSeverity: sev, Channels: channels,
	}

	if err := h.d.Alerts.AddRule(ctx, in); err != nil {
		h.audit(ctx, s, ActAlertAdd, targetAlert, 0, "", err)

		return err
	}

	first, err := h.firstChannel(ctx, s)
	if err != nil {
		// The visitor is told the alert was not added, so the rule stored a
		// moment ago is taken back: left behind, it would answer the retry
		// with "You already have that alert".
		h.dropRule(ctx, in)
		h.audit(ctx, s, ActAlertAdd, targetAlert, 0, "", err)

		return err
	}

	ruleID, name := h.newestAlert(ctx, s, in.ServiceID)
	h.audit(ctx, s, ActAlertAdd, targetAlert, ruleID, name, nil)

	// The channel that came with the alert is a change of its own.
	if first {
		chanID, hint := h.newChannel(ctx, s, nil)
		h.audit(ctx, s, ActChannelAdd, targetChannel, chanID, hint, nil)
	}

	h.tellOngoing(ctx, s, []store.AlertRule{{ServiceID: id, Kind: kind}})

	return nil
}

// dropRule removes the rule addAlert has just stored. It is best effort: the
// error that led here is the one the visitor sees.
func (h *Handlers) dropRule(ctx context.Context, in RuleInput) {
	kind := in.Kind
	if kind == "" {
		kind = store.RuleStatus
	}

	rules, err := h.d.Alerts.Rules(ctx, in.TeamID)
	if err != nil {
		return
	}

	for i := len(rules) - 1; i >= 0; i-- {
		if rules[i].ServiceID == in.ServiceID && rules[i].Kind == kind {
			_, _ = h.d.Alerts.DeleteRules(ctx, in.TeamID, []uint64{rules[i].ID})

			return
		}
	}
}

// AlertDelete is POST /app/alerts/{id}/delete.
func (h *Handlers) AlertDelete(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	undo, fits := uint64(0), true

	id, err := pathID(ctx)
	if err == nil {
		fits = h.fitsBack(ctx, s, []uint64{id})
		_, undo, err = h.RemoveAlerts(ctx, s, []uint64{id})
	}

	// No Undo where the plan would refuse it.
	if !fits {
		undo = 0
	}

	return h.done(ctx, s, undoNotice("alert_deleted", undo), err)
}

// ChannelAdd is POST /app/channels.
func (h *Handlers) ChannelAdd(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	form := httpx.From(ctx).Form

	in := NewChannel{Kind: form.Get("kind"), Name: form.Get("name"), URL: form.Get("url"), Secret: form.Get("secret")}

	secret, err := h.AddChannel(ctx, s, in)
	if err != nil && !errors.Is(err, errNoAlerts) {
		// The drawer stays open with what was typed, but not the secret: the
		// URL goes back in the answering page only, never in an address.
		in.Secret = ""

		return h.dashboard(ctx, s, map[string]any{"ChannelOpen": true, "ChannelForm": in}, err)
	}

	if err != nil || secret == "" {
		return h.done(ctx, s, "channel_added", err)
	}

	return h.dashboard(ctx, s, map[string]any{
		"Notice": "Channel added.",
		"Reveal": reveal{Label: "Webhook signing secret. Copy it now: it is not shown again.", Value: secret},
	}, nil)
}

// ChannelDelete is POST /app/channels/{id}/delete.
func (h *Handlers) ChannelDelete(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	undo := uint64(0)

	id, err := pathID(ctx)
	if err == nil {
		undo, err = h.RemoveChannel(ctx, s, id)
	}

	return h.done(ctx, s, undoNotice("channel_deleted", undo), err)
}

// ChannelTest is POST /app/channels/{id}/test: one test alert, sent now,
// so a team can see the channel works without waiting for an outage.
func (h *Handlers) ChannelTest(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	id, err := pathID(ctx)
	if err == nil {
		err = h.TestChannel(ctx, s, id)
	}

	return h.done(ctx, s, "channel_tested", err)
}

// SetStatusAlertAdded sets what is told about each status alert added, put
// back or widened. The
// dispatcher is in a package that imports this one, so it is set after
// both are built.
func (h *Handlers) SetStatusAlertAdded(f func(ctx context.Context, teamID uint64, serviceID uint32)) {
	h.statusAlertAdded = f
}

// SetChannelTest sets what sends a channel's test alert. The dispatcher is
// built after the handlers, so it is set here rather than in Deps.
func (h *Handlers) SetChannelTest(f func(ctx context.Context, teamID, channelID uint64, plan Plan) error) {
	h.channelTest = f
}

// ---- API keys ----

// KeyAdd is POST /app/keys. The key is on the answering page and nowhere
// else, so this one does not redirect.
func (h *Handlers) KeyAdd(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	// A reload of the page that showed the key sends the form again: it
	// makes no second key.
	once := httpx.From(ctx).Form.Get("once")
	if !h.forms.take(s.UserID, once, h.d.Now()) {
		return redirect("/app/keys?msg=key_made")
	}

	raw, err := h.Keys.Create(ctx, s.TeamID, s.Plan, httpx.From(ctx).Form.Get("name"))

	// The row holds the key's ID and name. The key itself is on the answering
	// page and nowhere else.
	keyID, keyName := h.newestKey(ctx, s, raw)
	h.audit(ctx, s, ActKeyCreate, targetKey, keyID, keyName, err)

	if err != nil {
		// Nothing was made, so the same form may be sent again.
		h.forms.give(s.UserID, once)

		return h.dashboard(ctx, s, nil, err)
	}

	return h.dashboard(ctx, s, map[string]any{
		"Notice": "API key created.",
		"Reveal": reveal{Label: "Keep it somewhere safe. We show it only now.", Value: raw},
	}, nil)
}

// KeyRevoke is POST /app/keys/{id}/revoke.
func (h *Handlers) KeyRevoke(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	name := ""

	id, err := pathID(ctx)
	if err == nil {
		name = h.keyName(ctx, s, id)
		err = h.Keys.Revoke(ctx, s.TeamID, id)
	}

	h.audit(ctx, s, ActKeyRevoke, targetKey, id, name, err)

	return h.done(ctx, s, "key_revoked", err)
}

// ---- private probes ----

// ProbeAdd is POST /app/probes.
func (h *Handlers) ProbeAdd(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	form := httpx.From(ctx).Form
	in := ProbeInput{
		Name: form.Get("name"), Kind: form.Get("kind"), BaseURL: form.Get("base_url"),
		Model: form.Get("model"), Key: strings.TrimSpace(form.Get("key")),
	}

	if v := form.Get("every_s"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return h.dashboard(ctx, s, nil, httpx.BadRequest("Pick how often to check from the list."))
		}

		in.Every = time.Duration(n) * time.Second
	}

	err = h.Probes.Create(ctx, s.TeamID, s.Plan, in)

	probeID, name := uint64(0), ""
	if err == nil {
		probeID, name = h.newestProbe(ctx, s, in.Name), strings.TrimSpace(in.Name)
	}

	h.audit(ctx, s, ActProbeAdd, targetProbe, probeID, name, err)

	return h.done(ctx, s, "probe_added", err)
}

// CheckAdd is POST /app/checks: a check the customer runs, with their own
// key on their side. The report token is on the answering page and nowhere
// else.
func (h *Handlers) CheckAdd(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	form := httpx.From(ctx).Form
	in := ProbeInput{Name: form.Get("name"), Model: form.Get("model")}

	// The provider decides how the check calls it and whose official status
	// is shown beside it.
	if ref, ok := h.checkService(form.Get("service")); ok {
		in.Kind, in.ServiceID, in.BaseURL = ref.Kind, ref.ID, ref.BaseURL
	}

	token, err := h.Probes.CreateReported(ctx, s.TeamID, s.Plan, in)

	probeID, name := uint64(0), ""
	if err == nil {
		probeID, name = h.newestProbe(ctx, s, in.Name), strings.TrimSpace(in.Name)
	}

	h.audit(ctx, s, ActProbeAdd, targetProbe, probeID, name, err)

	if err != nil {
		return h.dashboard(ctx, s, nil, err)
	}

	next := ""
	if probeID != 0 {
		// The query makes it a new page. A "#" alone would stay on this
		// one, with the token's panel still open under the script's.
		next = "/app/checks?setup=" + idText(probeID) + "#setup-" + idText(probeID)
	}

	return h.dashboard(ctx, s, map[string]any{
		"Notice": "“" + name + "” is added. Two steps start it: keep this token, then run our script.",
		"Reveal": reveal{
			Label: "Save it as the secret OPENSI_REPORT_TOKEN, where the script will run. We show it only now.",
			Value: token, Next: next,
		},
		"SetupKind": in.Kind,
	}, nil)
}

// shownNow is the status a service's page shows right now, when it has one.
func (h *Handlers) shownNow(serviceID uint32) (status.Status, bool) {
	if serviceID == 0 || h.d.Shown == nil {
		return 0, false
	}

	return h.d.Shown(serviceID)
}

// official puts the provider's own status beside a check that names one.
func (h *Handlers) official(v *probeView, serviceID uint32) {
	if serviceID == 0 || h.d.Official == nil || h.d.ServiceList == nil {
		return
	}

	for _, ref := range h.d.ServiceList() {
		if ref.ID != serviceID {
			continue
		}

		if st, ok := h.d.Official(serviceID); ok {
			v.Official, v.OfficialFor, v.OfficialURL = &st, ref.Name, "/status/"+ref.Slug
		}

		return
	}
}

// checkServices are the providers a customer can check their own calls of:
// the catalog services we know how to call.
func (h *Handlers) checkServices() []ServiceRef {
	if h.d.ServiceList == nil {
		return nil
	}

	var out []ServiceRef

	for _, ref := range h.d.ServiceList() {
		if ref.Kind != "" {
			out = append(out, ref)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out
}

func (h *Handlers) checkService(slug string) (ServiceRef, bool) {
	for _, ref := range h.checkServices() {
		if ref.Slug == slug {
			return ref, true
		}
	}

	return ServiceRef{}, false
}

// maxReportBody bounds a report: three small fields.
const maxReportBody = 1024

// CheckReport is POST /api/v1/checks/results: one result of a check the
// customer runs. It takes the report token as a bearer token and a body of
// exactly {status, latency_ms, error}.
func (h *Handlers) CheckReport(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	token, ok := strings.CutPrefix(ex.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return nil, ErrReportToken
	}

	if len(ex.Body) > maxReportBody {
		return nil, httpx.BadRequest("The body is larger than 1 KB. Send only status, latency_ms and error.")
	}

	var r Report

	dec := json.NewDecoder(bytes.NewReader(ex.Body))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&r); err != nil || dec.More() {
		return nil, httpx.BadRequest(`Send JSON with only these fields: {"status": 200, "latency_ms": 812, "error": ""}.`)
	}

	class, err := h.Probes.Report(ctx, token, r)
	if err != nil {
		if statusOf(err) == http.StatusInternalServerError {
			h.d.Logger.Errorf("account: check report not stored: %v", err)
		}

		return nil, err
	}

	ex.SetStatus(http.StatusAccepted)

	return map[string]string{"class": class.String()}, nil
}

// ProbeDelete is POST /app/probes/{id}/delete.
func (h *Handlers) ProbeDelete(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	name := ""

	id, err := pathID(ctx)
	if err == nil {
		name = h.probeName(ctx, s, id)
		err = h.Probes.Delete(ctx, s.TeamID, id)
	}

	h.audit(ctx, s, ActProbeDelete, targetProbe, id, name, err)

	return h.done(ctx, s, "probe_deleted", err)
}

// ---- team ----

// Invitation emails in a day: one team sends invitesATeam, and one address
// gets invitesAnAddress, whichever teams ask.
const (
	invitesATeam     = 20
	invitesAnAddress = 3
)

// SetTakeInviteMail sets what counts the site's emails of a day, for the
// invitations to a team.
func (h *Handlers) SetTakeInviteMail(f TakeMail) { h.takeInviteMail = f }

// TeamInvite is POST /app/team/invite.
func (h *Handlers) TeamInvite(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	raw := httpx.From(ctx).Form.Get("email")
	mailed, err := h.invite(ctx, s, raw)

	// The invited address is kept masked, and only once someone was invited.
	who := ""
	if email, ok := NormalizeEmail(raw); ok && err == nil {
		who = MaskEmail(email)
	}

	h.audit(ctx, s, ActInvite, targetInvite, 0, who, err)

	// Where no mail service is set up, "sending" writes to the log.
	if !mailed || !h.caps.Mail {
		return h.done(ctx, s, "invited_nomail", err)
	}

	return h.done(ctx, s, "invited", err)
}

// invite adds a person to the team and emails them. mailed is false when they
// were added and no email went: the day's limits were reached.
func (h *Handlers) invite(ctx context.Context, s *Session, rawEmail string) (mailed bool, err error) {
	if !s.Owner() {
		return false, httpx.Forbidden("Only the team owner can invite people.")
	}

	email, ok := NormalizeEmail(rawEmail)
	if !ok {
		return false, ErrBadEmail
	}

	seats, err := h.d.Store.CountMembers(ctx, s.TeamID)
	if err != nil {
		return false, err
	}

	if err := CanAddSeat(s.Plan, seats); err != nil {
		return false, err
	}

	now := h.d.Now()

	u, found, err := h.d.Store.UserByEmail(ctx, email)
	if err != nil {
		return false, err
	}

	// Someone who already has a team keeps landing in it and finds this one
	// in the switcher; the mail tells them so.
	hasTeam := false

	if found {
		ms, err := h.d.Store.Memberships(ctx, u.ID)
		if err != nil {
			return false, err
		}

		hasTeam = len(ms) > 0
	} else if u.ID, err = h.d.Store.CreateUser(ctx, email, "", "", now); err != nil {
		return false, err
	}

	added, err := h.d.Store.AddMember(ctx, s.TeamID, u.ID, store.RoleMember, now)
	if err != nil {
		return false, err
	}

	if !added {
		return false, httpx.BadRequest("That person is already on the team.")
	}

	how := "Sign in with this email address to see it:"
	if hasTeam {
		how = "This does not change the team you already have. To work in “" + s.TeamName +
			"”, sign in and choose it under “Your teams” on your dashboard:"
	}

	refund, ok := countAll(counted{h.inviteTeam, idText(s.TeamID)}, counted{h.inviteAddress, email})
	if !ok {
		return false, nil
	}

	giveBack, ok := take(ctx, h.takeInviteMail)
	if !ok {
		refund()

		return false, nil
	}

	if err := h.Mailer.Send(ctx, inviteMail(email, s.Email, s.TeamName, how, h.d.BaseURL+"/signin")); err != nil {
		giveBack()
		refund()

		return false, err
	}

	return true, nil
}

// TeamRemove is POST /app/team/remove: the owner takes back a seat. An owner
// can add any existing customer to their team, so there has to be a way out
// again — for the owner, and, through TeamLeave, for the person themselves.
func (h *Handlers) TeamRemove(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	id, _ := strconv.ParseUint(httpx.From(ctx).Form.Get("user"), 10, 64)

	who, err := h.removeMember(ctx, s, id)

	h.audit(ctx, s, ActRemoveMember, targetUser, id, who, err)

	return h.done(ctx, s, "removed", err)
}

// TeamLeave is POST /app/team/leave: the visitor gives up their own seat in
// the team they are acting in.
func (h *Handlers) TeamLeave(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	err = h.leaveTeam(ctx, s)

	// s still names the team that was left, so the row lands there, which is
	// where its owner looks to see who is gone.
	h.audit(ctx, s, ActLeaveTeam, targetUser, s.UserID, MaskEmail(s.Email), err)

	if err != nil {
		return h.dashboard(ctx, s, nil, err)
	}

	return redirect("/app?msg=left")
}

// removeMember takes one person's seat away and returns the masked address
// of whoever lost it, for the audit row.
func (h *Handlers) removeMember(ctx context.Context, s *Session, userID uint64) (string, error) {
	if !s.Owner() {
		return "", httpx.Forbidden("Only the team owner can remove someone from the team.")
	}

	if userID == 0 {
		return "", httpx.BadRequest("No member was named.")
	}

	if userID == s.UserID {
		return "", httpx.BadRequest("You own this team, so you cannot remove yourself from it.")
	}

	// The address is read before the seat goes: afterwards the member is no
	// longer in the team and there is nothing to name in the audit row.
	who := ""

	members, err := h.d.Store.Members(ctx, s.TeamID)
	if err != nil {
		return "", err
	}

	for _, m := range members {
		if m.UserID == userID {
			who = MaskEmail(m.Email)
		}
	}

	if who == "" {
		return "", httpx.NotFound("That person is not on this team.")
	}

	return who, h.dropSeat(ctx, s.TeamID, userID)
}

// leaveTeam gives up the visitor's own seat and moves this session to a team
// they can still act in.
func (h *Handlers) leaveTeam(ctx context.Context, s *Session) error {
	if s.Owner() {
		return httpx.BadRequest("You own this team, so you cannot leave it.")
	}

	gone, err := h.d.Store.RemoveMember(ctx, s.TeamID, s.UserID)
	if err != nil {
		return err
	}

	if !gone {
		return httpx.BadRequest("You are not a member of that team.")
	}

	// SessionByID joins team_members, so without the seat this session no
	// longer resolves and the visitor would simply find themselves signed
	// out. Move it to the team they land in instead.
	if err := h.Auth.Reseat(ctx, s); err != nil {
		return err
	}

	// Their other sessions in the team they left. The one moved above is in
	// another team now, so it is not among them.
	return h.d.Store.DropSessionsIn(ctx, s.TeamID, s.UserID)
}

// dropSeat removes someone else's seat and signs out the sessions using it.
func (h *Handlers) dropSeat(ctx context.Context, teamID, userID uint64) error {
	gone, err := h.d.Store.RemoveMember(ctx, teamID, userID)
	if err != nil {
		return err
	}

	if !gone {
		return httpx.BadRequest("That seat belongs to the team owner and cannot be taken away.")
	}

	return h.d.Store.DropSessionsIn(ctx, teamID, userID)
}

// TeamSwitch is POST /app/team/switch: it moves this session to another team
// the visitor belongs to. Anything that is not such a team gets one answer.
func (h *Handlers) TeamSwitch(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	err = ErrNotMember

	if id, perr := strconv.ParseUint(httpx.From(ctx).Form.Get("team"), 10, 64); perr == nil && id != 0 {
		// Auth.SwitchTeam records its own outcome.
		err = h.Auth.SwitchTeam(ctx, s, id)
	} else {
		h.d.Audit.Record(ctx, Entry{
			TeamID: s.TeamID, Actor: s.UserID, Action: ActTeamSwitch, Outcome: OutcomeRefused,
			Detail: Detail{Reason: ReasonNotMember},
		})
	}

	if err != nil {
		return h.message(ctx, s, "Team not available", "You are still acting in \""+s.TeamName+"\".", err)
	}

	return redirect("/app?msg=switched")
}

// ---- billing ----

// Checkout is GET /app/billing/checkout?plan=pro&provider=stripe. It
// creates a hosted checkout and sends the visitor there.
func (h *Handlers) Checkout(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	q := httpx.From(ctx).Query

	// Dodo's test mode is open to operators only: it lets them try the
	// whole path on the real site before the live keys go in.
	provider, yearly, code := q.Get("provider"), q.Get("period") == "year", cleanOfferCode(q.Get("offer"))
	test := provider == Dodo && h.Billing.DodoTesting() && h.IsAdmin(s)

	quote := h.Offers.Quote(ctx, code)
	if test {
		quote = h.Offers.TestQuote(ctx, code)
	}

	// Noted before anything is sold, so that the account is not removed while
	// a payment for it may come in.
	if there, err := h.d.Store.NoteCheckout(ctx, s.TeamID, h.d.Now()); err != nil || !there {
		if err != nil {
			h.d.Logger.Errorf("account: noting a checkout: %v", err)
		}

		return h.dashboard(ctx, s, nil, httpx.Error{Code: http.StatusBadGateway, Message: "The payment page did not open. Please try again."})
	}

	to, err := h.Billing.Order(ctx, s, Order{
		Provider: provider, Plan: ParsePlan(q.Get("plan")), Yearly: yearly, Test: test, Line: quote.Line(yearly), Shown: readCents(q.Get("price")),
	})

	// The price is not the one that was shown: they decide on the true one.
	var changed *PriceChanged
	if errors.As(err, &changed) {
		return h.dashboard(ctx, s, map[string]any{"PriceCheck": h.priceCheck(changed, provider, code)}, nil)
	}

	if err != nil {
		if statusOf(err) == http.StatusInternalServerError {
			h.d.Logger.Errorf("account: checkout: %v", err)

			err = httpx.Error{Code: http.StatusBadGateway, Message: "The payment provider did not answer. Please try again."}
		}

		return h.dashboard(ctx, s, nil, err)
	}

	return redirect(to)
}

// BillingPortal is POST /app/billing/portal: it sends the owner to the
// payment provider's own pages, where the card can be changed and the plan
// cancelled.
func (h *Handlers) BillingPortal(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	to, err := h.Billing.Portal(ctx, s)
	if err != nil {
		if statusOf(err) == http.StatusInternalServerError {
			h.d.Logger.Errorf("account: billing portal: %v", err)

			err = httpx.Error{Code: http.StatusBadGateway, Message: "The payment provider did not answer. Please try again."}
		}

		return h.dashboard(ctx, s, nil, err)
	}

	return redirect(to)
}

// webhook turns the outcome of a billing webhook into the answer the
// provider expects: 200 for applied or duplicate, 400 for a bad signature
// (never retried), 500 for our own failure (retried).
func (h *Handlers) webhook(ctx *gofr.Context, err error) (any, error) {
	switch {
	case err == nil:
		httpx.From(ctx).SetStatus(http.StatusOK)

		return map[string]bool{"received": true}, nil
	case errors.Is(err, ErrBadSignature):
		return nil, httpx.BadRequest("invalid signature")
	case statusOf(err) != http.StatusInternalServerError:
		return nil, err
	}

	h.d.Logger.Errorf("account: billing webhook: %v", err)

	return nil, httpx.Error{Code: http.StatusInternalServerError, Message: "webhook was not processed"}
}

// StripeWebhook is POST /webhooks/stripe.
func (h *Handlers) StripeWebhook(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	return h.webhook(ctx, h.Billing.HandleStripe(ctx, ex.Body, ex.Header.Get("Stripe-Signature")))
}

// RazorpayWebhook is POST /webhooks/razorpay.
func (h *Handlers) RazorpayWebhook(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	return h.webhook(ctx, h.Billing.HandleRazorpay(ctx, ex.Body,
		ex.Header.Get("X-Razorpay-Signature"), ex.Header.Get("X-Razorpay-Event-Id")))
}

// DodoWebhook is POST /webhooks/dodo.
func (h *Handlers) DodoWebhook(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	return h.webhook(ctx, h.Billing.HandleDodo(ctx, ex.Body,
		ex.Header.Get("webhook-id"), ex.Header.Get("webhook-timestamp"), ex.Header.Get("webhook-signature")))
}

// ---- newsletter ----

// WeeklySet is POST /app/weekly, /app/alerts/weekly and /app/settings/weekly:
// a signed-in person turns the weekly email on or off for their own address.
func (h *Handlers) WeeklySet(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	if !h.caps.Live(FeatureWeeklyEmail) {
		return h.done(ctx, s, "", httpx.NotFound("The weekly email is not available here."))
	}

	on := httpx.From(ctx).Form.Get("weekly") == "on"
	if err := h.Newsletter.Set(ctx, s, on); err != nil {
		return h.done(ctx, s, "", err)
	}

	if on {
		h.track(s, "newsletter_confirmed", nil)

		return h.done(ctx, s, "weekly_on", nil)
	}

	return h.done(ctx, s, "weekly_off", nil)
}

// NewsletterSubscribe is POST /newsletter.
func (h *Handlers) NewsletterSubscribe(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	// The form sits on cached public pages, which cannot carry a
	// per-visitor token; refusing cross-site posts does the same job.
	if !ex.SameOrigin(h.d.BaseURL) {
		return h.message(ctx, nil, "Not subscribed", "Please use the form on this site.",
			httpx.Forbidden("Please use the form on this site."))
	}

	// Coming soon: no confirm mail can be sent, so the address is kept on the
	// waitlist and gets the confirmation link the day the email starts.
	if !h.caps.Live(FeatureWeeklyEmail) {
		if err := h.Waitlist.Join(ctx, ex.Form.Get("email"), FeatureWeeklyEmail, ex.Form.Get("source"), "", ex.IP); err != nil {
			return h.message(ctx, nil, "Not added to the waitlist", "", err)
		}

		h.trackVisitor(ex, "waitlist_joined", map[string]any{"feature": FeatureWeeklyEmail})

		f, _ := FeatureOf(FeatureWeeklyEmail)

		return h.message(ctx, nil, f.Soon, h.caps.thanks(f), nil)
	}

	if err := h.Newsletter.Subscribe(ctx, ex.Form.Get("email"), ex.IP); err != nil {
		return h.message(ctx, nil, "Not subscribed", "", err)
	}

	return h.message(ctx, nil, "Check your inbox",
		"We sent a confirmation link. The weekly email starts once you confirm it there. "+h.caps.WeeklyPromise(), nil)
}

// NewsletterConfirmPage is GET /newsletter/confirm?token=: one button. Like
// the sign-in link, the link in the email changes nothing when it is opened,
// because mail programs can open links by themselves.
func (h *Handlers) NewsletterConfirmPage(ctx *gofr.Context) (any, error) {
	token := newsletterToken(ctx)

	sub, ok, err := h.Newsletter.Linked(ctx, token)
	if err != nil {
		return h.newsletterPage(ctx, "Not confirmed", "", err)
	}

	// An address that unsubscribed cannot be confirmed again by an old link.
	if !ok || sub.Unsubscribed {
		return h.confirmLinkUnknown(ctx)
	}

	return h.newsletterButton(ctx, "Confirm the weekly email",
		"Press the button to get the OpenSI Health weekly email about Super Intelligence service reliability, "+
			"at the address this link was sent to. "+h.weeklyNote(),
		newsConfirmPath, token, "Confirm my address")
}

// NewsletterConfirm is POST /newsletter/confirm: it subscribes the address.
func (h *Handlers) NewsletterConfirm(ctx *gofr.Context) (any, error) {
	// The link's token alone proves the request. There is no session and no
	// cookie, so where the form was posted from is not asked: a tab opened
	// from a webmail's frame says it comes from another site.
	ok, err := h.Newsletter.Confirm(ctx, newsletterToken(ctx))
	if err != nil {
		return h.newsletterPage(ctx, "Not confirmed", "", err)
	}

	if !ok {
		return h.confirmLinkUnknown(ctx)
	}

	return h.newsletterPage(ctx, "You are subscribed", h.weeklyNote(), nil)
}

// NewsletterUnsubscribePage is GET /newsletter/unsubscribe?token=: one button.
func (h *Handlers) NewsletterUnsubscribePage(ctx *gofr.Context) (any, error) {
	token := newsletterToken(ctx)

	_, ok, err := h.Newsletter.Linked(ctx, token)
	if err != nil {
		return h.newsletterPage(ctx, "Not unsubscribed", "", err)
	}

	if !ok {
		return h.unsubscribeLinkUnknown(ctx)
	}

	return h.newsletterButton(ctx, "Unsubscribe from the weekly email",
		"Press the button to stop the OpenSI Health weekly email to the address this link was sent to. "+
			"Nothing changes until you press it.",
		newsUnsubscribePath, token, "Unsubscribe")
}

// NewsletterUnsubscribe is POST /newsletter/unsubscribe: it stops the email.
func (h *Handlers) NewsletterUnsubscribe(ctx *gofr.Context) (any, error) {
	// As for confirming, the link's token alone proves the request.
	ok, err := h.Newsletter.Unsubscribe(ctx, newsletterToken(ctx))
	if err != nil {
		return h.newsletterPage(ctx, "Not unsubscribed", "", err)
	}

	if !ok {
		return h.unsubscribeLinkUnknown(ctx)
	}

	return h.newsletterPage(ctx, "You are unsubscribed", "You will not get the weekly email again.", nil)
}

// newsletterToken is the token of a weekly email link: the form's field, or
// else the address's.
func newsletterToken(ctx *gofr.Context) string {
	ex := httpx.From(ctx)
	if t := ex.Form.Get("token"); t != "" {
		return t
	}

	return ex.Query.Get("token")
}

// weeklyNote is what a link's page says of how the email stands.
func (h *Handlers) weeklyNote() string {
	if h.caps.Live(FeatureWeeklyEmail) {
		return h.caps.WeeklyPromise()
	}

	return weeklyNotStarted
}

func (h *Handlers) confirmLinkUnknown(ctx *gofr.Context) (any, error) {
	return h.newsletterUnknown(ctx, "This confirmation link is not valid. Sign up again to get a new one.", "For help, write to", newsFormPath)
}

func (h *Handlers) unsubscribeLinkUnknown(ctx *gofr.Context) (any, error) {
	return h.newsletterUnknown(ctx, "This unsubscribe link is not valid.", "To stop the email, write to", "")
}

// newsletterUnknown is the answer to a link that does not work. write leads in
// the contact address, which the site shows when one is configured. again is
// where to sign up again, "" for a link that is not for signing up.
func (h *Handlers) newsletterUnknown(ctx *gofr.Context, why, write, again string) (any, error) {
	return h.newsletterRender(ctx, map[string]any{"Title": "Link not recognised", "Write": write, "Again": again}, httpx.NotFound(why))
}

// newsletterPage is a page of a weekly email link with no button.
func (h *Handlers) newsletterPage(ctx *gofr.Context, title, body string, failure error) (any, error) {
	return h.newsletterRender(ctx, map[string]any{"Title": title, "Body": body}, failure)
}

// newsletterButton is the page a weekly email link opens.
func (h *Handlers) newsletterButton(ctx *gofr.Context, title, body, action, token, button string) (any, error) {
	return h.newsletterRender(ctx, map[string]any{
		"Title": title, "Body": body, "Action": action, "Token": token, "Button": button,
	}, nil)
}

func (h *Handlers) newsletterRender(ctx *gofr.Context, data map[string]any, failure error) (any, error) {
	// The page's address holds the link's token. strict-origin keeps it out
	// of every Referer.
	httpx.From(ctx).SetHeader("Referrer-Policy", "strict-origin")

	return h.page(ctx, pageNewsletter, nil, data, failure)
}
