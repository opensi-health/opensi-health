package account

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// Signing in with GitHub (an OAuth app of the operator's). GitHub says who it
// is and which addresses it has confirmed for them. Only the primary one
// counts, and only once confirmed.
//
//   - A GitHub account that is linked signs in to its account, whatever its
//     address is by now.
//   - With no account at the address, one is opened and linked.
//   - An account that is there already is not opened by GitHub's word alone:
//     the usual sign-in email goes to the address, and the link is made once
//     the address is proved in the same browser.
//   - Linking or removing one on its own page takes the same fresh proof as a
//     passkey.
//   - Removed once, it is linked again only from that page.

const (
	githubPath     = "/auth/github"
	githubCallback = githubPath + "/callback"
	// githubManage is where one is linked or removed. It is under
	// passwordPath, where the mark of a fresh proof is sent.
	githubManage = passwordPath + "/github"
	pageGitHub   = "app_github"
	githubCookie = "opensi_github"
	// githubLinkCookie says that the way to GitHub began on its page, and
	// githubWaitCookie which GitHub account waits for an address to be proved.
	githubLinkCookie = "opensi_github_link"
	githubWaitCookie = "opensi_github_wait"

	githubWeb = "https://github.com/login/oauth"
	githubAPI = "https://api.github.com"
	// githubHidden is an address that GitHub makes up and that takes no mail.
	githubHidden = "@users.noreply.github.com"
)

var (
	// ErrGitHub is a sign-in with GitHub that did not complete.
	ErrGitHub     = httpx.BadRequest("Signing in with GitHub did not complete. Try again, or sign in another way.")
	errGitHubMail = httpx.BadRequest("GitHub has not confirmed your primary email address. Confirm it there, or sign in here with your email.")
	// errGitHubNoMail is an account that is there while no email can be sent.
	errGitHubNoMail = httpx.BadRequest("There is an account with this address already. Sign in to it the way you usually do, then link GitHub in Settings.")
)

// githubProve is an answer from GitHub for an account that is there already
// and not linked to it: the address has to be proved first.
type githubProve struct {
	id    uint64
	email string
}

func (*githubProve) Error() string { return "the address has to be proved by email" }

type githubAuth struct {
	id, secret string
	// GitHub's two addresses; tests replace them.
	web, api string
}

// SetGitHub turns signing in with GitHub on, given both.
func (a *Auth) SetGitHub(id, secret string) {
	a.gh = githubAuth{id: id, secret: secret, web: githubWeb, api: githubAPI}
}

// GitHubEnabled reports whether the GitHub button should be shown.
func (a *Auth) GitHubEnabled() bool { return a.gh.id != "" && a.gh.secret != "" }

// GitHubStart returns the address to send the visitor to and the value of the
// short-lived cookie that binds the answer to this browser: the state and the
// PKCE verifier.
func (a *Auth) GitHubStart() (redirectURL, cookie string) {
	state, verifier := httpx.Token(16), httpx.Token(32)
	challenge := sha256.Sum256([]byte(verifier))

	q := url.Values{
		"client_id": {a.gh.id}, "redirect_uri": {a.baseURL + githubCallback}, "scope": {"user:email"}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}

	return a.gh.web + "/authorize?" + q.Encode(), state + "." + verifier
}

type githubEmail struct {
	Email    string `json:"email"`
	Primary  bool   `json:"primary"`
	Verified bool   `json:"verified"`
}

// githubWho asks GitHub who came back, and returns the key for more
// questions. The key is used here and then forgotten.
func (a *Auth) githubWho(ctx context.Context, code, state, cookie string) (id uint64, name, token string, err error) {
	want, verifier, ok := strings.Cut(cookie, ".")
	if !ok || code == "" || state == "" || !httpx.Equal(want, state) {
		return 0, "", "", ErrGitHub
	}

	form := url.Values{
		"client_id": {a.gh.id}, "client_secret": {a.gh.secret}, "code": {code}, "redirect_uri": {a.baseURL + githubCallback}, "code_verifier": {verifier},
	}

	var key struct {
		Token string `json:"access_token"`
		Error string `json:"error"`
	}

	if err := a.askGitHub(ctx, http.MethodPost, a.gh.web+"/access_token", "", form, &key); err != nil {
		return 0, "", "", err
	}

	if key.Token == "" {
		a.log.Errorf("github gave no token: %.60q", key.Error)

		return 0, "", "", ErrGitHub
	}

	var who struct {
		ID   uint64 `json:"id"`
		Name string `json:"name"`
	}

	if err := a.askGitHub(ctx, http.MethodGet, a.gh.api+"/user", key.Token, nil, &who); err != nil {
		return 0, "", "", err
	}

	if who.ID == 0 {
		return 0, "", "", ErrGitHub
	}

	n := []rune(strings.TrimSpace(who.Name))

	return who.ID, string(n[:min(len(n), 100)]), key.Token, nil
}

// GitHubFinish completes the sign-in and returns a session cookie value, or a
// *githubProve when the address has to be proved first.
func (a *Auth) GitHubFinish(ctx context.Context, code, state, cookie string) (string, error) {
	id, name, key, err := a.githubWho(ctx, code, state, cookie)
	if err != nil {
		return "", err
	}

	// Whoever came with this GitHub account before is the same person, with
	// whatever address it has now.
	email, linked, err := a.repo.EmailByGitHub(ctx, id)
	if err != nil {
		return "", err
	}

	if linked {
		return a.signInHere(ctx, email)
	}

	var emails []githubEmail
	if err := a.askGitHub(ctx, http.MethodGet, a.gh.api+"/user/emails?per_page=100", key, nil, &emails); err != nil {
		return "", err
	}

	if email, err = githubAddress(emails); err != nil {
		return "", err
	}

	if _, had, err := a.repo.UserByEmail(ctx, email); err != nil {
		return "", err
	} else if had {
		return "", &githubProve{id: id, email: email}
	}

	way := context.WithValue(context.WithValue(ctx, wayIn{}, "github"), onlyNew{}, true)

	token, err := a.signIn(way, email, name, "")
	if errors.Is(err, errThere) {
		// Somebody opened it in this same moment.
		return "", &githubProve{id: id, email: email}
	}

	if err != nil {
		return "", err
	}

	// They are signed in either way, and can link it in Settings.
	if s, err := a.Lookup(ctx, token); err != nil {
		a.log.Errorf("a github account was not linked: %v", err)
	} else if err := a.linkGitHub(ctx, s, id, false); err != nil {
		a.log.Errorf("a github account was not linked: %v", err)
	}

	return token, nil
}

// githubAddress is the primary address, confirmed, and one that takes mail.
func githubAddress(emails []githubEmail) (string, error) {
	for _, e := range emails {
		if email, ok := NormalizeEmail(e.Email); ok && e.Primary && e.Verified && !strings.HasSuffix(email, githubHidden) {
			return email, nil
		}
	}

	return "", errGitHubMail
}

// linkGitHub makes the GitHub account a way in from now on, and says so to
// somebody who had an account already.
func (a *Auth) linkGitHub(ctx context.Context, s *Session, id uint64, had bool) error {
	if err := a.repo.LinkGitHub(ctx, id, s.Email, a.now()); err != nil {
		return err
	}

	// One that signs in to another account stays with that one.
	if email, ok, err := a.repo.EmailByGitHub(ctx, id); err != nil {
		return err
	} else if !ok || email != s.Email {
		return errGitHubTaken
	}

	a.audit.Record(ctx, Entry{TeamID: s.TeamID, Actor: s.UserID, Action: ActGitHubAdd, TargetType: targetUser, TargetID: idText(s.UserID)})

	if had {
		a.tellAccount(ctx, s, githubMail(s.Email, a.baseURL+githubManage, a.now()))
	}

	return nil
}

var errGitHubLinkAgain = httpx.Forbidden("You were signed out before GitHub was linked. Sign in, and then link GitHub again.")

var errGitHubTaken = httpx.BadRequest("That GitHub account signs in to another account here.")

// githubLinkMark binds a way to GitHub to the session that asked for it, for
// a short while. It is made only for a session that has just proved who it
// is, so it stands for that proof when GitHub's answer comes back.
func (a *Auth) githubLinkMark(state string, s *Session) string {
	until := strconv.FormatInt(a.now().Add(oauthTTL).Unix(), 10)

	return until + "." + a.githubLinkMAC(until, state, s)
}

func (a *Auth) githubLinkMAC(until, state string, s *Session) string {
	return hmacHex(a.pw.secret, "github link|"+until+"|"+state+"|"+s.id)
}

func (a *Auth) githubLinkMarked(mark, state string, s *Session) bool {
	until, mac, ok := strings.Cut(mark, ".")
	if !ok || a.pw.secret == "" || !httpx.Equal(mac, a.githubLinkMAC(until, state, s)) {
		return false
	}

	unix, err := strconv.ParseInt(until, 10, 64)

	return err == nil && a.now().Before(time.Unix(unix, 0))
}

// GitHubJoin links the GitHub account that came back to the account signed
// in, which asked for that on GitHub's page.
func (a *Auth) GitHubJoin(ctx context.Context, s *Session, code, state, cookie, mark string) error {
	if !a.githubLinkMarked(mark, state, s) {
		return ErrGitHub
	}

	id, _, _, err := a.githubWho(ctx, code, state, cookie)
	if err != nil {
		return err
	}

	if email, ok, err := a.repo.EmailByGitHub(ctx, id); err != nil {
		return err
	} else if ok {
		if email != s.Email {
			return errGitHubTaken
		}

		return nil
	}

	return a.linkGitHub(ctx, s, id, true)
}

// githubWait is what a browser keeps while the address of a GitHub account is
// being proved: the account's number, the address, and until when. It counts
// only with the half of the code of that same email.
func (a *Auth) githubWait(p *githubProve, half string) string {
	body := strconv.FormatUint(p.id, 10) + "." + strconv.FormatInt(a.now().Add(MagicLinkTTL).Unix(), 10) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(p.email))

	return body + "." + hmacHex(a.pw.secret, "github wait|"+body+"|"+HashToken(half))
}

func (a *Auth) githubWaits(wait, half string) (id uint64, email string) {
	i := strings.LastIndexByte(wait, '.')
	if i < 0 || a.pw.secret == "" || !httpx.Equal(wait[i+1:], hmacHex(a.pw.secret, "github wait|"+wait[:i]+"|"+HashToken(half))) {
		return 0, ""
	}

	part := strings.Split(wait[:i], ".")
	if len(part) != 3 {
		return 0, ""
	}

	id, _ = strconv.ParseUint(part[0], 10, 64)
	until, _ := strconv.ParseInt(part[1], 10, 64)
	raw, err := base64.RawURLEncoding.DecodeString(part[2])

	if err != nil || !a.now().Before(time.Unix(until, 0)) {
		return 0, ""
	}

	return id, string(raw)
}

// GitHubProved links what waited for the address of this session, which has
// just been proved by email. One that was removed here before is left alone.
func (a *Auth) GitHubProved(ctx context.Context, token, wait, half string) error {
	id, email := a.githubWaits(wait, half)
	if id == 0 {
		return nil
	}

	s, err := a.Lookup(ctx, token)
	if err != nil || s.Email != email {
		return err
	}

	if removed, err := a.repo.GitHubRemoved(ctx, id, email); err != nil || removed {
		return err
	}

	return a.linkGitHub(ctx, s, id, true)
}

// UnlinkGitHub ends one of the person's own, signs them out everywhere else
// and tells them by email.
func (a *Auth) UnlinkGitHub(ctx context.Context, s *Session, id uint64, proved bool) error {
	if !proved {
		return ErrProveFirst
	}

	ok, err := a.repo.UnlinkGitHub(ctx, s.UserID, id, a.now())
	if err != nil {
		return err
	}

	if !ok {
		return httpx.NotFound("That GitHub account is not here any more.")
	}

	a.audit.Record(ctx, Entry{TeamID: s.TeamID, Actor: s.UserID, Action: ActGitHubRemove, TargetType: targetUser, TargetID: idText(s.UserID)})

	// Said even when the other sessions could not be ended.
	err = a.repo.DeleteOtherSessions(ctx, s.UserID, s.id)
	a.tellAccount(ctx, s, githubRemovedMail(s.Email, a.baseURL+githubManage, a.now()))

	return err
}

// GitHubRow is a GitHub account as Settings lists it.
type GitHubRow struct{ ID, Since string }

// GitHubLinks lists those that sign in to this account.
func (a *Auth) GitHubLinks(ctx context.Context, s *Session) ([]GitHubRow, error) {
	links, err := a.repo.GitHubLinks(ctx, s.UserID)
	if err != nil {
		return nil, err
	}

	out := make([]GitHubRow, len(links))
	for i, l := range links {
		out[i] = GitHubRow{ID: strconv.FormatUint(l.ID, 10), Since: l.CreatedAt.In(s.location()).Format("2 Jan 2006")}
	}

	return out, nil
}

func (h *Handlers) githubPage(ctx *gofr.Context, s *Session, away string, failure error) (any, error) {
	links, err := h.Auth.GitHubLinks(ctx, s)
	if err != nil {
		return nil, err
	}

	if len(links) == 0 && !h.Auth.GitHubEnabled() {
		return redirect("/app/settings")
	}

	has, _, err := h.Auth.HasPassword(ctx, s)
	if err != nil {
		return nil, err
	}

	return h.page(ctx, pageGitHub, s, map[string]any{
		"Title": "GitHub", "Links": links, "Proved": h.proved(ctx, s), "Has": has, "Go": away, "Enabled": h.Auth.GitHubEnabled(),
		"Email": s.Email, "Mail": h.caps.Mail, "Google": h.Auth.GoogleEnabled(), "Next": githubManage,
	}, failure)
}

// GitHubPage is GET /app/password/github.
func (h *Handlers) GitHubPage(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	return h.githubPage(ctx, s, "", nil)
}

// GitHubProve is POST /app/password/github/prove: the password of now.
func (h *Handlers) GitHubProve(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	ex := httpx.From(ctx)

	if err := h.Auth.ProveByPassword(ctx, s, ex.Form.Get("current")); err != nil {
		return h.githubPage(ctx, s, "", err)
	}

	h.setMark(ctx, ex.Cookie(SessionCookie))

	return redirect(githubManage)
}

// GitHubRemove is POST /app/password/github/remove.
func (h *Handlers) GitHubRemove(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	id, _ := strconv.ParseUint(httpx.From(ctx).Form.Get("id"), 10, 64)

	err = h.Auth.UnlinkGitHub(ctx, s, id, h.proved(ctx, s))
	if errors.Is(err, ErrProveFirst) {
		return redirect(githubManage)
	}

	if err != nil {
		return nil, err
	}

	return redirect("/app/settings?msg=github_removed")
}

// wayIn is the key under which a sign-in says how it came, for the count of
// new accounts.
type wayIn struct{}

func (a *Auth) askGitHub(ctx context.Context, method, to, token string, form url.Values, into any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}

	req, err := http.NewRequestWithContext(ctx, method, to, body)
	if err != nil {
		return err
	}

	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "OpenSI-Health")

	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		a.log.Errorf("github answered %d to %s", resp.StatusCode, req.URL.Path)

		return ErrGitHub
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(into); err != nil {
		return fmt.Errorf("what github answered: %w", err)
	}

	return nil
}

// GitHubStart is GET /auth/github.
func (h *Handlers) GitHubStart(ctx *gofr.Context) (any, error) {
	if !h.Auth.GitHubEnabled() {
		return nil, httpx.NotFound("GitHub sign-in is not configured")
	}

	// A way that was begun in Settings and left is not this one.
	h.clearCookie(ctx, githubLinkCookie, "/auth")

	to, cookie := h.Auth.GitHubStart()
	h.setAway(ctx, githubCookie, cookie)

	return redirect(to)
}

// GitHubCallback is GET /auth/github/callback.
func (h *Handlers) GitHubCallback(ctx *gofr.Context) (any, error) {
	if !h.Auth.GitHubEnabled() {
		return nil, httpx.NotFound("GitHub sign-in is not configured")
	}

	ex := httpx.From(ctx)
	cookie, mark := ex.Cookie(githubCookie), ex.Cookie(githubLinkCookie)
	next, _ := url.QueryUnescape(ex.Cookie(nextCookie))
	next = SafeNext(next)

	// The state is single use whatever happens next.
	h.clearCookie(ctx, githubCookie, "/auth")
	h.clearCookie(ctx, nextCookie, "/auth")

	if mark != "" {
		h.clearCookie(ctx, githubLinkCookie, "/auth")

		// This way was to link GitHub: without its session it signs nobody
		// in and opens no account.
		s, err := h.Session(ctx)
		if errors.Is(err, ErrNoSession) {
			return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", githubManage), errGitHubLinkAgain)
		}

		if err != nil {
			return nil, err
		}

		return h.githubJoined(h.Auth.GitHubJoin(ctx, s, ex.Query.Get("code"), ex.Query.Get("state"), cookie, mark))
	}

	token, err := h.Auth.GitHubFinish(ctx, ex.Query.Get("code"), ex.Query.Get("state"), cookie)

	var prove *githubProve
	if errors.As(err, &prove) {
		return h.githubAsk(ctx, prove, next)
	}

	if err != nil {
		h.auditSigninFailed(ctx, err, ErrGitHub, ReasonGitHub)

		return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", next), err)
	}

	h.setProved(ctx, token)
	h.signedInAs(ctx, token, "github")

	return redirect(landing(next))
}

func (h *Handlers) githubJoined(err error) (any, error) {
	switch {
	case err == nil:
		return redirect("/app/settings?msg=github_added")
	case errors.Is(err, errGitHubTaken):
		return redirect("/app/settings?msg=github_taken")
	case !errors.Is(err, ErrGitHub):
		h.d.Logger.Errorf("account: linking github: %v", err)
	}

	return redirect("/app/settings?msg=github_failed")
}

// githubAsk sends the usual sign-in email to the address of an account that
// is there already, with the same limits and the same page as when it is
// typed. The browser keeps which GitHub account asked.
func (h *Handlers) githubAsk(ctx *gofr.Context, p *githubProve, next string) (any, error) {
	ex := httpx.From(ctx)

	if !h.caps.Mail {
		return h.page(ctx, pageSignin, nil, h.signinData(ctx, "", next), errGitHubNoMail)
	}

	removed, err := h.Auth.repo.GitHubRemoved(ctx, p.id, p.email)
	if err != nil {
		return nil, err
	}

	half, err := h.Auth.RequestSignIn(ctx, p.email, ex.IP, next)
	if err != nil {
		if errors.Is(err, ErrTooMany) {
			h.auditRefusal(ctx, ActSigninRefused, ReasonRateLimit)
		}

		return h.page(ctx, pageSignin, nil, h.linkData(ctx, p.email, next), err)
	}

	join := !removed && h.Auth.pw.secret != ""
	if join {
		ex.SetCookie(&http.Cookie{
			Name: githubWaitCookie, Value: h.Auth.githubWait(p, half), Path: "/", HttpOnly: true, Secure: h.secure,
			SameSite: http.SameSiteLaxMode, MaxAge: int(MagicLinkTTL / time.Second),
		})
	}

	h.setHalf(ctx, half)

	data := h.sentData(p.email, next, false)
	data["GitHub"], data["Join"] = true, join

	return h.page(ctx, pageSigninSent, nil, data, nil)
}

// githubProved links the GitHub account that waited for this sign-in by email.
func (h *Handlers) githubProved(ctx *gofr.Context, session, half string) {
	wait := httpx.From(ctx).Cookie(githubWaitCookie)
	if wait == "" {
		return
	}

	h.clearCookie(ctx, githubWaitCookie, "/")

	if err := h.Auth.GitHubProved(ctx, session, wait, half); err != nil {
		h.d.Logger.Errorf("account: a github account was not linked: %v", err)
	}
}

// GitHubLink is POST /app/password/github/link: it starts the linking of a
// GitHub account to the account signed in, for somebody who has just shown
// who they are. The way to GitHub is a link on the page that comes back: a
// form may lead to this site only.
func (h *Handlers) GitHubLink(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	if !h.Auth.GitHubEnabled() || h.Auth.pw.secret == "" {
		return nil, httpx.NotFound("GitHub sign-in is not configured")
	}

	if !h.proved(ctx, s) {
		return redirect(githubManage)
	}

	to, cookie := h.Auth.GitHubStart()
	state, _, _ := strings.Cut(cookie, ".")
	h.setAway(ctx, githubCookie, cookie)
	httpx.From(ctx).SetCookie(&http.Cookie{
		Name: githubLinkCookie, Value: h.Auth.githubLinkMark(state, s), Path: "/auth", HttpOnly: true, Secure: h.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(oauthTTL / time.Second),
	})

	return h.githubPage(ctx, s, to, nil)
}

// setAway sets the cookie that binds the answer of another site to this
// browser, and the one with where the visitor was going: that site sends back
// only the state.
func (h *Handlers) setAway(ctx *gofr.Context, name, value string) {
	ex := httpx.From(ctx)
	set := func(name, value string) {
		ex.SetCookie(&http.Cookie{
			Name: name, Value: value, Path: "/auth", HttpOnly: true, Secure: h.secure,
			SameSite: http.SameSiteLaxMode, MaxAge: int(oauthTTL / time.Second),
		})
	}

	set(name, value)

	// Without one, that of a sign-in left halfway must not count for this.
	next := SafeNext(ex.Query.Get("next"))
	if next == "" {
		h.clearCookie(ctx, nextCookie, "/auth")

		return
	}

	set(nextCookie, url.QueryEscape(next))
}
