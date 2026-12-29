package sites

import (
	"context"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
	"golang.org/x/text/unicode/norm"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/netguard"
)

// What another part of the site may ask about a website that somebody typed,
// without the website being tracked.

// Harmful asks the safety filter whether it lists a name as harmful or adult.
// ok is false when the filter did not say.
func Harmful(ctx context.Context, asker Asker, host string) (harmful, ok bool) {
	v := askFilter(ctx, asker, host)

	return v == filterHarmful, v != filterSilent
}

// HeadHolds reports whether the head of a page has the owner's tag with a
// value. A tag further down may be a visitor's own words.
func HeadHolds(body []byte, want string) bool { return want != "" && headHolds(body, want) }

// A name of DNS has 253 characters at most, and one with more than ten labels or
// twelve words is no company's website.
const (
	hostMax   = 253
	hostParts = 10
	wordsMax  = 12
)

// TooLong reports whether a host is too long to be read at all: what reading it
// costs grows with its words.
func TooLong(host string) bool {
	return len(host) > hostMax || strings.Count(host, ".") >= hostParts || len(hostWords(host)) > wordsMax
}

// hostWords are the words of a host without its ending: its labels, split at
// hyphens too. Punycode is read as the letters that it stands for.
func hostWords(host string) []string {
	return strings.FieldsFunc(unicodeLabels(withoutSuffix(host)), func(r rune) bool { return r == '.' || r == '-' })
}

// HostLikeKnown names the service of the catalog, or the well-known company,
// whose name a host has in it: "openai-credits.com", "0penai.net",
// "paypal-login.com". host is in the stored form, and none of a service's own.
// A service's name that is an everyday word is left to NameLikeKnown. A host
// that is TooLong is not read: whoever asks refuses it first.
func HostLikeKnown(c *catalog.Catalog, host string) (string, bool) {
	if TooLong(host) {
		return "", false
	}

	domain, _ := netguard.Domain(host)

	return likeKnown(c, hostWords(host), true, domain)
}

func unicodeLabels(name string) string {
	labels := strings.Split(name, ".")
	for i, label := range labels {
		if read, err := idna.Punycode.ToUnicode(label); err == nil {
			labels[i] = read
		}
	}

	return strings.Join(labels, ".")
}

// Bounds of what NameLikeKnown reads, and its answer beyond them.
const (
	nameBytes = 200
	nameWords = 2 * wordsMax
	unread    = "another company"
)

// wordsOf are the words of a name, as NameLikeKnown reads them.
func wordsOf(name string) []string {
	return strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.Is(unicode.Mn, r) })
}

// NameLikeKnown names the service of the catalog, this site or another well-known
// company that a name can be taken for: "OpenAI Official", "Claude Pro", "0pen
// AI", and "ОpenAI" with a Cyrillic letter. A well-known company that is not in
// the catalog may have its name on its own domain: "Stripe" at stripe.com.
func NameLikeKnown(c *catalog.Catalog, name, host string) (string, bool) {
	if len(name) > nameBytes {
		return unread, true
	}

	words := wordsOf(name)
	if len(words) > nameWords {
		return unread, true
	}

	domain, _ := netguard.Domain(host)

	return likeKnown(c, words, false, domain)
}

// famousDomains are the domains of the well-known names of fits.yaml that are
// not in the catalog. Only there may such a name stand. A domain that is not
// certain is left out. A refused ask is not stored, so no operator can approve
// it: the refusal sends its owner to Talk to us, and the domain is added here.
var famousDomains = map[string][]string{
	"sora": {"sora.com"}, "deepmind": {"deepmind.com", "deepmind.google"}, "amazon": {"amazon.com", "amazon.co.uk", "amazon.de", "amazon.in"},
	"nvidia": {"nvidia.com"}, "facebook": {"facebook.com"}, "instagram": {"instagram.com"}, "whatsapp": {"whatsapp.com"}, "paypal": {"paypal.com"},
	"stripe": {"stripe.com"}, "llama": {"llama.com"}, "doubao": {"doubao.com"}, "character.ai": {"character.ai"}, "suno": {"suno.com", "suno.ai"},
	"apple": {"apple.com"}, "icloud": {"icloud.com"}, "gmail": {"gmail.com"}, "outlook": {"outlook.com"}, "youtube": {"youtube.com"}, "tiktok": {"tiktok.com"},
	"snapchat": {"snapchat.com"}, "linkedin": {"linkedin.com"}, "twitter": {"twitter.com"}, "meta": {"meta.com", "meta.ai"}, "metamask": {"metamask.io"},
	"coinbase": {"coinbase.com"}, "binance": {"binance.com", "binance.us"}, "netflix": {"netflix.com"}, "spotify": {"spotify.com"}, "dropbox": {"dropbox.com"},
	"docusign": {"docusign.com"}, "adobe": {"adobe.com"}, "shopify": {"shopify.com"}, "ebay": {"ebay.com", "ebay.co.uk", "ebay.de"}, "walmart": {"walmart.com"},
	"visa": {"visa.com"}, "mastercard": {"mastercard.com"}, "amex": {"americanexpress.com"}, "venmo": {"venmo.com"}, "zelle": {"zellepay.com", "zelle.com"},
	"american express": {"americanexpress.com"}, "citi": {"citi.com", "citibank.com"}, "chase bank": {"chase.com"},
	"klarna": {"klarna.com"}, "revolut": {"revolut.com"}, "chase": {"chase.com"}, "citibank": {"citibank.com", "citi.com"}, "wellsfargo": {"wellsfargo.com"},
	"bankofamerica": {"bankofamerica.com"}, "barclays": {"barclays.com", "barclays.co.uk"}, "hsbc": {"hsbc.com", "hsbc.co.uk"},
	"santander": {"santander.com", "santander.co.uk"}, "fedex": {"fedex.com"}, "usps": {"usps.com"}, "dhl": {"dhl.com"}, "roblox": {"roblox.com"},
	"samsung": {"samsung.com"},
}

// beside are words that make no other name of one they stand beside or are
// written together with. plainer are those of them that do so even beside an
// everyday word: "Cursor Pro" is Cursor, and "Cursor Shop" may be anybody.
var (
	plainer = []string{"ai", "api", "app", "pro", "plus", "ultra", "max", "inc", "llc", "ltd", "the", "official", "gpt"}
	beside  = append([]string{
		"credits", "credit", "free", "hq", "io", "get", "try", "use", "go", "my", "login", "signin", "account", "accounts", "team", "teams", "chat", "bot", "support", "help",
		"status", "online", "web", "cloud", "labs", "lab", "dev", "store", "shop", "buy", "cheap", "key", "keys", "token", "tokens", "download", "desktop", "mobile",
		"premium", "vip", "hub", "pay", "billing", "enterprise", "business", "community", "partner", "partners", "by", "for", "with", "www",
	}, plainer...)
)

// asking are words that beside a well-known everyday name, in the name of a
// website, ask a visitor for something: "apple-login" is taken for Apple, and
// "apple-orchard" may be anybody.
var asking = []string{"www", "login", "signin", "secure", "verify", "account", "accounts", "billing", "pay", "support", "help"}

// money are the banks and the payment and crypto-exchange companies among the
// well-known names. Such a name is refused wherever it stands off the company's
// own domains, everyday word or not.
var money = []string{
	"paypal", "stripe", "metamask", "coinbase", "binance", "visa", "mastercard", "amex", "american express", "venmo", "zelle", "klarna", "revolut",
	"chase", "chase bank", "citi", "citibank", "wellsfargo", "bankofamerica", "barclays", "hsbc", "santander",
}

// moneyWords and products are what else, beside those above, leaves a name its
// company's: written together with a money name, or beside another well-known
// everyday one. Among products are the companies' own.
var (
	moneyWords = []string{"bank", "card", "wallet", "exchange"}
	products   = append([]string{
		"id", "music", "files", "acrobat", "reader", "photoshop", "creative", "sign", "quest", "horizon", "watch", "iphone", "ipad", "mac", "store", "shop", "cloud", "tv",
		"drive", "paper", "mail", "workspace", "business", "suite", "ads", "pay", "support", "help", "login", "signin", "account", "security", "verify", "service", "services",
	}, moneyWords...)
)

// madeOf reports whether a word is empty or nothing but words of a list.
func madeOf(word string, list []string) bool {
	if word == "" {
		return true
	}

	for _, w := range list {
		if rest, ok := strings.CutPrefix(word, bones(w)); ok && madeOf(rest, list) {
			return true
		}
	}

	return false
}

type knownName struct {
	is     string // whom it names
	bones  string
	common bool     // an everyday word, or a short one
	money  bool     // of the list money
	famous bool     // not in the catalog, known all the same
	own    []string // the domains where a famous name may stand
}

func knownNames(c *catalog.Catalog) []knownName {
	var out []knownName

	common := map[string]bool{}
	for _, n := range c.Fits.Common {
		common[letters(n)] = true
	}

	add := func(is, name string) {
		name = strings.ToLower(name)
		short := name

		for _, t := range trailing {
			short = strings.TrimSuffix(short, t)
		}

		for _, n := range []string{name, short} {
			if l := letters(n); len(l) > 1 {
				out = append(out, knownName{is: is, bones: bones(n), common: common[l] || len(l) < longName})
			}
		}
	}

	add("OpenSI Health", "opensi")
	add("OpenSI Health", "opensi health")

	for _, s := range c.Services {
		add(s.Name, s.Name)
		add(s.Name, s.ShortName())

		for _, n := range s.Also {
			add(s.Name, n.Name)
		}
	}

	ours := out

	for _, n := range c.Fits.Names {
		from := len(out)
		add(strings.ToUpper(n[:1])+n[1:], n)

		// "claude" is in the catalog as a part of a longer name.
		inside := slices.ContainsFunc(ours, func(k knownName) bool { return strings.Contains(k.bones, bones(n)) })
		for i := from; i < len(out); i++ {
			out[i].famous = !inside
			out[i].own = famousDomains[n]

			if slices.Contains(money, n) {
				out[i].money, out[i].common = true, false
			}
		}
	}

	return out
}

// likeKnown looks for the names in words: those of a website's name, when host is
// set, or else those of a name on a sign. domain is the website's.
func likeKnown(c *catalog.Catalog, words []string, host bool, domain string) (string, bool) {
	for i, w := range words {
		words[i] = bones(w)
	}

	for _, k := range knownNames(c) {
		if k.famous && slices.Contains(k.own, domain) || !k.famous && k.common && host {
			continue
		}

		// The words that may stand beside an everyday name and leave it the name.
		with := plainer
		if host {
			with = slices.Concat(plainer, asking)
		}

		if k.famous {
			with = slices.Concat(with, products)
		}

		for i := range words {
			for j := i + 1; j <= len(words); j++ {
				if strings.Join(words[i:j], "") != k.bones {
					continue
				}

				rest := slices.Concat(words[:i], words[j:])
				if !k.common || !slices.ContainsFunc(rest, func(w string) bool { return !madeOf(w, with) }) {
					return k.is, true
				}
			}
		}

		// What may be written together with the name and leave it the name.
		together := beside

		switch {
		case k.money:
			together = slices.Concat(beside, moneyWords)
		case k.common && !k.famous:
			continue
		case k.common:
			together = with
		}

		// Written together with another word: "getopenai".
		for _, w := range append(words[:len(words):len(words)], strings.Join(words, "")) {
			for from := 0; ; {
				at := strings.Index(w[from:], k.bones)
				if at < 0 {
					break
				}

				at += from
				// An everyday name that stands alone was judged above, with the
				// words beside it.
				if (!k.common || w != k.bones) && madeOf(w[:at], together) && madeOf(w[at+len(k.bones):], together) {
					return k.is, true
				}

				from = at + 1
			}
		}
	}

	return "", false
}

// passes are signs of other alphabets, and digits, that are read as a Latin
// letter. A small l, a capital I and a 1 look alike, so all of them are one.
var passes = strings.NewReplacer(
	"i", "l", "1", "l", "|", "l", "0", "o", "3", "e", "5", "s", "rn", "m", "vv", "w", "ı", "l",
	"а", "a", "е", "e", "о", "o", "р", "p", "с", "c", "у", "y", "х", "x", "і", "l", "ѕ", "s", "ј", "j", "к", "k", "м", "m", "т", "t", "н", "h", "в", "b", "ԁ", "d", "ԛ", "q", "ԝ", "w", "һ", "h", "ӏ", "l",
	"α", "a", "ο", "o", "ε", "e", "ι", "l", "κ", "k", "ν", "v", "ρ", "p", "τ", "t", "υ", "u", "χ", "x", "ω", "w", "η", "n", "β", "b", "γ", "y", "μ", "m", "ζ", "z",
)

// bones is a name as the eye takes it: small letters and digits with no
// accents, each sign as the letter it passes for.
func bones(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '|' {
			return unicode.ToLower(r)
		}

		return -1
	}, norm.NFKD.String(s))

	return passes.Replace(s)
}
