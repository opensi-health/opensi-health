package sites

import (
	"strings"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/netguard"
)

// A website that looks like a name people trust is held until somebody has
// looked at it (S9): a page of ours must not be mistaken for another site's.

// longName is the length from which a name is found inside a longer word, or
// one letter away. A shorter one is in too many words by chance.
const longName = 5

// looks compares host names with the names of the catalog.
type looks struct {
	long     []string // found inside a word, or one edit away
	short    []string // only as a whole part between hyphens
	common   []string // everyday words: only as a whole label
	part     []string // those of them that people know as a name: between hyphens too
	ordinary []string
}

// trailing are words at the end of a service's name that are not its name.
var trailing = []string{" api", " ai", " app", " inference"}

func newLooks(c *catalog.Catalog) looks {
	var (
		l      looks
		seen   = map[string]bool{}
		common = map[string]bool{}
		known  = map[string]bool{}
	)

	for _, n := range c.Fits.Common {
		if n = letters(n); n != "" && !common[n] {
			common[n] = true
			l.common = append(l.common, n)
		}
	}

	add := func(name string) {
		name = strings.ToLower(name)

		for _, t := range trailing {
			name = strings.TrimSuffix(name, t)
		}

		n := letters(name)

		switch {
		case len(n) < 2 || seen[n] || common[n]:
			return
		case len(n) >= longName:
			l.long = append(l.long, n)
		default:
			l.short = append(l.short, n)
		}

		seen[n] = true
	}

	for _, s := range c.Services {
		add(s.Name)
		add(s.ShortName())

		for _, n := range s.Also {
			add(n.Name)
		}
	}

	for _, n := range c.Fits.Names {
		add(n)

		if n = letters(n); common[n] && !known[n] {
			known[n] = true
			l.part = append(l.part, n)
		}
	}

	for _, w := range c.Fits.Ordinary {
		l.ordinary = append(l.ordinary, letters(w))
	}

	return l
}

// letters is a name as host names spell it: lower case letters and digits.
func letters(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}

		return -1
	}, strings.ToLower(s))
}

// undone reads the signs that pass for letters as the letters they pass for.
var undone = strings.NewReplacer("0", "o", "1", "l", "3", "e", "5", "s", "rn", "m", "vv", "w")

// like reports whether a host has to be looked at first: it is written in
// punycode, so that its letters may not be the ones they look like, or its
// name is close to one in the catalog. host is in the stored form.
func (l looks) like(host string) bool {
	if strings.HasPrefix(host, "xn--") || strings.Contains(host, ".xn--") {
		return true
	}

	name := withoutSuffix(host)
	whole := letters(host)

	// The ending a platform hands out is nobody's choice of a name: every
	// site under "vercel.app" would read as Vercel.
	if _, shared := netguard.Domain(host); shared != "" {
		whole = letters(name)
	}

	return l.likeLabels(name, whole)
}

// likeUnder is like for the part of a host in front of a domain that is known
// to be what it says.
func (l looks) likeUnder(name string) bool {
	if strings.HasPrefix(name, "xn--") || strings.Contains(name, ".xn--") {
		return true
	}

	return l.likeLabels(name, letters(name))
}

// likeLabels looks at the labels of a name, and at whole, what they spell
// together with the ending.
func (l looks) likeLabels(name, whole string) bool {
	labels := strings.Split(name, ".")

	var parts []string
	for _, label := range labels {
		parts = append(parts, strings.Split(label, "-")...)
	}

	joined := letters(name)

	for _, form := range []func(string) string{func(s string) string { return s }, undone.Replace} {
		for _, label := range labels {
			if in(l.common, form(label)) {
				return true
			}
		}

		for _, part := range parts {
			if in(l.short, form(part)) || in(l.part, form(part)) {
				return true
			}
		}

		for _, word := range append(append(append([]string(nil), labels...), parts...), joined) {
			if l.near(form(letters(word))) {
				return true
			}
		}

		// "open.ai" spells its name across the last dot.
		if w := form(whole); l.holds(w) || in(l.short, w) || in(l.common, w) {
			return true
		}
	}

	return false
}

// spells reports whether a host spells a known name.
func (l looks) spells(host string) bool {
	host = strings.ToLower(bare(host))
	name := withoutSuffix(host)
	whole := letters(host)

	if _, shared := netguard.Domain(host); shared != "" {
		whole = letters(name)
	}

	words := append(strings.FieldsFunc(name, func(r rune) bool { return r == '.' || r == '-' }), strings.Split(name, ".")...)

	for _, form := range []func(string) string{func(s string) string { return s }, undone.Replace} {
		for _, w := range append(words, name) {
			if l.holds(form(letters(w))) {
				return true
			}
		}

		if w := form(whole); l.holds(w) || in(l.short, w) || in(l.common, w) {
			return true
		}
	}

	return false
}

func in(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}

	return false
}

// holds reports whether a word has one of the long names inside it. Ordinary
// words are taken out first.
func (l looks) holds(word string) bool {
	for _, o := range l.ordinary {
		word = strings.ReplaceAll(word, o, "-")
	}

	for _, n := range l.long {
		if strings.Contains(word, n) || strings.Contains(word, undone.Replace(n)) {
			return true
		}
	}

	return false
}

// near is holds, or one edit away from a long name.
func (l looks) near(word string) bool {
	if in(l.ordinary, word) {
		return false
	}

	if l.holds(word) {
		return true
	}

	for _, n := range l.long {
		if oneEdit(word, n) {
			return true
		}
	}

	return false
}

// withoutSuffix is a host without the ending it was registered under:
// "chat.gpt-login" for chat.gpt-login.ai, "x" for x.vercel.app.
func withoutSuffix(host string) string {
	domain, _ := netguard.Domain(host)

	_, suffix, ok := strings.Cut(domain, ".")
	if !ok {
		return host
	}

	return strings.TrimSuffix(host, "."+suffix)
}

// oneEdit reports whether two words are one edit apart: a letter added, left
// out or changed, or two neighbours swapped. Equal words are not.
func oneEdit(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}

	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}

	switch len(b) - len(a) {
	case 0:
		if i == len(a) {
			return false
		}

		return a[i+1:] == b[i+1:] ||
			i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
	case 1:
		return a[i:] == b[i+1:]
	}

	return false
}
