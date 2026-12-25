package sites

import (
	_ "embed"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/netguard"
)

//go:embed testdata/heads.json
var headsJSON []byte

// realHead is what the home page of a real website said of itself on the day
// it was read. cut is set where the text ends early.
type realHead struct {
	Host          string `json:"host"`
	Fits          bool   `json:"fits"`
	Title         string `json:"title"`
	Description   string `json:"description"`
	OGTitle       string `json:"og_title"`
	OGDescription string `json:"og_description"`
}

func realHeads(t *testing.T) []realHead {
	t.Helper()

	var out []realHead
	if err := json.Unmarshal(headsJSON, &out); err != nil {
		t.Fatal(err)
	}

	if len(out) < 55 {
		t.Fatalf("%d heads", len(out))
	}

	return out
}

// At most three of the saved home pages of real sites are judged wrong, and
// no ordinary one is taken for a Super Intelligence product.
func TestRealHomePagesAreJudgedRight(t *testing.T) {
	c := realCatalog(t)
	listed := map[string]bool{}

	for _, d := range c.Fits.Domains {
		listed[d] = true
	}

	wrong, byTerms := 0, 0

	for _, v := range realHeads(t) {
		h := head{Title: v.Title, Rest: []string{v.Description, v.OGTitle, v.OGDescription}}
		terms, words := judge(h)
		got := terms || c.ServiceAt(v.Host) != nil || under(listed, v.Host)

		if terms != v.Fits {
			byTerms++
		}

		if got == v.Fits {
			continue
		}

		wrong++

		t.Logf("%s: fits is %v, want %v (terms %v)", v.Host, got, v.Fits, words)

		if got {
			t.Errorf("%s is an ordinary website and was taken for a product", v.Host)
		}
	}

	t.Logf("wrong: %d; with the terms alone: %d", wrong, byTerms)

	if wrong > 3 {
		t.Errorf("%d of the saved pages are judged wrong, at most 3 may be", wrong)
	}
}

func TestTheTermsAreWholeWordsAndSomeOnlyInCapitals(t *testing.T) {
	for _, tc := range []struct {
		title, rest string
		want        bool
	}{
		{"Acme: AI for lawyers", "", true},
		{"Acme (LLMs in production)", "", true},
		{"Acme | generative video", "", true},
		{"Acme: künstliche Intelligenz für alle", "", true},
		{"阿克米 人工智能平台", "", true},
		{"Acme", "Chatbots for shops, built on language models", true},
		{"Acme", "One chatbot for shops", false},
		{"J'ai faim", "Un chat qui m'a dit: ai", false},
		{"Rag rugs and carpets", "A rag rug is a rug of rags", false},
		{"Thai food in Dubai", "MAIN street, AIR conditioned", false},
		{"Email hosting", "Retail and email", false},
		{"", "", false},
	} {
		if got, words := judge(head{Title: tc.title, Rest: []string{tc.rest}}); got != tc.want {
			t.Errorf("%q / %q: fits is %v (%v), want %v", tc.title, tc.rest, got, words, tc.want)
		}
	}
}

// The same sentence in the description and in og:description is one sentence.
func TestARepeatedDescriptionCountsOnce(t *testing.T) {
	h := head{Title: "Acme", Rest: []string{"A chatbot for shops", "A chatbot for shops"}}
	if ok, words := judge(h); ok {
		t.Errorf("one term said twice was counted twice: %v", words)
	}
}

func TestTheHeadIsReadFromThePage(t *testing.T) {
	h := readHead([]byte(`<!doctype html><html><head>
		<meta charset="utf-8"><title>
		Acme &amp; Co </title><title>second</title>
		<meta name="description" content="What it is">
		<meta property="og:title" content="Acme OG"><meta property='og:description' content='More'>
		<meta name="keywords" content="AI, AI, AI">
		<script>var s = "<title>AI</title>"</script></head>
		<body><h1>First <b>heading</b></h1><h1>AI</h1><p>AI AI AI</p></body></html>`), "text/html; charset=utf-8")

	if h.Title != "Acme & Co" {
		t.Errorf("title %q", h.Title)
	}

	if want := []string{"What it is", "Acme OG", "More", "First heading"}; !slices.Equal(h.Rest, want) {
		t.Errorf("rest %q, want %q", h.Rest, want)
	}

	// Whatever a server sends, the reader ends.
	for _, junk := range []string{"", "<", "<title>", "<title>AI", "<!--", "\x00\xff\xfe<title>x</title>", `<meta content="AI`} {
		_ = readHead([]byte(junk), "application/octet-stream")
	}
}

// S9: names that look like a known one are held for a person.
func TestS9NamesThatLookLikeAKnownOneAreHeld(t *testing.T) {
	l := newLooks(realCatalog(t))

	for _, host := range []string{
		"0penai.com", "chatgtp.com", "opneai.com", "antrhopic.com", "chat.gpt-login.ai", "grok-billing.com", "openai-login.com",
		"my-chatgpt.com", "claude.support-login.com", "rnistral.com", "perp1exity.net", "xn--pena-0sa.com", "login-openai.dev",
		// An everyday word that is also a known name, between hyphens.
		"stripe-login.com", "pay-stripe.com", "sora-video.ai", "notion-login.com", "login.stripe-pay.com", "chase-verify.com", "apple-id.net",
		"visa-check.com", "meta-login.com", "my-binance.com", "coinbase-wallet.net", "mycoinbase.com", "netflix-billing.com", "paypa1.com",
		"mastercard-login.com", "metamask-help.com", "wellsfargo-login.com", "gmail-login.com",
	} {
		if !l.like(host) {
			t.Errorf("%s is not held", host)
		}
	}

	for _, host := range []string{
		"togetherhealth.com", "model.ai", "canvas.net", "acmebot.ai", "notional.com", "writersblock.com", "relevancelabs.com",
		"modalshop.com", "groceries.shop", "springfield.org", "bakery.co.uk", "weather.com", "lego.com",
		"sorakit.com", "metadata.dev", "metaphor.com", "purchase.com", "pineapple.com", "grapple.dev", "finance.com", "my-finance.com", "email.ai",
		"cloud-notes.com", "revolution.com", "gazelle.com", "visage.com", "adobehouse.com", "stripes.com", "document.ai", "dropbot.ai", "youtuber.com",
		"read-later.com", "render-farm.com", "daily-bread.com",
	} {
		if l.like(host) {
			t.Errorf("%s is held, and looks like nothing we know", host)
		}
	}
}

// The ending a platform hands out is not part of a site's name, and does not
// hide one either.
func TestS9TheEndingOfAPlatformIsNoLookAlike(t *testing.T) {
	l := newLooks(realCatalog(t))

	for _, ending := range []string{
		"vercel.app", "netlify.app", "github.io", "replit.app", "onrender.com", "supabase.co", "base44.app", "convex.app", "azurewebsites.net",
		"pages.dev", "workers.dev", "lovable.app", "fly.dev", "up.railway.app", "web.app", "herokuapp.com", "streamlit.app", "hf.space", "modal.run",
		"manus.space", "surge.sh", "canva.site", "substack.com", "wordpress.com", "mintlify.app", "glide.page", "us-central1.run.app",
	} {
		if h := "mealmate." + ending; l.like(h) {
			t.Errorf("%s is held for its ending", h)
		}

		for _, name := range []string{"openai", "0penai", "open-ai", "chat.gpt", "chatgpt-login", "claude.login", "gpt", "stripe", "xn--pena-0sa"} {
			if h := name + "." + ending; !l.like(h) {
				t.Errorf("%s is not held", h)
			}
		}
	}

	// An ending that was chosen counts: it spells the name out.
	for _, h := range []string{"open.ai", "chat.gpt", "clau.de", "x.vercel.com.co"} {
		if !l.like(h) {
			t.Errorf("%s is not held", h)
		}
	}
}

// No ordinary site of the saved ones would be held for its name.
func TestS9OrdinarySitesAreNotHeld(t *testing.T) {
	c := realCatalog(t)
	l := newLooks(c)

	for _, v := range realHeads(t) {
		// The website of a bank is what its name says: that one is looked at.
		name, _, _ := strings.Cut(v.Host, ".")
		if !v.Fits && !slices.Contains(c.Fits.Names, name) && l.like(v.Host) {
			t.Errorf("%s is held", v.Host)
		}
	}
}

// The catalog speaks for the websites of its services, and for what is under
// them.
func TestTheCatalogKnowsItsOwnWebsites(t *testing.T) {
	c := realCatalog(t)

	n := 0

	for _, v := range c.Services {
		for _, d := range append(c.Fits.Services[v.Slug], v.Domains...) {
			n++

			if got := c.ServiceAt("docs." + d); got == nil || got.Slug != v.Slug {
				t.Errorf("docs.%s does not belong to %s", d, v.Slug)
			}
		}
	}

	if c.ServiceAt("example.com") != nil {
		t.Error("example.com belongs to a service")
	}

	t.Logf("%d domains are named in the catalog", n)
}

// The lists hold registered domains, not names under a shared ending, and no
// domain of the lists looks like nothing.
func TestTheListedDomainsAreRegisteredDomains(t *testing.T) {
	for _, d := range realCatalog(t).Fits.Domains {
		if got, _ := netguard.Domain(d); got != d {
			t.Errorf("%s: its registered domain is %s", d, got)
		}
	}
}

func TestRobotsNamesUsOrNobody(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"named", "User-agent: opensi-health\nDisallow: /", true},
		{"named with a version, in capitals", "USER-AGENT: OpenSI-Health/1.0\nDISALLOW: /", true},
		{"one of a group", "User-agent: other\nUser-agent: opensi-health\nDisallow: /\n", true},
		{"with a comment", "User-agent: opensi-health # you\nDisallow: / # all", true},
		{"everybody", "User-agent: *\nDisallow: /", false},
		{"somebody else after us", "User-agent: opensi-health\nDisallow: /private\n\nUser-agent: other\nDisallow: /", false},
		{"a part only", "User-agent: opensi-health\nDisallow: /admin", false},
		{"allowed again", "User-agent: opensi-health\nDisallow: /\nAllow: /", false},
		{"empty rule", "User-agent: opensi-health\nDisallow:", false},
		{"a longer name", "User-agent: opensi-healthy\nDisallow: /", false},
		{"not a robots.txt", "<html>opensi-health Disallow: /</html>", false},
		{"nothing", "", false},
	} {
		if got := robotsRefuse([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTheFilterIsRead(t *testing.T) {
	for body, want := range map[string]verdict{
		`{"Status":0,"Answer":[{"data":"0.0.0.0"}]}`:       filterHarmful,
		`{"Status":0,"Answer":[{"data":"93.184.216.34"}]}`: filterClean,
		`{"Status":0}`: filterClean,
		`{"Status":3}`: filterClean,
		`{"Status":2}`: filterSilent,
		`{}`:           filterSilent,
		`<html>`:       filterSilent,
		``:             filterSilent,
	} {
		if got := readFilter([]byte(body)); got != want {
			t.Errorf("%s: %d, want %d", body, got, want)
		}
	}
}
