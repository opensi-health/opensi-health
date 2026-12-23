package cause

import (
	"regexp"
	"strings"
)

// What takes a cause back, sentence by sentence. A company that corrects
// itself is read for what was wrong: the cause, or something else, such as a
// time, a place, a list or a state. Unsure means that the cause stays.

const (
	report = `(?:update|statement|post|assessment|report|message|diagnosis|information|communication)s?`
	former = `(?:earlier|previous|initial|first|last|prior|original)`
	wrong  = `(?:incorrect|wrong|inaccurate|mistaken|erroneous|a mistake|an error|in error)`
	badly  = `(?:incorrectly|wrongly|mistakenly|erroneously|inaccurately)`
	fault  = `(?:changes?|releases?|deploy\w*|updates?|\w*config\w*|migration|bug|code|errors?|mistake|fault|failure|roll-?out|problem|issue|something)`
	// Words that may stand before the sentence proper.
	lead = `(?:(?:update|edit|correction)[:,] |sorry[,.]? (?:but )?|(?:we|our) (?:sincerely )?apolog\w+(?: for [^,:]*)?[,:]? (?:but )?|apologies[,.]? (?:but )?|unfortunately,? |actually,? |in fact,? |please note(?: that)? |(?:we (?:need|want|have|would like) )?to correct [^:]*: )*`
)

var (
	// "Actually, the problem was on our side."
	ours = regexp.MustCompile(`(?i)^(?:update: |edit: |correction: )?(?:actually,? |in fact,? )?(?:we (?:now |have since )?(?:know|see|found) (?:that )?)?(?:it|this|that|the (?:actual |real |root )?(?:cause|problem|issue|fault|error|outage)) (?:was|is|came|comes|turned out to be) (?:caused by |due to |from |on |in |with )?(?:our (?:own|side|end)|ours)\b`)

	// "Our earlier update was incorrect …": what stands between and after says
	// what was wrong with it.
	wasWrong = regexp.MustCompile(`(?i)^` + lead + `(?:(?:(?:our|the|that|this) )?(?:` + former + ` )?` + report + `|this|that|it|we)\b(.*?) (?:was|were|is|are)(?: (?:sent|posted|published|made|in fact|completely|simply))* ` + wrong + `\b(.*)$`)
	// "Our earlier update incorrectly named AWS", "… listed the wrong region",
	// "We wrongly blamed AWS."
	saidWrong = regexp.MustCompile(`(?i)^` + lead + `(?:(?:(?:our|the|that|this) )?(?:` + former + ` )?` + report + `|we(?: have)?)\b.*?\b(?:` + badly + ` |(?:had|has|gave|named|listed|contained|included|stated|showed) .*\b(?:wrong|incorrect|inaccurate) )(.*)$`)
	disregard = regexp.MustCompile(`(?i)^` + lead + `(?:please )?(?:disregard|ignore) (?:our|the|that|this) (?:` + former + ` )?` + report + `\b(.*)$`)
	mistakeIn = regexp.MustCompile(`(?i)^` + lead + `(?:we made|there was) (?:a mistake|an error) in (?:our|the) (?:` + former + ` )?` + report + `\b(.*)$`)
	noLonger  = regexp.MustCompile(`(?i)^` + lead + `we no longer (?:believe|think|suspect)\b(.*)$`)
	corrected = regexp.MustCompile(`(?i)^(?:update: |edit: |sorry,? |apologies,? )?correction\b[:,]?(.*)$`)

	// When the earlier update was sent is no part of what was wrong with it.
	sentAt = regexp.MustCompile(`(?i)\b(` + report + `) (?:(?:posted |sent |published |made )?(?:at|from|on|of) )?(?:\d|earlier today|today|yesterday|this (?:morning|afternoon|evening)|(?:mon|tues|wednes|thurs|fri|satur|sun)day|(?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]* \d).{0,40}? (was|were|is|had|incorrectly|wrongly)\b`)
	// What was wrong: "about the start time", "for customers in the EU".
	of = regexp.MustCompile(`(?i)^ (?:about|regarding|concerning|on|for|in|to|as to|with)\b`)
	// Or what is right: "was wrong: the affected products are …".
	rather = regexp.MustCompile(`^(?:\s*[:;–—(-]|, )`)
	then   = regexp.MustCompile(`(?i)^[,;]? (?:and|but|so|we|as|please|it|this|that|there)\b`)

	aboutCause = regexp.MustCompile(`(?i)\b(?:caused|causes?|blam\w*|attribut\w*|at fault|responsible|culprit|(?:upstream|cloud|hosting|third[- ]party|infrastructure|service|external|a|our|the) provider|upstream|traced)\b`)
	causeCode  = regexp.MustCompile(`(?i)\bcause code`)
	blames     = regexp.MustCompile(`(?i)\b(?:blam\w*|attribut\w*)\b`)
	elsewhere  = regexp.MustCompile(`(?i)\b(?:start(?:s|ed|ing)?|began|begun|end(?:ed)?|times?|timestamps?|dates?|utc|regions?|titles?|links?|typos?|duration|number|count|percentage|affects?|affected|impacts?|impacted|(?:is|are) down|listed|products?|channel)\b|\b\d{1,2}:\d{2}\b`)
	aState     = regexp.MustCompile(`(?i)\b(?:resol\w*|recover\w*|restor\w*|operational|healthy|unaffected|available|fixed|eta|severity|scope)\b`)

	// The cause is said to be the writer's own.
	causedBy = `(?:\bcause\b[^,;:]{0,40}? (?:was|is|as|to be|to)|\bcause:|\bcaused by|\bdue to|\bbecause of|\bresult of|\bcame from|\bstemmed from|\btraced to)`
	ownFault = regexp.MustCompile(`(?i)` + causedBy + ` (?:(?:[\w-]+ ){0,4}(?:our own (?:deploy\w*|release|change|config\w*|code|error|mistake|system\w*|infrastructure|network|database)|` +
		`(?:changes?|releases?|deploy\w*|updates?|config\w*|migration|bug|code)(?: that| which)? we (?:deployed|released|made|introduced))|` +
		`(?:(?:an?|the|one|of|some|change|faulty|error|issue|problem|bug|in|on|to|by|with|from) ){0,4}our own|` +
		`(?:an? |the )?internal (?:[\w-]+ ){0,3}(?:` + fault + `|process|tool\w*|components?|systems?)|` +
		`[^,;:]*\b(?:in|by|with|from) our (?:latest|most recent|recent|last|new|newest) (?:release|deploy\w*|update|version|change))\b|` +
		`\bthis was an internal (?:[\w-]+ ){0,3}` + fault + `\b|` +
		`\b` + fault + ` on our (?:side|end) (?:as|is|was) the (?:root )?cause\b`)
	// Any fault "on our side", unless what stands between is somebody else's.
	onOurSide = regexp.MustCompile(`(?i)` + causedBy + ` ([^,;:]*?) on our (?:side|end)\b`)
	theirs    = regexp.MustCompile(`(?i)\b(?:outage|incident|disruption|degradation|affect\w*|impact\w*|provider|upstream|vendor|partner|third[- ]party|at|from)\b`)
	// "… and not related to any third-party software".
	notThem = regexp.MustCompile(`(?i),? (?:and |but )?(?:was |is )?not (?:related to|caused by|due to|an?) [^,;]*\b(?:third[- ]party|providers?|vendors?)\b[^,;]*?(?: and instead\b|[,;.]|$)`)
	another = regexp.MustCompile(`(?i)\btheir `)
	notOurs = regexp.MustCompile(`(?i)\b(?:not|no longer|never|nothing)\b|n['’]t\b`)

	// Things got better by what we did: no word of what broke them.
	eased = regexp.MustCompile(`(?i)\b(?:drop\w*|recover\w*|improv\w*|reduc\w*|decreas\w*|declin\w*|fell|fallen|fewer|subsid\w*|lower|normal|resolved|restored|cleared|mitigated|stable|stabili\w*|better|eased|(?:flowing|succeeding|work\w*|available|up) again|(?:success|availability|throughput)\b[^,;]* up)\b([^,;]*?)\b(?:due to|because of|result of|thanks to)\b(.*)`)
	itWas = regexp.MustCompile(`(?i)\b(?:was|were|is)\b`)
	bad   = regexp.MustCompile(`(?i)\b(?:faulty|bad|broken|bugs?|errors?|faults?|mistakes?|mis\w+|incorrect|expired)\b`)
	fixed = regexp.MustCompile(`(?i)\bfix\w*\b`)
	// Nor does a step taken against the trouble.
	against = regexp.MustCompile(`(?i)\bto (?:fail over|failover|re-?route|mitigate|work around|reduce|move|shift|protect|limit)\b`)
)

// TakesBack is the first sentence of a text that takes an earlier cause back
// without another being named: it calls what was said of the cause wrong, or
// says that the cause was the writer's own. "" when none does. named is the
// provider that was named; "" stands for any.
func (m *Matcher) TakesBack(text, named string) string {
	for _, s := range Sentences(text) {
		if m.corrects(s, named) || m.ownsUp(s, named) {
			return s
		}
	}

	return ""
}

func (m *Matcher) takenBack(after []string, named string) bool {
	return len(after) > 0 && (retracted.MatchString(after[0]) || m.TakesBack(strings.Join(after, " "), named) != "")
}

// names reports whether the words name the provider.
func (m *Matcher) names(s, slug string) bool {
	if !m.hasNames {
		return false
	}

	for _, x := range m.named.FindAllStringSubmatch(s, -1) {
		name := x[m.named.SubexpIndex("name")]
		if got := m.slugs[strings.ToLower(name)]; name != strings.ToLower(name) && (slug == "" || got == slug) {
			return true
		}
	}

	return false
}

// withoutNot is a sentence without the words that say it was not the provider:
// "a change on our side, not AWS", and whether it had them.
func (m *Matcher) withoutNot(s, slug string) (string, bool) {
	if !m.hasNames {
		return s, false
	}

	for _, x := range m.notName.FindAllStringSubmatchIndex(s, -1) {
		n := m.notName.SubexpIndex("name")
		if got := m.slugs[strings.ToLower(s[x[2*n]:x[2*n+1]])]; slug == "" || got == slug {
			return s[:x[0]] + s[x[1]:], true
		}
	}

	return s, false
}

// ownsUp reports whether a sentence says that the cause was the writer's own.
// One that names a provider too, or speaks of "their" change, is not clear
// enough.
func (m *Matcher) ownsUp(s, named string) bool {
	s, _ = m.withoutNot(s, named)
	s = notThem.ReplaceAllString(s, ",")

	if ours.MatchString(s) {
		return true
	}

	x := onOurSide.FindStringSubmatch(s)
	if !ownFault.MatchString(strings.ReplaceAll(s, " and our own ", " and, our own ")) && (x == nil || theirs.MatchString(x[1])) {
		return false
	}

	return !m.names(s, "") && !another.MatchString(s) && !improved(s) && !notOurs.MatchString(s) && !hedged.MatchString(s) && !unsettled.MatchString(s)
}

// improved reports whether what a sentence explains is that things got better,
// or what was done against the trouble.
func improved(s string) bool {
	x := eased.FindStringSubmatch(s)

	return against.MatchString(s) || x != nil && !itWas.MatchString(x[1]) && (!bad.MatchString(x[2]) || fixed.MatchString(x[2]))
}

// corrects reports whether a sentence calls an earlier word on the cause wrong.
func (m *Matcher) corrects(s, named string) bool {
	s = sentAt.ReplaceAllString(strings.TrimSpace(s), "$1 $2")

	// the cause, or the provider named as one: not that it is well again.
	cause := func(what string) bool {
		what = causeCode.ReplaceAllString(what, "")

		return aboutCause.MatchString(what) || m.names(what, named) && !aState.MatchString(what)
	}
	// What follows "was wrong", or the update that was.
	tail := func(what string) bool {
		what = strings.TrimRight(what, " .!")

		switch {
		case of.MatchString(what):
			return cause(what)
		case then.MatchString(what):
			return true
		case rather.MatchString(what):
			return cause(what) || m.names(what, named) || !elsewhere.MatchString(what) && !aState.MatchString(what)
		}

		return what == ""
	}

	if x := wasWrong.FindStringSubmatch(s); x != nil {
		if between := strings.TrimSpace(x[1]); between != "" {
			return cause(between)
		}

		return tail(x[2])
	}

	if x := saidWrong.FindStringSubmatch(s); x != nil {
		return blames.MatchString(x[1]) || cause(x[1])
	}

	for _, p := range []*regexp.Regexp{disregard, mistakeIn} {
		if x := p.FindStringSubmatch(s); x != nil {
			return tail(x[1])
		}
	}

	if x := noLonger.FindStringSubmatch(s); x != nil {
		return cause(x[1])
	}

	if x := corrected.FindStringSubmatch(s); x != nil {
		what, not := m.withoutNot(x[1], named)

		return not || aboutCause.MatchString(causeCode.ReplaceAllString(what, "")) && !m.names(what, named) && !elsewhere.MatchString(what)
	}

	return false
}
