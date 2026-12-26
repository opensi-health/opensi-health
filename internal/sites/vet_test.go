package sites

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAHostWithAKnownNameInIt(t *testing.T) {
	c := realCatalog(t)

	for host, want := range map[string]string{
		"openai-credits.com": "OpenAI", "getopenai.io": "OpenAI", "0penai.net": "OpenAI", "openaiapikeys.shop": "OpenAI", "login.openai.support": "OpenAI", "anthropic-billing.com": "Anthropic",
		"acme.com": "", "raycasting.io": "", "mistralwind.com": "", "synthesiagame.com": "", "sourcegraphics.com": "", "deepgrammar.com": "", "linear.app": "", "stripe.com": "", "maid.com": "", "aid.org": "",
	} {
		got, ok := HostLikeKnown(c, host)
		if ok != (want != "") || want != "" && got != want {
			t.Errorf("%s: %q %v, want %q", host, got, ok, want)
		}
	}
}

func TestANameThatIsTakenForAKnownOne(t *testing.T) {
	c := realCatalog(t)

	for _, name := range []string{
		"OpenAI", "Open AI", "OpenAI Official", "ChatGPT Plus", "Claude Pro", "Anthropic Inc", "Gemini Ultra", "0penAI", "OpenAl", "ОpenAI", "ＯpenAI", "Ópen-AI", "Cursor", "Cursor Pro",
		"OpenSI Health", "OpenSI", "Team OpenAI", "Stripe",
	} {
		if _, ok := NameLikeKnown(c, name, "acme.com"); !ok {
			t.Errorf("%q passes", name)
		}
	}

	for _, name := range []string{
		"Acme", "Acme AI", "Lumen", "Precursor Labs", "Ada Lovelace Society", "Zoë & Söhne 株式会社", "The Paint Shop", "Openair Cinema", "Raycasting", "Яндекс", "Aid for All",
	} {
		if is, ok := NameLikeKnown(c, name, "acme.com"); ok {
			t.Errorf("%q is taken for %s", name, is)
		}
	}

	if is, ok := NameLikeKnown(c, "Stripe", "www.stripe.com"); ok {
		t.Errorf("a company's own name on its own website is taken for %s", is)
	}

	if _, ok := NameLikeKnown(c, "Claude", "claude.dev"); !ok {
		t.Error("a name in the catalog passes on a website of that name")
	}
}

// A well-known name stands only on a domain of that company.
func TestAWellKnownNameOnlyOnItsOwnDomain(t *testing.T) {
	c := realCatalog(t)

	for _, own := range [][2]string{
		{"Stripe", "stripe.com"}, {"PayPal", "www.paypal.com"}, {"Amazon", "amazon.co.uk"}, {"Suno", "suno.ai"}, {"DeepMind", "deepmind.google"}, {"Character AI", "character.ai"},
	} {
		if is, ok := NameLikeKnown(c, own[0], own[1]); ok {
			t.Errorf("%s at %s is taken for %s", own[0], own[1], is)
		}

		if is, ok := HostLikeKnown(c, own[1]); ok {
			t.Errorf("%s is taken for %s", own[1], is)
		}
	}

	for _, other := range [][2]string{
		{"Stripe", "stripe.xyz"}, {"PayPal", "paypal.top"}, {"Amazon", "amazon.shop"}, {"Apple", "apple.vercel.app"}, {"Zelle", "zelle.net"},
	} {
		if _, ok := NameLikeKnown(c, other[0], other[1]); !ok {
			t.Errorf("%s passes at %s", other[0], other[1])
		}

		if _, ok := HostLikeKnown(c, other[1]); !ok {
			t.Errorf("%s passes", other[1])
		}
	}

	for host, want := range map[string]bool{
		"paypal-login.com": true, "login.paypal.acme.com": true, "paypallogin.net": true, "amazon-deals.shop": true, "apple-login.com": true, "www.stripe.xyz": true,
		"apple-orchard.com": false, "stripe-painting.com": true, "chase-the-sun.org": true, "metaphor.dev": false, "visalia.org": false,
	} {
		if is, ok := HostLikeKnown(c, host); ok != want {
			t.Errorf("%s: %q %v", host, is, ok)
		}
	}

	for name := range famousDomains {
		if !slices.Contains(c.Fits.Names, name) {
			t.Errorf("%s is not a name of fits.yaml", name)
		}
	}
}

func TestAPunycodeHostIsReadAsItsLetters(t *testing.T) {
	c := realCatalog(t)

	// "оpenai" and "раypal", with Cyrillic letters.
	for host, want := range map[string]string{"xn--penai-iye.com": "OpenAI", "xn--ypal-43d9g.com": "Paypal", "login.xn--ypal-43d9g.net": "Paypal"} {
		if is, ok := HostLikeKnown(c, host); !ok || is != want {
			t.Errorf("%s: %q %v", host, is, ok)
		}
	}

	if _, ok := HostLikeKnown(c, "xn--mnchen-3ya.de"); ok {
		t.Error("a name in another alphabet is taken for a known one")
	}

	if !TooLong(strings.Repeat("a.", 10)+"com") || TooLong(strings.Repeat("a.", 9)+"com") || !TooLong(strings.Repeat("a", 254)) {
		t.Error("where too long begins")
	}

	if _, ok := HostLikeKnown(c, "openai."+strings.Repeat("a.", 10)+"com"); ok {
		t.Error("a host that is too long is read")
	}
}

// A bank's or a payment company's name is refused wherever it stands, and
// another company's everyday name also beside its products and everyday words.
func TestAnEverydayCompanyNameWithAWordBesideIt(t *testing.T) {
	c := realCatalog(t)

	for _, name := range []string{
		"Chase Bank", "Binance Wallet", "Dropbox Files", "Adobe Acrobat", "Apple ID", "Apple Music", "Klarna Bank", "Visa Card", "Meta Quest", "Apple Store", "Apple TV", "iCloud Drive", "Meta Business Suite",
		"Stripe Painting", "The Chase Company", "Citi", "Citi Rewards", "American Express", "Zelle Exchange",
	} {
		if _, ok := NameLikeKnown(c, name, "acme.com"); !ok {
			t.Errorf("%q passes", name)
		}

		host := strings.ReplaceAll(strings.ToLower(name), " ", "-") + ".xyz"
		if _, ok := HostLikeKnown(c, host); !ok {
			t.Errorf("%s passes", host)
		}

		joined := strings.ReplaceAll(strings.ToLower(name), " ", "") + ".xyz"
		if _, ok := HostLikeKnown(c, joined); !ok && name != "Stripe Painting" && name != "Citi Rewards" && name != "The Chase Company" {
			t.Errorf("%s passes", joined)
		}
	}

	for _, own := range [][2]string{
		{"Zelle", "zelle.com"}, {"Chase Bank", "chase.com"}, {"Citi", "citi.com"}, {"American Express", "americanexpress.com"}, {"Apple Music", "apple.com"},
		{"Apple Orchard", "apple-orchard.com"}, {"Meta Analysis Lab", "acme.com"}, {"Citizen Science", "citizen-science.org"}, {"Visalia Bakery", "visalia.org"},
	} {
		if is, ok := NameLikeKnown(c, own[0], own[1]); ok {
			t.Errorf("%s at %s is taken for %s", own[0], own[1], is)
		}

		if is, ok := HostLikeKnown(c, own[1]); ok {
			t.Errorf("%s is taken for %s", own[1], is)
		}
	}
}

// What a host costs to read grows with its words, so there is a limit to them.
func TestAHostWithManyWordsIsNotRead(t *testing.T) {
	c := realCatalog(t)
	many := strings.Repeat("ab-", 20) + "ab"
	host := many + "." + many + "." + many + "." + many[6:] + ".com"
	long := strings.Repeat(strings.Repeat("a", 19)+"-", 11) + strings.Repeat("a", 29) + ".com" // twelve words, 253 characters

	if len(host) > 253 || len(long) != 253 || !TooLong(host) || TooLong(long) || TooLong(strings.Repeat("a-", 11)+"a.com") || !TooLong(strings.Repeat("a-", 12)+"a.com") {
		t.Fatalf("where too long begins: %d, %d", len(host), len(long))
	}

	for _, h := range []string{host, long} {
		best := time.Hour

		for range 5 {
			from := time.Now()
			HostLikeKnown(c, h)
			best = min(best, time.Since(from))
		}

		// Without the limit it is seconds. A busy machine needs some room.
		if best > 250*time.Millisecond {
			t.Errorf("%d characters took %v", len(h), best)
		}
	}
}
