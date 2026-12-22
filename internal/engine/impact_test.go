package engine

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

const impactServices = `
- { slug: aws, name: AWS, category: infra, called: [AWS, Amazon Web Services], official: { format: awshealth, url: "https://health.aws.test/e" } }
- { slug: azure, name: Microsoft Azure, category: infra, called: [Azure], official: { format: rss, url: "https://azure.status.test/feed/" } }
- { slug: azure-openai, name: Azure OpenAI, category: llm-api, official: { format: rss, url: "https://azure.status.test/feed/" } }
- { slug: hub, name: Hub, category: inference, official: { format: rss, url: "https://status.hub.test/rss" } }
- { slug: shop, name: Shop, category: app, official: { format: rss, url: "https://status.shop.test/rss" } }
`

const impactLinks = `
- { service: hub, uses: aws, kind: hosting, strength: part, part: the Hub, source: "https://a.test/1", said_by: service, checked: '2026-12-01', quote: q1 }
- { service: shop, uses: hub, kind: model-provider, strength: whole, source: "https://a.test/2", said_by: service, checked: '2026-12-01', quote: q2 }
- { service: azure-openai, uses: azure, kind: hosting, strength: whole, source: "https://a.test/3", said_by: upstream, checked: '2026-12-01', quote: q3 }
- { service: shop, uses: microsoft-365, kind: sign-in, strength: one-of-several, source: "https://a.test/4", said_by: service, checked: '2026-12-01', quote: q4 }
`

const impactSuppliers = `- { slug: microsoft-365, name: Microsoft 365, why_no_status: none }`

var impactNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// impactFixture is a snapshot with no trouble anywhere.
func impactFixture(t *testing.T) *Snapshot {
	t.Helper()

	c, err := catalog.Parse(map[string][]byte{
		"c.yaml": []byte(impactServices), catalog.LinksFile: []byte(impactLinks), catalog.SuppliersFile: []byte(impactSuppliers),
	}, map[string]bool{"official": true})
	if err != nil {
		t.Fatal(err)
	}

	s := &Snapshot{At: impactNow, catalog: c}
	for _, d := range c.Services {
		s.Services = append(s.Services, &Service{Def: d, Status: status.Operational})
	}

	return s
}

// trouble opens an incident on a service, begun ago before now.
func trouble(s *Snapshot, slug string, ago time.Duration) *incident.Incident {
	for i, v := range s.Services {
		if v.Def.Slug == slug {
			v.Status = status.Partial
			v.Open = &incident.Incident{ID: uint64(i + 1), ServiceID: v.Def.ID, Service: slug, StartedAt: s.At.Add(-ago),
				Detail: incident.Detail{OfficialTitle: "Errors on " + slug, VendorStarted: s.At.Add(-ago)}}

			return v.Open
		}
	}

	panic(slug)
}

func row(t *testing.T, s *Snapshot, upstream, service string) ImpactLink {
	t.Helper()

	for _, u := range impactOf(s, s.catalog.Links) {
		if u.Slug != upstream {
			continue
		}

		for _, l := range u.Links {
			if l.Service == service {
				return l
			}
		}
	}

	t.Fatalf("no row %s → %s", service, upstream)

	return ImpactLink{}
}

func TestI74ALinkIsNotJoinedIntoAChain(t *testing.T) {
	s := impactFixture(t)

	got := row(t, s, "aws", "hub")
	if got.Claim != ClaimUses || got.Part != "the Hub" || got.Strength != "part" || got.Quote != "q1" || got.Source != "https://a.test/1" ||
		got.Checked != "2026-12-01" || got.SaidBy != "service" || got.Statement != nil || !got.Listed {
		t.Errorf("row = %+v", got)
	}

	// No chains: AWS does not list what uses something that uses it.
	for _, u := range impactOf(s, s.catalog.Links) {
		if u.Slug == "aws" && len(u.Links) != 1 {
			t.Errorf("aws lists %d services, want 1", len(u.Links))
		}

		if u.Slug == "microsoft-365" && (!u.Supplier || u.StatusKnown || u.Name != "Microsoft 365") {
			t.Errorf("supplier = %+v", u)
		}
	}
}

func TestTheServiceNamingTheCauseComesFirst(t *testing.T) {
	s := impactFixture(t)
	inc := trouble(s, "hub", time.Hour)
	inc.Detail.Cause = &incident.Cause{Upstream: "aws", Sentence: "Due to an AWS outage.", URL: "https://x.test", At: s.At}

	// AWS's own status does not matter.
	got := row(t, s, "aws", "hub")
	if got.Claim != ClaimNamed || got.Statement == nil || !got.Statement.NamesCause || got.Statement.Text != "Due to an AWS outage." ||
		got.IncidentID != inc.ID || got.Part != "the Hub" {
		t.Errorf("row = %+v %+v", got, got.Statement)
	}

	inc.Detail.Cause.Hidden = true
	if got := row(t, s, "aws", "hub"); got.Claim != ClaimUses || got.Statement != nil {
		t.Errorf("hidden: row = %+v", got)
	}
}

// Two linked services in trouble at once are not related by it: what is said
// of the link is what is said when only one, or neither, is in trouble.
func TestI78TwoLinkedServicesDownAtOnceAreNotRelated(t *testing.T) {
	said := func(down ...string) string {
		s := impactFixture(t)

		for _, slug := range down {
			inc := trouble(s, slug, time.Hour)
			inc.Detail.Mentions = []incident.Mention{{Upstream: "aws", Sentence: "AWS is having trouble.", At: s.At}}
		}

		s.impact = impactOf(s, s.catalog.Links)
		u, _ := s.ImpactOf("aws")

		b, err := json.Marshal(u.JSON().Links)
		if err != nil {
			t.Fatal(err)
		}

		return string(b)
	}

	quiet := said()

	for name, down := range map[string][]string{"the user": {"hub"}, "the provider": {"aws"}, "both": {"aws", "hub"}} {
		if got := said(down...); got != quiet {
			t.Errorf("%s down: the link reads %s, quiet %s", name, got, quiet)
		}
	}
}

// The incident and its starts go with a named cause, and with nothing else.
func TestOnlyANamedLinkCarriesTheIncidentAndItsStarts(t *testing.T) {
	s := impactFixture(t)
	up := trouble(s, "aws", time.Hour)
	down := trouble(s, "hub", 2*time.Hour)

	if got := row(t, s, "aws", "hub"); got.IncidentID != 0 || !got.IncidentStartedAt.IsZero() || !got.UpstreamIncidentStartedAt.IsZero() {
		t.Errorf("unnamed: %+v", got)
	}

	down.Detail.Cause = &incident.Cause{Upstream: "aws", Sentence: "Due to an AWS outage.", At: s.At}

	got := row(t, s, "aws", "hub")
	if got.Claim != ClaimNamed || got.IncidentID != down.ID || !got.IncidentStartedAt.Equal(down.StartedAt) || !got.UpstreamIncidentStartedAt.Equal(up.StartedAt) {
		t.Errorf("named: %+v", got)
	}
}

// A long-running regional event is not an open incident here, for either end.
// Neither is one of another product: neither is ever a service's Open.
func TestI75ALongRunningEventIsNoTrouble(t *testing.T) {
	s := impactFixture(t)
	trouble(s, "hub", time.Hour)

	for _, v := range s.Services {
		if v.Def.Slug == "aws" {
			v.LongRunning = &incident.Incident{ID: 99, StartedAt: s.At, Detail: incident.Detail{LongRunning: true}}
		}
	}

	if got := row(t, s, "aws", "hub"); got.Claim != ClaimUses {
		t.Errorf("claim = %s", got.Claim)
	}
}

func TestI73OneIncidentOnASharedPageIsSaidToBeOne(t *testing.T) {
	s := impactFixture(t)
	a, b := trouble(s, "azure", time.Hour), trouble(s, "azure-openai", time.Hour)
	a.Detail.OfficialTitle, b.Detail.OfficialTitle = "Virtual Machines: Errors", "Errors"
	b.Detail.VendorStarted = b.Detail.VendorStarted.Add(-time.Hour)

	if got := row(t, s, "azure", "azure-openai"); got.Claim != ClaimUses || !got.SameIncident {
		t.Errorf("same title: %+v", got)
	}

	// A start alone does not make two incidents one.
	a.Detail.OfficialTitle = "Something else"
	b.Detail.VendorStarted = a.Detail.VendorStarted

	if got := row(t, s, "azure", "azure-openai"); got.Claim != ClaimUses || got.SameIncident {
		t.Errorf("same start: %+v", got)
	}

	a.Detail.OfficialTitle, b.Detail.OfficialTitle = "", ""

	if got := row(t, s, "azure", "azure-openai"); got.SameIncident {
		t.Errorf("no titles: %+v", got)
	}
}

func TestANamedProviderWithNoLinkIsStillShown(t *testing.T) {
	s := impactFixture(t)
	inc := trouble(s, "shop", time.Hour)
	inc.Detail.Cause = &incident.Cause{Upstream: "aws", Sentence: "Due to an AWS outage.", At: s.At}

	got := row(t, s, "aws", "shop")
	if got.Claim != ClaimNamed || got.Listed || got.Strength != "" || got.Statement == nil {
		t.Errorf("row = %+v", got)
	}
}

func TestWithMonitoringDegradedThereIsOnlyUses(t *testing.T) {
	s := impactFixture(t)
	trouble(s, "aws", time.Hour)
	inc := trouble(s, "shop", time.Hour)
	inc.Detail.Cause = &incident.Cause{Upstream: "aws", Sentence: "Due to an AWS outage.", At: s.At}
	trouble(s, "hub", time.Hour)
	s.MonitoringDegraded = true

	for _, u := range impactOf(s, s.catalog.Links) {
		for _, l := range u.Links {
			if l.Claim != ClaimUses || l.Statement != nil || l.IncidentID != 0 || !l.Listed {
				t.Errorf("%s → %s: %+v", l.Service, u.Slug, l)
			}
		}
	}
}

// A link that nobody has checked for twice its recheck age is not shown.
func TestAnOldLinkLeavesTheResult(t *testing.T) {
	s := impactFixture(t)
	s.At = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(181 * 24 * time.Hour) // model-provider: 2×90 days

	for _, u := range impactOf(s, s.catalog.Links) {
		for _, l := range u.Links {
			if l.Service == "shop" && u.Slug == "hub" {
				t.Error("the old model-provider link is still there")
			}
		}
	}

	row(t, s, "aws", "hub") // a hosting link lasts 360 days
}

// A link changes no status, uptime figure, incident count or day of either
// end.
func TestI70ALinkChangesNothingButImpact(t *testing.T) {
	const services = `
- slug: acme
  name: Acme
  category: llm-api
  official: { format: statuspage, url: "https://status.acme.test/api/v2/summary.json" }
  monitors:
    - { kind: llm.openai, base_url: "https://api.acme.test/v1", key_env: K, models: [{ id: small, tier: cheap }] }
- { slug: cloud, name: Cloud, category: infra, official: { format: statuspage, url: "https://status.cloud.test/api/v2/summary.json" } }
`

	links := `- { service: acme, uses: cloud, kind: hosting, strength: whole, source: "https://a.test", said_by: service, checked: '2026-10-01', quote: q }`

	run := func(links string) (*Snapshot, string) {
		b, err := (&config.Loader{Embedded: fstest.MapFS{
			"configs/cost.yaml": {Data: []byte(testCost)}, "catalog/c.yaml": {Data: []byte(services)},
			"catalog/links.yaml": {Data: []byte(links)},
		}, Kinds: map[string]bool{"llm.openai": true, "official": true, "http": true}}).Load()
		if err != nil {
			t.Fatal(err)
		}

		now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
		eng := New(Options{Config: config.Static(b), Getenv: func(string) string { return "key" }})

		var s *Snapshot

		for range 5 {
			for _, m := range b.Catalog.Monitors {
				r := probe.Result{MonitorID: m.ID, At: now, Class: probe.ServerError}
				if m.Mode == catalog.ModeOfficial {
					r.Class, r.Official = probe.OK, &probe.OfficialState{State: probe.OfficialMajor, IncidentTitle: "Down", IncidentStarted: now}
				}

				eng.Ingest(r)
			}

			now = now.Add(time.Minute)
			eng.Step(now)
			s = eng.Build(now)
		}

		var views []Service
		for _, v := range s.Services {
			c := *v
			c.Def, c.Related = nil, nil
			views = append(views, c)
		}

		rest, err := json.Marshal(struct {
			Totals    any
			Incidents any
			Views     any
		}{[]int{s.Totals.Monitored, s.Totals.Operational, s.Totals.Degraded, s.Totals.Partial, s.Totals.Major}, s.Incidents, fmtViews(views)})
		if err != nil {
			t.Fatal(err)
		}

		return s, string(rest)
	}

	with, a := run(links)
	without, b := run("")

	if len(with.Incidents) != 2 || len(with.Impact()) != 1 || len(without.Impact()) != 0 {
		t.Fatalf("incidents %d, impact %d and %d: the test proves nothing", len(with.Incidents), len(with.Impact()), len(without.Impact()))
	}

	if !reflect.DeepEqual(a, b) {
		t.Errorf("a link changed something:\n%s\n%s", a, b)
	}

	if u, ok := with.ImpactOf("cloud"); !ok || u.Links[0].Claim != ClaimUses || u.IncidentTitle != "Down" || !u.StatusKnown {
		t.Errorf("impact of cloud = %+v", u)
	}
}

// fmtViews is every figure of the views as text: JSON cannot hold the NaN of
// an empty slot in a sparkline. Pointers are followed by hand, since their
// addresses differ from run to run.
func fmtViews(v []Service) string {
	var b strings.Builder

	for _, x := range v {
		for _, m := range x.Models {
			fmt.Fprintf(&b, "%s %+v %+v\n", m.Name, m.Status, m.Trend)
		}

		open := x.Open
		x.Models, x.Open, x.Recent, x.LongRunning = nil, nil, nil, nil
		fmt.Fprintf(&b, "%+v %v\n", x, open != nil)
	}

	return b.String()
}
