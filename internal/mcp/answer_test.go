package mcp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// answerOf is what an app that shows only the structured content can say.
func answerOf(t *testing.T, structured any) string {
	t.Helper()

	b, err := json.Marshal(structured)
	if err != nil {
		t.Fatal(err)
	}

	var out struct {
		Answer string `json:"answer"`
	}

	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}

	return out.Answer
}

// MC1: Claude shows the model the structured content and not the text, so an
// empty list says there too that it may not mean "no incident".
func TestMC1AnEmptyListSaysWhyInTheStructuredContent(t *testing.T) {
	f := newFixture(t)

	if got := answerOf(t, f.call(t, "get_incidents", map[string]any{"service": "acme"}).Structured); !strings.HasPrefix(got, "No incidents of Acme since") {
		t.Errorf("acme: %q", got)
	}

	for _, m := range f.cat.Service("pages").Monitors {
		f.eng.Ingest(probe.Result{MonitorID: m.ID, At: now, Class: probe.OK, Total: time.Second, Official: &probe.OfficialState{
			State: probe.OfficialUnknown, Unmonitored: true, Listed: true,
		}})
	}

	f.eng.LoadIncidents(nil)
	f.eng.Build(now)

	got := answerOf(t, f.call(t, "get_incidents", map[string]any{"service": "pages"}).Structured)
	if !strings.Contains(got, "an empty list here does not mean there was no incident") {
		t.Errorf("a page that monitors nothing: %q", got)
	}
}

// MC1: the first paragraph of the open tools' text, and every sentence that is
// no row of a list, is in the structured content.
func TestMC1TheStructuredContentSaysWhatTheTextSays(t *testing.T) {
	f := newFixture(t)
	f.cat.Links = []*catalog.Link{{Service: "acme", Uses: "gate", Kind: "gateway", Strength: "part", Part: "the chat",
		Source: "https://acme.example.test/s", Quote: "Our AI chat goes through Gate.", SaidBy: "service", Checked: "2026-12-12", CheckedAt: now}}
	f.eng.Build(now)

	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"list_services", nil},
		{"list_services", map[string]any{"problems_only": true}},
		{"list_services", map[string]any{"category": "gateway"}},
		{"get_incidents", nil},
		{"get_incidents", map[string]any{"since": "2020-01-01", "limit": 1}},
		{"get_impact", map[string]any{"provider": "gate"}},
		{"get_impact", map[string]any{"provider": "acme"}},
	} {
		res := f.call(t, c.tool, c.args)

		var data map[string]any
		if err := json.Unmarshal(res.Structured, &data); err != nil {
			t.Fatal(err)
		}

		said, _ := data["answer"].(string)
		notes, _ := data["notes"].([]any)

		for _, n := range notes {
			said += "\n" + n.(string)
		}

		if h, ok := data["heading"].(string); ok {
			said += "\n" + h
		}

		for _, line := range strings.Split(res.text(), "\n") {
			// Rows are in the lists, a title ends in a colon, and the page is "url".
			if line == "" || strings.HasPrefix(line, "- ") || strings.HasSuffix(line, ":") || strings.HasPrefix(line, "Page: ") {
				continue
			}

			if !strings.Contains(said, line) {
				t.Errorf("%s %v: only the text says %q; the structured content says %q", c.tool, c.args, line, said)
			}
		}
	}
}

// MC1: what a person's own tools say is there whole: where the alerts go, what
// to ask next, what was not sent.
func TestMC1OwnToolsSayAllOfItInTheStructuredContent(t *testing.T) {
	f, p := newPeople(t)
	p.now = claudeAlert(nil)
	p.set = account.AlertsSet{Added: []account.ServiceRef{{Slug: "claude", Name: "Claude"}}}
	p.place = account.PlaceAdded{ID: 5, Shown: "hooks.slack.com …"}
	p.tests = []account.Tested{{Name: "Slack", Target: "hooks.slack.com …", Err: httpx.BadRequest("The test did not go through: HTTP 404.")}}
	p.signup = true

	_, c, _ := f.as(t, "good", toolMine, nil)
	if b, _ := json.Marshal(c.Structured); !strings.Contains(string(b), `"alerts_go_to":["email to ada@example.com"]`) {
		t.Errorf("my_services does not say where the alerts go: %s", b)
	}

	for tool, args := range map[string]map[string]any{
		toolWatch:   {"address": "myapp.example"},
		toolMine:    nil,
		toolStop:    {"project": "myapp.example"},
		toolTest:    nil,
		toolAlertMe: {"services": []string{"claude"}},
		toolPlace:   {"address": "https://hooks.slack.com/x"},
		toolAlerts:  nil,
		toolCreate:  {"name": "Claude Code"},
	} {
		code, c, _ := f.as(t, "good", tool, args)
		if code != 200 || c.IsError {
			t.Errorf("%s: HTTP %d %+v", tool, code, c)
			continue
		}

		if got := answerOf(t, c.Structured); got == "" || got != strings.TrimSpace(c.Content[0].Text) {
			t.Errorf("%s: the structured content says %q, the text %q", tool, got, c.Content[0].Text)
		}
	}
}

// MC1: an incident that shows no problem now is "recovering" in the data too,
// and is given no level of now beside a summary that says it is quiet.
func TestMC1ARecoveringIncidentIsMarked(t *testing.T) {
	f := newFixture(t)
	inc := incident.Incident{ID: 5, ServiceID: f.cat.Service("acme").ID, Service: "acme", ServiceName: "Acme",
		Severity: status.Partial, Current: status.Partial, StartedAt: now.Add(-time.Hour),
		Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Errors"}}
	snap := f.eng.Snapshot()

	if o := f.incidentOut(snap, &inc, now); o.Recovering || o.SeverityNow != "partial-outage" {
		t.Errorf("going on: %+v", o)
	}

	inc.Detail.RecoveringSince = now.Add(-4 * time.Minute)

	if o := f.incidentOut(snap, &inc, now); !o.Recovering || o.SeverityNow != "" {
		t.Errorf("recovering: %+v", o)
	}
}

// MC1: a page can show no problem while its incident is still open: the row of
// the list holds that incident.
func TestMC1ARowHoldsItsOpenIncident(t *testing.T) {
	f := newFixture(t)

	var list struct {
		Services []ServiceOut `json:"services"`
	}

	if err := json.Unmarshal(f.call(t, "list_services", nil).Structured, &list); err != nil {
		t.Fatal(err)
	}

	for _, o := range list.Services {
		if (o.Open != nil) != (o.Slug == "pages") {
			t.Errorf("%s: open incident %+v", o.Slug, o.Open)
		}
	}
}

// A name the catalog has and nothing was read of yet is not said to be unknown.
func TestAServiceNotReadYetIsNotCalledUnknown(t *testing.T) {
	f := newFixture(t)
	f.cat.Services = append(f.cat.Services, &catalog.Service{Slug: "newone", Name: "New One"})

	if c := f.call(t, "get_status", map[string]any{"service": "new one"}); !c.IsError || c.text() != "OpenSI Health has no reading of New One yet, so it can’t say how it is doing." {
		t.Errorf("%q", c.text())
	}
}

// An incident on a page that is of another product is not given for the one
// asked about: Google's page is of the Gemini app, and our calls reach the API.
func TestAnIncidentOfAnotherProductIsNotGiven(t *testing.T) {
	f := newFixture(t)
	v := *f.eng.Snapshot().Service("acme")
	def := *v.Def
	def.Official = &catalog.OfficialSpec{Page: "https://status.acme.example", Excludes: &catalog.Excluded{Name: "Acme API", Slugs: []string{"acme-api"}, Called: true}}
	v.Def, v.Measured, v.MeasuredVia, v.HasM = &def, status.Operational, "", true
	v.Official, v.HasO = status.Partial, true
	v.Open = &incident.Incident{ID: 5, ServiceID: def.ID, Service: "acme", ServiceName: "Acme app", Severity: status.Partial, Current: status.Partial, StartedAt: now.Add(-time.Hour)}

	if o := f.serviceOut(f.eng.Snapshot(), &v, "acme-api", true); o.Open != nil || o.Official != nil || o.Name != "Acme API" || o.Status != "operational" {
		t.Errorf("the API: %+v", o)
	}

	if o := f.serviceOut(f.eng.Snapshot(), &v, "", true); o.Open == nil || o.Official == nil {
		t.Errorf("the service itself: %+v", o)
	}
}

// A list of incidents asked for by the product the page leaves out says so.
func TestIncidentsAskedByTheLeftOutProductSaySo(t *testing.T) {
	f := newFixture(t)
	def := f.eng.Snapshot().Service("acme").Def
	def.Also = append(def.Also, &catalog.Named{Name: "Acme API", Slug: "acme-api"})
	def.Official = &catalog.OfficialSpec{Page: "https://status.acme.example", Covers: "the Acme app, not the Acme API",
		Excludes: &catalog.Excluded{Name: "Acme API", Slugs: []string{"acme-api"}, Called: true}}

	const note = "The official page we read is for the Acme app, not the Acme API."

	for asked, want := range map[string]bool{"Acme API": true, "acme": false} {
		var data struct {
			Answer string `json:"answer"`
		}

		if err := json.Unmarshal(f.call(t, "get_incidents", map[string]any{"service": asked}).Structured, &data); err != nil {
			t.Fatal(err)
		}

		if strings.Contains(data.Answer, note) != want {
			t.Errorf("%s: %q", asked, data.Answer)
		}
	}
}

// A plain row is short, since there are hundreds. Whatever its answer adds
// keeps it full.
func TestAListRowIsShortOnlyWhenItsAnswerIsThePlainOne(t *testing.T) {
	quietDay := &engine.Snapshot{}
	v := &engine.Service{Def: &catalog.Service{Slug: "a", Name: "Acme"}, Status: status.Operational, Source: engine.SourceOfficial}
	plain := ServiceOut{Slug: "a", Name: "Acme", Category: "app", Status: "operational", Answer: "Acme’s status page reports no problem",
		URL: "https://opensi.health/status/a"}

	if r, ok := row(quietDay, v, plain).(quiet); !ok || r != (quiet{"a", "Acme", "app", "operational", "https://opensi.health/status/a"}) {
		t.Errorf("a plain row: %+v", row(quietDay, v, plain))
	}

	region, covers, long := plain, plain, plain
	region.Answer += " with Acme in us-east-1"
	covers.Covers = "The official page we read is for the app, not the API."
	long.LongRunning = &IncidentOut{}

	for name, o := range map[string]ServiceOut{"one region": region, "another product": covers, "a long event": long} {
		if _, ok := row(quietDay, v, o).(ServiceOut); !ok {
			t.Errorf("%s: the row lost its answer", name)
		}
	}

	for name, change := range map[string]func(*engine.Service){
		"a problem":              func(v *engine.Service) { v.Status = status.Degraded },
		"no data":                func(v *engine.Service) { v.Status = status.NoData },
		"ours":                   func(v *engine.Service) { v.Source = engine.SourceMeasured },
		"an incident still open": func(v *engine.Service) { v.Open = &incident.Incident{} },
		"a second one":           func(v *engine.Service) { v.AlsoOpen = []*incident.Incident{{}} },
		"planned work":           func(v *engine.Service) { v.Maintenance = true },
		"many reports":           func(v *engine.Service) { v.Crowd.Spike = true },
	} {
		w := *v
		if change(&w); true {
			if _, ok := row(quietDay, &w, plain).(ServiceOut); !ok {
				t.Errorf("%s: the row lost its answer", name)
			}
		}
	}
}

// A slip of the keys is offered and never answered for.
func TestAMistypedNameIsOfferedTheNearOne(t *testing.T) {
	f := newFixture(t)

	for _, tool := range []string{"get_status", "get_incidents"} {
		c := f.call(t, tool, map[string]any{"service": "acmchat"})
		if !c.IsError || c.text() != "OpenSI Health does not watch a service called acmchat. Did you mean AcmeChat? If so, call again with that name." {
			t.Errorf("%s: %q", tool, c.text())
		}

		c = f.call(t, tool, map[string]any{"service": "Netflix"})
		if !c.IsError || c.text() != "OpenSI Health does not watch a service called Netflix, so it can’t say how it is doing. list_services has every service it watches." {
			t.Errorf("%s: %q", tool, c.text())
		}

		// A service that no list shows is not offered.
		if c = f.call(t, tool, map[string]any{"service": "ghosst"}); strings.Contains(c.text(), "Did you mean") {
			t.Errorf("%s: %q", tool, c.text())
		}
	}

	if c := f.call(t, "get_impact", map[string]any{"provider": "acmchat"}); !c.IsError || !strings.Contains(c.text(), "Did you mean AcmeChat? If so, call again with that name.") {
		t.Errorf("get_impact: %q", c.text())
	}
}

// listRoom is how many bytes the whole list may take: Claude cut off the 55 KB
// it was before, with 197 services.
const listRoom = 35_000

// The shipped catalog on a quiet day, as an app reads it.
func TestTheWholeListFitsInAnAnswer(t *testing.T) {
	holder, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	eng := engine.New(engine.Options{
		Config: holder, Region: "bom", Getenv: func(string) string { return "" },
		Simulated: func(*catalog.Monitor) bool { return false }, Heartbeat: func() time.Time { return now },
	})

	for i := range 3 {
		at := now.Add(time.Duration(i-3) * time.Minute)

		for _, m := range holder.Get().Catalog.Monitors {
			if m.Mode == catalog.ModeOfficial {
				eng.Ingest(probe.Result{MonitorID: m.ID, At: at, Region: "bom", Class: probe.OK, Total: time.Second, HTTP: 200,
					Official: &probe.OfficialState{State: probe.OfficialOperational, Description: "All Systems Operational"}})
			}
		}

		eng.Step(at.Add(50 * time.Second))
	}

	eng.Build(now)

	f := &fixture{Server: New(Deps{Engine: eng, Now: func() time.Time { return now }, BaseURL: "https://opensi.health", Version: "test"})}
	c := f.call(t, "list_services", nil)

	var list struct {
		Watched  int              `json:"watched"`
		Services []map[string]any `json:"services"`
	}

	if err := json.Unmarshal(c.Structured, &list); err != nil {
		t.Fatal(err)
	}

	if list.Watched < 150 || len(list.Services) != list.Watched || len(c.Structured) > listRoom {
		t.Errorf("%d services, %d rows, %d bytes; at most %d", list.Watched, len(list.Services), len(c.Structured), listRoom)
	}

	for _, r := range list.Services {
		if r["slug"] == "bedrock" && !strings.Contains(r["answer"].(string), "us-east-1") {
			t.Errorf("the row of one region lost it: %v", r)
		}
	}

	if got := f.call(t, "get_status", map[string]any{"service": "claude.ai"}); got.IsError || !strings.Contains(got.text(), "claude.ai") {
		t.Errorf("claude.ai: %q", got.text())
	}

	// A product's name is offered by the service it is one of.
	if got := f.call(t, "get_status", map[string]any{"service": "claude api and claude.ia"}).text(); !strings.Contains(got, "Did you mean Anthropic?") {
		t.Errorf("a product's name: %q", got)
	}

	if got := string(f.call(t, "get_impact", map[string]any{"provider": "aws"}).Structured); !strings.Contains(got, `"Before we kept records, `) {
		t.Errorf("get_impact aws lacks what past outages showed: %.400s", got)
	}

	for name, want := range map[string]string{"antropic": "Anthropic", "chatgtp": "ChatGPT", "clouflare": "Cloudflare", "Netflix": "", "Slack": "", "Stripe": ""} {
		got := f.call(t, "get_status", map[string]any{"service": name}).text()
		if (want == "") == strings.Contains(got, "Did you mean") || !strings.Contains(got, want) {
			t.Errorf("%s: %q", name, got)
		}

		// The name offered is one that is then answered.
		if want != "" {
			if again := f.call(t, "get_status", map[string]any{"service": want}); again.IsError {
				t.Errorf("%s: %q", want, again.text())
			}
		}
	}
}
