package netguard

import (
	"errors"
	"net"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// What is wrong with an address somebody typed. None of these texts holds the
// address, so each can be shown and logged as it is.
var (
	ErrNotAddress  = errors.New("that is not the address of a public website")
	ErrCredentials = errors.New("the address must not contain a username or password")
	ErrPort        = errors.New("only https addresses on the usual port, 443, can be checked")
	ErrScheme      = errors.New("the address must start with https://")
	ErrQuery       = errors.New("leave out everything from the question mark or # on: secrets often sit there")
	ErrOwnHost     = errors.New("that is our own address")
	ErrLongAddress = errors.New("the address is too long")
)

// maxHost is the longest name the DNS can hold, and maxAddress the longest
// address we keep.
const (
	maxHost    = 253
	maxAddress = 512
)

// names turns a typed name into the one form we store: lower case, punycode.
var names = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.StrictDomainName(true),
	idna.VerifyDNSLength(true), idna.Transitional(false))

// sharedSuffixes are domains whose every subdomain belongs to somebody else
// and which the public suffix list does not hold. One that is on the list, as
// "run.app" with its regions, must not be here: the list knows it better.
var sharedSuffixes = []string{
	// made with a model
	"v0.app", "chatgpt.site", "manus.space", "genspark.space", "space.minimax.io", "databutton.app", "created.app", "rork.app", "youware.app",
	"mgx.world", "preview.emergentagent.com",
	// programs
	"modal.run", "gradio.live", "proxy.runpod.net", "surge.sh", "glitch.me", "koyeb.app", "edgeone.app", "loca.lt", "zapier.app",
	// site builders
	"softr.app", "glide.page", "glideapp.io", "canva.site", "super.site", "tiiny.site", "tiiny.host", "squarespace.com", "weebly.com",
	"strikingly.com", "mystrikingly.com", "godaddysites.com", "hostingersite.com", "jimdosite.com", "jimdofree.com", "site123.me",
	"myportfolio.com", "zohosites.com", "teachable.com", "podia.com",
	// writing and documents
	"substack.com", "wordpress.com", "wpcomstaging.com", "wpengine.com", "kinsta.app", "kinsta.page", "kinsta.cloud", "medium.com", "tumblr.com",
	"ghost.io", "beehiiv.com", "hashnode.dev", "mintlify.app", "neocities.org",
}

// Host reads what somebody typed as the name of a public website and returns
// the name alone: "https://X.AI./pricing?ref=1" is "x.ai". The path, the
// query and the fragment are dropped here, before anything can store or log
// them. own are our own hosts, which are refused.
func Host(raw string, own ...string) (string, error) {
	if len(raw) > maxAddress {
		return "", ErrLongAddress
	}

	u, err := split(raw)
	if err != nil {
		return "", err
	}

	if u.Scheme != "https" && u.Scheme != "http" {
		return "", ErrNotAddress
	}

	return checkHost(u, own)
}

// Address reads what somebody typed as an https address of their own service:
// a path is kept, and anything after a question mark is refused, because
// tokens hide there. The result is the one form we store.
func Address(raw string, own ...string) (string, error) {
	if len(raw) > maxAddress {
		return "", ErrLongAddress
	}

	u, err := split(raw)
	if err != nil {
		return "", err
	}

	if u.Scheme != "https" {
		return "", ErrScheme
	}

	host, err := checkHost(u, own)
	if err != nil {
		return "", err
	}

	if u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return "", ErrQuery
	}

	out := "https://" + host + u.EscapedPath()
	if len(out) > maxAddress {
		return "", ErrLongAddress
	}

	return out, nil
}

// split parses a typed address. A bare name gets https:// in front.
func split(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, ErrNotAddress
	}

	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}

	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return nil, ErrNotAddress
	}

	u.Scheme = strings.ToLower(u.Scheme)

	return u, nil
}

// checkHost holds the rules every address we ask must pass, typed or reached
// by a redirect, and returns its host in the stored form.
func checkHost(u *url.URL, own []string) (string, error) {
	if u.User != nil {
		return "", ErrCredentials
	}

	if p := u.Port(); p != "" && p != "443" {
		return "", ErrPort
	}

	host, err := publicName(u.Hostname())
	if err != nil {
		return "", err
	}

	for _, o := range own {
		if o = strings.ToLower(strings.TrimSuffix(o, ".")); o != "" && under(host, o) {
			return "", ErrOwnHost
		}
	}

	return host, nil
}

// publicName checks that a name can be a website on the public internet and
// returns it lower case and in punycode, with no dot at its end.
func publicName(name string) (string, error) {
	// The length comes first: turning a name into punycode is work.
	if len(name) > maxAddress {
		return "", ErrNotAddress
	}

	name, err := names.ToASCII(strings.TrimSuffix(name, "."))
	if err != nil || name == "" || len(name) > maxHost || net.ParseIP(name) != nil {
		return "", ErrNotAddress
	}

	last := name[strings.LastIndexByte(name, '.')+1:]
	// A last label that is a number makes some resolvers read the whole name
	// as an address ("127.1", "0x7f.1").
	if last == name || last[0] >= '0' && last[0] <= '9' {
		return "", ErrNotAddress
	}

	// The list answers for any ending, so ask it whether it knows this one.
	// "onion" and "arpa" are on it and hold no websites we could reach.
	if _, icann := publicsuffix.PublicSuffix(last); !icann || last == "onion" || last == "arpa" {
		return "", ErrNotAddress
	}

	if _, err := publicsuffix.EffectiveTLDPlusOne(name); err != nil {
		return "", ErrNotAddress
	}

	return name, nil
}

// Key is the one name under which a website is kept: "www.x.ai" and "x.ai"
// are the same site. host is what Host returned. "www." stays where nothing
// that can be registered would remain ("www.ai"), and under an ending that
// hands out names, where "www." can be anybody's.
func Key(host string) string {
	bare, ok := strings.CutPrefix(host, "www.")
	if !ok || slices.Contains(sharedSuffixes, bare) {
		return host
	}

	if _, err := publicName(bare); err != nil {
		return host
	}

	return bare
}

// WWW is the "www." name of the website kept under host, or "" where that
// name is another website's: "www.vercel.app" is a customer of "vercel.app".
func WWW(host string) string {
	if www := "www." + host; Key(www) == host {
		return www
	}

	return ""
}

// Domain returns the name somebody registered to have host, and, where it
// sits under a domain that hands out subdomains to anyone ("vercel.app"),
// that domain; shared is empty otherwise.
func Domain(host string) (registered, shared string) {
	for _, s := range sharedSuffixes {
		if rest, ok := strings.CutSuffix(host, "."+s); ok {
			return rest[strings.LastIndexByte(rest, '.')+1:] + "." + s, s
		}
	}

	registered, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return host, ""
	}

	if suffix, icann := publicsuffix.PublicSuffix(host); !icann && strings.Contains(suffix, ".") {
		shared = suffix
	}

	return registered, shared
}

// under reports whether host is name or a subdomain of it.
func under(host, name string) bool {
	return host == name || strings.HasSuffix(host, "."+name)
}
