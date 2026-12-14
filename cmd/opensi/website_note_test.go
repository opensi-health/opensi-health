package main

import (
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// noteCatalog is an app with a website check and nothing else, an app with
// an official page and a website check, and two APIs we reach.
const noteCatalog = `
- slug: lonely
  name: Lonely
  category: app
  http:
    - { name: Website, url: "https://lonely.test/" }
- slug: editor
  name: Editor
  category: app
  official: { format: statuspage, url: "https://status.editor.test/api/v2/summary.json" }
  http:
    - { name: Website, url: "https://editor.test/" }
- slug: called
  name: Called
  category: llm-api
  monitors:
    - { kind: llm.openai, base_url: "https://api.called.test/v1", key_env: K, models: [{ id: small, tier: cheap, name: Small }] }
  http:
    - { name: Website, url: "https://called.test/" }
- slug: second
  name: Second
  category: llm-api
  monitors:
    - { kind: llm.openai, base_url: "https://api.second.test/v1", key_env: K, models: [{ id: small, tier: cheap, name: Small }] }
`

const noteCost = `
cost: { profile: lean, daily_budget_usd: 1 }
profiles: { lean: { liveness: 60s, inference: 5m, flagship: 15m, drift: weekly, official: 2m, http: 2m } }
adaptive: { enabled: false }
prices: { default: { in: 1, out: 4 } }
flags: { drift: false, crowd: true, social_posting: false }
`

// The weekly email and the dashboard's SLA rows are made of days of uptime.
// A website that answered gives a service none: such a service is in
// neither, by name or by figure, while a service we reach is in both.
func TestAWebsiteCheckReachesNoUptimeInTheDigestOrTheSLARows(t *testing.T) {
	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(noteCost)}, "catalog/c.yaml": {Data: []byte(noteCatalog)},
	}, Kinds: map[string]bool{"llm.openai": true, "official": true, "http": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	eng := engine.New(engine.Options{
		Config: config.Static(b), Region: "bom", Heartbeat: func() time.Time { return now },
		Getenv: func(k string) string {
			if k == "K" {
				return "key"
			}

			return ""
		},
	})

	day := now.Truncate(24 * time.Hour)
	sites := 0

	// Seven days and the last minutes of every check. The websites answered
	// 97 times in 100, which no other check did: that figure must be
	// nowhere.
	for _, m := range b.Catalog.Monitors {
		ok := uint32(1440)

		switch m.Mode {
		case catalog.ModeHTTP:
			ok = 1397
			sites++
		case catalog.ModeLiveness, catalog.ModeInference:
			if m.Service == "second" {
				ok = 1296
			}
		default:
			continue
		}

		for d := 1; d <= 7; d++ {
			eng.History().Load(m.ID, engine.Grain1d, engine.Bucket{At: day.Add(-time.Duration(d) * 24 * time.Hour), N: 1440, OK: ok})
		}

		for i := 10; i > 0; i-- {
			at := now.Add(-time.Duration(i) * time.Minute)
			eng.History().AddMinute(m.ID, engine.Bucket{At: at.Truncate(time.Minute), N: 1, OK: 1})
			eng.Ingest(probe.Result{MonitorID: m.ID, At: at, Region: "bom", Class: probe.OK, HTTP: 200, Total: 100 * time.Millisecond})
		}
	}

	if sites != 3 {
		t.Fatalf("fixture: %d website checks, want 3", sites)
	}

	for _, m := range b.Catalog.Service("editor").Monitors {
		if m.Mode == catalog.ModeOfficial {
			eng.Ingest(probe.Result{MonitorID: m.ID, At: now.Add(-time.Minute), Class: probe.OK, Official: &probe.OfficialState{State: probe.OfficialOperational}})
		}
	}

	eng.Step(now)
	snap := eng.Build(now)

	for _, slug := range []string{"lonely", "editor"} {
		if v := snap.Service(slug); v == nil || v.WebsiteCheck != status.Operational {
			t.Fatalf("fixture: %s has no website check with a result: %+v", slug, v)
		}
	}

	if v := snap.Service("editor"); v.Status != status.Operational || v.Source != engine.SourceOfficial {
		t.Fatalf("fixture: editor is %q from %q, want operational from its official page", v.Status.Label(), v.Source)
	}

	rows := slaRows(snap, "https://health.example")

	var named []string
	for _, r := range rows {
		named = append(named, r.Service)
	}

	if got := strings.Join(named, ","); got != "Called,Second" {
		t.Errorf("the SLA rows are of %q; want the two services we reach and no service we only load the website of", got)
	}

	for _, r := range rows {
		if r.Service == "Called" && r.Uptime != "100.00%" {
			t.Errorf("Called: SLA uptime %s; its website check, which failed 3 times in 100, is in the figure", r.Uptime)
		}
	}

	f := digestFacts(snap, now.Add(-7*24*time.Hour), now, false)
	if f.Services != 2 || f.Lowest == nil || f.Highest == nil {
		t.Fatalf("the digest counts %d measured services (lowest %v, highest %v); want the two we reach", f.Services, f.Lowest, f.Highest)
	}

	if f.Lowest.Service != "Second" || f.Lowest.Text != "90.00%" || f.Highest.Service != "Called" || f.Highest.Text != "100.00%" {
		t.Errorf("the digest's lowest is %+v and its highest %+v; want Second at 90.00%% and Called at 100.00%%", *f.Lowest, *f.Highest)
	}

	subject, body := account.DigestText(f, "https://health.example")
	text := subject + "\n" + body

	if !strings.Contains(text, "100.00%") || !strings.Contains(text, "Called") {
		t.Fatalf("the digest does not name Called with its uptime: the checks below prove nothing:\n%s", text)
	}

	for _, never := range []string{"Lonely", "Editor", "97.01%", "97.0", "website", "Website"} {
		if strings.Contains(text, never) {
			t.Errorf("the digest says %q:\n%s", never, text)
		}
	}
}
