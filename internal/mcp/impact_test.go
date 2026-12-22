package mcp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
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
	for _, want := range []string{`"claim":"vendor_named_it"`, `"vendor_statement"`, `"names_cause":true`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("structured lacks %s: %s", want, b)
		}
	}

	if c := f.call(t, "get_impact", map[string]any{"provider": "nope"}); !c.IsError {
		t.Errorf("unknown: %s", c.text())
	}

	if c := f.call(t, "get_impact", map[string]any{"provider": "acme"}); c.IsError || !strings.Contains(c.text(), "What Acme itself uses") {
		t.Errorf("acme: %s", c.text())
	}
}
