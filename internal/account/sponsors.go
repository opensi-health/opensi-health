package account

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/proof"
	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The sponsors' signs: up to three companies at a time (sponsor.Seats) pay for a
// lit sign with their logo in the city of the home page, for a fixed time. Money buys the sign and
// nothing else: this feature reads no status and has no way to change one, and
// a company that is listed here can't buy it.

// SponsorRepo is the storage it needs. *store.Store implements it.
type SponsorRepo interface {
	SponsorSettings(ctx context.Context) (store.SponsorSettings, error)
	ChangeSponsorSettings(ctx context.Context, c store.SponsorSettings, now time.Time) error
	AddSponsorOrder(ctx context.Context, o store.SponsorOrder, logo []byte) (uint64, error)
	SaveSponsorAsk(ctx context.Context, o store.SponsorOrder, logo []byte) (bool, error)
	NewSponsorCode(ctx context.Context, id uint64, email, code string, until, now time.Time, dayCap, orderCap int) (bool, error)
	DropSponsorCode(ctx context.Context, id uint64, code string, uncount bool) error
	TrySponsorCode(ctx context.Context, id uint64, tries int) (bool, error)
	ApproveSponsorAsk(ctx context.Context, o store.SponsorOrder, logo []byte, now time.Time) (bool, error)
	SaveSponsorCheck(ctx context.Context, o store.SponsorOrder, was time.Time, mail string) (bool, error)
	OwedSponsorMail(ctx context.Context, id uint64, kind string, now time.Time) error
	SponsorOrder(ctx context.Context, id uint64) (store.SponsorOrder, bool, error)
	SponsorByToken(ctx context.Context, token string) (store.SponsorOrder, bool, error)
	SponsorOrders(ctx context.Context, limit int) ([]store.SponsorOrder, error)
	SponsorsToCome(ctx context.Context, test bool, now time.Time) ([]store.SponsorOrder, error)
	SponsorLogo(ctx context.Context, logoID string) ([]byte, bool, error)
	AnswerSponsor(ctx context.Context, o store.SponsorOrder, state, reason, mail string, now time.Time) (bool, error)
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
	sponsorAsksHour  = 10      // from one address
	sponsorAsksSite  = 30      // from one place in a day
	sponsorAsksDay   = 200     // from everybody
	sponsorTries     = 20      // forms, checkouts and looks at a payment, per order and hour
	sponsorTriesFrom = 40      // the same from one address, for all orders
	sponsorList      = 100
	// A code is good for sponsorCodeFor and for sponsorCodeTries tries. An
	// order gets sponsorCodesOrder of them and all orders sponsorCodesDay in a
	// UTC day. In a day sponsorCodesTo go to one domain, which bounds the
	// guesses at one too, and sponsorCodesFrom are asked for from one place.
	sponsorCodeFor    = 30 * time.Minute
	sponsorCodeTries  = 5
	sponsorCodesOrder = 4
	sponsorCodesDay   = 8
	sponsorCodesTo    = 5
	sponsorCodesFrom  = 8
	// sponsorFresh is how old the last look at a website may be when its
	// sponsor goes to pay.
	sponsorFresh = time.Hour
	// sponsorPayIn is how long a sponsor whose sign can go up may pay the price
	// they were told.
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
	errSponsorOff      = httpx.NotFound("We take no sponsors at this moment.")
	errSponsorName     = httpx.BadRequest("Type the name of your company or product, in up to 40 characters. No address.")
	errSponsorURL      = httpx.BadRequest("Type the address of your website. It starts with https:// and has a name, like https://acme.com.")
	errSponsorEmail    = httpx.BadRequest("Type an email address you can read.")
	errSponsorLength   = httpx.BadRequest("Pick how long the sign should be up.")
	errSponsorLogo     = httpx.BadRequest("Pick a file with your logo.")
	errSponsorLarge    = httpx.Error{Code: http.StatusRequestEntityTooLarge, Message: "The file is over 2 MB. Go back and pick a smaller one."}
	errSponsorAgree    = httpx.BadRequest("Tick the box above the button: we need to know that the logo is yours to use.")
	errSponsorCode     = httpx.BadRequest("That code is not right. Check the email, or have a new code sent.")
	errSponsorOldCode  = httpx.BadRequest("That code can’t be used any more. Have a new one sent.")
	errSponsorNoMail   = httpx.TooMany("We can’t send another code today. Show us the website is yours with a line on its home page or in its DNS, below.")
	errSponsorNotSent  = httpx.Error{Code: http.StatusBadGateway, Message: "The email with your code did not go out. Try again in a few minutes, or show it with a line on your website or in its DNS, below."}
	errSponsorOneByOne = httpx.TooMany("We are still checking a website for you. Please wait until that is done.")
	errSponsorDone     = httpx.Error{Code: http.StatusConflict, Message: "That is done already."}
	errSponsorOften    = httpx.TooMany("That is a lot of asks from one place. Please try again in an hour.")
	errSponsorBusy     = httpx.TooMany("Many people have asked today. Please try again tomorrow.")
	errSponsorMoved    = httpx.Error{Code: http.StatusConflict, Message: "The dates changed while this page was open. Look at the new ones, then go on."}
	errSponsorTries    = httpx.TooMany("That is a lot of tries. Please wait an hour.")
	errSponsorPay      = httpx.Error{Code: http.StatusBadGateway, Message: "The payment page did not open. Nothing was charged. Please try again in a few minutes."}
	errSponsorGone     = httpx.NotFound("That sponsor is not here any more.")
	errSponsorAnswer   = httpx.Error{Code: http.StatusConflict, Message: "Somebody answered that one already."}
	errSponsorReason   = httpx.BadRequest("Say why, in up to 300 characters. They read it.")
	errSponsorBare     = httpx.BadRequest("It has no name or no logo yet. They add both on their page.")
	errSponsorUp       = httpx.Error{Code: http.StatusConflict, Message: "Your sign is up already or over, so it can’t be taken back any more."}
	errSponsorDown     = httpx.Error{Code: http.StatusConflict, Message: "That sign is not up and not planned any more."}
	errSponsorPrice    = httpx.BadRequest("Type each price as a whole number, from 1 to 100,000.")
	errSponsorCoin     = httpx.BadRequest("Pick one of the currencies in the list.")
	errSponsorPressed  = httpx.Error{Code: http.StatusConflict, Message: "That refund was pressed already."}
	errSponsorMode     = httpx.Error{Code: http.StatusConflict, Message: "That was paid in the other mode of Dodo Payments, test or live. Switch back to refund it."}
)

// errSponsorSite is a check that did not pass, as an answer to a form.
func errSponsorSite(p *sponsor.Problem) error {
	if p.Fault == sponsor.Unsure {
		return httpx.Error{Code: http.StatusServiceUnavailable, Message: p.Text}
	}

	return httpx.BadRequest(p.Text)
}

// SponsorsDeps is what the feature is built from, beside the handlers.
type SponsorsDeps struct {
	Repo SponsorRepo
	// Contact is CONTACT_EMAIL: where the operators hear of a sign that went up,
	// and where a sponsor's answer to an email goes.
	Contact string
	// Check looks at a sponsor's website, name and logo.
	Check *sponsor.Checker
	// Proof reports whether a website has the owner's value of this key in its
	// DNS or in its file for it.
	Proof func(ctx context.Context, host, key string) bool
	// Trusted reports whether a website that fails can be at fault, and not our
	// own connection.
	Trusted func(now time.Time) bool
}

// Sponsors is the feature. It holds the settings and the signs that are up or
// to come in memory, so that no page waits for the database to show one.
type Sponsors struct {
	h       *Handlers
	repo    SponsorRepo
	contact string
	check   *sponsor.Checker
	proof   func(ctx context.Context, host, key string) bool
	trusted func(now time.Time) bool
	now     func() time.Time
	limits  sponsorLimits

	// Budget takes one of the day's emails from the cap all mail shares, and
	// CodeBudget one for a code, which anybody can ask for and so gets less of
	// it; nil takes none.
	Budget, CodeBudget func(ctx context.Context) (giveBack func(), ok bool)

	loading sync.Mutex
	mu      sync.RWMutex
	set     store.SponsorSettings
	live    []store.SponsorOrder

	mail ownerMail

	working sync.Mutex
	looked  map[uint64]time.Time // when a refund under way was last asked about
	// uncounted is when a website was last looked at while our own connection
	// was bad.
	uncounted map[uint64]time.Time
	lit       map[uint64]bool // signs whose email to the operators is owed or sent

	busy    sync.Mutex
	running map[string]bool // visitors for whom a website is being checked
}

// sponsorLimits count what visitors ask for.
type sponsorLimits struct {
	asks, asksDay, all, tries, triesFrom, codesTo, codesFrom *httpx.Limiter
}

func newSponsorLimits(now func() time.Time) sponsorLimits {
	per := func(n int, d time.Duration) *httpx.Limiter {
		l := httpx.NewLimiter(n, d)
		l.SetClock(now)

		return l
	}

	return sponsorLimits{
		asks: per(sponsorAsksHour, time.Hour), asksDay: per(sponsorAsksSite, 24*time.Hour), all: per(sponsorAsksDay, 24*time.Hour),
		tries: per(sponsorTries, time.Hour), triesFrom: per(sponsorTriesFrom, time.Hour),
		codesTo: per(sponsorCodesTo, 24*time.Hour), codesFrom: per(sponsorCodesFrom, 24*time.Hour),
	}
}

// try counts a form or a checkout, by its order and by who sends it.
func (l sponsorLimits) try(id uint64, ip string) error {
	if !l.triesFrom.AllowFrom(ip) || !l.tries.Allow(idText(id)) {
		return errSponsorTries
	}

	return nil
}

// alone lets each visitor have one website checked at a time, so that nobody
// takes the turns of everybody. done has to be called.
func (s *Sponsors) alone(ip string) (done func(), err error) {
	who := httpx.Network(ip)

	s.busy.Lock()
	defer s.busy.Unlock()

	if s.running[who] {
		return nil, errSponsorOneByOne
	}

	s.running[who] = true

	return func() {
		s.busy.Lock()
		defer s.busy.Unlock()

		delete(s.running, who)
	}, nil
}

// NewSponsors builds the feature.
func NewSponsors(h *Handlers, d SponsorsDeps) *Sponsors {
	s := &Sponsors{
		h: h, repo: d.Repo, contact: LettersTo(h.caps, d.Contact), check: d.Check, proof: d.Proof, trusted: d.Trusted,
		now:    func() time.Time { return h.d.Now().UTC().Truncate(time.Millisecond) },
		looked: map[uint64]time.Time{}, uncounted: map[uint64]time.Time{}, lit: map[uint64]bool{}, running: map[string]bool{},
	}
	s.limits = newSponsorLimits(s.now)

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

// Signs are the sponsors whose signs are lit, by their places. One that was
// bought in test mode shows to operators only, and one that is dark for its
// website or for looks that could not tell to nobody: it keeps its place, dark.
func (s *Sponsors) Signs(admin bool) []store.SponsorOrder {
	set, live := s.book()
	if !set.On || (s.testing() && !admin) {
		return nil
	}

	return slices.DeleteFunc(sponsor.Lit(live, s.now()), sponsor.IsDark)
}

// sponsorAsk is the form as it was typed.
type sponsorAsk struct{ URL, Email, Length string }

// read checks the form and turns it into an order, before anything is asked of
// the website.
func (s *Sponsors) read(in sponsorAsk) (store.SponsorOrder, error) {
	o := store.SponsorOrder{Length: in.Length}

	var ok bool

	if o.URL, ok = sponsorSite(in.URL); !ok {
		return o, errSponsorURL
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

func sponsorHost(site string) string {
	u, err := url.Parse(site)
	if err != nil {
		return ""
	}

	return strings.ToLower(u.Hostname())
}

// tracked names the service we show at a sponsor's address, if it is one.
func (s *Sponsors) tracked(site string) (string, bool) {
	name, own, ok := s.check.Tracked(sponsorHost(site))

	return name, own && ok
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
	u.Host, u.Fragment, u.RawFragment, u.RawQuery, u.ForceQuery = host, "", "", "", false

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

// ask checks a website and stores the ask, with the name and the logo that the
// website gives itself. Whoever asked finishes it on the order's own page.
func (s *Sponsors) ask(ctx context.Context, ip string, in sponsorAsk) (store.SponsorOrder, error) {
	o, err := s.read(in)
	if err != nil {
		return o, err
	}

	if !s.limits.asks.AllowFrom(ip) || !s.limits.asksDay.Allow(httpx.Site(ip)) {
		return o, errSponsorOften
	}

	done, err := s.alone(ip)
	if err != nil {
		return o, err
	}
	defer done()

	site, p := s.check.Look(ctx, o.URL)
	if p != nil {
		return o, errSponsorSite(p)
	}

	if !s.limits.all.Allow("") {
		return o, errSponsorBusy
	}

	logo := s.check.FindLogo(ctx, site)
	o.URL, o.LogoID = site.URL, logoID(logo)

	if sponsorName(site.Name) && s.check.NameProblem(site, site.Name) == nil {
		o.Name = site.Name
	}

	if o.ProofKey, err = proof.NewToken(); err != nil {
		return o, err
	}

	key := make([]byte, 20)
	if _, err := rand.Read(key); err != nil {
		return o, err
	}

	o.Token, o.CreatedAt, o.CheckedAt, o.Test = hex.EncodeToString(key), s.now(), s.now(), s.testing()

	if o.ID, err = s.repo.AddSponsorOrder(ctx, o, logo); err != nil {
		return o, err
	}

	// The page says what to do when no code could be sent.
	if sponsor.MailProves(o.Email, site.Host) {
		if err := s.sendCode(ctx, ip, o, o.Email); err != nil {
			s.h.d.Logger.Errorf("sponsors: the code of order %d: %v", o.ID, err)
		}
	}

	return o, nil
}

// logoID names a picture of ours by what is in it.
func logoID(logo []byte) string {
	if len(logo) == 0 {
		return ""
	}

	sum := sha256.Sum256(logo)

	return hex.EncodeToString(sum[:12])
}

// sendCode emails a code to an address that would prove the website. It goes out
// at once: somebody waits for it.
func (s *Sponsors) sendCode(ctx context.Context, ip string, o store.SponsorOrder, email string) error {
	domain, _ := netguard.Domain(sponsorHost(o.URL))
	if !s.h.caps.Delivers() || !s.limits.codesFrom.Allow(httpx.Site(ip)) || !s.limits.codesTo.Allow(domain) {
		return errSponsorNoMail
	}

	giveBack := func() {}

	if s.CodeBudget != nil {
		back, ok := s.CodeBudget(ctx)
		if !ok {
			return errSponsorNoMail
		}

		giveBack = back
	}

	code, now := newCode(), s.now()
	sum := codeSum(o, email, code)

	ok, err := s.repo.NewSponsorCode(ctx, o.ID, email, sum, now.Add(sponsorCodeFor), now, sponsorCodesDay, sponsorCodesOrder)
	if err != nil || !ok {
		giveBack()

		if err == nil {
			err = errSponsorNoMail
		}

		return err
	}

	err = s.h.Mailer.Send(ctx, s.codeLetter(o, email, code, now))
	if err == nil {
		return nil
	}

	var refused *Refused

	surely := errors.As(err, &refused)
	if surely {
		giveBack()
	}

	s.h.d.Logger.Errorf("sponsors: the code of order %d: %v", o.ID, errors.Join(err, s.repo.DropSponsorCode(context.WithoutCancel(ctx), o.ID, sum, surely)))

	return errSponsorNotSent
}

// codeSum is what is kept of a code. It holds the address too: a code counts for
// the one it was sent to.
func codeSum(o store.SponsorOrder, email, code string) string {
	return codeHash(o.Token+" "+email, code)
}

// proved finds out how the sender shows that the website is theirs: by the code
// they typed, or by the value on the website.
func (s *Sponsors) proved(ctx context.Context, o store.SponsorOrder, site sponsor.Site, code string) (string, error) {
	if code = typedCode(code); code != "" {
		// The website may lead elsewhere since the code was sent.
		if o.Code == "" || !s.now().Before(o.CodeUntil) || !sponsor.MailProves(o.Email, site.Host) {
			return "", errSponsorOldCode
		}

		if ok, err := s.repo.TrySponsorCode(ctx, o.ID, sponsorCodeTries); err != nil || !ok {
			if err == nil {
				err = errSponsorOldCode
			}

			return "", err
		}

		if subtle.ConstantTimeCompare([]byte(codeSum(o, o.Email, code)), []byte(o.Code)) != 1 {
			return "", errSponsorCode
		}

		return "email", nil
	}

	if site.Holds(proof.Value(o.ProofKey)) || s.proof(ctx, site.Host, o.ProofKey) {
		return "site", nil
	}

	if o.Code != "" {
		return "", httpx.BadRequest("Type the code we sent to " + o.Email + ", or put the line below on " + site.Host + ".")
	}

	return "", httpx.BadRequest("We don’t see the line on " + site.Host + " yet. Put it in the head of the home page, then press the button again.")
}

// sponsorRest is the form on the page of an ask that is not finished.
type sponsorRest struct {
	Name, Code string
	Agree      bool
}

// finish takes the rest of an ask. When all of it passes the sign can be paid,
// and nobody has to look.
func (s *Sponsors) finish(ctx context.Context, ip string, o store.SponsorOrder, in sponsorRest, file []byte) error {
	if err := s.limits.try(o.ID, ip); err != nil {
		return err
	}

	done, err := s.alone(ip)
	if err != nil {
		return err
	}
	defer done()

	o.Name = strings.Join(strings.Fields(in.Name), " ")

	switch {
	case !sponsorName(o.Name):
		return errSponsorName
	case len(file) == 0 && o.LogoID == "":
		return errSponsorLogo
	case !in.Agree:
		return errSponsorAgree
	}

	var logo []byte

	if len(file) > 0 {
		if logo, err = sponsor.Logo(file); err != nil {
			return httpx.BadRequest(capital(err.Error()) + ".")
		}

		if p := s.check.LogoProblem(logo); p != nil {
			return errSponsorSite(p)
		}

		o.LogoID = logoID(logo)
	}

	site, p := s.check.Still(ctx, o.URL)
	if p != nil {
		return errSponsorSite(p)
	}

	if p := s.check.NameProblem(site, o.Name); p != nil {
		return errSponsorSite(p)
	}

	how, err := s.proved(ctx, o, site, in.Code)
	if err != nil {
		// What is right so far stays, so that nobody sends a logo twice.
		if _, e := s.repo.SaveSponsorAsk(ctx, o, logo); e != nil {
			return e
		}

		return err
	}

	o.URL, o.CheckedAt, o.Proved = site.URL, s.now(), how

	ok, err := s.repo.ApproveSponsorAsk(ctx, o, logo, o.CheckedAt)
	if err == nil && !ok {
		err = errSponsorDone
	}

	return err
}

// byHandProof is how the website of an order counts that an operator said yes to.
const byHandProof = "hand"

// lookAgain checks the website of an order again, with the checker's Still or
// its Again. It is nil when all is well.
func (s *Sponsors) lookAgain(ctx context.Context, o store.SponsorOrder, look func(context.Context, string) (sponsor.Site, *sponsor.Problem)) *sponsor.Problem {
	// An operator's yes stands, but nobody whose status we show may pay us.
	if o.Proved == byHandProof {
		if name, ok := s.tracked(o.URL); ok {
			return &sponsor.Problem{Fault: sponsor.Refused, Text: "We track " + name + " now, and nobody whose status we show can pay us."}
		}

		return nil
	}

	_, p := look(ctx, o.URL)

	return p
}

// payBy is when the price an approved sponsor was told runs out.
func payBy(o store.SponsorOrder) time.Time { return o.AnsweredAt.Add(sponsorPayIn) }

// Prune deletes the asks that nobody paid for, once a day.
func (s *Sponsors) Prune(ctx context.Context) (int64, error) {
	return s.repo.PruneSponsors(ctx, s.now().Add(-sponsorForget))
}
