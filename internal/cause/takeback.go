package cause

import (
	"regexp"
	"strings"
)

// A few whole sentences that the wider rules read wrongly. Each is matched
// from its first word to its last: any other wording is left to those rules.

// opening is what may stand before such a sentence.
const opening = `^(?:(?:update|edit|correction): |sorry, |we want to correct our (?:earlier|previous) statement: |` +
	`we apologi[sz]e for our (?:earlier|previous) (?:message|update); |upon further (?:review|investigation), )?`

// withdrawals are the sentences that take back that a company, given by the
// pattern name, was the cause. They deny that company and no other.
func withdrawals(name string) []*regexp.Regexp {
	const (
		wrongly = `(?:wrongly|incorrectly|mistakenly)`
		ill     = `(?:incident|outage|issue|problem)`
		ours    = `(?:our|the) (?:earlier|previous|initial|first|last)`
		word    = `(?:[\w-]+ )`
	)

	var out []*regexp.Regexp

	for _, form := range []string{
		name + ` was not (?:at fault|responsible|involved|to blame)(?: (?:for|in) this ` + ill + `)?`,
		`this (?:is|was) not (?:a problem|an issue) with ` + name,
		`we no longer (?:believe|think) (?:that )?this is an? ` + name + ` ` + ill,
		`we no longer (?:believe|think) (?:that )?` + name + ` is (?:responsible|the cause|to blame)`,
		`we no longer suspect ` + name,
		`(?:the|this) ` + ill + ` was ` + wrongly + ` attributed to ` + name,
		name + ` was ` + wrongly + ` (?:blamed|(?:identified|named) as the cause)`,
		`we (?:have )?` + wrongly + ` (?:named|blamed|identified) ` + name + `(?: as the (?:cause|source)(?: of (?:this|the) ` + ill + `)?)?`,
		`we (?:have )?` + wrongly + ` reported that ` + name + ` was the cause(?: of this ` + ill + `)?`,
		ours + ` (?:update|report|statement|assessment) of an? ` + name + ` ` + ill + ` was (?:incorrect|wrong)`,
		ours + ` (?:update|report|statement|assessment) (?:that )?(?:named|blamed) ` + name + ` was (?:incorrect|wrong)`,
		ours + ` (?:update|report|statement|assessment) attributing (?:this|it) to ` + name + ` was (?:incorrect|wrong)`,
		ours + ` (?:update|report|statement|assessment) that ` + name + ` caused (?:this|the) ` + ill + ` was (?:incorrect|wrong)`,
		ours + ` attribution to ` + name + ` was (?:made in error|incorrect|wrong)`,
		`we retract ` + ours + ` (?:statement|update) that ` + name + ` caused (?:this|the) ` + ill,
		`what we (?:reported|said) earlier about ` + name + ` was (?:incorrect|wrong)`,
		`(?:the )?(?:root )?cause was not ` + name + ` but an? ` + word + `{0,3}on our (?:side|end)`,
		`(?:the )?(?:root cause|cause|outage|incident|issue) was (?:caused by )?an? ` + word + `{0,3}(?:in|on) our ` +
			`(?:own ` + word + `{0,2}[\w-]+|side|end),? (?:and )?not (?:by )?` + name,
	} {
		out = append(out, regexp.MustCompile(`(?i)`+opening+form+`[.!]?$`))
	}

	return append(out, regexp.MustCompile(`(?i)^correction: `+name+` is not (?:affected|the cause)[.!]?$`))
}

var (
	// The writer's own fault, in words that the wider rules take for a denial
	// or do not know.
	admitted = regexp.MustCompile(`(?i)` + opening + `(?:the )?(?:(?:root )?cause was an? (?:[\w-]+ ){0,3}on our (?:side|end), not (?:with )?our provider|` +
		`(?:incident|outage) originated in an? (?:[\w-]+ ){0,3}on our (?:side|end))[.!]?$`)

	// An update called wrong, with no word of what was wrong with it.
	bare = `(?:(?:(?:our|the) (?:earlier|previous|last) (?:update|message)|this|that) (?:was (?:incorrect|wrong)|was posted in error))`
	// Who the trouble is with, and that it goes on.
	supplier = `(?:(?-i:[A-Z][\w.]*)|(?:our|the) (?:cloud |upstream )?provider)`
	goesOn   = `(?:(?:the )?(?:(?-i:[A-Z][\w.]*) )?(?:issue|incident|errors|outage) (?:is|are) (?:still )?(?:ongoing|continuing)|` +
		`(?:the (?:issue|incident|problem) )?has not (?:yet )?been (?:fully )?resolved|` +
		`the (?:upstream |provider's )?fix has not (?:yet )?been (?:fully )?(?:rolled out|deployed)|` +
		supplier + ` (?:has not (?:yet )?(?:fully )?(?:recovered|(?:resolved|fixed) (?:the|this) (?:issue|problem|incident))(?: yet)?|is still (?:down|degraded)))`

	stillGoing = regexp.MustCompile(`(?i)^(?:correction: |` + bare + `[.;:,] )` + goesOn + `[.!]?$`)
	calledOff  = regexp.MustCompile(`(?i)^` + bare + `[.!]?$`)
	thenGoesOn = regexp.MustCompile(`(?i)^` + goesOn + `[.!]?$`)
	// A correction of a time or of a percentage.
	aFigure = regexp.MustCompile(`(?i)^correction: (?:the )?(?:[\w-]+ ){1,6}(?:(?:began|started|ended) at \d{1,2}:\d{2}(?: UTC)?(?:, not \d{1,2}:\d{2}(?: UTC)?)?|` +
		`(?:was|is|peaked at) \d+(?:\.\d+)?%, not \d+(?:\.\d+)?%)[.!]?$`)
	aCause = regexp.MustCompile(`(?i)\b(?:caus\w*|our (?:own )?(?:deploy\w*|change|release|config\w*))\b`)
)

// somethingElse reports whether a sentence, with the one after it, plainly
// corrects something other than the cause: that the trouble was over, or a
// figure.
func somethingElse(s, next string) bool {
	s = strings.TrimSpace(s)

	return stillGoing.MatchString(s) || calledOff.MatchString(s) && thenGoesOn.MatchString(next) ||
		aFigure.MatchString(s) && !aCause.MatchString(s)
}
