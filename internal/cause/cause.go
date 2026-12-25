// Package cause reads a vendor's own words about its own trouble and says
// whether they name another provider as the cause. It imports nothing from
// this program.
//
// Cause, name and trouble must sit together as one phrase: "due to an ongoing
// AWS outage", or "due to an outage with Cloudflare". A match is dropped when
// the clause before it denies, hedges or speaks of side effects, when the
// sentence is a question or speaks of the past, when a longer name follows, or when two
// providers match. Unsure means no match.
package cause

import (
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Name is one name a vendor may use for a provider.
type Name struct{ Slug, Name string }

// Match is a provider and the sentence that names it. The zero Match is none.
type Match struct{ Slug, Sentence string }

// MaxSentence bounds a sentence as it is shown.
const MaxSentence = 240

const (
	trouble = `(?:service )?(?:outage|incident|disruption|failure|degradation)`
	fill    = `(?:(?:a|an|the|this|today's|ongoing|current|global|large|larger|wider|widespread|major|unexpected|regional|external|upstream|underlying|large-scale) ){0,5}`
	region  = `(?: (?:us|eu|ap|ca|sa|me|af)-[a-z]+-\d)?`
	because = `(?:caused by|due to|because of|as a result of|as a result from|following|downstream effect of|root cause (?:(?:has been |was |is )?(?:confirmed|identified|traced) (?:to|as)|was|is))`
	our     = `(?:our (?:upstream |hosting |cloud |infrastructure |service )?provider,? |the provider )?`
)

var (
	// What the clause before a match must not say.
	negated = regexp.MustCompile(`(?i)\b(?:not|no|never|without|unrelated|ruled? out|rather than|nothing|unlike)\b|n't\b|n’t\b`)
	hedged  = regexp.MustCompile(`(?i)\b(?:may|might|could|possibl[ey]|potential(?:ly)?|likely|appears?|seems?|suspect\w*|believ\w*|think|reports? of|investigating (?:whether|if)|if|mistaken|assumed)\b`)
	// A question, a plan, a condition, a first guess or somebody else's word.
	// Only a cause is dropped for these: a denial that says "initially" still
	// denies.
	unsettled = regexp.MustCompile(`(?i)\b(?:whether|would|should|in the event of|in case of|initially|originally|at first|first (?:thought|attributed)|unclear|unconfirmed|checking|verifying|(?:working|trying|waiting) to confirm|report(?:s|ed|ing)? that|according to (?:users|customers|reports)|doubt\w*|hardly|neither|contrary to|probably|presumably|perhaps|apparently|rumou?r\w*|example|test|drill)\b|\bonly\s*$`)
	// Doubt that comes after the name.
	doubted = regexp.MustCompile(`(?i)\b(?:suspect\w*|believ\w*|think|thought|assum\w*|unconfirmed|unverified|not (?:yet |been |yet been )?(?:confirmed|verified|certain|sure|clear)|(?:to be|awaiting|pending|waiting for) confirm\w*|would|might|possibly|probably|presumably|perhaps|apparently|it (?:seems|appears)|if so|initially|originally|at first|now know|turned out|whether|unclear)\b|, (?:most |very )?likely\b|n't (?:yet )?(?:been )?confirmed|n’t (?:yet )?(?:been )?confirmed`)
	// The next sentence takes it back: "This is not yet confirmed."
	retracted = regexp.MustCompile(`(?i)^(?:but |however,? )?(?:this|that|it|we|the cause)\b.*(?:\bnot (?:yet |been |yet been )?(?:confirmed|verified|certain|sure)|n['’]t (?:yet )?(?:been )?(?:confirmed|verified)|\bunconfirmed|\bsuspicion)\b`)
	// Or says so outright: "Correction: this was caused by our own deploy."
	corrected = regexp.MustCompile(`(?i)^(?:update: |edit: |sorry,? |apologies,? )?(?:correction\b|(?:this|that|it)(?: information| update| statement)? (?:was|is) (?:incorrect|wrong|inaccurate|a mistake|an error)\b|we (?:were|are) (?:wrong|mistaken)\b|we no longer (?:believe|think|suspect)\b.*\b(?:caus\w*|due to|responsible)\b|we (?:have )?(?:incorrectly|wrongly|mistakenly) (?:attributed|blamed|named)\b|(?:we |i )?(?:have |had )?(?:since |now |later )?(?:found|learned|determined|confirmed|established)\b.*\b(?:cause (?:is|was)|caused by|due to) (?:(?:an?|the|one|of|some|change|fault\w*|error|issue|problem|bug|in|on|to|by|with|from|\w+ed) ){0,3}our own\b)`)
	// Or puts the fault with the writer: "Actually, the problem was on our side."
	ours = regexp.MustCompile(`(?i)^(?:update: |edit: )?(?:actually,? |in fact,? )?(?:we (?:now |have since )?(?:know|see|found) (?:that )?)?(?:it|this|that|the (?:actual |real |root )?(?:cause|problem|issue|fault|error)) (?:was|is|came|comes|turned out to be) (?:caused by |due to |from |on |in |with )?our (?:own|side|end)\b`)
	// The cause is said to be the writer's own, or an earlier update wrong.
	ownFault = regexp.MustCompile(`(?i)\b(?:root cause\b[^,;]* (?:was|is)|caused by|due to|because of|result of|came from|traced to) (?:[\w-]+ ){0,4}(?:our own (?:deploy\w*|release|change|config\w*|code|error|mistake|system\w*|infrastructure|network|database)|(?:changes?|releases?|deploy\w*|updates?|\w*config\w*|migration|bug|code|error|mistake|fault|failure|roll-?out|problem|issue|something) on our (?:side|end)|(?:changes?|releases?|deploy\w*|updates?|config\w*|migration|bug|code)(?: that| which)? we (?:deployed|released|made|introduced))\b|\bcause(?:: | (?:is|was|(?:has been|was) (?:identified|confirmed|found|traced)(?: as| to be| to)?) )[^,;:]* on our (?:side|end)\b|\b(?:changes?|releases?|deploy\w*|updates?|\w*config\w*|migration|bug|code|error|mistake|fault|failure|roll-?out|problem|issue|something) on our (?:side|end) (?:as|is|was) the (?:root )?cause\b`)
	earlier  = regexp.MustCompile(`(?i)\b(?:(?:earlier|previous|initial|first|last) (?:update|statement|post|assessment|report)s?|(?:the|our|that|this) (?:update|statement|post)) (?:about (?:an? |the )?[\w-]+(?: [\w-]+){0,2} )?(?:was|were|is|had|gave|named|said|stated|listed|blamed|attributed|pointed|incorrectly|wrongly|mistakenly)\b|\b(?:disregard|ignore)\b.*\b(?:earlier|previous|initial|first|last) (?:update|statement|post|assessment|report)s?\b`)
	notOurs  = regexp.MustCompile(`(?i)\b(?:not|no longer|never|nothing)\b|n['’]t\b`)
	// The effect is more visitors, or work put off, not a fault.
	side        = regexp.MustCompile(`(?i)\b(?:traffic|load|demand|surge|capacity|usage|volume|maintenance|postponed|paused|moved|migrat\w*|our own)\b`)
	impact      = regexp.MustCompile(`(?i)\b(?:unavailable|down|errors?|failing|fail|impact\w*|degraded|inaccessible|issues?)\b`)
	correction  = regexp.MustCompile(`(?i)^(?:update: |edit: |sorry,? |apologies,? )?correction\b`)
	statedWrong = regexp.MustCompile(`(?i)\b(?:this|that|it|we) (?:was|were) (?:incorrect|wrong|inaccurate|mistaken|a mistake|an error)\b`)
	mistaken    = regexp.MustCompile(`(?i)\b(?:incorrect(?:ly)?|wrong(?:ly)?|inaccurate(?:ly)?|mistaken(?:ly)?|in error)\b`)
	// When the earlier update was sent is no part of what was wrong with it,
	// and neither is what comes next.
	sentAt = regexp.MustCompile(`(?i)\b(update|statement|post|assessment|report)(s?) (?:(?:posted |sent |published |made )?(?:at|from|on)|of \d) ?.{1,40}? (was|were|is|had)\b`)
	ahead  = regexp.MustCompile(`(?i)(?:,|;| and| -)? (?:we will|we['’]ll|(?:the |our )?next update|more (?:information|details|updates)|an? (?:further |new )?update will)\b.*$`)
	// A correction speaks of the cause, or of something else: a time, a
	// place, a list, a state.
	aboutCause = regexp.MustCompile(`(?i)\b(?:caus\w*|blam\w*|attribut\w*|fault|provider|upstream|traced|our own|our (?:side|end)|internal (?:[\w-]+ ){0,2}(?:error|issue|problem|fault|change|failure|bug|mistake|deploy\w*))\b`)
	becauseOf  = regexp.MustCompile(`(?i)\b(?:due to|because)\b`)
	aboutName  = regexp.MustCompile(`\b(?:[Nn]ot|[Nn]othing to do with|about) (?:an? |the )?[A-Z]`)
	elsewhere  = regexp.MustCompile(`(?i)\b(?:start(?:s|ed|ing)?|began|begun|end(?:ed)?|times?|timestamps?|dates?|utc|regions?|titles?|links?|typos?|duration|affects|impacts|(?:is|are) down|affected (?:\w+ )?(?:products?|models?|services?|parts?|components?|customers|plans?)|listed)\b|\b\d{1,2}:\d{2}\b`)
	aState     = regexp.MustCompile(`(?i)\b(?:resol\w*|recover\w*|restor\w*|operational|eta|estimate\w*|severity|scope)\b`)
	// Things got better by what we did: no word of what broke them.
	eased = regexp.MustCompile(`(?i)\b(?:drop\w*|recover\w*|improv\w*|reduc\w*|decreas\w*|declin\w*|fell|fallen|fewer|subsid\w*|lower|normal|resolved|restored|cleared|mitigated|stable|stabili\w*|better|eased|(?:flowing|succeeding|working|available|up) again)\b([^,;]*?)\b(?:due to|because of|result of|thanks to)\b(.*)`)
	itWas = regexp.MustCompile(`(?i)\b(?:was|were|is)\b`)
	bad   = regexp.MustCompile(`(?i)\b(?:faulty|bad|broken|bugs?|errors?|faults?|mistakes?|mis\w+|incorrect|expired)\b`)
	fixed = regexp.MustCompile(`(?i)\bfix\w*\b`)
	// Any fault "on our side", unless what stands between is somebody else's.
	onOurSide = regexp.MustCompile(`(?i)\b(?:caused by|due to|because of|result of) ([^,;:]*?) on our (?:side|end)\b`)
	theirs    = regexp.MustCompile(`(?i)\b(?:outage|incident|disruption|degradation|affect\w*|impact\w*|provider|upstream|vendor|partner|third[- ]party|at|from)\b`)
	ourLatest = regexp.MustCompile(`(?i)\b(?:root cause\b[^,;]* (?:was|is)|caused by|due to|because of|result of) [^,;:]*\b(?:in|by|with|from) our (?:latest|most recent|recent|last|new|newest) (?:release|deploy\w*|update|version|change)\b`)
	past      = regexp.MustCompile(`(?i)\b(?:last (?:week|month|year)|yesterday|previous(?:ly)?|earlier this|back in|in (?:January|February|March|April|May|June|July|August|September|October|November|December))\b`)
	// What follows a name or a match and makes it something else.
	afterBad = regexp.MustCompile(`(?i)^\s*(?:handling|response|test|drill|page|simulation|code|playbook)\b`)
	// "GitHub Actions", "our us-east-1 cluster": a longer name, or a part
	// of their own.
	longer = regexp.MustCompile(`^ (?:[A-Z]\w+|connector|integration|config\w*|sdk|account|cluster|client|api key)`)
	clause = regexp.MustCompile(`[;:]|, but | but `)
)

// Matcher knows the names of the providers. It is safe for concurrent use.
type Matcher struct {
	slugs    map[string]string // lower-case name → slug
	named    *regexp.Regexp    // any name, whole words
	phrases  [2]*regexp.Regexp // cause name trouble; cause trouble from name
	joined   *regexp.Regexp    // what follows a match and may add a second name
	denials  []*regexp.Regexp
	hasNames bool
}

// New builds a matcher. The longest name wins, so "Azure OpenAI" is neither
// Azure nor OpenAI.
func New(names []Name) *Matcher {
	m := &Matcher{slugs: map[string]string{}}

	sorted := slices.Clone(names)
	sort.SliceStable(sorted, func(i, j int) bool { return len(sorted[i].Name) > len(sorted[j].Name) })

	var quoted []string

	for _, n := range sorted {
		key := strings.ToLower(n.Name)
		if _, ok := m.slugs[key]; ok || key == "" {
			continue
		}

		m.slugs[key] = n.Slug
		quoted = append(quoted, regexp.QuoteMeta(n.Name))
	}

	if len(quoted) == 0 {
		return m
	}

	m.hasNames = true
	name := `(?P<name>` + strings.Join(quoted, "|") + `)(?:'s|’s)?`

	m.named = regexp.MustCompile(`(?i)\b` + name + `\b`)
	m.phrases[0] = regexp.MustCompile(`(?i)\b(?P<because>` + because + `) ` + fill + name + region + ` ` + trouble + `\b`)
	m.phrases[1] = regexp.MustCompile(`(?i)\b(?P<because>` + because + `) ` + fill + trouble + ` (?:from|at|with|in) ` + our + name + region)

	m.joined = regexp.MustCompile(`(?i)^(?:,? (?:and|or|&|as well as|along with|together with|plus)|,) (?:(?:also )?` + because + ` )?` +
		fill + `(?:` + trouble + ` (?:from|at|with|in) ` + our + `)?` + name + `\b`)

	// The outright denials: "not caused by AWS", "AWS has been ruled out".
	thing := `(?:` + trouble + `|problem|issue)`
	m.denials = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:not (?:caused by|due to|related to|the result of)|unrelated to|ruled out) ` +
			fill + `(?:` + thing + ` (?:from|at|with|in) ` + our + `)?` + name + `\b`),
		regexp.MustCompile(`(?i)\b` + name + region + `(?: ` + thing + `)? (?:has been |have been |was |is )?(?:ruled out|unrelated)\b`),
		regexp.MustCompile(`(?i)\b` + name + region + `(?: ` + thing + `)? (?:was|is) not (?:the |a )?(?:root )?(?:cause|source|reason|to blame|responsible)\b`),
		regexp.MustCompile(`(?i)\b(?:this|that|it) (?:was|is) not (?:an? )?` + name + ` (?:outage|incident|problem|issue)\b`),
	}

	return m
}

// Sentences splits a text into its sentences, with its spaces collapsed.
func Sentences(text string) []string {
	text = strings.Join(strings.Fields(text), " ")

	var out []string

	from := 0

	for i := 0; i+1 < len(text); i++ {
		if (text[i] == '.' || text[i] == '!' || text[i] == '?') && text[i+1] == ' ' {
			out = append(out, text[from:i+1])
			from = i + 2
		}
	}

	if from < len(text) {
		out = append(out, text[from:])
	}

	return out
}

// Find is the one provider the text names as a cause, with the first sentence
// that does. self is the slug of whoever wrote the text, which is never its
// own cause. Two providers are none.
func (m *Matcher) Find(text, self string) Match {
	if !m.hasNames {
		return Match{}
	}

	var got Match

	sentences := Sentences(text)
	takenBack := lastTakenBack(sentences)

	for at, s := range sentences {
		if strings.HasSuffix(strings.TrimRight(s, ` "')”’`), "?") {
			continue
		}

		for i, p := range m.phrases {
			for _, x := range p.FindAllStringSubmatchIndex(s, -1) {
				if takenBack() > at || at+1 < len(sentences) && retracted.MatchString(sentences[at+1]) {
					break
				}

				group := func(name string) string {
					n := p.SubexpIndex(name)

					return s[x[2*n]:x[2*n+1]]
				}

				before := last(clause.Split(s[:x[0]], -1))
				after := s[x[1]:]

				switch {
				case negated.MatchString(before), hedged.MatchString(before), side.MatchString(before),
					unsettled.MatchString(before), doubted.MatchString(after),
					past.MatchString(s), afterBad.MatchString(after):
					continue
				case strings.EqualFold(group("because"), "following") && !impact.MatchString(before):
					continue
				case i == 1 && longer.MatchString(after) && !strings.HasPrefix(after, " Services"):
					continue
				}

				slug := m.slugs[strings.ToLower(group("name"))]

				switch {
				case slug == "" || slug == self || slug == got.Slug:
				case got.Slug != "", m.second(after, slug, self):
					return Match{}
				default:
					got = Match{Slug: slug, Sentence: s}
				}
			}
		}
	}

	if got.Slug != "" && m.Denies(text, got.Slug) != "" {
		return Match{}
	}

	return got
}

// TakesBack is the first sentence of a text that takes an earlier cause back
// without naming anybody: it calls an earlier update wrong, or says that the
// cause was the writer's own. "" when none does.
func TakesBack(text string) string {
	for _, s := range Sentences(text) {
		if ours.MatchString(s) || corrects(s) ||
			(ownFault.MatchString(strings.ReplaceAll(s, " and our own ", " and, our own ")) || ourLatest.MatchString(s) || oursAlone(s)) && !improved(s) &&
				!notOurs.MatchString(s) && !hedged.MatchString(s) && !unsettled.MatchString(s) {
			return s
		}
	}

	return ""
}

// lastTakenBack is where the last sentence stands that takes an earlier cause
// back, or -1. The sentences are read when it is first asked and once each:
// most texts name no cause, and reading what follows each sentence again
// takes a long text the square of its length.
func lastTakenBack(sentences []string) func() int {
	at, read := -1, false

	return func() int {
		if !read {
			read = true

			for i := len(sentences) - 1; i > 0 && at < 0; i-- {
				if TakesBack(sentences[i]) != "" {
					at = i
				}
			}
		}

		return at
	}
}

// oursAlone reports whether a sentence gives a fault on the writer's side as
// the cause, and no one else's.
func oursAlone(s string) bool {
	x := onOurSide.FindStringSubmatch(s)

	return x != nil && !theirs.MatchString(x[1])
}

// improved reports whether what a sentence explains is that things got better.
func improved(s string) bool {
	x := eased.FindStringSubmatch(s)

	return x != nil && !itWas.MatchString(x[1]) && (!bad.MatchString(x[2]) || fixed.MatchString(x[2]))
}

// corrects reports whether a sentence calls an earlier word on the cause
// wrong. One that only says that something was wrong does; a "Correction:"
// has to speak of the cause, and neither may be of something else.
func corrects(s string) bool {
	s = sentAt.ReplaceAllString(strings.TrimSpace(s), "$1$2 $3")
	s = ahead.ReplaceAllString(s, "")

	outright := earlier.MatchString(s) && (mistaken.MatchString(s) || strings.Contains(strings.ToLower(s), "disregard"))
	if !outright && !corrected.MatchString(s) {
		return false
	}

	other := elsewhere.MatchString(s)

	switch {
	case aboutCause.MatchString(s):
		return true
	case other:
		return false
	case !outright && correction.MatchString(s) && !statedWrong.MatchString(s):
		return becauseOf.MatchString(s) || aboutName.MatchString(s)
	}

	return !aState.MatchString(s)
}

// second says whether the words right after a match add another provider:
// "an outage at Anthropic and an outage at AWS", "AWS, Cloudflare and GitHub".
func (m *Matcher) second(after, slug, self string) bool {
	for {
		x := m.joined.FindStringSubmatchIndex(after)
		if x == nil {
			return false
		}

		n := m.joined.SubexpIndex("name")
		if other := m.slugs[strings.ToLower(after[x[2*n]:x[2*n+1]])]; other != slug && other != self {
			return true
		}

		after = after[x[1]:]
	}
}

// Denies is the sentence of the text that outright denies that the provider
// was the cause, or "".
func (m *Matcher) Denies(text, slug string) string {
	for _, s := range Sentences(text) {
		for _, p := range m.denials {
			for _, x := range p.FindAllStringSubmatchIndex(s, -1) {
				n := p.SubexpIndex("name")
				if m.slugs[strings.ToLower(s[x[2*n]:x[2*n+1]])] != slug {
					continue
				}

				before := last(clause.Split(s[:x[0]], -1))
				if !negated.MatchString(before) && !hedged.MatchString(before) {
					return s
				}
			}
		}
	}

	return ""
}

// Mentions is every provider the text names, each with the first sentence
// that does. It says nothing of causes. self is left out.
func (m *Matcher) Mentions(text, self string) []Match {
	if !m.hasNames {
		return nil
	}

	var out []Match

	seen := map[string]bool{self: true}

	for _, s := range Sentences(text) {
		for _, x := range m.named.FindAllStringSubmatch(s, -1) {
			name := x[m.named.SubexpIndex("name")]
			slug := m.slugs[strings.ToLower(name)]
			// In small letters a name can be an everyday word: "replicate".
			if name != strings.ToLower(name) && slug != "" && !seen[slug] {
				seen[slug] = true

				out = append(out, Match{Slug: slug, Sentence: s})
			}
		}
	}

	return out
}

// Cut is a sentence as it is shown: word for word, cut at a word to
// MaxSentence characters.
func Cut(s string) string {
	r := []rune(s)
	if len(r) <= MaxSentence {
		return s
	}

	out := string(r[:MaxSentence-1])
	if i := strings.LastIndexByte(out, ' '); i > 0 {
		out = out[:i]
	}

	return strings.TrimRight(out, " ,;:") + "…"
}

func last(s []string) string { return s[len(s)-1] }
