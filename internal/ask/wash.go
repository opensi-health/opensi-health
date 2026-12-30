package ask

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// What goes in is cleaned here.

// secrets are what looks like a key: the marks big providers put on theirs,
// a value that is named as one, and a long run of letters and digits mixed.
var secrets = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\b(?:sk|pk|rk|whsec|zop|osk|opensi|xox[abeprs]|glpat|hf|r8|pplx|gsk|xai|nvapi|dop_v1|shpat|npm|pypi|key|token|secret)[-_][\w-]{10,}`),
	regexp.MustCompile(`\bAIza[\w-]{20,}|\b(?:AKIA|ASIA)[A-Z0-9]{12,}|\bgh[pousr]_\w{16,}|\bgithub_pat_\w{16,}|\bya29\.[\w.-]{16,}`),
	regexp.MustCompile(`\beyJ[\w-]{8,}\.[\w-]{8,}(?:\.[\w-]*)?`),
	regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[\w.~+/-]{12,}=*`),
	regexp.MustCompile(`https?://[^\s/@:]+:[^\s/@]+@`),
	regexp.MustCompile(`https?://hooks\.slack\.com/\S+|https?://(?:\w+\.)?discord(?:app)?\.com/api/webhooks/\S+`),
}

var (
	namedSecret = regexp.MustCompile(`(?i)\b((?:api[ _-]?key|x-api-key|secret|token|password|passwd|pwd|authorization)["']?\s*(?:[:=]|\bis\b)\s*["']?)([^\s"',;]{6,})`)
	longRun     = regexp.MustCompile(`[A-Za-z0-9_\-+/]{28,}={0,2}`)
	anEmail     = regexp.MustCompile(`[\w.+-]+@[\w-]+(?:\.[\w-]+)+`)
	cardLike    = regexp.MustCompile(`\b(?:\d[ -]?){13,19}\b`)
)

const (
	keyGone   = "[key removed]"
	emailGone = "[email removed]"
	digitGone = "[number removed]"
)

// wash takes out of a question what nobody else should get.
func wash(q string) string {
	q = strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\t':
			return r
		case r == utf8.RuneError, unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Co, r):
			return -1
		}

		return r
	}, strings.ToValidUTF8(q, ""))

	for _, re := range secrets {
		q = re.ReplaceAllString(q, keyGone)
	}

	q = namedSecret.ReplaceAllStringFunc(q, func(m string) string {
		p := namedSecret.FindStringSubmatch(m)
		// "invalid api key: required" holds no key.
		if !strings.ContainsAny(p[2], "0123456789") || strings.HasPrefix(p[2], "[key") {
			return m
		}

		return p[1] + keyGone
	})

	q = longRun.ReplaceAllStringFunc(q, func(m string) string {
		if mixed(m) {
			return keyGone
		}

		return m
	})

	q = anEmail.ReplaceAllString(q, emailGone)
	q = cardLike.ReplaceAllString(q, digitGone)

	return strings.TrimSpace(q)
}

// mixed: letters and digits through each other, as a key has them and a path or
// a name has not.
func mixed(s string) bool {
	turns, digits := 0, 0
	was := false

	for i, r := range s {
		is := unicode.IsDigit(r)
		if is {
			digits++
		}

		if i > 0 && is != was {
			turns++
		}

		was = is
	}

	return digits >= 4 && turns >= 5
}
