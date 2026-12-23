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
	wrong  = `(?:incorrect|wrong|inaccurate|mistaken|erroneous|a mistake|an error|in error|by mistake|not (?:accurate|correct|right))`
	badly  = `(?:incorrectly|wrongly|mistakenly|erroneously|inaccurately)`
	fault  = `(?:changes?|releases?|deploy\w*|updates?|\w*config\w*|migration|bug|code|errors?|mistake|fault|failure|roll-?out|problem|issue|something)`
	// Words that may stand before the sentence proper.
	lead = `(?:(?:update|edit|correction)[:,] |sorry[,.]? (?:but )?|(?:we|our) (?:sincerely )?apolog\w+(?: for [^,:]*)?[,:]? (?:but )?|apologies[,.]? (?:but )?|unfortunately,? |actually,? |in fact,? |please note(?: that)? |contrary to (?:our|the) [^,]*, |(?:after|upon|on|following) (?:further|additional|more) (?:investigation|review|analysis),? |(?:further|additional) (?:investigation|analysis) (?:has )?(?:showed|shows|shown|found|revealed|confirmed) (?:that )?|we (?:have )?(?:now |since )?(?:determined|confirmed|found|established|learned) (?:that )?|(?:we (?:need|want|have|would like) )?to correct [^:]*: )*`
)

var (
	// "Actually, the problem was on our side."
	ours = regexp.MustCompile(`(?i)^` + lead + `(?:we (?:now |have since )?(?:know|see|found) (?:that )?)?(?:it|this|that|the (?:actual |real |root )?(?:cause|problem|issue|fault|error|outage|incident)) (?:was|is|came|comes|turned out to be|originated) (?:caused by |due to |from |on |in |with |an? (?:issue|problem|error|fault) (?:on|in|with) )?(?:our (?:own|side|end|fault|mistake)|ours)\b`)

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
	// "The information in our previous update": the update itself.
	partOf = regexp.MustCompile(`(?i)^(` + lead + `)(?:the )?(?:information|details?|contents?|(?:root )?cause|(?:[\w-]+ ){0,3}attribution|what we (?:said|wrote|reported|shared|posted))(?: (?:we )?(?:given|shared|provided|posted|published|contained|stated|included|reported|gave|said))?(?: (?:in|of|with) (?:our|the) (?:` + former + ` )?` + report + `| earlier| previously)\b`)
	// "The incident was wrongly attributed to AWS", "the AWS attribution in our
	// last update was a mistake".
	passive = regexp.MustCompile(`(?i)^` + lead + `(?:the |this |that |it )?(.*?)\b(?:was|were|is|has been|have been) (?:` + badly + `) (?:attributed|identified|reported|blamed|named|given|listed) ?(.*)$`)
	vague   = regexp.MustCompile(`(?i)^(?:information|details|data)[.!]*$`)
	// The trouble goes on: the update was wrong to say that it was over.
	goesOn  = regexp.MustCompile(`(?i)\b(?:still|ongoing|only|not (?:yet |been |fully )*(?:resolved|fixed|over|recovered|restored))\b|\d ?%`)
	planned = regexp.MustCompile(`(?i)\b(?:we will|we['’]ll|next update)\b`)
	// What was wrong: "about the start time", "for customers in the EU".
	of = regexp.MustCompile(`(?i)^ (?:about|regarding|concerning|on|for|in|to|as to|with)\b`)
	// Or what is right: "was wrong: the affected products are …".
	rather = regexp.MustCompile(`^(?:\s*[:;–—(-]|, )`)
	then   = regexp.MustCompile(`(?i)^[,;]? (?:and|but|so|we|as|please|it|this|that|there)\b`)

	aboutCause = regexp.MustCompile(`(?i)\b(?:caused|causes?|blam\w*|attribut\w*|at fault|responsible|culprit|(?:upstream|cloud|hosting|third[- ]party|infrastructure|service|external|a|our|the) provider|upstream|traced)\b`)
	causeCode  = regexp.MustCompile(`(?i)\bcause code|\bcaused by (?:this|the) (?:outage|incident)\b`)
	blames     = regexp.MustCompile(`(?i)\b(?:blam\w*|attribut\w*)\b`)
	elsewhere  = regexp.MustCompile(`(?i)\b(?:start(?:s|ed|ing)?|began|begun|end(?:ed)?|times?|timestamps?|dates?|utc|regions?|titles?|links?|typos?|duration|number|count|percentage|affects?|affected|impacts?|impacted|(?:is|are) down|listed|products?|channel)\b|\b\d{1,2}:\d{2}\b`)
	aState     = regexp.MustCompile(`(?i)\b(?:resol\w*|recover\w*|restor\w*|operational|healthy|unaffected|available|fixed|eta|severity|scope)\b`)

	// The cause is said to be the writer's own.
	causedBy = `(?:\bcause\b[^,;:]{0,40}? (?:was|is|as|to be|to)|\bcause:|\bcaused by|\bdue to|\bbecause of|\bresult of|\bcame from|\bstemmed from|\boriginated (?:in|from|with|on)|\bturned out to be|\btraced (?:[\w-]+ ){0,3}to)`
	ownFault = regexp.MustCompile(`(?i)` + causedBy + ` (?:(?:[\w-]+ ){0,4}(?:our own (?:deploy\w*|release|change|config\w*|code|error|mistake|system\w*|infrastructure|network|database)|` +
		`(?:changes?|releases?|deploy\w*|updates?|config\w*|migration|bug|code)(?: that| which)? we (?:deployed|released|made|introduced))|` +
		`(?:(?:an?|the|one|of|some|change|faulty|bad|error|issue|problem|bug|leak|memory|failure|\w*config\w*|in|on|to|by|with|from) ){0,4}our own|` +
		`[^,;:]*\b(?:in|by|with|from) our (?:latest|most recent|recent|last|new|newest) (?:release|deploy\w*|version|change))\b|` +
		`\b` + fault + ` on our (?:side|end) (?:as|is|was) the (?:root )?cause\b`)
	// Any fault "on our side", unless what stands between is somebody else's.
	onOurSide = regexp.MustCompile(`(?i)` + causedBy + ` ([^,;:]*?) on our (?:side|end)\b`)
	theirs    = regexp.MustCompile(`(?i)\b(?:outage|incident|disruption|degradation|affect\w*|impact\w*|provider|upstream|vendor|partner|third[- ]party|at|from)\b`)
	// "… and not related to any third-party software".
	notThem  = regexp.MustCompile(`(?i),? (?:and |but )?(?:was |is )?not (?:related to|caused by|due to|by|from|with|our|an?) [^,;]*\b(?:third[- ]party|providers?|vendors?)\b[^,;]*?(?: and instead\b|[,;.]|$)`)
	contrary = regexp.MustCompile(`(?i)^contrary to (?:our|the) [^,]*, `)
	// Parts of a sentence that stand on their own.
	clauses = regexp.MustCompile(`; |: |,? but |, and |, and, `)
	// What is left of the trouble, or is no part of it.
	left = regexp.MustCompile(`(?i)\b(?:retr(?:y|ies|ied|ying)|slow\w*|took longer|for longer|late|status page|billing|paging|alerting|notifications?|still|remain(?:s|ed|ing)?|residual|persist\w*|recovery|backlog|late notice|emails?|in this update|rate limits)\b`)
	// Somebody else speaks, or is spoken of: "our" may then be theirs.
	others = regexp.MustCompile(`(?i)\b(?:they|their|theirs|them|provider\w*|vendor\w*|upstream|partner\w*|supplier\w*|carrier\w*|third[- ]part(?:y|ies)|hosting|our host|according to)\b`)
	// "Their" that is the customers' own says nothing of anybody else.
	readers = regexp.MustCompile(`(?i)\b((?:customers|users)\b[^,;:]{0,40}?) (?:their|they|them)\b`)
	// The cause is shared, or is one of several.
	shared = regexp.MustCompile(`(?i)\b(?:also|partly|partially|in part|as well|not (?:only|just|solely|entirely|alone)|contribut\w*|combin\w*|exacerbat\w*|amplif\w*|separate\w*|additional\w* (?:errors|issue|problem))\b`)
	// A denial that goes only so far: "not AWS alone", "not in eu-west-1".
	limited = regexp.MustCompile(`(?i)\b(?:alone|only|solely|just|entirely|exclusively|wholly|also|partly|partially|in part|as well|contribut\w*|regions?|yesterday|last (?:week|month|night)|at the time|until|(?:us|eu|ap|ca|sa|me|af)-[a-z]+-\d)\b`)
	// What may follow words that clear a provider. Anything else may narrow
	// them: "AWS S3", "in Europe", "for the delay".
	whole = regexp.MustCompile(`(?i)^(?: (?:(?:an?|any) )?(?:outage|incident|problem|issue)s?(?: on their (?:side|end))?)?(?: (?:at all|throughout|here|normally|(?:in|of|for|with) (?:this|the) (?:incident|outage|issue|problem|event|disruption)))?(?:\s*(?:$|[.!,;:)—–]| - )| (?:and|but)\b)`)
	// A belief the writer no longer holds.
	heldOnce = regexp.MustCompile(`(?i)\b(?:initially|originally|at first|earlier|previously|thought|believed|suspected|assumed|blamed|attributed|pointed)\b`)
	theCause = regexp.MustCompile(`(?i)\b(?:root|actual|real) cause\b`)
	// A company that is well again says nothing of what the cause was.
	since = regexp.MustCompile(`(?i)\b(?:again|now|back|longer)\b`)
	// The writer's own, said with no word of whose side: only in a correction.
	inside  = regexp.MustCompile(`(?i)\binternal (?:[\w-]+ ){0,3}(?:` + fault + `)\b`)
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
	list := Sentences(text)

	for i, s := range list {
		next := ""
		if i+1 < len(list) {
			next = list[i+1]
		}

		if m.corrects(s, next, named) || m.ownsUp(s, named) || m.acquits(s, named) {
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
			// "not AWS EC2", or AWS named again: a product is ruled out,
			// not the company.
			if rest := s[:x[0]] + s[x[1]:]; !longer.MatchString(s[x[1]:]) && !m.names(rest, slug) {
				return rest, true
			}
		}
	}

	return s, false
}

// isBlame reports whether the words are no more than the provider, or trouble
// of its, named: "named AWS", "that this was an AWS outage".
func (m *Matcher) isBlame(what, slug string) bool {
	return m.hasNames && m.one(m.blame, what, slug)
}

// clears reports whether the words say that nothing was wrong with the
// provider, or that it was not the cause.
func (m *Matcher) clears(what, slug string) bool {
	return m.wholly(what, slug, m.cleared, m.well)
}

// acquits is the same said outright, where it cannot mean a recovery.
func (m *Matcher) acquits(s, slug string) bool {
	return m.wholly(s, slug, m.cleared) && !hedged.MatchString(s) && !unsettled.MatchString(s)
}

// wholly reports whether the words clear the provider with no limit: not of
// one product, place or time, and with no other word of it beside them.
func (m *Matcher) wholly(s, slug string, patterns ...*regexp.Regexp) bool {
	if !m.hasNames || limited.MatchString(s) {
		return false
	}

	found, rest := false, s

	for _, p := range patterns {
		for _, x := range p.FindAllStringSubmatchIndex(s, -1) {
			for i, n := range p.SubexpNames() {
				if n != "name" || x[2*i] < 0 || slug != "" && m.slugs[strings.ToLower(s[x[2*i]:x[2*i+1]])] != slug {
					continue
				}

				if !whole.MatchString(s[x[1]:]) {
					return false
				}

				found, rest = true, strings.Replace(rest, s[x[0]:x[1]], "", 1)
			}
		}
	}

	return found && !m.names(rest, slug)
}

func (m *Matcher) one(p *regexp.Regexp, s, slug string) bool {
	for _, x := range p.FindAllStringSubmatch(s, -1) {
		for i, n := range p.SubexpNames() {
			if n == "name" && x[i] != "" && (slug == "" || m.slugs[strings.ToLower(x[i])] == slug) {
				return true
			}
		}
	}

	return false
}

// ownsUp reports whether a sentence says that the cause was the writer's own.
// It is not clear enough where somebody else speaks or is spoken of, where the
// provider is named and neither cleared nor a belief given up, where the cause
// is shared, or where what is explained is what is left of the trouble.
func (m *Matcher) ownsUp(s, named string) bool {
	well := m.clears(s, named)
	said := strings.TrimSpace(notThem.ReplaceAllString(contrary.ReplaceAllString(s, ""), ","))

	if !limited.MatchString(said) {
		said, _ = m.withoutNot(said, named)
	}

	if shared.MatchString(said) || !well && others.MatchString(readers.ReplaceAllString(said, "$1")) {
		return false
	}

	parts := clauses.Split(said, -1)

	for _, c := range append(parts, said) {
		c = strings.TrimSpace(c)
		x := onOurSide.FindStringSubmatch(c)

		if !ours.MatchString(c) && !ownFault.MatchString(strings.ReplaceAll(c, " and our own ", " and, our own ")) && (x == nil || theirs.MatchString(x[1])) {
			continue
		}

		if (well || m.givenUp(parts, c, named)) && !left.MatchString(c) && !improved(c) &&
			(well || !notOurs.MatchString(c)) && !hedged.MatchString(c) && !unsettled.MatchString(c) {
			return true
		}
	}

	return false
}

// givenUp reports whether each part of a sentence that names the provider,
// other than the one that owns the fault, is a belief since given up: "We
// first blamed AWS". "The root cause was …" says as much.
func (m *Matcher) givenUp(parts []string, own, named string) bool {
	if m.names(own, "") {
		return false
	}

	for _, p := range parts {
		if m.names(p, named) && !heldOnce.MatchString(p) && !theCause.MatchString(own) {
			return false
		}
	}

	return true
}

// improved reports whether what a sentence explains is that things got better,
// or what was done against the trouble.
func improved(s string) bool {
	x := eased.FindStringSubmatch(s)

	return against.MatchString(s) || x != nil && !itWas.MatchString(x[1]) && (!bad.MatchString(x[2]) || fixed.MatchString(x[2]))
}

// corrects reports whether a sentence calls an earlier word on the cause
// wrong. next is the sentence after it, which may say what is right.
func (m *Matcher) corrects(s, next, named string) bool {
	s = sentAt.ReplaceAllString(strings.TrimSpace(s), "$1 $2")

	s = partOf.ReplaceAllString(s, "${1}our earlier update")

	// the cause, or the provider named as one: not that it is well again, or
	// where, or when.
	cause := func(what string) bool {
		what = causeCode.ReplaceAllString(strings.TrimRight(what, " .!"), "")

		return aboutCause.MatchString(what) || m.isBlame(what, named)
	}
	// What follows "was wrong", or the update that was.
	tail := func(what string) bool {
		what = strings.TrimRight(what, " .!")

		switch {
		case what == "" && next != "" && (m.names(next, named) && !m.clears(next, named) || goesOn.MatchString(next)):
			return false
		case what == "":
			return next == "" || planned.MatchString(next) || !elsewhere.MatchString(next)
		case of.MatchString(what):
			return cause(what)
		case m.clears(what, named), !m.names(what, named) && aboutCause.MatchString(what):
			return true
		case m.names(what, named), goesOn.MatchString(what):
			return false
		case then.MatchString(what):
			return true
		}

		return rather.MatchString(what) && !elsewhere.MatchString(what) && !aState.MatchString(what)
	}

	if x := passive.FindStringSubmatch(s); x != nil {
		return cause(x[1]) || cause(x[2])
	}

	if x := wasWrong.FindStringSubmatch(s); x != nil {
		if between := strings.TrimSpace(x[1]); between != "" {
			return cause(between)
		}

		return tail(x[2])
	}

	if x := saidWrong.FindStringSubmatch(s); x != nil {
		return blames.MatchString(x[0]) || cause(x[1]) || vague.MatchString(x[1])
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
		if limited.MatchString(x[1]) {
			return false
		}

		if m.clears(x[1], named) && !since.MatchString(x[1]) {
			return true
		}

		// What somebody else found of themselves corrects nothing here.
		if others.MatchString(what) && !notOurs.MatchString(x[1]) {
			return false
		}

		if inside.MatchString(what) && !m.names(what, named) {
			return true
		}

		return not || aboutCause.MatchString(causeCode.ReplaceAllString(what, "")) && !m.names(what, named) && !elsewhere.MatchString(what)
	}

	return false
}
