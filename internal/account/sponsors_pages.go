package account

import (
	"encoding/base64"
	"errors"
	"html/template"
	"net/url"
	"slices"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/proof"
	"github.com/opensi-health/opensi-health/internal/sponsor"
	"github.com/opensi-health/opensi-health/internal/store"
)

const (
	pageSponsor       = "app_sponsor"
	pageSponsorOrder  = "app_sponsor_order"
	pageSponsorsAdmin = "app_sponsors"

	// SponsorPath is the page that says what the sign is and takes an ask.
	SponsorPath = "/sponsor"
	// SponsorOrderPath is the page of one ask, and takes the form with a logo.
	SponsorOrderPath  = "/sponsor/order"
	sponsorPayPath    = "/sponsor/pay"
	sponsorLogoPath   = "/sponsor/logo/"
	sponsorLogoFile   = "/sponsor/logo/{file}"
	sponsorsAdminPath = "/admin/sponsors"
)

// Register adds the routes.
func (s *Sponsors) Register(app *gofr.App) {
	app.GET(SponsorPath, s.Page)
	app.POST(SponsorPath, s.Post)
	app.GET(SponsorOrderPath, s.OrderPage)
	app.POST(SponsorOrderPath, s.OrderPost)
	app.GET(sponsorPayPath, s.Pay)
	app.GET(sponsorLogoFile, s.Logo)
	app.GET(sponsorsAdminPath, s.AdminPage)
	app.POST(sponsorsAdminPath, s.AdminPost)
}

// visitor is who looks, when they are signed in, and whether they may try the
// feature in test mode.
func (s *Sponsors) visitor(ctx *gofr.Context) (*Session, bool, error) {
	who, err := s.h.Session(ctx)
	if errors.Is(err, ErrNoSession) {
		return nil, false, nil
	}

	return who, who != nil && s.h.IsAdmin(who), err
}

// sponsorOffer is a length on the page.
type sponsorOffer struct {
	Key, Name, Price, Days, Starts string
	Secured, On                    bool
}

// sponsorUp is a sign that is lit, on the page.
type sponsorUp struct {
	Name, To string
	Secured  bool
}

func (s *Sponsors) offers(picked string) []sponsorOffer {
	set, live := s.book()
	now := s.now()
	out := make([]sponsorOffer, 0, len(sponsorLengths))

	for _, l := range sponsorLengths {
		o := sponsorOffer{
			Key: l.Key, Name: l.Name, Price: money(100*sponsor.Price(set, l.Key), set.Currency),
			Days: quantity(sponsor.Days(l.Key), "day", "days"), Secured: l.Key == sponsor.Secured, On: l.Key == picked,
		}

		if from := sponsor.Free(live, l.Key, now); from.After(now) {
			o.Starts = shortDay(from)
		}

		out = append(out, o)
	}

	return out
}

// Page is GET /sponsor.
func (s *Sponsors) Page(ctx *gofr.Context) (any, error) {
	who, admin, err := s.visitor(ctx)
	if err != nil {
		return nil, err
	}

	if !s.Sells(admin) {
		return s.h.notHere(ctx)
	}

	in := sponsorAsk{Length: httpx.From(ctx).Query.Get("length")}
	if sponsorLength(in.Length) == "" {
		in.Length = sponsor.Month
	}

	return s.show(ctx, who, in, nil)
}

func (s *Sponsors) show(ctx *gofr.Context, who *Session, in sponsorAsk, failure error) (any, error) {
	set, live := s.book()
	data := map[string]any{
		"Title": "Put your logo in the city", "Form": in, "Offers": s.offers(in.Length), "URLMax": sponsorURLMax,
		"Week": money(100*set.Week, set.Currency), "Secure": money(100*set.Secure, set.Currency), "SecuredWeek": money(100*(set.Week+set.Secure), set.Currency),
		"Test": s.testing(),
	}

	var lit []sponsorUp

	// That a sign is dark for now is nobody's business.
	for _, o := range sponsor.Lit(live, s.now()) {
		if !sponsor.IsDark(o) {
			lit = append(lit, sponsorUp{Name: o.Name, To: longDay(o.End()), Secured: sponsor.IsSecured(o, s.now())})
		}
	}

	data["Up"], data["Free"], data["Seats"] = lit, sponsor.FreeNow(live, s.now()), sponsor.Seats

	return s.h.page(ctx, pageSponsor, who, data, failure)
}

// Post is POST /sponsor: the website, the email address and the length.
func (s *Sponsors) Post(ctx *gofr.Context) (any, error) {
	who, admin, err := s.visitor(ctx)
	if err != nil {
		return nil, err
	}

	// While there is nothing to buy, a form gets what the page gets.
	if !s.Sells(admin) {
		return s.h.notHere(ctx)
	}

	ex := httpx.From(ctx)
	if !ex.SameOrigin(s.h.d.BaseURL) {
		return nil, httpx.Forbidden("Please send this form from the site.")
	}

	in := sponsorAsk{URL: ex.Form.Get("url"), Email: ex.Form.Get("email"), Length: ex.Form.Get("length")}

	// A field that no person sees.
	if ex.Form.Get("company_fax") != "" {
		return s.show(ctx, who, in, errSponsorOften)
	}

	o, err := s.ask(ctx, ex.IP, in)
	if err != nil {
		return s.show(ctx, who, in, err)
	}

	return redirect(SponsorOrderPath + "?token=" + o.Token)
}

// order is the order that a link's token names.
func (s *Sponsors) order(ctx *gofr.Context, token string) (store.SponsorOrder, bool, error) {
	if len(token) != 40 || strings.Trim(token, "0123456789abcdef") != "" {
		return store.SponsorOrder{}, false, nil
	}

	return s.repo.SponsorByToken(ctx, token)
}

// OrderPage is GET /sponsor/order: what became of one ask, for whoever has its
// link. A buyer who comes back from the payment page lands here too.
func (s *Sponsors) OrderPage(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	o, ok, err := s.order(ctx, ex.Query.Get("token"))
	if err != nil {
		return nil, err
	}

	if !ok {
		return s.h.notHere(ctx)
	}

	who, _, err := s.visitor(ctx)
	if err != nil {
		return nil, err
	}

	// The payment page adds the payment and the buyer's address to the link.
	// Both are taken off before anything is shown.
	if id := ex.Query.Get("payment_id"); id != "" || ex.Query.Has("status") || ex.Query.Has("email") {
		if err := s.look(ctx, o, id); err != nil {
			s.h.d.Logger.Errorf("sponsors: look at a payment: %v", err)
		}

		back := ""
		if ex.Query.Get("status") == "succeeded" {
			back = "&paid=1"
		}

		return redirect(SponsorOrderPath + "?token=" + o.Token + back)
	}

	return s.showOrder(ctx, who, o, orderView{paid: ex.Query.Get("paid") == "1", sent: ex.Query.Get("sent") == "1"}, nil)
}

// OrderPost is POST /sponsor/order: the rest of an ask, or another code.
func (s *Sponsors) OrderPost(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	if !ex.SameOrigin(s.h.d.BaseURL) {
		return nil, httpx.Forbidden("Please send this form from the site.")
	}

	who, admin, err := s.visitor(ctx)
	if err != nil {
		return nil, err
	}

	// A form that was too large was not read, so nothing says whose it is.
	if ex.TooLarge {
		return s.h.message(ctx, who, "That file is too large", errSponsorLarge.Error(), errSponsorLarge)
	}

	o, ok, err := s.order(ctx, ex.Form.Get("token"))
	if err != nil {
		return nil, err
	}

	if !ok {
		return s.h.notHere(ctx)
	}

	// Before its sign goes up a sponsor can have all the money back, and needs
	// nobody for that. It works while no new ones are taken too.
	if ex.Form.Get("do") == "undo" {
		if orderStep(o, s.now()) != "waits" {
			return s.showOrder(ctx, who, o, orderView{}, errSponsorUp)
		}

		if err := s.stop(ctx, o.ID, sponsor.Undone); err != nil {
			return nil, err
		}

		return redirect(SponsorOrderPath + "?token=" + o.Token + "#back")
	}

	v := orderView{rest: &sponsorRest{Name: ex.Form.Get("name"), Code: ex.Form.Get("code"), Agree: ex.Form.Get("agree") == "1"}}
	back := SponsorOrderPath + "?token=" + o.Token

	switch {
	case !s.Sells(admin):
		return s.showOrder(ctx, who, o, v, errSponsorOff)
	case o.State != store.SponsorAsked:
		return redirect(back)
	case ex.Form.Get("do") == "code":
		if err := s.anotherCode(ctx, ex.IP, o, ex.Form.Get("email")); err != nil {
			v.rest = nil

			return s.showOrder(ctx, who, o, v, err)
		}

		return redirect(back + "&sent=1#code")
	}

	if err := s.finish(ctx, ex.IP, o, *v.rest, ex.File); err != nil {
		// What was right stays.
		if now, ok, e := s.repo.SponsorByToken(ctx, o.Token); e == nil && ok {
			o = now
		}

		return s.showOrder(ctx, who, o, v, err)
	}

	return redirect(back)
}

// anotherCode sends a code to an address that somebody typed on the page.
func (s *Sponsors) anotherCode(ctx *gofr.Context, ip string, o store.SponsorOrder, typed string) error {
	email, ok := NormalizeEmail(typed)

	switch {
	case !ok:
		return errSponsorEmail
	case !sponsor.MailProves(email, sponsorHost(o.URL)):
		host := sponsorHost(o.URL)
		if at := sponsor.MailDomain(host); at != "" {
			return httpx.BadRequest("A code to that address doesn’t show us that " + host + " is yours. Type " + sponsor.RoleAddresses(at) + ", or use the line below.")
		}

		return httpx.BadRequest("No email address can show us that " + host + " is yours. Use the line below.")
	}

	if err := s.limits.try(o.ID, ip); err != nil {
		return err
	}

	return s.sendCode(ctx, ip, o, email)
}

// orderView is how an order's page is opened.
type orderView struct {
	paid, sent bool
	rest       *sponsorRest // the form as it was sent
}

// sponsorBack is money that is owed or was paid back, as a sponsor reads it.
type sponsorBack struct{ Amount, For, State string }

func (s *Sponsors) showOrder(ctx *gofr.Context, who *Session, o store.SponsorOrder, v orderView, failure error) (any, error) {
	ex := httpx.From(ctx)
	ex.SetHeader("Referrer-Policy", "no-referrer")
	ex.SetHeader("X-Robots-Tag", "noindex")

	now := s.now()

	logo, _, err := s.repo.SponsorLogo(ctx, o.LogoID)
	if err != nil {
		return nil, err
	}

	refunds, err := s.repo.SponsorRefunds(ctx, []uint64{o.ID})
	if err != nil {
		return nil, err
	}

	data := map[string]any{
		"Title": "Your sponsor's sign", "Order": o, "Length": sponsorLength(o.Length), "Price": money(o.Price, o.Currency),
		"Step": orderStep(o, now), "Token": o.Token, "From": moment(o.StartsAt), "To": moment(o.EndsAt), "Cut": moment(o.CutAt),
		"Secured": sponsor.IsSecured(o, now), "SecuredTo": moment(o.SecuredTo), "Confirming": v.paid && !o.Paid(), "Test": o.Test,
		"Replaced": o.CutWhy == sponsor.Replaced, "Broke": o.CutWhy == sponsor.Broke, "Unfit": o.CutWhy == sponsor.Unfit, "Undone": o.CutWhy == sponsor.Undone, "Waited": !o.CutAt.IsZero() && !o.CutAt.After(o.StartsAt),
	}

	if len(logo) > 0 {
		data["Logo"] = dataURL(logo)
	}

	data["Dark"], data["Unknown"] = sponsor.IsDark(o), o.Unsure >= sponsor.UnsureDark

	if !o.FailedAt.IsZero() {
		data["DarkFrom"] = moment(o.FailedAt.Add(sponsor.Patience))
	}

	if !o.DarkAt.IsZero() {
		data["OverFrom"] = moment(o.DarkAt.Add(sponsor.Darkness))
	}

	if data["Step"] == store.SponsorAsked {
		s.unfinished(data, o, v)
	}

	if f, ok := s.next(o); ok {
		_, live := s.book()
		next := o
		next.StartsAt = f.From
		data["Own"] = !f.Now && sponsor.FollowsOwn(live, next)
		data["Offer"], data["OfferPrice"], data["Shown"] = f, money(f.Price, f.Currency), f.shown()
		data["OfferFrom"], data["OfferTo"], data["OfferDays"] = moment(f.From), moment(f.To), quantity(sponsor.DaysLeft(f.From, f.To), "day", "days")
	}

	if data["Step"] == "approved" {
		data["PayBy"] = longDay(payBy(o))
	}

	back := make([]sponsorBack, 0, len(refunds))
	for _, r := range refunds {
		b := sponsorBack{Amount: money(r.Amount, r.Currency), For: "all of a payment that bought nothing", State: "We send it soon"}
		if r.Tries == 0 && r.NextAt.After(now) {
			b.State = "We send it on " + longDay(r.NextAt)
		}

		if !sponsor.BoughtNothing(r.Why) {
			b.For = quantity(r.Unused, "unused day", "unused days") + " of " + idText(uint64(r.Of))
		}

		switch r.State {
		case store.RefundSent:
			b.State = "On its way"
		case store.RefundDone, store.RefundByHand:
			b.State = "Paid back on " + longDay(r.DoneAt)
		}

		back = append(back, b)
	}

	data["Back"] = back

	return s.h.page(ctx, pageSponsorOrder, who, data, failure)
}

// unfinished is what the page of an ask that is not finished shows.
func (s *Sponsors) unfinished(data map[string]any, o store.SponsorOrder, v orderView) {
	host := sponsorHost(o.URL)
	rest := sponsorRest{Name: o.Name}

	if v.rest != nil {
		rest = *v.rest
	}

	data["Title"], data["Host"], data["Rest"], data["Sent"] = "Your sign for "+host, host, rest, v.sent
	data["NameMax"], data["Max"] = sponsorNameMax, sponsor.MaxLogoBytes
	data["MailAt"], data["Mails"] = sponsor.MailDomain(host), s.h.caps.Delivers()
	data["Roles"] = sponsor.RoleAddresses(sponsor.MailDomain(host))
	data["Coded"] = o.Code != "" && s.now().Before(o.CodeUntil)

	value := proof.Value(o.ProofKey)
	data["Tag"] = sponsor.OwnerTag(value)
	data["Value"], data["Record"], data["File"] = value, proof.Record(host), proof.File(host)
}

// orderStep is where an order stands.
func orderStep(o store.SponsorOrder, now time.Time) string {
	switch {
	case o.State == store.SponsorAsked, o.State == store.SponsorRefused:
		return o.State
	case !o.Paid() && now.Before(payBy(o)):
		return "approved"
	case !o.Paid():
		return "lapsed"
	case !o.End().After(now) && !o.CutAt.IsZero():
		return "cut"
	case !o.End().After(now):
		return "over"
	case o.StartsAt.After(now):
		return "waits"
	}

	return "up"
}

// dataURL puts a logo into the page itself: it has no address before it is
// paid for.
func dataURL(logo []byte) template.URL {
	return template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(logo)) //nolint:gosec // our own encoding of our own picture
}

// Pay is GET /sponsor/pay: the links that lead to the payment page. It is no
// form, because our pages let no form end on another site. Following one opens
// a payment page and charges nothing.
func (s *Sponsors) Pay(ctx *gofr.Context) (any, error) {
	q := httpx.From(ctx).Query

	o, ok, err := s.order(ctx, q.Get("token"))
	if err != nil {
		return nil, err
	}

	if !ok {
		return s.h.notHere(ctx)
	}

	who, admin, err := s.visitor(ctx)
	if err != nil {
		return nil, err
	}

	if !s.Sells(admin) {
		return s.showOrder(ctx, who, o, orderView{}, errSponsorOff)
	}

	// What was decided a moment ago elsewhere counts too.
	if err := s.Load(ctx); err != nil {
		return nil, err
	}

	to, err := s.checkout(ctx, httpx.From(ctx).IP, o, q.Get("shown"))
	if err != nil {
		return s.showOrder(ctx, who, o, orderView{}, err)
	}

	return redirect(to)
}

// Logo is GET /sponsor/logo/{id}.png: our own copy of the logo of a sponsor
// whose sign is up or paid for. No other logo has an address.
func (s *Sponsors) Logo(ctx *gofr.Context) (any, error) {
	id, png := strings.CutSuffix(ctx.PathParam("file"), ".png")
	set, live := s.book()

	if !png || !set.On || !slices.ContainsFunc(live, func(o store.SponsorOrder) bool { return o.LogoID == id }) {
		return nil, httpx.NotFound("There is no such logo.")
	}

	b, ok, err := s.repo.SponsorLogo(ctx, id)
	if err != nil {
		return nil, err
	}

	if !ok {
		return nil, httpx.NotFound("There is no such logo.")
	}

	httpx.From(ctx).SetHeader("Cache-Control", "public, max-age=3600")

	return response.File{Content: b, ContentType: "image/png"}, nil
}

// SponsorLogoURL is the address of a sponsor's logo.
func SponsorLogoURL(id string) string { return sponsorLogoPath + url.PathEscape(id) + ".png" }
