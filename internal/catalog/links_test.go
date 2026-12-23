package catalog

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const linkServices = `
- { slug: alpha, name: Alpha, category: app, aliases: [alpha-two] }
- { slug: beta, name: Beta, category: infra, called: [Beta, Beta Cloud] }
`

const goodLink = `
- service: alpha
  uses: beta
  kind: hosting
  strength: part
  part: 'the site'
  source: 'https://alpha.test/incident'
  said_by: service
  checked: '2026-12-22'
  quote: 'We run on Beta.'
`

func parseLinks(links, suppliers, past string) (*Catalog, error) {
	return Parse(map[string][]byte{
		"a.yaml": []byte(linkServices), LinksFile: []byte(links),
		SuppliersFile: []byte(suppliers), PastFile: []byte(past),
	}, kinds)
}

func TestLinksAreLoadedByNameAndAreNotServices(t *testing.T) {
	c, err := parseLinks(goodLink, "- { slug: gamma, name: Gamma Suite, why_no_status: none }\n", "")
	if err != nil {
		t.Fatal(err)
	}

	if len(c.Services) != 2 || len(c.Links) != 1 || len(c.Suppliers) != 1 {
		t.Fatalf("%d services, %d links, %d suppliers", len(c.Services), len(c.Links), len(c.Suppliers))
	}

	if got := c.CalledNames("beta"); !slices.Equal(got, []string{"Beta", "Beta Cloud"}) {
		t.Errorf("called = %v", got)
	}

	for slug, want := range map[string]string{"alpha": "Alpha", "gamma": "Gamma Suite"} {
		if got := c.CalledNames(slug); !slices.Equal(got, []string{want}) {
			t.Errorf("%s is called %v, want its name", slug, got)
		}
	}
}

func TestABadLinkFailsTheBoot(t *testing.T) {
	sub := func(old, with string) string { return strings.Replace(goodLink, old, with, 1) }

	for name, c := range map[string]struct{ links, suppliers, past, want string }{
		"unknown service":   {links: sub("service: alpha", "service: nobody"), want: "unknown service"},
		"an alias":          {links: sub("service: alpha", "service: alpha-two"), want: "unknown service"},
		"unknown upstream":  {links: sub("uses: beta", "uses: nobody"), want: "unknown upstream"},
		"uses itself":       {links: sub("uses: beta", "uses: alpha"), want: "itself"},
		"twice":             {links: goodLink + goodLink, want: "twice"},
		"part without part": {links: sub("  part: 'the site'\n", ""), want: "needs a part"},
		"no quote":          {links: sub("quote: 'We run on Beta.'", "quote: ''"), want: "quote"},
		"long quote":        {links: sub("We run on Beta.", strings.Repeat("a", 301)), want: "quote"},
		"http source":       {links: sub("https://", "http://"), want: "https"},
		"no checked":        {links: sub("checked: '2026-12-22'", "checked: ''"), want: "checked"},
		"bad strength":      {links: sub("strength: part", "strength: some"), want: "strength"},
		"bad kind":          {links: sub("kind: hosting", "kind: magic"), want: "kind"},
		"unknown field":     {links: sub("said_by: service", "said_bye: service"), want: "said_bye"},
		"shared called":     {suppliers: "- { slug: gamma, name: Gamma, called: [beta cloud] }\n", want: "called"},
		"supplier slug":     {suppliers: "- { slug: alpha-two, name: Other }\n", want: "duplicate"},
		"past upstream": {past: "- { uses: nobody, service: alpha, date: '2026-01-02', text: t, quote: q, source: 'https://a.test', checked: '2026-12-22' }\n",
			want: "unknown upstream"},
	} {
		_, err := parseLinks(c.links, c.suppliers, c.past)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want %q", name, err, c.want)
		}
	}
}

// Time passing must not stop a server.
func TestAnOldLinkIsNotABootErrorButIsDueAndThenLeaves(t *testing.T) {
	c, err := parseLinks(strings.Replace(goodLink, "2026-12-22", "2001-01-01", 1), "", "")
	if err != nil {
		t.Fatal(err)
	}

	l := c.Links[0]
	day := 24 * time.Hour

	for _, k := range []struct {
		kind string
		age  time.Duration
	}{{"hosting", 180 * day}, {"model-provider", 90 * day}} {
		l.Kind = k.kind

		if l.Due(l.CheckedAt.Add(k.age)) || !l.Due(l.CheckedAt.Add(k.age+day)) {
			t.Errorf("%s: due after %s", k.kind, k.age)
		}

		if l.Expired(l.CheckedAt.Add(2*k.age)) || !l.Expired(l.CheckedAt.Add(2*k.age+day)) {
			t.Errorf("%s: expired after twice %s", k.kind, k.age)
		}
	}
}

func TestI71EveryEmbeddedLinkHasASourceAQuoteAndACheckedDate(t *testing.T) {
	c := embedded(t)

	if len(c.Links) != 45 || len(c.Suppliers) != 1 || len(c.Past) != 3 {
		t.Fatalf("%d links, %d suppliers, %d past outages", len(c.Links), len(c.Suppliers), len(c.Past))
	}

	for _, l := range c.Links {
		if !strings.HasPrefix(l.Source, "https://") || l.Quote == "" || l.CheckedAt.IsZero() {
			t.Errorf("%s uses %s: no source, quote or date", l.Service, l.Uses)
		}
	}

	for slug, want := range map[string][]string{
		"aws":           {"AWS", "Amazon Web Services", "CloudFront", "Amazon CloudFront", "AWS CloudFront"},
		"bedrock":       {"AWS Bedrock", "Amazon Bedrock"},
		"azure":         {"Azure", "Microsoft Azure"},
		"azure-openai":  {"Azure OpenAI"},
		"google-cloud":  {"Google Cloud", "GCP", "Google Cloud Platform"},
		"gemini-api":    {"Gemini API"},
		"xai":           {"xAI", "SpaceXAI"},
		"microsoft-365": {"Microsoft 365"},
		"vercel":        {"Vercel"},
	} {
		if got := c.CalledNames(slug); !slices.Equal(got, want) {
			t.Errorf("%s is called %v, want %v", slug, got, want)
		}
	}
}

// Links that no source we hold backs stay out, and the words of the others
// say no more than their quotes.
func TestTheLinksSayNoMoreThanTheirQuotes(t *testing.T) {
	links := map[string]*Link{}
	for _, l := range embedded(t).Links {
		links[l.Service+" "+l.Uses] = l
	}

	for _, pair := range []string{
		"perplexity-api aws", "perplexity-api bedrock", "elevenlabs gemini-api", "groq google-cloud", "runpod cloudflare",
		"runpod vercel", "openrouter google-cloud", "notion openai", "canva aws", "gamma aws", "modal aws", "groq cloudflare",
		"huggingface aws", "openai aws", "openai azure", "openai cloudflare", "anthropic azure", "anthropic google-cloud",
		"cursor github", "lovable supabase", "openrouter anthropic",
	} {
		if links[pair] != nil {
			t.Errorf("%s is back", pair)
		}
	}

	for pair, part := range map[string]string{
		"assemblyai aws":              "speech to text",
		"vercel aws":                  "Compute, CDN and Firewall",
		"github azure":                "most of github.com",
		"claude-code cloudflare":      "the browser check that can appear at sign-in",
		"claude-code github":          "cloning a repository into a cloud session, and pull requests",
		"langfuse aws":                "Langfuse Cloud",
		"claude-code anthropic":       "Claude API requests",
		"neon aws":                    "projects in AWS regions",
		"supabase aws":                "the projects it hosts",
		"vercel-ai-gateway aws":       "the gateway app itself",
		"vercel-ai-gateway vercel":    "the gateway app itself",
		"github-copilot google-cloud": "Gemini models",
	} {
		if l := links[pair]; l == nil || l.Strength != StrengthPart || l.Part != part {
			t.Errorf("%s: %+v, want the part %q", pair, l, part)
		}
	}
}

// The quote of a link, the note beside it or its part names the product the
// link is from: by name, by another name of it, or by one listed here.
func TestEveryLinkNamesItsProduct(t *testing.T) {
	also := map[string][]string{
		"anthropic": {"Claude"}, "bedrock": {"Bedrock"}, "github-copilot": {"Copilot"},
		"vercel-ai-gateway": {"AI Gateway"}, "cloudflare-ai-gateway": {"AI Gateway"},
	}
	c := embedded(t)

	for _, l := range c.Links {
		s := c.Service(l.Service)
		text := strings.ToLower(l.Quote + "\n" + l.Note + "\n" + l.Part)
		names := append([]string{s.Name, s.CallsName()}, append(s.Aliases, also[l.Service]...)...)

		if !slices.ContainsFunc(names, func(n string) bool { return strings.Contains(text, strings.ToLower(n)) }) {
			t.Errorf("%s uses %s: neither quote, note nor part names the product (%v)", l.Service, l.Uses, names)
		}
	}
}
