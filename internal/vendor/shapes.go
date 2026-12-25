package vendor

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// A vendor states when people were affected in its own words. They are read
// only where one sentence as a whole is one of the sentences below, made of
// the words below and no other, and nothing else the vendor wrote of the
// incident holds another time or a word of one. Any other word refuses: what
// is not certain is left out.

const (
	wDay = `(?:(?:(?:mon|tues|wednes|thurs|fri|satur|sun)day, )?(?:the \d{1,2}(?:st|nd|rd|th)|` + months + ` \d{1,2}(?:, \d{4})?)|(?:mon|tues|wednes|thurs|fri|satur|sun)day)`
	wOn  = `(?:On ` + wDay + `, )?`

	// Products and models of the providers whose sentences these are.
	wName = `(?:Claude(?: API| Code| (?:Fable|Mythos|Opus|Sonnet|Haiku)(?: \d+(?:\.\d+)?)?)?|ChatGPT(?: Work)?|OpenAI|(?:Google )?Gemini|` +
		`Meta|DeepSeek|OpenRouter|Neon(?: Console)?|the API|API)`
	wFeature = `(?:Project/Branch Operations|Console API|Console Frontend|Account Creation|Console Login)`
	wTail    = `(?: (?:on|during|with|to|across|for|when using) (?:the Neon Console and API|` + wName + `(?: models| conversations)?)` +
		`(?:, including ` + wFeature + `(?:,(?: and)? ` + wFeature + `)*)?)?`

	wRegion  = `(?: in (?:the )?(?:AWS )?[a-z]{2}-[a-z]+-\d(?: \([a-z]+\))?(?: region)?)?`
	wSubject = `(?:(?:some|most|all|a subset of|(?:approximately )?\d+% of) )?(?:users|customers|requests|API calls|API requests)` +
		`(?: (?:of|to|using) ` + wName + `(?: models)?)?` + wRegion +
		`(?: sent through OpenRouter['’]s account to DeepSeek['’]s first-party API)?`

	wObject = `(?:an )?(?:(?:elevated |increased )?(?:errors|error rates|latency|timeouts|unavailability)|slow compute startup times|blocked compute suspension)`
	wDid    = `(?:failed|timed out|were affected|were rejected because of an account issue on our side|` +
		`(?:saw|experienced|encountered|received|returned|may have (?:experienced|encountered)) ` + wObject + `(?: (?:or|and) ` + wObject + `)*)`
)

// The sentences, with W for the window ("between A and B", "from A to B").
var templates = func() []*regexp.Regexp {
	var out []*regexp.Regexp

	for _, s := range []string{
		wOn + `W ` + wSubject + ` ` + wDid + wTail,
		wOn + wSubject + ` ` + wDid + wTail + ` W`,
		`Impact (?:occurred|lasted) W`,
		`We have identified an issue which affected ` + wName + `(?:(?:,| and) ` + wName + `)* W resulting in elevated errors`,
		`The add-in began disappearing W`,
	} {
		out = append(out, regexp.MustCompile(`(?i)^`+s+` ?\.?$`))
	}

	return out
}()

// doubtRE finds, anywhere in what the vendor wrote of an incident, words of
// more time than one window, or of another one.
var doubtRE = regexp.MustCompile(`(?i)\b(?:another|further|additional|extra|more)\s+(?:\w+\s+)?(?:hour|minute|day)s?\b|` +
	`\b(?:for|lasted)\s+(?:\w+\s+){0,2}?(?:longer|hours?|minutes?|days?)\b|` +
	`\b(?:correction|corrected|still|again|until|other\s+regions?|phases?|(?:first|second|third)\s+(?:incident|outage)|in\s+the\s+(?:first|second))\b`)

// sinceRE is a sentence that gives a start and nothing to end it. Beside a
// window it says no other time where its one time, in UTC, is the window's
// start.
var sinceRE = regexp.MustCompile(`^(?:Since|Starting at(?: approximately)?) (\d{2}:\d{2}) ?UTC\b`)

// Impact reads the window people were affected in from what the vendor wrote.
// posted is when it first posted about the incident and resolved when it
// closed it, zero while it is open; the two place a time that carries no date
// and rule out one that cannot be true.
func Impact(text string, posted, resolved time.Time) (Stated, bool) {
	if posted.IsZero() || doubtRE.MatchString(text) {
		return Stated{}, false
	}

	// One sentence holds clock times, however often it is said.
	said := ""

	var since []string

	for _, s := range sentences(text) {
		if !clockRE.MatchString(s) {
			continue
		}

		if m := sinceRE.FindStringSubmatch(s); m != nil && len(clockRE.FindAllString(s, -1)) == 1 {
			since = append(since, m[1])
			continue
		}

		if said != "" && s != said {
			return Stated{}, false
		}

		said = s
	}

	told := beganRE.ReplaceAllString(said, "${1} from ${2} to ")

	at := windowRE.FindStringIndex(told)
	if at == nil {
		return Stated{}, false
	}

	start, end, rest, ok := window(told[at[1]:], leadDate(told[:at[0]]), posted)
	masked := told[:at[0]] + "W " + rest

	if !ok || !believed(start, end, posted, resolved) || !slices.ContainsFunc(templates, func(t *regexp.Regexp) bool { return t.MatchString(masked) }) {
		return Stated{}, false
	}

	if slices.ContainsFunc(since, func(at string) bool { return at != start.UTC().Format("15:04") }) {
		return Stated{}, false
	}

	// A day named is the window's own; with none in its sentence, no other day
	// is spoken of beside it.
	named, right := days(told, at[0], start, end)
	if !right {
		return Stated{}, false
	}

	if _, same := days(text, 0, start, end); !named && (!same || relativeRE.MatchString(text)) {
		return Stated{}, false
	}

	return Stated{Start: start, End: end, Sentence: said}, true
}

// ImpactOf reads the window from all the updates of a closed incident, and
// gives the newest of its closing words that states it: an earlier text may
// name a window the vendor was still looking into.
func ImpactOf(updates []Update, posted, resolved time.Time) (Stated, Update, bool) {
	texts := make([]string, 0, len(updates))
	for _, u := range updates {
		texts = append(texts, u.Text)
	}

	s, ok := Impact(strings.Join(texts, "\n"), posted, resolved)
	if !ok {
		return Stated{}, Update{}, false
	}

	list := slices.Clone(updates)
	slices.SortStableFunc(list, func(a, b Update) int { return a.At.Compare(b.At) })

	for _, u := range slices.Backward(list) {
		if (u.State == "" || closing(u.State)) && strings.Contains(u.Text, s.Sentence) {
			return s, u, true
		}
	}

	return Stated{}, Update{}, false
}

// Reread works out again the times a stored record has from its words: a
// record kept from an earlier reading has no times that this one would not
// give.
func (i *Incident) Reread() {
	if i.ImpactFrom == FromText {
		i.ImpactStart, i.ImpactEnd, i.ImpactFrom, i.ImpactText = time.Time{}, time.Time{}, "", ""
		i.readImpact()
	}
}
