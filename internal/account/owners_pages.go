package account

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/proof"
	"github.com/opensi-health/opensi-health/internal/store"
)

const (
	pageOwner       = "app_owner"
	pageOwnersAdmin = "app_owners_admin"

	ownersAdminPath = "/admin/owners"
	// ownerStopPath and a token make the link in every email to an owner.
	ownerStopPath = "/owner/stop"
)

func ownerPath(slug string) string { return "/status/" + slug + "/owner" }

// ownerDone is what the page says after a form went through, by the word the
// redirect carries. mailed: the answer to a correction is emailed.
func ownerDone(word string, mailed bool) string {
	switch {
	case word == "proved":
		return "Confirmed. The status page now says so."
	case word == "code":
		return "We will email you the badge code."
	case word == "asked" && mailed:
		return "We got your correction. We compare it with the page you gave and email you the answer."
	case word == "asked":
		return "We got your correction. We compare it with the page you gave. The answer shows below."
	}

	return ""
}

// Register adds the routes. The page of a service is matched before the page
// of one of its models, so this runs before the site registers its own.
func (o *Owners) Register(app *gofr.App) {
	app.GET("/status/{slug}/owner", o.Page)
	app.POST("/status/{slug}/owner", o.Post)
	app.GET(ownerStopPath, o.StopPage)
	app.POST(ownerStopPath, o.Stop)
	app.GET(ownersAdminPath, o.AdminPage)
	app.POST(ownersAdminPath, o.AdminPost)
}

// requestView is one correction as a page shows it.
type requestView struct {
	ID                                      uint64
	Label, Value, Source, State, Answer, At string
	Service, Slug, Domain, Official         string
}

const ownerDay = "2 Jan 2006"

func viewRequest(r store.OwnerRequest) requestView {
	return requestView{
		ID: r.ID, Label: correctionLabel(r.Field), Value: r.Value, Source: r.Source, State: r.State, Answer: r.Answer,
		At: r.CreatedAt.UTC().Format(ownerDay), Domain: r.Domain,
	}
}

// serviceOf is the service of the address. One asked for by another of its
// names is found too; the page then uses its own.
func (o *Owners) serviceOf(ctx *gofr.Context) (OwnedService, bool) {
	return o.service(strings.ToLower(ctx.PathParam("slug")))
}

// Page is GET /status/{slug}/owner. It changes nothing.
func (o *Owners) Page(ctx *gofr.Context) (any, error) {
	svc, ok := o.serviceOf(ctx)
	if !ok {
		return o.h.notHere(ctx)
	}

	if want := ownerPath(svc.Slug); httpx.From(ctx).Path != want {
		return redirect(want)
	}

	s, err := o.h.Session(ctx)
	if err != nil && !errors.Is(err, ErrNoSession) {
		return nil, err
	}

	done := httpx.From(ctx).Query.Get("done")

	return o.show(ctx, s, svc, map[string]any{"Done": done, "Correcting": done == "asked"}, nil)
}

// show renders the page for whoever looks: a visitor, somebody signed in, or
// somebody who has shown that the domain is theirs.
func (o *Owners) show(ctx *gofr.Context, s *Session, svc OwnedService, data map[string]any, failure error) (any, error) {
	data["Title"] = "Is " + svc.Name + " your service?"
	data["Service"], data["Step"] = svc, "about"
	data["CanSignIn"] = o.h.caps.Live(FeatureSignin)
	data["Next"] = "/signin?" + url.Values{"next": {ownerPath(svc.Slug)}}.Encode()

	if s == nil {
		return o.h.page(ctx, pageOwner, s, data, failure)
	}

	c, ok, _, err := o.claim(ctx, s, svc)
	if err != nil {
		return nil, err
	}

	// A claim that no longer counts is still stored, so it can be given up.
	if !ok && c.ID != 0 {
		data["Old"] = c.Domain
	}

	if svc.Domain == "" {
		return o.h.page(ctx, pageOwner, s, data, failure)
	}

	if !ok {
		data["Step"] = "prove"
		data["Value"], data["Record"], data["File"] = proof.Value(o.token(s.UserID, svc)), proof.Record(svc.Domain), proof.File(svc.Domain)
	} else {
		data["Step"] = "yours"
		data["Since"] = c.ProvedAt.UTC().Format(ownerDay)
		data["Snippet"] = BadgeSnippet(o.h.d.BaseURL, svc.Slug, svc.Name)
		data["Email"], data["Mail"] = s.Email, o.h.caps.Mail
		data["Asked"], data["Sent"], data["MailOff"] = !c.CodeAsked.IsZero(), !c.CodeSent.IsZero(), c.MailOff
		data["Mailed"] = o.h.caps.Mail && !c.MailOff
		data["Fields"], data["Max"] = correctionFields, ownerTextMax

		if data["Form"] == nil {
			data["Form"] = correction{}
		}

		rows, err := o.repo.OwnerRequestsOf(ctx, c.ID, ownerShown)
		if err != nil {
			return nil, err
		}

		views := make([]requestView, 0, len(rows))
		for _, r := range rows {
			views = append(views, viewRequest(r))
		}

		data["Requests"] = views

		if done, ok := data["Done"].(string); ok {
			data["Notice"] = ownerDone(done, data["Mailed"] == true)
		}
	}

	return o.h.page(ctx, pageOwner, s, data, failure)
}

// Post is POST /status/{slug}/owner: every form of the page.
func (o *Owners) Post(ctx *gofr.Context) (any, error) {
	svc, ok := o.serviceOf(ctx)
	if !ok {
		return o.h.notHere(ctx)
	}

	s, out, err := o.h.posted(ctx)
	if s == nil {
		return out, err
	}

	form := httpx.From(ctx).Form
	back := ownerPath(svc.Slug)

	c, ok, old, err := o.claim(ctx, s, svc)
	if err != nil {
		return nil, err
	}

	// Any stored claim can be given up, also one that no longer counts.
	if c.ID != 0 {
		switch form.Get("do") {
		case "leave":
			return o.show(ctx, s, svc, map[string]any{"Leaving": true}, nil)
		case "drop":
			if err := o.drop(ctx, s, svc); err != nil {
				return o.show(ctx, s, svc, map[string]any{}, err)
			}

			return redirect(back)
		}
	}

	if svc.Domain == "" {
		return o.show(ctx, s, svc, map[string]any{}, nil)
	}

	if !ok && form.Get("do") == "check" {
		r, err := o.check(ctx, s, svc, old)
		if err != nil {
			return o.show(ctx, s, svc, map[string]any{}, err)
		}

		if r.Found == proof.None {
			return o.show(ctx, s, svc, map[string]any{"Saw": r}, nil)
		}

		return redirect(back + "?done=proved")
	}

	if !ok {
		return o.show(ctx, s, svc, map[string]any{}, errOwnerFirst)
	}

	switch form.Get("do") {
	case "code":
		if c.CodeAsked.IsZero() && !o.codes.Allow(idText(s.UserID)) {
			return o.show(ctx, s, svc, map[string]any{}, errOwnerCodes)
		}

		var remind time.Time
		if form.Get("remind") == "1" {
			remind = o.now().Add(ownerRemindIn)
		}

		if _, err := o.repo.AskOwnerCode(ctx, c.ID, remind, o.now()); err != nil {
			return o.show(ctx, s, svc, map[string]any{}, err)
		}

		return redirect(back + "?done=code")
	case "correct":
		in := correction{
			Field: form.Get("field"), Value: strings.TrimSpace(strings.ReplaceAll(form.Get("value"), "\r\n", "\n")),
			Source: strings.TrimSpace(form.Get("source")),
		}

		if err := o.ask(ctx, s, svc, c, in); err != nil {
			return o.show(ctx, s, svc, map[string]any{"Form": in, "Correcting": true}, err)
		}

		return redirect(back + "?done=asked")
	}

	return redirect(back)
}

// stopClaim is the claim that the token of an email's link names.
func (o *Owners) stopClaim(ctx *gofr.Context, token string) (string, bool, error) {
	if len(token) != 32 {
		return "", false, nil
	}

	c, ok, err := o.repo.OwnerClaimByStop(ctx, token)
	if err != nil || !ok {
		return "", false, err
	}

	if svc, known := o.byID(c.ServiceID); known {
		return svc.Name, true, nil
	}

	return "your service", true, nil
}

func (o *Owners) stopUnknown(ctx *gofr.Context) (any, error) {
	return o.h.newsletterPage(ctx, "This link no longer works", "The claim it belonged to is gone, and no email is sent about it.",
		httpx.NotFound("This link no longer works."))
}

// StopPage is what the link in an email opens. Opening it changes nothing,
// because mail scanners open every link.
func (o *Owners) StopPage(ctx *gofr.Context) (any, error) {
	token := httpx.From(ctx).Query.Get("token")

	name, ok, err := o.stopClaim(ctx, token)
	if err != nil {
		return nil, err
	}

	if !ok {
		return o.stopUnknown(ctx)
	}

	return o.h.newsletterButton(ctx, "Stop these emails?", "You will get no more emails about your claim to "+name+
		". The claim stays, and your page still shows our answers.", ownerStopPath, token, "Stop the emails")
}

// Stop is the button of StopPage.
func (o *Owners) Stop(ctx *gofr.Context) (any, error) {
	token := httpx.From(ctx).Form.Get("token")

	name, ok, err := o.stopClaim(ctx, token)
	if err != nil {
		return nil, err
	}

	if !ok {
		return o.stopUnknown(ctx)
	}

	if _, err := o.repo.StopOwnerMail(ctx, token); err != nil {
		return nil, err
	}

	return o.h.newsletterPage(ctx, "Stopped", "We send no more emails about your claim to "+name+".", nil)
}

// AdminPage is GET /admin/owners: the corrections nobody has answered.
func (o *Owners) AdminPage(ctx *gofr.Context) (any, error) {
	s, out, err := o.h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	if !o.h.IsAdmin(s) {
		return o.h.notHere(ctx)
	}

	return o.admin(ctx, s, nil)
}

func (o *Owners) admin(ctx *gofr.Context, s *Session, failure error) (any, error) {
	data := map[string]any{"Title": "Corrections", "Max": ownerTextMax}

	rows, err := o.repo.OwnerRequestsOpen(ctx, ownerQueue)
	if err != nil {
		return o.h.page(ctx, pageOwnersAdmin, s, data, err)
	}

	views := make([]requestView, 0, len(rows))

	for _, r := range rows {
		v := viewRequest(r)
		v.At = s.Day(r.CreatedAt)
		v.Service = "Service " + strconv.FormatUint(uint64(r.ServiceID), 10)

		if svc, ok := o.byID(r.ServiceID); ok {
			v.Service, v.Slug, v.Official = svc.Name, svc.Slug, svc.Page
		}

		views = append(views, v)
	}

	data["Requests"] = views

	return o.h.page(ctx, pageOwnersAdmin, s, data, failure)
}

// AdminPost answers one correction.
func (o *Owners) AdminPost(ctx *gofr.Context) (any, error) {
	s, out, err := o.h.posted(ctx)
	if s == nil {
		return out, err
	}

	if !o.h.IsAdmin(s) {
		return o.h.notHere(ctx)
	}

	form := httpx.From(ctx).Form
	answer, state := strings.TrimSpace(form.Get("answer")), form.Get("state")
	id, _ := strconv.ParseUint(form.Get("id"), 10, 64)

	switch {
	case id == 0 || (state != store.RequestDone && state != store.RequestNo):
		return o.admin(ctx, s, httpx.BadRequest("Press “I changed it” or “Don’t change it”."))
	case state == store.RequestNo && answer == "":
		return o.admin(ctx, s, httpx.BadRequest("Say why it was not changed. The owner reads it."))
	case utf8.RuneCountInString(answer) > ownerTextMax:
		return o.admin(ctx, s, httpx.BadRequest("The answer is too long. Use up to 500 characters."))
	}

	ok, err := o.repo.AnswerOwnerRequest(ctx, id, state, answer, o.now())
	if err != nil {
		return o.admin(ctx, s, err)
	}

	if !ok {
		return o.admin(ctx, s, httpx.Error{Code: http.StatusConflict, Message: "Somebody answered that one already."})
	}

	o.h.audit(ctx, s, ActOwnerAnswered, targetCorrection, id, "", nil)

	return redirect(ownersAdminPath)
}
