package account

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// fakeDodo answers as Dodo's API did in test mode on 25 December 2026: the
// price of a checkout with and without a code, 404 for a code there is not and
// 422 for one that is over.
type fakeDodo struct {
	mu     sync.Mutex
	prices map[string]int            // a product's price in cents
	codes  map[string]map[string]any // the discounts by code
	log    []string                  // "METHOD path", without the previews
	last   map[string]any            // the body of the last checkout
	down   bool                      // it does not answer
	off    int                       // added to each price with a discount
	now    func() time.Time
}

func (d *fakeDodo) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()

	raw, _ := io.ReadAll(req.Body)
	body := map[string]any{}
	_ = json.Unmarshal(raw, &body)

	if req.Header.Get("Authorization") != "Bearer dodo-key" || d.down {
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	if req.URL.Path != "/checkouts/preview" {
		d.log = append(d.log, req.Method+" "+req.URL.Path)
	}

	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/discounts":
		body["discount_id"] = fmt.Sprintf("dsc_%d", len(d.codes)+1)
		d.codes[body["code"].(string)] = body
		_ = json.NewEncoder(w).Encode(body)
	case strings.HasPrefix(req.URL.Path, "/discounts/"):
		for code, c := range d.codes {
			if c["discount_id"] != strings.TrimPrefix(req.URL.Path, "/discounts/") {
				continue
			}

			if req.Method == http.MethodDelete {
				delete(d.codes, code)
			} else {
				c["expires_at"] = body["expires_at"]
				_ = json.NewEncoder(w).Encode(c)
			}
		}
	case req.URL.Path == "/checkouts/preview":
		product := body["product_cart"].([]any)[0].(map[string]any)["product_id"].(string)
		price, less := d.prices[product], 0

		if list, _ := body["discount_codes"].([]any); len(list) > 0 {
			c := d.codes[list[0].(string)]
			if c == nil {
				w.WriteHeader(http.StatusNotFound)

				return
			}

			// A discount without a last day does not end.
			raw, ends := c["expires_at"].(string)
			at, _ := time.Parse(time.RFC3339, raw)

			if ends && !at.After(d.now()) || c["restricted_to"].([]any)[0] != product {
				w.WriteHeader(http.StatusUnprocessableEntity)

				return
			}

			less = int(c["amount"].(float64)) - d.off
		}

		_, _ = fmt.Fprintf(w, `{"currency":"USD","recurring_breakup":{"subtotal":%d,"discount":%d}}`, price, less)
	case req.URL.Path == "/checkouts":
		d.last = body
		_, _ = io.WriteString(w, `{"session_id":"cks_1","checkout_url":"https://checkout.dodo.invalid/cks_1"}`)
	default:
		http.NotFound(w, req)
	}
}

// offerRig is an instance that sells Pro through Dodo at $12 a month and $99 a
// year, run by root@example.com. The clock stands at 4 October 2026, noon.
type offerRig struct {
	*paidFlow
	dodo  *fakeDodo
	admin string
	as    *Session
}

func newOfferRig(t *testing.T, full Price) *offerRig {
	t.Helper()

	was := settingsPrice()
	SetFullPrice(full)
	t.Cleanup(func() { SetFullPrice(was); floorPrice.Store(nil) })

	r := &offerRig{paidFlow: newPaidFlow(t)}
	r.repo.floor = [2]int{9, 79}
	r.dodo = &fakeDodo{prices: map[string]int{"pdt_monthly": 100 * full.Month, "pdt_yearly": 100 * full.Year}, codes: map[string]map[string]any{}, now: r.clk.now}

	srv := httptest.NewServer(r.dodo)
	t.Cleanup(srv.Close)

	r.h.Billing.dodoAPI = srv.URL
	r.h.d.Renderer = errorPage{newRenderer(t)}
	r.admin, r.as = r.signIn("root@example.com")

	return r
}

func (r *offerRig) press(kv ...string) (string, error) {
	r.t.Helper()

	form := url.Values{"csrf": {r.as.CSRF}}
	for i := 0; i+1 < len(kv); i += 2 {
		form.Set(kv[i], kv[i+1])
	}

	ex := exchange(r.admin, form)
	ex.Path = offersPath

	out, err := r.req(r.h.AdminOffersPost, ex, "")

	return bodyOf(out), err
}

func (r *offerRig) show(query string) string {
	r.t.Helper()

	ex := exchange(r.admin, nil)
	ex.Path = offersPath
	ex.Query, _ = url.ParseQuery(query)

	out, err := r.req(r.h.AdminOffers, ex, "")
	if err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}

	return html(r.t, out)
}

// draft stores an offer with these days and gives its number.
func (r *offerRig) draft(name, first, last string, kv ...string) string {
	r.t.Helper()

	form := append([]string{"do", "save", "name", name, "month", "9", "year", "79", "keep", "0", "first", first, "last", last}, kv...)
	if why := r.says(form...); why != "" {
		r.t.Fatalf("the draft %s was refused: %s", name, why)
	}

	return fmt.Sprint(r.repo.offers[len(r.repo.offers)-1].ID)
}

// says presses, and gives what the page then says is wrong, "" for nothing.
func (r *offerRig) says(kv ...string) string {
	r.t.Helper()

	if _, err := r.press(kv...); err != nil {
		return err.Error()
	}

	return ""
}

func (r *offerRig) turnOn(id string) string {
	r.t.Helper()

	return r.says("do", "on", "id", id)
}

func (r *offerRig) buy(kv ...string) (any, error) {
	ex := exchange(r.cookie, nil)
	ex.Path, ex.Query = "/app/billing/checkout", url.Values{"plan": {"pro"}}

	for i := 0; i+1 < len(kv); i += 2 {
		ex.Query.Set(kv[i], kv[i+1])
	}

	return r.req(r.h.Checkout, ex, "")
}

func (r *offerRig) to(day string) {
	r.t.Helper()

	at, err := time.Parse("2006-01-02 15:04", day)
	if err != nil {
		r.t.Fatal(err)
	}

	r.clk.add(at.Sub(r.clk.now()))
}

func ask(q Quote) string { return fmt.Sprintf("%d/%d", q.Month.USD, q.Year.USD) }

// An offer from its draft to the day after it: off, on, sold, over by itself.
func TestOfferFromDraftToItsEnd(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	ctx := context.Background()

	id := r.draft("Launch offer", "2026-10-05", "2026-10-25")

	// A draft shows to nobody.
	if q := r.h.Offers.Quote(ctx, ""); ask(q) != "12/99" || strings.Contains(r.pages(r.cookie, "/app/billing"), "Launch offer") {
		t.Fatalf("a draft is on: %s", ask(q))
	}

	// The question shows the words that buyers will read.
	asked := r.show("do=on&id=" + id)
	words := "Launch offer, if you start by 25 October 2026 (UTC). You keep this price for as long as you stay subscribed. The full price is $12 a month."

	for _, want := range []string{words, "$99 a year.", "from <b>5 October 2026</b> to <b>25 October 2026</b>"} {
		if !strings.Contains(asked, want) {
			t.Errorf("the question lacks %q", want)
		}
	}

	if len(r.dodo.log) != 0 {
		t.Fatalf("looking at it called Dodo: %v", r.dodo.log)
	}

	if why := r.turnOn(id); why != "" {
		t.Fatalf("not turned on: %s", why)
	}

	// Two discounts at Dodo, each for one product. Neither has a last day: an
	// expiry might take it off a first payment that comes after the free trial.
	if len(r.dodo.codes) != 2 {
		t.Fatalf("%d discounts at Dodo, want 2", len(r.dodo.codes))
	}

	for _, d := range r.dodo.codes {
		off := map[any]float64{"pdt_monthly": 300, "pdt_yearly": 2000}[d["restricted_to"].([]any)[0]]
		opt := d["currency_options"].([]any)[0].(map[string]any)

		if d["type"] != "flat" || d["amount"] != off || opt["max_amount_possible"] != off || opt["is_default"] != true ||
			d["expires_at"] != nil || d["subscription_cycles"] != nil || d["usage_limit"] != nil {
			t.Errorf("discount %v", d)
		}
	}

	// It is planned until its first day, and then on without a press.
	if q := r.h.Offers.Quote(ctx, ""); ask(q) != "12/99" {
		t.Fatalf("on before its first day: %s", ask(q))
	}

	r.to("2026-10-05 00:00")

	if q := r.h.Offers.Quote(ctx, ""); ask(q) != "9/79" {
		t.Fatalf("on its first day: %s", ask(q))
	}

	page := r.pages(r.cookie, "/app/billing")
	for _, want := range []string{words, "$79 <small>a year", "price=900", "price=7900"} {
		if !strings.Contains(page, want) {
			t.Errorf("Billing lacks %q", want)
		}
	}

	out, err := r.buy("price", "900")
	if err != nil || location(t, out) != "https://checkout.dodo.invalid/cks_1" {
		t.Fatalf("checkout: %v", err)
	}

	codes, _ := r.dodo.last["discount_codes"].([]any)
	if len(codes) != 1 || r.dodo.codes[codes[0].(string)]["amount"] != 300.0 {
		t.Errorf("checkout has the codes %v", codes)
	}

	if flags := r.dodo.last["feature_flags"].(map[string]any); flags["allow_discount_code"] != false {
		t.Error("checkout has a box for another code")
	}

	meta := r.dodo.last["metadata"].(map[string]any)
	if meta["usd"] != "9" || meta["offer_id"] != id || meta["period"] != "month" || meta["keep_years"] != "0" || meta["full_usd"] != "12" {
		t.Errorf("metadata %v", meta)
	}

	// Dodo repeats the metadata: Billing says what is paid, and the offer
	// counts one buyer however often the subscription is spoken of.
	for i := range 3 {
		r.sold(fmt.Sprintf("m%d", i), "active", meta, "pdt_monthly")
	}

	if page := r.pages(r.cookie, "/app/billing"); !strings.Contains(page, "$9 a month before tax, for as long as you stay subscribed") {
		t.Error("Billing does not say what this team pays")
	}

	if o, _, _ := r.repo.OfferByID(ctx, 0+r.repo.offers[0].ID); o.Buyers != 1 {
		t.Errorf("%d buyers, want 1", o.Buyers)
	}

	// The last minute, and the first one after it. Nobody presses anything.
	r.to("2026-10-25 23:59")

	if q := r.h.Offers.Quote(ctx, ""); ask(q) != "9/79" {
		t.Errorf("in its last minute: %s", ask(q))
	}

	r.to("2026-10-26 00:00")

	if q := r.h.Offers.Quote(ctx, ""); ask(q) != "12/99" || q.Month.Offer != nil {
		t.Errorf("after its last day: %s", ask(q))
	}

	// Who bought in time still pays what they were sold.
	if page := r.pages(r.cookie, "/app/billing"); !strings.Contains(page, "$9 a month before tax, for as long as") {
		t.Error("the price of a buyer went up with the end of the offer")
	}
}

// sold delivers a subscription event of Dodo with the metadata of a checkout.
func (r *offerRig) sold(id, status string, meta map[string]any, product string) {
	r.t.Helper()

	body, _ := json.Marshal(map[string]any{"type": "subscription." + status, "data": map[string]any{
		"subscription_id": "sub_1", "status": status, "product_id": product, "metadata": meta,
		"next_billing_date": r.clk.now().AddDate(0, 0, 14).Format(time.RFC3339), "customer": map[string]string{"customer_id": "cus_1"},
	}})

	if err := r.deliver(id, body, fmt.Sprint(r.clk.now().Unix()), ""); err != nil {
		r.t.Fatal(err)
	}
}

// A page that was open when the offer ended still shows the lower price. The
// buyer sees the true one before anything opens, and decides.
func TestBuyerSeesTheTruePriceBeforePaying(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	id := r.draft("Launch offer", "2026-10-04", "2026-10-25")

	if why := r.turnOn(id); why != "" {
		t.Fatal(why)
	}

	stopped := func(when, price string, kv ...string) {
		t.Helper()

		r.dodo.log = nil

		out, err := r.buy(kv...)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}

		if page := html(t, out); !strings.Contains(page, `id="price-check"`) || !strings.Contains(page, "Pro is "+price+" now") || !strings.Contains(page, "Continue at "+strings.Fields(price)[0]) {
			t.Errorf("%s: the page does not ask with %s", when, price)
		}

		if len(r.dodo.log) != 0 {
			t.Errorf("%s: a checkout was opened: %v", when, r.dodo.log)
		}
	}

	opens := func(when string, kv ...string) {
		t.Helper()

		out, err := r.buy(kv...)
		if err != nil || location(t, out) != "https://checkout.dodo.invalid/cks_1" {
			t.Fatalf("%s: %v", when, err)
		}
	}

	// Seen before the offer: it is cheaper now, and that is said too.
	stopped("the full price was shown", "$9 a month", "price", "1200")

	// Dodo gives another price than the offer's, or knows no such code.
	r.dodo.off = 100
	stopped("Dodo takes less off", "$99 a year", "price", "7900", "period", "year")
	r.dodo.off = 0

	codes := r.dodo.codes
	r.dodo.codes = map[string]map[string]any{}
	stopped("Dodo lost the discount", "$12 a month", "price", "900")
	opens("agreed to the full price", "price", "1200")

	if r.dodo.last["discount_codes"] != nil {
		t.Error("a discount that Dodo refused went to checkout")
	}

	r.dodo.codes = codes

	// The offer is over.
	r.to("2026-10-26 02:00")
	stopped("the offer ended", "$99 a year", "price", "7900", "period", "year")
	opens("agreed to the full price of a year", "price", "9900", "period", "year")

	// Without an answer from Dodo an offer is not sold; the full price is, as
	// before: Dodo's own page shows it.
	r.dodo.down = true
	if out, err := r.buy("price", "1200"); err == nil && strings.Contains(html(t, out), "checkout.dodo") {
		t.Error("a checkout opened without Dodo")
	}
}

// Below $9 and $79 nothing is sold, whatever was typed here or at Dodo.
func TestNothingIsSoldBelowTheFloor(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})

	for _, bad := range [][2]string{{"8", "79"}, {"9", "78"}, {"0", "0"}, {"-9", "79"}, {"9.5", "79"}, {"", "79"}} {
		if why := r.says("do", "save", "name", "Cheap", "month", bad[0], "year", bad[1], "keep", "0"); why == "" || len(r.repo.offers) != 0 {
			t.Errorf("an offer at %v was stored", bad)
		}
	}

	// One that got into the table another way is not offered and not turned on.
	on := &store.Offer{ID: 900, Name: "Slip", Month: 5, Year: 40, StartsAt: r.clk.now().Add(-time.Hour), EndsAt: r.clk.now().Add(time.Hour), OnAt: r.clk.now(), FullMonth: 12, FullYear: 99, Mode: DodoLive}
	r.repo.offers = append(r.repo.offers, on)

	if err := r.h.Offers.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	if q := r.h.Offers.Quote(context.Background(), ""); ask(q) != "12/99" {
		t.Errorf("sold at %s", ask(q))
	}

	draft := *on
	draft.ID, draft.OnAt = 901, time.Time{}
	r.repo.offers = append(r.repo.offers, &draft)

	if why := r.turnOn("901"); !strings.Contains(why, "No offer goes below $9 a month or $79 a year") {
		t.Errorf("turned on: %q", why)
	}

	// A price at Dodo below the floor stops the checkout.
	r.dodo.prices["pdt_monthly"] = 500

	if _, err := r.buy("price", "500"); err == nil || !strings.Contains(err.Error(), "we stopped before you pay") || r.dodo.last != nil {
		t.Errorf("a checkout at $5 opened: %v", err)
	}
}

// The full price has to be real: raised first, asked for as long as an offer
// ran, and the same at Dodo.
func TestOfferIsRefusedWhereItWouldNotBeTrue(t *testing.T) {
	r := newOfferRig(t, StandardPrice)

	if why := r.turnOn(r.draft("Too early", "2026-10-05", "2026-10-25")); !strings.Contains(why, "Raise the full price first") {
		t.Errorf("an offer that takes nothing off: %q", why)
	}

	r = newOfferRig(t, Price{12, 99})

	refused := func(want, name, first, last string, kv ...string) {
		t.Helper()

		if why := r.turnOn(r.draft(name, first, last, kv...)); !strings.Contains(why, want) {
			t.Errorf("%s: %q, want %q", name, why, want)
		}

		if len(r.dodo.codes) != 0 && want != "" && strings.Contains(want, "Dodo") {
			t.Errorf("%s: %d discounts are left at Dodo", name, len(r.dodo.codes))
		}
	}

	refused("Pick its first and its last day", "No days", "", "")
	refused("62 days at most", "Always on", "2026-10-05", "2026-12-31")
	refused("Its last day has passed", "Past", "2026-09-01", "2026-09-10")
	refused("within a year", "Far off", "2028-01-01", "2028-01-10")

	r.dodo.prices["pdt_yearly"] = 7900
	refused("The product at Dodo Payments costs $79 a year, and the full price here is $99", "Not raised at Dodo", "2026-10-05", "2026-10-25")

	r.dodo.prices["pdt_yearly"], r.dodo.off = 9900, 100
	refused("Dodo Payments would charge $10 and not $9", "Another price", "2026-10-05", "2026-10-25")

	r.dodo.off, r.dodo.down = 0, true
	refused("Dodo Payments did not answer", "Down", "2026-10-05", "2026-10-25")
	r.dodo.down = false

	// 5 to 25 October is 21 days: the next one waits until 16 November.
	refused("", "First", "2026-10-05", "2026-10-25")
	refused("too soon after this one", "Before it", "2026-10-04", "2026-10-04", "id", "")
	refused("can begin on 16 November 2026", "Beside it", "2026-10-10", "2026-10-12")
	refused("can begin on 16 November 2026", "Right after", "2026-11-15", "2026-11-20")

	// One with a code is for the people who have its link.
	refused("", "For a group", "2026-10-05", "2027-06-30", "code", "partner26")
	refused("Another offer has this code", "The same code", "2026-10-05", "2026-10-10", "code", "PARTNER26")
	refused("", "In time", "2026-11-16", "2026-11-20")
}

// An offer behind a code shows with its link only, and never adds to another.
func TestOffersDoNotAddUp(t *testing.T) {
	r := newOfferRig(t, Price{15, 120})
	ctx := context.Background()

	all := r.draft("For all", "2026-10-04", "2026-10-25", "month", "10", "year", "110")
	some := r.draft("For friends", "2026-10-04", "2026-10-25", "month", "12", "year", "90", "code", "Friends", "keep", "1", "most", "1")

	for _, id := range []string{all, some} {
		if why := r.turnOn(id); why != "" {
			t.Fatal(why)
		}
	}

	for code, want := range map[string]string{"": "10/110", "FRIENDS": "10/90", " friends ": "10/90", "OTHER": "10/110", "<x>": "10/110"} {
		if q := r.h.Offers.Quote(ctx, code); ask(q) != want || q.Known != (want == "10/90") {
			t.Errorf("code %q: %s known %v, want %s", code, ask(q), q.Known, want)
		}
	}

	if page := r.pages(r.cookie, "/app/billing"); strings.Contains(page, "For friends") || strings.Contains(page, "FRIENDS") {
		t.Error("Billing shows everybody the offer of a group")
	}

	page := r.pages(r.cookie, "/app/billing?offer=friends")
	if !strings.Contains(page, "It is the price of your first payment. After that you pay the full price, $120 a year.") || !strings.Contains(page, "price=9000&amp;offer=FRIENDS") {
		t.Error("Billing does not show the group its offer")
	}

	if _, err := r.buy("price", "9000", "period", "year", "offer", "FRIENDS"); err != nil {
		t.Fatal(err)
	}

	if codes := r.dodo.last["discount_codes"].([]any); len(codes) != 1 {
		t.Errorf("%d discounts in one checkout", len(codes))
	}

	var kept map[string]any
	for _, d := range r.dodo.codes {
		if d["amount"] == 3000.0 {
			kept = d
		}
	}

	if kept["subscription_cycles"] != 1.0 || kept["usage_limit"] != 1.0 {
		t.Errorf("the discount of a year is %v", kept)
	}

	// Its one place is taken: the link shows what everybody is asked.
	r.sold("m1", "active", r.dodo.last["metadata"].(map[string]any), "pdt_yearly")

	if err := r.h.Offers.Load(ctx); err != nil {
		t.Fatal(err)
	}

	if q := r.h.Offers.Quote(ctx, "FRIENDS"); ask(q) != "10/110" || q.Known {
		t.Errorf("a full offer is still sold: %s", ask(q))
	}

	if page := r.pages(r.cookie, "/app/billing"); !strings.Contains(page, "$90 a year before tax for the first payment, then the full price, $120 a year") {
		t.Error("Billing does not say when the price ends")
	}

	// After a change to another period the noted price is not the one paid.
	r.sold("m2", "active", r.dodo.last["metadata"].(map[string]any), "pdt_monthly")

	if page := r.pages(r.cookie, "/app/billing"); strings.Contains(page, `id="pays"`) {
		t.Error("Billing names a price that is not known")
	}
}

func TestStoppedOfferIsOffAtOnce(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	id := r.draft("Launch offer", "2026-10-04", "2026-10-25")

	if why := r.turnOn(id); why != "" {
		t.Fatal(why)
	}

	// What people were told is not changed under them.
	if why := r.says("do", "save", "id", id, "name", "Launch offer", "month", "10", "year", "90", "keep", "0"); !strings.Contains(why, "Stop it and make a new one") {
		t.Errorf("it was changed while on: %q", why)
	}

	if why := r.says("do", "delete", "id", id); why == "" {
		t.Error("it was deleted while on")
	}

	if why := r.says("do", "stop", "id", id); why != "" {
		t.Fatalf("stop: %s", why)
	}

	if q := r.h.Offers.Quote(context.Background(), ""); ask(q) != "12/99" {
		t.Errorf("still sold at %s", ask(q))
	}

	// The discounts stay as they are: who bought keeps the price, and no
	// checkout that the site opens names them any more.
	if len(r.dodo.codes) != 2 {
		t.Errorf("%d discounts are left at Dodo, want both", len(r.dodo.codes))
	}

	for _, line := range r.dodo.log {
		if strings.HasPrefix(line, "PATCH ") {
			t.Errorf("stopping changed Dodo: %s", line)
		}
	}

	for _, d := range r.dodo.codes {
		if d["expires_at"] != nil {
			t.Errorf("a stopped discount ends at %v", d["expires_at"])
		}
	}
}

// An offer that was made against another full price, or in Dodo's test mode,
// takes off what is not known to be right: it is not shown.
func TestOfferOfAnotherPriceOrModeIsNotShown(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	ctx := context.Background()

	if why := r.turnOn(r.draft("Launch offer", "2026-10-04", "2026-10-25")); why != "" {
		t.Fatal(why)
	}

	SetFullPrice(Price{15, 120})

	if q := r.h.Offers.Quote(ctx, ""); ask(q) != "15/120" {
		t.Errorf("after the full price went up: %s", ask(q))
	}

	if !strings.Contains(r.show(""), "It is not shown") {
		t.Error("the operators are not told")
	}

	SetFullPrice(Price{12, 99})
	r.h.Billing.cfg.DodoMode = DodoTest

	if q := r.h.Offers.TestQuote(ctx, ""); ask(q) != "12/99" {
		t.Errorf("a live offer in test mode: %s", ask(q))
	}

	if q := r.h.Offers.Quote(ctx, ""); ask(q) != "12/99" {
		t.Errorf("the public sees %s while checkout is a test", ask(q))
	}
}

func TestOffersAreForOperatorsOnly(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	r.draft("Launch offer", "2026-10-04", "2026-10-25")

	ex := exchange(r.cookie, nil)
	ex.Path = offersPath

	if out, err := r.req(r.h.AdminOffers, ex, ""); err == nil && strings.Contains(html(t, out), "Launch offer") {
		t.Error("a member reads the offers")
	}

	ex = exchange(r.cookie, url.Values{"csrf": {r.s.CSRF}, "do": {"on"}, "id": {fmt.Sprint(r.repo.offers[0].ID)}})
	ex.Path = offersPath
	_, _ = r.req(r.h.AdminOffersPost, ex, "")

	ex = exchange(r.admin, url.Values{"csrf": {"wrong"}, "do": {"on"}, "id": {fmt.Sprint(r.repo.offers[0].ID)}})
	ex.Path = offersPath
	_, _ = r.req(r.h.AdminOffersPost, ex, "")

	if !r.repo.offers[0].OnAt.IsZero() || len(r.dodo.log) != 0 {
		t.Error("somebody else turned it on")
	}
}

func TestOfferStepsAreInTheAuditLog(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	log := &fakeAuditRepo{users: r.repo}
	r.h.d.Audit = NewAudit(log, 0, r.clk.now, nil)

	id := r.draft("Launch offer", "2026-10-04", "2026-10-25")
	_ = r.turnOn(id)
	_, _ = r.press("do", "stop", "id", id)
	_, _ = r.press("do", "delete", "id", r.draft("A slip", "", ""))
	_ = r.changeFloor(7, 60)

	var said []string
	for _, row := range log.rows {
		said = append(said, describe(row))
	}

	want := `Saved the offer "Launch offer".|Turned on the offer "Launch offer".|Stopped the offer "Launch offer".|Saved the offer "A slip".|Deleted the draft of the offer "A slip".|Changed the lowest price of Pro for a month and a year, "$9 and $79 to $7 and $60".`
	if got := strings.Join(said, "|"); got != want {
		t.Errorf("the log says\n%s\nwant\n%s", got, want)
	}
}

// asks sends the form for the lowest price, and gives the page or what is wrong.
func (r *offerRig) asks(month, year string) (page, why string) {
	r.t.Helper()

	ex := exchange(r.admin, nil)
	ex.Path, ex.Query = offersPath, url.Values{"do": {"floor"}, "month": {month}, "year": {year}}

	out, err := r.req(r.h.AdminOffers, ex, "")
	if err != nil {
		return "", err.Error()
	}

	return html(r.t, out), ""
}

// changeFloor presses the way the page does: the form, the question, the press.
func (r *offerRig) changeFloor(month, year int) string {
	r.t.Helper()

	was := Floor()
	page, why := r.asks(fmt.Sprint(month), fmt.Sprint(year))

	if why != "" {
		return why
	}

	if !strings.Contains(page, "Change the lowest price?") {
		r.t.Fatal("no question before the change")
	}

	if want := fmt.Sprintf("$%d now, <b>$%d</b> after", was.Month, month); !strings.Contains(page, want) {
		r.t.Errorf("the question does not say %q", want)
	}

	if Floor() != was {
		r.t.Error("looking at the question changed the lowest price")
	}

	return r.says("do", "floor", "month", fmt.Sprint(month), "year", fmt.Sprint(year), "was_month", fmt.Sprint(was.Month), "was_year", fmt.Sprint(was.Year))
}

// Every place that knows the lowest price goes by the new one at once.
func TestALowerFloorCountsAtOnce(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})
	ctx := context.Background()

	on := r.draft("Launch offer", "2026-10-04", "2026-10-25")
	if why := r.turnOn(on); why != "" {
		t.Fatal(why)
	}

	cheaper := []string{"do", "save", "name", "For friends", "month", "7", "year", "60", "keep", "0", "code", "FRIENDS", "first", "2026-10-04", "last", "2026-10-25"}
	if why := r.says(cheaper...); !strings.Contains(why, "No offer goes below $9 a month or $79 a year") {
		t.Errorf("below the floor of now: %q", why)
	}

	if why := r.changeFloor(7, 60); why != "" {
		t.Fatalf("the floor stays: %s", why)
	}

	// Nothing else moved: the offer that is on, and the full price.
	if q := r.h.Offers.Quote(ctx, ""); ask(q) != "9/79" || FullPrice() != (Price{12, 99}) {
		t.Errorf("everybody is asked %s, in full %v", ask(q), FullPrice())
	}

	page := r.show("")
	if !strings.Contains(page, "$7 <small>a month</small>") || !strings.Contains(page, "$60 a year. <a") {
		t.Error("the page does not name the new lowest price")
	}

	if why := r.says(cheaper...); why != "" {
		t.Fatalf("at the new floor: %s", why)
	}

	if why := r.turnOn(fmt.Sprint(r.repo.offers[1].ID)); why != "" {
		t.Fatalf("at the new floor: %s", why)
	}

	if q := r.h.Offers.Quote(ctx, "FRIENDS"); ask(q) != "7/60" {
		t.Errorf("the link asks %s", ask(q))
	}

	if out, err := r.buy("price", "700", "offer", "FRIENDS"); err != nil || r.dodo.last == nil {
		t.Errorf("no checkout at the new floor: %v, %v", out, err)
	}

	if why := r.says("do", "save", "name", "Less", "month", "6", "year", "60", "keep", "0"); !strings.Contains(why, "No offer goes below $7 a month or $60 a year") {
		t.Errorf("below the new floor: %q", why)
	}

	// An instance that starts now, or did not see the press, reads it.
	floorPrice.Store(nil)

	if err := r.h.Offers.Load(ctx); err != nil || Floor() != (Price{7, 60}) {
		t.Errorf("read again: %v, %v", Floor(), err)
	}
}

func TestAHigherFloorStopsAtWhatIsPromised(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})

	id := r.draft("Launch offer", "2026-10-06", "2026-10-25")

	// A draft holds nothing up. It cannot be turned on then.
	if why := r.changeFloor(10, 89); why != "" {
		t.Fatalf("over a draft: %s", why)
	}

	if why := r.turnOn(id); !strings.Contains(why, "No offer goes below $10 a month or $89 a year") {
		t.Errorf("a draft below the floor: %q", why)
	}

	if why := r.changeFloor(9, 79); why != "" {
		t.Fatal(why)
	}

	if why := r.turnOn(id); why != "" {
		t.Fatal(why)
	}

	refused := func(when string) {
		t.Helper()

		why := r.changeFloor(9, 80)
		for _, want := range []string{"“Launch offer” is turned on at $9 a month and $79 a year", "25 October 2026"} {
			if !strings.Contains(why, want) {
				t.Errorf("%s: %q, want %q", when, why, want)
			}
		}

		// Nor by a press without the question before it.
		if why := r.says("do", "floor", "month", "9", "year", "80", "was_month", "9", "was_year", "79"); !strings.Contains(why, "Launch offer") || r.repo.floor != [2]int{9, 79} {
			t.Errorf("%s: a press alone: %q", when, why)
		}
	}

	refused("planned")
	r.to("2026-10-10 12:00")
	refused("on")

	r.to("2026-10-26 12:00")

	if why := r.changeFloor(10, 89); why != "" {
		t.Errorf("after its last day: %s", why)
	}
}

func TestFloorsThatAreRefused(t *testing.T) {
	r := newOfferRig(t, Price{12, 99})

	for _, c := range []struct {
		month, year int
		want        string
	}{
		{0, 79, "Of $0 nothing would be left"}, {9, 0, "Of $0 nothing would be left"}, {-3, 79, "whole dollars"}, {9, 108, "below twelve months"},
		{9, 79, "already"}, {13, 99, "The full price is $12 a month and $99 a year"}, {12, 100, "The full price is"},
	} {
		if why := r.changeFloor(c.month, c.year); !strings.Contains(why, c.want) {
			t.Errorf("%d and %d: %q, want %q", c.month, c.year, why, c.want)
		}
	}

	if _, why := r.asks("x", "60"); !strings.Contains(why, "Type both prices in whole dollars") {
		t.Error("letters are taken for a price")
	}

	// Somebody else changed it after the page was read.
	if why := r.says("do", "floor", "month", "7", "year", "60", "was_month", "8", "was_year", "79"); !strings.Contains(why, "changed meanwhile") {
		t.Errorf("a stale page: %q", why)
	}

	if r.repo.floor != [2]int{9, 79} {
		t.Errorf("the floor is %v", r.repo.floor)
	}

	// A member cannot.
	ex := exchange(r.cookie, url.Values{"csrf": {r.s.CSRF}, "do": {"floor"}, "month": {"1"}, "year": {"10"}, "was_month": {"9"}, "was_year": {"79"}})
	ex.Path = offersPath

	if _, _ = r.req(r.h.AdminOffersPost, ex, ""); r.repo.floor != [2]int{9, 79} {
		t.Error("a member changed the lowest price")
	}
}

// Settings below the floor do not sell below it.
func TestSettingsBelowTheFloorAreLifted(t *testing.T) {
	r := newOfferRig(t, Price{8, 99})

	if err := r.h.Offers.Load(context.Background()); err != nil || FullPrice() != (Price{9, 99}) {
		t.Fatalf("the full price is %v, %v", FullPrice(), err)
	}

	r.repo.floor = [2]int{5, 40}

	if err := r.h.Offers.Load(context.Background()); err != nil || FullPrice() != (Price{8, 99}) {
		t.Fatalf("with a lower floor the full price is %v, %v", FullPrice(), err)
	}
}

// Dodo's fee on $9: 6% is 54 cents, and 14% of $11.43 is $1.61, and 40 cents.
func TestWhatIsLeftAfterTheFee(t *testing.T) {
	for _, c := range [][3]int{{9, 806, 699}, {79, 7386, 6455}, {1, 54, 42}, {0, -40, -40}} {
		if usual, least := keptOf(c[0]); usual != c[1] || least != c[2] {
			t.Errorf("$%d leaves %d, %d at the least, want %d and %d", c[0], usual, least, c[1], c[2])
		}
	}
}

func TestFullPriceSettings(t *testing.T) {
	for _, c := range []struct {
		month, year string
		want        Price
		ok          bool
	}{
		{"", "", StandardPrice, true}, {"12", "99", Price{12, 99}, true}, {" $12 ", "$99", Price{12, 99}, true}, {"12", "", Price{12, 79}, true},
		{"8", "78", Price{8, 78}, true}, {"0", "79", StandardPrice, false}, {"-1", "", StandardPrice, false}, {"9", "0", StandardPrice, false}, {"12.5", "99", StandardPrice, false}, {"9", "108", StandardPrice, false},
		{"120000", "99", StandardPrice, false}, {"x", "", StandardPrice, false},
	} {
		if p, err := ParseFullPrice(c.month, c.year); p != c.want || (err == nil) != c.ok {
			t.Errorf("%q and %q: %v, %v", c.month, c.year, p, err)
		}
	}
}
