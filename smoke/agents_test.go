package smoke

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// An account that an agent opened by itself, and what people then do with it
// on the site: one with nothing of their own takes it over, has one account
// after it and could undo it; one who uses an account already gets it beside theirs, and removes
// it again; an operator clears the ones nobody uses. Once on a desktop, once on
// a phone. It needs AGENT_SIGNUP, so it runs in run.sh --agents.

// tool calls one tool of /mcp as an agent would, and returns what it answered.
func tool(t *testing.T, client, key, name string, args map[string]any) (string, map[string]any) {
	t.Helper()

	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		t.Fatal(err)
	}

	req, err := http.NewRequest(http.MethodPost, baseURL+"/mcp", strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(clientHeader, client)

	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	resp, err := plain.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	defer resp.Body.Close()

	var out struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			Structured map[string]any `json:"structuredContent"`
		} `json:"result"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Result.IsError || len(out.Result.Content) == 0 {
		t.Fatalf("%s: HTTP %d, %+v, %v", name, resp.StatusCode, out, err)
	}

	return out.Result.Content[0].Text, out.Result.Structured
}

func TestAgentAccount(t *testing.T) {
	need(t)

	if os.Getenv("SMOKE_AGENTS") != "1" {
		t.Skip("agents can't open accounts on this server: run.sh --agents runs this")
	}

	for _, c := range []struct {
		name string
		opts []tabOption
	}{{"desktop", nil}, {"phone", []tabOption{phone()}}} {
		t.Run(c.name, func(t *testing.T) { handOver(t, c.name, c.opts) })
	}
}

func handOver(t *testing.T, screen string, opts []tabOption) {
	s := discover(t)
	from := address()

	made := func(who string) (key, link string) {
		_, a := tool(t, from, "", "create_account", map[string]any{"name": who})
		key, _ = a["account_key"].(string)
		link, _ = a["claim_link"].(string)

		if key == "" || !strings.HasPrefix(link, baseURL+"/claim?token=") {
			fatalf(t, "create_account: %v", a)
		}

		tool(t, from, key, "alert_me", map[string]any{"services": []string{s.slug}})

		return key, strings.TrimPrefix(link, baseURL)
	}

	name := func(n string) string { return "Smoke " + n + " " + screen }
	key, link := made(name("one"))
	placeOf(t, name("one"))

	p := open(t, opts...)

	fits := func(where string) {
		t.Helper()
		p.shot(screen + " " + where)
		p.clean(where)

		if over := p.overflow(); over > 0 {
			bug(t, "%s on a %s: the page scrolls sideways by %vpx", where, screen, over)
		}

		if screen != "phone" {
			return
		}

		if short := p.str(`[...document.querySelectorAll("main .bt, main .btn, main .btn2, .drawer .bt")].filter(e => e.getBoundingClientRect().height && e.getBoundingClientRect().height < 40).map(e => e.textContent.trim().slice(0, 40) + " " + e.getBoundingClientRect().height).join(" | ")`); short != "" {
			failf(t, "%s at 390px: controls under 40px tall: %s", where, short)
		}
	}

	// ---- somebody new ----
	p.goTo(link)

	if p.landed() != "/claim" || p.h1() != "Take over this account" || !strings.Contains(p.body(), name("one")) || strings.Contains(p.location(), "token") {
		fatalf(t, "the claim link: at %s with heading %q", p.location(), p.h1())
	}

	fits("claim, signed out")

	addr := email("claim-" + screen)
	p.clickThrough("Sign in to take it over", `main a[href^="/signin"]`)
	p.clickThrough("Get a sign-in link by email", `main a[href^="/signin/link"]`)
	p.fill("/signin/link", "#signin-email", addr)
	p.clickThrough("/signin/link: Email me a sign-in link", `form[action="/signin"] button[type="submit"]`)
	p.goTo(mail(t, addr, "/auth/magic?token="))
	p.until("signed in by the link, back at the claim", `location.pathname === "/claim" && document.querySelector('button[value="keep"]') !== null`)
	fits("claim, signed in")

	if st := p.clickThrough("Take over and keep the agent", `button[value="keep"]`); st != 200 || p.landed() != "/app/alerts" {
		fatalf(t, "taking it over: HTTP %d at %s, %q", st, p.location(), firstLine(p.body()))
	}

	fits("alerts, just taken over")

	if got := p.rows("#alerts"); len(got) != 1 {
		fatalf(t, "/app/alerts after taking it over: %q, want the agent's one alert", got)
	}

	p.goTo("/app/channels")
	fits("channels, with a place the agent added")

	// They have this one account, and can still undo it.
	p.goTo("/app/settings?tab=team")
	fits("team, for somebody new")

	if !p.has("#team-end") || p.has("#teams") {
		failf(t, "somebody new has two accounts, or can't undo what they took over")
	}

	// The agent goes on, and what it pauses can be resumed here.
	tool(t, from, key, "stop_watching", map[string]any{"service": s.slug})
	p.goTo("/app/alerts")
	fits("alerts, one the agent paused")
	p.goTo("/app/settings?tab=activity")
	fits("activity, with what the agent did")

	if !strings.Contains(p.body(), "through "+name("one")) {
		failf(t, "the log does not say that the agent did it: %q", firstLine(p.body()))
	}

	p.goTo("/app/services")
	fits("my services, with the agent connected")

	// The link worked once.
	other := open(t, opts...)
	other.goTo(link)

	if strings.Contains(other.body(), name("one")) || other.h1() != "This claim link no longer works" {
		failf(t, "the claim link still shows the account after it was used: %q", other.h1())
	}

	other.shot(screen + " claim, used already")
	other.goTo("/signout")

	none := open(t, opts...)
	none.goTo("/claim")
	none.shot(screen + " claim, without a link")

	// ---- somebody who uses an account already ----
	_, second := made(name("two"))
	p = open(t, opts...)
	busy := email("busy-" + screen)
	p.signIn(busy)
	p.goTo("/app/alerts")

	if st := p.post("/app/alerts", map[string][]string{"csrf": {p.csrf()}, "service": {s.slug}, "min_severity": {"major-outage"}}).Status; st >= 400 {
		fatalf(t, "adding an alert: HTTP %d", st)
	}

	p.goTo(second)
	p.until("the button is there", `document.querySelector('button[value="end"]') !== null`)

	if st := p.clickThrough("Take over without the agent", `button[value="end"]`); st != 200 || p.landed() != "/app/settings?tab=team" || !p.has("#teams") {
		fatalf(t, "taking a second one over: HTTP %d at %s", st, p.location())
	}

	fits("teams, with the one taken over beside it")

	if p.has("#team-end") {
		failf(t, "the account they had offers to be removed")
	}

	p.clickThrough("Switch", `#teams form[action="/app/team/switch"] button`)
	p.goTo("/app/settings?tab=team")
	fits("team, the account that was taken over")
	p.clickThrough("Remove this account", `#team-end button`)
	fits("team, asked before it is removed")

	if st := p.clickThrough("Remove this account, sure", `[role="alertdialog"] button[type="submit"]`); st != 200 || !strings.HasPrefix(p.landed(), "/app") {
		fatalf(t, "removing it: HTTP %d at %s", st, p.location())
	}

	fits("overview, after it was removed")
	p.goTo("/app/alerts")

	if got := p.rows("#alerts"); len(got) != 1 {
		failf(t, "the alert they had is gone: %q", got)
	}

	// ---- an operator ----
	made(name("three"))
	unusedFor(t, name("three"))

	p = open(t, opts...)
	p.signIn(adminEmail)
	p.goTo("/admin/agents")

	if !strings.Contains(p.body(), name("three")) {
		fatalf(t, "/admin/agents does not list the account")
	}

	fits("admin, accounts of agents")
	p.clickThrough("Remove unused ones", `a[href$="do=unused"]`)
	fits("admin, asked before the unused ones go")
	p.clickThrough("Remove, sure", `[role="alertdialog"] button[type="submit"]`)

	if strings.Contains(p.body(), name("three")) {
		failf(t, "the unused account is still there")
	}

	fits("admin, none left")
}

// agentRow runs one statement about the account an agent of this run opened. A
// place needs a call to Slack to be proven and an account needs a day to be
// unused, and this run has neither.
func agentRow(t *testing.T, who, stmt string) {
	t.Helper()

	name := os.Getenv("SMOKE_DB_NAME")
	if !regexp.MustCompile(`^opensi_smoke_[0-9]+$`).MatchString(name) || !regexp.MustCompile(`^[A-Za-z0-9 ]+$`).MatchString(who) {
		t.Fatalf("refusing to write to %q for %q", name, who)
	}

	out, err := exec.Command("mysql", "--protocol=TCP", "-h", os.Getenv("SMOKE_DB_HOST"), "-P", os.Getenv("SMOKE_DB_PORT"),
		"-u", os.Getenv("SMOKE_DB_USER"), "-D", name, "-e", fmt.Sprintf(stmt, who)).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func placeOf(t *testing.T, who string) {
	t.Helper()
	agentRow(t, who, `INSERT INTO alert_channels (team_id, kind, name, target, enabled, created_at)
		SELECT team_id, 'slack', '', 'hooks.slack.com ••••abcd', 1, UTC_TIMESTAMP() FROM agent_accounts WHERE agent = '%s'`)
}

func unusedFor(t *testing.T, who string) {
	t.Helper()
	agentRow(t, who, `UPDATE agent_accounts a JOIN app_grants g ON g.team_id = a.team_id SET a.created_at = a.created_at - INTERVAL 2 DAY,
		g.used_at = g.used_at - INTERVAL 2 DAY WHERE a.agent = '%s'`)
}
