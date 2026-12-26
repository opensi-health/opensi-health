package account

import (
	"context"
	"errors"
	stdhtml "html"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/store"
)

// teamsRig is a handler rig with the people the team tests need.
type teamsRig struct {
	*handlerRig
	ctx context.Context
}

func newTeamsRig(t *testing.T) *teamsRig {
	t.Helper()

	return &teamsRig{handlerRig: newHandlerRig(t, "https://health.example"), ctx: context.Background()}
}

// plan sets a team's plan the way a billing webhook does.
func (r *teamsRig) plan(teamID uint64, p Plan) {
	r.t.Helper()

	if err := r.repo.SetTeamPlan(r.ctx, teamID, string(p)); err != nil {
		r.t.Fatal(err)
	}
}

// invite makes the owner invite an address, a moment after whatever happened
// before, so that the order people joined in is unambiguous.
func (r *teamsRig) invite(owner *Session, email string) {
	r.t.Helper()
	r.clk.add(time.Minute)

	fresh, err := r.h.Auth.Lookup(r.ctx, r.cookieOf(owner))
	if err != nil {
		r.t.Fatalf("the owner's session: %v", err)
	}

	if _, err := r.h.invite(r.ctx, fresh, email); err != nil {
		r.t.Fatalf("invite %s: %v", email, err)
	}
}

// cookies remembers the cookie of each session signIn made.
var cookies = map[string]string{}

func (r *teamsRig) signIn(email string) (string, *Session) {
	r.t.Helper()

	cookie, s := r.handlerRig.signIn(email)
	cookies[s.id] = cookie

	return cookie, s
}

func (r *teamsRig) cookieOf(s *Session) string { return cookies[s.id] }

// look reads the session again, as the next request would.
func (r *teamsRig) look(cookie string) *Session {
	r.t.Helper()

	s, err := r.h.Auth.Lookup(r.ctx, cookie)
	if err != nil {
		r.t.Fatalf("Lookup: %v", err)
	}

	return s
}

// switchTo posts the switcher form with the session's current token.
func (r *teamsRig) switchTo(cookie string, teamID uint64) (any, error) {
	r.t.Helper()

	return r.req(r.h.TeamSwitch, exchange(cookie, url.Values{"csrf": {r.look(cookie).CSRF}, "team": {uintString(teamID)}}), "")
}

func (r *teamsRig) mustSwitch(cookie string, teamID uint64) *Session {
	r.t.Helper()

	out, err := r.switchTo(cookie, teamID)
	if err != nil || location(r.t, out) != "/app?msg=switched" {
		r.t.Fatalf("switching to team %d: %v, %v", teamID, out, err)
	}

	return r.look(cookie)
}

// dashboard is every page of the dashboard, joined.
func (r *teamsRig) dashboard(cookie string) string {
	r.t.Helper()

	var b strings.Builder

	for _, p := range []string{"/app", "/app/alerts", "/app/channels", "/app/checks", "/app/keys", "/app/billing", "/app/settings?tab=team"} {
		path, query, _ := strings.Cut(p, "?")
		ex := exchange(cookie, nil)
		ex.Path = path
		ex.Query, _ = url.ParseQuery(query)

		out, err := r.req(r.h.Dashboard, ex, "")
		if err != nil {
			r.t.Fatalf("dashboard %s: %v", p, err)
		}

		b.WriteString(stdhtml.UnescapeString(html(r.t, out)))
	}

	return b.String()
}

// section cuts one <section id="..."> out of a page.
func section(page, id string) string {
	_, rest, ok := strings.Cut(page, `<section class="pane" id="`+id+`"`)
	if !ok {
		_, rest, ok = strings.Cut(page, `<section class="pane ops" id="`+id+`"`)
	}

	if !ok {
		return ""
	}

	body, _, _ := strings.Cut(rest, "</section>")

	return body
}

// ---- the seat rule ----

// A plan has SeatLimit seats, counted from the owner: seat N is in, N+1 and
// N+2 are out, and the owner is never out.
func TestSeatActiveBoundaries(t *testing.T) {
	for _, tc := range []struct {
		plan  Plan
		limit int
	}{{Free, 1}, {Pro, 1}, {Team, 10}, {Plan("typo"), 1}} {
		if got := SeatLimit(tc.plan); got != tc.limit {
			t.Fatalf("SeatLimit(%s) = %d, want %d", tc.plan, got, tc.limit)
		}

		for pos, want := range map[int]bool{1: true, tc.limit: true, tc.limit + 1: false, tc.limit + 2: false} {
			if got := SeatActive(tc.plan, store.RoleMember, pos); got != want {
				t.Errorf("%s: a member in seat %d of %d: active = %v, want %v", tc.plan, pos, tc.limit, got, want)
			}
		}

		// The owner holds the first seat whatever the row says.
		for _, pos := range []int{1, tc.limit + 1, 99} {
			if !SeatActive(tc.plan, store.RoleOwner, pos) {
				t.Errorf("%s: the owner in seat %d is over the limit", tc.plan, pos)
			}
		}
	}

	if SeatLimit(Enterprise) != Unlimited || !SeatActive(Enterprise, store.RoleMember, 100_000) {
		t.Error("Enterprise has a seat limit")
	}

	// A plan that included no seat at all would still leave the owner in.
	old := limits[Free]
	limits[Free] = Limits{Seats: 0}

	t.Cleanup(func() { limits[Free] = old })

	if !SeatActive(Free, store.RoleOwner, 1) || SeatActive(Free, store.RoleMember, 1) {
		t.Error("with zero seats: want the owner in and every member out")
	}
}

// The fake's seat order is the store's: the owner first, then by the time
// each member joined, then by user ID.
func TestSeatOrder(t *testing.T) {
	f := newFakeRepo()
	t0 := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	for id, email := range map[uint64]string{1: "owner@x", 2: "early@x", 3: "tie-low@x", 4: "tie-high@x", 5: "late@x"} {
		f.users[id] = store.User{ID: id, Email: email}
	}

	f.teams[10] = store.Team{ID: 10, Name: "t", OwnerID: 1, Plan: "team"}
	// Stored out of order on purpose; the owner's row is the newest.
	f.members = []fakeMember{
		{10, 5, store.RoleMember, t0.Add(3 * time.Hour)},
		{10, 4, store.RoleMember, t0.Add(2 * time.Hour)},
		{10, 1, store.RoleOwner, t0.Add(9 * time.Hour)},
		{10, 3, store.RoleMember, t0.Add(2 * time.Hour)},
		{10, 2, store.RoleMember, t0.Add(time.Hour)},
		{11, 2, store.RoleOwner, t0}, // another team does not count
	}

	list, _ := f.Members(context.Background(), 10)

	var got []string
	for _, m := range list {
		got = append(got, m.Email)
	}

	if want := "owner@x early@x tie-low@x tie-high@x late@x"; strings.Join(got, " ") != want {
		t.Fatalf("seat order = %v, want %s", got, want)
	}

	for i, m := range list {
		if m.Seat != i+1 {
			t.Errorf("%s holds seat %d, want %d", m.Email, m.Seat, i+1)
		}
	}
}

// ---- the sign-in default ----

func TestDefaultTeamRule(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	own := store.Membership{TeamID: 5, Plan: "free", Role: store.RoleOwner, JoinedAt: t0.Add(48 * time.Hour), Seat: 1}
	invitedEarly := store.Membership{TeamID: 9, Plan: "team", Role: store.RoleMember, JoinedAt: t0, Seat: 2}
	invitedLate := store.Membership{TeamID: 3, Plan: "team", Role: store.RoleMember, JoinedAt: t0.Add(72 * time.Hour), Seat: 4}
	invitedTie := store.Membership{TeamID: 7, Plan: "team", Role: store.RoleMember, JoinedAt: t0, Seat: 3}
	overLimit := store.Membership{TeamID: 2, Plan: "free", Role: store.RoleMember, JoinedAt: t0.Add(-time.Hour), Seat: 2}

	for name, tc := range map[string]struct {
		ms   []store.Membership
		want uint64
		ok   bool
	}{
		"no team at all":                              {nil, 0, false},
		"own team only":                               {[]store.Membership{own}, 5, true},
		"invited only":                                {[]store.Membership{invitedLate}, 3, true},
		"own team, invited before it existed":         {[]store.Membership{own, invitedEarly}, 5, true},
		"own team, invited afterwards":                {[]store.Membership{own, invitedLate}, 5, true},
		"invited to two: the first one joined":        {[]store.Membership{invitedLate, invitedEarly}, 9, true},
		"invited to two at once: the lower team ID":   {[]store.Membership{invitedEarly, invitedTie}, 7, true},
		"invited only, the first one over its limit":  {[]store.Membership{overLimit, invitedLate}, 3, true},
		"invited only, every seat over its limit":     {[]store.Membership{overLimit}, 0, false},
		"own team wins over an older over-limit seat": {[]store.Membership{overLimit, own, invitedEarly}, 5, true},
	} {
		// The rule does not depend on the order the rows arrive in.
		for range 5 {
			ms := append([]store.Membership(nil), tc.ms...)
			rand.Shuffle(len(ms), func(i, j int) { ms[i], ms[j] = ms[j], ms[i] })

			if got, ok := defaultTeam(ms); got != tc.want || ok != tc.ok {
				t.Errorf("%s: defaultTeam = %d, %v; want %d, %v", name, got, ok, tc.want, tc.ok)
			}
		}
	}
}

// An invitation never takes an existing customer away from their own team:
// they keep landing in it, and nothing new is created for them.
func TestSignInLandsInTheOwnTeamAfterAnInvitation(t *testing.T) {
	r := newTeamsRig(t)

	_, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)

	_, carolBefore := r.signIn("carol@example.com")
	r.invite(ada, "carol@example.com")

	teams := len(r.repo.teams)

	_, carol := r.signIn("carol@example.com")
	if carol.TeamID != carolBefore.TeamID || !carol.Owner() || carol.TeamName != "carol's team" || carol.Plan != Free {
		t.Fatalf("carol after the invitation = %+v, want her own team", carol)
	}

	if carol.LostSeat != "" || len(r.repo.teams) != teams {
		t.Fatalf("signing in made %d teams (lost seat %q)", len(r.repo.teams)-teams, carol.LostSeat)
	}

	// Someone invited before they ever signed in has no team of their own:
	// they land in the team they were invited to, and none is created.
	r.invite(ada, "bob@example.com")

	_, bob := r.signIn("bob@example.com")
	if bob.TeamID != ada.TeamID || bob.Role != store.RoleMember || len(r.repo.teams) != teams {
		t.Fatalf("bob = %+v (%d teams)", bob, len(r.repo.teams))
	}

	// A second invitation does not move him: the first team he joined stays
	// where he lands.
	_, dan := r.signIn("dan@example.com")
	r.plan(dan.TeamID, Team)
	r.invite(dan, "bob@example.com")

	if _, again := r.signIn("bob@example.com"); again.TeamID != ada.TeamID {
		t.Fatalf("bob after a second invitation lands in team %d, want %d", again.TeamID, ada.TeamID)
	}
}

// A person whose only seat is beyond the plan when they first sign in gets a
// team of their own, as on any first sign-in.
func TestSignInWithOnlyAnOverLimitSeat(t *testing.T) {
	r := newTeamsRig(t)

	_, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)
	r.invite(ada, "bob@example.com")
	r.plan(ada.TeamID, Free)

	_, bob := r.signIn("bob@example.com")
	if bob.TeamID == ada.TeamID || !bob.Owner() || bob.TeamName != "bob's team" {
		t.Fatalf("bob = %+v, want a team of his own", bob)
	}

	// And only one: signing in again reuses it.
	teams := len(r.repo.teams)
	if _, again := r.signIn("bob@example.com"); again.TeamID != bob.TeamID || len(r.repo.teams) != teams {
		t.Fatalf("second sign-in: team %d, %d teams", again.TeamID, len(r.repo.teams))
	}
}

// ---- the switcher ----

func TestSwitcherIsHiddenWithOneTeam(t *testing.T) {
	r := newTeamsRig(t)
	cookie, _ := r.signIn("ada@example.com")

	page := r.dashboard(cookie)
	if strings.Contains(page, `id="teams"`) || strings.Contains(page, "/app/team/switch") || strings.Contains(page, "Your teams") {
		t.Fatal("a person with one team is shown a team switcher")
	}
}

func TestSwitcherListsEveryTeam(t *testing.T) {
	r := newTeamsRig(t)

	_, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)

	cookie, carol := r.signIn("carol@example.com")
	r.invite(ada, "carol@example.com")

	teams := section(r.dashboard(cookie), "teams")
	if teams == "" {
		t.Fatal("no switcher for a person with two teams")
	}

	for _, want := range []string{
		"Your teams", "You are acting in <strong>carol's team</strong>", "carol's team", "ada's team",
		"owner", "member", "Free", "Team", "Current",
		`<input type="hidden" name="team" value="` + uintString(ada.TeamID) + `">`,
		`Switch to ada's team`, `<input type="hidden" name="csrf" value="` + r.look(cookie).CSRF + `">`,
	} {
		if !strings.Contains(teams, want) {
			t.Errorf("the switcher does not show %q:\n%s", want, teams)
		}
	}

	// One form, for the other team; none for the team she is already in.
	if n := strings.Count(teams, `action="/app/team/switch"`); n != 1 {
		t.Errorf("%d switch forms, want 1", n)
	}

	if strings.Contains(teams, `name="team" value="`+uintString(carol.TeamID)+`"`) {
		t.Error("the switcher offers a switch to the current team")
	}
}

func TestSwitchChangesOnlyThisSession(t *testing.T) {
	r := newTeamsRig(t)

	_, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)

	cookie, carol := r.signIn("carol@example.com")
	other, _ := r.signIn("carol@example.com") // her phone
	r.invite(ada, "carol@example.com")

	otherBefore := *r.look(other)

	s := r.mustSwitch(cookie, ada.TeamID)
	if s.TeamID != ada.TeamID || s.Role != store.RoleMember || s.Owner() || s.Plan != Team || s.TeamName != "ada's team" || s.UserID != carol.UserID {
		t.Fatalf("after the switch: %+v", s)
	}

	if s.CSRF == carol.CSRF || s.CSRF == "" {
		t.Fatal("the switch kept the CSRF token: a form of the old team's page could be submitted into the new one")
	}

	if got := *r.look(other); got.TeamID != carol.TeamID || got.CSRF != otherBefore.CSRF {
		t.Fatalf("her other session moved too: %+v", got)
	}

	ex := exchange(cookie, nil)
	ex.Query = url.Values{"msg": {"switched"}}

	if out, err := r.req(r.h.Dashboard, ex, ""); err != nil || !strings.Contains(html(t, out), "Team switched.") {
		t.Fatalf("no notice after a switch: %v", err)
	}

	// And back.
	if back := r.mustSwitch(cookie, carol.TeamID); back.TeamID != carol.TeamID || !back.Owner() || back.Plan != Free {
		t.Fatalf("after switching back: %+v", back)
	}

	// A new session still starts in her own team.
	if _, fresh := r.signIn("carol@example.com"); fresh.TeamID != carol.TeamID {
		t.Fatalf("a new session starts in team %d", fresh.TeamID)
	}
}

func TestSwitchRefusals(t *testing.T) {
	r := newTeamsRig(t)

	_, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)

	_, eve := r.signIn("eve@example.com") // a team carol has nothing to do with

	cookie, carol := r.signIn("carol@example.com")
	r.invite(ada, "carol@example.com")

	post := func(form url.Values) (any, error) {
		return r.req(r.h.TeamSwitch, exchange(cookie, form), "")
	}

	stays := func(what string) {
		t.Helper()

		if s := r.look(cookie); s.TeamID != carol.TeamID || s.CSRF != carol.CSRF {
			t.Fatalf("%s: the session moved to team %d (token changed: %v)", what, s.TeamID, s.CSRF != carol.CSRF)
		}

		if r.repo.switches != 0 {
			t.Fatalf("%s: a session was moved", what)
		}
	}

	// Nobody signed in.
	for _, c := range []string{"", "forged-cookie"} {
		out, err := r.req(r.h.TeamSwitch, exchange(c, url.Values{"team": {uintString(ada.TeamID)}}), "")
		if err != nil || location(t, out) != "/signin" {
			t.Fatalf("cookie %q: %v, %v; want a redirect to /signin", c, out, err)
		}
	}

	// The token: missing, wrong, another of her own sessions', another person's.
	phone, _ := r.signIn("carol@example.com")

	for name, token := range map[string]string{
		"missing": "", "wrong": "wrong", "longer": carol.CSRF + "0",
		"another session of hers": r.look(phone).CSRF, "another person's": eve.CSRF,
	} {
		out, err := post(url.Values{"csrf": {token}, "team": {uintString(ada.TeamID)}})
		if statusOf(err) != http.StatusForbidden || !strings.Contains(html(t, out), "That form has expired") {
			t.Errorf("csrf %s: %v, want the expired-form page with 403", name, err)
		}

		stays("csrf " + name)
	}

	// A team she is not in, a team that does not exist, and things that are
	// not a team ID all get the same answer: no way to tell which teams exist.
	var pages []string

	for _, id := range []string{uintString(eve.TeamID), "999999", "0", "", "-1", "ada", uintString(ada.TeamID) + " OR 1=1", "18446744073709551616"} {
		out, err := post(url.Values{"csrf": {carol.CSRF}, "team": {id}})
		if statusOf(err) != http.StatusForbidden {
			t.Errorf("team %q: %v, want 403", id, err)
		}

		page := stdhtml.UnescapeString(html(t, out))
		if !strings.Contains(page, "You are not a member of that team.") || !strings.Contains(page, `You are still acting in "carol's team".`) ||
			!strings.Contains(page, "Team not available") {
			t.Errorf("team %q: the refusal page says:\n%s", id, page)
		}

		pages = append(pages, page)

		stays("team " + id)
	}

	for _, p := range pages[1:] {
		if p != pages[0] {
			t.Fatal("the refusal differs between a team that exists and one that does not")
		}
	}

	// Removed from the team: the seat row is gone, and so is the way in.
	for i, m := range r.repo.members {
		if m.team == ada.TeamID && m.user == carol.UserID {
			r.repo.members = append(r.repo.members[:i:i], r.repo.members[i+1:]...)
		}
	}

	out, err := post(url.Values{"csrf": {carol.CSRF}, "team": {uintString(ada.TeamID)}})
	if statusOf(err) != http.StatusForbidden || !strings.Contains(html(t, out), "You are not a member of that team.") {
		t.Fatalf("switching into a team she was removed from: %v", err)
	}

	stays("removed member")
}

// racyRepo removes the seat row between the membership check and the update,
// which is the window the statement itself has to close.
type racyRepo struct {
	Repo
	gone func()
}

func (r racyRepo) SwitchSessionTeam(ctx context.Context, id string, teamID uint64, csrf string, now time.Time) (bool, error) {
	r.gone()

	return r.Repo.SwitchSessionTeam(ctx, id, teamID, csrf, now)
}

func TestSwitchWhenTheSeatGoesMidRequest(t *testing.T) {
	r := newTeamsRig(t)

	_, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)

	cookie, carol := r.signIn("carol@example.com")
	r.invite(ada, "carol@example.com")

	r.h.Auth = NewAuth(racyRepo{r.repo, func() {
		r.repo.mu.Lock()
		defer r.repo.mu.Unlock()

		for i, m := range r.repo.members {
			if m.team == ada.TeamID && m.user == carol.UserID {
				r.repo.members = append(r.repo.members[:i:i], r.repo.members[i+1:]...)
			}
		}
	}}, r.mail, "https://health.example", "", "", r.clk.now, nil)

	out, err := r.switchTo(cookie, ada.TeamID)
	if statusOf(err) != http.StatusForbidden || !strings.Contains(html(t, out), "You are not a member of that team.") {
		t.Fatalf("the membership check and the update disagreed: %v", err)
	}

	if s := r.look(cookie); s.TeamID != carol.TeamID {
		t.Fatalf("the session moved to team %d", s.TeamID)
	}
}

func TestSwitchPassesStorageErrorsOn(t *testing.T) {
	for _, fail := range []string{"Memberships", "SwitchSessionTeam"} {
		r := newTeamsRig(t)

		_, ada := r.signIn("ada@example.com")
		r.plan(ada.TeamID, Team)

		cookie, carol := r.signIn("carol@example.com")
		r.invite(ada, "carol@example.com")

		r.h.d.Logger = &captureLog{}
		r.h.Auth = NewAuth(brokenAuth{r.repo, fail}, r.mail, "https://health.example", "", "", r.clk.now, nil)

		if err := r.h.Auth.SwitchTeam(r.ctx, r.look(cookie), ada.TeamID); !errors.Is(err, errDown) {
			t.Fatalf("%s fails: SwitchTeam = %v", fail, err)
		}

		out, err := r.switchTo(cookie, ada.TeamID)
		if statusOf(err) != http.StatusInternalServerError {
			t.Fatalf("%s fails: %v, want 500", fail, err)
		}

		if page := html(t, out); strings.Contains(page, errDown.Error()) || !strings.Contains(page, "Something went wrong on our side") {
			t.Fatalf("%s fails: the page shows the internal error", fail)
		}

		if s := r.look(cookie); s.TeamID != carol.TeamID {
			t.Fatalf("%s fails: the session moved", fail)
		}

		// The list on the dashboard fails soft: the page still renders.
		if fail == "Memberships" {
			out, err := r.req(r.h.Dashboard, exchange(cookie, nil), "")
			if statusOf(err) != http.StatusInternalServerError || !strings.Contains(html(t, out), "Overview") {
				t.Fatalf("dashboard when the team list cannot be read: %v", err)
			}
		}
	}
}

// Everything on the dashboard that belongs to a team follows the session's
// current team: what is listed, and where a new row goes.
func TestTeamScopedDataFollowsTheSwitch(t *testing.T) {
	r := newTeamsRig(t)

	var slaTeams []uint64

	r.h.d.SLA = func(_ context.Context, s *Session) []SLARow {
		slaTeams = append(slaTeams, s.TeamID)

		return []SLARow{{Service: "sla-of-" + s.TeamName, Window: "30 days", Uptime: "99.9%"}}
	}

	adaCookie, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)

	cookie, carol := r.signIn("carol@example.com")
	r.plan(carol.TeamID, Pro)
	r.invite(ada, "carol@example.com")
	r.invite(ada, "dave@example.com")

	// Rows of each team, made through the pages by its owner.
	seed := func(c, tag string) {
		t.Helper()

		post := func(h gofr.Handler, form url.Values) {
			t.Helper()

			form.Set("csrf", r.look(c).CSRF)

			if _, err := r.req(h, exchange(c, form), ""); err != nil {
				t.Fatalf("%s: %v", tag, err)
			}
		}

		post(r.h.KeyAdd, url.Values{"name": {tag + "-key"}})
		post(r.h.ProbeAdd, url.Values{"name": {tag + "-probe"}, "kind": {"http"}, "base_url": {"https://api.example.com/" + tag}})
		post(r.h.AlertAdd, url.Values{"service": {"openai"}, "min_severity": {"major-outage"}})
		post(r.h.ChannelAdd, url.Values{"kind": {"webhook"}, "url": {"https://hooks.example.com/in/" + tag + "HOOK"}})
	}

	seed(adaCookie, "ada")
	seed(cookie, "carol")

	r.repo.subs[ada.TeamID] = store.Subscription{TeamID: ada.TeamID, Provider: "stripe", Status: "past_due", Plan: "team"}

	count := func(teamID uint64) (keys, probes, rules, chans int) {
		for _, k := range r.repo.keys {
			if k.team == teamID {
				keys++
			}
		}

		for _, p := range r.repo.targets {
			if p.TeamID == teamID {
				probes++
			}
		}

		for _, x := range r.alerts.rules {
			if x.TeamID == teamID {
				rules++
			}
		}

		for _, x := range r.alerts.channels {
			if x.TeamID == teamID {
				chans++
			}
		}

		return
	}

	// In her own team: her rows, her plan, her billing; nothing of Ada's.
	own := r.dashboard(cookie)

	// Team is not offered, so her Pro team is offered no upgrade.
	for _, want := range []string{"carol-key", "carol-probe", "Pro plan", "Your plan includes 1 seat.", "You are on the Pro plan."} {
		if !strings.Contains(own, want) {
			t.Errorf("her own dashboard does not show %q", want)
		}
	}

	for _, leak := range []string{"ada-key", "ada-probe", "dave@example.com", "past_due", "Payment failed", "sla-of-", "plan=team"} {
		if strings.Contains(own, leak) {
			t.Errorf("her own dashboard shows %q of Ada's team", leak)
		}
	}

	// Switched: Ada's rows, Ada's plan, seats, members, SLA and billing, and
	// a member's powers; nothing of her own.
	s := r.mustSwitch(cookie, ada.TeamID)
	page := r.dashboard(cookie)

	for _, want := range []string{
		"ada-key", "ada-probe", "Team plan", "Your plan includes 10 seats.", "You are on the Team plan.",
		"ada@example.com", "dave@example.com", "Payment failed", "sla-of-ada's team", "Only the team owner can invite people.",
		"Only the team owner can change the plan.", "You are acting in <strong>ada's team</strong>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("after the switch the dashboard does not show %q", want)
		}
	}

	for _, leak := range []string{"carol-key", "carol-probe", "/app/billing/checkout", `action="/app/team/invite"`, "You are on the Pro plan."} {
		if strings.Contains(page, leak) {
			t.Errorf("after the switch the dashboard still shows %q", leak)
		}
	}

	if len(slaTeams) == 0 || slaTeams[len(slaTeams)-1] != ada.TeamID {
		t.Errorf("SLA reports were asked for teams %v, want Ada's last", slaTeams)
	}

	// What she creates now belongs to Ada's team.
	k0, p0, r0, c0 := count(carol.TeamID)
	seed(cookie, "carol-in-ada")

	if k, p, ru, ch := count(carol.TeamID); k != k0 || p != p0 || ru != r0 || ch != c0 {
		t.Fatalf("rows created after the switch landed in her own team: %d keys, %d probes, %d rules, %d channels", k-k0, p-p0, ru-r0, ch-c0)
	}

	if k, p, ru, ch := count(ada.TeamID); k != 2 || p != 2 || ru != 2 || ch != 3 {
		t.Fatalf("Ada's team has %d keys, %d probes, %d rules, %d channels; want 2, 2, 2, 3", k, p, ru, ch)
	}

	// A member's limits apply: she cannot invite into Ada's team or pay for it.
	if _, err := r.req(r.h.TeamInvite, exchange(cookie, url.Values{"csrf": {s.CSRF}, "email": {"mallory@example.com"}}), ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a member invited someone after switching: %v", err)
	}

	ex := exchange(cookie, nil)
	ex.Query = url.Values{"plan": {"pro"}, "provider": {Stripe}}

	if _, err := r.req(r.h.Checkout, ex, ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a member started a checkout after switching: %v", err)
	}

	// Her own team's rows are addressed by ID from Ada's team: not found.
	var ownKey uint64

	for id, k := range r.repo.keys {
		if k.team == carol.TeamID {
			ownKey = id
		}
	}

	if _, err := r.req(r.h.KeyRevoke, exchange(cookie, url.Values{"csrf": {s.CSRF}}), uintString(ownKey)); statusOf(err) != http.StatusNotFound {
		t.Fatalf("revoking a key of the team she is not acting in: %v, want 404", err)
	}

	// Back in her own team, she is the owner again and creates there.
	back := r.mustSwitch(cookie, carol.TeamID)
	seed(cookie, "carol-again")

	if k, _, _, _ := count(carol.TeamID); k != k0+1 || !back.Owner() {
		t.Fatalf("back in her own team: %d keys (want %d), owner %v", k, k0+1, back.Owner())
	}

	if _, err := r.req(r.h.KeyRevoke, exchange(cookie, url.Values{"csrf": {back.CSRF}}), uintString(ownKey)); err != nil {
		t.Fatalf("revoking her own key in her own team: %v", err)
	}
}

// A form of the page shown before a switch carries the old token, so it
// cannot create something in the team the session has moved to.
func TestAFormFromBeforeTheSwitchIsRefused(t *testing.T) {
	r := newTeamsRig(t)

	_, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)

	cookie, carol := r.signIn("carol@example.com")
	r.plan(carol.TeamID, Pro)
	r.invite(ada, "carol@example.com")

	stale := carol.CSRF
	r.mustSwitch(cookie, ada.TeamID)

	out, err := r.req(r.h.KeyAdd, exchange(cookie, url.Values{"csrf": {stale}, "name": {"meant-for-her-own-team"}}), "")
	if statusOf(err) != http.StatusForbidden || !strings.Contains(html(t, out), "That form has expired") || len(r.repo.keys) != 0 {
		t.Fatalf("a form from before the switch: %v, %d keys", err, len(r.repo.keys))
	}
}

// ---- seats after a downgrade ----

// downgradeRig is Ada's team with three members, in the order they joined:
// bob (never signed in before), carol (a customer with her own team), dave.
type downgradeRig struct {
	*teamsRig
	ada, carol                         *Session
	adaCookie, carolCookie, daveCookie string
}

func newDowngradeRig(t *testing.T) *downgradeRig {
	t.Helper()

	r := &downgradeRig{teamsRig: newTeamsRig(t)}

	r.adaCookie, r.ada = r.signIn("ada@example.com")
	r.plan(r.ada.TeamID, Team)

	r.carolCookie, r.carol = r.signIn("carol@example.com")

	r.invite(r.ada, "bob@example.com")
	r.invite(r.ada, "carol@example.com")
	r.invite(r.ada, "dave@example.com")

	r.daveCookie, _ = r.signIn("dave@example.com")

	return r
}

func TestOverLimitSeatsAreCountedFromTheOwner(t *testing.T) {
	r := newDowngradeRig(t)

	// A plan with two seats: the owner and bob are in; carol (third) and
	// dave (fourth) are over.
	old := limits[Free]
	limits[Free] = Limits{Seats: 2, MaxAlertServices: 3, Channels: []string{ChannelEmail}}

	t.Cleanup(func() { limits[Free] = old })

	r.mustSwitch(r.carolCookie, r.ada.TeamID)
	bobCookie, bob := r.signIn("bob@example.com")
	rows := len(r.repo.members)

	r.plan(r.ada.TeamID, Free)

	if s := r.look(r.adaCookie); s.TeamID != r.ada.TeamID || !s.Owner() || s.LostSeat != "" {
		t.Fatalf("the owner after the downgrade: %+v", s)
	}

	if s := r.look(bobCookie); s.TeamID != r.ada.TeamID || s.LostSeat != "" || s.Seat != 2 {
		t.Fatalf("bob, in seat 2 of 2: %+v", s)
	}

	if s := r.look(r.carolCookie); s.TeamID != r.carol.TeamID || s.LostSeat != "ada's team" {
		t.Fatalf("carol, in seat 3 of 2: %+v", s)
	}

	if s := r.look(r.daveCookie); s.TeamID == r.ada.TeamID || s.LostSeat != "ada's team" || !s.Owner() {
		t.Fatalf("dave, in seat 4 of 2: %+v", s)
	}

	// Nothing was deleted; dave's new personal team is the one new row.
	if len(r.repo.members) != rows+1 {
		t.Fatalf("membership rows: %d, want %d", len(r.repo.members), rows+1)
	}

	if n, _ := r.repo.CountMembers(r.ctx, r.ada.TeamID); n != 4 {
		t.Fatalf("Ada's team has %d members after the downgrade, want 4", n)
	}

	// The owner sees who is over the limit, and why.
	team := section(r.dashboard(r.adaCookie), "team")

	for _, want := range []string{
		"Your plan includes 2 seats.", "2 members are over the seat limit and cannot act in this team.",
		"The Free plan includes 2 seats: the owner first, then members in the order they joined.",
		"Nothing was removed; they get access back when the plan includes their seat.",
	} {
		if !strings.Contains(team, want) {
			t.Errorf("the owner's Team section does not say %q:\n%s", want, team)
		}
	}

	rowsOf := strings.Split(team, "<tr>")

	for email, over := range map[string]bool{"ada@example.com": false, "bob@example.com": false, "carol@example.com": true, "dave@example.com": true} {
		found := false

		for _, row := range rowsOf {
			if strings.Contains(row, email) {
				found = true

				if got := strings.Contains(row, "over the seat limit"); got != over {
					t.Errorf("%s is marked over the limit: %v, want %v", email, got, over)
				}
			}
		}

		if !found {
			t.Errorf("%s is not in the member list", email)
		}
	}

	// The invite form keeps refusing at the limit.
	if _, err := r.h.invite(r.ctx, r.look(r.adaCookie), "erin@example.com"); statusOf(err) != http.StatusForbidden {
		t.Fatalf("an invitation into a team over its limit: %v", err)
	}

	// One seat: bob is out too. With one member over, the sentence is singular.
	limits[Free] = old

	if s := r.look(bobCookie); s.TeamID == r.ada.TeamID || s.UserID != bob.UserID || s.TeamName != "bob's team" || !s.Owner() {
		t.Fatalf("bob, in seat 2 of 1: %+v", s)
	}

	r.plan(r.ada.TeamID, Team)

	if strings.Contains(section(r.dashboard(r.adaCookie), "team"), "over the seat limit") {
		t.Fatal("on Team, with 4 of 10 seats used, somebody is over the limit")
	}

	limits[Team] = Limits{Seats: 3, MaxAlertServices: Unlimited, Channels: []string{ChannelEmail}}

	t.Cleanup(func() { limits[Team] = teamLimits })

	if team := section(r.dashboard(r.adaCookie), "team"); !strings.Contains(team, "1 member is over the seat limit and cannot act in this team.") {
		t.Fatalf("with one member over:\n%s", team)
	}
}

// teamLimits is the Team plan as shipped, to put back after a test changed it.
var teamLimits = limits[Team]

// The plan drops while a member has the team open: the very next request is
// back in their own team, the switcher says why, and a forced switch is
// refused. An upgrade gives the same seat back.
func TestPlanChangeMidSession(t *testing.T) {
	r := newDowngradeRig(t)

	inAda := r.mustSwitch(r.carolCookie, r.ada.TeamID)
	teams, rows := len(r.repo.teams), len(r.repo.members)

	r.plan(r.ada.TeamID, Free)

	s := r.look(r.carolCookie)
	if s.TeamID != r.carol.TeamID || !s.Owner() || s.Plan != Free || s.TeamName != "carol's team" || s.LostSeat != "ada's team" {
		t.Fatalf("the first request after the downgrade: %+v", s)
	}

	if s.CSRF == inAda.CSRF {
		t.Fatal("the fallback kept the CSRF token of the page that showed Ada's team")
	}

	if len(r.repo.teams) != teams || len(r.repo.members) != rows {
		t.Fatalf("the fallback created or deleted something: %d teams, %d seats", len(r.repo.teams)-teams, len(r.repo.members)-rows)
	}

	// The move is stored: the request after it is an ordinary one.
	if again := r.look(r.carolCookie); again.LostSeat != "" || again.TeamID != r.carol.TeamID || again.CSRF != s.CSRF {
		t.Fatalf("the second request after the downgrade: %+v", again)
	}

	// The dashboard is her own, and the switcher lists Ada's team as not
	// available, with the reason and no button.
	page := r.dashboard(r.carolCookie)
	teamsSection := section(page, "teams")
	reason := `"ada's team" is on the Free plan, which includes 1 seat. Your seat is beyond that, so you cannot act in this team. ` +
		`Nothing was deleted: your access returns as soon as the plan includes your seat.`

	for _, want := range []string{"You are acting in <strong>carol's team</strong>", "Not available", reason} {
		if !strings.Contains(teamsSection, want) {
			t.Errorf("the switcher does not say %q:\n%s", want, teamsSection)
		}
	}

	if strings.Contains(teamsSection, `action="/app/team/switch"`) || strings.Contains(page, "ada@example.com") {
		t.Error("the switcher still offers Ada's team, or the page shows its members")
	}

	// A forced POST is refused with the same reason.
	out, err := r.switchTo(r.carolCookie, r.ada.TeamID)
	if statusOf(err) != http.StatusForbidden {
		t.Fatalf("a forced switch into a team over its limit: %v", err)
	}

	if refusal := stdhtml.UnescapeString(html(t, out)); !strings.Contains(refusal, reason) || !strings.Contains(refusal, "Team not available") {
		t.Fatalf("the refusal page:\n%s", refusal)
	}

	if got := r.look(r.carolCookie); got.TeamID != r.carol.TeamID {
		t.Fatalf("the forced switch moved the session to team %d", got.TeamID)
	}

	// The same holds on Pro, which has one seat too.
	r.plan(r.ada.TeamID, Pro)

	if _, err := r.switchTo(r.carolCookie, r.ada.TeamID); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a forced switch on Pro: %v", err)
	}

	// The upgrade gives her seat back: the switcher offers the team again and
	// the switch works. Her session does not jump there on its own.
	r.plan(r.ada.TeamID, Team)

	if got := r.look(r.carolCookie); got.TeamID != r.carol.TeamID || got.LostSeat != "" {
		t.Fatalf("after the upgrade her session moved by itself: %+v", got)
	}

	if teamsSection := section(r.dashboard(r.carolCookie), "teams"); strings.Contains(teamsSection, "Not available") ||
		!strings.Contains(teamsSection, `action="/app/team/switch"`) {
		t.Fatalf("after the upgrade the switcher is:\n%s", teamsSection)
	}

	if got := r.mustSwitch(r.carolCookie, r.ada.TeamID); got.TeamID != r.ada.TeamID || got.Seat != 3 {
		t.Fatalf("after the upgrade: %+v", got)
	}
}

// A form submitted from the page of a team whose plan has just dropped does
// nothing: it is not carried out in the team the session fell back to.
func TestAPostFromATeamThatJustDowngraded(t *testing.T) {
	r := newDowngradeRig(t)
	r.plan(r.carol.TeamID, Pro) // her own team could hold a key

	inAda := r.mustSwitch(r.carolCookie, r.ada.TeamID)
	r.plan(r.ada.TeamID, Free)

	out, err := r.req(r.h.KeyAdd, exchange(r.carolCookie, url.Values{"csrf": {inAda.CSRF}, "name": {"for-ada"}}), "")
	if statusOf(err) != http.StatusForbidden || len(r.repo.keys) != 0 {
		t.Fatalf("a POST from the downgraded team's page: %v, %d keys", err, len(r.repo.keys))
	}

	page := stdhtml.UnescapeString(html(t, out))

	for _, want := range []string{
		"You are no longer acting in that team", `"ada's team" is on the Free plan, which includes 1 seat.`,
		`You are now acting in "carol's team". Nothing was changed.`, "Go to Overview",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not say %q:\n%s", want, page)
		}
	}

	// Signing out from that page is held back the same way, and works from
	// the dashboard she is sent to.
	r.plan(r.ada.TeamID, Team)
	inAda = r.mustSwitch(r.carolCookie, r.ada.TeamID)
	r.plan(r.ada.TeamID, Free)

	if _, err := r.req(r.h.Signout, exchange(r.carolCookie, url.Values{"csrf": {inAda.CSRF}}), ""); statusOf(err) != http.StatusForbidden {
		t.Fatalf("sign-out from the downgraded team's page: %v", err)
	}

	if out, err := r.req(r.h.Signout, exchange(r.carolCookie, url.Values{"csrf": {r.look(r.carolCookie).CSRF}}), ""); err != nil || location(t, out) != "/" {
		t.Fatalf("sign-out from her own dashboard: %v, %v", out, err)
	}
}

// Someone with no other team who loses their seat gets a team of their own,
// once, exactly as on a first sign-in.
func TestOverLimitMemberWithNoOtherTeam(t *testing.T) {
	r := newDowngradeRig(t)

	if s := r.look(r.daveCookie); s.TeamID != r.ada.TeamID {
		t.Fatalf("dave before the downgrade: %+v", s)
	}

	teams := len(r.repo.teams)
	r.plan(r.ada.TeamID, Free)

	s := r.look(r.daveCookie)
	if s.TeamID == r.ada.TeamID || !s.Owner() || s.TeamName != "dave's team" || s.Plan != Free || s.LostSeat != "ada's team" {
		t.Fatalf("dave after the downgrade: %+v", s)
	}

	for range 3 {
		r.look(r.daveCookie)
	}

	if _, again := r.signIn("dave@example.com"); again.TeamID != s.TeamID || len(r.repo.teams) != teams+1 {
		t.Fatalf("dave has %d new teams, want 1", len(r.repo.teams)-teams)
	}

	// He now has two teams, so he sees the switcher and the reason.
	if sw := section(r.dashboard(r.daveCookie), "teams"); !strings.Contains(sw, "Not available") || !strings.Contains(sw, "ada's team") {
		t.Fatalf("dave's switcher:\n%s", sw)
	}
}

// API keys belong to the team, not to the member who made them: a key made
// by a member who is now over the limit keeps working.
func TestOverLimitMembersKeysKeepWorking(t *testing.T) {
	r := newDowngradeRig(t)

	inAda := r.mustSwitch(r.carolCookie, r.ada.TeamID)

	out, err := r.req(r.h.KeyAdd, exchange(r.carolCookie, url.Values{"csrf": {inAda.CSRF}, "name": {"ci"}}), "")
	if err != nil {
		t.Fatal(err)
	}

	raw := rawKeyPattern.FindString(html(t, out))
	r.plan(r.ada.TeamID, Pro)

	if s := r.look(r.carolCookie); s.TeamID != r.carol.TeamID {
		t.Fatalf("carol on Pro: %+v", s)
	}

	if team, plan, err := r.h.Keys.Authenticate(r.ctx, raw); err != nil || team != r.ada.TeamID || plan != Pro {
		t.Fatalf("the key after its maker lost the seat: team %d, %s, %v", team, plan, err)
	}
}

func TestSeatFallbackPassesStorageErrorsOn(t *testing.T) {
	for _, fail := range []string{"Memberships", "SwitchSessionTeam", "CreateTeam"} {
		r := newDowngradeRig(t)
		r.plan(r.ada.TeamID, Free)

		broken := NewAuth(brokenAuth{r.repo, fail}, r.mail, "https://health.example", "", "", r.clk.now, nil)

		// dave has no other team, so his fallback reaches every call.
		s, err := broken.Lookup(r.ctx, r.daveCookie)
		if s != nil || !errors.Is(err, errDown) || errors.Is(err, ErrNoSession) {
			t.Fatalf("%s fails: Lookup = %+v, %v", fail, s, err)
		}

		// The stored session did not move, and the next request tries again.
		if row := r.repo.sessions[HashToken(r.daveCookie)]; row.TeamID != r.ada.TeamID {
			t.Fatalf("%s fails: the session moved to %d", fail, row.TeamID)
		}

		if s := r.look(r.daveCookie); s.TeamID == r.ada.TeamID || !s.Owner() {
			t.Fatalf("%s failed once: the next request gives %+v", fail, s)
		}
	}
}

// ---- the invitation mail ----

func TestInvitationMailTellsAnExistingCustomerWhereToFindTheTeam(t *testing.T) {
	r := newTeamsRig(t)

	_, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)

	r.signIn("carol@example.com")
	r.invite(ada, "carol@example.com")

	want := "ada@example.com added you to the team “ada's team” on OpenSI Health. It tells you when a service you depend on has a problem.\n\n" +
		"This does not change the team you already have. To work in “ada's team”, sign in and choose it under “Your teams” on your dashboard:\n" +
		"https://health.example/signin\n\nYou got this email because a team owner added this address. If it was a mistake, ask them to remove you.\n"
	if got := r.mail.last(); got.To != "carol@example.com" || got.Text != want || got.Subject != "You were added to ada's team on OpenSI Health" {
		t.Fatalf("the mail to an existing customer:\n%q\nwant\n%q", got.Text, want)
	}

	// Someone new has one team and no switcher, so the mail does not send
	// them looking for one.
	r.invite(ada, "bob@example.com")

	want = "ada@example.com added you to the team “ada's team” on OpenSI Health. It tells you when a service you depend on has a problem.\n\n" +
		"Sign in with this email address to see it:\nhttps://health.example/signin\n\nYou got this email because a team owner added this address. If it was a mistake, ask them to remove you.\n"
	if got := r.mail.last(); got.To != "bob@example.com" || got.Text != want {
		t.Fatalf("the mail to a new address:\n%q\nwant\n%q", got.Text, want)
	}

	for _, m := range r.mail.sent {
		if low := strings.ToLower(m.Text + m.Subject); strings.Contains(low, "calm") {
			t.Errorf("the mail uses a word the product does not: %q", m.Text)
		}
	}
}

// An owner can add any existing customer to their team. Until these two
// routes there was no way back out: the person had no control to leave, and
// the owner none to take the seat back (usability review, finding 14).

func (r *teamsRig) leave(cookie string) (any, error) {
	r.t.Helper()

	return r.req(r.h.TeamLeave, exchange(cookie, url.Values{"csrf": {r.look(cookie).CSRF}}), "")
}

func (r *teamsRig) remove(cookie string, userID uint64) (any, error) {
	r.t.Helper()

	return r.req(r.h.TeamRemove, exchange(cookie, url.Values{"csrf": {r.look(cookie).CSRF}, "user": {uintString(userID)}}), "")
}

func TestAMemberCanLeaveATeamAndStaysSignedIn(t *testing.T) {
	r := newTeamsRig(t)

	adaCookie, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)

	carolCookie, carol := r.signIn("carol@example.com")
	r.invite(ada, "carol@example.com")

	own := r.look(carolCookie).TeamID
	r.mustSwitch(carolCookie, ada.TeamID)

	if _, err := r.leave(carolCookie); err != nil {
		t.Fatalf("leaving: %v", err)
	}

	// Still signed in, and back in a team she can act in. Being signed out
	// of the site for leaving one team would be the wrong answer.
	s := r.look(carolCookie)
	if s.TeamID == ada.TeamID {
		t.Fatalf("still acting in the team she left: %+v", s)
	}

	if s.TeamID != own || s.UserID != carol.UserID {
		t.Fatalf("landed in team %d, want her own (%d)", s.TeamID, own)
	}

	// The team no longer lists her, and she can no longer switch into it.
	members, err := r.repo.Members(r.ctx, ada.TeamID)
	if err != nil {
		t.Fatal(err)
	}

	for _, m := range members {
		if m.UserID == carol.UserID {
			t.Fatalf("her seat is still there: %+v", members)
		}
	}

	if _, err := r.switchTo(carolCookie, ada.TeamID); !errors.Is(err, ErrNotMember) {
		t.Fatalf("switching back into the team she left: %v", err)
	}

	_ = adaCookie
}

func TestAnOwnerCannotLeaveTheirOwnTeam(t *testing.T) {
	r := newTeamsRig(t)

	adaCookie, ada := r.signIn("ada@example.com")

	if _, err := r.leave(adaCookie); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("the owner leaving: %v", err)
	}

	if s := r.look(adaCookie); s.TeamID != ada.TeamID {
		t.Fatalf("the owner was moved out of their own team: %+v", s)
	}
}

func TestTheOwnerTakesASeatBack(t *testing.T) {
	r := newTeamsRig(t)

	adaCookie, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)

	carolCookie, carol := r.signIn("carol@example.com")
	r.invite(ada, "carol@example.com")
	r.mustSwitch(carolCookie, ada.TeamID)

	if _, err := r.remove(adaCookie, carol.UserID); err != nil {
		t.Fatalf("removing: %v", err)
	}

	// Her session in that team is gone with the seat, so the next request
	// from it is not signed in there.
	if _, err := r.h.Auth.Lookup(r.ctx, carolCookie); !errors.Is(err, ErrNoSession) {
		t.Fatalf("a session in a team the visitor was removed from: %v", err)
	}

	// Her own team, and everything in it, is untouched: she signs in again.
	again, s := r.signIn("carol@example.com")
	if s.UserID != carol.UserID {
		t.Fatalf("signing in again made a second user: %d then %d", carol.UserID, s.UserID)
	}

	if _, err := r.switchTo(again, ada.TeamID); !errors.Is(err, ErrNotMember) {
		t.Fatalf("switching into the team she was removed from: %v", err)
	}
}

func TestOnlyTheOwnerTakesASeatBackAndNeverTheirOwn(t *testing.T) {
	r := newTeamsRig(t)

	adaCookie, ada := r.signIn("ada@example.com")
	r.plan(ada.TeamID, Team)

	carolCookie, carol := r.signIn("carol@example.com")
	r.invite(ada, "carol@example.com")
	r.mustSwitch(carolCookie, ada.TeamID)

	// A member cannot remove anyone, including the owner.
	if _, err := r.remove(carolCookie, ada.UserID); statusOf(err) != http.StatusForbidden {
		t.Fatalf("a member removing the owner: %v", err)
	}

	// The owner cannot remove themselves: the team would have no owner.
	if _, err := r.remove(adaCookie, ada.UserID); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("the owner removing themselves: %v", err)
	}

	// Someone who is not on the team at all.
	if _, err := r.remove(adaCookie, 999999); statusOf(err) != http.StatusNotFound {
		t.Fatalf("removing a stranger: %v", err)
	}

	if s := r.look(adaCookie); s.TeamID != ada.TeamID || !s.Owner() {
		t.Fatalf("the owner lost their own team: %+v", s)
	}

	if n, _ := r.repo.CountMembers(r.ctx, ada.TeamID); n != 2 {
		t.Fatalf("the team has %d members, want 2: nothing above should have removed anyone", n)
	}

	_ = carol
}
