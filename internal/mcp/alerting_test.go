package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/myservices"
)

func claudeAlert(change func(*account.AlertsNow)) account.AlertsNow {
	n := account.AlertsNow{
		Plan: "Free", Limit: 3, Covered: 1, Daily: true, Reaches: true,
		Alerts: []account.AlertAbout{{Service: account.ServiceRef{Slug: "claude", Name: "Claude"}, From: "Any problem", To: "Every channel", Mail: true, OnlyMail: true}},
		Places: []account.AlertPlace{{ID: 5, Kind: "Email", Shown: "ada@example.com", Last: "Nothing sent yet"}},
	}

	if change != nil {
		change(&n)
	}

	return n
}

// AG6: a connection that does not cover alerts is asked for more, the way an
// app reads it, and nothing is done.
func TestAG6AlertsNeedTheirOwnYes(t *testing.T) {
	f, p := newPeople(t)
	p.scope = account.AppScope

	for _, tl := range alerting {
		code, c, ex := f.as(t, "good", tl.Name, map[string]any{})
		if head := ex.ResponseHeader("WWW-Authenticate"); code != 403 || !c.IsError ||
			!strings.Contains(head, `error="insufficient_scope"`) || !strings.Contains(head, `scope="projects alerts"`) {
			t.Errorf("%s: HTTP %d, %q, %+v", tl.Name, code, head, c)
		}
	}

	if _, c, _ := f.as(t, "good", toolStop, map[string]any{"service": "claude"}); !c.IsError || !strings.Contains(c.Content[0].Text, "connect OpenSI Health again") {
		t.Errorf("stop_watching a service: %+v", c)
	}

	if len(p.calls) != 0 {
		t.Errorf("the account was asked: %v", p.calls)
	}

	if code, c, _ := f.as(t, "good", toolMine, nil); code != 200 || c.IsError {
		t.Errorf("my_services: HTTP %d %+v", code, c)
	}
}

// AG6: the answers say whether an outage would arrive, and what to do next
// when it would not.
func TestAG6TheAnswersSayWhetherItWouldArrive(t *testing.T) {
	f, p := newPeople(t)

	for _, c := range []struct {
		name string
		now  account.AlertsNow
		want []string
	}{
		{"by daily email", claudeAlert(nil), []string{"by email once a day", "add_alert_place", "- Claude: any problem, on, to every channel", "number 5, Email, ada@example.com: ready. Last message: nothing sent yet", "Free covers alerts about 3 services; 1 used"}},
		{"at once and by email", claudeAlert(func(n *account.AlertsNow) { n.Alerts[0].OnlyMail = false }), []string{"Alerts about Claude would reach the user as soon as we are sure of the problem. On Free, email about these services comes once a day."}},
		{"at once", claudeAlert(func(n *account.AlertsNow) { n.Daily = false }), []string{"Alerts about Claude would reach the user as soon as we are sure of the problem.\n"}},
		{"no alert", account.AlertsNow{Plan: "Free", Limit: 3}, []string{"No alert is set, so nothing would be sent. Call alert_me"}},
		{"no place", claudeAlert(func(n *account.AlertsNow) { n.Places, n.Reaches, n.Alerts[0].Nowhere = nil, false, true }), []string{"there is no working place. Call add_alert_place", "not sent: no working place"}},
		{"paused place", claudeAlert(func(n *account.AlertsNow) { n.Places[0].Paused, n.Reaches, n.Alerts[0].Nowhere = true, false, true }), []string{"there is no working place", "ada@example.com: paused"}},
		{"paused alert", claudeAlert(func(n *account.AlertsNow) { n.Alerts[0].Paused, n.Reaches = true, false }), []string{"Nothing would arrive.", "- Claude: it is paused. alert_me starts it again."}},
		{"past the plan", claudeAlert(func(n *account.AlertsNow) { n.Alerts[0].Quiet, n.Reaches = true, false }), []string{"the plan does not cover it"}},
	} {
		p.now = c.now
		_, got, _ := f.as(t, "good", toolAlerts, nil)
		mustSay(t, c.name, got, c.want...)
	}
}

func TestAG6SettingAndStopping(t *testing.T) {
	f, p := newPeople(t)
	p.now = claudeAlert(nil)

	p.set = account.AlertsSet{Added: []account.ServiceRef{{Name: "Claude"}}, Kept: []account.ServiceRef{{Name: "OpenAI"}}, Unknown: []string{"foo"}}
	_, c, _ := f.as(t, "good", toolAlertMe, map[string]any{"services": []string{"claude", "openai", "foo"}, "only_serious": true})
	mustSay(t, "alert_me", c, "Alerts are on for Claude.", "already for OpenAI", "We have no status for: foo.", "use watch")

	p.set = account.AlertsSet{Changed: []account.ServiceRef{{Name: "Claude"}}}
	_, c, _ = f.as(t, "good", toolAlertMe, map[string]any{"services": []string{"claude"}, "only_serious": true})
	mustSay(t, "changed", c, "The alerts for Claude are now about outages only, partial ones included.")

	// What an app can't do, removing, is not what it is told to do.
	p.err = account.CanAddAlert(account.Free, 3)
	if _, c, _ = f.as(t, "good", toolAlertMe, map[string]any{"services": []string{"claude"}}); !c.IsError || !strings.Contains(c.Content[0].Text, "Pause one with stop_watching to add another.") {
		t.Errorf("past the plan: %+v", c)
	}

	p.err = nil

	if _, c, _ = f.as(t, "good", toolAlertMe, map[string]any{"services": []string{"claude"}, "colour": 1}); !c.IsError || !strings.Contains(c.Content[0].Text, `there is no "colour"`) || strings.Contains(c.Content[0].Text, "json") {
		t.Errorf("an argument there is none of: %+v", c)
	}

	p.set = account.AlertsSet{Unknown: []string{"foo"}}
	if _, c, _ = f.as(t, "good", toolAlertMe, map[string]any{"services": []string{"foo"}}); !c.IsError {
		t.Errorf("nothing set is no error: %+v", c)
	}

	p.place = account.PlaceAdded{Waiting: true, Shown: "alerts.example.com …1234"}
	_, c, _ = f.as(t, "good", toolPlace, map[string]any{"address": "https://alerts.example.com/x"})
	mustSay(t, "waiting", c, "Not added yet.", "six-digit \"code\"", "15 minutes")

	p.place = account.PlaceAdded{ID: 5, Shown: "alerts.example.com …1234", Secret: "s3cret"}
	_, c, _ = f.as(t, "good", toolPlace, map[string]any{"address": "https://alerts.example.com/x", "code": "123456", "name": "Ops"})
	mustSay(t, "added", c, "Added alerts.example.com …1234.", "told only now: s3cret")

	p.place = account.PlaceAdded{ID: 5, Shown: "hooks.slack.com …1234"}
	_, c, _ = f.as(t, "good", toolPlace, map[string]any{"address": "https://hooks.slack.com/x"})
	mustSay(t, "slack", c, "A test message arrived there.")

	_, c, _ = f.as(t, "good", toolStop, map[string]any{"service": "claude"})
	mustSay(t, "stop a service", c, "Paused the alerts about Claude. alert_me starts them again.")

	_, c, _ = f.as(t, "good", toolStop, map[string]any{"place": "5"})
	mustSay(t, "stop a place", c, "Paused hooks.slack.com …abcd.")

	for _, bad := range []map[string]any{{}, {"service": "claude", "place": "5"}, {"project": "x", "service": "y"}, {"services": "x"}} {
		if _, c, _ = f.as(t, "good", toolStop, bad); !c.IsError {
			t.Errorf("stop_watching took %v", bad)
		}
	}

	for name, bad := range map[string]map[string]any{toolAlertMe: {}, toolPlace: {}, toolAlerts: {"x": 1}} {
		if _, c, _ = f.as(t, "good", name, bad); !c.IsError {
			t.Errorf("%s took %v", name, bad)
		}
	}

	want := "alert claude+openai+foo true,alert claude true,alert claude,alert foo,place https://alerts.example.com/x  ,place https://alerts.example.com/x Ops 123456,place https://hooks.slack.com/x  ,stop alerts claude,list,stop place 5,list"
	if got := strings.Join(p.calls, ","); got != want {
		t.Errorf("calls:\n%s\n%s", got, want)
	}

	p.err = httpx.BadRequest("Free covers 3 services.")
	for name, in := range map[string]map[string]any{toolAlertMe: {"services": []string{"a"}}, toolPlace: {"address": "https://x.example"}} {
		if _, c, _ = f.as(t, "good", name, in); !c.IsError || c.Content[0].Text != "Free covers 3 services." {
			t.Errorf("%s: %+v", name, c)
		}
	}
}

// AG6: what a call says is true of exactly the services it names, and each
// alert that is not sent is named with why.
func TestAG6EachAlertIsAnsweredForItself(t *testing.T) {
	f, p := newPeople(t)
	claude := account.ServiceRef{ID: 1, Slug: "claude", Name: "Claude"}
	openai := account.ServiceRef{ID: 2, Slug: "openai", Name: "OpenAI"}
	cursor := account.ServiceRef{ID: 3, Slug: "cursor", Name: "Cursor"}
	p.now = account.AlertsNow{Plan: "Free", Limit: 3, Reaches: true,
		Alerts: []account.AlertAbout{
			{Service: claude, From: "Any problem", To: "Slack"},
			{Service: openai, From: "Any problem", To: "Every channel", Quiet: true},
			{Service: cursor, From: "Any problem", To: "Nowhere", Nowhere: true},
		},
		Places: []account.AlertPlace{{ID: 5, Kind: "Slack", Shown: "hooks.slack.com"}},
	}

	p.set = account.AlertsSet{Added: []account.ServiceRef{openai}, Kept: []account.ServiceRef{cursor}}
	_, c, _ := f.as(t, "good", toolAlertMe, map[string]any{"services": []string{"openai", "cursor"}})
	mustSay(t, "not sent", c, "Nothing would arrive.", "An alert is set for OpenAI, and is not sent", "- OpenAI: the plan does not cover it", "- Cursor: no place it goes to is working")

	if got := c.Content[0].Text; strings.Contains(got, "Claude") || strings.Contains(got, "Alerts are on") || strings.Contains(got, "would reach") {
		t.Errorf("says more than is so: %s", got)
	}

	_, c, _ = f.as(t, "good", toolAlerts, nil)
	mustSay(t, "all of them", c, "Alerts about Claude would reach the user", "- OpenAI: the plan", "- Cursor: no place")

	p.now.Places[0].Paused, p.now.Alerts[0].Nowhere, p.now.Websites = true, true, 1
	_, c, _ = f.as(t, "good", toolStop, map[string]any{"place": "5"})
	mustSay(t, "the last place", c, "there is no working place", "Alerts about websites and APIs of the user's own are not sent either")
}

// Each website of the person's own is told of by its own places, whatever the
// account has beside them.
func TestAG6EachWebsiteIsToldOfByItsOwnPlaces(t *testing.T) {
	f, p := newPeople(t)
	p.list.Channels, p.list.Paused = []string{"Email"}, []string{"Slack"}
	p.list.Projects = []account.Watched{
		aProject(func(w *account.Watched) { w.Places = account.Places{Paused: []string{"Slack"}} }),
		aProject(func(w *account.Watched) { w.View.ID, w.View.Name = 42, "Blog" }),
	}

	_, c, _ := f.as(t, "good", toolMine, nil)
	mustSay(t, "my_services", c, "  Nothing is sent about it: every place it goes to is paused. add_alert_place with the same address starts one again, but not an email place",
		"  Its alerts go by email to ada@example.com.", "Each line above says where its alerts go.")

	if got := c.Content[0].Text; strings.Contains(got, "\nAlerts go by") {
		t.Errorf("said of the account: %s", got)
	}

	data := string(c.Structured)
	if !strings.Contains(data, `"alerts_go_to":["email to ada@example.com"]`) {
		t.Error(data)
	}

	// The account's places are not given as where all of them go.
	var whole map[string]json.RawMessage
	if err := json.Unmarshal(c.Structured, &whole); err != nil || whole["alerts_go_to"] != nil || !strings.Contains(data, `"alerts_go_to":[]`) {
		t.Errorf("%s, %v", data, err)
	}

	_, c, _ = f.as(t, "good", toolWatch, map[string]any{"address": "myapp.example"})
	mustSay(t, "watch", c, "Nothing is sent about it: every place it goes to is paused.")

	if got := c.Content[0].Text; strings.Contains(got, "Alerts go by") || strings.Contains(got, "every place is paused") {
		t.Errorf("watch: %s", got)
	}

	// Stopping names the websites that nothing is sent about now.
	p.stopped = "hooks.slack.com …abcd"
	p.now = account.AlertsNow{Plan: "Free", Limit: 3, Websites: 2, Places: []account.AlertPlace{{ID: 5, Kind: "Slack", Shown: p.stopped, Paused: true}}}
	_, c, _ = f.as(t, "good", toolStop, map[string]any{"place": "5"})
	mustSay(t, "stop", c, "No alert about a service is set.", "Nothing is sent now about these websites and APIs of the user's own: myapp.example.")

	// A paused email place is resumed on the site.
	p.now.Places = []account.AlertPlace{{ID: 6, Kind: "Email", Shown: p.stopped, Paused: true}}
	_, c, _ = f.as(t, "good", toolStop, map[string]any{"place": "6"})
	mustSay(t, "stop email", c, "The user resumes it at https://opensi.health/app/channels.")

	if strings.Contains(c.Content[0].Text, "starts it again") {
		t.Errorf("stop email: %s", c.Content[0].Text)
	}

	p.list.Paused, p.list.Channels = []string{"Email"}, nil
	p.list.Projects = []account.Watched{aProject(nil)}
	_, c, _ = f.as(t, "good", toolMine, nil)
	mustSay(t, "email paused", c, "every place it goes to is paused. The user resumes it at https://opensi.health/app/channels.")

	// A place started again is not told of what went down meanwhile.
	p.place = account.PlaceAdded{Resumed: true, Shown: "hooks.slack.com …abcd"}
	p.list.Projects = []account.Watched{aProject(func(w *account.Watched) { w.View.Live.State = uint8(myservices.NotAnswering) })}
	_, c, _ = f.as(t, "good", toolPlace, map[string]any{"address": "https://hooks.slack.com/x"})
	mustSay(t, "resumed", c, "myapp.example: not answering now. This place is not told of what happened to a website while it was paused.")
}

// Of a website that is not checked no alert is told of, and what holds for the
// email of a day is said where the websites go to different places.
func TestAG6AWebsiteThatIsNotCheckedIsToldOfNoPlace(t *testing.T) {
	f, p := newPeople(t)
	p.list.Channels = []string{"Email", "Slack"}
	p.list.Projects = []account.Watched{
		aProject(func(w *account.Watched) { w.View.PausedAt = now }),
		aProject(func(w *account.Watched) { w.View.ID, w.View.Name, w.View.Live.OverPlan = 42, "Blog", true }),
		aProject(func(w *account.Watched) { w.View.ID, w.View.Name, w.View.Live.OwnerRefused = 43, "Shop", true }),
	}

	_, c, _ := f.as(t, "good", toolMine, nil)
	if got := c.Content[0].Text; strings.Contains(got, "Its alerts") || strings.Contains(got, "Each line above") {
		t.Errorf("my_services: %s", got)
	}

	var data struct {
		Projects []map[string]json.RawMessage `json:"projects"`
	}

	if err := json.Unmarshal(c.Structured, &data); err != nil || len(data.Projects) != 3 {
		t.Fatalf("%s, %v", c.Structured, err)
	}

	for _, p := range data.Projects {
		if p["alerts_go_to"] != nil {
			t.Errorf("%s", c.Structured)
		}
	}

	p.list.Projects = []account.Watched{
		aProject(func(w *account.Watched) { w.Places = account.Places{Channels: []string{"Slack"}} }),
		aProject(func(w *account.Watched) { w.View.ID, w.View.Name = 42, "Blog" }),
	}
	_, c, _ = f.as(t, "good", toolMine, nil)
	mustSay(t, "places differ", c, "Each line above says where its alerts go.", "Up to 4 emails a day go out at once; Slack and Discord have no such limit")

	// A place started again speaks of the websites that go to it only.
	p.place = account.PlaceAdded{Resumed: true, ID: 9, Shown: "hooks.slack.com …abcd"}
	p.list.Projects = []account.Watched{aProject(func(w *account.Watched) {
		w.View.Live.State, w.View.Channels = uint8(myservices.NotAnswering), []uint64{5}
	})}
	_, c, _ = f.as(t, "good", toolPlace, map[string]any{"address": "https://hooks.slack.com/x"})

	if strings.Contains(c.Content[0].Text, "not answering now") {
		t.Errorf("another place: %s", c.Content[0].Text)
	}
}

// A name that nearly spells one of ours is offered.
func TestAnUnknownNameIsOfferedTheNearOne(t *testing.T) {
	f, p := newPeople(t)
	p.set = account.AlertsSet{Unknown: []string{"Acmee"}}
	p.list.Projects[0] = aProject(func(w *account.Watched) { w.Unknown = []string{"Acmee"} })

	for tool, in := range map[string]map[string]any{toolAlertMe: {"services": []string{"Acmee"}}, toolWatch: {"address": "myapp.example", "uses": []string{"Acmee"}}} {
		_, c, _ := f.as(t, "good", tool, in)
		mustSay(t, tool, c, "Did you mean Acme for Acmee?")
	}
}
