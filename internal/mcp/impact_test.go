package mcp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/wording"
)

func TestGetImpactUsesThePagesSentences(t *testing.T) {
	f := newFixture(t)
	f.cat.Links = []*catalog.Link{{Service: "acme", Uses: "gate", Kind: "gateway", Strength: "part", Part: "the chat",
		Source: "https://acme.example.test/s", Quote: "Our AI chat goes through Gate.", SaidBy: "service", Checked: "2026-12-12", CheckedAt: now}}
	f.eng.Build(now)

	quiet := f.call(t, "get_impact", map[string]any{"provider": "Gate"})
	for _, want := range []string{"What is affected when Gate API goes down?", "1 service we track uses Gate API", "the chat", "Our AI chat goes through Gate."} {
		if !strings.Contains(quiet.text(), want) {
			t.Errorf("lacks %q:\n%s", want, quiet.text())
		}
	}

	if strings.Contains(quiet.text(), "caused") {
		t.Errorf("says caused:\n%s", quiet.text())
	}

	// The quote is the vendor's: it alone is left out of the wording rule.
	if s := wording.Slips(strings.ReplaceAll(quiet.text(), "Our AI chat goes through Gate.", ""), "Acme", "Gate"); len(s) > 0 {
		t.Errorf("wording: %q", s)
	}

	f.eng.LoadIncidents([]incident.Incident{{ID: 9, ServiceID: f.cat.Service("acme").ID, Service: "acme", ServiceName: "Acme",
		Severity: status.Partial, Current: status.Partial, StartedAt: now.Add(-time.Minute),
		Detail: incident.Detail{Source: incident.SourceOfficial, Cause: &incident.Cause{Upstream: "gate", Name: "Gate",
			Sentence: "Errors due to an ongoing Gate outage.", URL: "https://status.example.test/i/9", At: now}}}})
	f.eng.Build(now)

	named := f.call(t, "get_impact", map[string]any{"provider": "gate"})
	for _, want := range []string{"1 service we track says Gate API caused its trouble.", "Say Gate API caused it", "Errors due to an ongoing Gate outage.", "the chat"} {
		if !strings.Contains(named.text(), want) {
			t.Errorf("lacks %q:\n%s", want, named.text())
		}
	}

	b, _ := json.Marshal(named.Structured)
	for _, want := range []string{`"claim":"vendor_named_it"`, `"vendor_statement"`, `"names_cause":true`, `"Say Gate API caused it: Part of Acme uses Gate API: the chat (Acme: Operational)`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("structured lacks %s: %s", want, b)
		}
	}

	if used := f.call(t, "get_impact", map[string]any{"provider": "acme"}); !strings.Contains(string(used.Structured), `(Gate API: Operational)`) {
		t.Errorf("what acme uses, in the data, lacks how it is doing: %s", used.Structured)
	}

	if c := f.call(t, "get_impact", map[string]any{"provider": "nope"}); !c.IsError {
		t.Errorf("unknown: %s", c.text())
	}

	if c := f.call(t, "get_impact", map[string]any{"provider": "acme"}); c.IsError || !strings.Contains(c.text(), "What Acme itself uses") {
		t.Errorf("acme: %s", c.text())
	}
}

// Two linked services down at once, neither naming the other: get_impact says
// what it says when only one of them, or neither, is down.
func TestI78GetImpactDoesNotRelateTwoServicesDownAtOnce(t *testing.T) {
	said := func(down ...string) string {
		f := newFixture(t)
		f.cat.Links = []*catalog.Link{{Service: "acme", Uses: "gate", Kind: "gateway", Strength: "part", Part: "the chat",
			Source: "https://acme.example.test/s", Quote: "Our AI chat goes through Gate.", SaidBy: "service", Checked: "2026-12-12", CheckedAt: now}}

		var open []incident.Incident

		for i, slug := range down {
			open = append(open, incident.Incident{ID: uint64(i + 1), ServiceID: f.cat.Service(slug).ID, Service: slug,
				Severity: status.Partial, Current: status.Partial, StartedAt: now.Add(-time.Minute),
				Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Errors on " + slug}})
		}

		f.eng.LoadIncidents(open)
		f.eng.Build(now)

		if got := f.eng.Snapshot().Service("acme").Open != nil; got != slices.Contains(down, "acme") {
			t.Fatalf("%v: acme has an open incident: %v", down, got)
		}

		out := f.call(t, "get_impact", map[string]any{"provider": "gate"})
		b, err := json.Marshal(out.Structured)
		if err != nil {
			t.Fatal(err)
		}

		// The provider's own report is its own; the rest is about the link.
		var v struct {
			Links json.RawMessage `json:"links"`
		}
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}

		_, rows, ok := strings.Cut(out.text(), "\nUses Gate API:\n")
		if !ok {
			t.Fatalf("%v: no list:\n%s", down, out.text())
		}

		return rows + string(v.Links)
	}

	quiet := said()

	for name, down := range map[string][]string{"the user": {"acme"}, "the provider": {"gate"}, "both": {"acme", "gate"}} {
		if got := said(down...); got != quiet {
			t.Errorf("%s down:\n%s\nquiet:\n%s", name, got, quiet)
		}
	}
}

// I110: get_impact titles what a provider itself uses with both ends, the
// user first, and keeps "can" and our note.
func TestI110GetImpactSaysWhoUsesWhom(t *testing.T) {
	f := newFixture(t)
	f.cat.Links = []*catalog.Link{{Service: "acme", Uses: "gate", Kind: "other", Strength: "one-of-several", CanUse: true,
		Note: "This is our note.", Source: "https://acme.example.test/s", Quote: "Acme can go through Gate.",
		SaidBy: "service", Checked: "2026-12-12", CheckedAt: now}}
	f.eng.Build(now)

	got := f.call(t, "get_impact", map[string]any{"provider": "acme"}).text()
	for _, want := range []string{"What Acme itself can use:", "- Acme can use Gate API, among others.",
		"This is our note.", "“Acme can go through Gate.”", "Source: https://acme.example.test/s"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

// I110: the shipped gateway's own links, as get_impact reads them out.
func TestI110GetImpactOfTheShippedGateway(t *testing.T) {
	holder, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	eng := engine.New(engine.Options{
		Config: holder, Region: "bom", Getenv: func(string) string { return "" },
		Simulated: func(*catalog.Monitor) bool { return false }, Heartbeat: func() time.Time { return now },
	})
	eng.Build(now)

	f := &fixture{Server: New(Deps{Engine: eng, Now: func() time.Time { return now }, BaseURL: "https://opensi.health", Version: "test"})}

	got := f.call(t, "get_impact", map[string]any{"provider": "vercel-ai-gateway"}).text()
	for _, want := range []string{
		"What Vercel AI Gateway itself uses or can use:",
		"- Vercel AI Gateway can send some Claude requests to Anthropic.",
		"- Vercel AI Gateway can send some Claude requests to Google Cloud.",
		"Vertex AI is Google Cloud’s service.",
		"- Part of Vercel AI Gateway uses Vercel.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}
