package account

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// A person takes over an account that an agent opened. The link is the
// agent's to give; the person signs in as they always do, sees what is set up
// and says yes. The account becomes one of theirs beside any they have: the
// agent's key reaches nothing of an account they had before.

const (
	claimPath   = "/claim"
	claimCookie = "opensi_claim"
	claimTTL    = time.Hour // long enough to sign in by email
	pageClaim   = "app_claim"
)

type claimPlace struct{ Name, To, State string }

// claimAgain is where somebody who has another account in use goes: the list
// of their accounts, with a button to switch.
const claimAgain = "/app/settings?tab=team&msg="

// claimView is what the page shows of the account.
type claimView struct {
	Agent, Opened, Ends string
	Alerts              []string
	Places              []claimPlace

	// marks are what the page shows, as the button sends it back.
	marks []string
}

func (h *Handlers) registerClaim(app *gofr.App) {
	app.GET(claimPath, h.ClaimPage)
	app.POST(claimPath, h.Claim)
}

// noTrace keeps the link's page out of referrers and caches.
func noTrace(ctx *gofr.Context) *httpx.Exchange {
	ex := httpx.From(ctx)
	ex.SetHeader("Referrer-Policy", "no-referrer")
	ex.SetHeader("Cache-Control", "no-store")

	return ex
}

// ClaimPage is GET /claim. The link's token goes into a cookie and out of the
// address before anything is shown, so that no history or referrer holds it.
func (h *Handlers) ClaimPage(ctx *gofr.Context) (any, error) {
	ex := noTrace(ctx)

	if !h.AgentsHere(ctx) {
		return h.noClaims(ctx)
	}

	if token := ex.Query.Get("token"); token != "" {
		if !hexToken(token) {
			token = "none"
		}

		ex.SetCookie(&http.Cookie{
			Name: claimCookie, Value: token, Path: claimPath, HttpOnly: true, Secure: h.secure,
			SameSite: http.SameSiteLaxMode, MaxAge: int(claimTTL / time.Second),
		})

		return redirect(claimPath)
	}

	s, err := h.Session(ctx)
	if err != nil {
		s = nil
	}

	return h.claimPage(ctx, s, nil)
}

// noClaims answers where no agent has an account and none can open one.
func (h *Handlers) noClaims(ctx *gofr.Context) (any, error) {
	s, err := h.Session(ctx)
	if err != nil {
		s = nil
	}

	return h.page(ctx, pageClaim, s, map[string]any{"Title": "There is nothing to claim here", "Gone": true},
		httpx.NotFound("There is nothing to claim here."))
}

// hexToken reports whether a value has the form of a token of ours.
func hexToken(s string) bool {
	if len(s) != 64 {
		return false
	}

	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

func (h *Handlers) claimPage(ctx *gofr.Context, s *Session, failure error) (any, error) {
	token := httpx.From(ctx).Cookie(claimCookie)
	if token == "" {
		return h.page(ctx, pageClaim, s, map[string]any{"Title": "Open the claim link again"}, failure)
	}

	a, ok, err := h.d.Store.AgentAccountByClaim(ctx, HashToken(token))
	if err != nil {
		return nil, err
	}

	if !ok {
		return h.page(ctx, pageClaim, s, map[string]any{"Title": "This claim link no longer works", "Gone": true},
			httpx.NotFound("This claim link no longer works."))
	}

	v, err := h.claimView(ctx, s, a)
	if err != nil {
		return nil, err
	}

	return h.page(ctx, pageClaim, s, map[string]any{
		"Title": "Take over this account", "Claim": v, "Shown": v.shown(token), "SignIn": signinTo(claimPath),
	}, failure)
}

// claimView reads what an account holds.
func (h *Handlers) claimView(ctx *gofr.Context, s *Session, a store.AgentAccount) (claimView, error) {
	v := claimView{Agent: a.Agent, Opened: s.Day(a.CreatedAt), Ends: s.Day(AgentEnds(a))}

	if h.d.Alerts != nil {
		rules, err := h.d.Alerts.Rules(ctx, a.TeamID)
		if err != nil {
			return v, err
		}

		_, refs := h.serviceNames()
		for _, r := range rules {
			v.marks = append(v.marks, idText(r.ID), strconv.FormatBool(r.Enabled))

			for _, ref := range refs {
				if ref.ID == r.ServiceID {
					name := ref.label()
					if !r.Enabled {
						name += " (paused)"
					}

					v.Alerts = append(v.Alerts, name)
				}
			}
		}

		chans, err := h.d.Alerts.Channels(ctx, a.TeamID)
		if err != nil {
			return v, err
		}

		for _, c := range chans {
			v.marks = append(v.marks, idText(c.ID), strconv.FormatBool(c.Enabled), c.Target)

			p := claimPlace{Name: ChannelLabel(c.Kind, c.Target), To: c.Target, State: "ready"}
			if !c.Enabled {
				p.State = "paused"
			}

			v.Places = append(v.Places, p)
		}
	}

	return v, nil
}

// shown names the link a page was made for and what the page showed, and gives
// nothing of the link away.
func (v claimView) shown(token string) string {
	return HashToken("shown|" + token + "|" + strings.Join(v.marks, "|"))
}

var (
	errClaimOther = httpx.BadRequest("This changed since you opened the page. Look at what is set up now, then take the account over.")
	errClaimMany  = httpx.BadRequest("You own " + strconv.Itoa(MaxOwnedTeams) + " accounts already, as many as one person may. To take this one over, remove the other one an agent opened: switch to it, then press Remove this account under Settings, Team.")
)

// Claim is POST /claim.
func (h *Handlers) Claim(ctx *gofr.Context) (any, error) {
	ex := noTrace(ctx)

	if !h.AgentsHere(ctx) {
		return h.noClaims(ctx)
	}

	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	token := ex.Cookie(claimCookie)
	if token == "" {
		return h.claimPage(ctx, s, nil)
	}

	a, ok, err := h.d.Store.AgentAccountByClaim(ctx, HashToken(token))
	if err != nil {
		return nil, err
	}

	if !ok {
		return h.claimPage(ctx, s, nil)
	}

	// The button takes over what its page showed. Another link that was opened
	// in the meantime, or a place that was added, is shown first.
	v, err := h.claimView(ctx, s, a)
	if err != nil {
		return nil, err
	}

	if !httpx.Equal(ex.Form.Get("shown"), v.shown(token)) {
		return h.claimPage(ctx, s, errClaimOther)
	}

	// Only the button that says so leaves the agent connected.
	scope, notice := "", "claimed_alone"
	if ex.Form.Get("agent") == "keep" {
		scope, notice = AllScopes, "claimed"
	}

	teamID, ok, err := h.d.Store.ClaimAgentAccount(ctx, HashToken(token), s.UserID, teamOfAgent(a.Agent), scope, MaxOwnedTeams, len(v.Places), h.d.Now())
	if errors.Is(err, store.ErrClaimChanged) {
		return h.claimPage(ctx, s, errClaimOther)
	}

	if errors.Is(err, store.ErrOwnsMany) {
		return h.claimPage(ctx, s, errClaimMany)
	}

	if err != nil {
		return nil, err
	}

	if !ok {
		return h.claimPage(ctx, s, nil)
	}

	h.clearCookie(ctx, claimCookie, claimPath)
	h.track(s, "agent_account_claimed", nil)
	h.audit(ctx, &Session{TeamID: teamID, UserID: s.UserID}, ActAgentClaim, targetTeam, teamID, a.Agent, nil)

	// The account made for them at sign-in is empty for somebody who came
	// here to take one over: they get one account, not two.
	moved, err := h.d.Store.ReplaceEmptyTeam(ctx, s.UserID, s.TeamID, teamID, httpx.Token(32), h.d.Now().Add(-checkoutOpen))
	if err != nil {
		h.d.Logger.Errorf("account: the empty team %d was not replaced: %v", s.TeamID, err)
	}

	// Somebody who uses another account stays in it, and is shown both.
	if !moved {
		return redirect(claimAgain + notice + "_2")
	}

	return redirect("/app/alerts?msg=" + notice)
}

// ---- and removes it again ----

var errEndKept = httpx.BadRequest("This account can't be removed here: it has a plan or a payment, someone else is in it, or an agent did not open it. If you opened a payment page for it, wait 15 days from then. Otherwise write to us and we will help.")

// askEnd names the account it was asked about, so that the answer can't remove
// another one the person has moved to in the meantime.
func (h *Handlers) askEnd(ctx *gofr.Context, s *Session) question {
	after := "You get an empty account in its place."

	if ms, err := h.d.Store.Memberships(ctx, s.UserID); err == nil && len(ms) > 1 {
		after = "Your other account stays as it is."
	}

	return question{Title: "Remove “" + s.TeamName + "”?", Body: "Its alerts stop, and its channels, services and log are removed for good. " +
		"An agent that used it is disconnected. " + after, Button: "Remove this account", Team: idText(s.TeamID)}
}

// taken reports whether the account the person acts in is one they took over
// from an agent, and which of theirs they go to when it is removed,
// 0 when they have no other.
func taken(s *Session, ms []store.Membership) (toID uint64, ok bool) {
	rest := make([]store.Membership, 0, len(ms))

	for _, m := range ms {
		if m.TeamID != s.TeamID {
			rest = append(rest, m)
		} else {
			ok = m.Taken && m.Role == store.RoleOwner
		}
	}

	toID, _ = defaultTeam(rest)

	return toID, ok
}

// TeamEnd is POST /app/team/end: a person removes an account they took over.
func (h *Handlers) TeamEnd(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	ms, err := h.d.Store.Memberships(ctx, s.UserID)
	if err != nil {
		return h.dashboard(ctx, s, nil, err)
	}

	toID, ok := taken(s, ms)
	if ok = ok && httpx.From(ctx).Form.Get("team") == idText(s.TeamID); ok {
		now := h.d.Now()
		toID, ok, err = h.d.Store.RemoveTaken(ctx, s.UserID, s.TeamID, toID, teamName(store.User{Email: s.Email, Name: s.Name}), httpx.Token(32), now, now.Add(-checkoutOpen))
	}

	if err == nil && !ok {
		err = errEndKept
	}

	if err != nil {
		h.audit(ctx, s, ActAgentEnd, targetTeam, s.TeamID, s.TeamName, err)

		return h.dashboard(ctx, s, nil, err)
	}

	// The log of the account went with it, so the one they keep says so.
	h.audit(ctx, &Session{TeamID: toID, UserID: s.UserID}, ActAgentEnd, targetTeam, s.TeamID, s.TeamName, nil)

	return redirect("/app?msg=team_ended")
}
