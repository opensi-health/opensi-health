package account

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// alertLinkCookie keeps the token of a confirmation link between opening the
// link and pressing "Confirm", so the token is not in the address of a page.
const (
	alertLinkCookie    = "opensi_alert_link"
	alertLinkCookieTTL = 15 * time.Minute
)

// pageAlertEmail is the page a confirmation link opens, signed in or not.
const pageAlertEmail = "app_alert_email"

// registerProfile adds the routes of Settings, Profile.
func (h *Handlers) registerProfile(app *gofr.App) {
	app.POST("/app/settings/time-zone", h.TimeZoneSet)
	app.GET(alertStopPath, h.AlertStopPage)
	app.POST(alertStopPath, h.AlertStop)
	app.POST("/app/settings/alert-email", h.AlertEmailAsk)
	app.POST("/app/settings/alert-email/again", h.AlertEmailAgain)
	app.POST("/app/settings/alert-email/cancel", h.AlertEmailCancel)
	app.POST("/app/settings/alert-email/reset", h.AlertEmailReset)
	app.POST("/app/settings/delete", h.AccountDelete)

	app.GET(alertEmailPath, h.AlertEmailOpen)
	app.GET(alertEmailConfirmPath, h.AlertEmailConfirmPage)
	app.POST(alertEmailConfirmPath, h.AlertEmailConfirm)
}

// profileData adds what Settings, Profile shows.
func (h *Handlers) profileData(ctx *gofr.Context, s *Session, data map[string]any, note func(error)) {
	data["Zones"] = zoneOptions(s.TimeZone)

	has, at, err := h.Auth.HasPassword(ctx, s)
	if note(err); has {
		data["PasswordSince"] = at.In(s.location()).Format("2 Jan 2006")
	}

	data["WaysIn"] = h.waysIn(has)

	links, err := h.Auth.GitHubLinks(ctx, s)
	note(err)

	data["GitHubLinks"] = links

	if h.Auth.PasskeysOn() {
		keys, err := h.Auth.Passkeys(ctx, s)
		note(err)

		data["PasskeysOn"], data["Passkeys"] = true, len(keys)
	}

	p, err := h.Profiles.Get(ctx, s.UserID)
	note(err)

	if err == nil && p.Pending != "" {
		data["Pending"], data["PendingUntil"] = p.Pending, s.When(p.PendingUntil)
	}
}

// waysIn names the ways to sign in to this account: "Password, email link or
// Google".
func (h *Handlers) waysIn(password bool) string {
	var ways []string

	for _, w := range []struct {
		on   bool
		name string
	}{{password, "password"}, {h.caps.Mail, "email link"}, {h.caps.Google, "Google"}, {h.caps.GitHub, "GitHub"}} {
		if w.on {
			ways = append(ways, w.name)
		}
	}

	if len(ways) == 0 {
		return ""
	}

	out := ways[0]
	if n := len(ways) - 1; n > 0 {
		out = strings.Join(ways[:n], ", ") + " or " + ways[n]
	}

	return strings.ToUpper(out[:1]) + out[1:]
}

// TimeZoneSet is POST /app/settings/time-zone.
func (h *Handlers) TimeZoneSet(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	return h.done(ctx, s, "zone_saved", h.Profiles.SetTimeZone(ctx, s.UserID, httpx.From(ctx).Form.Get("zone")))
}

// errNoMail answers a form that needs an email we cannot send.
var errNoMail = httpx.BadRequest("This site cannot send email, so the address cannot be confirmed.")

// AlertEmailAsk is POST /app/settings/alert-email: it sends a link to the
// address and changes nothing until that link is confirmed.
func (h *Handlers) AlertEmailAsk(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	ex := httpx.From(ctx)
	typed := ex.Form.Get("email")
	sent := false

	if !h.caps.Mail {
		err = errNoMail
	} else {
		sent, err = h.Profiles.AskAlertEmail(ctx, s.UserID, typed, ex.IP)
	}

	if err != nil {
		h.audit(ctx, s, ActAlertEmail, targetUser, s.UserID, "", err)

		return h.dashboard(ctx, s, map[string]any{"AlertTyped": strings.TrimSpace(typed)}, err)
	}

	if !sent {
		return h.done(ctx, s, "alert_reset", nil)
	}

	return h.done(ctx, s, "link_sent", nil)
}

// AlertEmailAgain is POST /app/settings/alert-email/again: a new link to the
// address that waits to be confirmed.
func (h *Handlers) AlertEmailAgain(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	if err = errNoMail; h.caps.Mail {
		err = h.Profiles.ResendAlertEmail(ctx, s.UserID, httpx.From(ctx).IP)
	}

	if err != nil {
		h.audit(ctx, s, ActAlertEmail, targetUser, s.UserID, "", err)
	}

	return h.done(ctx, s, "link_sent", err)
}

// AlertEmailCancel is POST /app/settings/alert-email/cancel.
func (h *Handlers) AlertEmailCancel(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	return h.done(ctx, s, "link_cancelled", h.Profiles.CancelAlertEmail(ctx, s.UserID))
}

// AlertEmailReset is POST /app/settings/alert-email/reset: back to the
// sign-in address, which needs no confirmation.
func (h *Handlers) AlertEmailReset(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	return h.done(ctx, s, "alert_reset", h.Profiles.UseSigninEmail(ctx, s.UserID))
}

// alertEmailPage is the page of a confirmation link. It is written for
// whoever reads the mailbox, who need not have an account, so it never
// carries a session.
func (h *Handlers) alertEmailPage(ctx *gofr.Context, data map[string]any, failure error) (any, error) {
	httpx.From(ctx).SetHeader("Referrer-Policy", "no-referrer")

	return h.page(ctx, pageAlertEmail, nil, data, failure)
}

// AlertEmailOpen is GET /alert-email: the link in the email. Mail systems
// open every link in a message to check it, so opening confirms nothing: it
// keeps the token in a short-lived cookie and goes on to a page whose address
// holds no token, as a sign-in link does.
func (h *Handlers) AlertEmailOpen(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)
	token := ex.Query.Get("token")

	if _, err := h.Profiles.OpenAlertEmail(ctx, token); err != nil {
		return h.alertEmailPage(ctx, nil, err)
	}

	ex.SetHeader("Cache-Control", "no-store")
	ex.SetHeader("Referrer-Policy", "no-referrer")
	ex.SetCookie(&http.Cookie{
		Name: alertLinkCookie, Value: token, Path: alertEmailConfirmPath, HttpOnly: true, Secure: h.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(alertLinkCookieTTL / time.Second),
	})

	return redirect(alertEmailConfirmPath)
}

// AlertEmailConfirmPage is GET /alert-email/confirm: what confirming does,
// and one button.
func (h *Handlers) AlertEmailConfirmPage(ctx *gofr.Context) (any, error) {
	token := httpx.From(ctx).Cookie(alertLinkCookie)
	if token == "" {
		return h.alertEmailPage(ctx, nil, ErrAlertLinkOpenAgain)
	}

	l, err := h.Profiles.OpenAlertEmail(ctx, token)
	if err != nil {
		return h.alertEmailPage(ctx, nil, err)
	}

	return h.alertEmailPage(ctx, map[string]any{"Address": l.Email, "Account": MaskEmail(l.Account)}, nil)
}

// AlertEmailConfirm is POST /alert-email/confirm: it uses the link. Nobody
// need be signed in, so there is no session token to check; the link's own
// token is the proof, and a form of another site is refused.
func (h *Handlers) AlertEmailConfirm(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !ex.SameOrigin(h.d.BaseURL) {
		h.auditRefusal(ctx, ActAlertEmail, ReasonCrossSite)

		return h.alertEmailPage(ctx, nil, httpx.Forbidden("Please submit the form from this site."))
	}

	token := ex.Cookie(alertLinkCookie)
	h.clearCookie(ctx, alertLinkCookie, alertEmailConfirmPath)

	if token == "" {
		return h.alertEmailPage(ctx, nil, ErrAlertLinkOpenAgain)
	}

	c, err := h.Profiles.ConfirmAlertEmail(ctx, token)
	if err != nil {
		return h.alertEmailPage(ctx, nil, err)
	}

	return h.alertEmailPage(ctx, map[string]any{"Done": c.To}, nil)
}

// deleteAsk is the question before an account is deleted.
type deleteAsk struct {
	Email string
	Goes  []string
}

// AccountDelete is POST /app/settings/delete. It asks first, on the server,
// and deletes only once the person has typed their address into the question.
// The guard is the session cookie and its form token: a request with an API
// key has neither and is sent to the sign-in page.
func (h *Handlers) AccountDelete(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	form := httpx.From(ctx).Form

	if form.Get("ask") != "1" {
		var told bool

		told, err = h.Profiles.DeleteAccount(ctx, s.UserID, form.Get("email"))
		if err == nil {
			h.clearCookie(ctx, SessionCookie, "/")

			// Where no mail service is set up, "sending" writes to the log.
			mailed := ""
			if told && h.caps.Mail {
				mailed = "We sent one last email to say so. "
			}

			return h.message(ctx, nil, "Your account is deleted",
				"Everything on the list you confirmed is gone, and you are signed out. "+mailed+
					"Signing in with the same address again starts a new, empty account.", nil)
		}

		// Only a mistyped address leads back to the question.
		if !errors.Is(err, ErrTypeYourEmail) {
			return h.dashboard(ctx, s, nil, err)
		}
	}

	var (
		typo = err
		held store.Holdings
	)

	if held, err = h.Profiles.CheckDelete(ctx, s.UserID); err != nil {
		return h.dashboard(ctx, s, nil, err)
	}

	return h.dashboard(ctx, s, map[string]any{"DeleteAsk": deleteAsk{Email: held.Email, Goes: goes(held)}}, typo)
}
