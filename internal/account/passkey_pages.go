package account

import (
	"errors"
	"net/http"
	"strings"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

func (h *Handlers) registerPasskeys(app *gofr.App) {
	app.GET("/signin/passkey/ask", h.PasskeyAsk)
	// The address of a form that failed, opened again.
	app.GET("/signin/passkey", h.toSignin)
	app.GET("/signin/password", h.toSignin)
	app.POST("/signin/passkey", h.PasskeySignin)
	app.GET(passkeysPath, h.PasskeysPage)
	app.GET(passkeysPath+"/new", h.PasskeyAskNew)
	app.POST(passkeysPath, h.PasskeyAdd)
	app.POST(passkeysPath+"/remove", h.PasskeyRemove)
	app.POST(passkeysPath+"/prove", h.PasskeyProve)
}

func (h *Handlers) toSignin(*gofr.Context) (any, error) { return redirect(signinPath) }

// PasskeyAsk is GET /signin/passkey/ask: what the browser hands to the device.
func (h *Handlers) PasskeyAsk(ctx *gofr.Context) (any, error) {
	if !h.caps.Live(FeatureSignin) {
		return nil, httpx.NotFound("There are no passkeys here.")
	}

	ask, err := h.Auth.PasskeyAsk()
	if err != nil {
		return nil, err
	}

	return jsonAnswer(ctx, http.StatusOK, ask)
}

// PasskeySignin is POST /signin/passkey: what the device answered.
func (h *Handlers) PasskeySignin(ctx *gofr.Context) (any, error) {
	ex := httpx.From(ctx)

	if !h.caps.Live(FeatureSignin) || !h.Auth.PasskeysOn() {
		return h.outside(ctx, h.signinData)
	}

	if !ex.SameOrigin(h.d.BaseURL) {
		h.auditRefusal(ctx, ActSigninRefused, ReasonCrossSite)

		return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", ""), httpx.Forbidden("Please submit the form from this site."))
	}

	next := SafeNext(ex.Form.Get("next"))

	session, err := h.Auth.PasskeySignIn(ctx, ex.Form.Get("state"), ex.Form.Get("answer"), ex.IP)
	if err != nil {
		if passkeyRefused(err) {
			h.auditRefusal(ctx, ActSigninRefused, ReasonPasskey)
		} else {
			h.auditSigninFailed(ctx, err, ErrBadPasskey, ReasonPasskey)
		}

		return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", next), err)
	}

	// A device that asked for a face, a finger or a PIN has shown who it is.
	h.setProved(ctx, session)
	h.signedInAs(ctx, session, "passkey")

	return redirect(landing(next))
}

func (h *Handlers) proved(ctx *gofr.Context, s *Session) bool {
	return h.Auth.IsProved(s, httpx.From(ctx).Cookie(provedCookie))
}

func (h *Handlers) passkeysPage(ctx *gofr.Context, s *Session, failure error) (any, error) {
	if !h.Auth.PasskeysOn() {
		return redirect("/app/settings")
	}

	keys, err := h.Auth.Passkeys(ctx, s)
	if err != nil {
		return nil, err
	}

	has, _, err := h.Auth.HasPassword(ctx, s)
	if err != nil {
		return nil, err
	}

	return h.page(ctx, pagePasskeys, s, map[string]any{
		"Title": "Passkeys", "Keys": keys, "Full": len(keys) >= passkeysMost, "Proved": h.proved(ctx, s), "Has": has,
		"Email": s.Email, "Mail": h.caps.Mail, "Google": h.Auth.GoogleEnabled(), "GitHub": h.Auth.GitHubEnabled(), "Next": passkeysPath,
		"Saved": httpx.From(ctx).Query.Get("msg") == "added",
	}, failure)
}

// PasskeysPage is GET /app/password/passkeys.
func (h *Handlers) PasskeysPage(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	return h.passkeysPage(ctx, s, nil)
}

// PasskeyAskNew is GET /app/password/passkeys/new.
func (h *Handlers) PasskeyAskNew(ctx *gofr.Context) (any, error) {
	s, err := h.Session(ctx)
	if errors.Is(err, ErrNoSession) {
		return nil, httpx.Forbidden("Sign in first.")
	}

	if err != nil {
		return nil, err
	}

	ask, err := h.Auth.PasskeyAskNew(ctx, s, h.proved(ctx, s))
	if err != nil {
		return nil, err
	}

	return jsonAnswer(ctx, http.StatusOK, ask)
}

// PasskeyAdd is POST /app/password/passkeys.
func (h *Handlers) PasskeyAdd(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	ex := httpx.From(ctx)

	if err := h.Auth.AddPasskey(ctx, s, ex.Form.Get("state"), ex.Form.Get("answer"), ex.Form.Get("name"), deviceName(ex.Header.Get("User-Agent")), h.proved(ctx, s)); err != nil {
		return h.passkeysPage(ctx, s, err)
	}

	return redirect(passkeysPath + "?msg=added")
}

// PasskeyRemove is POST /app/password/passkeys/remove.
func (h *Handlers) PasskeyRemove(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	if err := h.Auth.RemovePasskey(ctx, s, httpx.From(ctx).Form.Get("id"), h.proved(ctx, s)); err != nil {
		return h.passkeysPage(ctx, s, err)
	}

	return redirect(passkeysPath)
}

// PasskeyProve is POST /app/password/passkeys/prove: the password of now, for
// somebody who signed in a while ago.
func (h *Handlers) PasskeyProve(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	ex := httpx.From(ctx)

	if err := h.Auth.ProveByPassword(ctx, s, ex.Form.Get("current")); err != nil {
		return h.passkeysPage(ctx, s, err)
	}

	h.setMark(ctx, ex.Cookie(SessionCookie))

	return redirect(passkeysPath)
}

// deviceName is the kind of device a passkey was made on, which names it when
// its owner does not.
func deviceName(agent string) string {
	for _, d := range []struct{ in, name string }{
		{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"CrOS", "Chromebook"}, {"Macintosh", "Mac"}, {"Windows", "Windows"}, {"Linux", "Linux"},
	} {
		if strings.Contains(agent, d.in) {
			return d.name
		}
	}

	return "Passkey"
}
