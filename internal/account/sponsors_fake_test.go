package account

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
)

// sponsorFake keeps what the store keeps, with its rules: a payment and an
// email once, a state that moves only from where it stood.
type sponsorFake struct {
	set       store.SponsorSettings
	orders    []store.SponsorOrder
	logos     map[string][]byte
	checkouts map[string]store.SponsorCheckout
	payments  []store.SponsorPayment
	refunds   []store.SponsorRefund
	mails     []store.SponsorMail
	taken     map[uint64]time.Time
	tries     map[uint64]int
	codes     int
	down      error
}

func newSponsorFake() *sponsorFake {
	return &sponsorFake{
		set:   store.SponsorSettings{On: true, Currency: "USD", Week: 29, Month: 99, Secure: 1000},
		logos: map[string][]byte{}, checkouts: map[string]store.SponsorCheckout{}, taken: map[uint64]time.Time{}, tries: map[uint64]int{},
	}
}

func (f *sponsorFake) SponsorSettings(context.Context) (store.SponsorSettings, error) {
	return f.set, f.down
}

func (f *sponsorFake) ChangeSponsorSettings(_ context.Context, c store.SponsorSettings, _ time.Time) error {
	f.set = c

	return nil
}

func (f *sponsorFake) mail(m store.SponsorMail) {
	m.ID = uint64(len(f.mails) + 1)
	f.mails = append(f.mails, m)
}

func (f *sponsorFake) AddSponsorOrder(_ context.Context, o store.SponsorOrder, logo []byte) (uint64, error) {
	o.ID, o.State = uint64(len(f.orders)+1), store.SponsorAsked
	f.orders = append(f.orders, o)
	f.logos[o.LogoID] = logo

	return o.ID, nil
}

func (f *sponsorFake) SaveSponsorAsk(_ context.Context, o store.SponsorOrder, logo []byte) (bool, error) {
	at := &f.orders[o.ID-1]
	if at.State != store.SponsorAsked {
		return false, nil
	}

	at.Name = o.Name

	if len(logo) > 0 {
		at.LogoID, f.logos[o.LogoID] = o.LogoID, logo
	}

	return true, nil
}

func (f *sponsorFake) ApproveSponsorAsk(_ context.Context, o store.SponsorOrder, logo []byte, now time.Time) (bool, error) {
	at := &f.orders[o.ID-1]
	if at.State != store.SponsorAsked || len(logo) == 0 && at.LogoID != o.LogoID {
		return false, nil
	}

	o.State, o.AnsweredAt = store.SponsorApproved, now
	*at = o

	if len(logo) > 0 {
		f.logos[o.LogoID] = logo
	}

	return true, nil
}

func (f *sponsorFake) DropSponsorCode(_ context.Context, id uint64, code string, uncount bool) error {
	if o := &f.orders[id-1]; o.Code == code {
		o.Code, o.CodeUntil = "", time.Time{}

		if uncount {
			f.codes--
		}
	}

	return nil
}

func (f *sponsorFake) NewSponsorCode(_ context.Context, id uint64, email, code string, until, _ time.Time, dayCap, _ int) (bool, error) {
	if f.codes >= dayCap {
		return false, nil
	}

	f.codes++
	o := &f.orders[id-1]
	o.Email, o.Code, o.CodeUntil, f.tries[id] = email, code, until, 0

	return true, nil
}

func (f *sponsorFake) TrySponsorCode(_ context.Context, id uint64, tries int) (bool, error) {
	if f.tries[id] >= tries {
		return false, nil
	}

	f.tries[id]++

	return true, nil
}

func (f *sponsorFake) SaveSponsorCheck(_ context.Context, o store.SponsorOrder, was time.Time, mail string) (bool, error) {
	at := &f.orders[o.ID-1]
	if !at.CheckedAt.Equal(was) {
		return false, nil
	}

	at.CheckedAt, at.FailedAt, at.FailedWhy, at.DarkAt, at.Unsure = o.CheckedAt, o.FailedAt, o.FailedWhy, o.DarkAt, o.Unsure

	told := mail == "closed" && slices.ContainsFunc(f.mails, func(m store.SponsorMail) bool {
		return m.OrderID == o.ID && m.Kind == mail && !m.MadeAt.Before(o.FailedAt)
	})

	if mail != "" && !told {
		f.mail(store.SponsorMail{OrderID: o.ID, Kind: mail, MadeAt: o.CheckedAt})
	}

	return true, nil
}

func (f *sponsorFake) OwedSponsorMail(_ context.Context, id uint64, kind string, now time.Time) error {
	if !slices.ContainsFunc(f.mails, func(m store.SponsorMail) bool { return m.OrderID == id && m.Kind == kind }) {
		f.mail(store.SponsorMail{OrderID: id, Kind: kind, MadeAt: now})
	}

	return nil
}

func (f *sponsorFake) SponsorOrder(_ context.Context, id uint64) (store.SponsorOrder, bool, error) {
	if id == 0 || id > uint64(len(f.orders)) {
		return store.SponsorOrder{}, false, nil
	}

	return f.orders[id-1], true, nil
}

func (f *sponsorFake) SponsorByToken(_ context.Context, token string) (store.SponsorOrder, bool, error) {
	for _, o := range f.orders {
		if o.Token == token {
			return o, true, nil
		}
	}

	return store.SponsorOrder{}, false, nil
}

func (f *sponsorFake) SponsorOrders(context.Context, int) ([]store.SponsorOrder, error) {
	out := slices.Clone(f.orders)
	slices.Reverse(out)

	return out, nil
}

func (f *sponsorFake) SponsorsToCome(_ context.Context, test bool, now time.Time) ([]store.SponsorOrder, error) {
	var out []store.SponsorOrder

	for _, o := range f.orders {
		if o.Test == test && o.Paid() && o.End().After(now) {
			out = append(out, o)
		}
	}

	return out, f.down
}

func (f *sponsorFake) SponsorLogo(_ context.Context, id string) ([]byte, bool, error) {
	b, ok := f.logos[id]

	return b, ok, nil
}

func (f *sponsorFake) AnswerSponsor(_ context.Context, as store.SponsorOrder, state, reason, mail string, now time.Time) (bool, error) {
	id := as.ID

	o := &f.orders[id-1]
	if o.State != store.SponsorAsked || o.Name != as.Name || o.LogoID != as.LogoID {
		return false, nil
	}

	o.State, o.Reason, o.AnsweredAt, o.Proved = state, reason, now, as.Proved

	if mail != "" {
		f.mail(store.SponsorMail{OrderID: id, Kind: mail, MadeAt: now})
	}

	return true, nil
}

func (f *sponsorFake) OpenedSponsorCheckout(_ context.Context, c store.SponsorCheckout) error {
	f.checkouts[c.SessionID] = c

	return nil
}

func (f *sponsorFake) SponsorCheckout(_ context.Context, id string) (store.SponsorCheckout, bool, error) {
	c, ok := f.checkouts[id]

	return c, ok, nil
}

func (f *sponsorFake) ChangeSponsors(ctx context.Context, id uint64, pay *store.SponsorPayment, now time.Time,
	decide func(store.SponsorBook) (store.SponsorChange, error)) (bool, error) {
	if pay != nil {
		if slices.ContainsFunc(f.payments, func(p store.SponsorPayment) bool { return p.PaymentID == pay.PaymentID }) {
			return false, nil
		}

		p := *pay
		p.ID = uint64(len(f.payments) + 1)
		f.payments = append(f.payments, p)
	}

	// As in the database, a change that fails leaves nothing of itself behind.
	undo := func() {
		if pay != nil {
			f.payments = f.payments[:len(f.payments)-1]
		}
	}

	if id == 0 || id > uint64(len(f.orders)) {
		return false, errors.New("no such order")
	}

	b := store.SponsorBook{Settings: f.set, Payments: f.payments, Refunds: f.refunds}
	b.Orders, _ = f.SponsorsToCome(ctx, f.orders[id-1].Test, now)

	if !slices.ContainsFunc(b.Orders, func(o store.SponsorOrder) bool { return o.ID == id }) {
		b.Orders = append(b.Orders, f.orders[id-1])
	}

	c, err := decide(b)
	if err == nil && slices.ContainsFunc(c.Dropped, func(id uint64) bool { return f.refunds[id-1].State != store.RefundOwed }) {
		err = errors.New("a refund that was to be dropped is on its way")
	}

	if err != nil {
		undo()

		return false, err
	}

	for _, o := range c.Orders {
		f.orders[o.ID-1] = o
	}

	for _, p := range c.Payments {
		f.payments[p.ID-1] = p
	}

	for _, r := range c.Refunds {
		r.ID, r.State, r.MadeAt = uint64(len(f.refunds)+1), store.RefundOwed, now
		f.refunds = append(f.refunds, r)
	}

	for _, id := range c.Dropped {
		f.refunds[id-1] = store.SponsorRefund{ID: id, State: store.RefundByHand}
	}

	for _, r := range c.Sooner {
		if at := &f.refunds[r.ID-1]; at.State == store.RefundOwed && at.Tries == 0 {
			at.NextAt = r.NextAt
		}
	}

	for _, m := range c.Mails {
		f.mail(m)
	}

	return true, nil
}

func (f *sponsorFake) SponsorPayments(context.Context, []uint64) ([]store.SponsorPayment, error) {
	return f.payments, nil
}

func (f *sponsorFake) SponsorRefunds(_ context.Context, ids []uint64) ([]store.SponsorRefund, error) {
	var out []store.SponsorRefund

	for _, r := range f.refunds {
		if slices.Contains(ids, r.OrderID) {
			out = append(out, r)
		}
	}

	return out, nil
}

func (f *sponsorFake) OpenSponsorRefunds(context.Context) ([]store.SponsorRefund, error) {
	var out []store.SponsorRefund

	for _, r := range f.refunds {
		if r.State != store.RefundDone && r.State != store.RefundByHand {
			out = append(out, r)
		}
	}

	return out, nil
}

func (f *sponsorFake) SponsorRefund(_ context.Context, id uint64) (store.SponsorRefund, store.SponsorPayment, bool, error) {
	if id == 0 || id > uint64(len(f.refunds)) {
		return store.SponsorRefund{}, store.SponsorPayment{}, false, nil
	}

	r := f.refunds[id-1]

	return r, f.payments[r.Payment-1], true, nil
}

func (f *sponsorFake) PressSponsorRefund(_ context.Context, id uint64, now time.Time) (bool, error) {
	r := &f.refunds[id-1]
	if r.State != store.RefundOwed && r.State != store.RefundFailed {
		return false, nil
	}

	r.State, r.Note, r.PressedAt = store.RefundAsked, "", now

	return true, nil
}

func (f *sponsorFake) MoveSponsorRefund(_ context.Context, r store.SponsorRefund, from []string, mail string, _ time.Time) (bool, error) {
	at := &f.refunds[r.ID-1]
	if !slices.Contains(from, at.State) {
		return false, nil
	}

	at.State, at.RefundID, at.Note, at.DoneAt, at.Tries, at.NextAt = r.State, r.RefundID, r.Note, r.DoneAt, r.Tries, r.NextAt

	if mail != "" {
		f.mail(store.SponsorMail{OrderID: r.OrderID, Kind: mail, Ref: r.ID})
	}

	return true, nil
}

func (f *sponsorFake) SponsorMailsDue(_ context.Context, limit int) ([]store.SponsorMail, error) {
	var out []store.SponsorMail

	for _, m := range f.mails {
		if _, ok := f.taken[m.ID]; !ok && len(out) < limit {
			out = append(out, m)
		}
	}

	return out, nil
}

func (f *sponsorFake) TakeSponsorMail(_ context.Context, id uint64, now time.Time) (bool, error) {
	if _, ok := f.taken[id]; ok {
		return false, nil
	}

	f.taken[id] = now

	return true, nil
}

func (f *sponsorFake) ReleaseSponsorMail(_ context.Context, id uint64) error {
	delete(f.taken, id)

	return nil
}

func (f *sponsorFake) SponsorMailsSince(_ context.Context, since time.Time) (n int, err error) {
	for _, at := range f.taken {
		if !at.Before(since) {
			n++
		}
	}

	return n, nil
}

func (f *sponsorFake) PruneSponsors(context.Context, time.Time) (int64, error) { return 0, nil }

// sponsorDodo is Dodo Payments as far as a sponsor meets it: a product whose
// price the checkout names, payments with 19% tax, and refunds.
type sponsorDodo struct {
	fixed    int            // it asks this price whatever the checkout says
	sessions map[string]int // the price asked for by each checkout
	coin     map[string]string
	payments map[string]dodoPayment
	last     map[string]any // the body of the last checkout or refund
	refund   string         // the state a new refund has, or the code it is refused with
	refunds  int            // how often one was asked for
	lost     bool           // it takes a refund, and its answer gets lost
	left     int            // what it says can still be paid back, when that is not the whole payment
	down     bool
}

func (d *sponsorDodo) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	raw, _ := io.ReadAll(req.Body)
	body := map[string]any{}
	_ = json.Unmarshal(raw, &body)

	if d.down || req.Header.Get("Authorization") != "Bearer dodo-key" {
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	price := func() int {
		if d.fixed > 0 {
			return d.fixed
		}

		return int(body["product_cart"].([]any)[0].(map[string]any)["amount"].(float64))
	}

	id := strings.TrimPrefix(req.URL.Path, "/payments/")

	switch {
	case req.URL.Path == "/checkouts/preview":
		_, _ = fmt.Fprintf(w, `{"currency":%q,"current_breakup":{"subtotal":%d,"discount":0}}`, body["billing_currency"], price())
	case req.URL.Path == "/checkouts":
		d.last = body
		s := fmt.Sprintf("cks_%d", len(d.sessions)+1)
		d.sessions[s], d.coin[s] = price(), body["billing_currency"].(string)
		_, _ = fmt.Fprintf(w, `{"session_id":%q,"checkout_url":"https://checkout.dodo.invalid/%s"}`, s, s)
	case strings.HasSuffix(id, "/line-items"):
		p := d.payments[strings.TrimSuffix(id, "/line-items")]
		left := cmp.Or(d.left, p.Total)
		_, _ = fmt.Fprintf(w, `{"currency":%q,"partial_refund_allowed":true,"items":[{"items_id":"pdt_sponsor","tax":%d,"refundable_amount":%d}]}`, p.Currency, p.Total-p.Total*100/119, left)
	case id != req.URL.Path:
		_ = json.NewEncoder(w).Encode(d.payments[id])
	case req.URL.Path == "/refunds":
		d.refunds++

		if code, err := strconv.Atoi(d.refund); err == nil {
			w.WriteHeader(code)

			return
		}

		d.last = body
		p := d.payments[body["payment_id"].(string)]
		r := dodoRefund{RefundID: fmt.Sprintf("ref_%d", d.refunds), PaymentID: p.PaymentID, Status: d.refund, Reason: body["reason"].(string)}
		p.Refunds = append(p.Refunds, r)
		d.payments[p.PaymentID] = p

		if d.lost {
			w.WriteHeader(http.StatusBadGateway)

			return
		}

		_ = json.NewEncoder(w).Encode(r)
	default:
		http.NotFound(w, req)
	}
}

// sponsorWeb is the websites of sponsors, and the filter that knows harmful ones.
type sponsorWeb struct {
	pages   map[string]netguard.Answer
	harmful map[string]bool
	silent  bool // the filter does not answer
	asked   []string
	before  func() // called at the start of a request
}

func (w *sponsorWeb) Get(_ context.Context, address string, _ netguard.Ask) netguard.Answer {
	if w.before != nil {
		w.before()
	}

	w.asked = append(w.asked, address)

	u, err := url.Parse(address)
	if err != nil {
		return netguard.Answer{Reason: netguard.NotAllowed}
	}

	if u.Hostname() == "family.cloudflare-dns.com" {
		at := "192.0.2.1"
		if w.harmful[u.Query().Get("name")] {
			at = "0.0.0.0"
		}

		if w.silent {
			return netguard.Answer{Reason: netguard.TooSlow}
		}

		return netguard.Answer{Code: 200, Body: []byte(`{"Status":0,"Answer":[{"data":"` + at + `"}]}`)}
	}

	if a, ok := w.pages[strings.TrimSuffix(address, "/")]; ok {
		a.Host = u.Hostname()

		return a
	}

	if _, ok := w.pages["https://"+u.Hostname()]; ok {
		return netguard.Answer{Code: 404, Host: u.Hostname()}
	}

	return netguard.Answer{Reason: netguard.NoName}
}

// site puts up a home page.
func (w *sponsorWeb) site(host, name, head string) {
	w.pages["https://"+host] = netguard.Answer{
		Code: 200, Type: "text/html; charset=utf-8",
		Body: []byte(`<html><head><title>` + name + `: tools for teams</title>` + head + `</head><body><h1>` + name + `</h1><p>We make tools that teams like to use every day.</p></body></html>`),
	}
}

type sponsorRig struct {
	*auditRig
	web   *sponsorWeb
	trust bool
	dns   map[string]string // host to the key whose value stands in its DNS
	s     *Sponsors
	repo  *sponsorFake
	dodo  *sponsorDodo
	admin string
	as    *Session
	hooks int
}

func newSponsorRig(t *testing.T, mode string) *sponsorRig {
	t.Helper()

	r := &sponsorRig{auditRig: newAuditRig(t, 365), repo: newSponsorFake(), trust: true, dns: map[string]string{},
		web: &sponsorWeb{pages: map[string]netguard.Answer{}, harmful: map[string]bool{}}}
	r.dodo = &sponsorDodo{sessions: map[string]int{}, coin: map[string]string{}, payments: map[string]dodoPayment{}, refund: "succeeded"}

	srv := httptest.NewServer(r.dodo)
	t.Cleanup(srv.Close)

	d := r.h.d
	d.Logger = r.log
	d.Billing = dodoConfig(mode)
	d.Billing.DodoProductSponsor = "pdt_sponsor"
	r.h = NewHandlers(d)
	r.h.Mailer = r.mail
	r.h.Billing.dodoAPI = srv.URL

	r.s = NewSponsors(r.h, SponsorsDeps{
		Repo: r.repo, Contact: "hello@site.example",
		Trusted: func(time.Time) bool { return r.trust },
		Proof:   func(_ context.Context, host, key string) bool { return r.dns[host] == key },
		Check: sponsor.NewChecker(sponsor.Checker{
			Ask: r.web,
			Tracked: func(host string) (string, bool, bool) {
				own := host == "acme-ai.com" || strings.HasSuffix(host, ".acme-ai.com")

				return "Acme AI", own, own || strings.Contains(host, "acmeai")
			},
			Named: func(name, _ string) (string, bool) { return "Acme AI", strings.EqualFold(name, "acme ai") },
			Logos: func() map[string][]sponsor.Mark {
				logo, _ := sponsor.Logo(logoFile(t, 250))

				return map[string][]sponsor.Mark{"Acme AI": sponsor.LogoMarks(logo)}
			},
		}),
	})
	r.admin, r.as = r.signIn("root@example.com")
	r.load()

	return r
}

func (r *sponsorRig) load() {
	r.t.Helper()

	if err := r.s.Load(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// fills gives places to sponsors who secured them for good.
func (r *sponsorRig) fills(seats ...int) {
	now := r.clk.now()

	for _, seat := range seats {
		id := uint64(len(r.repo.orders) + 1)
		r.repo.orders = append(r.repo.orders, store.SponsorOrder{
			ID: id, Name: fmt.Sprintf("Other %d", seat), URL: "https://other.example", Email: "o@other.example", Length: sponsor.Secured, State: store.SponsorApproved,
			Test: r.s.testing(), Proved: byHandProof, StartsAt: now, EndsAt: now.AddDate(9, 0, 0), SecuredFrom: now, SecuredTo: now.AddDate(9, 0, 0), Seat: seat,
		})
		r.s.lit[id] = true
	}

	r.load()
}

// later lets time pass, as the minute job sees it.
func (r *sponsorRig) later(d time.Duration) {
	r.clk.add(d)
	r.load()
}

func logoFile(t *testing.T, seed uint8) []byte {
	t.Helper()

	// Each seed is another pattern, so that no two are one logo.
	p := image.NewNRGBA(image.Rect(0, 0, 200, 200))
	for i := range 200 * 200 {
		x, y, on := i%200/25, i/200/25, uint8(20)
		if (int(seed)*7+x*x*3+y*5+x*y*int(seed))%5 < 2 {
			on = 230
		}

		p.Set(i%200, i/200, color.NRGBA{on, seed, 90, 255})
	}

	var b bytes.Buffer
	if err := png.Encode(&b, p); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

// sends is POST /sponsor.
func (r *sponsorRig) sends(cookie string, kv ...string) (string, error) {
	r.t.Helper()

	form := url.Values{"url": {"acme.com"}, "email": {"admin@acme.com"}, "length": {"month"}}
	for i := 0; i+1 < len(kv); i += 2 {
		form.Set(kv[i], kv[i+1])
	}

	ex := exchange(cookie, form)
	ex.Path, ex.IP = SponsorPath, fmt.Sprintf("203.0.113.%d", len(r.repo.orders)+1)

	out, err := r.req(r.s.Post, ex, "")

	return bodyOf(out), err
}

// rest is POST /sponsor/order.
func (r *sponsorRig) rest(o store.SponsorOrder, file []byte, kv ...string) (string, error) {
	r.t.Helper()

	form := url.Values{"token": {o.Token}, "name": {o.Name}, "agree": {"1"}}
	for i := 0; i+1 < len(kv); i += 2 {
		form.Set(kv[i], kv[i+1])
	}

	ex := exchange(r.admin, form)
	ex.Path, ex.File = SponsorOrderPath, file

	out, err := r.req(r.s.OrderPost, ex, "")

	return bodyOf(out), err
}

// code is the one in the last email that has one.
func (r *sponsorRig) code() string {
	r.t.Helper()
	r.mail.mu.Lock()
	defer r.mail.mu.Unlock()

	for _, m := range slices.Backward(r.mail.sent) {
		if _, after, ok := strings.Cut(m.Text, "good for 30 minutes: "); ok {
			return after[:7]
		}
	}

	r.t.Fatal("no email has a code")

	return ""
}

// approved is an order whose website and logo passed. Each name has a website of
// its own.
func (r *sponsorRig) approved(name, length string) store.SponsorOrder {
	r.t.Helper()

	host := strings.ToLower(name) + ".com"
	r.web.site(host, name, "")

	to, err := r.sends(r.admin, "url", host, "email", "admin@"+host, "length", length)
	if err != nil || !strings.HasPrefix(to, "redirect /sponsor/order?token=") {
		r.t.Fatalf("%s: %q, %v", name, to, err)
	}

	id := len(r.repo.orders)
	if _, err := r.rest(r.repo.orders[id-1], logoFile(r.t, uint8(1+id%4)), "code", r.code()); err != nil {
		r.t.Fatalf("the rest of %s: %v", name, err)
	}

	if o := r.repo.orders[id-1]; o.State != store.SponsorApproved {
		r.t.Fatalf("%s is %q", name, o.State)
	}

	return r.repo.orders[id-1]
}

// works runs the minute job.
func (r *sponsorRig) works() {
	r.t.Helper()

	if err := r.s.Work(context.Background(), nil); err != nil {
		r.t.Fatal(err)
	}
}

// press is an operator's; it gives what is wrong, "" for nothing.
func (r *sponsorRig) press(kv ...string) string {
	r.t.Helper()

	form := url.Values{"csrf": {r.as.CSRF}}
	for i := 0; i+1 < len(kv); i += 2 {
		form.Set(kv[i], kv[i+1])
	}

	ex := exchange(r.admin, form)
	ex.Path = sponsorsAdminPath

	out, err := r.req(r.s.AdminPost, ex, "")
	if err != nil {
		return err.Error()
	}

	if to := bodyOf(out); !strings.HasPrefix(to, "redirect "+sponsorsAdminPath+"?done=") {
		r.t.Fatalf("%v: %s", kv, to)
	}

	return ""
}

func (r *sponsorRig) panel(query string) string {
	r.t.Helper()

	ex := exchange(r.admin, nil)
	ex.Path = sponsorsAdminPath
	ex.Query, _ = url.ParseQuery(query)

	out, err := r.req(r.s.AdminPage, ex, "")
	if err != nil {
		r.t.Fatal(err)
	}

	return html(r.t, out)
}

func (r *sponsorRig) order(o store.SponsorOrder, query string) string {
	r.t.Helper()

	ex := exchange("", nil)
	ex.Path = SponsorOrderPath
	ex.Query, _ = url.ParseQuery("token=" + o.Token + query)

	out, err := r.req(r.s.OrderPage, ex, "")
	if err != nil {
		r.t.Fatal(err)
	}

	return bodyOf(out)
}

// opens follows the link to the payment page as the order's own page has it,
// and gives the checkout, or what is wrong.
func (r *sponsorRig) opens(o store.SponsorOrder) (session, why string) {
	r.t.Helper()

	page := r.order(o, "")
	_, after, ok := strings.Cut(page, `href="/sponsor/pay?`)

	if !ok {
		return "", "no link to pay"
	}

	q, _, _ := strings.Cut(after, `"`)

	return r.follows(strings.ReplaceAll(q, "&amp;", "&"))
}

func (r *sponsorRig) follows(query string) (session, why string) {
	ex := exchange(r.admin, nil)
	ex.Path = sponsorPayPath
	ex.Query, _ = url.ParseQuery(query)

	out, err := r.req(r.s.Pay, ex, "")
	if err != nil {
		return "", err.Error()
	}

	return strings.TrimPrefix(bodyOf(out), "redirect https://checkout.dodo.invalid/"), ""
}

// charge is the buyer paying on a checkout page. Nobody has told us yet.
func (r *sponsorRig) charge(session string) dodoPayment {
	r.t.Helper()

	p := dodoPayment{
		PaymentID: fmt.Sprintf("pay_%d", len(r.dodo.payments)+1), SessionID: session, Status: "succeeded",
		Total: r.dodo.sessions[session] * 119 / 100, Currency: r.dodo.coin[session],
	}
	r.dodo.payments[p.PaymentID] = p

	return p
}

func (r *sponsorRig) tell(kind string, data any) error {
	r.hooks++

	body, _ := json.Marshal(map[string]any{"type": kind, "data": data})
	id, ts := fmt.Sprintf("evt_%d", r.hooks), strconv.FormatInt(r.clk.now().Unix(), 10)

	return r.h.Billing.HandleDodo(context.Background(), body, id, ts, dodoSignature(id, ts, body))
}

// pays walks from the order's page to a paid sign.
func (r *sponsorRig) pays(o store.SponsorOrder) store.SponsorOrder {
	r.t.Helper()

	session, why := r.opens(o)
	if why != "" {
		r.t.Fatalf("%s can't pay: %s", o.Name, why)
	}

	if err := r.tell("payment.succeeded", r.charge(session)); err != nil {
		r.t.Fatal(err)
	}

	return r.repo.orders[o.ID-1]
}

// letters sends the emails that are owed and gives them.
func (r *sponsorRig) letters() []Message {
	r.t.Helper()
	r.mail.mu.Lock()
	r.mail.sent = nil
	r.mail.mu.Unlock()

	for range 5 {
		if _, err := r.s.Send(context.Background(), nil); err != nil {
			r.t.Fatal(err)
		}
	}

	return r.mail.sent
}

// Sign is the first of the signs that are lit, for a test with one sponsor.
func (s *Sponsors) Sign(admin bool) (store.SponsorOrder, bool) {
	up := s.Signs(admin)
	if len(up) == 0 {
		return store.SponsorOrder{}, false
	}

	return up[0], true
}
