package web

import (
	"bytes"
	"html"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// fineLineOf is the line of the products nothing is wrong with, as the home
// page shows it.
func fineLineOf(t *testing.T, w *Web, s *engine.Snapshot, now time.Time) string {
	t.Helper()

	var buf bytes.Buffer
	if err := w.sets["home"].ExecuteTemplate(&buf, "now-fine", fineOf(s, nowOf(s, w.hero(s, now), w.board(s, now), now))); err != nil {
		t.Fatalf("now-fine: %v", err)
	}

	return html.UnescapeString(buf.String())
}

// Who comes to ask whether Claude is down reads it on the first screen. A
// product is named there only when nothing we have speaks against it.
func TestTheFirstScreenSaysWhatIsFine(t *testing.T) {
	w, _ := site(t)
	now := w.Now()

	// fresh is the site's snapshot with a copy of the three services, so that a
	// case can change them.
	fresh := func(change func(s *engine.Snapshot, of func(string) *engine.Service)) *engine.Snapshot {
		s := *w.Engine.Snapshot().Public()
		s.Services, s.Others = append([]*engine.Service(nil), s.Services...), nil

		for _, v := range s.Services {
			switch v.Def.Slug {
			case "openai", "anthropic", "cursor":
				v.Status, v.Open, v.AlsoOpen, v.Maintenance, v.Crowd.Spike, v.Unmonitored = status.Operational, nil, nil, false, false, false
				v.HasO, v.Official = true, status.Operational
			}
		}

		if change != nil {
			change(&s, s.Service)
		}

		return &s
	}

	elsewhere := func(s *engine.Snapshot, _ func(string) *engine.Service) {
		s.Services = append(s.Services, having(numbered(9001, "alpha", status.Partial), "Chat is failing", now, time.Hour))
	}

	for name, tc := range map[string]struct {
		change func(*engine.Snapshot, func(string) *engine.Service)
		want   string
	}{
		"a problem elsewhere": {elsewhere, "No problem reported with ChatGPT, Claude or Cursor"},
		"one of them down": {func(_ *engine.Snapshot, of func(string) *engine.Service) {
			having(of("anthropic"), "Errors", now, time.Hour).Status = status.Partial
		}, "No problem reported with ChatGPT or Cursor"},
		"one not read": {func(s *engine.Snapshot, of func(string) *engine.Service) {
			elsewhere(s, of)

			of("openai").Status = status.NoData
		}, "No problem reported with Claude or Cursor"},
		"its page not read, while our own calls answer": {func(s *engine.Snapshot, of func(string) *engine.Service) {
			elsewhere(s, of)

			of("openai").Official = status.NoData
		}, "No problem reported with Claude or Cursor"},
		"an incident that is ending": {func(s *engine.Snapshot, of func(string) *engine.Service) {
			elsewhere(s, of)
			having(of("cursor"), "Slow", now, time.Hour)
		}, "No problem reported with ChatGPT or Claude"},
		"many reports of visitors": {func(s *engine.Snapshot, of func(string) *engine.Service) {
			elsewhere(s, of)

			of("anthropic").Crowd.Spike = true
			of("cursor").Maintenance = true
		}, "No problem reported with ChatGPT"},
		"an incident of another product of the page": {func(s *engine.Snapshot, of func(string) *engine.Service) {
			elsewhere(s, of)

			s.Others = []*incident.Incident{{ID: 7, ServiceID: of("openai").Def.ID, StartedAt: now.Add(-time.Hour)}}
		}, "No problem reported with Claude or Cursor"},
		"our own checks run late": {func(s *engine.Snapshot, _ func(string) *engine.Service) { s.MonitoringDegraded = true }, ""},
	} {
		line := fineLineOf(t, w, fresh(tc.change), now)
		if got := strings.ReplaceAll(strings.Join(strings.Fields(visible(line)), " "), " ,", ","); got != tc.want {
			t.Errorf("%s: the line reads %q, want %q", name, got, tc.want)
		}
	}

	// With no problem anywhere the line of now says it, and this one goes on.
	s := fresh(nil)
	for _, v := range s.Services {
		v.Status, v.Open, v.AlsoOpen = status.Operational, nil, nil
	}

	line := fineLineOf(t, w, s, now)
	if got := strings.ReplaceAll(strings.Join(strings.Fields(visible(line)), " "), " ,", ","); got != "That includes ChatGPT, Claude and Cursor" {
		t.Errorf("with no problem the line reads %q", got)
	}

	// Under "1 open incident" it would read as if the incident were of these.
	for _, ending := range []bool{false, true} {
		l := nowOf(s, w.hero(s, now), homeBoard{StillAll: 1, Ending: ending}, now)
		if l.Rest == "" || !fineOf(s, l).Beside {
			t.Errorf("beside %q the line says that it includes them", l.Rest)
		}
	}

	mustHave(t, "the line", line, `<a href="/is-chatgpt-down">ChatGPT</a>`, `<a href="/is-claude-down">Claude</a>`, `<a href="/is-cursor-down">Cursor</a>`)
}

// Who has an error message in hand is led to the page that reads it, from the
// pages they land on: the first screen's question, and the pages of the
// services whose messages it knows. No other service's page promises it.
func TestTheWayToTheErrorPage(t *testing.T) {
	w, _ := site(t)

	mustHave(t, "/", page(t, w, "/"), `href="/down-or-me">Paste your error message →</a>`)

	for _, path := range []string{"/status/anthropic", "/status/openai", "/is-claude-down", "/is-chatgpt-down"} {
		mustHave(t, path, page(t, w, path), `<a href="/down-or-me"`, "Got an error message?<span class=\"sr\"> See if it’s them or you</span> →")
	}

	for _, path := range []string{"/status/replit", "/is-replit-down"} {
		mustLack(t, path, page(t, w, path), "Got an error message?")
	}
}

// "Our own checks" reads as checks of every service: the home page names the
// ones we check, and /about answers why one would not go to a provider's page.
func TestTheHomePageNamesWhatWeCheckOurselves(t *testing.T) {
	w, _ := siteFrom(t, fixture{shipped: true})
	mustHave(t, "/", squeeze(untied(page(t, w, "/"))), "Each company’s own page shows only that company. We read official status pages and run our own checks of Anthropic")
	mustHave(t, "/about", page(t, w, "/about"), "Why not just read each provider’s own status page?")
}

// A light in the air of the city with no name beside it, over the logo of
// another service, reads as that service's problem: only what the line of now
// names has one.
func TestTheCityLightsOnlyWhatIsNamed(t *testing.T) {
	src, err := os.ReadFile("../../web/static/city.js")
	if err != nil {
		t.Fatal(err)
	}

	js := string(src)
	mustHave(t, "city.js", js, "s.lit = !said || said.indexOf(s.s) >= 0", "if (s.lit || s.mine) l.push(s.x, s.z, top(s), 1,", "if (s.lit || s.mine) { l = g.createLinearGradient")
}

// What an agent is let near is asked before a server is added: the page of each
// app says that ours reads, and wants nothing.
func TestTheAIPagesSayWhatTheServerCanDo(t *testing.T) {
	w, _ := site(t)
	mustHave(t, "/ai/claude", do(t, w.aiPage, in{url: "/ai/claude", path: map[string]string{"app": "claude"}}).body, "It can only read our public status. It needs no account and no key.")
}
