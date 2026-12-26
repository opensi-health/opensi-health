package account

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// /admin/offers: the full price, the lowest price, the offers, and preparing,
// turning on and stopping one. A draft shows to nobody. Turning on asks first, with the very
// words that buyers will read.

const (
	offersPath = "/admin/offers"
	pageOffers = "app_offers"
)

var offersDone = map[string]string{
	"saved":   "Saved. Nobody sees it until you turn it on.",
	"on":      "The offer is on. Dodo Payments confirmed the price.",
	"stopped": "Stopped. New people pay the full price. Whoever bought keeps theirs.",
	"deleted": "The draft is deleted.",
	"floor":   "The lowest price is changed.",
}

// offerRow is an offer as the operators see it.
type offerRow struct {
	ID                 uint64
	Name, Code, Link   string
	Month, Year, Keep  string
	Days, State        string
	StateName, Dot     string
	Buyers             string
	Draft, Live, Early bool // Live: it can be stopped; Early: it has not begun
}

var offerStates = map[string]string{
	offerDraft: "Draft", offerPlanned: "Planned", offerRuns: "On", offerFull: "Full", offerOver: "Over", offerStopped: "Stopped", offerOff: "Not shown",
}

func (h *Handlers) offerRow(f store.Offer) offerRow {
	st := h.Offers.state(f)
	r := offerRow{
		ID: f.ID, Name: f.Name, Code: f.Code, Month: dollars(f.Month), Year: dollars(f.Year), Keep: "Whoever buys keeps this price for as long as they stay",
		State: st, Days: "No days picked yet", Buyers: "Nobody has bought it yet", Draft: st == offerDraft,
		Live: st == offerPlanned || st == offerRuns || st == offerFull || st == offerOff, Early: st == offerPlanned,
	}

	r.StateName, r.Dot = offerStates[st], "nodata"

	switch st {
	case offerRuns:
		r.Dot = "ok"
	case offerOff:
		r.Dot = "degraded"
	}

	if f.Code != "" {
		r.Link = strings.TrimRight(h.d.BaseURL, "/") + "/pricing?offer=" + url.QueryEscape(f.Code)
	}

	if f.KeepYears > 0 {
		r.Keep = "Whoever buys keeps this price for " + quantity(f.KeepYears, "year", "years")
	}

	if f.Buyers > 0 {
		r.Buyers = quantity(f.Buyers, "person", "people") + " bought it"
	}

	if f.MaxBuyers > 0 {
		r.Buyers += ", of " + grouped(f.MaxBuyers) + " who can"
	}

	if !f.StartsAt.IsZero() && !f.EndsAt.IsZero() {
		r.Days = "From " + shortDay(f.StartsAt) + " to " + shortDay(throughDay(f.EndsAt))
	}

	return r
}

// offerForm is the form as it was typed.
type offerForm struct {
	ID                                               uint64
	Name, Code, Month, Year, First, Last, Keep, Most string
}

func formOf(f store.Offer) *offerForm {
	o := &offerForm{ID: f.ID, Name: f.Name, Code: f.Code, Month: strconv.Itoa(f.Month), Year: strconv.Itoa(f.Year), Keep: strconv.Itoa(f.KeepYears)}

	if f.MaxBuyers > 0 {
		o.Most = strconv.Itoa(f.MaxBuyers)
	}

	if !f.StartsAt.IsZero() {
		o.First = f.StartsAt.UTC().Format(time.DateOnly)
	}

	if !f.EndsAt.IsZero() {
		o.Last = throughDay(f.EndsAt).Format(time.DateOnly)
	}

	return o
}

// read turns the form into an offer.
func (in offerForm) read() (store.Offer, error) {
	f := store.Offer{ID: in.ID, Name: strings.Join(strings.Fields(in.Name), " ")}

	if strings.TrimSpace(in.Code) != "" {
		if f.Code = cleanOfferCode(in.Code); f.Code == "" {
			return f, httpx.BadRequest("A code is letters and digits, 24 at most.")
		}
	}

	for _, n := range []struct {
		raw string
		to  *int
		bad string
	}{
		{in.Month, &f.Month, "Type the price of a month in whole dollars."},
		{in.Year, &f.Year, "Type the price of a year in whole dollars."},
		{in.Keep, &f.KeepYears, "Pick how long a buyer keeps the price."},
		{in.Most, &f.MaxBuyers, "Type how many can take it, or leave it empty for no limit."},
	} {
		raw := strings.TrimPrefix(strings.TrimSpace(n.raw), "$")
		if raw == "" && n.to == &f.MaxBuyers {
			continue
		}

		v, err := strconv.Atoi(raw)
		if err != nil {
			return f, httpx.BadRequest(n.bad)
		}

		*n.to = v
	}

	for _, d := range []struct {
		raw string
		to  *time.Time
		add int
	}{{in.First, &f.StartsAt, 0}, {in.Last, &f.EndsAt, 1}} {
		if raw := strings.TrimSpace(d.raw); raw != "" {
			t, err := time.Parse(time.DateOnly, raw)
			if err != nil {
				return f, httpx.BadRequest("Pick its first and its last day.")
			}

			*d.to = t.AddDate(0, 0, d.add)
		}
	}

	if !f.StartsAt.IsZero() && !f.EndsAt.IsZero() && !f.EndsAt.After(f.StartsAt) {
		return f, httpx.BadRequest("Its last day is before its first.")
	}

	return f, checkOffer(f)
}

// offerAsk is the question before an offer is turned on.
type offerAsk struct {
	offerRow
	First, Last  string
	Card         Card
	FullMonth    string
	FullYear     string
	Sells, Tests bool
}

func (h *Handlers) offerAsk(f store.Offer) *offerAsk {
	full := FullPrice()
	q := Quote{Month: Line{USD: f.Month, Full: full.Month, Offer: &f}, Year: Line{USD: f.Year, Full: full.Year, Offer: &f}}

	if f.Month == full.Month {
		q.Month.Offer = nil
	}

	if f.Year == full.Year {
		q.Year.Offer = nil
	}

	return &offerAsk{
		offerRow: h.offerRow(f), First: longDay(f.StartsAt), Last: longDay(throughDay(f.EndsAt)), Card: q.Put(Card{Plan: Pro}),
		FullMonth: dollars(full.Month), FullYear: dollars(full.Year), Sells: h.Billing.Offers(Dodo, Pro), Tests: h.Billing.DodoTesting(),
	}
}

func (h *Handlers) offerNamed(ctx *gofr.Context, raw string) (store.Offer, error) {
	id, _ := strconv.ParseUint(raw, 10, 64)

	f, ok, err := h.Offers.repo.OfferByID(ctx, id)
	if err == nil && !ok {
		err = errOfferGone
	}

	return f, err
}

// AdminOffers is GET /admin/offers. Opening a page changes nothing.
func (h *Handlers) AdminOffers(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) {
		return h.notHere(ctx)
	}

	q := httpx.From(ctx).Query
	data := map[string]any{"Done": offersDone[q.Get("done")]}

	switch do := q.Get("do"); do {
	case "":
	case "new":
		form := &offerForm{Month: strconv.Itoa(Floor().Month), Year: strconv.Itoa(Floor().Year), Keep: "0"}

		// A copy of an old one, without its days.
		if from := q.Get("from"); from != "" {
			f, err := h.offerNamed(ctx, from)
			if err != nil {
				return h.offersPage(ctx, s, data, err)
			}

			form = formOf(f)
			form.ID, form.First, form.Last = 0, "", ""
		}

		data["Form"] = form
	case "floor":
		return h.floorPage(ctx, s, q, data)
	case "edit", "on", "stop", "delete":
		f, err := h.offerNamed(ctx, q.Get("id"))
		if err != nil {
			return h.offersPage(ctx, s, data, err)
		}

		row := h.offerRow(f)

		switch {
		case do == "stop" && row.Live:
			data["Stop"] = &row
		case do == "stop" || !row.Draft:
			return h.offersPage(ctx, s, data, errOfferChanged)
		case do == "edit":
			data["Form"] = formOf(f)
		case do == "delete":
			data["Delete"] = &row
		default:
			all, err := h.Offers.repo.Offers(ctx, offerList)
			if err == nil {
				err = h.Offers.checkTurnOn(f, all)
			}

			if err != nil {
				return h.offersPage(ctx, s, map[string]any{"Form": formOf(f)}, err)
			}

			data["On"] = h.offerAsk(f)
		}
	default:
		return h.notHere(ctx)
	}

	return h.offersPage(ctx, s, data, nil)
}

func (h *Handlers) offersPage(ctx *gofr.Context, s *Session, data map[string]any, failure error) (any, error) {
	full, today := FullPrice(), h.d.Now().UTC()

	data["Title"], data["FullMonth"], data["FullYear"] = "Offers", dollars(full.Month), dollars(full.Year)
	floor := Floor()
	data["FloorMonth"], data["FloorYear"], data["FloorNow"] = dollars(floor.Month), dollars(floor.Year), newFloorView(floor)
	data["AtFloor"], data["Sells"], data["Tests"] = full == floor, h.Billing.Offers(Dodo, Pro), h.Billing.DodoTesting()
	data["Min"], data["NameMax"], data["CodeMax"] = today.Format(time.DateOnly), offerNameMax, offerCodeMax
	data["Max"], data["OfferDays"] = today.AddDate(0, 0, offerAhead+linkMaxDays).Format(time.DateOnly), offerMaxDays

	list, err := h.Offers.repo.Offers(ctx, offerList)
	if err != nil {
		return h.page(ctx, pageOffers, s, data, err)
	}

	var now, old []offerRow

	for _, f := range list {
		r := h.offerRow(f)

		if r.Draft || r.Live {
			now = append(now, r)
		} else {
			old = append(old, r)
		}

		if r.State == offerRuns && f.Code == "" && h.Billing.Offers(Dodo, Pro) {
			data["Running"] = &r
		}
	}

	data["Rows"], data["Over"] = now, old

	return h.page(ctx, pageOffers, s, data, failure)
}

// AdminOffersPost is POST /admin/offers, the operators' presses.
func (h *Handlers) AdminOffersPost(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) {
		return h.notHere(ctx)
	}

	form := httpx.From(ctx).Form
	id, _ := strconv.ParseUint(form.Get("id"), 10, 64)

	fail := func(err error) (any, error) { return h.offersPage(ctx, s, map[string]any{}, err) }

	switch form.Get("do") {
	case "save":
		in := offerForm{
			ID: id, Name: form.Get("name"), Code: form.Get("code"), Month: form.Get("month"), Year: form.Get("year"),
			First: form.Get("first"), Last: form.Get("last"), Keep: form.Get("keep"), Most: form.Get("most"),
		}

		f, err := in.read()
		if err != nil {
			return h.offersPage(ctx, s, map[string]any{"Form": &in}, err)
		}

		if err = h.saveOffer(ctx, &f); err != nil {
			h.audit(ctx, s, ActOfferSaved, targetOffer, f.ID, f.Name, err)

			return h.offersPage(ctx, s, map[string]any{"Form": &in}, err)
		}

		h.audit(ctx, s, ActOfferSaved, targetOffer, f.ID, f.Name, nil)

		return redirect(offersPath + "?done=saved")
	case "on":
		f, err := h.Offers.TurnOn(ctx, id)
		h.audit(ctx, s, ActOfferOn, targetOffer, id, f.Name, err)

		if err != nil {
			return fail(err)
		}

		return redirect(offersPath + "?done=on")
	case "stop":
		f, err := h.Offers.Stop(ctx, id)
		h.audit(ctx, s, ActOfferStopped, targetOffer, id, f.Name, err)

		if err != nil {
			return fail(err)
		}

		return redirect(offersPath + "?done=stopped")
	case "delete":
		f, err := h.offerNamed(ctx, form.Get("id"))
		if err != nil {
			return fail(err)
		}

		ok, err := h.Offers.repo.DeleteOffer(ctx, id)
		if err == nil && !ok {
			err = errOfferSeen
		}

		h.audit(ctx, s, ActOfferDeleted, targetOffer, id, f.Name, err)

		if err != nil {
			return fail(err)
		}

		return redirect(offersPath + "?done=deleted")
	case "floor":
		was, err := readFloor(form.Get("was_month"), form.Get("was_year"))
		if err != nil {
			return fail(err)
		}

		to, err := readFloor(form.Get("month"), form.Get("year"))
		if err == nil {
			err = h.Offers.ChangeFloor(ctx, was, to)
		}

		h.audit(ctx, s, ActOfferFloor, targetOffer, 0, was.words()+" to "+to.words(), err)

		if err != nil {
			return fail(err)
		}

		return redirect(offersPath + "?done=floor")
	}

	return fail(httpx.BadRequest("That is not something this page can do."))
}

// floorView is a lowest price with what Dodo leaves of it.
type floorView struct {
	Month, Year           string // as typed
	MonthUSD, YearUSD     string
	MonthKept, YearKept   string
	MonthLeast, YearLeast string
}

func newFloorView(p Price) *floorView {
	month, monthLeast := keptOf(p.Month)
	year, yearLeast := keptOf(p.Year)

	return &floorView{
		Month: strconv.Itoa(p.Month), Year: strconv.Itoa(p.Year), MonthUSD: dollars(p.Month), YearUSD: dollars(p.Year),
		MonthKept: centsUSD(month), YearKept: centsUSD(year), MonthLeast: centsUSD(monthLeast), YearLeast: centsUSD(yearLeast),
	}
}

func (p Price) words() string { return dollars(p.Month) + " and " + dollars(p.Year) }

func readFloor(month, year string) (p Price, err error) {
	for _, f := range []struct {
		raw string
		to  *int
	}{{month, &p.Month}, {year, &p.Year}} {
		if *f.to, err = strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(f.raw), "$")); err != nil {
			return Price{}, httpx.BadRequest("Type both prices in whole dollars.")
		}
	}

	return p, nil
}

// floorPage is the form for the lowest price, and with a price in the address
// the question before it changes.
func (h *Handlers) floorPage(ctx *gofr.Context, s *Session, q url.Values, data map[string]any) (any, error) {
	if err := h.Offers.Load(ctx); err != nil {
		return h.offersPage(ctx, s, data, err)
	}

	data["FeeRead"] = dodoFeeRead

	if !q.Has("month") && !q.Has("year") {
		data["Floor"] = newFloorView(Floor())

		return h.offersPage(ctx, s, data, nil)
	}

	p, err := readFloor(q.Get("month"), q.Get("year"))
	if err == nil {
		var all []store.Offer

		if all, err = h.Offers.repo.Offers(ctx, offerList); err == nil {
			err = h.Offers.checkFloor(p, all)
		}
	}

	if err != nil {
		form := newFloorView(Floor())
		form.Month, form.Year = q.Get("month"), q.Get("year")
		data["Floor"] = form

		return h.offersPage(ctx, s, data, err)
	}

	data["FloorAsk"] = newFloorView(p)

	return h.offersPage(ctx, s, data, nil)
}

// saveOffer stores a new draft, or a draft again.
func (h *Handlers) saveOffer(ctx *gofr.Context, f *store.Offer) error {
	if f.ID == 0 {
		id, err := h.Offers.repo.CreateOffer(ctx, *f, h.d.Now())
		f.ID = id

		return err
	}

	ok, err := h.Offers.repo.ChangeOffer(ctx, *f)
	if err == nil && !ok {
		err = errOfferSeen
	}

	return err
}
