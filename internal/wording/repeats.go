package wording

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode/utf8"
)

// SubjectMax is how long a subject can be before a phone cuts it off in a list.
// A name in it can be long, so it is a little more than the 45 we aim for.
const SubjectMax = 60

var (
	aside   = regexp.MustCompile(`(?s)<div style="display:none[^>]*>(.*?)</div>`)
	heading = regexp.MustCompile(`(?s)<h1[^>]*>(.*?)</h1>`)
	para    = regexp.MustCompile(`(?s)</h1>\s*<p[^>]*>(.*?)</p>`)
	tags    = regexp.MustCompile(`<[^>]*>`)
)

// Repeats lists what an email's first lines get wrong: a long subject, no line
// for the inbox after it, or the same words twice among the subject, that line,
// the heading and the first paragraph. The tests of every email call it.
func Repeats(subject, page string) []string {
	var faults []string

	if n := utf8.RuneCountInString(subject); n > SubjectMax {
		faults = append(faults, fmt.Sprintf("the subject has %d characters: %q", n, subject))
	}

	said := map[string]string{bare(subject): "the subject"}

	for _, p := range []struct {
		name string
		in   *regexp.Regexp
	}{{"the inbox line", aside}, {"the heading", heading}, {"the first paragraph", para}} {
		m := p.in.FindStringSubmatch(page)
		if m == nil {
			if p.in == aside {
				faults = append(faults, "an inbox has nothing to show after the subject")
			}

			continue
		}

		words := bare(m[1])
		// An inbox shows the first line of some emails, which is no repetition
		// for somebody who has opened it.
		if was, ok := said[words]; ok && !(p.in == para && was == "the inbox line" && words != bare(subject)) {
			faults = append(faults, p.name+" repeats "+was+": "+words)
		} else {
			said[words] = p.name
		}
	}

	return faults
}

// bare is a line without its tags, its last full stop and its case.
func bare(s string) string {
	s = html.UnescapeString(tags.ReplaceAllString(s, " "))
	s = strings.NewReplacer("\u200b", "", "\u00a0", " ").Replace(s)

	return strings.ToLower(strings.TrimRight(strings.Join(strings.Fields(s), " "), "."))
}
