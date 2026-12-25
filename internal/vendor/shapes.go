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

// What may stand beside a window: these sentences and no other, W being
// names of the products above.
const (
	wItem = `(?:the )?(?:` + wName + `|claude\.ai|Claude Cowork|Claude services)(?: models)?(?: in fast mode)?`
	wList = wItem + `(?:(?:,| and|, and)(?: to)? ` + wItem + `)*`
	wFine = `(?:error rates have returned to normal|all (?:services|systems) are (?:operating normally|operational))`
)

var investigatingRE = regexp.MustCompile(`(?i)\binvestigat`)

var besideRE = regexp.MustCompile(`(?i)^(?:` + strings.Join([]string{
	`(?:resolved|identified|monitoring|investigating|mitigated)`,
	`(?:this|the (?:issue|incident)|this (?:issue|incident))(?: affecting ` + wList + `)? (?:is|is now|has been|has now been)(?: fully)? (?:resolved|mitigated|fixed)(?:,? and ` + wFine + `)?`,
	`a fix has been (?:deployed|implemented|applied)(?: for (?:the issue affecting )?` + wList + `)?(?:,? and we are monitoring(?: for recovery| the recovery| the results)?)?`,
	`we are(?: monitoring| continuing to monitor)(?: for recovery| the recovery| the results)?`,
	`normal operations? (?:has|have) been restored`,
	wFine,
	`we(?: sincerely)? apologi[sz]e for (?:any|the) (?:inconvenience|disruption)(?: this (?:may have )?caused)?`,
	`thank you(?: for your (?:patience|understanding))?`,
	`if you require further details, please submit a support ticket`,
	`we will (?:provide|post) (?:an|another) update as soon as possible`,
	`we are(?: currently| actively)?(?: investigating| continuing to investigate)(?: (?:this|the) issue| (?:elevated |increased )?errors(?:(?: on requests)? (?:to|on) ` + wList + `)?)?`,
	`we have identified the cause of (?:elevated |increased )?errors on requests to ` + wList + `(?: and are working on a fix)?`,
}, "|") + `)[.!]?$`)

// A sentence that gives a start and nothing to end it may stand beside a
// window too, in an update posted no later than the window's end, where it
// says that requests or customers fail since the window's own start, of no
// other day, and no more than that.
var (
	sinceRE   = regexp.MustCompile(`^(?:Since|Starting at(?: approximately)?) (\d{2}:\d{2}) ?UTC\b`)
	whomRE    = regexp.MustCompile(`(?i)\b(requests|customers|users)\b`)
	failureRE = regexp.MustCompile(`(?i)\b(fail|fails|failed|failing|errors?|rejected|rejecting|timed out|timing out|unavailability|unavailable)\b`)
	moreRE    = regexp.MustCompile(`(?i)\b(no|not|never|longer|healthy|normal|stay\w*|remain\w*|persist\w*|kept|after|afterwards?|later|since then|` +
		`previous|earlier|peak|wrong|estimate\w*|all day|rest of|recovered|full recovery|\d+ ?(h|hrs?|mins?))\b|n['’]t\b`)
)

func since(s string, start, end, posted time.Time) bool {
	m := sinceRE.FindStringSubmatch(s)
	if m == nil || posted.IsZero() || posted.After(end) || m[1] != start.UTC().Format("15:04") || len(clockRE.FindAllString(s, -1)) != 1 {
		return false
	}

	if !whomRE.MatchString(s) || !failureRE.MatchString(s) || moreRE.MatchString(s) || relativeRE.MatchString(s) {
		return false
	}

	_, same := days(s, 0, start, start)

	return same
}

// Impact reads the window people were affected in from one text of the
// vendor's, posted as it closed the incident (see ImpactOf).
func Impact(text string, posted, resolved time.Time) (Stated, bool) {
	s, _, ok := ImpactOf([]Update{{At: resolved, Text: text}}, posted, resolved)

	return s, ok
}

// ImpactOf reads the window from all the updates of an incident, and gives the
// newest of its closing words that states it: an earlier text may name a
// window the vendor was still looking into. posted is when the vendor first
// posted about the incident and resolved when it closed it, zero while it is
// open; the two place a time that carries no date and rule out one that cannot
// be true. The update that states the window holds nothing but it and
// sentences that may stand beside it, and so does every other update.
func ImpactOf(updates []Update, posted, resolved time.Time) (Stated, Update, bool) {
	// An incident its vendor opened again has no window that can be relied on.
	sorted := slices.Clone(updates)
	slices.SortStableFunc(sorted, func(a, b Update) int { return a.At.Compare(b.At) })

	if posted.IsZero() || (&Incident{Updates: sorted}).Reopened() {
		return Stated{}, Update{}, false
	}

	// One sentence is the window, however often it is said.
	said := ""

	for _, u := range updates {
		for _, s := range sentences(u.Text) {
			if besideRE.MatchString(s) || sinceRE.MatchString(s) {
				continue
			}

			if said != "" && s != said {
				return Stated{}, Update{}, false
			}

			said = s
		}
	}

	out, ok := stated(said, posted, resolved)
	if !ok {
		return Stated{}, Update{}, false
	}

	var (
		from  Update
		found bool
	)

	for _, u := range updates {
		list := sentences(u.Text)
		holds := slices.Contains(list, said)

		// Still looking after the window's end says it may not have ended.
		if (u.At.IsZero() || u.At.Truncate(time.Minute).After(out.End)) && slices.ContainsFunc(list, investigatingRE.MatchString) {
			return Stated{}, Update{}, false
		}

		if slices.ContainsFunc(list, func(s string) bool {
			return s != said && !besideRE.MatchString(s) && (holds || !since(s, out.Start, out.End, u.At))
		}) {
			return Stated{}, Update{}, false
		}

		if holds && (u.State == "" || closing(u.State)) && (!found || !u.At.Before(from.At)) {
			from, found = u, true
		}
	}

	// A day the sentence does not name is the day of the words that say it.
	if !found {
		return Stated{}, Update{}, false
	}

	return out, from, true
}

// stated reads the window of one sentence, which must be as a whole one of
// the templates.
func stated(said string, posted, resolved time.Time) (Stated, bool) {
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

	// A day named is the window's own.
	if _, right := days(told, at[0], start, end); !right {
		return Stated{}, false
	}

	return Stated{Start: start, End: end, Sentence: said}, true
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
