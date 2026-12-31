package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
)

// people is an account with one person in it, whose token is "good".
type people struct {
	calls []string
	list  account.WatchList
	in    account.WatchInput
	err   error
	tests []account.Tested
	// What the tools of alerts answer, and what the connection covers.
	scope string
	now   account.AlertsNow
	set   account.AlertsSet
	place account.PlaceAdded
	// signup: agents can open accounts. unclaimed: "good" is one's key.
	signup, unclaimed, tooMany bool
	agents                     bool // there are accounts of agents
	stopped                    string
	// operator: "good" is one's own connection, and mayPro that they allowed
	// it to give Pro. ended is a token of such a one that ran out.
	operator, mayPro bool
	ended            string
	waits            account.ProWaitlist
	asked            account.ProAsked
	given            *account.ProGiven
	gift             account.ProGift
	// used counts the calls that leave a trace of the app.
	used int
}

func (p *people) ProApp(*account.Session) (bool, bool) { return p.operator, p.operator && p.mayPro }

func (p *people) ProAppEnded(_ context.Context, token string) bool {
	return p.ended != "" && token == p.ended
}

func (p *people) ProWaits(_ context.Context, _ *account.Session, page int) (account.ProWaitlist, error) {
	p.calls = append(p.calls, "waits "+strconv.Itoa(page))

	return p.waits, p.err
}

func (p *people) AskPro(_ context.Context, _ *account.Session, g account.ProGift) (account.ProAsked, error) {
	p.calls, p.gift = append(p.calls, "ask"), g

	return p.asked, p.err
}

func (p *people) GivePro(_ context.Context, _ *account.Session, code string) (*account.ProGiven, *account.ProAsked, error) {
	p.calls = append(p.calls, "give "+code)
	if p.given != nil {
		return p.given, nil, p.err
	}

	return nil, &p.asked, p.err
}

func (p *people) AgentSignupOn() bool { return p.signup }

func (p *people) AgentsHere(context.Context) bool { return p.signup || p.agents }

func (p *people) OpenAgentAccount(_ context.Context, name string) (account.AgentOpened, error) {
	p.calls = append(p.calls, "open "+name)

	return account.AgentOpened{Key: "opensi_agent_k", Claim: "https://health.example/claim?token=c", Ends: now.Add(72 * time.Hour)}, p.err
}

func (p *people) Unclaimed(context.Context, *account.Session) (string, time.Time, error) {
	return "https://health.example/claim?token=c", now.Add(72 * time.Hour), nil
}

func (p *people) MayChange(*account.Session) bool { return !p.tooMany }

func (*people) AppsOn() bool { return true }

func (p *people) AppSession(ctx context.Context, token string) (*account.Session, error) {
	p.used++

	return p.AppPeek(ctx, token)
}

func (p *people) AppPeek(_ context.Context, token string) (*account.Session, error) {
	if token == "broken" {
		return nil, errors.New("the database is away: secret-host")
	}

	if token != "good" {
		return nil, account.ErrNoApp
	}

	return &account.Session{UserID: 7, TeamID: 3, Email: "ada@example.com", Scope: p.scope, Unclaimed: p.unclaimed}, nil
}

func aProject(change func(*account.Watched)) account.Watched {
	w := account.Watched{Added: true}
	w.View.ID, w.View.Name, w.View.Address, w.View.FailAfter = 41, "myapp.example", "https://myapp.example", 3
	w.View.Live.Every, w.View.Live.State = 5*time.Minute, uint8(myservices.Answering)
	w.View.Live.Since, w.View.Live.LastAt, w.View.Live.MS = now.Add(-time.Hour), now.Add(-20*time.Second), 184

	if change != nil {
		change(&w)
	}

	return w
}

func (p *people) Watch(_ context.Context, _ *account.Session, in account.WatchInput) (account.Watched, error) {
	p.calls, p.in = append(p.calls, "watch"), in
	if p.err != nil {
		return account.Watched{}, p.err
	}

	return p.placed(p.list.Projects[0]), nil
}

// placed gives a project that says nothing of places those of the account.
func (p *people) placed(w account.Watched) account.Watched {
	if x := w.Places; len(x.Channels)+len(x.Paused) == 0 {
		w.Places = account.Places{Channels: p.list.Channels, Emails: p.list.Emails, Paused: p.list.Paused, MailOnly: p.list.MailOnly}
	}

	return w
}

func (p *people) WatchList(context.Context, *account.Session) (account.WatchList, error) {
	p.calls = append(p.calls, "list")

	out := p.list
	out.Projects = nil
	for _, w := range p.list.Projects {
		out.Projects = append(out.Projects, p.placed(w))
	}

	return out, nil
}

func (p *people) StopWatching(_ context.Context, _ *account.Session, what string) (myservices.View, error) {
	p.calls = append(p.calls, "stop "+what)

	return p.list.Projects[0].View, p.err
}

func (p *people) TestAlerts(context.Context, *account.Session) ([]account.Tested, error) {
	p.calls = append(p.calls, "test")

	return p.tests, p.err
}

func (p *people) AlertMe(_ context.Context, _ *account.Session, names []string, serious *bool) (account.AlertsSet, error) {
	call := "alert " + strings.Join(names, "+")
	if serious != nil {
		call += " " + strconv.FormatBool(*serious)
	}

	p.calls = append(p.calls, call)

	return p.set, p.err
}

func (p *people) MyAlerts(context.Context, *account.Session) (account.AlertsNow, error) {
	return p.now, nil
}

func (p *people) AddPlace(_ context.Context, _ *account.Session, address, name, code string) (account.PlaceAdded, error) {
	p.calls = append(p.calls, "place "+address+" "+name+" "+code)

	return p.place, p.err
}

func (p *people) StopAlertsAbout(_ context.Context, _ *account.Session, name string) (account.ServiceRef, error) {
	p.calls = append(p.calls, "stop alerts "+name)

	return account.ServiceRef{Slug: "claude", Name: "Claude"}, p.err
}

func (p *people) StopPlace(_ context.Context, _ *account.Session, what string) (string, error) {
	p.calls = append(p.calls, "stop place "+what)

	if p.stopped != "" {
		return p.stopped, p.err
	}

	return "hooks.slack.com …abcd", p.err
}

func newPeople(t *testing.T) (*fixture, *people) {
	t.Helper()

	f := newFixture(t)
	p := &people{scope: account.AllScopes, list: account.WatchList{
		Projects: []account.Watched{aProject(nil)}, Limit: 20, Every: 5 * time.Minute, Channels: []string{"Email"}, Emails: []string{"ada@example.com"},
		MailOnly: true, Mail: account.OwnMail{Limit: 4},
	}}
	f.Account = p

	return f, p
}

func (f *fixture) as(t *testing.T, token, name string, arguments any) (int, callResult, *httpx.Exchange) {
	t.Helper()

	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{"name": name, "arguments": arguments}})

	h := map[string]string{}
	if token != "" {
		h["Authorization"] = "Bearer " + token
	}

	code, body, ex := f.post(t, string(b), h)

	var r struct {
		Result callResult `json:"result"`
	}

	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}

	return code, r.Result, ex
}

// P3: a tool of a person's own projects answers nobody without a token of
// theirs, and asks for the sign-in the way an app reads it. Every other tool
// goes on without one.
func TestP3OwnProjectsNeedASignIn(t *testing.T) {
	f, p := newPeople(t)

	for _, tl := range slices.Concat(mine, alerting) {
		for token, want := range map[string]string{
			"": `Bearer resource_metadata="https://opensi.health/.well-known/oauth-protected-resource/mcp", scope="projects alerts"`,
			"stale": `Bearer error="invalid_token", error_description="the token has expired or was withdrawn", ` +
				`resource_metadata="https://opensi.health/.well-known/oauth-protected-resource/mcp", scope="projects alerts"`,
		} {
			code, res, ex := f.as(t, token, tl.Name, map[string]any{"address": "myapp.example", "project": "myapp.example"})
			if code != 401 || ex.ResponseHeader("WWW-Authenticate") != want || !res.IsError || !strings.HasPrefix(res.Content[0].Text, "The user has to sign in to OpenSI Health once to use this tool: ") {
				t.Errorf("%s with token %q: HTTP %d, %q, %+v", tl.Name, token, code, ex.ResponseHeader("WWW-Authenticate"), res)
			}
		}
	}

	if len(p.calls) != 0 {
		t.Errorf("the account was asked: %v", p.calls)
	}

	for _, tl := range tools {
		if code, _, ex := f.as(t, "stale", tl.Name, map[string]any{"service": "acme"}); code != 200 || ex.ResponseHeader("WWW-Authenticate") != "" {
			t.Errorf("%s asks for a sign-in: HTTP %d", tl.Name, code)
		}
	}

	// Our own trouble is no reason to sign in again, and its text stays here.
	code, res, _ := f.as(t, "broken", toolMine, nil)
	if code != 200 || !res.IsError || strings.Contains(res.Content[0].Text, "secret-host") {
		t.Errorf("with the database away: HTTP %d %+v", code, res)
	}
}

// The list says which tools need a sign-in, what they change, and that none
// deletes. Without accounts they are not there at all.
func TestTheListOfOwnTools(t *testing.T) {
	f, _ := newPeople(t)

	var list struct {
		Tools []tool `json:"tools"`
	}

	if err := json.Unmarshal(f.rpc(t, "tools/list", nil).Result, &list); err != nil {
		t.Fatal(err)
	}

	if len(list.Tools) != len(tools)+len(mine)+len(alerting) || len(ownHandlers) != len(mine)+len(alerting) {
		t.Fatalf("%d tools listed, %d handlers", len(list.Tools), len(ownHandlers))
	}

	for _, tl := range list.Tools {
		_, own := ownHandlers[tl.Name]
		if len(tl.Security) != 1 || (tl.Security[0]["type"] == "oauth2") != own {
			t.Errorf("%s: %v", tl.Name, tl.Security)
		}

		if tl.Annotations.DestructiveHint || tl.Annotations.Title == "" {
			t.Errorf("%s: %+v", tl.Name, tl.Annotations)
		}

		if wantRead := !own || tl.Name == toolMine || tl.Name == toolAlerts; tl.Annotations.ReadOnlyHint != wantRead {
			t.Errorf("%s says read-only: %v", tl.Name, tl.Annotations.ReadOnlyHint)
		}
	}

	f.Account = nil
	if r := f.rpc(t, "tools/list", nil); strings.Contains(string(r.Result), "securitySchemes") || strings.Contains(string(r.Result), toolWatch+`"`) {
		t.Errorf("without accounts: %s", r.Result)
	}

	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": toolWatch}})
	if code, body, _ := f.post(t, string(b), nil); code != 200 || !strings.Contains(string(body), "error") {
		t.Errorf("watch without accounts: %d %s", code, body)
	}
}

func mustSay(t *testing.T, what string, c callResult, want ...string) {
	t.Helper()

	for _, w := range want {
		if !strings.Contains(c.Content[0].Text, w) {
			t.Errorf("%s lacks %q:\n%s", what, w, c.Content[0].Text)
		}
	}
}

func TestWatchSaysWhatHappensNext(t *testing.T) {
	f, p := newPeople(t)

	_, c, _ := f.as(t, "good", toolWatch, map[string]any{"address": "myapp.example"})
	mustSay(t, "watch", c, "Now watching https://myapp.example, every 5 minutes: it answers, in 184 ms at the last check",
		"after 3 failed checks in a row", "Alerts go by email to ada@example.com. Up to 4 emails a day go out at once; Slack and Discord have no such limit: https://opensi.health/app/channels",
		"which SI services does it use?")

	if p.in.Address != "myapp.example" || p.in.Uses != nil {
		t.Errorf("asked for %+v", p.in)
	}

	p.list.Projects[0] = aProject(func(w *account.Watched) {
		w.Added, w.Unknown = false, []string{"Nonesuch"}
		w.Uses = []account.ServiceRef{{ID: 1, Slug: "pages", Name: "Pages"}, {ID: 2, Slug: "acme", Name: "Acme"}}
	})

	_, c, _ = f.as(t, "good", toolWatch, map[string]any{"address": "myapp.example", "uses": []string{"pages", "acme", "Nonesuch"}})
	mustSay(t, "watch with uses", c, "Already watching", "- Pages’s status page reports a problem, since 12 Dec 14:54 UTC", "Acme", "We have no status for: Nonesuch.")

	if strings.Contains(c.Content[0].Text, "Next, ask") {
		t.Error("it asks what it uses again")
	}

	// A refusal is said as it is worded; anything else is not repeated.
	p.err = httpx.BadRequest("That address is not public.")
	if _, c, _ = f.as(t, "good", toolWatch, map[string]any{"address": "x"}); !c.IsError || c.Content[0].Text != "That address is not public." {
		t.Errorf("a refusal: %+v", c)
	}

	p.err = errors.New("insert into services: secret-host")
	if _, c, _ = f.as(t, "good", toolWatch, map[string]any{"address": "x"}); !c.IsError || strings.Contains(c.Content[0].Text, "secret") {
		t.Errorf("an error: %+v", c)
	}
}

func TestMyServicesSaysWhatFailsAndNeverWhy(t *testing.T) {
	f, p := newPeople(t)
	p.list.Mail = account.OwnMail{Used: 4, Limit: 4, Out: true}
	p.list.Projects = []account.Watched{aProject(func(w *account.Watched) {
		w.View.Live.State, w.View.Live.Reason, w.View.Live.Code = uint8(myservices.NotAnswering), "error_status", 503
		w.Uses = []account.ServiceRef{{ID: 1, Slug: "pages", Name: "Pages"}}
	}), aProject(func(w *account.Watched) { w.View.ID, w.View.Name = 42, "Blog" })}

	_, c, _ := f.as(t, "good", toolMine, nil)
	mustSay(t, "my_services", c, "1 of your 2 projects not answering.", "it has not answered since 12 Dec 14:00 UTC", "503", "  - Pages’s status page reports a problem",
		"What a service reports does not show why a project fails.", "Email is used up for today: until 00:00 UTC an alert by email waits for one mail tomorrow. Connect Slack or Discord to hear at once")

	for _, word := range []string{"because of", "caused by", "due to", "uptime"} {
		if strings.Contains(c.Content[0].Text, word) {
			t.Errorf("it says %q", word)
		}
	}

	p.list.Projects = nil
	_, c, _ = f.as(t, "good", toolMine, nil)
	mustSay(t, "my_services with none", c, "You are not watching anything yet.")
}

func TestStopAndTest(t *testing.T) {
	f, p := newPeople(t)

	_, c, _ := f.as(t, "good", toolStop, map[string]any{"project": "myapp.example"})
	mustSay(t, "stop_watching", c, "Paused myapp.example. Nothing is checked or sent, and its history is kept.")

	p.tests = []account.Tested{{Name: "Email", Target: "ada@example.com"}, {Name: "Slack", Target: "hooks.slack.com …", Err: httpx.BadRequest("The test did not go through: HTTP 404.")}}
	_, c, _ = f.as(t, "good", toolTest, nil)
	mustSay(t, "send_test_alert", c, "- Email (ada@example.com): sent.", "- Slack (hooks.slack.com …): not sent. The test did not go through: HTTP 404.")

	if got := strings.Join(p.calls, ","); got != "stop myapp.example,test" {
		t.Errorf("calls: %s", got)
	}
}

// One person's calls have a limit of their own, whatever address they come
// from: an assistant's servers share theirs with everybody.
func TestOnePersonsCallsAreLimited(t *testing.T) {
	f, _ := newPeople(t)
	f.PerPerson = httpx.NewLimiter(2, time.Minute)

	for i := range 3 {
		_, c, _ := f.as(t, "good", toolMine, nil)
		if c.IsError != (i == 2) {
			t.Errorf("call %s: %+v", strconv.Itoa(i+1), c)
		}
	}
}

// An app that can't start the sign-in by itself is told what to say: where the
// person signs in, that nothing secret is asked for in the chat, and the way
// without an app. Where nobody can have an account, none of it is there.
func TestAnAppIsToldWhereToSignIn(t *testing.T) {
	f, p := newPeople(t)

	for _, signup := range []bool{false, true} {
		p.signup = signup

		for _, want := range []string{"their app offers it in the chat, or in its settings for connectors", "Never ask them for a password or a sign-in code.", "without an app, at https://opensi.health/watch."} {
			if !strings.Contains(f.instructions(), want) {
				t.Errorf("signup %v: the instructions lack %q", signup, want)
			}
		}

		if got := strings.Contains(f.signInFirst(), "create_account"); got != signup {
			t.Errorf("signup %v: %q", signup, f.signInFirst())
		}
	}

	if got := newFixture(t).instructions(); got != instructions {
		t.Errorf("without accounts: %q", got)
	}
}
