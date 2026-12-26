package account

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The sponsor's sign: one company at a time pays for a lit sign with its logo
// in the city of the home page, for a fixed time. Money buys the sign and
// nothing else: this feature reads no status and has no way to change one, and
// a company that is listed here can't buy it.

// SponsorRepo is the storage it needs. *store.Store implements it.
type SponsorRepo interface {
	SponsorSettings(ctx context.Context) (store.SponsorSettings, error)
	ChangeSponsorSettings(ctx context.Context, c store.SponsorSettings, now time.Time) error
	AddSponsorOrder(ctx context.Context, o store.SponsorOrder, logo []byte, mail string) (uint64, error)
	SponsorOrder(ctx context.Context, id uint64) (store.SponsorOrder, bool, error)
	SponsorByToken(ctx context.Context, token string) (store.SponsorOrder, bool, error)
	SponsorOrders(ctx context.Context, limit int) ([]store.SponsorOrder, error)
	SponsorsToCome(ctx context.Context, test bool, now time.Time) ([]store.SponsorOrder, error)
	SponsorLogo(ctx context.Context, logoID string) ([]byte, bool, error)
	AnswerSponsor(ctx context.Context, id uint64, state, reason, mail string, now time.Time) (bool, error)
	OpenedSponsorCheckout(ctx context.Context, c store.SponsorCheckout) error
	SponsorCheckout(ctx context.Context, sessionID string) (store.SponsorCheckout, bool, error)
	ChangeSponsors(ctx context.Context, orderID uint64, pay *store.SponsorPayment, now time.Time,
		decide func(store.SponsorBook) (store.SponsorChange, error)) (bool, error)
	SponsorPayments(ctx context.Context, orders []uint64) ([]store.SponsorPayment, error)
	SponsorRefunds(ctx context.Context, orders []uint64) ([]store.SponsorRefund, error)
	OpenSponsorRefunds(ctx context.Context) ([]store.SponsorRefund, error)
	SponsorRefund(ctx context.Context, id uint64) (store.SponsorRefund, store.SponsorPayment, bool, error)
	PressSponsorRefund(ctx context.Context, id uint64, now time.Time) (bool, error)
	MoveSponsorRefund(ctx context.Context, r store.SponsorRefund, from []string, mail string, now time.Time) (bool, error)
	SponsorMailsDue(ctx context.Context, limit int) ([]store.SponsorMail, error)
	TakeSponsorMail(ctx context.Context, id uint64, now time.Time) (bool, error)
	ReleaseSponsorMail(ctx context.Context, id uint64) error
	SponsorMailsSince(ctx context.Context, since time.Time) (int, error)
	PruneSponsors(ctx context.Context, before time.Time) (int64, error)
}

var _ SponsorRepo = (*store.Store)(nil)

// Limits.
const (
	sponsorNameMax   = 40
	sponsorURLMax    = 300
	sponsorReasonMax = 300
	sponsorPriceMax  = 100_000 // of any one price, in whole units
	sponsorAsksHour  = 5       // from one address
	sponsorAsksDay   = 40      // from everybody
	sponsorTries     = 12      // checkouts and looks at a payment, per order and hour
	sponsorList      = 100
	// sponsorPayIn is how long an approved sponsor can pay the price they
	// were told.
	sponsorPayIn = 14 * 24 * time.Hour
	// sponsorForget is after how long an ask that nobody paid for is deleted.
	sponsorForget = 90 * 24 * time.Hour
	// sponsorRefundIn is how long after a payment Dodo Payments takes a refund
	// of it, from its page on refunds, read on 25 December 2026.
	sponsorRefundIn = 30 * 24 * time.Hour
)

// sponsorLengths are the lengths in the order of the page.
var sponsorLengths = []struct{ Key, Name string }{
	{sponsor.Week, "1 week"}, {sponsor.Month, "1 month"}, {sponsor.Secured, "1 secured week"},
}

func sponsorLength(key string) string {
	for _, l := range sponsorLengths {
		if l.Key == key {
			return l.Name
		}
	}

	return ""
}

// sponsorCurrencies are those a price that we name can be in: Dodo Payments
// takes no other for a product with a changeable price (read on 25 December
// 2026).
var sponsorCurrencies = []struct{ Code, Sign string }{{"USD", "$"}, {"EUR", "€"}, {"GBP", "£"}}

// money writes an amount in the smallest unit of its currency: "$1,029",
// "€7.50", "CHF 7.50".
func money(n int, currency string) string {
	sign := currency + " "
	for _, c := range sponsorCurrencies {
		if c.Code == currency {
			sign = c.Sign
		}
	}

	out := sign + grouped(n/100)
	if n%100 != 0 {
		out += fmt.Sprintf(".%02d", n%100)
	}

	return out
}

// Answers a form gets.
var (
	errSponsorOff     = httpx.NotFound("We take no sponsors at this moment.")
	errSponsorName    = httpx.BadRequest("Type the name of your company or product, in up to 40 characters. No address.")
	errSponsorURL     = httpx.BadRequest("Type the address of your website. It starts with https:// and has a name, like https://acme.com.")
	errSponsorEmail   = httpx.BadRequest("Type an email address we can answer at.")
	errSponsorLength  = httpx.BadRequest("Pick how long the sign should be up.")
	errSponsorLogo    = httpx.BadRequest("Pick a file with your logo.")
	errSponsorAgree   = httpx.BadRequest("Tick the box under the form: we need to know that the logo is yours to use.")
	errSponsorOften   = httpx.TooMany("That is a lot of asks from one place. Please try again in an hour.")
	errSponsorBusy    = httpx.TooMany("Many people have asked today. Please try again tomorrow.")
	errSponsorMoved   = httpx.Error{Code: http.StatusConflict, Message: "The dates changed while this page was open. Look at the new ones, then go on."}
	errSponsorTries   = httpx.TooMany("That is a lot of tries. Please wait an hour.")
	errSponsorPay     = httpx.Error{Code: http.StatusBadGateway, Message: "The payment page did not open. Nothing was charged. Please try again in a few minutes."}
	errSponsorGone    = httpx.NotFound("That sponsor is not here any more.")
	errSponsorAnswer  = httpx.Error{Code: http.StatusConflict, Message: "Somebody answered that one already."}
	errSponsorReason  = httpx.BadRequest("Say why, in up to 300 characters. They read it.")
	errSponsorDown    = httpx.Error{Code: http.StatusConflict, Message: "That sign is not up and not planned any more."}
	errSponsorPrice   = httpx.BadRequest("Type each price as a whole number, from 1 to 100,000.")
	errSponsorCoin    = httpx.BadRequest("Pick one of the currencies in the list.")
	errSponsorPressed = httpx.Error{Code: http.StatusConflict, Message: "That refund was pressed already."}
	errSponsorMode    = httpx.Error{Code: http.StatusConflict, Message: "That was paid in the other mode of Dodo Payments, test or live. Switch back to refund it."}
)

func errSponsorListed(name string) error {
	return httpx.BadRequest("We track " + name + ", so it can’t sponsor the city: nobody whose status we show can pay us.")
}

// SponsorsDeps is what the feature is built from, beside the handlers.
type SponsorsDeps struct {
	Repo SponsorRepo
	// Contact is CONTACT_EMAIL: where the operators hear of an ask, and where
	// a sponsor's answer to an email goes.
	Contact string
	// Listed names the service we show whose own domain a host is under.
	Listed func(ctx context.Context, host string) (name string, ok bool)
}

// Sponsors is the feature. It holds the settings and the signs that are up or
// to come in memory, so that no page waits for the database to show one.
type Sponsors struct {
	h       *Handlers
	repo    SponsorRepo
	contact string
	listed  func(ctx context.Context, host string) (string, bool)
	now     func() time.Time
	asks    *httpx.Limiter
	all     *httpx.Limiter
	tries   *httpx.Limiter

	// Budget takes one of the day's emails from the cap all mail shares; nil
	// takes none.
	Budget func(ctx context.Context) (giveBack func(), ok bool)

	loading sync.Mutex
	mu      sync.RWMutex
	set     store.SponsorSettings
	live    []store.SponsorOrder

	mail ownerMail
}

// NewSponsors builds the feature.
func NewSponsors(h *Handlers, d SponsorsDeps) *Sponsors {
	s := &Sponsors{
		h: h, repo: d.Repo, contact: LettersTo(h.caps, d.Contact), listed: d.Listed,
		now:  func() time.Time { return h.d.Now().UTC().Truncate(time.Millisecond) },
		asks: httpx.NewLimiter(sponsorAsksHour, time.Hour), all: httpx.NewLimiter(sponsorAsksDay, 24*time.Hour), tries: httpx.NewLimiter(sponsorTries, time.Hour),
	}

	for _, l := range []*httpx.Limiter{s.asks, s.all, s.tries} {
		l.SetClock(s.now)
	}

	if h.Billing != nil {
		h.Billing.single = s.event
	}

	return s
}

// Load reads the settings and the signs: at start, after each change, and
// every minute, since another instance may have changed them.
func (s *Sponsors) Load(ctx context.Context) error {
	s.loading.Lock()
	defer s.loading.Unlock()

	set, err := s.repo.SponsorSettings(ctx)
	if err != nil {
		return err
	}

	live, err := s.repo.SponsorsToCome(ctx, s.testing(), s.now())
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.set, s.live = set, live
	s.mu.Unlock()

	return nil
}

func (s *Sponsors) book() (store.SponsorSettings, []store.SponsorOrder) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.set, s.live
}

// changed reads everything again after a change. When that fails the change
// stands all the same, and the next minute shows it.
func (s *Sponsors) changed(ctx context.Context) {
	if err := s.Load(ctx); err != nil {
		s.h.d.Logger.Errorf("sponsors: %v", err)
	}
}

func (s *Sponsors) testing() bool { return s.h.Billing != nil && s.h.Billing.DodoTesting() }

func (s *Sponsors) product() string {
	if s.h.Billing == nil || !s.h.Billing.dodoReady() {
		return ""
	}

	return s.h.Billing.cfg.DodoProductSponsor
}

// Sells reports whether somebody can ask for the sign now. In Dodo's test mode
// only an operator can, to try it.
func (s *Sponsors) Sells(admin bool) bool {
	set, _ := s.book()

	return set.On && s.product() != "" && (admin || !s.testing())
}

// Sign is the sponsor whose sign is lit. A sign that was bought in test mode
// shows to operators only.
func (s *Sponsors) Sign(admin bool) (store.SponsorOrder, bool) {
	set, live := s.book()
	if !set.On || (s.testing() && !admin) {
		return store.SponsorOrder{}, false
	}

	return sponsor.Up(live, s.now())
}

// sponsorAsk is the form as it was typed.
type sponsorAsk struct{ Name, URL, Email, Length string }

// read checks the form and turns it into an order, all but its logo.
func (s *Sponsors) read(ctx context.Context, in sponsorAsk) (store.SponsorOrder, error) {
	o := store.SponsorOrder{Name: strings.Join(strings.Fields(in.Name), " "), Length: in.Length}

	if !sponsorName(o.Name) {
		return o, errSponsorName
	}

	var ok bool

	if o.URL, ok = sponsorSite(in.URL); !ok {
		return o, errSponsorURL
	}

	if name, ok := s.tracked(ctx, o.URL); ok {
		return o, errSponsorListed(name)
	}

	if o.Email, ok = NormalizeEmail(in.Email); !ok {
		return o, errSponsorEmail
	}

	if sponsor.Days(o.Length) == 0 {
		return o, errSponsorLength
	}

	set, _ := s.book()
	o.Price, o.Currency = 100*sponsor.Price(set, o.Length), set.Currency

	return o, nil
}

// tracked names the service we show at a sponsor's address, if it is one.
func (s *Sponsors) tracked(ctx context.Context, site string) (string, bool) {
	u, err := url.Parse(site)
	if err != nil || s.listed == nil {
		return "", false
	}

	return s.listed(ctx, strings.ToLower(u.Hostname()))
}

// sponsorName reports whether a name can stand on a page and in the subject of
// an email.
func sponsorName(s string) bool {
	if n := utf8.RuneCountInString(s); n < 2 || n > sponsorNameMax || strings.Contains(s, "://") || strings.ContainsAny(s, "<>\\") {
		return false
	}

	letters := false

	for _, r := range s {
		if !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) {
			return false
		}

		letters = letters || unicode.IsLetter(r) || unicode.IsDigit(r)
	}

	return letters
}

// sponsorSite is the address a sign opens. Only a public website will do.
func sponsorSite(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}

	if len(raw) > sponsorURLMax || strings.ContainsFunc(raw, func(r rune) bool {
		return r <= ' ' || r >= unicode.MaxASCII || strings.ContainsRune("\"'<>\\`{}|", r)
	}) {
		return "", false
	}

	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" {
		return "", false
	}

	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	u.Host, u.Fragment, u.RawFragment = host, "", ""

	if _, err := netip.ParseAddr(host); err == nil || !strings.Contains(host, ".") || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return "", false
	}

	// An ending of digits alone is an address of a machine in another form.
	if end := host[strings.LastIndex(host, ".")+1:]; strings.Trim(end, "0123456789") == "" {
		return "", false
	}

	// Some characters grow when they are written out.
	site := u.String()

	return site, len(site) <= sponsorURLMax
}

// ask stores one, and answers with the link to its page.
func (s *Sponsors) ask(ctx context.Context, ip string, in sponsorAsk, file []byte) (store.SponsorOrder, error) {
	o, err := s.read(ctx, in)
	if err != nil {
		return o, err
	}

	if len(file) == 0 {
		return o, errSponsorLogo
	}

	// The limits come before the picture: reading one costs the most.
	if !s.asks.AllowFrom(ip) {
		return o, errSponsorOften
	}

	logo, err := sponsor.Logo(file)
	if err != nil {
		msg := err.Error()

		return o, httpx.BadRequest(strings.ToUpper(msg[:1]) + msg[1:] + ".")
	}

	if !s.all.Allow("") {
		return o, errSponsorBusy
	}

	sum := sha256.Sum256(logo)
	o.LogoID = hex.EncodeToString(sum[:12])

	key := make([]byte, 20)
	if _, err := rand.Read(key); err != nil {
		return o, err
	}

	o.Token, o.CreatedAt, o.Test = hex.EncodeToString(key), s.now(), s.testing()
	o.ID, err = s.repo.AddSponsorOrder(ctx, o, logo, "asked")

	return o, err
}

// payBy is when the price an approved sponsor was told runs out.
func payBy(o store.SponsorOrder) time.Time { return o.AnsweredAt.Add(sponsorPayIn) }

// Prune deletes the asks that nobody paid for, once a day.
func (s *Sponsors) Prune(ctx context.Context) (int64, error) {
	return s.repo.PruneSponsors(ctx, s.now().Add(-sponsorForget))
}
