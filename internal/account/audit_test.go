package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	stdhtml "html"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// auditRig is a handler rig with the audit log switched on.
type auditRig struct {
	*teamsRig
	log   *capLog
	audit *fakeAuditRepo
	a     *Audit
}

// errorPage stands in for the site's error template, which is not one of the
// app_* content templates the test renderer loads.
type errorPage struct {
	tmplRenderer
}

func (r errorPage) Page(ctx *gofr.Context, name string, data map[string]any) (any, error) {
	if name == "error" {
		return httpx.HTML(fmt.Appendf(nil, "site error page %v: %v", data["Code"], data["Message"])), nil
	}

	return r.tmplRenderer.Page(ctx, name, data)
}

func newAuditRig(t *testing.T, retentionDays int) *auditRig {
	t.Helper()

	r := &auditRig{teamsRig: newTeamsRig(t), log: &capLog{}}
	r.audit = &fakeAuditRepo{users: r.repo}
	r.a = NewAudit(r.audit, retentionDays, r.clk.now, r.log)

	// What NewHandlers does with Deps.Audit.
	r.h.d.Audit, r.h.Auth.audit, r.h.Billing.audit, r.h.Profiles.audit, r.h.FreePros.audit = r.a, r.a, r.a, r.a, r.a
	r.h.d.Alerts = scopedAlerts{fakeAlerts: r.alerts}
	r.h.d.Renderer = errorPage{newRenderer(t)}

	return r
}

// post submits a form as the session behind cookie, with its current token,
// a second later than whatever came before so that the order is unambiguous.
func (r *auditRig) post(h gofr.Handler, cookie, path string, form url.Values, id string) (any, error) {
	r.t.Helper()
	r.clk.add(time.Second)

	if form == nil {
		form = url.Values{}
	}

	if form.Get("csrf") == "" {
		form.Set("csrf", r.look(cookie).CSRF)
	}

	ex := exchange(cookie, form)
	ex.Path = path
	ex.Header.Set("User-Agent", auditUserAgent)

	return r.req(h, ex, id)
}

func (r *auditRig) get(h gofr.Handler, cookie string, query url.Values) (any, error) {
	r.t.Helper()

	return r.getAt(h, cookie, "", query)
}

// getAt is get at a path: the page of the dashboard to render.
func (r *auditRig) getAt(h gofr.Handler, cookie, path string, query url.Values) (any, error) {
	r.t.Helper()

	ex := exchange(cookie, nil)
	ex.Path = path

	if query != nil {
		ex.Query = query
	}

	return r.req(h, ex, "")
}

// settingsActivity is the query of the Activity tab of /app/settings, with
// the query given added.
func settingsActivity(query url.Values) url.Values {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}

	q.Set("tab", "activity")

	return q
}

// stripe delivers a signed subscription event for a team.
func (r *auditRig) stripe(eventID string, teamID uint64, status, price string) {
	r.t.Helper()
	r.clk.add(time.Second)

	payload, _ := json.Marshal(map[string]any{
		"id": eventID, "type": "customer.subscription.updated",
		"data": map[string]any{"object": map[string]any{
			"id": "sub_1", "customer": "cus_1", "status": status,
			"metadata": map[string]string{"team_id": uintString(teamID)},
			"items":    map[string]any{"data": []any{map[string]any{"price": map[string]string{"id": price}}}},
		}},
	})

	ex := exchange("", nil)
	ex.Body = payload
	ex.Header.Set("Stripe-Signature", stripeHeader(payload, whStripe, r.clk.now()))

	if _, err := r.req(r.h.StripeWebhook, ex, ""); err != nil {
		r.t.Fatalf("stripe event %s: %v", eventID, err)
	}
}

const auditUserAgent = "AuditTestBrowser/7.7 (do-not-store)"

// wantRow is what a test expects of one audit row.
type wantRow struct {
	team, actor               uint64
	action, ttype, tid, outco string
	detail                    Detail
}

func rowOf(r store.AuditRow) wantRow {
	return wantRow{r.TeamID, r.ActorUserID, r.Action, r.TargetType, r.TargetID, r.Outcome, parseDetail(r.Detail)}
}

// lifecycle drives every recorded action through the real handlers and
// returns the rows it expects, in order, and every secret it handled.
func lifecycle(t *testing.T, r *auditRig) (want []wantRow, secrets []string) {
	t.Helper()

	ctx := context.Background()
	id := func(n uint64) string { return uintString(n) }
	keep := func(s ...string) { secrets = append(secrets, s...) }

	// ---- sign-in by link, and the link a second time ----
	if _, err := r.req(r.h.SigninPost, exchange("", url.Values{"email": {"ada@example.com"}}), ""); err != nil {
		t.Fatal(err)
	}

	_, token, _ := strings.Cut(r.mail.last().Text, "/auth/magic?token=")
	token, _, _ = strings.Cut(token, "\n")

	// Opening the link and pressing "Sign in" on the page it leads to.
	magic := func() (*httpx.Exchange, error) {
		ex, _, err := r.redeem(token, "")

		return ex, err
	}

	ex, err := magic()
	if err != nil {
		t.Fatalf("magic link: %v", err)
	}

	adaCookie := cookieNamed(ex, SessionCookie).Value
	ada := r.look(adaCookie)
	cookies[ada.id] = adaCookie

	keep(token, HashToken(token), adaCookie, ada.id, ada.CSRF, r.mail.last().Text)

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActSignin, "user", id(ada.UserID), "ok", Detail{Method: "magic_link"}})

	if _, err := magic(); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("the link a second time: %v", err)
	}

	want = append(want, wantRow{0, 0, ActSigninRefused, "", "", "refused", Detail{Reason: ReasonLinkInvalid}})

	// ---- the plan changes: a billing webhook, so the system is the actor ----
	r.stripe("evt_1", ada.TeamID, "active", "price_team")
	keep(whStripe)

	want = append(want, wantRow{ada.TeamID, 0, ActPlanChanged, "team", id(ada.TeamID), "ok", Detail{From: "free", To: "team", Provider: Stripe}})

	// A renewal that keeps the plan is not a change.
	r.stripe("evt_2", ada.TeamID, "active", "price_team")

	// ---- API key ----
	out, err := r.post(r.h.KeyAdd, adaCookie, "/app/keys", url.Values{"name": {"CI pipeline"}}, "")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}

	page := html(t, out)
	at := strings.Index(page, KeyPrefix)
	rawKey := page[at : at+len(KeyPrefix)+48]
	keep(rawKey, HashToken(rawKey), rawKey[:len(KeyPrefix)+5])

	keys, _ := r.repo.APIKeys(ctx, ada.TeamID)
	keyID := keys[0].ID

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActKeyCreate, "apikey", id(keyID), "ok", Detail{Name: "CI pipeline"}})

	if _, err := r.post(r.h.KeyRevoke, adaCookie, "/app/keys/"+id(keyID)+"/revoke", nil, id(keyID)); err != nil {
		t.Fatalf("revoke key: %v", err)
	}

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActKeyRevoke, "apikey", id(keyID), "ok", Detail{Name: "CI pipeline"}})

	// ---- private probe ----
	const probeKey = "sk-probe-credential-0123456789"

	if _, err := r.post(r.h.ProbeAdd, adaCookie, "/app/probes", url.Values{
		"name": {"Our gateway"}, "kind": {catalog.KindHTTP}, "base_url": {"https://api.example.com/v1"}, "key": {probeKey},
	}, ""); err != nil {
		t.Fatalf("add probe: %v", err)
	}

	keep(probeKey)

	targets, _ := r.repo.PrivateTargets(ctx, ada.TeamID)
	probeID := targets[0].ID
	keep(string(targets[0].CredentialsEnc))

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActProbeAdd, "probe", id(probeID), "ok", Detail{Name: "Our gateway"}})

	if _, err := r.post(r.h.ProbeDelete, adaCookie, "/app/probes/"+id(probeID)+"/delete", nil, id(probeID)); err != nil {
		t.Fatalf("delete probe: %v", err)
	}

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActProbeDelete, "probe", id(probeID), "ok", Detail{Name: "Our gateway"}})

	// ---- alert: the first one brings the email channel with it ----
	if _, err := r.post(r.h.AlertAdd, adaCookie, "/app/alerts", url.Values{"service": {"openai"}}, ""); err != nil {
		t.Fatalf("add alert: %v", err)
	}

	ruleID, mailChan := r.alerts.rules[0].ID, r.alerts.channels[0].ID

	want = append(want,
		wantRow{ada.TeamID, ada.UserID, ActAlertAdd, "alert", id(ruleID), "ok", Detail{Name: "OpenAI, status"}},
		wantRow{ada.TeamID, ada.UserID, ActChannelAdd, "channel", id(mailChan), "ok", Detail{Name: "email a***@example.com"}})

	bulk := url.Values{"action": {"severity"}, "id": {id(ruleID)}, "min_severity": {"major-outage"}}
	if _, err := r.post(r.h.AlertBulk, adaCookie, "/app/alerts/bulk", bulk, ""); err != nil {
		t.Fatalf("alert severity: %v", err)
	}

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActAlertSeverity, "alert", id(ruleID), "ok",
		Detail{Name: "OpenAI, status", To: "Major outage"}})

	if _, err := r.post(r.h.AlertDelete, adaCookie, "/app/alerts/"+id(ruleID)+"/delete", nil, id(ruleID)); err != nil {
		t.Fatalf("delete alert: %v", err)
	}

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActAlertDelete, "alert", id(ruleID), "ok", Detail{Name: "OpenAI, status"}})

	// ---- taken back, and edited: one row for each thing that changed ----
	if _, err := r.post(r.h.UndoRemoval, adaCookie, "/app/alerts/undo", url.Values{"undo": {id(r.alerts.next)}}, ""); err != nil {
		t.Fatalf("undo: %v", err)
	}

	edit := url.Values{"min_severity": {"partial-outage"}, "to": {"some"}, "channel": {id(mailChan)}}
	for range 2 { // the second changes nothing, so it leaves no row
		if _, err := r.post(r.h.AlertEdit, adaCookie, "/app/alerts/"+id(ruleID), edit, id(ruleID)); err != nil {
			t.Fatalf("edit: %v", err)
		}
	}

	want = append(want,
		wantRow{ada.TeamID, ada.UserID, ActAlertRestore, "alert", id(ruleID), "ok", Detail{Name: "OpenAI, status"}},
		wantRow{ada.TeamID, ada.UserID, ActAlertSeverity, "alert", id(ruleID), "ok", Detail{Name: "OpenAI, status", To: "Partial outage"}},
		wantRow{ada.TeamID, ada.UserID, ActAlertChannels, "alert", id(ruleID), "ok", Detail{Name: "OpenAI, status", To: "Email"}})

	// ---- a sent alert, again ----
	r.h.SetAlertRetry(func(context.Context, uint64, uint64) (bool, error) { return false, nil })

	if _, err := r.post(r.h.AlertRetry, adaCookie, "/app/history/77/retry", nil, "77"); err != nil {
		t.Fatalf("retry: %v", err)
	}

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActAlertRetry, "delivery", "77", "ok", Detail{}})

	// ---- webhook channel: a URL that is a credential, and two secrets ----
	const (
		hookURL    = "https://hooks.example.com/services/T000/B000/hook-path-credential-wxyz"
		hookSecret = "whsec-channel-signing-secret"
	)

	if _, err := r.post(r.h.ChannelAdd, adaCookie, "/app/channels", url.Values{
		"kind": {ChannelWebhook}, "url": {hookURL}, "secret": {hookSecret},
	}, ""); err != nil {
		t.Fatalf("add channel: %v", err)
	}

	keep(hookURL, hookSecret, "generated-signing-secret", "hook-path-credential")

	hookChan := r.alerts.channels[len(r.alerts.channels)-1]

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActChannelAdd, "channel", id(hookChan.ID), "ok", Detail{Name: "webhook hooks.example.com ••••wxyz"}})

	if _, err := r.post(r.h.ChannelEdit, adaCookie, "/app/channels/"+id(hookChan.ID), url.Values{"name": {"Payments"}}, id(hookChan.ID)); err != nil {
		t.Fatalf("rename channel: %v", err)
	}

	if _, err := r.post(r.h.ChannelDelete, adaCookie, "/app/channels/"+id(hookChan.ID)+"/delete", nil, id(hookChan.ID)); err != nil {
		t.Fatalf("delete channel: %v", err)
	}

	if _, err := r.post(r.h.UndoRemoval, adaCookie, "/app/channels/undo", url.Values{"undo": {id(r.alerts.next)}}, ""); err != nil {
		t.Fatalf("undo: %v", err)
	}

	for _, action := range []string{ActChannelRename, ActChannelDelete, ActChannelRestore} {
		want = append(want, wantRow{ada.TeamID, ada.UserID, action, "channel", id(hookChan.ID), "ok", Detail{Name: "webhook hooks.example.com ••••wxyz"}})
	}

	// ---- invitation: the address is kept masked ----
	// bob has an account and a team of his own before he is invited, so the
	// invitation does not move him.
	r.clk.add(time.Second)
	bobCookie, bob := r.signIn("bob@example.com") // not through a handler: no row
	keep(bobCookie, bob.id, bob.CSRF)

	if _, err := r.post(r.h.TeamInvite, adaCookie, "/app/team/invite", url.Values{"email": {"bob@example.com"}}, ""); err != nil {
		t.Fatalf("invite: %v", err)
	}

	keep("bob@example.com", "ada@example.com", r.mail.last().Text)

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActInvite, "invite", "", "ok", Detail{Name: "b***@example.com"}})

	// ---- bob: his own team first, then a switch into ada's ----

	// In his own team, on the Free plan: a plan limit, another team's ID, a
	// team he is not in, a form with a bad token.
	if _, err := r.post(r.h.KeyAdd, bobCookie, "/app/keys", url.Values{"name": {"mine"}}, ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a key on Free: %v", err)
	}

	want = append(want, wantRow{bob.TeamID, bob.UserID, ActKeyCreate, "", "", "refused", Detail{Reason: ReasonPlanLimit}})

	if _, err := r.post(r.h.KeyRevoke, bobCookie, "/app/keys/"+id(keyID)+"/revoke", nil, id(keyID)); statusOf(err) != http.StatusNotFound {
		t.Fatalf("another team's key: %v", err)
	}

	want = append(want, wantRow{bob.TeamID, bob.UserID, ActKeyRevoke, "apikey", id(keyID), "refused", Detail{Reason: ReasonNotFound}})

	if _, err := r.post(r.h.TeamSwitch, bobCookie, "/app/team/switch", url.Values{"team": {"987654"}}, ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a team he is not in: %v", err)
	}

	want = append(want, wantRow{bob.TeamID, bob.UserID, ActTeamSwitch, "", "", "refused", Detail{Reason: ReasonNotMember}})

	if _, err := r.post(r.h.TeamSwitch, bobCookie, "/app/team/switch", url.Values{"team": {"not-an-id"}}, ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a team that is not an ID: %v", err)
	}

	want = append(want, wantRow{bob.TeamID, bob.UserID, ActTeamSwitch, "", "", "refused", Detail{Reason: ReasonNotMember}})

	const forged = "forged-csrf-token-value"

	if _, err := r.post(r.h.KeyAdd, bobCookie, "/app/keys/"+forged+"/x", url.Values{"csrf": {forged}, "name": {"x"}}, ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a forged token: %v", err)
	}

	keep(forged)

	want = append(want, wantRow{bob.TeamID, bob.UserID, ActCSRFRefused, "route", "/app/keys/{id}/{id}", "refused", Detail{Reason: ReasonCSRF}})

	// The switch: the row, and everything after it, lands in ada's team.
	if out, err := r.post(r.h.TeamSwitch, bobCookie, "/app/team/switch", url.Values{"team": {id(ada.TeamID)}}, ""); err != nil ||
		location(t, out) != "/app?msg=switched" {
		t.Fatalf("switch: %v, %v", out, err)
	}

	keep(r.look(bobCookie).CSRF)

	want = append(want, wantRow{ada.TeamID, bob.UserID, ActTeamSwitch, "team", id(ada.TeamID), "ok", Detail{}})

	if _, err := r.post(r.h.KeyAdd, bobCookie, "/app/keys", url.Values{"name": {"bob in ada's team"}}, ""); err != nil {
		t.Fatalf("bob's key in ada's team: %v", err)
	}

	keys, _ = r.repo.APIKeys(ctx, ada.TeamID)

	want = append(want, wantRow{ada.TeamID, bob.UserID, ActKeyCreate, "apikey", id(keys[0].ID), "ok", Detail{Name: "bob in ada's team"}})

	// ---- bob gives up the seat, and ada puts him back ----
	if out, err := r.post(r.h.TeamLeave, bobCookie, "/app/team/leave", nil, ""); err != nil ||
		location(t, out) != "/app?msg=left" {
		t.Fatalf("leave: %v, %v", out, err)
	}

	keep(r.look(bobCookie).CSRF)

	want = append(want, wantRow{ada.TeamID, bob.UserID, ActLeaveTeam, "user", id(bob.UserID), "ok", Detail{Name: "b***@example.com"}})

	if _, err := r.post(r.h.TeamInvite, adaCookie, "/app/team/invite", url.Values{"email": {"bob@example.com"}}, ""); err != nil {
		t.Fatalf("inviting bob back: %v", err)
	}

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActInvite, "invite", "", "ok", Detail{Name: "b***@example.com"}})

	if out, err := r.post(r.h.TeamSwitch, bobCookie, "/app/team/switch", url.Values{"team": {id(ada.TeamID)}}, ""); err != nil ||
		location(t, out) != "/app?msg=switched" {
		t.Fatalf("switching back: %v, %v", out, err)
	}

	keep(r.look(bobCookie).CSRF)

	want = append(want, wantRow{ada.TeamID, bob.UserID, ActTeamSwitch, "team", id(ada.TeamID), "ok", Detail{}})

	// Only the owner may take a seat back, and never their own.
	if _, err := r.post(r.h.TeamRemove, bobCookie, "/app/team/remove", url.Values{"user": {id(ada.UserID)}}, ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a member removing the owner: %v", err)
	}

	want = append(want, wantRow{ada.TeamID, bob.UserID, ActRemoveMember, "user", id(ada.UserID), "refused", Detail{Reason: ReasonForbidden}})

	// ---- the subscription ends: the plan changes, and bob's seat goes ----
	r.stripe("evt_3", ada.TeamID, "canceled", "price_team")

	want = append(want, wantRow{ada.TeamID, 0, ActPlanChanged, "team", id(ada.TeamID), "ok", Detail{From: "team", To: "free", Provider: Stripe}})

	r.clk.add(time.Second)

	if s := r.look(bobCookie); s.TeamID != bob.TeamID || s.LostSeat == "" {
		t.Fatalf("bob was not moved out of the downgraded team: %+v", s)
	}

	keep(r.look(bobCookie).CSRF)

	want = append(want, wantRow{ada.TeamID, 0, ActSeatLost, "user", id(bob.UserID), "ok", Detail{Name: "b***@example.com", Plan: "free"}})

	// ---- too many sign-in links for one address ----
	for i := 1; i <= 4; i++ {
		_, err := r.req(r.h.SigninPost, exchange("", url.Values{"email": {"carol@example.com"}}), "")

		switch {
		case i <= 3 && err != nil:
			t.Fatalf("link %d: %v", i, err)
		case i == 4 && statusOf(err) != http.StatusTooManyRequests:
			t.Fatalf("the fourth link for one address: %v", err)
		}
	}

	keep("carol@example.com")

	want = append(want, wantRow{0, 0, ActSigninRefused, "", "", "refused", Detail{Reason: ReasonRateLimit}})

	// A sign-in form posted from another site.
	cross := exchange("", url.Values{"email": {"dave@example.com"}})
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	cross.Header.Set("Origin", "https://evil.example")

	if _, err := r.req(r.h.SigninPost, cross, ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a cross-site sign-in form: %v", err)
	}

	want = append(want, wantRow{0, 0, ActSigninRefused, "", "", "refused", Detail{Reason: ReasonCrossSite}})

	// ---- ada takes the seat back ----
	if out, err := r.post(r.h.TeamRemove, adaCookie, "/app/team/remove", url.Values{"user": {id(bob.UserID)}}, ""); err != nil ||
		location(t, out) != "/app/settings?tab=team&msg=removed" {
		t.Fatalf("remove: %v, %v", out, err)
	}

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActRemoveMember, "user", id(bob.UserID), "ok", Detail{Name: "b***@example.com"}})

	// ---- ada's alert email goes to another address of hers ----
	if out, err := r.post(r.h.AlertEmailAsk, adaCookie, "/app/settings/alert-email", url.Values{"email": {"ada@example.org"}}, ""); err != nil ||
		location(t, out) != "/app/settings?msg=link_sent" {
		t.Fatalf("alert address: %v, %v", out, err)
	}

	alertToken := r.alertToken()
	keep(alertToken, "ada@example.org")

	if _, err := r.h.Profiles.ConfirmAlertEmail(r.ctx, alertToken); err != nil {
		t.Fatal(err)
	}

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActAlertEmail, "user", id(ada.UserID), "ok", Detail{Name: "a***@example.org"}})

	// ---- eve deletes her account: the row names nobody ----
	eveCookie, _ := r.signIn("eve@example.com")
	if out, err := r.post(r.h.AccountDelete, eveCookie, "/app/settings/delete", url.Values{"email": {"eve@example.com"}}, ""); err != nil {
		t.Fatalf("delete: %v, %v", out, err)
	}

	want = append(want, wantRow{0, 0, ActAccountDeleted, "", "", "ok", Detail{}})

	// ---- sign-out ----
	if out, err := r.post(r.h.Signout, adaCookie, "/signout", nil, ""); err != nil || location(t, out) != "/" {
		t.Fatalf("sign-out: %v, %v", out, err)
	}

	want = append(want, wantRow{ada.TeamID, ada.UserID, ActSignout, "user", id(ada.UserID), "ok", Detail{}})

	keep("203.0.113.9", auditUserAgent, "s3cret", testKeyHex)

	return want, secrets
}

// One row per action, with the team, the actor, the target and the outcome:
// through a team switch (rows land in the team switched to), for the system
// (a billing change, a seat that goes) and for what was refused.
func TestAuditLifecycle(t *testing.T) {
	r := newAuditRig(t, 365)
	want, _ := lifecycle(t, r)

	got := r.audit.all()

	for i := 0; i < len(got) || i < len(want); i++ {
		switch {
		case i >= len(got):
			t.Errorf("row %d is missing: want %+v", i+1, want[i])
		case i >= len(want):
			t.Errorf("row %d was not expected: %+v", i+1, rowOf(got[i]))
		case !reflect.DeepEqual(rowOf(got[i]), want[i]):
			t.Errorf("row %d:\n got %+v\nwant %+v", i+1, rowOf(got[i]), want[i])
		}
	}

	if t.Failed() {
		return
	}

	// Every action the package defines was driven, except those that are
	// wired in main (a config reload, a hidden cause) and those of the page
	// for owners, which TestGivingUpAClaimAsksFirstAndDeletesIt and
	// TestI161ACorrectionIsAnsweredByAPerson cover, and those of Pro given
	// for free, which TestFreeProStepsAreInTheAuditLog drives, and those of
	// offers, which TestOfferStepsAreInTheAuditLog does, those of
	// sponsors, which TestSponsorStepsAreInTheAuditLog does, and what
	// operators write to people, which TestN6WriteToTheWaitlist and
	// TestN7AnEmailIsNeitherLostNorSentTwice do.
	elsewhere := []string{ActConfigReload, ActCauseHidden, ActIssuesClosed, ActIssuesOpened, ActIssuesRemoved, ActIssuesAnswer, ActSitesKept, ActSitesRemoved, ActOwnerProved, ActOwnerAsked, ActOwnerDropped, ActOwnerAnswered,
		ActFreeProGiven, ActFreeProMoved, ActFreeProEnded, ActFreeProMailed, ActFreeProPlaces, ActOfferSaved, ActOfferOn, ActOfferStopped, ActOfferDeleted, ActOfferFloor, ActWrote, ActWroteAgain, ActWroteHalt,
		// TestAgentsPauseAndNothingIsRemoved.
		ActAlertPause, ActAlertResume, ActChannelPause, ActChannelResume,
		// TestAG11APersonTakesItOver.
		ActAgentOpen, ActAgentClaim, ActAgentEnd, ActAgentRemove,
		ActSponsorApproved, ActSponsorRefused, ActSponsorStopped, ActSponsorPrices, ActSponsorSwitched, ActSponsorRefunded, ActSponsorPaidBack}

	seen := map[string]bool{}
	for _, row := range got {
		seen[row.Action] = true

		if row.At.IsZero() {
			t.Errorf("row %d has no usable time: %v", row.ID, row.At)
		}

		if !json.Valid([]byte(row.Detail)) {
			t.Errorf("row %d: detail is not JSON: %s", row.ID, row.Detail)
		}
	}

	for action := range wordings {
		// TestServiceActionsAreAudited drives those of My services.
		// TestConnectClaude drives those of an app, TestAForgottenPassword
		// the setting of a password.
		if action == ActPasswordSet || strings.HasPrefix(action, "passkey.") || strings.HasPrefix(action, "github.") || strings.HasPrefix(action, "notice.") || strings.HasPrefix(action, "service.") || strings.HasPrefix(action, "app.") {
			continue
		}

		if !seen[action] && !slices.Contains(elsewhere, action) {
			t.Errorf("the lifecycle never recorded %q", action)
		}
	}

	if n, f := r.a.Dropped(), r.a.Failed(); n != 0 || f != 0 {
		t.Errorf("%d rows dropped and %d writes failed in an ordinary session", n, f)
	}

	if lines := r.log.lines(); len(lines) != 0 {
		t.Errorf("the audit log logged errors: %q", lines)
	}
}

// Nothing a row holds is a secret, a full address, an IP or a user agent.
// The scan covers every column of every row the lifecycle wrote, for every
// secret that lifecycle handled.
func TestAuditRowsHoldNoSecret(t *testing.T) {
	r := newAuditRig(t, 365)
	_, secrets := lifecycle(t, r)

	rows := r.audit.all()
	if len(rows) < 20 || len(secrets) < 20 {
		t.Fatalf("the scan has too little to look at: %d rows, %d secrets", len(rows), len(secrets))
	}

	for _, row := range rows {
		text := strings.Join([]string{
			row.Action, row.TargetType, row.TargetID, row.Outcome, row.Detail, row.ActorName, row.ActorEmail,
		}, "\x00")

		for _, secret := range secrets {
			if secret == "" {
				t.Fatal("an empty secret would match nothing and prove nothing")
			}

			if strings.Contains(text, secret) {
				t.Errorf("row %d (%s) holds %q:\n%s", row.ID, row.Action, secret, text)
			}
		}

		// Nothing that looks like one either, whatever it came from.
		for _, shape := range []string{KeyPrefix, "https://", "http://", "whsec", "sk-", "Mozilla", "AuditTestBrowser"} {
			if strings.Contains(text, shape) {
				t.Errorf("row %d (%s) holds something shaped like %q:\n%s", row.ID, row.Action, shape, text)
			}
		}
	}

	// The scan can find a secret: it does when one is put there.
	planted := store.AuditRow{Detail: Detail{Name: secrets[0]}.encode()}
	if !strings.Contains(planted.Detail, secrets[0]) {
		t.Fatal("the scan would not have seen a planted secret")
	}
}

// A hint is cut before it is encoded, so the column always holds whole JSON.
func TestAuditDetailFitsTheColumn(t *testing.T) {
	for name, hint := range map[string]string{
		"long":    strings.Repeat("a", 5000),
		"quotes":  strings.Repeat(`"`, 500),
		"control": strings.Repeat("\x01", 500),
		"wide":    strings.Repeat("😀", 500),
		"markup":  strings.Repeat("<&>", 300),
	} {
		got := Detail{Name: hint, Reason: ReasonPlanLimit}.encode()

		if len(got) > auditDetailMax || !json.Valid([]byte(got)) {
			t.Errorf("%s: %d bytes, valid JSON %v", name, len(got), json.Valid([]byte(got)))
		}

		if d := parseDetail(got); d.Reason != ReasonPlanLimit {
			t.Errorf("%s: the reason was lost: %s", name, got)
		}
	}

	// And the row's other columns are cut to their width.
	r := newAuditRig(t, 365)
	long := strings.Repeat("x", 300)

	r.a.Record(context.Background(), Entry{Action: long, TargetType: long, TargetID: long, Outcome: OutcomeOK})

	row := r.audit.all()[0]
	if len(row.Action) != 48 || len(row.TargetType) != 24 || len(row.TargetID) != 64 {
		t.Fatalf("columns not cut: %d, %d, %d", len(row.Action), len(row.TargetType), len(row.TargetID))
	}
}

// seed writes n ok rows for a team, one second apart, oldest first.
func (r *auditRig) seed(team, actor uint64, n int, action string) {
	for i := 0; i < n; i++ {
		r.clk.add(time.Second)
		r.a.Record(context.Background(), Entry{
			TeamID: team, Actor: actor, Action: action, TargetType: "apikey", TargetID: uintString(uint64(i + 1)),
			Detail: Detail{Name: fmt.Sprintf("key %03d of team %d", i+1, team)},
		})
	}
}

// activity cuts the Activity section out of the dashboard.
func (r *auditRig) activity(cookie string, query url.Values) string {
	r.t.Helper()

	out, err := r.getAt(r.h.Dashboard, cookie, "/app/settings", settingsActivity(query))
	if err != nil {
		r.t.Fatalf("dashboard: %v", err)
	}

	return section(stdhtml.UnescapeString(html(r.t, out)), "activity")
}

// bodyRows counts the rows of the one table in a section, without its head.
func bodyRows(sectionHTML string) int { return max(0, strings.Count(sectionHTML, "<tr>")-1) }

// The section is not on a dashboard with nothing to show in it.
func TestActivityIsHiddenWithoutRows(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")

	out, err := r.getAt(r.h.Dashboard, cookie, "/app/settings", settingsActivity(nil))
	if err != nil {
		t.Fatal(err)
	}

	if page := html(t, out); strings.Contains(page, `id="activity"`) || strings.Contains(page, "Activity") {
		t.Fatal("an empty Activity section is on the page")
	}

	r.seed(s.TeamID, s.UserID, 1, ActKeyCreate)

	if got := r.activity(cookie, nil); bodyRows(got) != 1 {
		t.Fatalf("one row written, section shows %d:\n%s", bodyRows(got), got)
	}

	// With the audit log switched off the section is gone again, rows or not.
	r.h.d.Audit = nil

	if got := r.activity(cookie, nil); got != "" {
		t.Fatalf("the section is shown with the audit log off:\n%s", got)
	}
}

// 20 rows a page, the next page from an "Older" link that carries the last
// row's ID, and no link when there is nothing older.
func TestActivityPaging(t *testing.T) {
	// The page size is the product's promise, not whatever the constant says.
	const perPage = 20

	for _, total := range []int{0, 1, 20, 21, 40, 41} {
		r := newAuditRig(t, 365)
		cookie, s := r.signIn("ada@example.com")
		r.seed(s.TeamID, s.UserID, total, ActKeyCreate)

		var (
			seen  []string
			query url.Values
			pages int
		)

		for {
			got := r.activity(cookie, query)
			if total == 0 {
				if got != "" {
					t.Fatalf("0 rows: the section is shown")
				}

				break
			}

			pages++

			n := bodyRows(got)
			if want := min(perPage, total-(pages-1)*perPage); n != want {
				t.Fatalf("%d rows: page %d shows %d, want %d", total, pages, n, want)
			}

			for _, line := range strings.Split(got, "<tr>")[2:] {
				_, name, _ := strings.Cut(line, `Created the API key “`)
				name, _, _ = strings.Cut(name, `”`)
				seen = append(seen, name)
			}

			if (query != nil) != strings.Contains(got, `href="/app/settings?tab=activity">Newest`) {
				t.Fatalf("%d rows, page %d: the Newest link is wrong:\n%s", total, pages, got)
			}

			// The one "Older" link; "Newer" beside it leads the other way.
			m := regexp.MustCompile(`href="/app/settings\?tab=activity&before=(\d+)">Older`).FindStringSubmatch(got)
			if m == nil {
				break
			}

			query = url.Values{"before": {m[1]}}

			if pages > 5 {
				t.Fatalf("%d rows: paging does not end", total)
			}
		}

		if want := (total + perPage - 1) / perPage; pages != want {
			t.Errorf("%d rows: %d pages, want %d", total, pages, want)
		}

		// Every row exactly once, newest first.
		if len(seen) != total {
			t.Errorf("%d rows: the pages show %d", total, len(seen))
		}

		for i, name := range seen {
			if want := fmt.Sprintf("key %03d of team %d", total-i, s.TeamID); name != want {
				t.Fatalf("%d rows: position %d is %q, want %q", total, i+1, name, want)
			}
		}
	}
}

// The owner sees the team's rows, the system's included; a member sees their
// own and nobody else's.
func TestActivityOwnerAndMember(t *testing.T) {
	r := newAuditRig(t, 365)

	adaCookie, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)
	r.invite(ada, "bob@example.com")
	r.audit.rows, r.audit.next = nil, 0 // the invitation's own row is not the subject here

	bobCookie, bob := r.signIn("bob@example.com")
	r.mustSwitch(bobCookie, ada.TeamID)
	r.audit.rows, r.audit.next = nil, 0

	rec := func(actor uint64, action, outcome, name string) {
		r.clk.add(time.Second)
		r.a.Record(context.Background(), Entry{TeamID: ada.TeamID, Actor: actor, Action: action, Outcome: outcome, Detail: Detail{Name: name}})
	}

	rec(ada.UserID, ActKeyCreate, OutcomeOK, "ada's key")
	rec(bob.UserID, ActKeyCreate, OutcomeOK, "bob's key")
	rec(0, ActPlanChanged, OutcomeOK, "")
	rec(bob.UserID, ActKeyRevoke, OutcomeRefused, "")
	rec(ada.UserID, ActProbeAdd, OutcomeError, "")

	owner := r.activity(adaCookie, nil)
	if bodyRows(owner) != 5 {
		t.Fatalf("the owner sees %d of 5 rows:\n%s", bodyRows(owner), owner)
	}

	for _, want := range []string{
		`Created the API key “ada's key”.`, `Created the API key “bob's key”.`, "The plan changed.", "OpenSI Health",
		"Tried to revoke an API key. It was refused.", "Tried to add a check. It failed on our side.",
		"b***@example.com", `<td data-l="Who" class="r-w">You</td>`, "What was done in your account, newest first.",
		"Times are UTC.", "Kept for 365 days.", "Done", "Refused", "Failed", "UTC",
	} {
		if !strings.Contains(owner, want) {
			t.Errorf("the owner's section does not say %q:\n%s", want, owner)
		}
	}

	// Newest first.
	if strings.Index(owner, "add a check") > strings.Index(owner, "ada's key") {
		t.Error("the owner's rows are not newest first")
	}

	// A raw action string is never what the page says.
	for action := range wordings {
		if strings.Contains(owner, action) && strings.Contains(action, ".") {
			t.Errorf("the page shows the action string %q", action)
		}
	}

	member := r.activity(bobCookie, nil)
	if bodyRows(member) != 2 {
		t.Fatalf("a member sees %d rows, want their own 2:\n%s", bodyRows(member), member)
	}

	for _, not := range []string{"ada's key", "The plan changed", "OpenSI Health", "add a check", "a***@example.com"} {
		if strings.Contains(member, not) {
			t.Errorf("a member's section shows %q:\n%s", not, member)
		}
	}

	if !strings.Contains(member, "What you did here.") {
		t.Errorf("a member's section does not say whose rows these are:\n%s", member)
	}
}

// The team is the session's. Nothing in the request reaches another team's
// rows: not a cursor that is another team's row ID, not a team parameter.
func TestActivityCannotReachAnotherTeam(t *testing.T) {
	r := newAuditRig(t, 365)

	adaCookie, ada := r.signIn("ada@example.com")
	evaCookie, eva := r.signIn("eva@example.com")

	r.seed(ada.TeamID, ada.UserID, 25, ActKeyCreate)
	r.seed(eva.TeamID, eva.UserID, 3, ActKeyRevoke)

	adaRows := r.audit.all()[:25]

	if got := r.activity(evaCookie, nil); bodyRows(got) != 3 || strings.Contains(got, fmt.Sprintf("of team %d", ada.TeamID)) {
		t.Fatalf("eva's first page:\n%s", got)
	}

	// Every one of ada's row IDs as eva's cursor, and around them.
	probes := []string{"0", "1", "18446744073709551615", "-1", "abc", "1 OR 1=1", ""}
	for _, row := range adaRows {
		probes = append(probes, uintString(row.ID), uintString(row.ID+1))
	}

	for _, before := range probes {
		for _, extra := range []url.Values{{}, {"team": {uintString(ada.TeamID)}}, {"team_id": {uintString(ada.TeamID)}, "actor": {uintString(ada.UserID)}}} {
			q := url.Values{"before": {before}}
			for k, v := range extra {
				q[k] = v
			}

			out, err := r.getAt(r.h.Dashboard, evaCookie, "/app/settings", settingsActivity(q))
			if err != nil {
				t.Fatalf("before=%q: %v", before, err)
			}

			if page := stdhtml.UnescapeString(html(t, out)); strings.Contains(page, fmt.Sprintf("of team %d", ada.TeamID)) {
				t.Fatalf("before=%q %v: eva's page shows ada's rows", before, extra)
			}
		}
	}

	// The repository refuses on its own too, whatever the handler does.
	for _, row := range adaRows {
		rows, more, err := r.audit.AuditByTeam(context.Background(), eva.TeamID, 0, row.ID, AuditPage)
		if err != nil || len(rows) != 0 || more {
			t.Fatalf("ada's row %d as eva's cursor: %d rows", row.ID, len(rows))
		}
	}

	// A member of both teams sees the one the session is acting in, and the
	// other one after the switch.
	r.plan(ada.TeamID, Team)
	r.invite(ada, "eva@example.com")
	r.audit.rows = r.audit.rows[:28]

	if got := r.activity(evaCookie, nil); strings.Contains(got, fmt.Sprintf("of team %d", ada.TeamID)) {
		t.Fatal("an invitation showed eva the other team's rows before she switched")
	}

	r.mustSwitch(evaCookie, ada.TeamID)

	got := r.activity(evaCookie, nil)
	if strings.Contains(got, fmt.Sprintf("of team %d", eva.TeamID)) || strings.Contains(got, fmt.Sprintf("of team %d", ada.TeamID)) {
		t.Fatalf("eva, a member of ada's team, sees more than her own rows there:\n%s", got)
	}

	if !strings.Contains(got, "Switched to this team.") || bodyRows(got) != 1 {
		t.Fatalf("eva's rows in ada's team should be her switch:\n%s", got)
	}

	// Over the seat limit: the session leaves the team, and its rows with it.
	r.plan(ada.TeamID, Free)

	if got := r.activity(evaCookie, nil); strings.Contains(got, "Switched to this team") || !strings.Contains(got, fmt.Sprintf("of team %d", eva.TeamID)) {
		t.Fatalf("eva, over the seat limit, still sees the team's section:\n%s", got)
	}

	_ = adaCookie
}

// failingKeys fails the statements the test names.
type failingKeys struct {
	KeyRepo
	create, revoke error
}

func (b failingKeys) CreateAPIKey(ctx context.Context, teamID uint64, name, hash, prefix string, now time.Time) (uint64, error) {
	if b.create != nil {
		return 0, b.create
	}

	return b.KeyRepo.CreateAPIKey(ctx, teamID, name, hash, prefix, now)
}

func (b failingKeys) RevokeAPIKey(ctx context.Context, teamID, id uint64, now time.Time) (bool, error) {
	if b.revoke != nil {
		return false, b.revoke
	}

	return b.KeyRepo.RevokeAPIKey(ctx, teamID, id, now)
}

// An action that failed is never recorded as done, and a typo is not
// recorded at all.
func TestAFailedActionIsNotRecordedAsDone(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	r.plan(s.TeamID, Pro)

	down := errors.New("database is down: dial tcp 10.1.2.3:3306")
	r.h.Keys.repo = failingKeys{KeyRepo: r.repo, create: down}

	if _, err := r.post(r.h.KeyAdd, cookie, "/app/keys", url.Values{"name": {"ci"}}, ""); statusOf(err) != http.StatusInternalServerError {
		t.Fatalf("a failed create: %v", err)
	}

	rows := r.audit.all()
	if len(rows) != 1 || rows[0].Action != ActKeyCreate || rows[0].Outcome != OutcomeError || rows[0].TargetID != "" {
		t.Fatalf("a failed create wrote %+v", rows)
	}

	// The error's text stays in the server log; it is not a row's business.
	if strings.Contains(rows[0].Detail, "10.1.2.3") || strings.Contains(rows[0].Detail, "database") {
		t.Fatalf("the row holds the error text: %s", rows[0].Detail)
	}

	// Refused by validation (400): no row.
	r.h.Keys.repo = r.repo

	for name, form := range map[string]url.Values{
		"a name that is too long": {"name": {strings.Repeat("n", 129)}},
	} {
		if _, err := r.post(r.h.KeyAdd, cookie, "/app/keys", form, ""); statusOf(err) != http.StatusBadRequest {
			t.Fatalf("%s: %v", name, err)
		}
	}

	if _, err := r.post(r.h.ProbeAdd, cookie, "/app/probes", url.Values{"name": {"p"}, "kind": {"no-such-kind"}}, ""); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("a probe of an unknown kind: %v", err)
	}

	if _, err := r.post(r.h.AlertAdd, cookie, "/app/alerts", url.Values{"service": {"no-such-service"}}, ""); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("an alert for no service: %v", err)
	}

	if _, err := r.post(r.h.TeamInvite, cookie, "/app/team/invite", url.Values{"email": {"not an address"}}, ""); statusOf(err) == 0 {
		t.Fatal("a malformed invitation was accepted")
	}

	for _, row := range r.audit.all()[1:] {
		if row.Outcome == OutcomeOK {
			t.Errorf("a refused action was recorded as done: %+v", row)
		}
	}

	if n := len(r.audit.all()); n != 1 {
		for _, row := range r.audit.all() {
			t.Logf("%+v", rowOf(row))
		}

		t.Fatalf("%d rows after one failure and four typos, want the failure alone", n)
	}

	// A revoke that fails.
	_, err := r.post(r.h.KeyAdd, cookie, "/app/keys", url.Values{"name": {"real"}}, "")
	if err != nil {
		t.Fatal(err)
	}

	keys, _ := r.repo.APIKeys(context.Background(), s.TeamID)
	r.h.Keys.repo = failingKeys{KeyRepo: r.repo, revoke: down}

	if _, err := r.post(r.h.KeyRevoke, cookie, "/x", nil, uintString(keys[0].ID)); statusOf(err) != http.StatusInternalServerError {
		t.Fatalf("a failed revoke: %v", err)
	}

	last := r.audit.all()[len(r.audit.all())-1]
	if last.Action != ActKeyRevoke || last.Outcome != OutcomeError {
		t.Fatalf("a failed revoke wrote %+v", rowOf(last))
	}
}

// A billing change that could not be stored is an error row, not a change.
func TestAFailedPlanChangeIsNotRecordedAsDone(t *testing.T) {
	r := newAuditRig(t, 365)
	_, s := r.signIn("ada@example.com")

	r.repo.failPlan = true

	payload, _ := json.Marshal(map[string]any{
		"id": "evt_9", "type": "customer.subscription.updated",
		"data": map[string]any{"object": map[string]any{
			"id": "sub_9", "customer": "cus_9", "status": "active",
			"metadata": map[string]string{"team_id": uintString(s.TeamID)},
			"items":    map[string]any{"data": []any{map[string]any{"price": map[string]string{"id": "price_pro"}}}},
		}},
	})

	ex := exchange("", nil)
	ex.Body = payload
	ex.Header.Set("Stripe-Signature", stripeHeader(payload, whStripe, r.clk.now()))

	if _, err := r.req(r.h.StripeWebhook, ex, ""); statusOf(err) != http.StatusInternalServerError {
		t.Fatalf("a webhook that could not be applied: %v", err)
	}

	rows := r.audit.all()
	if len(rows) != 1 || rows[0].Action != ActPlanChanged || rows[0].Outcome != OutcomeError || rows[0].ActorUserID != 0 ||
		rows[0].TeamID != s.TeamID {
		t.Fatalf("rows = %+v", rows)
	}
}

// The audit log failing must not fail, or change, what the visitor did.
func TestAnAuditWriteThatFailsDoesNotFailTheAction(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	r.plan(s.TeamID, Team)

	r.audit.fail = errors.New("Error 1114: The table 'audit_log' is full")

	out, err := r.post(r.h.KeyAdd, cookie, "/app/keys", url.Values{"name": {"name-that-must-not-be-logged"}}, "")
	if err != nil || !strings.Contains(html(t, out), KeyPrefix) {
		t.Fatalf("the key was not created: %v", err)
	}

	keys, _ := r.repo.APIKeys(context.Background(), s.TeamID)
	if len(keys) != 1 {
		t.Fatalf("%d keys stored", len(keys))
	}

	if out, err := r.post(r.h.KeyRevoke, cookie, "/x", nil, uintString(keys[0].ID)); err != nil || location(t, out) != "/app?msg=key_revoked" {
		t.Fatalf("revoke: %v, %v", out, err)
	}

	if out, err := r.post(r.h.AlertAdd, cookie, "/app/alerts", url.Values{"service": {"openai"}}, ""); err != nil || location(t, out) != "/app/alerts?msg=alert_added" {
		t.Fatalf("alert: %v, %v", out, err)
	}

	if out, err := r.post(r.h.TeamInvite, cookie, "/app/team/invite", url.Values{"email": {"bob@example.com"}}, ""); err != nil || location(t, out) != "/app/settings?tab=team&msg=invited" {
		t.Fatalf("invite: %v, %v", out, err)
	}

	// The dashboard still renders; the section has nothing to show.
	if _, err := r.get(r.h.Dashboard, cookie, nil); err != nil {
		t.Fatalf("dashboard: %v", err)
	}

	if out, err := r.post(r.h.Signout, cookie, "/signout", nil, ""); err != nil || location(t, out) != "/" {
		t.Fatalf("sign-out: %v, %v", out, err)
	}

	if len(r.audit.all()) != 0 {
		t.Fatal("rows were written by a repository that fails")
	}

	lines := r.log.lines()
	if int64(len(lines)) != r.a.Failed() || len(lines) < 5 {
		t.Fatalf("%d failures counted, %d logged", r.a.Failed(), len(lines))
	}

	// Logged at error level with the action, and without the row's detail.
	for _, line := range lines {
		if !strings.Contains(line, "audit row for") || !strings.Contains(line, "was not written") {
			t.Errorf("log line does not say what failed: %q", line)
		}

		for _, detail := range []string{"name-that-must-not-be-logged", "bob@example.com", "b***@example.com", "OpenAI", `"name"`} {
			if strings.Contains(line, detail) {
				t.Errorf("the log line carries the row's detail %q: %q", detail, line)
			}
		}
	}

	if !strings.Contains(lines[0], ActKeyCreate) {
		t.Errorf("the first line does not name the action: %q", lines[0])
	}
}

// slowAudit holds every insert until its context ends.
type slowAudit struct {
	*fakeAuditRepo
}

func (s slowAudit) InsertAudit(ctx context.Context, _ store.AuditRow) error {
	<-ctx.Done()

	return ctx.Err()
}

// A write that hangs is given up on after its own short deadline, and a
// request that was cancelled still gets its row.
func TestAuditWriteDeadline(t *testing.T) {
	r := newAuditRig(t, 365)
	r.a.repo = slowAudit{r.audit}

	start := time.Now()

	r.a.Record(context.Background(), Entry{Action: ActSignout})

	if took := time.Since(start); took < auditWriteTimeout/2 || took > 10*auditWriteTimeout {
		t.Fatalf("a hanging write took %v; the deadline is %v", took, auditWriteTimeout)
	}

	if r.a.Failed() != 1 {
		t.Fatalf("a write that timed out was not counted: %d", r.a.Failed())
	}

	// The visitor closed the tab: the action happened, so the row is written.
	r.a.repo = r.audit

	gone, cancel := context.WithCancel(context.Background())
	cancel()

	r.a.Record(gone, Entry{Action: ActSignout})

	if len(r.audit.all()) != 1 {
		t.Fatal("a cancelled request lost its audit row")
	}
}

// A refusal costs the visitor nothing, so only so many per visitor and
// action are written. What is over is counted. Rows of things that were
// done are never held back.
func TestRefusalsCannotFloodTheLog(t *testing.T) {
	r := newAuditRig(t, 365)

	bad := func(ip string) {
		ex := exchange("", nil)
		ex.IP = ip
		ex.Query.Set("token", "not-a-link")

		if _, err := r.req(r.h.Magic, ex, ""); statusOf(err) != http.StatusBadRequest {
			t.Fatalf("a bad link: %v", err)
		}
	}

	for i := 0; i < 500; i++ {
		bad("198.51.100.7")
	}

	if n := len(r.audit.all()); n != auditFloodMax {
		t.Fatalf("500 bad links from one address wrote %d rows, want %d", n, auditFloodMax)
	}

	if d := r.a.Dropped(); d != 500-auditFloodMax {
		t.Fatalf("%d dropped rows counted, want %d", d, 500-auditFloodMax)
	}

	// Someone else is not silenced by it.
	bad("198.51.100.8")

	if n := len(r.audit.all()); n != auditFloodMax+1 {
		t.Fatalf("another visitor's refusal was dropped: %d rows", n)
	}

	// The limit is per action: the same visitor's refused form still counts.
	cookie, s := r.signIn("ada@example.com")

	ex := exchange(cookie, url.Values{"csrf": {"wrong"}})
	ex.IP, ex.Path = "198.51.100.7", "/app/keys"

	if _, err := r.req(r.h.KeyAdd, ex, ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a forged form: %v", err)
	}

	if last := r.audit.all()[len(r.audit.all())-1]; last.Action != ActCSRFRefused {
		t.Fatalf("the refused form was not recorded: %+v", rowOf(last))
	}

	// After the window the visitor is heard again.
	r.clk.add(auditFloodWindow + time.Second)
	bad("198.51.100.7")

	if last := r.audit.all()[len(r.audit.all())-1]; last.Action != ActSigninRefused {
		t.Fatal("the limit did not reset after its window")
	}

	// Things that were done are not limited.
	before := len(r.audit.all())
	r.plan(s.TeamID, Team)

	for i := 0; i < 3*auditFloodMax; i++ {
		ex := exchange(cookie, url.Values{"csrf": {s.CSRF}, "name": {fmt.Sprint("k", i)}})
		ex.IP = "198.51.100.7"

		if _, err := r.req(r.h.KeyAdd, ex, ""); err != nil {
			break // the 20-key limit
		}
	}

	if got := len(r.audit.all()) - before; got != MaxKeysPerTeam {
		t.Fatalf("%d rows for %d created keys", got, MaxKeysPerTeam)
	}

	// The address was a key, never a value.
	for _, row := range r.audit.all() {
		if strings.Contains(row.Detail+row.TargetID, "198.51.100") {
			t.Fatalf("a row holds the visitor's address: %+v", row)
		}
	}
}

// /admin/audit: signed out goes to the sign-in page, a signed-in visitor who
// is not an operator gets the site's 404 with the words /admin uses, and an
// operator gets the rows.
func TestAdminAuditAccess(t *testing.T) {
	r := newAuditRig(t, 365)

	adaCookie, ada := r.signIn("ada@example.com")
	rootCookie, _ := r.signIn("root@example.com")
	r.seed(ada.TeamID, ada.UserID, 3, ActKeyCreate)

	for _, cookie := range []string{"", "forged-cookie"} {
		out, err := r.get(r.h.AdminAudit, cookie, nil)
		if err != nil || location(t, out) != "/signin" {
			t.Fatalf("cookie %q: %v, %v; want a redirect to /signin", cookie, out, err)
		}
	}

	out, err := r.get(r.h.AdminAudit, adaCookie, nil)
	if statusOf(err) != http.StatusNotFound {
		t.Fatalf("a customer on /admin/audit: %v, want 404", err)
	}

	if page := html(t, out); page != "site error page 404: There is nothing here." || strings.Contains(page, "key 001") {
		t.Fatalf("a customer got %q", page)
	}

	// The team owner is not an operator either.
	r.plan(ada.TeamID, Team)

	if _, err := r.get(r.h.AdminAudit, adaCookie, url.Values{"team": {uintString(ada.TeamID)}}); statusOf(err) != http.StatusNotFound {
		t.Fatalf("a team owner on /admin/audit: %v", err)
	}

	out, err = r.get(r.h.AdminAudit, rootCookie, nil)
	if err != nil {
		t.Fatalf("an operator: %v", err)
	}

	page := stdhtml.UnescapeString(html(t, out))

	for _, want := range []string{
		"Audit log", "apikey.create", fmt.Sprintf(`Created the API key “key 003 of team %d”.`, ada.TeamID), "apikey 3", "a***@example.com",
		"It is kept for 365 days.", " UTC</p>", `action="/admin/audit"`, "no IP address",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the operator's page does not say %q", want)
		}
	}

	if strings.Contains(page, "ada@example.com") {
		t.Error("the operator's list shows a full address")
	}

	// With the audit log off the page is not there for anyone.
	r.h.d.Audit = nil

	if _, err := r.get(r.h.AdminAudit, rootCookie, nil); statusOf(err) != http.StatusNotFound {
		t.Fatalf("/admin/audit with the audit log off: %v", err)
	}
}

func TestAdminAuditFilters(t *testing.T) {
	r := newAuditRig(t, 365)

	_, ada := r.signIn("ada@example.com")
	_, eva := r.signIn("eva@example.com")
	rootCookie, _ := r.signIn("root@example.com")

	day1 := r.clk.now()
	r.seed(ada.TeamID, ada.UserID, 2, ActKeyCreate)
	r.seed(eva.TeamID, eva.UserID, 2, ActKeyRevoke)
	r.clk.add(48 * time.Hour)
	r.a.Record(context.Background(), Entry{TeamID: ada.TeamID, Action: ActPlanChanged, Detail: Detail{From: "free", To: "pro"}})
	r.a.Record(context.Background(), Entry{Action: ActSigninRefused, Outcome: OutcomeRefused, Detail: Detail{Reason: ReasonLinkInvalid}})
	r.a.Record(context.Background(), Entry{TeamID: eva.TeamID, Actor: eva.UserID, Action: ActKeyCreate, Outcome: OutcomeError})

	count := func(q url.Values) int {
		t.Helper()

		out, err := r.get(r.h.AdminAudit, rootCookie, q)
		if err != nil {
			t.Fatalf("%v: %v", q, err)
		}

		return strings.Count(section(html(t, out), "rows"), `<div class="op">`)
	}

	day3 := day1.Add(48 * time.Hour).Format(dateOnly)

	for name, c := range map[string]struct {
		q    url.Values
		want int
	}{
		"no filter":          {nil, 7},
		"team":               {url.Values{"team": {uintString(ada.TeamID)}}, 3},
		"no team":            {url.Values{"team": {"0"}}, 1},
		"actor":              {url.Values{"actor": {uintString(eva.UserID)}}, 3},
		"the system":         {url.Values{"actor": {"0"}}, 2},
		"action prefix":      {url.Values{"action": {"apikey."}}, 5},
		"exact action":       {url.Values{"action": {"apikey.create"}}, 3},
		"outcome ok":         {url.Values{"outcome": {"ok"}}, 5},
		"outcome refused":    {url.Values{"outcome": {"refused"}}, 1},
		"outcome error":      {url.Values{"outcome": {"error"}}, 1},
		"from":               {url.Values{"from": {day3}}, 3},
		"to, day included":   {url.Values{"to": {day1.Format(dateOnly)}}, 4},
		"one day":            {url.Values{"from": {day3}, "to": {day3}}, 3},
		"combined":           {url.Values{"team": {uintString(eva.TeamID)}, "action": {"apikey."}, "outcome": {"error"}, "from": {day3}}, 1},
		"nothing matches":    {url.Values{"action": {"probe."}}, 0},
		"spaces are trimmed": {url.Values{"team": {" " + uintString(ada.TeamID) + " "}}, 3},
	} {
		if got := count(c.q); got != c.want {
			t.Errorf("%s: %d rows, want %d", name, got, c.want)
		}
	}

	// A filter that does not parse is a 400 that says what it must look like,
	// and shows no rows at all.
	for name, c := range map[string]struct {
		q   url.Values
		say string
	}{
		"team word":        {url.Values{"team": {"acme"}}, "A team’s number is a whole number, such as 42."},
		"team negative":    {url.Values{"team": {"-1"}}, "A team’s number is a whole number"},
		"team injection":   {url.Values{"team": {"1 OR 1=1"}}, "A team’s number is a whole number"},
		"actor word":       {url.Values{"actor": {"ada@example.com"}}, "A person’s number is a whole number, such as 7, or 0 for what the site did itself."},
		"action wildcard":  {url.Values{"action": {"api%"}}, "Pick what to show from the list."},
		"action upper":     {url.Values{"action": {"APIKEY"}}, "Pick what to show from the list."},
		"action too long":  {url.Values{"action": {strings.Repeat("a", 49)}}, "Pick what to show from the list."},
		"outcome":          {url.Values{"outcome": {"success"}}, "Pick how it ended from the list."},
		"from not a date":  {url.Values{"from": {"yesterday"}}, "Pick the first day, or type it like 2026-10-06."},
		"from wrong order": {url.Values{"from": {"06/10/2026"}}, "Pick the first day"},
		"to not a date":    {url.Values{"to": {"2026-13-40"}}, "Pick the last day, or type it like 2026-10-06."},
		"from after to":    {url.Values{"from": {"2026-10-06"}, "to": {"2026-10-01"}}, "The first day is after the last one."},
		"cursor":           {url.Values{"before": {"x"}}, "This address is not complete. Open the audit log again from the menu."},
		"cursor zero":      {url.Values{"before": {"0"}}, "This address is not complete."},
	} {
		out, err := r.get(r.h.AdminAudit, rootCookie, c.q)
		if statusOf(err) != http.StatusBadRequest {
			t.Errorf("%s: %v, want 400", name, err)

			continue
		}

		page := stdhtml.UnescapeString(html(t, out))
		if !strings.Contains(page, c.say) {
			t.Errorf("%s: the page does not say %q", name, c.say)
		}

		if strings.Contains(page, "of team") || strings.Contains(page, `<div class="op">`) {
			t.Errorf("%s: a refused filter still listed rows", name)
		}
	}
}

func TestAdminAuditPaging(t *testing.T) {
	r := newAuditRig(t, 365)

	_, ada := r.signIn("ada@example.com")
	_, eva := r.signIn("eva@example.com")
	rootCookie, _ := r.signIn("root@example.com")

	r.seed(ada.TeamID, ada.UserID, 101, ActKeyCreate)
	r.seed(eva.TeamID, eva.UserID, 30, ActKeyCreate)

	q := url.Values{"team": {uintString(ada.TeamID)}, "action": {"apikey."}}

	var sizes []int

	for range 5 {
		out, err := r.get(r.h.AdminAudit, rootCookie, q)
		if err != nil {
			t.Fatal(err)
		}

		rows := section(stdhtml.UnescapeString(html(t, out)), "rows")
		sizes = append(sizes, strings.Count(rows, `<div class="op">`))

		if strings.Contains(rows, fmt.Sprintf("of team %d", eva.TeamID)) {
			t.Fatal("the team filter was lost on a later page")
		}

		m := regexp.MustCompile(`href="/admin/audit\?([^"]*)">Older`).FindStringSubmatch(rows)
		if m == nil {
			break
		}

		link := m[1]

		next, err := url.ParseQuery(link)
		if err != nil || next.Get("team") != uintString(ada.TeamID) || next.Get("action") != "apikey." || next.Get("before") == "" {
			t.Fatalf("the Older link does not carry the filters: %q", link)
		}

		q = next
	}

	if !reflect.DeepEqual(sizes, []int{50, 50, 1}) {
		t.Fatalf("pages of %v rows, want 50, 50, 1", sizes)
	}
}

// Retention: batches of a bounded size until one comes back short, nothing
// newer than the limit, and nothing at all when rows are kept forever.
func TestAuditRetention(t *testing.T) {
	r := newAuditRig(t, 365)
	ctx := context.Background()

	old := r.clk.now().Add(-366 * 24 * time.Hour)
	edge := r.clk.now().Add(-365*24*time.Hour + time.Minute)

	for i := 0; i < 2*auditPruneBatch+17; i++ {
		r.audit.rows = append(r.audit.rows, store.AuditRow{ID: uint64(i + 1), At: old, Action: ActSignin})
	}

	r.audit.rows = append(r.audit.rows, store.AuditRow{ID: 900001, At: edge, Action: "inside"}, store.AuditRow{ID: 900002, At: r.clk.now(), Action: "today"})

	n, err := r.a.Prune(ctx)
	if err != nil || n != 2*auditPruneBatch+17 {
		t.Fatalf("Prune = %d, %v", n, err)
	}

	if !reflect.DeepEqual(r.audit.prunes, []int64{auditPruneBatch, auditPruneBatch, 17}) {
		t.Fatalf("batches of %v", r.audit.prunes)
	}

	if left := r.audit.all(); len(left) != 2 || left[0].Action != "inside" || left[1].Action != "today" {
		t.Fatalf("rows inside the retention were removed: %+v", left)
	}

	// A second run finds nothing: one statement.
	r.audit.prunes = nil

	if n, err := r.a.Prune(ctx); err != nil || n != 0 || len(r.audit.prunes) != 1 {
		t.Fatalf("second run: %d, %v, %d statements", n, err, len(r.audit.prunes))
	}

	// A run is bounded: it stops after a fixed number of batches.
	many := &countingPrune{}
	bounded := NewAudit(many, 30, r.clk.now, nil)

	if n, err := bounded.Prune(ctx); err != nil || many.calls != auditPruneRounds || n != int64(auditPruneRounds*auditPruneBatch) {
		t.Fatalf("an endless backlog: %d rows in %d statements, %v", n, many.calls, err)
	}

	// A failing batch stops the run and is reported with what was removed.
	many = &countingPrune{failAt: 3}
	bounded = NewAudit(many, 30, r.clk.now, nil)

	if n, err := bounded.Prune(ctx); err == nil || n != 2*auditPruneBatch || many.calls != 3 {
		t.Fatalf("a failing batch: %d, %v, %d statements", n, err, many.calls)
	}

	// 0 keeps everything, and never asks.
	many = &countingPrune{}
	forever := NewAudit(many, 0, r.clk.now, nil)

	if n, err := forever.Prune(ctx); n != 0 || err != nil || many.calls != 0 {
		t.Fatalf("retention 0 pruned: %d, %v, %d statements", n, err, many.calls)
	}

	if forever.RetentionDays() != 0 || r.a.RetentionDays() != 365 {
		t.Fatalf("RetentionDays = %d, %d", forever.RetentionDays(), r.a.RetentionDays())
	}

	// A nil audit log is off in every way.
	var off *Audit

	off.Record(ctx, Entry{Action: ActSignin})

	if n, err := off.Prune(ctx); n != 0 || err != nil || off.Enabled() || off.Dropped() != 0 || off.Failed() != 0 || off.RetentionDays() != 0 {
		t.Fatal("a nil audit log did something")
	}
}

// countingPrune always finds a full batch to delete.
type countingPrune struct {
	fakeAuditRepo
	calls, failAt int
	cutoffs       []time.Time
}

func (c *countingPrune) PruneAudit(_ context.Context, before time.Time, batch int) (int64, error) {
	c.calls++
	c.cutoffs = append(c.cutoffs, before)

	if c.calls == c.failAt {
		return 0, errors.New("lock wait timeout")
	}

	return int64(batch), nil
}

func TestAuditRetentionSetting(t *testing.T) {
	for raw, want := range map[string]int{
		"": 365, " ": 365, "365": 365, "30": 30, " 90 ": 90, "0": 0, "1": 1,
		// Not a whole number of days: the default, never "forever" and never "now".
		"-1": 365, "abc": 365, "1.5": 365, "30d": 365, "forever": 365,
	} {
		log := &capLog{}

		if got := AuditRetention(raw, log); got != want {
			t.Errorf("AUDIT_RETENTION_DAYS=%q: %d days, want %d", raw, got, want)
		}

		bad := want == 365 && strings.TrimSpace(raw) != "" && strings.TrimSpace(raw) != "365"
		if bad != (len(log.lines()) == 1) {
			t.Errorf("AUDIT_RETENTION_DAYS=%q: logged %q", raw, log.lines())
		}
	}
}

// The words of every row. This is the copy: a change here is a change the
// customer reads.
func TestAuditWording(t *testing.T) {
	row := func(action, outcome string, d Detail) store.AuditRow {
		return store.AuditRow{Action: action, Outcome: outcome, Detail: d.encode()}
	}

	for want, r := range map[string]store.AuditRow{
		"Signed in with a sign-in link.":           row(ActSignin, OutcomeOK, Detail{Method: "magic_link"}),
		"Signed in with Google.":                   row(ActSignin, OutcomeOK, Detail{Method: "google"}),
		"Signed in.":                               row(ActSignin, OutcomeOK, Detail{}),
		"Tried to sign in. It failed on our side.": row(ActSignin, OutcomeError, Detail{}),
		"A sign-in was refused. Refused: the link had expired or was already used.": row(ActSigninRefused, OutcomeRefused, Detail{Reason: ReasonLinkInvalid}),
		"A sign-in was refused. Refused: too many attempts.":                        row(ActSigninRefused, OutcomeRefused, Detail{Reason: ReasonRateLimit}),
		"A sign-in was refused. Refused: the form came from another site.":          row(ActSigninRefused, OutcomeRefused, Detail{Reason: ReasonCrossSite}),
		"A sign-in was refused. Refused: Google sign-in did not complete.":          row(ActSigninRefused, OutcomeRefused, Detail{Reason: ReasonGoogle}),
		"Signed out.":            row(ActSignout, OutcomeOK, Detail{}),
		"Switched to this team.": row(ActTeamSwitch, OutcomeOK, Detail{}),
		"Tried to switch to another team. Refused: not a member of that team.":                  row(ActTeamSwitch, OutcomeRefused, Detail{Reason: ReasonNotMember}),
		"Tried to switch to another team. Refused: that team's plan does not include the seat.": row(ActTeamSwitch, OutcomeRefused, Detail{Reason: ReasonSeat}),
		`Created the API key “CI pipeline”.`:                                                    row(ActKeyCreate, OutcomeOK, Detail{Name: "CI pipeline"}),
		"Created an API key.":                                                                   row(ActKeyCreate, OutcomeOK, Detail{}),
		"Tried to create an API key. Refused: it is more than the plan includes.":               row(ActKeyCreate, OutcomeRefused, Detail{Reason: ReasonPlanLimit}),
		"Tried to create an API key. It failed on our side.":                                    row(ActKeyCreate, OutcomeError, Detail{}),
		`Revoked the API key “CI pipeline”.`:                                                    row(ActKeyRevoke, OutcomeOK, Detail{Name: "CI pipeline"}),
		"Tried to revoke an API key. Refused: it was not there any more.":                       row(ActKeyRevoke, OutcomeRefused, Detail{Reason: ReasonNotFound}),
		`Added the check “Our gateway”.`:                                                        row(ActProbeAdd, OutcomeOK, Detail{Name: "Our gateway"}),
		`Removed the check “Our gateway”.`:                                                      row(ActProbeDelete, OutcomeOK, Detail{Name: "Our gateway"}),
		`Added an alert for OpenAI.`:                                                            row(ActAlertAdd, OutcomeOK, Detail{Name: "OpenAI, status"}),
		`Removed the alert for OpenAI.`:                                                         row(ActAlertDelete, OutcomeOK, Detail{Name: "OpenAI, status"}),
		`Put back the alert for OpenAI.`:                                                        row(ActAlertRestore, OutcomeOK, Detail{Name: "OpenAI, status"}),
		`The alert for OpenAI now goes to Slack, Payments.`:                                     row(ActAlertChannels, OutcomeOK, Detail{Name: "OpenAI, status", To: "Slack, Payments"}),
		`Renamed the channel Email (a***@example.com).`:                                         row(ActChannelRename, OutcomeOK, Detail{Name: "email a***@example.com"}),
		`Put back the channel Email (a***@example.com).`:                                        row(ActChannelRestore, OutcomeOK, Detail{Name: "email a***@example.com"}),
		"Sent an alert again.":                                                                  row(ActAlertRetry, OutcomeOK, Detail{}),
		"Tried to send an alert again. It was refused.":                                         row(ActAlertRetry, OutcomeRefused, Detail{Reason: "a-reason-from-a-later-version"}),
		`Added the channel Email (a***@example.com).`:                                           row(ActChannelAdd, OutcomeOK, Detail{Name: "email a***@example.com"}),
		`Removed the channel Webhook (hooks.example.com ••••wxyz).`:                             row(ActChannelDelete, OutcomeOK, Detail{Name: "webhook hooks.example.com ••••wxyz"}),
		"Invited b***@example.com to the team.":                                                 row(ActInvite, OutcomeOK, Detail{Name: "b***@example.com"}),
		"Tried to invite someone to the team. Refused: this member is not allowed to do that.":  row(ActInvite, OutcomeRefused, Detail{Reason: ReasonForbidden}),
		"Tried to invite someone to the team. Refused: it is more than the plan includes.":      row(ActInvite, OutcomeRefused, Detail{Reason: ReasonPlanLimit}),
		"The plan changed from Free to Team.":                                                   row(ActPlanChanged, OutcomeOK, Detail{From: "free", To: "team"}),
		"The plan changed.":                                                                     row(ActPlanChanged, OutcomeOK, Detail{}),
		"A plan change from the payment provider was not applied. It failed on our side.":       row(ActPlanChanged, OutcomeError, Detail{}),
		"The Free plan no longer includes the seat of b***@example.com. Nothing was removed.":   row(ActSeatLost, OutcomeOK, Detail{Name: "b***@example.com", Plan: "free"}),
		"The configuration was reloaded.":                                                       row(ActConfigReload, OutcomeOK, Detail{}),
		"A named cause was hidden from every page.":                                             row(ActCauseHidden, OutcomeOK, Detail{}),
		"Closed 3 reports from visitors.":                                                       row(ActIssuesClosed, OutcomeOK, Detail{Name: "3 reports"}),
		"Opened 1 report from visitors again.":                                                  row(ActIssuesOpened, OutcomeOK, Detail{Name: "1 report"}),
		"Removed 2 reports from visitors for good.":                                             row(ActIssuesRemoved, OutcomeOK, Detail{Name: "2 reports"}),
		"Kept 1 website on the list.":                                                           row(ActSitesKept, OutcomeOK, Detail{Name: "1 website"}),
		"Removed 2 websites from the list.":                                                     row(ActSitesRemoved, OutcomeOK, Detail{Name: "2 websites"}),
		"Sent a form that was not accepted. Refused: the form had expired.":                     row(ActCSRFRefused, OutcomeRefused, Detail{Reason: ReasonCSRF}),
		"Tried to add an alert. It was refused.":                                                row(ActAlertAdd, OutcomeRefused, Detail{Reason: "a-reason-from-a-later-version"}),
		"Changed the address their alert email goes to, to a***@example.org.":                   row(ActAlertEmail, OutcomeOK, Detail{Name: "a***@example.org"}),
		"An account was deleted.":                                                               row(ActAccountDeleted, OutcomeOK, Detail{}),
		"Something this version cannot describe (later.action).":                                row("later.action", OutcomeOK, Detail{}),
	} {
		if got := describe(r); got != want {
			t.Errorf("%s %s:\n got %q\nwant %q", r.Action, r.Outcome, got, want)
		}
	}

	// Every action and every reason has words, in sentence case, and none of
	// them is the action string or a word the product does not use.
	for action, w := range wordings {
		for _, outcome := range []string{OutcomeOK, OutcomeRefused, OutcomeError} {
			got := describe(row(action, outcome, Detail{Name: "X"}))

			if got == "" || got == "." || strings.HasPrefix(got, ".") || !strings.HasSuffix(got, ".") {
				t.Errorf("%s %s reads %q", action, outcome, got)
			}

			if first := got[:1]; first != strings.ToUpper(first) {
				t.Errorf("%s %s does not start with a capital: %q", action, outcome, got)
			}

			if strings.Contains(got, action) && strings.ContainsAny(action, "._") {
				t.Errorf("%s %s shows the action string: %q", action, outcome, got)
			}

			for _, word := range []string{"calm", "Calm", "super intelligence", "Super Intelligence"} {
				if strings.Contains(got, word) {
					t.Errorf("%s %s uses %q: %q", action, outcome, word, got)
				}
			}
		}

		if w.bare == "" && w.tried == "" {
			t.Errorf("%s has no words", action)
		}
	}

	for _, reason := range []string{
		ReasonPlanLimit, ReasonForbidden, ReasonNotFound, ReasonRateLimit, ReasonCSRF, ReasonNotMember, ReasonSeat,
		ReasonLinkInvalid, ReasonCrossSite, ReasonGoogle,
	} {
		if reasonWords[reason] == "" {
			t.Errorf("reason %q has no words", reason)
		}
	}

	// Who.
	for want, r := range map[string]store.AuditRow{
		"OpenSI Health":    {},
		"Ada Lovelace":     {ActorUserID: 4, ActorName: "Ada Lovelace", ActorEmail: "ada@example.com"},
		"a***@example.com": {ActorUserID: 4, ActorEmail: "ada@example.com"},
		"A former member":  {ActorUserID: 4},
	} {
		if got := who(r); got != want {
			t.Errorf("who(%+v) = %q, want %q", r, got, want)
		}
	}

	// The viewer's own actions are theirs, not a masked address; another
	// member's stay masked.
	mine := store.AuditRow{ActorUserID: 4, ActorEmail: "ada@example.com"}
	if got := whoFor(mine, 4); got != "You" {
		t.Errorf("the viewer's own action reads %q, want You", got)
	}

	if got := whoFor(mine, 5); got != "a***@example.com" {
		t.Errorf("another member's action reads %q, want the masked address", got)
	}
}

// A path is kept as its route: the parts a visitor chose are not.
func TestRouteOfKeepsNoSubmittedValue(t *testing.T) {
	for path, want := range map[string]string{
		"/app/keys":                      "/app/keys",
		"/app/keys/41/revoke":            "/app/keys/{id}/revoke",
		"/app/alerts/7/delete":           "/app/alerts/{id}/delete",
		"/app/team/switch":               "/app/team/switch",
		"/signout":                       "/signout",
		"/app/keys/opensi_secret/revoke": "/app/keys/{id}/revoke",
		"/app/keys/../../etc/passwd":     "/app/keys/{id}/{id}/{id}/{id}",
		"":                               "",
		"/":                              "",
		"/a/b/c/d/e/f/g/h/i/j":           "/{id}/{id}/{id}/{id}/{id}/{id}",
	} {
		if got := routeOf(path); got != want {
			t.Errorf("routeOf(%q) = %q, want %q", path, got, want)
		}
	}
}

// Google sign-in: a completed one is a sign-in row, a refused one a refusal.
func TestAuditGoogleSignIn(t *testing.T) {
	r := newAuditRig(t, 365)
	r.h.Auth.googleID, r.h.Auth.googleSecret = "client-id", "client-secret"

	ex := exchange("", nil)
	ex.Query.Set("code", "c")
	ex.Query.Set("state", "does-not-match")
	ex.Header.Set("Cookie", oauthCookie+"=state.verifier")

	if _, err := r.req(r.h.GoogleCallback, ex, ""); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("a callback with the wrong state: %v", err)
	}

	rows := r.audit.all()
	if len(rows) != 1 || !reflect.DeepEqual(rowOf(rows[0]), wantRow{0, 0, ActSigninRefused, "", "", "refused", Detail{Reason: ReasonGoogle}}) {
		t.Fatalf("rows = %+v", rows)
	}
}
