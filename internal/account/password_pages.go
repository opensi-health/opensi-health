package account

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

const (
	signupPath   = "/signup"
	forgotPath   = "/signin/forgot"
	linkPath     = "/signin/link"
	passwordPath = "/app/password"

	passkeysPath = "/app/password/passkeys"

	pagePassword = "app_password"
	pagePasskeys = "app_passkeys"

	// knownCookie marks a browser that was signed in here (Auth.Known), and
	// provedCookie a session that has just proved its address (Auth.Proved).
	knownCookie  = "opensi_known"
	provedCookie = "opensi_proved"

	knownTTL = 180 * 24 * time.Hour
)

func (h *Handlers) registerPasswords(app *gofr.App) {
	app.POST("/signin/password", h.PasswordSignin)
	app.GET(forgotPath, h.ForgotPage)
	app.GET(linkPath, h.LinkPage)
	app.GET(signupPath, h.SignupPage)
	app.POST(signupPath, h.SignupPost)
	app.GET(passwordPath, h.PasswordPage)
	app.POST(passwordPath, h.PasswordPost)
	app.POST(passwordPath+"/mail", h.PasswordMail)
	h.registerPasskeys(app)
}

// passwordsOn: an account with a password needs its address proved by email.
func (h *Handlers) passwordsOn() bool { return h.caps.Mail && h.caps.Live(FeatureSignin) }

// setSessionOf sets the session cookie, and the mark of a browser that was
// signed in with this address.
func (h *Handlers) setSessionOf(ctx *gofr.Context, token string) {
	h.setSession(ctx, token)

	s, err := h.Auth.Lookup(ctx, token)
	if err != nil {
		return
	}

	_, since, err := h.Auth.HasPassword(ctx, s)
	if err != nil {
		return
	}

	if mark := h.Auth.Known(s.Email, since); mark != "" {
		httpx.From(ctx).SetCookie(&http.Cookie{
			Name: knownCookie, Value: mark, Path: "/signin", HttpOnly: true, Secure: h.secure,
			SameSite: http.SameSiteLaxMode, MaxAge: int(knownTTL / time.Second),
		})
	}
}

// setProved is setSessionOf for a sign-in that showed who it is: by email,
// with Google or with a passkey. For a while it can set a password or add a
// passkey with no other proof.
func (h *Handlers) setProved(ctx *gofr.Context, token string) {
	h.setSessionOf(ctx, token)
	h.setMark(ctx, token)
}

func (h *Handlers) setMark(ctx *gofr.Context, token string) {
	if mark := h.Auth.Proved(token); mark != "" {
		httpx.From(ctx).SetCookie(&http.Cookie{
			Name: provedCookie, Value: mark, Path: passwordPath, HttpOnly: true, Secure: h.secure,
			SameSite: http.SameSiteLaxMode, MaxAge: int(provedTTL / time.Second),
		})
	}
}

func (h *Handlers) signupData(ctx *gofr.Context, email, next string) map[string]any {
	data := h.signinData(ctx, email, next)
	data["Signup"] = true

	if data["Title"] == nil {
		data["Title"] = "Create your account"
	}

	return data
}

// forgotData is the sign-in page with the address alone. Whoever comes in
// that way is offered a new password first.
func (h *Handlers) forgotData(_ *gofr.Context, email, next string) map[string]any {
	return map[string]any{
		"Title": "Choose a new password", "Forgot": true, "Email": email, "Next": passwordNext(next), "Back": afterPassword(next), "NoMail": !h.caps.Mail,
	}
}

// linkData is the sign-in page with the address alone, for whoever has no
// password and wants none.
func (h *Handlers) linkData(_ *gofr.Context, email, next string) map[string]any {
	return map[string]any{"Title": "Sign in by email", "Link": true, "Email": email, "Next": next, "NoMail": !h.caps.Mail}
}

// toPassword reports whether next is already the page that sets a password.
func toPassword(next string) bool {
	return next == passwordPath || strings.HasPrefix(next, passwordPath+"?")
}

// afterPassword is where next leads once a password is set.
func afterPassword(next string) string {
	if !toPassword(next) {
		return next
	}

	_, query, _ := strings.Cut(next, "?")
	values, _ := url.ParseQuery(query)

	return SafeNext(values.Get("next"))
}

// passwordNext is the page that sets a password and then goes on to next.
func passwordNext(next string) string {
	if next = SafeNext(next); toPassword(next) {
		return next
	}

	if next == "" || next == home {
		return passwordPath
	}

	if to := passwordPath + "?next=" + url.QueryEscape(next); SafeNext(to) != "" {
		return to
	}

	return passwordPath
}

// SignupPage is GET /signup.
func (h *Handlers) SignupPage(ctx *gofr.Context) (any, error) {
	return h.outside(ctx, h.signupData)
}

// ForgotPage is GET /signin/forgot.
func (h *Handlers) ForgotPage(ctx *gofr.Context) (any, error) {
	if s, _ := h.Session(ctx); s != nil {
		return redirect(passwordNext(httpx.From(ctx).Query.Get("next")))
	}

	return h.byMail(ctx, h.forgotData)
}

// LinkPage is GET /signin/link.
func (h *Handlers) LinkPage(ctx *gofr.Context) (any, error) { return h.byMail(ctx, h.linkData) }

// byMail is outside for a page whose one way in is an email. Without mail it
// leads to the page that has another.
func (h *Handlers) byMail(ctx *gofr.Context, data func(*gofr.Context, string, string) map[string]any) (any, error) {
	if h.caps.Mail || !h.caps.Live(FeatureSignin) {
		return h.outside(ctx, data)
	}

	if next := afterPassword(SafeNext(httpx.From(ctx).Query.Get("next"))); next != "" {
		return redirect(signinPath + "?next=" + url.QueryEscape(next))
	}

	return redirect(signinPath)
}

// outside is a page for somebody who is not signed in.
func (h *Handlers) outside(ctx *gofr.Context, data func(*gofr.Context, string, string) map[string]any) (any, error) {
	next := SafeNext(httpx.From(ctx).Query.Get("next"))

	if s, _ := h.Session(ctx); s != nil {
		return redirect(landing(next))
	}

	if !h.caps.Live(FeatureSignin) {
		return h.signinSoon(ctx)
	}

	return h.page(ctx, pageSignin, nil, data(ctx, "", next), nil)
}

// SignupPost is POST /signup: an address and a password. The answer is the
// same whether or not the address has an account.
func (h *Handlers) SignupPost(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !h.passwordsOn() {
		return h.outside(ctx, h.signupData)
	}

	if !ex.SameOrigin(h.d.BaseURL) {
		h.auditRefusal(ctx, ActSigninRefused, ReasonCrossSite)

		return h.page(ctx, pageSignin, nil, h.signupData(ctx, "", ""), httpx.Forbidden("Please submit the form from this site."))
	}

	email, next := ex.Form.Get("email"), SafeNext(ex.Form.Get("next"))

	half, err := h.Auth.RequestAccount(ctx, email, ex.Form.Get("password"), ex.IP, next)
	if err != nil {
		if errors.Is(err, ErrTooMany) {
			h.auditRefusal(ctx, ActSigninRefused, ReasonRateLimit)
		}

		return h.page(ctx, pageSignin, nil, h.signupData(ctx, cut(email, 254), next), err)
	}

	return h.sentTo(ctx, email, next, half, true)
}

// PasswordSignin is POST /signin/password.
func (h *Handlers) PasswordSignin(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !h.passwordsOn() {
		return h.outside(ctx, h.signinData)
	}

	if !ex.SameOrigin(h.d.BaseURL) {
		h.auditRefusal(ctx, ActSigninRefused, ReasonCrossSite)

		return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", ""), httpx.Forbidden("Please submit the form from this site."))
	}

	email, next := ex.Form.Get("email"), SafeNext(ex.Form.Get("next"))

	session, err := h.Auth.PasswordSignIn(ctx, email, ex.Form.Get("password"), ex.IP, ex.Cookie(knownCookie))
	if err != nil {
		if errors.Is(err, errManyTries) {
			h.auditRefusal(ctx, ActSigninRefused, ReasonRateLimit)
		} else {
			h.auditSigninFailed(ctx, err, ErrBadPassword, ReasonPassword)
		}

		return h.page(ctx, pageSignin, nil, h.signinData(ctx, cut(email, 254), next), err)
	}

	h.setSessionOf(ctx, session)
	h.signedInAs(ctx, session, "password")

	return redirect(landing(next))
}

func (h *Handlers) passwordPage(ctx *gofr.Context, s *Session, next string, failure error) (any, error) {
	has, at, err := h.Auth.HasPassword(ctx, s)
	if err != nil {
		return nil, err
	}

	proved := h.Auth.IsProved(s, httpx.From(ctx).Cookie(provedCookie))

	// Nothing to show who they are with, and no email to do it by.
	if !has && !proved && !h.caps.Mail {
		return redirect("/app/settings")
	}

	data := map[string]any{
		"Title": "Choose a password", "Has": has, "Proved": proved, "Email": s.Email, "Min": PasswordMin,
		"Next": next, "Back": landing(next), "Mail": h.caps.Mail,
	}

	// A new password ends sessions, not what an app was given.
	if h.AppsOn() {
		apps, err := h.d.Store.AppGrants(ctx, s.UserID, h.d.Now())
		if err != nil {
			return nil, err
		}

		data["Apps"] = len(apps) != 0
	}

	links, err := h.Auth.GitHubLinks(ctx, s)
	if err != nil {
		return nil, err
	}

	data["GitHubLinks"], data["GitHubOn"] = links, h.Auth.GitHubEnabled() || len(links) != 0

	if h.Auth.PasskeysOn() {
		keys, err := h.Auth.Passkeys(ctx, s)
		if err != nil {
			return nil, err
		}

		data["Keys"] = len(keys) != 0
	}

	if has {
		data["Since"], data["Title"] = at.In(s.location()).Format("2 Jan 2006"), "Change your password"
	}

	return h.page(ctx, pagePassword, s, data, failure)
}

// PasswordPage is GET /app/password.
func (h *Handlers) PasswordPage(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	return h.passwordPage(ctx, s, SafeNext(httpx.From(ctx).Query.Get("next")), nil)
}

// PasswordPost is POST /app/password.
func (h *Handlers) PasswordPost(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	ex := httpx.From(ctx)
	next := SafeNext(ex.Form.Get("next"))

	token, err := h.Auth.ChangePassword(ctx, s, ex.Form.Get("current"), ex.Form.Get("password"), h.Auth.IsProved(s, ex.Cookie(provedCookie)))
	if err != nil {
		return h.passwordPage(ctx, s, next, err)
	}

	h.setSessionOf(ctx, token)
	h.clearCookie(ctx, provedCookie, passwordPath)

	if next == "" {
		next = "/app/settings?msg=password_set"
	}

	return redirect(landing(next))
}

// PasswordMail is POST /app/password/mail: the way to a new password for
// somebody signed in who has none, or forgot it.
func (h *Handlers) PasswordMail(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	ex := httpx.From(ctx)
	next := SafeNext(ex.Form.Get("next"))

	if !h.caps.Mail {
		return h.passwordPage(ctx, s, next, httpx.BadRequest("We can’t send email right now."))
	}

	// The pages of passkeys and of GitHub have the same button, and are come
	// back to.
	to := passwordNext(next)
	if next == passkeysPath || next == githubManage {
		to = next
	}

	half, err := h.Auth.RequestSignIn(ctx, s.Email, ex.IP, to)
	if err != nil {
		return h.passwordPage(ctx, s, next, err)
	}

	return h.sentTo(ctx, s.Email, to, half, false)
}
