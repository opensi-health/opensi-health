package mcp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/web"
)

func (f *fixture) listed(t *testing.T) (names []string, raw string) {
	t.Helper()

	var list struct {
		Tools []tool `json:"tools"`
	}

	r := f.rpc(t, "tools/list", nil).Result
	if err := json.Unmarshal(r, &list); err != nil {
		t.Fatal(err)
	}

	for _, tl := range list.Tools {
		names = append(names, tl.Name)
	}

	return names, string(r)
}

// AG7: the tool is there only where agents may open accounts, and nothing
// speaks of it elsewhere.
func TestAG7SignupIsOnlyThereWhenItIsOn(t *testing.T) {
	f, p := newPeople(t)

	names, raw := f.listed(t)
	if slices.Contains(names, toolCreate) || strings.Contains(raw, keyArg) || strings.Contains(f.instructions(), toolCreate) {
		t.Error("switched off, the server speaks of it")
	}

	if r := f.rpc(t, "tools/call", map[string]any{"name": toolCreate, "arguments": map[string]any{"name": "x"}}); r.Error == nil || len(p.calls) != 0 {
		t.Errorf("switched off, it was called: %+v, %v", r.Error, p.calls)
	}

	p.signup = true

	if names, raw = f.listed(t); !slices.Contains(names, toolCreate) || strings.Count(raw, `"`+keyArg+`"`) != len(ownHandlers) || !strings.Contains(f.instructions(), toolCreate) {
		t.Errorf("switched on: %v, %d tools take a key", names, strings.Count(raw, `"`+keyArg+`"`))
	}

	if web.MCPSignupTool.Name != toolCreate {
		t.Errorf("the guides call it %s", web.MCPSignupTool.Name)
	}

	// The shared description of a tool is not changed by it.
	p.signup = false
	if _, raw = f.listed(t); strings.Contains(raw, keyArg) {
		t.Error("a list made earlier changed the tools")
	}

	// Switched off with accounts left, their keys still work as arguments,
	// and none is opened.
	p.agents = true
	if names, raw = f.listed(t); slices.Contains(names, toolCreate) || strings.Count(raw, `"`+keyArg+`"`) != len(ownHandlers) {
		t.Errorf("accounts left: %v", names)
	}
}

func TestAG7WithNoAgentsTheKeyArgumentIsUnknown(t *testing.T) {
	f, _ := newPeople(t)

	if _, c, _ := f.as(t, "good", toolAlerts, map[string]any{keyArg: "opensi_agent_x"}); !c.IsError || !strings.Contains(c.Content[0].Text, "takes no arguments") {
		t.Errorf("%+v", c)
	}
}

// AG7: the answer has the key, the link, the day and what comes next. A key
// is taken as a header or as an argument, and a wrong one never asks a
// person to sign in.
func TestAG7AnAgentsWayIn(t *testing.T) {
	f, p := newPeople(t)
	p.signup, p.unclaimed, p.scope = true, true, account.AlertScope

	_, c, _ := f.as(t, "", toolCreate, map[string]any{"name": "Nightly job"})
	mustSay(t, "create_account", c, "told only now: opensi_agent_k", "Authorization: Bearer <key>", keyArg, "1. add_alert_place", "2. alert_me", "Free covers 3",
		"https://health.example/claim?token=c", "ends on "+onDay(now.AddDate(0, 0, 3)), "lasts 90 days", "is responsible", "/terms#agents")

	if _, c, _ = f.as(t, "", toolCreate, map[string]any{"title": "x"}); !c.IsError {
		t.Errorf("took %+v", c)
	}

	p.now = claudeAlert(func(n *account.AlertsNow) {
		n.Claim, n.Ends, n.Places, n.Reaches = "https://health.example/claim?token=c", now.AddDate(0, 0, 3), nil, false
	})

	for name, call := range map[string]func() (int, callResult){
		"header": func() (int, callResult) { code, c, _ := f.as(t, "good", toolAlerts, nil); return code, c },
		"argument": func() (int, callResult) {
			code, c, _ := f.as(t, "", toolAlerts, map[string]any{keyArg: "good"})
			return code, c
		},
		"both": func() (int, callResult) {
			code, c, _ := f.as(t, "stale", toolAlerts, map[string]any{keyArg: " good "})
			return code, c
		},
	} {
		code, c := call()
		if code != 200 {
			t.Errorf("%s: HTTP %d", name, code)
		}

		mustSay(t, name, c, "there is no working place. Call add_alert_place.", "Nobody has taken this account over yet", "https://health.example/claim?token=c")
	}

	// Signed in to one account and given the key of another, it guesses at none.
	if _, c, _ := f.as(t, "good", toolAlerts, map[string]any{keyArg: "wrong"}); !c.IsError || !strings.Contains(c.Content[0].Text, "names another") {
		t.Errorf("two accounts at once: %+v", c)
	}

	if code, c, _ := f.as(t, "opensi_agent_ended", toolAlerts, nil); code != 200 || !c.IsError || !strings.Contains(c.Content[0].Text, "That key is not valid") {
		t.Errorf("a key that ended, as a header: HTTP %d %+v", code, c)
	}

	code, c, ex := f.as(t, "", toolAlerts, map[string]any{keyArg: "wrong"})
	if code != 200 || !c.IsError || ex.ResponseHeader("WWW-Authenticate") != "" || !strings.Contains(c.Content[0].Text, "is not valid") {
		t.Errorf("a wrong key: HTTP %d %+v", code, c)
	}

	if code, c, _ = f.as(t, "", toolAlerts, nil); code != 401 || !strings.Contains(c.Content[0].Text, "create_account opens an account of your own") {
		t.Errorf("no key: HTTP %d %+v", code, c)
	}

	// The key reaches the tool's arguments never.
	p.set = account.AlertsSet{Added: []account.ServiceRef{{Name: "Claude"}}}
	if _, c, _ = f.as(t, "", toolAlertMe, map[string]any{keyArg: "good", "services": []string{"claude"}}); c.IsError {
		t.Errorf("%+v", c)
	}

	// Websites of their own wait for a person.
	for name, in := range map[string]map[string]any{toolWatch: {"address": "myapp.example"}, toolMine: {}, toolStop: {"project": "myapp.example"}} {
		code, c, ex := f.as(t, "good", name, in)
		if code != 200 || !c.IsError || ex.ResponseHeader("WWW-Authenticate") != "" || !strings.Contains(c.Content[0].Text, "/claim?token=c") {
			t.Errorf("%s: HTTP %d %+v", name, code, c)
		}
	}

	p.tests = []account.Tested{{Name: "Slack", Target: "hooks.slack.com …1234"}}
	for name, in := range map[string]map[string]any{toolTest: {}, toolStop: {"service": "claude"}} {
		if _, c, _ := f.as(t, "good", name, in); c.IsError {
			t.Errorf("%s: %+v", name, c)
		}
	}

	if got := strings.Join(p.calls, ","); got != "open Nightly job,alert claude,test,stop alerts claude" && got != "open Nightly job,alert claude,stop alerts claude,test" {
		t.Errorf("calls %s", got)
	}

	// Past its changes of an hour it can still look.
	p.tooMany = true
	if _, c, _ = f.as(t, "good", toolAlertMe, map[string]any{"services": []string{"claude"}}); !c.IsError || !strings.Contains(c.Content[0].Text, "a lot of changes") {
		t.Errorf("%+v", c)
	}

	if _, c, _ = f.as(t, "good", toolAlerts, nil); c.IsError {
		t.Errorf("%+v", c)
	}

	p.err = httpx.TooMany("Several accounts were opened from this network lately.")
	if _, c, _ = f.as(t, "", toolCreate, map[string]any{"name": "x"}); !c.IsError || !strings.HasPrefix(c.Content[0].Text, "Several accounts") {
		t.Errorf("%+v", c)
	}
}
