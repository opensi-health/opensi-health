package account

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/myservices/mstest"
	"github.com/opensi-health/opensi-health/internal/store"
)

// agentRig is a site where agents can open accounts, with a clock.
type agentRig struct {
	*connectRig
	now time.Time
}

func newAgentRig(t *testing.T) *agentRig {
	t.Helper()

	r := &agentRig{connectRig: newConnectRig(t), now: time.Now().UTC().Truncate(time.Second)}
	clock := func() time.Time { return r.now }

	r.h.d.My, r.h.d.SessionSecret, r.h.d.AgentSignup, r.h.d.Now = myservices.NewManager(myservices.NewRunner(myservices.Options{Repo: mstest.New(), Limits: ServiceLimits})), "a secret", true, clock

	for _, l := range append(r.h.agents.all(), r.h.connect.places, r.h.connect.perAddress) {
		l.SetClock(clock)
	}

	if !r.h.AgentSignupOn() {
		t.Fatal("agents can't open accounts here")
	}

	return r
}

func from(ip string) context.Context {
	return httpx.With(context.Background(), &httpx.Exchange{IP: ip, Header: http.Header{}})
}

func (r *agentRig) open(ip string) AgentOpened {
	r.t.Helper()

	o, err := r.h.OpenAgentAccount(from(ip), "Claude Code")
	if err != nil {
		r.t.Fatalf("%s: %v", ip, err)
	}

	return o
}

func (r *agentRig) as(key string) *Session {
	r.t.Helper()

	s, err := r.h.AppSession(context.Background(), key)
	if err != nil {
		r.t.Fatal(err)
	}

	return s
}

// AG7: an agent alone gets a key that works at once, for alerts only, and the
// account sends no email and holds nobody's address.
func TestAG7AnAgentOpensAnAccount(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()

	o := r.open("198.51.100.7")
	if !strings.HasPrefix(o.Key, "opensi_agent_") || len(o.Key) < 70 || !o.Ends.Equal(r.now.Add(UnclaimedIdle)) {
		t.Fatalf("%+v", o)
	}

	s := r.as(o.Key)
	if !s.Unclaimed || !s.May(AlertScope) || s.May(AppScope) || s.Plan != Free || !strings.HasSuffix(s.Email, "@"+store.AgentEmailDomain) {
		t.Fatalf("%+v", s)
	}

	set, err := r.h.AlertMe(ctx, s, []string{r.refs[0].Slug}, nil)
	if err != nil || len(set.Added) != 1 {
		t.Fatalf("%+v, %v", set, err)
	}

	if list, _ := r.alerts.Channels(ctx, s.TeamID); len(list) != 0 {
		t.Fatalf("a place was made for an account with no address: %+v", list)
	}

	now, err := r.h.MyAlerts(ctx, s)
	if err != nil || now.Reaches || slices.ContainsFunc(now.Alerts, func(a AlertAbout) bool { return a.Mail }) || now.Claim != o.Claim {
		t.Fatalf("%+v, %v", now, err)
	}

	if _, err := r.h.TestAlerts(ctx, s); err == nil {
		t.Error("a test went nowhere, and nobody was told")
	}

	if _, err := r.h.AddPlace(ctx, s, slackHook, "", ""); err != nil {
		t.Fatal(err)
	}

	if now, err = r.h.MyAlerts(ctx, s); err != nil || !now.Reaches || !now.Ends.Equal(r.now.Add(UnclaimedKept)) {
		t.Fatalf("%+v, %v", now, err)
	}

	// Another account is out of its reach.
	if rules, _ := r.alerts.Rules(ctx, r.s.TeamID); len(rules) != 0 {
		t.Errorf("another account's alerts changed: %+v", rules)
	}

	// Only hashes are stored, and neither opens anything.
	for team, hash := range r.repo.agent.claims {
		if _, err := r.h.AppSession(ctx, hash); err == nil || strings.Contains(o.Claim, hash) || team != s.TeamID {
			t.Error("what is stored of the claim link opens something")
		}
	}

	for hash := range r.repo.app.tokens {
		if claimToken(hash) == strings.TrimPrefix(o.Claim, r.h.claimURL("")) || hash == o.Key {
			t.Error("the claim link follows from what is stored of the key")
		}
	}

	// A key is no refresh token.
	ex := exchange("", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {o.Key}, "client_id": {""}})
	if _, err := r.req(r.h.AppToken, ex, ""); err != nil || ex.Status() != http.StatusBadRequest {
		t.Errorf("a key was traded for tokens: %d %v", ex.Status(), err)
	}
}

// AG7: nobody is called what could be an address or our own words.
func TestAG7TheNameIsSafeToShow(t *testing.T) {
	for raw, want := range map[string]string{
		"Claude Code": "Claude Code", " GPT-5.5\n(nightly) ": "GPT-5.5 (nightly)", "visit evil.example now": "visit evilexample now",
		"<b>x</b>”. Pay here: https://a.b": "bxb Pay here httpsab", "call +1 415 555 0100 0199": "call 1 415", "Agent 20261226": "Agent 2026", "ᴏᴘᴇɴsɪ Health": "s Health", "Bjørn’s béta": "Bjrns beta", "ОРЕΝЅІ bot": "bot", "OpenSı Health": "OpenS Health", "๐penSI x": "penSI x", "a\u02d0\ua4f8b": "ab", "\u202eabc": "abc", strings.Repeat("x", 90): strings.Repeat("x", agentNameMax),
	} {
		if got := agentName(raw); got != want {
			t.Errorf("%q is shown as %q, want %q", raw, got, want)
		}
	}

	r := newAgentRig(t)

	for _, bad := range []string{"", "  ", "<>", "://", "OpenSI Health", "o.p.e.n S I support", "ОРЕΝЅІ", "42", "名前", "0penSl", "OpenS1 Health", "ÓpenSI", "ＯｐｅｎＳＩ", "𝗢𝗽𝗲𝗻𝗦𝗜 bot"} {
		if _, err := r.h.OpenAgentAccount(from("198.51.100.7"), bad); err == nil {
			t.Errorf("opened for %q", bad)
		}
	}
}

// AG7: switched off, there is nothing to call, and what is there goes on.
func TestAG7OffUnlessSwitchedOn(t *testing.T) {
	r := newAgentRig(t)
	o := r.open("198.51.100.7")

	r.h.d.AgentSignup = false

	if _, err := r.h.OpenAgentAccount(from("198.51.100.8"), "x"); err == nil || r.h.AgentSignupOn() {
		t.Error("opened while it is off")
	}

	if s := r.as(o.Key); !s.Unclaimed {
		t.Error("an account that is there stopped working")
	}

	r = newAgentRig(t)
	if r.h.connect.guests = nil; r.h.AgentSignupOn() {
		t.Error("on where no place can be added")
	}

	r = newAgentRig(t)
	if r.h.d.My = nil; r.h.AgentSignupOn() {
		t.Error("on where no app can be connected")
	}
}

// AG8: opening accounts is limited.
func TestAG8SignupsAreBounded(t *testing.T) {
	r := newAgentRig(t)

	refused := func(ip string) bool {
		_, err := r.h.OpenAgentAccount(from(ip), "x")

		return err != nil
	}

	for range SignupsPerHour {
		r.open("198.51.100.7")
	}

	if !refused("198.51.100.7") || !refused("::ffff:198.51.100.7") {
		t.Error("one address opened more than its hour allows")
	}

	// The next hour and day, after more calls that are refused.
	for range 50 {
		refused("198.51.100.7")
	}

	for h := 1; h < SignupsPerDay/SignupsPerHour; h++ {
		r.now = r.now.Add(time.Hour + time.Second)

		for range SignupsPerHour {
			r.open("198.51.100.7")
		}
	}

	r.now = r.now.Add(time.Hour + time.Second)
	if !refused("198.51.100.7") {
		t.Error("one address opened more than its day allows")
	}

	// The limit of the range.
	for i := range SignupsPerRange - SignupsPerDay {
		r.open("198.51.100." + idText(uint64(10+i/SignupsPerHour)))
	}

	if !refused("198.51.100.200") {
		t.Error("one range opened more than its day allows")
	}

	r.now = r.now.Add(25 * time.Hour)
	r.open("198.51.100.7")
}

func TestAG8IPv6SignupsAreBounded(t *testing.T) {
	r := newAgentRig(t)

	for i := range SignupsPerHour {
		r.open("2001:db8:1:1::" + idText(uint64(i+1)))
	}

	if _, err := r.h.OpenAgentAccount(from("2001:db8:1:1:ffff::1"), "x"); err == nil {
		t.Error("another address of the same connection opened one more")
	}

	for i := range SignupsPerRange - SignupsPerHour {
		r.open("2001:db8:1:" + idText(uint64(100+i)) + "::1")
	}

	if _, err := r.h.OpenAgentAccount(from("2001:db8:1:999::1"), "x"); err == nil {
		t.Error("one customer's range opened more than its day allows")
	}
}

func TestAG8AllTogether(t *testing.T) {
	r := newAgentRig(t)
	ip := func(i int) string { return "10." + idText(uint64(i/200)) + "." + idText(uint64(i%200)) + ".1" }

	// The other limits.
	for range SignupsSharedHour {
		r.open("160.79.104.10")
	}

	if _, err := r.h.OpenAgentAccount(from("160.79.106.1"), "x"); err == nil {
		t.Error("a shared range has no limit")
	}

	for i := range SignupsInAll - SignupsSharedHour {
		r.open(ip(i))
	}

	if _, err := r.h.OpenAgentAccount(from("192.0.2.1"), "x"); err == nil {
		t.Error("more were opened in a day than all agents together may")
	}

	if SignupsSharedDay >= SignupsInAll/2 {
		t.Error("SignupsSharedDay is half of SignupsInAll or more")
	}

	// Accounts that were taken over, on the same day.
	for _, a := range r.repo.agent.rows {
		a.ClaimedAt = r.now
	}

	if _, err := r.h.OpenAgentAccount(from("192.0.2.1"), "x"); err == nil {
		t.Error("one more was opened after all were taken over")
	}

	r.now = r.now.Add(25 * time.Hour)
	r.open("192.0.2.1")

	for i := range MaxUnclaimed {
		id := uint64(1_000_000 + i)
		r.repo.agent.rows[id] = &store.AgentAccount{TeamID: id, CreatedAt: r.now.Add(-48 * time.Hour)}
	}

	if _, err := r.h.OpenAgentAccount(from("192.0.2.2"), "x"); err == nil {
		t.Error("more unclaimed accounts than we keep")
	}
}

// AG9: an account nobody took over has few places, each proven, and limits of
// its own.
func TestAG9ItsPlacesAreFewAndProven(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()
	s := r.as(r.open("198.51.100.7").Key)

	if got, err := r.h.AddPlace(ctx, s, ownHook, "", ""); err != nil || !got.Waiting {
		t.Fatalf("%+v, %v", got, err)
	}

	if list, _ := r.alerts.Channels(ctx, s.TeamID); len(list) != 0 {
		t.Fatal("an address was stored before its code came back")
	}

	if _, err := r.h.AddPlace(ctx, s, ownHook, "", r.g.codes[0]); err != nil {
		t.Fatal(err)
	}

	for i := 1; i < UnclaimedPlaces; i++ {
		if _, err := r.h.AddPlace(ctx, s, slackHook+idText(uint64(i)), "", ""); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := r.h.AddPlace(ctx, s, discordHook, "", ""); err == nil {
		t.Error("more places than an account like this has")
	}

	// A paused place is one of them.
	list, _ := r.alerts.Channels(ctx, s.TeamID)
	if err := r.h.PausePlace(ctx, s, list[0].ID, true); err != nil {
		t.Fatal(err)
	}

	if _, err := r.h.AddPlace(ctx, s, discordHook, "", ""); err == nil {
		t.Error("a paused place made room for another")
	}

	// A person's account is not held to it.
	if _, err := r.h.AddPlace(ctx, r.s, discordHook, "", ""); err != nil {
		t.Error(err)
	}
}

func TestAG9CodesAreBounded(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()

	agents := make([]*Session, 0, 30)
	for i := range 30 {
		agents = append(agents, r.as(r.open("10.1."+idText(uint64(i))+".1").Key))
	}

	// The limit of a registered domain.
	sent := 0

	for i := range 60 {
		raw := "https://h" + idText(uint64(i)) + ".victim.co.uk/p" + idText(uint64(i))
		if _, err := r.h.AddPlace(from("10.1."+idText(uint64(i))+".1"), agents[i%len(agents)], raw, "", ""); err == nil {
			sent++
		}
	}

	if sent != unclaimedCodesATime || len(r.g.codes) != sent {
		t.Errorf("%d codes went to one owner in an hour, want %d", sent, unclaimedCodesATime)
	}

	for i := range 200 {
		raw := "https://site" + idText(uint64(i)) + ".example/p"
		if _, err := r.h.AddPlace(from("10.1."+idText(uint64(i))+".1"), agents[(i/9)%len(agents)], raw, "", ""); err == nil {
			sent++
		}
	}

	if sent != unclaimedCodes {
		t.Errorf("%d codes went out in an hour, want %d", sent, unclaimedCodes)
	}

	// People on the site lost nothing by it.
	if _, err := r.h.AddPlace(ctx, r.s, "https://hooks.victim.co.uk/mine", "", ""); err != nil {
		t.Errorf("a person was refused for what agents did: %v", err)
	}
}

// AG9: the limit of new places for a caller.
func TestAG9PlacesTriedAreBounded(t *testing.T) {
	r := newAgentRig(t)
	tried := 0

	for i := range 10 {
		s := r.as(r.open("10.2." + idText(uint64(i)) + ".1").Key)

		for k := range 9 {
			if _, err := r.h.AddPlace(from("198.51.100."+idText(uint64(k+1))), s, "https://a"+idText(uint64(i*10+k))+".example/x", "", ""); err == nil {
				tried++
			}
		}
	}

	if tried != unclaimedRangeTries || tried >= unclaimedTries || tried >= unclaimedCodes {
		t.Errorf("%d places were tried in an hour, want %d", tried, unclaimedRangeTries)
	}

	s := r.as(r.open("10.3.0.1").Key)
	if _, err := r.h.AddPlace(from("203.0.113.9"), s, slackHook, "", ""); err != nil {
		t.Errorf("another caller was refused for it: %v", err)
	}
}

func TestAG9ChangesAreBounded(t *testing.T) {
	r := newAgentRig(t)
	s := r.as(r.open("198.51.100.7").Key)

	made := 0

	for h := range 5 {
		for range UnclaimedChanges + 10 {
			if r.h.MayChange(s) {
				made++
			}
		}

		if want := min((h+1)*UnclaimedChanges, UnclaimedChangesDay); made != want {
			t.Fatalf("%d changes in %d hours, want %d", made, h+1, want)
		}

		r.now = r.now.Add(time.Hour + time.Second)
	}

	if r.h.MayChange(s) || !r.h.MayChange(r.s) {
		t.Error("the limit on changes is not on these accounts alone")
	}
}

// AG10: an account that is not used ends, one that is used does not, and its
// places are told a week before.
func TestAG10UnusedAccountsEnd(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()

	var notes []string

	r.h.SetPlaceNote(func(_ context.Context, _ uint64, subject, body string) { notes = append(notes, subject+"\n"+body) })

	run := func(want int) {
		t.Helper()

		if n, err := r.h.ExpireAgents(ctx); err != nil || n != want {
			t.Fatalf("%s: ended %d, %v, want %d", r.now, n, err, want)
		}
	}

	idle, used, placed := r.open("198.51.100.7"), r.open("198.51.100.7"), r.open("198.51.100.7")

	s := r.as(placed.Key)
	if _, err := r.h.AddPlace(ctx, s, slackHook, "", ""); err != nil {
		t.Fatal(err)
	}

	r.now = r.now.Add(UnclaimedIdle - time.Minute)
	run(0)
	r.as(used.Key)

	r.now = r.now.Add(2 * time.Minute)
	run(1)

	if _, err := r.h.AppSession(ctx, idle.Key); err == nil {
		t.Error("the key of an account that ended still works")
	}

	r.as(used.Key)

	// An alert that arrives is a sign of use.
	r.now = r.now.Add(UnclaimedIdle)
	r.repo.agent.delivered[s.TeamID] = r.now
	last := r.now
	run(1)

	r.now = last.Add(UnclaimedKept - UnclaimedNotice - time.Minute)
	run(0)

	if len(notes) != 0 {
		t.Fatalf("told too early: %q", notes)
	}

	for range 3 {
		r.now = r.now.Add(time.Hour)
		run(0)
	}

	day := last.Add(UnclaimedKept).UTC().Format("2 January 2006")
	if len(notes) != 1 || !strings.Contains(notes[0], "These alerts stop on "+day) || !strings.Contains(notes[0], "Claude Code") {
		t.Fatalf("told %d times: %q", len(notes), notes)
	}

	// Used again, it goes on, and is told anew before its next end.
	r.as(placed.Key)
	r.now = r.now.Add(UnclaimedKept - UnclaimedNotice + time.Hour)
	run(0)

	if len(notes) != 2 {
		t.Fatalf("told %d times", len(notes))
	}

	r.now = r.now.Add(UnclaimedNotice)
	run(1)

	if len(r.repo.agent.rows) != 0 {
		t.Error("something is left")
	}
}

// AG10: an account that was used while the hourly job ran is kept, and what
// ended goes before any place is told anything.
func TestAG10OneUsedAtTheLastMomentStays(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()
	o := r.open("198.51.100.7")
	team := r.as(o.Key).TeamID

	r.now = r.now.Add(UnclaimedIdle + time.Hour)

	if gone, err := r.h.d.Store.DeleteUnclaimed(ctx, team, func(a store.AgentAccount) bool {
		a.UsedAt = r.now // a call that came in between

		return !AgentEnds(a).After(r.now)
	}); gone || err != nil {
		t.Errorf("removed: %v, %v", gone, err)
	}
}

// AG8: an operator removes one, or all that nobody uses, after a question;
// nobody else sees the page.
func TestAG8AnOperatorMakesRoom(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()
	old, used, fresh := r.open("198.51.100.7"), r.open("198.51.100.7"), r.open("198.51.100.7")

	// One that is set up and waits for a first outage was promised its time.
	placed := r.as(r.open("198.51.100.7").Key)
	if _, err := r.h.AddPlace(ctx, placed, slackHook, "", ""); err != nil {
		t.Fatal(err)
	}

	call := func(h func(*gofr.Context) (any, error), query string, form url.Values) (any, error) {
		ex := exchange(r.cookie, form)
		ex.Path = agentsPath
		ex.Query, _ = url.ParseQuery(query)

		return r.req(h, ex, "")
	}

	if _, err := call(r.h.AdminAgents, "", nil); err == nil {
		t.Fatal("anybody sees the page")
	}

	if _, err := call(r.h.AdminAgentsPost, "", url.Values{"csrf": {r.s.CSRF}, "do": {"unused"}}); err == nil || len(r.repo.agent.rows) != 4 {
		t.Fatal("anybody removes accounts")
	}

	r.h.admins[strings.ToLower(r.s.Email)] = true

	r.now = r.now.Add(agentUnusedFor + time.Hour)
	r.as(used.Key)

	out, err := call(r.h.AdminAgents, "do=unused", nil)
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	for _, want := range []string{"4 accounts that nobody has taken over", "Remove 2 unused accounts?", "Claude Code", "0 of all that are here were opened in the last 24 hours. At most 200 a day can be."} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	if len(r.repo.agent.rows) != 4 {
		t.Fatal("opening the page removed something")
	}

	if _, err := call(r.h.AdminAgentsPost, "", url.Values{"csrf": {"forged"}, "do": {"unused"}}); err == nil {
		t.Error("removed with a forged token")
	}

	if out, err = call(r.h.AdminAgentsPost, "", url.Values{"csrf": {r.s.CSRF}, "do": {"unused"}}); err != nil || location(t, out) != agentsPath+"?done=2" {
		t.Fatal(out, err)
	}

	for key, there := range map[string]bool{old.Key: false, fresh.Key: false, used.Key: true} {
		if _, err := r.h.AppSession(ctx, key); (err == nil) != there {
			t.Errorf("the account is there: %v, want %v", err == nil, there)
		}
	}

	id := idText(r.as(used.Key).TeamID)
	if out, err = call(r.h.AdminAgents, "do=remove&id="+id, nil); err != nil || !strings.Contains(html(t, out), "Remove this account?") {
		t.Errorf("no question: %v", err)
	}

	if _, err = call(r.h.AdminAgentsPost, "", url.Values{"csrf": {r.s.CSRF}, "do": {"remove"}, "id": {id}}); err != nil || len(r.repo.agent.rows) != 1 {
		t.Errorf("%d are left, %v", len(r.repo.agent.rows), err)
	}

	if !slices.Contains(r.acts(r.s.TeamID), ActAgentRemove+" ok") {
		t.Error("the log does not say so")
	}
}

// AG10: a key that is used never ends by itself, and one that is not does.
func TestAG10AKeyInUseIsKept(t *testing.T) {
	r := newAgentRig(t)
	o := r.open("198.51.100.7")

	for range 5 {
		r.now = r.now.Add(300 * 24 * time.Hour)
		r.as(o.Key)
	}

	r.now = r.now.Add(AgentKeyLife + time.Hour)
	if _, err := r.h.AppSession(context.Background(), o.Key); err == nil {
		t.Error("a key works a year after its last use")
	}
}

// ---- a person takes it over ----

// acts are the actions in an account's log, each with its outcome.
func (r *agentRig) acts(team uint64) []string {
	var out []string

	for _, row := range r.audit.all() {
		if row.TeamID == team {
			out = append(out, row.Action+" "+row.Outcome)
		}
	}

	return out
}

func (r *agentRig) claim(path, cookie string, form url.Values, held *http.Cookie) (any, *httpx.Exchange, error) {
	ex := exchange(cookie, form)
	path, query, _ := strings.Cut(path, "?")
	ex.Path = path
	ex.Query, _ = url.ParseQuery(query)

	if held != nil {
		ex.Header.Set("Cookie", ex.Header.Get("Cookie")+"; "+held.Name+"="+held.Value)
	}

	h := r.h.ClaimPage
	if form != nil {
		h = r.h.Claim
	}

	out, err := r.req(h, ex, "")

	return out, ex, err
}

// hold opens a claim link and returns the cookie that keeps it.
func (r *agentRig) hold(link string) *http.Cookie {
	r.t.Helper()

	out, ex, err := r.claim(strings.TrimPrefix(link, "https://health.example"), "", nil, nil)
	if err != nil || location(r.t, out) != claimPath {
		r.t.Fatalf("%v, %v", out, err)
	}

	c := cookieNamed(ex, claimCookie)
	if c == nil || !c.HttpOnly || !c.Secure || c.Path != claimPath || c.MaxAge != 3600 || ex.ResponseHeader("Referrer-Policy") != "no-referrer" {
		r.t.Fatalf("cookie %v", c)
	}

	return c
}

func (r *agentRig) take(cookie string, held *http.Cookie, agent string) url.Values {
	r.t.Helper()

	out, _, err := r.claim(claimPath, cookie, nil, held)
	if err != nil {
		r.t.Fatal(err)
	}

	_, rest, ok := strings.Cut(html(r.t, out), `name="shown" value="`)
	if !ok {
		r.t.Fatal("the page has no button")
	}

	shown, _, _ := strings.Cut(rest, `"`)

	return url.Values{"csrf": {r.look(cookie).CSRF}, "shown": {shown}, "agent": {agent}}
}

// AG11: with the link and a sign-in a person takes the account over, with
// what is set up, and says whether the agent stays.
func TestAG11APersonTakesItOver(t *testing.T) {
	for agent, stays := range map[string]bool{"keep": true, "end": false, "": false} {
		r := newAgentRig(t)
		ctx := context.Background()
		o := r.open("198.51.100.7")
		s := r.as(o.Key)

		if _, err := r.h.AddPlace(ctx, s, slackHook, "", ""); err != nil {
			t.Fatal(err)
		}

		if _, err := r.h.AlertMe(ctx, s, []string{r.refs[0].Slug}, nil); err != nil {
			t.Fatal(err)
		}

		held := r.hold(o.Claim)

		// Signed out, it shows what is there and asks for a sign-in.
		out, _, err := r.claim(claimPath, "", nil, held)
		if err != nil {
			t.Fatal(err)
		}

		page := html(t, out)
		for _, want := range []string{"Claude Code", r.refs[0].Name, "hooks.slack.com", "/signin?next=%2Fclaim", "Did you ask an agent"} {
			if !strings.Contains(page, want) {
				t.Errorf("the page lacks %q", want)
			}
		}

		if strings.Contains(page, "abcdefgh") || strings.Contains(page, held.Value) || strings.Contains(page, "<form") {
			t.Error("the page shows an address, the link, or a button before a sign-in")
		}

		cookie, me := r.signIn("bob@example.com")
		own := me.TeamID

		out, _, err = r.claim(claimPath, cookie, r.take(cookie, held, agent), held)
		if err != nil {
			t.Fatal(err)
		}

		if to := location(t, out); !strings.HasPrefix(to, "/app/alerts?msg=claimed") {
			t.Fatalf("goes to %s", to)
		}

		now := r.look(cookie)
		if now.TeamID != s.TeamID || !now.Owner() || now.Unclaimed || len(r.repo.agent.replaced) != 1 || r.repo.agent.replaced[0] != own {
			t.Fatalf("%q: %+v, replaced %v", agent, now, r.repo.agent.replaced)
		}

		if list, _ := r.alerts.Rules(ctx, now.TeamID); len(list) != 1 {
			t.Errorf("%q: alerts %+v", agent, list)
		}

		if acts := r.acts(s.TeamID); !slices.Contains(acts, ActAgentOpen+" ok") || !slices.Contains(acts, ActAgentClaim+" ok") {
			t.Errorf("the log holds %v", acts)
		}

		after, err := r.h.AppSession(ctx, o.Key)
		if (err == nil) != stays {
			t.Fatalf("%q: the key works: %v", agent, err == nil)
		}

		if stays && (after.Unclaimed || after.UserID != me.UserID || !after.May(AppScope) || !after.May(AlertScope) || after.claim != "") {
			t.Errorf("%+v", after)
		}

		// The link works once.
		form := url.Values{"csrf": {r.look(cookie).CSRF}, "shown": {"x"}, "agent": {agent}}
		if out, _, err = r.claim(claimPath, cookie, form, held); err == nil || !strings.Contains(html(t, out), "no longer works") {
			t.Errorf("%q: used twice", agent)
		}

		// Nothing ends it any more.
		r.now = r.now.Add(400 * 24 * time.Hour)
		if n, err := r.h.ExpireAgents(ctx); n != 0 || err != nil {
			t.Errorf("ended %d, %v", n, err)
		}
	}
}

// AG11: what a person had stays theirs alone.
func TestAG11AnAccountTheyUseStaysAsItIs(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()

	if _, err := r.h.AddPlace(ctx, r.s, discordHook, "", ""); err != nil {
		t.Fatal(err)
	}

	o := r.open("198.51.100.7")
	held := r.hold(o.Claim)
	before := r.s.TeamID

	out, _, err := r.claim(claimPath, r.cookie, r.take(r.cookie, held, "keep"), held)
	if err != nil || location(t, out) != claimAgain+"claimed_2" {
		t.Fatal(out, err)
	}

	// Nor are they moved out of it, now or when they sign in again.
	if r.look(r.cookie).TeamID != before {
		t.Error("the person was moved to the account an agent set up")
	}

	if again, _ := r.signIn(r.s.Email); r.look(again).TeamID != before {
		t.Error("the next sign-in lands in the account an agent set up")
	}

	teams, _ := r.repo.Memberships(ctx, r.s.UserID)
	if len(teams) != 2 || len(r.repo.agent.replaced) != 0 {
		t.Fatalf("%+v", teams)
	}

	if s := r.as(o.Key); s.TeamID == before {
		t.Error("the agent's key reaches the account they had")
	}

	// One person does not collect accounts.
	held = r.hold(r.open("10.0.0.1").Claim)
	form := r.take(r.cookie, held, "keep")

	if out, _, err = r.claim(claimPath, r.cookie, form, held); err == nil || !strings.Contains(html(t, out), "Remove this account under Settings") {
		t.Errorf("one person took over a second account beside their own: %v", err)
	}

	// The one they took over can be removed again, by them and after a
	// question. The account they had can't.
	press := func(cookie string, form url.Values) (any, error) {
		ex := exchange(cookie, form)
		ex.Path = "/app/team/end"

		return r.req(r.h.asks(r.h.askEnd, r.h.TeamEnd), ex, "")
	}

	if _, err := press(r.cookie, url.Values{"csrf": {r.s.CSRF}}); err == nil {
		t.Fatal("the account they had was removed")
	}

	if page := r.pages(r.cookie, "/app/settings?tab=team"); strings.Contains(page, `action="/app/team/end"`) {
		t.Error("the account they had offers to be removed")
	}

	theirs := r.as(o.Key).TeamID
	if err := r.h.Auth.SwitchTeam(ctx, r.look(r.cookie), theirs); err != nil {
		t.Fatal(err)
	}

	if page := r.pages(r.cookie, "/app/settings?tab=team"); !strings.Contains(page, `action="/app/team/end"`) {
		t.Error("nothing on the page undoes it")
	}

	csrf := r.look(r.cookie).CSRF

	if out, err = press(r.cookie, url.Values{"csrf": {csrf}, "ask": {"1"}}); err != nil {
		t.Fatal(err)
	}

	if page := html(t, out); !strings.Contains(page, "removed for good") || !strings.Contains(page, "Your other account stays") || !strings.Contains(page, `name="team" value="`+idText(theirs)+`"`) {
		t.Fatal("no question first, or one that does not say which account")
	}

	// The answer names the account the question was about.
	if _, err = press(r.cookie, url.Values{"csrf": {csrf}, "team": {idText(before)}}); err == nil {
		t.Error("an answer about another account removed this one")
	}

	if _, err := press(r.cookie, url.Values{"csrf": {"forged"}}); err == nil {
		t.Error("removed with a forged token")
	}

	if out, err = press(r.cookie, url.Values{"csrf": {csrf}, "team": {idText(theirs)}}); err != nil || location(t, out) != "/app?msg=team_ended" {
		t.Fatal(out, err)
	}

	if r.look(r.cookie).CSRF == csrf {
		t.Error("a form of the removed account can be sent to the one they kept")
	}

	if _, err := r.h.AppSession(ctx, o.Key); err == nil || r.look(r.cookie).TeamID != before {
		t.Error("the agent still has a key, or the person is not back where they were")
	}

	if acts := r.acts(before); !slices.Contains(acts, ActAgentEnd+" ok") {
		t.Errorf("their log does not say so: %v", acts)
	}

	// Now there is room for the other one.
	form.Set("csrf", r.look(r.cookie).CSRF)

	if out, _, err = r.claim(claimPath, r.cookie, form, held); err != nil || !strings.HasPrefix(location(t, out), claimAgain) {
		t.Error(out, err)
	}
}

// AG11: somebody new, whose only account is the one an agent opened, can undo
// it too, and starts afresh. While a payment page is open for an account, it is
// not removed, whichever way.
func TestAG11SomebodyNewCanUndoIt(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()
	o := r.open("198.51.100.7")
	held := r.hold(o.Claim)
	cookie, me := r.signIn("new@example.com")

	// They opened a payment page before they came to the claim.
	if there, err := r.repo.NoteCheckout(ctx, me.TeamID, r.now); err != nil || !there {
		t.Fatal(there, err)
	}

	if _, _, err := r.claim(claimPath, cookie, r.take(cookie, held, "keep"), held); err != nil {
		t.Fatal(err)
	}

	if ms, _ := r.repo.Memberships(ctx, me.UserID); len(ms) != 2 {
		t.Fatalf("an account with an open payment page was removed: %+v", ms)
	}

	cookie, me = r.signIn("newer@example.com")
	o = r.open("198.51.100.7")
	held = r.hold(o.Claim)

	if _, _, err := r.claim(claimPath, cookie, r.take(cookie, held, "keep"), held); err != nil {
		t.Fatal(err)
	}

	theirs := r.look(cookie)
	if ms, _ := r.repo.Memberships(ctx, me.UserID); len(ms) != 1 || ms[0].TeamID != theirs.TeamID {
		t.Fatalf("%+v", ms)
	}

	if page := r.pages(cookie, "/app/settings?tab=team"); !strings.Contains(page, `action="/app/team/end"`) || strings.Contains(page, "Your other account") {
		t.Error("somebody new can't undo it, or is told of an account they do not have")
	}

	end := func() (any, error) {
		ex := exchange(cookie, url.Values{"csrf": {r.look(cookie).CSRF}, "team": {idText(theirs.TeamID)}})
		ex.Path = "/app/team/end"

		return r.req(r.h.TeamEnd, ex, "")
	}

	_, _ = r.repo.NoteCheckout(ctx, theirs.TeamID, r.now)

	if _, err := end(); err == nil {
		t.Fatal("removed while a payment for it may come in")
	}

	r.now = r.now.Add(checkoutOpen + time.Minute)

	if out, err := end(); err != nil || location(t, out) != "/app?msg=team_ended" {
		t.Fatal(out, err)
	}

	now := r.look(cookie)
	if ms, _ := r.repo.Memberships(ctx, me.UserID); len(ms) != 1 || ms[0].Taken || now.TeamID != ms[0].TeamID || !now.Owner() {
		t.Errorf("they are in %d, of %+v", now.TeamID, ms)
	}
}

// AG11: a place that a call adds while a person takes the account over is not
// among what they saw, so it does not stay.
func TestAG11NoPlaceArrivesUnseen(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()
	o := r.open("198.51.100.7")
	before := r.as(o.Key) // a call that began before
	held := r.hold(o.Claim)
	cookie, _ := r.signIn("bob@example.com")

	if _, _, err := r.claim(claimPath, cookie, r.take(cookie, held, "end"), held); err != nil {
		t.Fatal(err)
	}

	if _, err := r.h.AddPlace(ctx, before, slackHook, "", ""); err == nil || !strings.Contains(err.Error(), "took this account over") {
		t.Errorf("%v", err)
	}

	if list, _ := r.alerts.Channels(ctx, before.TeamID); len(list) != 0 {
		t.Errorf("their alerts go to a place they never saw: %+v", list)
	}
}

// AG11: somebody invited to a team stays there: what an agent set up is not
// their home because they own it.
func TestAG11AnInvitedPersonIsNotMoved(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	team := store.Membership{TeamID: 9, Role: store.RoleMember, Plan: string(Team), Seat: 1, JoinedAt: at}
	theirs := store.Membership{TeamID: 5, Role: store.RoleOwner, Plan: string(Free), Seat: 1, JoinedAt: at.Add(time.Hour), Taken: true}

	if id, ok := defaultTeam([]store.Membership{theirs, team}); !ok || id != 9 {
		t.Errorf("lands in %d", id)
	}

	if team.JoinedAt = at.Add(2 * time.Hour); true {
		if id, _ := defaultTeam([]store.Membership{theirs, team}); id != 5 {
			t.Errorf("an invitation moved them out of the account they have: %d", id)
		}
	}
}

// AG11: the button takes over what its page showed, from this site, and only
// with a link.
func TestAG11OnlyWhatThePageShowed(t *testing.T) {
	r := newAgentRig(t)
	a, b := r.open("198.51.100.7"), r.open("198.51.100.7")
	first, second := r.hold(a.Claim), r.hold(b.Claim)

	claimed := func() int {
		n := 0
		for _, x := range r.repo.agent.rows {
			if !x.ClaimedAt.IsZero() {
				n++
			}
		}

		return n
	}

	form := r.take(r.cookie, first, "keep")
	_, _, _ = r.claim(claimPath, r.cookie, form, second)

	// A place that was added while they read the page is seen first.
	if _, err := r.h.AddPlace(context.Background(), r.as(a.Key), slackHook, "", ""); err != nil {
		t.Fatal(err)
	}

	if out, _, err := r.claim(claimPath, r.cookie, form, first); err == nil || !strings.Contains(html(t, out), "This changed since") {
		t.Errorf("took over more than the page showed: %v", err)
	}

	form.Set("csrf", "wrong")
	_, _, _ = r.claim(claimPath, r.cookie, form, first)

	form = r.take(r.cookie, first, "keep")
	_, _, _ = r.claim(claimPath, r.cookie, form, nil)
	_, _, _ = r.claim(claimPath, "", form, first)

	if claimed() != 0 {
		t.Fatalf("%d were taken over", claimed())
	}

	for _, bad := range []string{"x", strings.Repeat("g", 64), strings.Repeat("a", 64), strings.Repeat("a", 5000)} {
		held := r.hold("https://health.example" + claimPath + "?token=" + bad)
		if len(held.Value) > 64 {
			t.Errorf("a cookie of %d bytes", len(held.Value))
		}

		out, _, err := r.claim(claimPath, "", nil, held)
		if err == nil || !strings.Contains(html(t, out), "no longer works") {
			t.Errorf("%.10s… opened something", bad)
		}
	}

	out, _, err := r.claim(claimPath, "", nil, nil)
	if err != nil || !strings.Contains(html(t, out), "Open the claim link again") {
		t.Errorf("no link: %v", err)
	}
}

// AG7: no mail goes to a placeholder's address, whoever asks for it.
func TestAG7NoMailToNobody(t *testing.T) {
	if err := (&Resend{HTTP: &http.Client{Transport: refuseAll{t}}}).Send(context.Background(), Message{To: "agent-1@agents.INVALID"}); err == nil {
		t.Error("mail to .invalid was sent")
	}

	if _, ok := NormalizeEmail("agent-1@" + store.AgentEmailDomain); ok {
		t.Error("a placeholder's address is taken for one")
	}
}

type refuseAll struct{ t *testing.T }

func (r refuseAll) RoundTrip(*http.Request) (*http.Response, error) {
	r.t.Error("the mail service was called")

	return nil, http.ErrHandlerTimeout
}
