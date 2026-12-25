package account

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/proof"
	"github.com/opensi-health/opensi-health/internal/store"
)

// "Is this your service?": the people who run a service we list show that its
// domain is theirs. Then they get the badge code by email, if they ask for
// it, and can send corrections. A claim reaches no status, no order and no
// figure: the only thing it puts on a public page is one line that says who
// confirmed the page, and when.

// OwnedService is a service as this feature needs it. Domain is the one its
// owner has to show, or "" when there is none to ask for.
type OwnedService struct {
	ID     uint32
	Slug   string
	Name   string
	Domain string
	Page   string // its official status page
}

// OwnerRepo is the storage the feature needs. *store.Store implements it.
type OwnerRepo interface {
	OwnerClaimOf(ctx context.Context, userID uint64, serviceID uint32) (store.OwnerClaim, bool, error)
	OwnerClaimByStop(ctx context.Context, stop string) (store.OwnerClaim, bool, error)
	StartOwnerClaim(ctx context.Context, userID uint64, serviceID uint32, domain, token, stop string, now time.Time) error
	ProveOwner(ctx context.Context, id uint64, by string, now time.Time) error
	DropOwnerClaim(ctx context.Context, userID uint64, serviceID uint32) (bool, error)
	ProvedOwners(ctx context.Context) ([]store.ProvedOwner, error)
	AskOwnerCode(ctx context.Context, id uint64, remind, now time.Time) (bool, error)
	StopOwnerMail(ctx context.Context, stop string) (bool, error)
	OwnerCodesDue(ctx context.Context, limit int) ([]store.OwnerClaim, error)
	OwnerRemindersDue(ctx context.Context, now time.Time, limit int) ([]store.OwnerClaim, error)
	OwnerAnswersDue(ctx context.Context, limit int) ([]store.OwnerRequest, error)
	TakeOwnerMail(ctx context.Context, kind string, id uint64, now time.Time) (bool, error)
	ReleaseOwnerMail(ctx context.Context, kind string, id uint64) error
	ForgetOwnerCode(ctx context.Context, id uint64) error
	LogOwnerMail(ctx context.Context, now time.Time) (uint64, error)
	UnlogOwnerMail(ctx context.Context, id uint64) error
	OwnerMailsSince(ctx context.Context, since time.Time) (int, error)
	OwnersToldAt(ctx context.Context) (time.Time, error)
	TellOwnerRequests(ctx context.Context, upTo uint64, now time.Time) error
	AddOwnerRequest(ctx context.Context, claimID uint64, field, value, source string, limit int, now time.Time) (bool, error)
	OwnerRequestsOf(ctx context.Context, claimID uint64, limit int) ([]store.OwnerRequest, error)
	OwnerRequestsOpen(ctx context.Context, limit int) ([]store.OwnerRequest, error)
	AnswerOwnerRequest(ctx context.Context, id uint64, state, answer string, now time.Time) (bool, error)
}

var _ OwnerRepo = (*store.Store)(nil)

// Limits.
const (
	ownerLooks    = 20 // checks per person and hour
	ownerOpen     = 10 // unanswered corrections per claim
	ownerCodes    = 3  // badge codes by email per person and day
	ownerTextMax  = 500
	ownerShown    = 20 // corrections on the owner's page
	ownerQueue    = 100
	ownerRemindIn = 7 * 24 * time.Hour
)

// CorrectionField is one thing an owner can correct.
type CorrectionField struct{ Key, Label string }

// correctionFields is the fixed list, as the form shows it. The first key is
// the one the store puts on top of the operators' list.
var correctionFields = []CorrectionField{
	{"reading", "The status differs from our official page"},
	{"name", "Name"},
	{"about", "What it does"},
	{"page", "Address of the status page"},
	{"products", "Products"},
	{"runs", "What it runs on"},
	{"other", "Something else"},
}

func correctionLabel(key string) string {
	for _, f := range correctionFields {
		if f.Key == key {
			return f.Label
		}
	}

	return ""
}

// Answers a form gets.
var (
	errOwnerSoon   = httpx.TooMany("That is a lot of tries. Please wait an hour and check again.")
	errOwnerBusy   = httpx.Error{Code: 503, Message: "Many people are checking at this moment. Please try again in a minute."}
	errOwnerCodes  = httpx.TooMany("We emailed you three codes today. You can copy this one from the page.")
	errOwnerFirst  = httpx.Forbidden("First show that the domain is yours.")
	errOwnerField  = httpx.BadRequest("Pick what is wrong.")
	errOwnerValue  = httpx.BadRequest("Write what it should say, in up to 500 characters.")
	errOwnerSource = httpx.BadRequest("Give the address of a public page that shows it. It starts with https://.")
	errOwnerFull   = httpx.TooMany("Ten of your corrections are waiting for an answer. Please send the next one after that.")
)

// Owners is the feature. It holds the proven claims in memory, so that a
// public page never waits for the database to show its line.
type Owners struct {
	h       *Handlers
	repo    OwnerRepo
	service func(slug string) (OwnedService, bool)
	byID    func(id uint32) (OwnedService, bool)
	look    func(ctx context.Context, domain, token string) (proof.Result, error)
	now     func() time.Time
	looks   *httpx.Limiter
	codes   *httpx.Limiter
	secret  []byte

	// Budget takes one of the day's emails from the cap all mail shares; nil
	// takes none. See notify.Dispatcher.TakeWeekly.
	Budget func(ctx context.Context) (giveBack func(), ok bool)

	// loading keeps two reads of the claims from storing in the wrong order.
	loading sync.Mutex
	mu      sync.RWMutex
	proved  map[uint32][]store.ProvedOwner

	mail ownerMail
}

// OwnersDeps is what the feature is built from, beside the handlers.
type OwnersDeps struct {
	Repo    OwnerRepo
	Service func(slug string) (OwnedService, bool)
	ByID    func(id uint32) (OwnedService, bool)
	Look    func(ctx context.Context, domain, token string) (proof.Result, error)
}

// NewOwners builds the feature.
func NewOwners(h *Handlers, d OwnersDeps) *Owners {
	o := &Owners{
		h: h, repo: d.Repo, service: d.Service, byID: d.ByID, look: d.Look, now: h.d.Now,
		looks: httpx.NewLimiter(ownerLooks, time.Hour), codes: httpx.NewLimiter(ownerCodes, 24*time.Hour),
	}
	// Without a secret of the instance's own, values last as long as the process.
	if o.secret = []byte(h.d.SessionSecret); len(o.secret) == 0 {
		o.secret = make([]byte, 32)
		_, _ = rand.Read(o.secret)
	}

	o.looks.SetClock(o.now)
	o.codes.SetClock(o.now)

	if h.Profiles != nil {
		h.Profiles.unclaimed = o.Load
	}

	return o
}

// Load reads the proven claims. It runs at start, after each change, and
// every hour in case one of those failed.
func (o *Owners) Load(ctx context.Context) error {
	o.loading.Lock()
	defer o.loading.Unlock()

	list, err := o.repo.ProvedOwners(ctx)
	if err != nil {
		return err
	}

	m := make(map[uint32][]store.ProvedOwner, len(list))
	for _, p := range list {
		m[p.ServiceID] = append(m[p.ServiceID], p)
	}

	o.mu.Lock()
	o.proved = m
	o.mu.Unlock()

	return nil
}

// Confirmed says who confirmed a service's page: a domain, and since when.
// It is false after the service's status page moved to another domain, since
// the claim says nothing about that one.
func (o *Owners) Confirmed(id uint32) (domain string, at time.Time, ok bool) {
	o.mu.RLock()
	list := o.proved[id]
	o.mu.RUnlock()

	if len(list) == 0 {
		return "", time.Time{}, false
	}

	svc, _ := o.byID(id)

	for _, p := range list {
		if p.Domain == svc.Domain {
			return p.Domain, p.At, true
		}
	}

	return "", time.Time{}, false
}

// claim is the person's proven claim to the service as it counts today. One
// for a domain the service has left behind is reported as old.
func (o *Owners) claim(ctx context.Context, s *Session, svc OwnedService) (c store.OwnerClaim, ok, old bool, err error) {
	c, ok, err = o.repo.OwnerClaimOf(ctx, s.UserID, svc.ID)
	if err != nil || !ok {
		return c, false, false, err
	}

	if c.Domain != svc.Domain {
		return c, false, true, nil
	}

	return c, !c.ProvedAt.IsZero(), false, nil
}

// token is the random-looking part of the value a person puts on a domain. It
// is worked out, not stored, so the page can show it at once and opening the
// page writes nothing. Without the secret nobody can tell another person's.
func (o *Owners) token(user uint64, svc OwnedService) string {
	m := hmac.New(sha256.New, o.secret)
	fmt.Fprintf(m, "owner claim|%d|%d|%s", user, svc.ID, svc.Domain)

	return hex.EncodeToString(m.Sum(nil)[:16])
}

// check looks for the value, and stores a claim once it was found. A claim to
// the domain the service had before gives way to it.
func (o *Owners) check(ctx context.Context, s *Session, svc OwnedService, old bool) (proof.Result, error) {
	if !o.looks.Allow(idText(s.UserID)) {
		return proof.Result{}, errOwnerSoon
	}

	token := o.token(s.UserID, svc)

	r, err := o.look(ctx, svc.Domain, token)
	if err != nil {
		return r, errOwnerBusy
	}

	if r.Found == proof.None {
		return r, nil
	}

	if old {
		if _, err := o.repo.DropOwnerClaim(ctx, s.UserID, svc.ID); err != nil {
			return r, err
		}
	}

	stop, err := proof.NewToken()
	if err != nil {
		return r, err
	}

	if err := o.repo.StartOwnerClaim(ctx, s.UserID, svc.ID, svc.Domain, token, stop, o.now()); err != nil {
		return r, err
	}

	c, _, err := o.repo.OwnerClaimOf(ctx, s.UserID, svc.ID)
	if err != nil {
		return r, err
	}

	if err := o.repo.ProveOwner(ctx, c.ID, string(r.Found), o.now()); err != nil {
		return r, err
	}

	o.h.audit(ctx, s, ActOwnerProved, targetOwned, uint64(svc.ID), svc.Name, nil)
	o.h.track(s, "owner_proved", map[string]any{"by": string(r.Found)})

	return r, o.Load(ctx)
}

// correction is a form somebody sent.
type correction struct{ Field, Value, Source string }

func (c correction) check() error {
	switch {
	case correctionLabel(c.Field) == "":
		return errOwnerField
	case c.Value == "" || utf8.RuneCountInString(c.Value) > ownerTextMax:
		return errOwnerValue
	case !publicPage(c.Source):
		return errOwnerSource
	}

	return nil
}

// publicPage reports whether an address looks like a page anyone can open. We
// never fetch it: a person opens it to compare.
func publicPage(raw string) bool {
	if len(raw) > ownerTextMax || strings.ContainsAny(raw, " \t\r\n\"<>\\") {
		return false
	}

	u, err := url.Parse(raw)

	return err == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" && strings.Contains(strings.Trim(u.Hostname(), "."), ".")
}

func (o *Owners) ask(ctx context.Context, s *Session, svc OwnedService, c store.OwnerClaim, in correction) error {
	if err := in.check(); err != nil {
		return err
	}

	ok, err := o.repo.AddOwnerRequest(ctx, c.ID, in.Field, in.Value, in.Source, ownerOpen, o.now())
	if err != nil {
		return err
	}

	if !ok {
		return errOwnerFull
	}

	o.h.audit(ctx, s, ActOwnerAsked, targetOwned, uint64(svc.ID), svc.Name, nil)
	o.h.track(s, "owner_correction_sent", map[string]any{"field": in.Field})

	return nil
}

func (o *Owners) drop(ctx context.Context, s *Session, svc OwnedService) error {
	ok, err := o.repo.DropOwnerClaim(ctx, s.UserID, svc.ID)
	if err != nil || !ok {
		return err
	}

	o.h.audit(ctx, s, ActOwnerDropped, targetOwned, uint64(svc.ID), svc.Name, nil)

	return o.Load(ctx)
}
