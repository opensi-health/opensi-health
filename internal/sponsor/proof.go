package sponsor

import (
	"slices"
	"strings"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/sites"
)

// OwnerTag is the line that an owner puts in the head of their home page, and
// Holds reports whether a page that was read has it there.
func OwnerTag(value string) string {
	return `<meta name="` + sites.OwnerMeta + `" content="` + value + `">`
}

// Holds is described with OwnerTag.
func (s Site) Holds(value string) bool { return sites.HeadHolds(s.Body, value) }

// openMail are domains at which anybody can have an address. An address there
// says nothing of who runs the domain.
var openMail = []string{
	"gmail.com", "googlemail.com", "outlook.com", "hotmail.com", "live.com", "msn.com", "passport.com", "yahoo.com", "ymail.com", "rocketmail.com", "myyahoo.com", "aol.com", "aim.com",
	"icloud.com", "me.com", "mac.com", "proton.me", "protonmail.com", "protonmail.ch", "pm.me", "tutanota.com", "tutanota.de", "tuta.com", "tuta.io", "tutamail.com", "keemail.me",
	"zoho.com", "zohomail.com", "zohomail.in", "zohomail.eu", "fastmail.com", "fastmail.fm", "sent.com", "hey.com", "duck.com", "mozmail.com", "simplelogin.com", "simplelogin.io",
	"anonaddy.com", "anonaddy.me", "addy.io", "gmx.com", "gmx.net", "gmx.de", "gmx.at", "gmx.ch", "web.de", "freenet.de", "t-online.de", "mail.de", "posteo.de", "posteo.net", "mailbox.org",
	"mail.com", "email.com", "usa.com", "inbox.com", "inbox.lv", "mail.ru", "bk.ru", "list.ru", "inbox.ru", "internet.ru", "yandex.ru", "yandex.com", "ya.ru", "rambler.ru",
	"qq.com", "foxmail.com", "163.com", "126.com", "yeah.net", "sina.com", "sina.cn", "sohu.com", "139.com", "189.cn", "aliyun.com", "tom.com", "naver.com", "daum.net", "hanmail.net", "nate.com",
	"kakao.com", "rediffmail.com", "rediff.com", "indiatimes.com", "laposte.net", "orange.fr", "wanadoo.fr", "free.fr", "sfr.fr", "neuf.fr", "libero.it", "virgilio.it", "tiscali.it", "alice.it", "tin.it",
	"hushmail.com", "runbox.com", "startmail.com", "disroot.org", "riseup.net", "autistici.org", "cock.li", "lavabit.com", "mailfence.com", "countermail.com", "ctemplar.com", "skiff.com",
	"comcast.net", "verizon.net", "att.net", "sbcglobal.net", "bellsouth.net", "cox.net", "charter.net", "earthlink.net", "juno.com", "netzero.net", "optonline.net", "rogers.com", "shaw.ca", "telus.net",
	"btinternet.com", "sky.com", "virginmedia.com", "ntlworld.com", "talktalk.net", "bigpond.com", "optusnet.com.au", "seznam.cz", "centrum.cz", "wp.pl", "o2.pl", "onet.pl", "interia.pl", "abv.bg", "ukr.net",
	"mailinator.com", "guerrillamail.com", "10minutemail.com", "temp-mail.org", "yopmail.com", "trashmail.com", "sharklasers.com", "maildrop.cc", "dispostable.com", "getnada.com", "moakt.com",
	"uol.com.br", "bol.com.br", "terra.com.br", "ig.com.br", "github.io", "users.noreply.github.com", "noreply.github.com", "eu.org", "ieee.org", "acm.org", "alum.mit.edu", "linux.com", "apache.org",
	"debian.org", "gnu.org", "x.com", "facebook.com", "wordpress.com",
}

// roles are the addresses that only those who run a domain have, as the rules for
// certificates name them.
var roles = []string{"admin", "administrator", "webmaster", "hostmaster", "postmaster"}

// RoleAddresses writes them for a sentence, at a domain.
func RoleAddresses(domain string) string {
	return "admin@, administrator@, webmaster@, hostmaster@ or postmaster@" + domain
}

// MailProves reports whether whoever reads mail at an address may speak for a
// website: it is one of the roles, at the very domain that was registered for the
// website, or at a name between the two. An address at a domain that hands out mail or websites
// to anybody proves nothing.
func MailProves(email, host string) bool {
	local, at, ok := strings.Cut(strings.ToLower(email), "@")
	if !ok || !slices.Contains(roles, local) {
		return false
	}

	domain, shared := netguard.Domain(host)
	if shared != "" || slices.Contains(openMail, at) || slices.Contains(openMail, domain) {
		return false
	}

	if _, shared := netguard.Domain(at); shared != "" {
		return false
	}

	within := func(name, of string) bool { return name == of || strings.HasSuffix(name, "."+of) }

	return within(host, at) && within(at, domain)
}

// MailDomain is where an address has to be to prove a website, or "" where none
// can.
func MailDomain(host string) string {
	domain, _ := netguard.Domain(host)
	if !MailProves(roles[0]+"@"+domain, host) {
		return ""
	}

	return domain
}
