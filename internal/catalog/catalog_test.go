package catalog

import (
	"io/fs"
	"strings"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
)

// kinds is the set a test catalog may use. It is spelled out here rather than
// read from the probe registry so that this package's tests do not import it.
var kinds = map[string]bool{
	KindOfficial: true, KindHTTP: true,
	"llm.openai": true, "llm.anthropic": true, "llm.gemini": true, "llm.bedrock": true, "llm.cohere": true,
}

func parse(t *testing.T, yaml string) (*Catalog, error) {
	t.Helper()

	return Parse(map[string][]byte{"test.yaml": []byte(yaml)}, kinds)
}

const twoServices = `
- slug: acme
  name: Acme AI
  short: Acme
  category: llm-api
  aliases: [acme-ai, acmegpt]
  official: { format: statuspage, url: "https://status.acme.example/api/v2/summary.json", page: "https://status.acme.example" }
  http:
    - { url: "https://acme.example/", expect: "Acme" }
    - { name: Console, url: "https://console.acme.example/" }
  intervals: { liveness: 60s, inference: 5m, flagship: 15m, official: 2m, http: 90s }
  monitors:
    - kind: llm.openai
      base_url: https://api.acme.example/v1/
      key_env: ACME_API_KEY
      auth: bearer
      models:
        - { id: acme-mini }
        - { id: acme-large, tier: flagship, name: Acme Large, max_tokens: 64 }
- slug: relay
  name: Relay
  category: gateway
  monitors:
    - kind: llm.openai
      liveness: false
      base_url_env: RELAY_ENDPOINT
      key_env: RELAY_KEY
      models:
        - { id: acme/acme-mini, provider: acme }
`

func TestParseExpandsAServiceIntoItsMonitors(t *testing.T) {
	c, err := parse(t, twoServices)
	if err != nil {
		t.Fatal(err)
	}

	acme := c.Service("acme")
	if acme == nil || len(c.Services) != 2 {
		t.Fatalf("services = %d, acme = %v", len(c.Services), acme)
	}

	type row struct {
		kind, mode, target, name, tier string
		every                          time.Duration
	}

	want := []row{
		{KindOfficial, ModeOfficial, "https://status.acme.example/api/v2/summary.json", "Official status page", "", 2 * time.Minute},
		{KindHTTP, ModeHTTP, "https://acme.example/", "https://acme.example/", "", 90 * time.Second},
		{KindHTTP, ModeHTTP, "https://console.acme.example/", "Console", "", 90 * time.Second},
		{"llm.openai", ModeLiveness, "models", "API liveness", "", time.Minute},
		{"llm.openai", ModeInference, "acme-mini", "acme-mini", TierCheap, 5 * time.Minute},
		{"llm.openai", ModeInference, "acme-large", "Acme Large", TierFlagship, 15 * time.Minute},
	}

	if len(acme.Monitors) != len(want) {
		t.Fatalf("acme has %d monitors, want %d", len(acme.Monitors), len(want))
	}

	ids := map[uint32]bool{}

	for i, m := range acme.Monitors {
		got := row{m.Kind, m.Mode, m.Target, m.Name, m.Tier, m.Every}
		if got != want[i] {
			t.Errorf("monitor %d = %+v, want %+v", i, got, want[i])
		}

		if m.ServiceID != acme.ID || m.Service != "acme" {
			t.Errorf("monitor %d belongs to %q (%d), want acme (%d)", i, m.Service, m.ServiceID, acme.ID)
		}

		if m.ID != Hash("monitor", "acme", m.Kind, m.Mode, m.Target) || ids[m.ID] {
			t.Errorf("monitor %d: ID %d is not the hash of its identity, or repeats", i, m.ID)
		}

		ids[m.ID] = true

		if c.Monitor(m.ID) != m {
			t.Errorf("monitor %d cannot be looked up by ID", i)
		}
	}

	// The trailing slash of base_url is dropped, so a prober can append a path.
	if live := acme.Monitors[3]; live.BaseURL != "https://api.acme.example/v1" || live.KeyEnv != "ACME_API_KEY" || live.Auth != "bearer" {
		t.Errorf("liveness monitor = %+v", live)
	}

	if large := acme.Monitors[5]; large.MaxTokens != 64 || acme.Monitors[4].MaxTokens != 0 {
		t.Errorf("max_tokens = %d / %d, want 64 / 0", large.MaxTokens, acme.Monitors[4].MaxTokens)
	}

	if acme.Monitors[2].Expect != "" || acme.Monitors[1].Expect != "Acme" {
		t.Errorf("expect = %q / %q", acme.Monitors[1].Expect, acme.Monitors[2].Expect)
	}

	// liveness: false leaves only the model.
	relay := c.Service("relay")
	if len(relay.Monitors) != 1 || relay.Monitors[0].Mode != ModeInference || relay.Monitors[0].Provider != "acme" {
		t.Fatalf("relay monitors = %+v", relay.Monitors)
	}

	if len(c.Monitors) != len(acme.Monitors)+1 {
		t.Errorf("catalog lists %d monitors, want %d", len(c.Monitors), len(acme.Monitors)+1)
	}
}

func TestLookupsBySlugAliasAndID(t *testing.T) {
	c, err := parse(t, twoServices)
	if err != nil {
		t.Fatal(err)
	}

	acme := c.Service("acme")

	if acme.ID != Hash("service", "acme") || c.ServiceByID(acme.ID) != acme {
		t.Errorf("service ID %d is not the hash of its slug, or is not indexed", acme.ID)
	}

	for name, want := range map[string]*Service{"acme": acme, "acme-ai": acme, "acmegpt": acme, "relay": c.Service("relay"), "nope": nil, "": nil} {
		if got := c.Resolve(name); got != want {
			t.Errorf("Resolve(%q) = %v, want %v", name, got, want)
		}
	}

	// Service is by slug only: an alias is not a slug.
	if c.Service("acme-ai") != nil {
		t.Error("Service() answered for an alias")
	}

	if got := c.Aliases(); len(got) != 2 || got["acme-ai"] != acme || got["acmegpt"] != acme {
		t.Errorf("Aliases() = %v", got)
	}

	if c.ServiceByID(1) != nil || c.Monitor(1) != nil {
		t.Error("an unknown ID must give nil")
	}

	if acme.ShortName() != "Acme" || c.Service("relay").ShortName() != "Relay" {
		t.Errorf("ShortName = %q / %q", acme.ShortName(), c.Service("relay").ShortName())
	}

	if acme.OfficialPage() != "https://status.acme.example" || c.Service("relay").OfficialPage() != "" {
		t.Errorf("OfficialPage = %q / %q", acme.OfficialPage(), c.Service("relay").OfficialPage())
	}
}

func TestOfficialPageFallsBackToThePolledURL(t *testing.T) {
	c, err := parse(t, `
- slug: acme
  name: Acme
  category: app
  official: { format: rss, url: "https://status.acme.example/history.rss" }
`)
	if err != nil {
		t.Fatal(err)
	}

	if got := c.Service("acme").OfficialPage(); got != "https://status.acme.example/history.rss" {
		t.Fatalf("OfficialPage = %q", got)
	}
}

// Services are shown in category order whatever order the files list them in,
// and the monitor list follows the same order.
func TestServicesAreOrderedByCategoryThenFileOrder(t *testing.T) {
	c, err := Parse(map[string][]byte{
		"b.yaml": []byte("- {slug: infra-one, name: I, category: infra}\n- {slug: llm-two, name: L2, category: llm-api, http: [{url: \"https://two.example/\"}]}\n"),
		"a.yaml": []byte("- {slug: app-one, name: A, category: app}\n- {slug: llm-one, name: L1, category: llm-api, http: [{url: \"https://one.example/\"}]}\n- {slug: gw, name: G, category: gateway}\n"),
	}, kinds)
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, s := range c.Services {
		got = append(got, s.Slug)
	}

	if want := "llm-one llm-two gw app-one infra-one"; strings.Join(got, " ") != want {
		t.Fatalf("order = %v, want %s", got, want)
	}

	if len(c.Monitors) != 2 || c.Monitors[0].Service != "llm-one" || c.Monitors[1].Service != "llm-two" {
		t.Fatalf("monitor order = %+v", c.Monitors)
	}
}

func TestEveryValidationRuleRejectsWhatItShould(t *testing.T) {
	const ok = "- {slug: fine, name: Fine, category: app}\n"

	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"not YAML", "- slug: [", "test.yaml:"},
		{"empty file", "", "catalog is empty"},
		{"no slug", "- {name: X, category: app}", "needs a slug and a name"},
		{"no name", "- {slug: x, category: app}", "needs a slug and a name"},
		{"upper case slug", "- {slug: Acme, name: X, category: app}", "slug may only contain"},
		{"slug with a space", "- {slug: \"a b\", name: X, category: app}", "slug may only contain"},
		{"slug with a slash", "- {slug: a/b, name: X, category: app}", "slug may only contain"},
		{"slug starting with a dash", "- {slug: \"-a\", name: X, category: app}", "slug may only contain"},
		{"slug ending with a dash", "- {slug: \"a-\", name: X, category: app}", "slug may only contain"},
		{"unknown category", "- {slug: x, name: X, category: robots}", `unknown category "robots"`},
		{"a model API marked a platform", "- {slug: x, name: X, category: llm-api, platform: true}", "platform is for a coding, infra or agents service"},
		{"missing category", "- {slug: x, name: X}", `unknown category ""`},
		{"duplicate slug", ok + "- {slug: fine, name: Again, category: app}", "fine: duplicate slug or alias"},
		{"slug that is another service's alias", "- {slug: a, name: A, category: app, aliases: [b]}\n- {slug: b, name: B, category: app}", "b: duplicate slug or alias"},
		{"alias that is another service's slug", ok + "- {slug: other, name: O, category: app, aliases: [fine]}", `duplicate slug or alias "fine"`},
		{"alias that is another service's alias", "- {slug: a, name: A, category: app, aliases: [z]}\n- {slug: b, name: B, category: app, aliases: [z]}", `duplicate slug or alias "z"`},
		{"alias equal to its own slug", "- {slug: a, name: A, category: app, aliases: [a]}", `duplicate slug or alias "a"`},
		{"alias listed twice", "- {slug: a, name: A, category: app, aliases: [z, z]}", `duplicate slug or alias "z"`},
		{"bad alias", "- {slug: a, name: A, category: app, aliases: [\"Not Ok\"]}", `alias "Not Ok" may only contain`},
		{"service ID collision", "- {slug: svc-462789, name: A, category: app}\n- {slug: svc-679192, name: B, category: app}", "svc-679192: ID collides with svc-462789"},
		{"interval under the minimum", "- {slug: a, name: A, category: app, intervals: {liveness: 10s}}", "liveness interval 10s is under 30s"},
		{"bad duration", "- {slug: a, name: A, category: app, intervals: {http: soon}}", `bad duration "soon"`},
		{"unknown official format", "- {slug: a, name: A, category: app, official: {format: html, url: \"https://s.example/\"}}", `unknown official format "html"`},
		{"gcloud with a #component=", "- {slug: a, name: A, category: infra, official: {format: gcloud, url: \"https://s.example/incidents.json#component=x\"}}", "takes no #component="},
		{"whole on another format", "- {slug: a, name: A, category: infra, official: {format: instatus, url: \"https://s.example/summary.json\", whole: true}}", "whole is for"},
		{"whole with a #component=", "- {slug: a, name: A, category: infra, official: {format: statuspage, url: \"https://s.example/summary.json#component=API\", whole: true}}", "not narrowed to a component"},
		{"whole with components", "- {slug: a, name: A, category: infra, official: {format: incidentio, url: \"https://s.example/summary.json\", components: [API], whole: true}}", "not narrowed to a component"},
		{"official url without a scheme", "- {slug: a, name: A, category: app, official: {format: rss, url: \"s.example/feed\"}}", "official url: bad URL"},
		{"official url with another scheme", "- {slug: a, name: A, category: app, official: {format: rss, url: \"ftp://s.example/feed\"}}", "official url: bad URL"},
		{"official page not a URL", "- {slug: a, name: A, category: app, official: {format: rss, url: \"https://s.example/feed\", page: \"javascript:alert(1)\"}}", "official page: bad URL"},
		{"official component with no name", "- {slug: a, name: A, category: app, official: {format: statuspage, url: \"https://s.example/api/v2/summary.json\", components: [\" \"]}}", "a name is empty"},
		{"official components beside a #component=", "- {slug: a, name: A, category: app, official: {format: statuspage, url: \"https://s.example/api/v2/summary.json#component=API\", components: [API]}}", "two ways to say one thing"},
		{"http url without a host", "- {slug: a, name: A, category: app, http: [{url: \"https:///path\"}]}", "http url: bad URL"},
		{"http url that does not parse", "- {slug: a, name: A, category: app, http: [{url: \"https://a b.example/%zz\"}]}", "http url: bad URL"},
		{"unknown kind", "- {slug: a, name: A, category: app, monitors: [{kind: llm.nope}]}", `unknown kind "llm.nope"`},
		{"official is not a monitor kind", "- {slug: a, name: A, category: app, monitors: [{kind: official}]}", `unknown kind "official"`},
		{"http is not a monitor kind", "- {slug: a, name: A, category: app, monitors: [{kind: http}]}", `unknown kind "http"`},
		{"bad base_url", "- {slug: a, name: A, category: app, monitors: [{kind: llm.openai, base_url: \"api.example/v1\"}]}", "base_url: bad URL"},
		{"unknown auth style", "- {slug: a, name: A, category: app, monitors: [{kind: llm.openai, auth: basic}]}", `unknown auth style "basic"`},
		{"model without an id", "- {slug: a, name: A, category: app, monitors: [{kind: llm.openai, models: [{tier: cheap}]}]}", "a model needs an id"},
		{"unknown tier", "- {slug: a, name: A, category: app, monitors: [{kind: llm.openai, models: [{id: m, tier: premium}]}]}", `unknown tier "premium"`},
		{"model interval under the minimum", "- {slug: a, name: A, category: app, monitors: [{kind: llm.openai, models: [{id: m, every: 10s}]}]}", "every 10s is under 30s"},
		{"negative max_tokens", "- {slug: a, name: A, category: app, monitors: [{kind: llm.openai, models: [{id: m, max_tokens: -1}]}]}", "max_tokens must be between"},
		{"max_tokens over the limit", "- {slug: a, name: A, category: app, monitors: [{kind: llm.openai, models: [{id: m, max_tokens: 513}]}]}", "max_tokens must be between"},
		{"unknown thinking", "- {slug: a, name: A, category: app, monitors: [{kind: llm.anthropic, models: [{id: m, thinking: off}]}]}", "thinking must be"},
		{"thinking on another API", "- {slug: a, name: A, category: app, monitors: [{kind: llm.openai, models: [{id: m, thinking: disabled}]}]}", "thinking must be"},
		{"the same model twice", "- {slug: a, name: A, category: app, monitors: [{kind: llm.openai, models: [{id: m}, {id: m, tier: flagship}]}]}", "duplicates or collides with a"},
		{"the same http check twice", "- {slug: a, name: A, category: app, http: [{url: \"https://a.example/\"}, {name: Again, url: \"https://a.example/\"}]}", "duplicates or collides with a"},
		{"two liveness monitors of one kind", "- {slug: a, name: A, category: app, monitors: [{kind: llm.openai, key_env: A}, {kind: llm.openai, key_env: B}]}", "duplicates or collides with a"},
		{"unknown provider", "- {slug: a, name: A, category: gateway, monitors: [{kind: llm.openai, liveness: false, models: [{id: m, provider: ghost}]}]}", `names unknown provider "ghost"`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c, err := parse(t, tc.yaml)
			if err == nil {
				t.Fatalf("accepted; want an error containing %q", tc.want)
			}

			if c != nil {
				t.Error("an invalid catalog must not be returned alongside its error")
			}

			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestTheLimitsThemselvesAreAccepted(t *testing.T) {
	c, err := parse(t, `
- slug: a-1
  name: A
  category: inference
  intervals: { liveness: 30s }
  monitors:
    - kind: llm.openai
      auth: query
      models: [{ id: m, max_tokens: 512 }, { id: n, max_tokens: 0 }]
`)
	if err != nil {
		t.Fatal(err)
	}

	if m := c.Service("a-1").Monitors; len(m) != 3 || m[0].Every != MinInterval || m[1].MaxTokens != 512 {
		t.Fatalf("monitors = %+v", m)
	}
}

// Every problem is reported at once, so one reload attempt shows them all.
func TestParseReportsEveryProblem(t *testing.T) {
	_, err := Parse(map[string][]byte{
		"a.yaml": []byte("- {slug: a, name: A, category: nope}\n"),
		"b.yaml": []byte("- {slug: B, name: B, category: app}\n"),
	}, kinds)
	if err == nil {
		t.Fatal("accepted")
	}

	for _, want := range []string{"a.yaml: a: unknown category", "b.yaml: B: slug may only contain"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestAKindThatIsNotRegisteredIsRefused(t *testing.T) {
	none := map[string]bool{}

	for name, yaml := range map[string]string{
		"official": "- {slug: a, name: A, category: app, official: {format: rss, url: \"https://s.example/\"}}",
		"http":     "- {slug: a, name: A, category: app, http: [{url: \"https://a.example/\"}]}",
	} {
		_, err := Parse(map[string][]byte{"x.yaml": []byte(yaml)}, none)
		if err == nil || !strings.Contains(err.Error(), `unknown kind "`+name+`"`) {
			t.Errorf("%s without its prober: %v", name, err)
		}
	}
}

func TestKeyed(t *testing.T) {
	env := func(vals map[string]string) func(string) string {
		return func(k string) string { return vals[k] }
	}

	tests := []struct {
		name string
		m    Monitor
		env  map[string]string
		want bool
	}{
		{"no key needed", Monitor{}, nil, true},
		{"key present", Monitor{KeyEnv: "K"}, map[string]string{"K": "v"}, true},
		{"key missing", Monitor{KeyEnv: "K"}, nil, false},
		{"key set but empty", Monitor{KeyEnv: "K"}, map[string]string{"K": ""}, false},
		{"base URL from the environment, present", Monitor{KeyEnv: "K", BaseEnv: "B"}, map[string]string{"K": "v", "B": "https://x.example"}, true},
		{"base URL from the environment, missing", Monitor{KeyEnv: "K", BaseEnv: "B"}, map[string]string{"K": "v"}, false},
		{"base URL in the catalog wins over a missing variable", Monitor{BaseEnv: "B", BaseURL: "https://x.example"}, nil, true},
	}

	for _, tc := range tests {
		if got := tc.m.Keyed(env(tc.env)); got != tc.want {
			t.Errorf("%s: Keyed = %v, want %v", tc.name, got, tc.want)
		}

		if got := tc.m.NeedsKey(); got != (tc.m.KeyEnv != "") {
			t.Errorf("%s: NeedsKey = %v", tc.name, got)
		}
	}
}

func TestCategoryNames(t *testing.T) {
	seen := map[string]bool{}

	for _, c := range Categories {
		if !c.valid() || c.Label() == string(c) || c.Plural() == string(c) || c.Label() == "" || c.Plural() == "" {
			t.Errorf("%s: label %q, plural %q", c, c.Label(), c.Plural())
		}

		if seen[c.Plural()] {
			t.Errorf("%s: plural %q is used twice, so two filters would read the same", c, c.Plural())
		}

		seen[c.Plural()] = true
	}

	other := Category("robots")
	if other.valid() || other.Label() != "robots" || other.Plural() != "robots" {
		t.Errorf("an unknown category: valid=%v label=%q plural=%q", other.valid(), other.Label(), other.Plural())
	}
}

func TestHashIsStableAndSeparatesItsParts(t *testing.T) {
	// FNV-32a of "service|openai", worked out here from the algorithm's two
	// constants. The value is stored in MySQL and shared with probe instances,
	// so it must never change.
	want := uint32(2166136261)
	for _, b := range []byte("service|openai") {
		want = (want ^ uint32(b)) * 16777619
	}

	if got := Hash("service", "openai"); got != want {
		t.Errorf("Hash(service, openai) = %#x, want %#x", got, want)
	}

	if Hash("a", "bc") == Hash("ab", "c") {
		t.Error("the parts of a hash run together")
	}

	if Hash("monitor", "x", "llm.openai", ModeLiveness, "models") == Hash("monitor", "x", "llm.openai", ModeInference, "models") {
		t.Error("the mode is not part of a monitor's identity")
	}
}

// The catalog compiled into the binary must load, and it must be safe to put
// in the URLs the site builds from it.
func TestTheEmbeddedCatalogLoads(t *testing.T) {
	c := embedded(t)

	if len(c.Services) < 20 || len(c.Monitors) < len(c.Services) {
		t.Fatalf("%d services, %d monitors: the embedded catalog looks truncated", len(c.Services), len(c.Monitors))
	}

	serviceIDs, monitorIDs := map[uint32]string{}, map[uint32]string{}

	for _, s := range c.Services {
		if other, dup := serviceIDs[s.ID]; dup || s.ID == 0 {
			t.Errorf("%s: service ID %d is zero or shared with %s", s.Slug, s.ID, other)
		}

		serviceIDs[s.ID] = s.Slug

		// /compare/{a}-vs-{b} and /is-{slug}-down split on these.
		names := append([]string{s.Slug}, s.Aliases...)
		for _, n := range s.Also {
			names = append(names, n.Slug)
		}

		for _, name := range names {
			if strings.Contains(name, "-vs-") || strings.HasSuffix(name, "-vs") || strings.HasPrefix(name, "vs-") {
				t.Errorf("%s: %q cannot be told apart in a /compare/a-vs-b URL", s.Slug, name)
			}
		}

		if len(s.Monitors) == 0 {
			t.Errorf("%s: no monitor at all, so the service can never have data", s.Slug)
		}

		for _, m := range s.Monitors {
			if other, dup := monitorIDs[m.ID]; dup || m.ID == 0 {
				t.Errorf("%s: monitor ID %d (%s %s) is zero or shared with %s", s.Slug, m.ID, m.Kind, m.Target, other)
			}

			monitorIDs[m.ID] = s.Slug + " " + m.Target

			if m.Every != 0 && m.Every < MinInterval {
				t.Errorf("%s: %s every %s", s.Slug, m.Target, m.Every)
			}

			if m.Provider != "" && c.Service(m.Provider) == nil {
				t.Errorf("%s: %s names provider %q", s.Slug, m.Target, m.Provider)
			}
		}
	}

	for alias, s := range c.Aliases() {
		if c.Service(alias) != nil {
			t.Errorf("alias %q of %s is also a slug", alias, s.Slug)
		}
	}
}

// embedded is the catalog compiled into the binary.
func embedded(t *testing.T) *Catalog {
	t.Helper()

	names, err := fs.Glob(opensi.ConfigFS, "catalog/*.yaml")
	if err != nil || len(names) == 0 {
		t.Fatalf("no embedded catalog: %v %v", names, err)
	}

	files := map[string][]byte{}

	for _, n := range names {
		b, err := fs.ReadFile(opensi.ConfigFS, n)
		if err != nil {
			t.Fatal(err)
		}

		files[n] = b
	}

	c, err := Parse(files, kinds)
	if err != nil {
		t.Fatalf("the embedded catalog does not validate:\n%v", err)
	}

	return c

}

// The embedded catalog has one service per provider: an app is a name of its
// provider, never a second service that reads the same status page.
func TestTheEmbeddedCatalogHasOneServicePerProvider(t *testing.T) {
	c := embedded(t)

	for slug, want := range map[string]struct{ provider, name, full string }{
		"chatgpt":    {"openai", "ChatGPT", "OpenAI · ChatGPT"},
		"claude":     {"anthropic", "Claude", "Anthropic · Claude"},
		"gemini":     {"gemini-api", "Gemini", "Google Gemini"},
		"perplexity": {"perplexity-api", "Perplexity", "Perplexity"},
	} {
		if c.Service(slug) != nil {
			t.Errorf("%s is still a service of its own", slug)
		}

		n := c.Named(slug)
		if n == nil || n.Of == nil || n.Of.Slug != want.provider || n.Name != want.name || c.Resolve(slug) != n.Of {
			t.Errorf("%s is not a name of %s: %+v", slug, want.provider, n)

			continue
		}

		if got := n.Of.FullName(); got != want.full {
			t.Errorf("%s is shown as %q, want %q", want.provider, got, want.full)
		}

		if got := c.Asked(slug); got != want.name {
			t.Errorf("people ask about %s as %q, want %q", slug, got, want.name)
		}
	}

	// The old addresses of the apps still lead to the provider.
	for alias, provider := range map[string]string{
		"chat-gpt": "openai", "chatgpt-app": "openai", "chat-openai": "openai",
		"claude-ai": "anthropic", "claude-app": "anthropic", "claudeai": "anthropic",
		"gemini-app": "gemini-api", "google-gemini-app": "gemini-api", "bard": "gemini-api",
		"perplexity-ai": "perplexity-api", "perplexity-app": "perplexity-api", "pplx": "perplexity-api",
	} {
		if got := c.Resolve(alias); got == nil || got.Slug != provider || c.Named(alias) != nil {
			t.Errorf("the alias %s does not lead to %s as a plain alias: %v", alias, provider, got)
		}
	}

	// One status page is read once, for everything it covers. A product
	// that is a part of a provider's page (Claude Code, Codex) reads the
	// same page narrowed to its components: that is another reading, never
	// a second service of the whole page.
	for _, msg := range sharedPages(c.Services) {
		t.Error(msg)
	}

	read := map[string]bool{}

	for _, s := range c.Services {
		if s.Official != nil && len(s.Official.Components) == 0 {
			read[s.Official.URL] = true
		}
	}

	if len(read) < 10 {
		t.Fatalf("%d status pages are read: the test proves nothing", len(read))
	}

	for _, slug := range []string{"openai", "anthropic", "perplexity-api"} {
		if s := c.Service(slug); s == nil || s.Official == nil || strings.Contains(s.Official.URL, "#") {
			t.Errorf("%s does not read its whole status page: %+v", slug, s)
		}
	}

	if p := c.Service("perplexity-api"); p == nil || p.Name != "Perplexity" {
		t.Errorf("perplexity-api is named %+v, want Perplexity", p)
	}
}

// sharedPages reports the status pages two services read without saying whose
// they are. A URL may be shared only when one service owns it and every other
// one reading it says so with "owner:" naming that service.
func sharedPages(services []*Service) []string {
	read := map[string][]*Service{}

	var urls []string

	for _, s := range services {
		if s.Official == nil || len(s.Official.Components) > 0 {
			continue
		}

		if read[s.Official.URL] == nil {
			urls = append(urls, s.Official.URL)
		}

		read[s.Official.URL] = append(read[s.Official.URL], s)
	}

	var out []string

	for _, u := range urls {
		list := read[u]
		if len(list) < 2 {
			continue
		}

		var owners []*Service

		for _, s := range list {
			if s.Official.Owner == "" {
				owners = append(owners, s)
			}
		}

		ok := len(owners) == 1

		for _, s := range list {
			ok = ok && (s.Official.Owner == "" || s.Official.Owner == owners[0].Name)
		}

		if !ok {
			var slugs []string
			for _, s := range list {
				slugs = append(slugs, s.Slug)
			}

			out = append(out, strings.Join(slugs, " and ")+" both read "+u)
		}
	}

	return out
}

func TestAPageIsSharedOnlyWithItsNamedOwner(t *testing.T) {
	const feed = `official: {format: rss, url: "https://s.example/feed"`

	cloud := "- {slug: cloud, name: Big Cloud, category: infra, " + feed + "}}\n"

	for name, c := range map[string]struct {
		yaml string
		ok   bool
	}{
		"the owner is named":      {cloud + "- {slug: part, name: Part, category: app, " + feed + ", owner: Big Cloud}}", true},
		"no owner":                {cloud + "- {slug: part, name: Part, category: app, " + feed + "}}", false},
		"another owner":           {cloud + "- {slug: part, name: Part, category: app, " + feed + ", owner: Other}}", false},
		"nobody is the owner":     {"- {slug: a, name: A, category: app, " + feed + ", owner: B}}\n- {slug: b, name: B, category: app, " + feed + ", owner: A}}", false},
		"one of two names it not": {cloud + "- {slug: a, name: A, category: app, " + feed + ", owner: Big Cloud}}\n- {slug: b, name: B, category: app, " + feed + "}}", false},
	} {
		got, err := parse(t, c.yaml)
		if err != nil {
			t.Fatal(err)
		}

		if msgs := sharedPages(got.Services); (len(msgs) == 0) != c.ok {
			t.Errorf("%s: %v", name, msgs)
		}
	}
}

// A named alias is a product people know a provider by. It is an address
// and a name of the one service.
func TestNamedAliasesResolveToTheirService(t *testing.T) {
	c, err := parse(t, `
- slug: acme
  name: Acme
  short: Acme API
  category: llm-api
  aliases: [acme-ai]
  also:
    - { slug: acmechat, name: AcmeChat }
    - { slug: acme-studio, name: Acme Studio }
- slug: other
  name: Other
  category: app
`)
	if err != nil {
		t.Fatal(err)
	}

	acme := c.Service("acme")

	if c.Service("acmechat") != nil || c.Resolve("acmechat") != acme || c.Resolve("acme-studio") != acme {
		t.Errorf("a named alias is a service, or does not resolve to its own")
	}

	if n := c.Named("acmechat"); n == nil || n.Name != "AcmeChat" || n.Of != acme {
		t.Errorf("Named(acmechat) = %+v", n)
	}

	// A slug and a plain alias are not named aliases.
	if c.Named("acme") != nil || c.Named("acme-ai") != nil || c.Named("nope") != nil {
		t.Error("Named() answered for a slug, a plain alias or nothing")
	}

	if _, plain := c.Aliases()["acmechat"]; plain || len(c.Aliases()) != 1 {
		t.Errorf("Aliases() = %v, want the plain alias only", c.Aliases())
	}

	// The full name adds the names the service's own does not hold.
	if got := acme.FullName(); got != "Acme · AcmeChat · Acme Studio" {
		t.Errorf("FullName = %q", got)
	}

	if got := c.Service("other").FullName(); got != "Other" {
		t.Errorf("FullName of a service with one name = %q", got)
	}

	for slug, want := range map[string]string{"acmechat": "AcmeChat", "acme": "Acme API", "acme-ai": "Acme API", "other": "Other", "nope": ""} {
		if got := c.Asked(slug); got != want {
			t.Errorf("Asked(%q) = %q, want %q", slug, got, want)
		}
	}
}

func TestNamedAliasValidation(t *testing.T) {
	const ok = "- {slug: fine, name: Fine, category: app, aliases: [fine-app]}\n"

	for name, tc := range map[string]struct{ yaml, want string }{
		"no name":                      {"- {slug: a, name: A, category: app, also: [{slug: b}]}", `named alias "b" needs a slug and a name`},
		"no slug":                      {"- {slug: a, name: A, category: app, also: [{name: B}]}", "needs a slug and a name"},
		"bad slug":                     {"- {slug: a, name: A, category: app, also: [{slug: \"Not Ok\", name: B}]}", `named alias "Not Ok" may only contain`},
		"its own slug":                 {"- {slug: a, name: A, category: app, also: [{slug: a, name: B}]}", `duplicate slug or alias "a"`},
		"its own plain alias":          {"- {slug: a, name: A, category: app, aliases: [z], also: [{slug: z, name: B}]}", `duplicate slug or alias "z"`},
		"listed twice":                 {"- {slug: a, name: A, category: app, also: [{slug: z, name: B}, {slug: z, name: C}]}", `duplicate slug or alias "z"`},
		"another service's slug":       {ok + "- {slug: a, name: A, category: app, also: [{slug: fine, name: B}]}", `duplicate slug or alias "fine"`},
		"another service's alias":      {ok + "- {slug: a, name: A, category: app, also: [{slug: fine-app, name: B}]}", `duplicate slug or alias "fine-app"`},
		"another's named alias":        {"- {slug: a, name: A, category: app, also: [{slug: z, name: Z}]}\n- {slug: b, name: B, category: app, also: [{slug: z, name: Z}]}", `duplicate slug or alias "z"`},
		"a slug that is a named one":   {"- {slug: a, name: A, category: app, also: [{slug: z, name: Z}]}\n- {slug: z, name: B, category: app}", "z: duplicate slug or alias"},
		"an alias that is a named one": {"- {slug: a, name: A, category: app, also: [{slug: z, name: Z}]}\n- {slug: b, name: B, category: app, aliases: [z]}", `duplicate slug or alias "z"`},
	} {
		_, err := parse(t, tc.yaml)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

// A model's own every beats its service's and the profile's interval: the
// catalog can say that one model is called once a day.
func TestAModelsOwnIntervalWins(t *testing.T) {
	c, err := parse(t, `
- slug: a
  name: A
  category: llm-api
  intervals: { inference: 10m }
  monitors:
    - kind: llm.openai
      models: [{ id: daily, every: 24h }, { id: plain }]
`)
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]time.Duration{}
	for _, m := range c.Service("a").Monitors {
		got[m.Target] = m.Every
	}

	if got["daily"] != 24*time.Hour || got["plain"] != 10*time.Minute {
		t.Fatalf("intervals = %v", got)
	}
}
