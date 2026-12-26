package account

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
)

const aDay = 24 * time.Hour

// From the form to the last day: asked, approved, paid, lit, dark.
func TestASponsorAsksPaysAndItsSignGoesDark(t *testing.T) {
	r := newSponsorRig(t, DodoLive)

	page, err := r.req(r.s.Page, exchange("", nil), "")
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"Put your logo in the city", "$29", "$99", "$1,029", "and $1,000 more", "Paying never changes a status", "can be replaced", "Starts when you pay"} {
		if !strings.Contains(html(t, page), want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	to, err := r.sends("", logoFile(t, 1))
	if err != nil {
		t.Fatal(err)
	}

	o := r.repo.orders[0]
	if to != "redirect /sponsor/order?token="+o.Token || o.URL != "https://acme.com" || o.Price != 9900 || o.Currency != "USD" || o.Test {
		t.Fatalf("%s: %+v", to, o)
	}

	if p := r.order(o, ""); !strings.Contains(p, "We have your ask") || strings.Contains(p, "/sponsor/pay") {
		t.Errorf("before the answer: %s", p)
	}

	// The operators hear of it, and the address in the form gets nothing.
	if m := r.letters(); len(m) != 1 || m[0].To != "hello@site.example" || !strings.Contains(m[0].Text, "acme[.]com") {
		t.Errorf("mails %+v", m)
	}

	if _, ok := r.s.Sign(false); ok {
		t.Error("a sign is up before anybody paid")
	}

	if why := r.press("do", "approve", "id", "1"); why != "" {
		t.Fatal(why)
	}

	if why := r.press("do", "approve", "id", "1"); !strings.Contains(why, "answered that one already") {
		t.Errorf("approved twice: %q", why)
	}

	if m := r.letters(); len(m) != 1 || m[0].To != "ann@acme.com" || m[0].ReplyTo != "hello@site.example" || !strings.Contains(m[0].Text, "$99, before tax") || !strings.Contains(m[0].Text, o.Token) {
		t.Errorf("mails %+v", m)
	}

	o = r.pays(r.repo.orders[0])
	if up, ok := r.s.Sign(false); !ok || up.ID != 1 || !o.EndsAt.Equal(o.StartsAt.Add(30*aDay)) {
		t.Errorf("the sign after it was paid: %+v, %v", up, ok)
	}

	if got := r.dodo.last["product_cart"].([]any)[0].(map[string]any); got["product_id"] != "pdt_sponsor" || got["amount"] != 9900.0 {
		t.Errorf("the checkout asked for %v", got)
	}

	if m := r.letters(); len(m) != 1 || !strings.Contains(m[0].Text, "is lit") || !strings.Contains(m[0].Text, "can take the place") {
		t.Errorf("mails %+v", m)
	}

	r.later(30*aDay - time.Second)

	if _, ok := r.s.Sign(false); !ok {
		t.Error("the sign is dark before its time")
	}

	r.clk.add(time.Second) // nobody has to look for it to go dark

	if _, ok := r.s.Sign(false); ok {
		t.Error("the sign is up after its last day")
	}

	if p := r.order(o, ""); !strings.Contains(p, "Your sign is dark") || strings.Contains(p, "Money back") {
		t.Errorf("after the end: %s", p)
	}
}

func TestWhatASponsorCantSend(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	logo := logoFile(t, 1)

	for name, c := range map[string]struct {
		file []byte
		kv   []string
		want string
	}{
		"a service we track":       {logo, []string{"url", "https://www.acme-ai.com/x"}, "We track Acme AI"},
		"an address without https": {logo, []string{"url", "http://acme.com"}, "https://"},
		"a script":                 {logo, []string{"url", "javascript:alert(1)"}, "https://"},
		"an address with a name":   {logo, []string{"url", "https://acme.com@evil.example"}, "https://"},
		"a machine's address":      {logo, []string{"url", "https://127.0.0.1/"}, "https://"},
		"a number for a host":      {logo, []string{"url", "https://acme.2130706433"}, "https://"},
		"a local name":             {logo, []string{"url", "https://localhost"}, "https://"},
		"a service with a dot":     {logo, []string{"url", "https://acme-ai.com./"}, "We track Acme AI"},
		"an address that grows":    {logo, []string{"url", "https://acme.com/" + strings.Repeat("^", 280)}, "https://"},
		"dots alone at the end":    {logo, []string{"url", "https://acme.com../"}, "https://"},
		"a port":                   {logo, []string{"url", "https://acme.com:8443"}, "https://"},
		"no name":                  {logo, []string{"name", " "}, "name of your company"},
		"a name with a link":       {logo, []string{"name", "https://acme.com"}, "name of your company"},
		"a name that turns round":  {logo, []string{"name", "Acme\u202egnp"}, "name of your company"},
		"a long name":              {logo, []string{"name", strings.Repeat("a", 41)}, "name of your company"},
		"no email":                 {logo, []string{"email", "ann"}, "email address"},
		"a length there is not":    {logo, []string{"length", "year"}, "how long"},
		"no logo":                  {nil, nil, "Pick a file"},
		"an SVG":                   {[]byte("<svg/>"), nil, "PNG, JPEG or WebP"},
		"no yes to the rules":      {logo, []string{"agree", ""}, "Tick the box"},
	} {
		_, err := r.sends("", c.file, c.kv...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}

	if len(r.repo.orders) != 0 {
		t.Errorf("%d orders were stored", len(r.repo.orders))
	}

	// One address can't fill the list.
	for i := range 7 {
		ex := exchange("", url.Values{"name": {"Acme"}, "url": {"acme.com"}, "email": {"ann@acme.com"}, "length": {"week"}, "agree": {"1"}})
		ex.Path, ex.File, ex.IP = SponsorPath, logo, "198.51.100.7"

		if _, err := r.req(r.s.Post, ex, ""); (err == nil) != (i < sponsorAsksHour) {
			t.Errorf("ask %d: %v", i+1, err)
		}
	}

	ex := exchange("", url.Values{})
	ex.Path = SponsorPath
	ex.Header.Set("Sec-Fetch-Site", "cross-site")

	if _, err := r.req(r.s.Post, ex, ""); statusOf(err) != http.StatusForbidden {
		t.Errorf("from another site: %v", err)
	}
}

// Whatever is off, the site says and shows nothing.
func TestNothingShowsWhileItIsOff(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.pays(r.approved("Acme", sponsor.Month))
	open := func(cookie string) int {
		_, err := r.req(r.s.Page, exchange(cookie, nil), "")
		if err == nil {
			return http.StatusOK
		}

		return statusOf(err)
	}

	if !r.s.Sells(false) || open("") != http.StatusOK {
		t.Error("it is not on")
	}

	if why := r.press("do", "off"); why != "" {
		t.Fatal(why)
	}

	if _, ok := r.s.Sign(true); ok || r.s.Sells(true) || open(r.admin) != http.StatusNotFound {
		t.Error("something shows while it is off")
	}

	// The sponsor's own page still says what was bought.
	if p := r.order(o, ""); !strings.Contains(p, "Acme") {
		t.Error("the page of the order is gone")
	}

	_ = r.press("do", "on")

	if _, ok := r.s.Sign(false); !ok {
		t.Error("the sign does not come back")
	}

	r.h.Billing.cfg.DodoProductSponsor = ""

	if r.s.Sells(true) || open("") != http.StatusNotFound {
		t.Error("it sells with no product")
	}
}

// In Dodo's test mode only an operator sees any of it, and what was bought
// with a test card never shows once the live keys are in.
func TestTestModeIsForOperators(t *testing.T) {
	r := newSponsorRig(t, DodoTest)

	if r.s.Sells(false) || !r.s.Sells(true) {
		t.Error("test mode sells to visitors")
	}

	if _, err := r.sends("", logoFile(t, 1)); statusOf(err) != http.StatusNotFound {
		t.Errorf("a visitor's ask: %v", err)
	}

	o := r.pays(r.approved("Acme", sponsor.Month))
	if _, ok := r.s.Sign(true); !ok || !o.Test {
		t.Error("the operator does not see the test")
	}

	if _, ok := r.s.Sign(false); ok {
		t.Error("a visitor sees a test")
	}

	r.h.Billing.cfg.DodoMode = DodoLive
	r.load()

	if _, ok := r.s.Sign(true); ok {
		t.Error("a sign paid with a test card is up")
	}
}

// A payment counts only when it was made on a checkout that we opened.
func TestOnlyOurCheckoutsCount(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.approved("Acme", sponsor.Week)
	p := dodoPayment{PaymentID: "pay_9", SessionID: "cks_other", Status: "succeeded", Total: 1, Currency: "USD"}
	r.dodo.payments["pay_9"] = p

	if err := r.tell("payment.succeeded", p); err != nil {
		t.Fatal(err)
	}

	if to := r.order(o, "&payment_id=pay_9&status=succeeded&email=ann%40acme.com"); to != "redirect /sponsor/order?token="+o.Token+"&paid=1" {
		t.Errorf("back from the payment page: %s", to)
	}

	if len(r.repo.payments) != 0 || r.repo.orders[0].Paid() {
		t.Error("a payment that is none of ours lit the sign")
	}

	// Ours, but of another sum than we asked: it is owed back whole.
	session, _ := r.opens(o)
	p = r.charge(session)
	p.Total = 100

	if err := r.tell("payment.succeeded", p); err != nil || r.repo.orders[0].Paid() {
		t.Errorf("a payment of $1 lit the sign: %v", err)
	}

	if f := r.repo.refunds; len(f) != 1 || f[0].Why != sponsor.Short || f[0].Amount != 100 {
		t.Errorf("owed %+v", f)
	}

	// Ours, but it failed.
	session, _ = r.opens(o)
	p = r.charge(session)
	p.Status = "failed"

	if err := r.tell("payment.succeeded", p); err != nil || r.repo.orders[0].Paid() {
		t.Errorf("a failed payment counts: %v", err)
	}
}

// The buyer comes back before the event is there, the event comes twice, and
// nothing happens twice.
func TestTheSamePaymentCountsOnce(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.approved("Acme", sponsor.Week)
	session, why := r.opens(o)

	if why != "" {
		t.Fatal(why)
	}

	p := r.charge(session)
	_ = r.order(o, "&payment_id="+p.PaymentID+"&status=succeeded")

	if !r.repo.orders[0].Paid() {
		t.Fatal("coming back did not light the sign")
	}

	was := r.repo.orders[0]
	r.later(time.Hour)

	for range 2 {
		if err := r.tell("payment.succeeded", p); err != nil {
			t.Fatal(err)
		}
	}

	if len(r.repo.payments) != 1 || len(r.repo.refunds) != 0 || r.repo.orders[0] != was {
		t.Errorf("%d payments, %d refunds, %+v", len(r.repo.payments), len(r.repo.refunds), r.repo.orders[0])
	}
}

// A product at Dodo that asks another price, or a Dodo that is down, takes
// nobody's money.
func TestACheckoutAsksWhatThePageSaid(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.approved("Acme", sponsor.Month)

	r.dodo.fixed = 500
	if _, why := r.opens(o); !strings.Contains(why, "Nothing was charged") || len(r.dodo.sessions) != 0 {
		t.Errorf("a product with a price of its own: %q", why)
	}

	r.dodo.fixed, r.dodo.down = 0, true
	if _, why := r.opens(o); !strings.Contains(why, "Nothing was charged") {
		t.Errorf("Dodo is down: %q", why)
	}

	r.dodo.down = false

	// The price holds for whoever asked before it changed.
	if why := r.press("do", "prices", "week", "50", "month", "150", "secure", "2,000", "currency", "EUR"); why != "" {
		t.Fatal(why)
	}

	if _, why := r.opens(o); why != "" || r.dodo.sessions["cks_1"] != 9900 || r.dodo.coin["cks_1"] != "USD" {
		t.Errorf("%q: %v", why, r.dodo.sessions)
	}

	if n := r.approved("Beta", sponsor.Secured); n.Price != 205000 || n.Currency != "EUR" {
		t.Errorf("the next one pays %d %s", n.Price, n.Currency)
	}

	for _, bad := range [][]string{{"week", "0"}, {"week", "x"}, {"secure", "1.5"}, {"month", "9999999"}, {"currency", "INR"}} {
		form := []string{"do", "prices", "week", "50", "month", "150", "secure", "2000", "currency", "EUR"}
		form[slices.Index(form, bad[0])+1] = bad[1]

		if why := r.press(form...); why == "" {
			t.Errorf("%v was taken", bad)
		}
	}

	r.later(sponsorPayIn)

	if _, why := r.opens(o); why != "no link to pay" || !strings.Contains(r.order(o, ""), "The time to pay is over") {
		t.Errorf("after 14 days: %q", why)
	}
}

// Somebody pays for the slot while another one's page is open: that page's
// button does not lead to a payment for dates that are no longer true.
func TestDatesThatMovedAreShownBeforePaying(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	a, b := r.approved("Acme", sponsor.Month), r.approved("Beta", sponsor.Month)

	r.pays(a)

	if _, why := r.follows("token=" + b.Token + "&shown=slot+now"); !strings.Contains(why, "dates changed") {
		t.Errorf("with the old date: %q", why)
	}

	if p := r.order(b, ""); !strings.Contains(p, "yours starts after it") || !strings.Contains(p, moment(r.repo.orders[0].EndsAt)) {
		t.Errorf("the page does not say when it starts: %s", p)
	}

	if got := r.pays(b); !got.StartsAt.Equal(r.repo.orders[0].EndsAt) {
		t.Errorf("it starts %v", got.StartsAt)
	}
}

// A secured week: it takes the slot, the replaced sponsor hears of it at once,
// and an operator's one press sends the exact amount, once.
func TestASecuredWeekReplacesAndAnOperatorRefunds(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	month := r.pays(r.approved("Acme", sponsor.Month))
	r.letters()
	r.later(10*aDay + 5*time.Hour)

	week := r.pays(r.approved("Beta", sponsor.Secured))
	if up, _ := r.s.Sign(false); up.ID != week.ID {
		t.Errorf("order %d is up", up.ID)
	}

	// $99 and 19% tax, 20 of 30 days: what is left of a day counts as a whole one.
	if f := r.repo.refunds; len(f) != 1 || f[0].Amount != 7854 || f[0].Unused != 20 || f[0].Of != 30 {
		t.Fatalf("owed %+v", f)
	}

	said := ""
	for _, m := range r.letters() {
		said += m.To + ": " + m.Subject + "\n" + m.Text
	}

	for _, want := range []string{"ann@acme.com: Your sign makes room: Acme", "You get back $78.54 for the 20 days", "hello@site.example: A sponsor is owed money back", "Your sign is paid: Beta", "Nobody can take the place from you"} {
		if !strings.Contains(said, want) {
			t.Errorf("the mails lack %q:\n%s", want, said)
		}
	}

	if r.dodo.refunds != 0 {
		t.Fatal("a refund went out without a press")
	}

	if p := r.order(month, ""); !strings.Contains(p, "$78.54") || !strings.Contains(p, "We send it soon") {
		t.Errorf("the sponsor's page: %s", p)
	}

	if p := r.panel("do=refund&id=1"); !strings.Contains(p, "Pay back $78.54?") || !strings.Contains(p, "20 days of 30 were not used") {
		t.Errorf("the panel: %s", p)
	}

	if why := r.press("do", "refund", "id", "1"); why != "" {
		t.Fatal(why)
	}

	item := r.dodo.last["items"].([]any)[0].(map[string]any)
	if r.dodo.last["payment_id"] != "pay_1" || item["amount"] != 7854.0 || item["tax_inclusive"] != true || r.dodo.last["currency"] != "USD" {
		t.Errorf("the refund asked for %v", r.dodo.last)
	}

	if why := r.press("do", "refund", "id", "1"); !strings.Contains(why, "pressed already") || r.dodo.refunds != 1 {
		t.Errorf("the second press: %q, %d refunds", why, r.dodo.refunds)
	}

	if m := r.letters(); len(m) != 1 || !strings.Contains(m[0].Subject, "We paid back $78.54") {
		t.Errorf("mails %+v", m)
	}

	if why := r.press("do", "byhand", "id", "1"); why == "" {
		t.Error("a refund that is done was noted as paid another way")
	}
}

// A refund whose answer got lost is never sent a second time.
func TestARefundWithNoAnswerIsLookedUp(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.pays(r.approved("Acme", sponsor.Month))
	_ = r.press("do", "stop", "id", "1")

	r.dodo.lost = true
	if why := r.press("do", "refund", "id", "1"); why != "" {
		t.Fatal(why)
	}

	if f := r.repo.refunds[0]; f.State != store.RefundAsked || f.Note == "" {
		t.Errorf("%+v", f)
	}

	if why := r.press("do", "refund", "id", "1"); why == "" || r.dodo.refunds != 1 {
		t.Errorf("it can be pressed again: %q", why)
	}

	r.dodo.lost = false
	if why := r.press("do", "look", "id", "1"); why != "" || r.repo.refunds[0].State != store.RefundDone || r.dodo.refunds != 1 {
		t.Errorf("after a look: %q, %+v", why, r.repo.refunds[0])
	}

	// All of it: nothing was used, so no part is named.
	if r.dodo.last["items"] != nil {
		t.Errorf("a whole refund names a part: %v", r.dodo.last)
	}
}

// Dodo refuses, or takes its time and says later what came of it.
func TestWhatBecomesOfARefund(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.pays(r.approved("Acme", sponsor.Month))
	r.later(3 * aDay)
	_ = r.press("do", "stop", "id", "1")

	r.dodo.refund = "422"
	_ = r.press("do", "refund", "id", "1")

	if f := r.repo.refunds[0]; f.State != store.RefundFailed || !strings.Contains(f.Note, "answer 422") {
		t.Errorf("refused: %+v", f)
	}

	if p := r.panel(""); !strings.Contains(p, "Did not go through") || !strings.Contains(p, "do=refund&amp;id=1") {
		t.Error("it can't be pressed again")
	}

	r.dodo.refund = "pending"
	_ = r.press("do", "refund", "id", "1")

	if f := r.repo.refunds[0]; f.State != store.RefundSent || f.RefundID != "ref_2" {
		t.Errorf("under way: %+v", f)
	}

	event := func(kind, id, status string) {
		t.Helper()

		if err := r.tell(kind, dodoRefund{RefundID: id, PaymentID: "pay_1", Status: status, Metadata: map[string]string{"sponsor_refund": "1"}}); err != nil {
			t.Fatal(err)
		}
	}

	event("refund.failed", "ref_other", "failed")

	if r.repo.refunds[0].State != store.RefundSent {
		t.Error("an event about another refund counts")
	}

	event("refund.succeeded", "ref_2", "succeeded")
	event("refund.failed", "ref_2", "failed")

	if f := r.repo.refunds[0]; f.State != store.RefundDone || f.DoneAt.IsZero() {
		t.Errorf("done: %+v", f)
	}
}

// Securing a sign that is up: the page says how long before it is paid.
func TestSecuringASignThatIsUp(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	week := r.pays(r.approved("Acme", sponsor.Week))
	r.later(3 * aDay)

	if p := r.order(week, ""); !strings.Contains(p, "Secure your place") || !strings.Contains(p, "for the next 4 days") || !strings.Contains(p, "Pay $1,000") {
		t.Fatalf("the offer: %s", p)
	}

	session, why := r.opens(week)
	again, _ := r.opens(week) // the same button in another tab

	if why != "" || r.dodo.sessions[session] != 100000 {
		t.Fatalf("%q: %v", why, r.dodo.sessions)
	}

	_ = r.tell("payment.succeeded", r.charge(session))

	if o := r.repo.orders[0]; !sponsor.IsSecured(o, r.clk.now()) || !o.EndsAt.Equal(week.EndsAt) {
		t.Errorf("%+v", o)
	}

	if p := r.order(week, ""); strings.Contains(p, "Pay $1,000") || !strings.Contains(p, "nobody can take your place until") {
		t.Errorf("after it: %s", p)
	}

	// Paid twice: the second one bought nothing.
	_ = r.tell("payment.succeeded", r.charge(again))

	if f := r.repo.refunds; len(f) != 1 || f[0].Why != sponsor.Late || f[0].Amount != 119000 {
		t.Errorf("owed %+v", f)
	}

	// While it is secured the next secured week waits, and its page says so
	// before it is paid.
	rich := r.approved("Beta", sponsor.Secured)
	if p := r.order(rich, ""); !strings.Contains(p, "has a secured week, so yours starts after it") || !strings.Contains(p, moment(week.EndsAt)) {
		t.Errorf("the next one: %s", p)
	}

	if got := r.pays(rich); !got.StartsAt.Equal(week.EndsAt) {
		t.Errorf("it starts %v, want %v", got.StartsAt, week.EndsAt)
	}
}

// A sign that broke the rules comes down with nothing owed; a refund that Dodo
// no longer takes is noted by hand.
func TestTakingDownAndPayingByHand(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	r.pays(r.approved("Acme", sponsor.Month))

	if why := r.press("do", "broke", "id", "1"); why != "" || len(r.repo.refunds) != 0 {
		t.Errorf("%q, owed %+v", why, r.repo.refunds)
	}

	if _, ok := r.s.Sign(false); ok {
		t.Error("the sign is still up")
	}

	if why := r.press("do", "stop", "id", "1"); !strings.Contains(why, "not up and not planned") {
		t.Errorf("a second time: %q", why)
	}

	// Somebody who waits pays long before their sign goes up, so Dodo's days can
	// be over while it is lit.
	r.pays(r.approved("Beta", sponsor.Month))
	r.pays(r.approved("Gamma", sponsor.Month))
	r.later(40 * aDay)
	r.admin, r.as = r.signIn("root@example.com")
	_ = r.press("do", "stop", "id", "3")

	if p := r.panel(""); !strings.Contains(p, "Over: pay it back another way") {
		t.Error("the panel does not say that Dodo's days are over")
	}

	r.letters()

	if why := r.press("do", "byhand", "id", "1"); why != "" || r.repo.refunds[0].State != store.RefundByHand || r.dodo.refunds != 0 {
		t.Errorf("%q, %+v", why, r.repo.refunds[0])
	}

	if m := r.letters(); len(m) != 1 || !strings.Contains(m[0].Subject, "We paid back") {
		t.Errorf("mails %+v", m)
	}
}

func TestAnAskThatIsTurnedDown(t *testing.T) {
	r := newSponsorRig(t, DodoLive)

	if _, err := r.sends("", logoFile(t, 1)); err != nil {
		t.Fatal(err)
	}

	r.letters()

	if why := r.press("do", "refuse", "id", "1", "reason", " "); !strings.Contains(why, "Say why") {
		t.Errorf("without a reason: %q", why)
	}

	if why := r.press("do", "refuse", "id", "1", "reason", "The website does not open."); why != "" {
		t.Fatal(why)
	}

	o := r.repo.orders[0]
	if m := r.letters(); len(m) != 1 || !strings.Contains(m[0].Text, "The website does not open.") || !strings.Contains(m[0].Text, "paid nothing") {
		t.Errorf("mails %+v", m)
	}

	if _, why := r.follows("token=" + o.Token + "&shown=slot+now"); why == "" {
		t.Error("it can be paid")
	}
}

// Only a logo that is paid for has an address, and only while it is on.
func TestALogoHasAnAddressOnceItIsPaid(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	o := r.approved("Acme", sponsor.Week)
	get := func(file string) int {
		ex := exchange("", nil)
		ctx := httpx.With(context.Background(), ex)
		out, err := r.s.Logo(&gofr.Context{Context: ctx, Request: fakeReq{ctx: ctx, id: file}})

		if err != nil {
			return statusOf(err)
		}

		if !strings.HasPrefix(bodyOf(out), "\x89PNG") {
			t.Errorf("%s: %q", file, bodyOf(out))
		}

		return http.StatusOK
	}

	if got := get(o.LogoID + ".png"); got != http.StatusNotFound {
		t.Errorf("before it is paid: %d", got)
	}

	r.pays(o)

	for file, want := range map[string]int{o.LogoID + ".png": 200, o.LogoID: 404, "x.png": 404, "../" + o.LogoID + ".png": 404} {
		if got := get(file); got != want {
			t.Errorf("%s: %d, want %d", file, got, want)
		}
	}

	_ = r.press("do", "off")

	if got := get(o.LogoID + ".png"); got != http.StatusNotFound {
		t.Errorf("while it is off: %d", got)
	}
}

func TestAnEmailThatFailsIsSentLater(t *testing.T) {
	r := newSponsorRig(t, DodoLive)

	if _, err := r.sends("", logoFile(t, 1)); err != nil {
		t.Fatal(err)
	}

	r.mail.down = errors.New("the mail service is down")

	if n, err := r.s.Send(context.Background(), nil); n != 0 || err == nil {
		t.Errorf("%d, %v", n, err)
	}

	r.mail.down = nil

	if n, _ := r.s.Send(context.Background(), nil); n != 0 {
		t.Error("it is tried again at once")
	}

	r.clk.add(ownerRetry)

	r.s.Budget = func(context.Context) (func(), bool) { return nil, false }
	if n, err := r.s.Send(context.Background(), nil); n != 0 || err != nil {
		t.Errorf("with none of the day's emails left: %d, %v", n, err)
	}

	r.s.Budget = nil
	if n, err := r.s.Send(context.Background(), nil); n != 1 || err != nil {
		t.Errorf("%d, %v", n, err)
	}

	if n, _ := r.s.Send(context.Background(), nil); n != 0 {
		t.Error("it is sent twice")
	}
}

// Asks can't use up the emails of a day: those who paid come first.
func TestAsksDoNotHoldUpASponsorsEmail(t *testing.T) {
	r := newSponsorRig(t, DodoLive)

	for range sponsorAskCap + 5 {
		if _, err := r.repo.AddSponsorOrder(context.Background(), store.SponsorOrder{Name: "Acme", Length: sponsor.Week}, nil, "asked"); err != nil {
			t.Fatal(err)
		}
	}

	r.approved("Beta", sponsor.Week)

	sent := 0
	for range 6 {
		n, err := r.s.Send(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}

		sent += n
	}

	asked := 0

	for _, m := range r.mail.sent {
		if strings.Contains(m.Subject, "asks to sponsor") {
			asked++
		}
	}

	if asked > sponsorAskCap || !strings.Contains(r.mail.sent[0].Subject, "Beta") || sent != len(r.mail.sent) {
		t.Errorf("%d sent, %d of them about asks, the first is %q", sent, asked, r.mail.sent[0].Subject)
	}
}

// Nobody but an operator gets to the page, and each of their steps is written
// down.
func TestSponsorStepsAreInTheAuditLog(t *testing.T) {
	r := newSponsorRig(t, DodoLive)
	cookie, ada := r.signIn("ada@example.com")

	if _, err := r.req(r.s.AdminPage, exchange(cookie, nil), ""); statusOf(err) != http.StatusNotFound {
		t.Errorf("a visitor on the operators' page: %v", err)
	}

	if _, err := r.req(r.s.AdminPost, exchange(cookie, url.Values{"csrf": {ada.CSRF}, "do": {"off"}}), ""); statusOf(err) != http.StatusNotFound || !r.repo.set.On {
		t.Errorf("a visitor's press: %v", err)
	}

	r.audit.rows = nil
	r.pays(r.approved("Acme", sponsor.Month))
	_ = r.press("do", "stop", "id", "1")
	_ = r.press("do", "refund", "id", "1")
	_, _ = r.sends("", logoFile(t, 2), "name", "Beta")
	_ = r.press("do", "refuse", "id", "2", "reason", "No.")
	_ = r.press("do", "prices", "week", "30", "month", "99", "secure", "1000", "currency", "USD")
	_ = r.press("do", "off")

	var said []string
	for _, row := range r.audit.rows {
		said = append(said, describe(row))
	}

	want := `Approved the sponsor "Acme".|Took down the sign of the sponsor "Acme".|Pressed the refund for the sponsor "Acme".|Turned down the sponsor "Beta".|` +
		`Changed the prices of the sponsor's sign, "to $30, $99 and $1,000 for a secured week".|Switched the sponsor's sign "off".`
	if got := strings.Join(said, "|"); got != want {
		t.Errorf("the log says\n%s\nwant\n%s", got, want)
	}
}

func TestMoney(t *testing.T) {
	for _, c := range []struct {
		n    int
		coin string
		want string
	}{{2900, "USD", "$29"}, {102900, "USD", "$1,029"}, {7854, "EUR", "€78.54"}, {100000005, "GBP", "£1,000,000.05"}, {750, "CHF", "CHF 7.50"}} {
		if got := money(c.n, c.coin); got != c.want {
			t.Errorf("%d %s: %q, want %q", c.n, c.coin, got, c.want)
		}
	}
}
