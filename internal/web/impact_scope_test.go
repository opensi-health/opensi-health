package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/status"
)

// A link to gemini-api is a link to the API, which the page Google reports on
// leaves out: the map neither calls it operational from that page nor lends
// it that page's incident.
func TestI81TheMapDoesNotReadTheGeminiAPIFromTheAppsPage(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{silent: []string{"gemini-api"}})
	addLink(w, "elevenlabs", "gemini-api")
	reads(t, w, now, "gemini-api", troubled("Gemini app trouble", now))

	s := w.Engine.Snapshot().Public()

	v := s.Service("gemini-api")
	if v.Def.Name != "Gemini app" || !v.Status.Bad() || v.Open == nil {
		t.Fatalf("the app reads %s %s, open %v", v.Def.Name, v.Status, v.Open)
	}

	got := s.Linked("gemini-api")
	if got.Def.Name != "Gemini API" || got.Status != status.NoData || got.Open != nil || got.HasO {
		t.Errorf("linked as %q, %s, open %v", got.Def.Name, got.Status, got.Open)
	}

	if n := nodeOf(s, "gemini-api"); n.Name != "Gemini API" || n.Status != "no-data" {
		t.Errorf("the map shows %+v", n)
	}

	p, ok := ImpactPageOf(s, "gemini-api", now)
	if !ok || strings.Contains(p.LeadLine(), "no broad incident") || strings.Contains(p.LeadLine(), "Gemini app") || strings.Contains(p.Heading, "incident:") {
		t.Errorf("the page says %q, %q", p.Heading, p.LeadLine())
	}
}

func TestI93ATimelineQuoteIsMarkedAsTheVendorsWords(t *testing.T) {
	t.Parallel()

	if s := vendorSaid("Canva named AWS as the cause: “Due to an AWS outage.”"); s == nil || s.Before != "Canva named AWS as the cause:" || s.Quote != "Due to an AWS outage." {
		t.Errorf("got %+v", s)
	}

	if s := vendorSaid("The official status page reports degraded service."); s != nil {
		t.Errorf("our own words were taken for a quote: %+v", s)
	}
}
