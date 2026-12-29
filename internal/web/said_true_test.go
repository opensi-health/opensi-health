package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A service read from another owner's page has no status page of its own.
func TestAnOwnersPageIsNeverCalledTheServicesOwn(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	v := svc("codex", "OpenAI Codex", "", catalog.CatCoding, status.Operational)
	v.Def.Official = &catalog.OfficialSpec{Owner: "OpenAI"}
	v.OfficialAt = now

	verdict := *v
	verdict.Measured, verdict.Models = status.Operational, []*engine.Model{{}}
	qa := officialPageQA(v, "https://status.openai.com")
	line := RowLine(&incident.Incident{ServiceName: "OpenAI Codex", StartedAt: now,
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "服务异常"}}, now)

	for _, got := range []string{qa.Q + " " + qa.A, answerDetail(v, now, false), verdictOf(&verdict).Text, line.Title} {
		if strings.Contains(got, "official OpenAI Codex status page") || strings.Contains(got, "Codex’s") {
			t.Errorf("a page the service does not have: %q", got)
		}
	}

	if !strings.Contains(qa.A, "OpenAI Codex is reported on OpenAI’s official status page: https://status.openai.com.") ||
		strings.Contains(qa.A, "our own checks") {
		t.Errorf("the answer on the page's address is %q", qa.A)
	}
}

// While a page lists an incident whose part is green, "no problem" and "no
// incidents" are never said of it alone.
func TestAGreenPartWithAListedIncidentIsSaidSo(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	v := svc("acme", "Acme", "", catalog.CatLLM, status.Operational)
	v.OfficialAt, v.PageLists = now, true
	open := &incident.Incident{StartedAt: now.Add(-time.Hour), Detail: incident.Detail{Source: incident.SourceOfficial, VendorID: "x1"}}
	v.Open = open

	ours := *v
	ours.Measured, ours.Models = status.Operational, []*engine.Model{{}}
	_, signal, _ := signalText(v, now)

	for name, got := range map[string]string{
		"the answer":  Answer(v, false),
		"the verdict": verdictOf(&ours).Text, "the signal": signal, "the card": embedLine(v, now),
	} {
		if !strings.Contains(strings.ToLower(got), "shows no problem now") || !strings.Contains(got, "listed") && !strings.Contains(got, "lists") {
			t.Errorf("%s is %q", name, got)
		}
	}

	w, _ := site(t)
	def := *v.Def
	def.Official = &catalog.OfficialSpec{}
	supplier := *v
	supplier.Def = &def

	if got := ownReport(w.Engine.Snapshot(), engine.Upstream{Slug: "openai", Name: "OpenAI"}, &supplier); !strings.Contains(got, stillOpen) {
		t.Errorf("as a supplier: %q", got)
	}

	// The detail under the answer does not say it a second time.
	if got, want := answerDetail(v, now, false), "We last read it just now, and we don’t make our own calls to this service."; got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}

	// Once the page no longer lists it, it reports no problem again. One read
	// from the page's headline alone was never listed.
	headline := *open
	headline.Detail.VendorID, headline.Detail.Headline, headline.Detail.OfficialTitle = "", "Partial System Outage", "Partial System Outage"
	open.Detail.RecoveringSince = now

	for name, inc := range map[string]*incident.Incident{"recovering": open, "a headline": &headline} {
		v.Open = inc
		if got := Answer(v, false); got != "Acme’s status page reports no problem" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A long-running regional event is a problem a provider reports, so the home
// page says only that none reports a wide one.
func TestARegionalEventLeavesNoWideProblem(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	v := svc("acme", "Acme", "", catalog.CatInfra, status.Operational)
	s := &engine.Snapshot{Services: []*engine.Service{v}, Totals: engine.Totals{Monitored: 1}}

	if got := w.hero(s, now).Title; got != "No service reports a problem" {
		t.Errorf("with no event the hero is %q", got)
	}

	s.LongRunning = []*incident.Incident{{ID: 1, StartedAt: now.Add(-time.Hour), Detail: incident.Detail{LongRunning: true}}}
	v.LongRunning = s.LongRunning[0]

	if len(longEvents(s)) == 0 {
		t.Fatal("the event is not listed: the test proves nothing")
	}

	if got := w.hero(s, now).Title; got != "No service reports a wide problem" {
		t.Errorf("the hero is %q", got)
	}

	if got := nowOf(s, w.hero(s, now), w.board(s, now), now); got.Text != "No wide problems reported right now" || got.Rest != "1 open incident" {
		t.Errorf("the line of now says %q, and %q beside it", got.Text, got.Rest)
	}
}

func TestOnlyWhatWeTrackIsPromised(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for name, tc := range map[string]struct{ body, want string }{
		"/pricing":  {do(t, w.static_("pricing"), in{}).body, "Live status for every Super Intelligence service we track is free"},
		"/tools":    {do(t, w.tools, in{}).body, "Live status for every Super Intelligence service we track: "},
		"/llms.txt": {do(t, w.llms, in{}).body, "answers for every service we track;"},
	} {
		if !strings.Contains(untied(tc.body), tc.want) {
			t.Errorf("%s does not say %q", name, tc.want)
		}
	}
}

// An incident read from a status page takes the provider's times where the
// page gives them, and says which are our own.
func TestHowAnIncidentIsDatedIsSaid(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	body := untied(do(t, w.static_("methodology"), in{}).body)

	for _, want := range []string{"Its start is the provider’s own where the page gives one", "Its end is the provider’s own where the page gives one",
		"An incident we measure</strong>"} {
		if !strings.Contains(body, want) {
			t.Errorf("the methodology does not say %q", want)
		}
	}

	if strings.Contains(body, "We date an incident from our own first reading") {
		t.Error("the methodology dates every incident from our reading")
	}

	outages := do(t, w.outages, in{path: map[string]string{"slug": "anthropic"}})
	if outages.code != 200 || !strings.Contains(untied(outages.body), "where the page gives no end, the end is our own reading") {
		t.Errorf("/outages/anthropic (%d) does not say where an end comes from", outages.code)
	}

	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	inc := &incident.Incident{StartedAt: at, Detail: incident.Detail{Source: incident.SourceOfficial}}

	if got := startedLine(inc); !strings.HasSuffix(got, "(our first reading of it)") {
		t.Errorf("a start of ours reads %q", got)
	}

	inc.Detail.VendorStarted = at.Add(-time.Hour)
	if got := startedLine(inc); strings.Contains(got, "(our first reading of it)") {
		t.Errorf("the provider's start reads %q", got)
	}
}

// A page that monitors none of its parts was read: it is not called unread,
// and nothing says that the service works.
func TestAPageThatMonitorsNothingIsSaidSo(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	v := svc("smithery", "Smithery", "", catalog.CatAgents, status.NoData)
	v.Def.Official = &catalog.OfficialSpec{}
	v.HasO, v.Official, v.Source, v.Unmonitored, v.OfficialAt = true, status.NoData, "", true, now
	_, signal, _ := signalText(v, now)

	for name, got := range map[string]string{
		"the answer and its detail": Answer(v, false) + ". " + answerDetail(v, now, false), "the answer": Answer(v, false), "the signal": signal,
		"the card": embedLine(v, now), "the source": sourceLine(v),
	} {
		if !strings.Contains(got, "oesn’t monitor the parts it lists") || strings.Contains(got, "couldn’t read") {
			t.Errorf("%s is %q", name, got)
		}
	}

	if got := answerDetail(v, now, false); !strings.HasPrefix(got, "So we can’t tell from it whether Smithery works.") {
		t.Errorf("the detail is %q", got)
	}

	s := &engine.Snapshot{Services: []*engine.Service{v}}
	if n := Unread(s); n != 0 {
		t.Errorf("%d pages counted as not read", n)
	}

	if !present(v) {
		t.Error("its page is gone")
	}

	v.Unmonitored, v.Recent = false, []*incident.Incident{{StartedAt: now}}
	if got := Answer(v, false); Unread(s) != 1 || !strings.Contains(got, "couldn’t read") {
		t.Errorf("a page that was not read: %q", got)
	}
}
