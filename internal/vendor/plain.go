package vendor

import (
	"regexp"
	"strings"
	"time"
)

// What a sentence must not hold for its times to be plain. A sentence that
// could mean another time than the one read gives none: no time is better than
// a wrong one.

const clockWord = `\d{1,2}(?::\d{2}|\s*[ap]\.?m\b)`

var (
	// A day told from the day of writing, and a part of a day, which can make
	// "2:00" the afternoon.
	relativeRE = regexp.MustCompile(`(?i)\b(?:yesterday|today|tomorrow|tonight|overnight|morning|afternoon|evening|night|midnight|noon|ago|` +
		`(?:this|last|next|previous|prior|following|same)\s+(?:day|week|weekend|month|year|(?:mon|tues|wednes|thurs|fri|satur|sun)day)|` +
		`(?:days?|hours?|weeks?)\s+(?:before|after|earlier|later|prior))\b`)

	// A window that comes back is not one window.
	repeatedRE = regexp.MustCompile(`(?i)\b(?:daily|nightly|hourly|weekly|weekdays?|weekends?|(?:mon|tues|wednes|thurs|fri|satur|sun)days|` +
		`(?:every|each)\s+(?:day|hour|week|\d+|\w+day))\b`)

	negationRE = regexp.MustCompile(`(?i)\b(?:no|not|never|without|none|nobody|nothing|neither|nor|cannot|zero|unaffected|unimpacted|unrelated|whether)\b|n['’]t\b`)
	// "Users could not log in" is an effect; "we could not find any" is none.
	inabilityRE = regexp.MustCompile(`(?i)\b(\w+)\s+(?:can\s?not|can['’]t|could\s+not|couldn['’]t|(?:is|are|was|were)(?:\s+not|n['’]t)\s+able\s+to)\s+(\w+)`)
	findingRE   = regexp.MustCompile(`(?i)^(?:we|i|see|find|observe|detect|confirm|identify|reproduce|verify|notice|experience)$`)

	// "UTC-8" and "GMT+1" are zones of their own. A range has its dash
	// between spaces and a clock time after it: "14:00 UTC - 15:00 UTC".
	offsetRE = regexp.MustCompile(`(?i)\b(?:UTC|GMT|PST|PDT|PT|EST|EDT|ET)(\s*)[-+−–—±](\s*)\d{1,2}(:\d{2}|\s*[ap]\.?m\b)?`)
	gmtRE    = regexp.MustCompile(`(?i)\bGMT\+0(?:[^\d:]|$)`)

	vagueRE = regexp.MustCompile(`(?i)\b(?:around|about|approximately|approx\.?|roughly|circa|nearly|almost|mostly|mainly|primarily|largely|some\s?times?|(?:some|a)\s+point)\s+` +
		`(?:between|from|since|starting|beginning|` + clockWord + `)|\((?:approximately|approx|roughly|around)\b|[~≈]\s*` + clockWord + `|\bor\s+so\b`)

	// The worst of an incident is not all of it.
	partRE = regexp.MustCompile(`(?i)\b(?:peak\w*|worst|highest|most\s+(?:severe|acute|intense))\b`)

	// "8/12" is a day in August or in December.
	numberDateRE = regexp.MustCompile(`(?:^|[^\d:/])\d{1,2}/\d{1,2}(?:/\d{2,4})?(?:[^\d:/]|$)|\b\d{1,2}[.-]\d{1,2}[.-]\d{4}\b|\b\d{4}/\d{1,2}/\d{1,2}\b`)

	clockRE = regexp.MustCompile(`(?i)\b` + clockWord)

	// "Errors started between 14:00 and 14:10": the start lies in between.
	onsetRE = regexp.MustCompile(`(?i)\b(?:start\w*|began|begin\w*|begun|ended|ending|stopped|stopping|happened|some\s?where)\s+$`)

	// What a time stands beside when it is that of the recovery or of work on
	// the problem, and not of the effect: "resolved between", "monitoring
	// started at".
	workRE = regexp.MustCompile(`(?i)\b(?:normal\w*|resolv\w*|recover\w*|restor\w*|mitigat\w*|fix\w*|deploy\w*|roll(?:ed|ing|out|back)?|rollouts?|rollbacks?|` +
		`appl(?:y|ied|ying)|implement\w*|investigat\w*|monitor\w*|restart\w*|reboot\w*|upgrad\w*|migrat\w*|` + easing + `)\b`)

	// "Between 14:00 and 15:00 UTC we rolled out a change that caused errors"
	// gives the time of the change.
	ourWorkRE = regexp.MustCompile(`(?i)\bwe\s+(?:(?:have|had|then|also)\s+)*(?:began|started|deployed|rolled|applied|implemented|released|shipped|enabled|disabled|switched|shifted|paused|restarted|rebooted|migrated|upgraded|mitigated)\b|` +
		`\bwe(?:\s+will|['’]ll|\s+plan|\s+intend)\b|\bgoing\s+to\b`)

	easingRE = regexp.MustCompile(`(?i)\b(?:` + easing + `|stopped|ended|ceased|back|fewer|lower|less|healthy|baseline)\b`)
	// "Between 14:00 and 14:20 UTC, error rates fell".
	fellRE = regexp.MustCompile(`(?i)\b(?:errors?|rates?|latency|failures|time[- ]?outs?)\s+(?:\w+\s+){0,2}(?:` + easing + `|fell|return\w*|recover\w*)\b`)
	// "We have been investigating since 14:05": the time of our work.
	beenRE = regexp.MustCompile(`(?i)\bbeen\s+(?:\w+ly\s+)?(?:investigat|monitor|work|track|watch|look)\w*`)
)

const easing = `declin\w*|decreas\w*|dropp\w*|subsid\w*|improv\w*|eas(?:ed|ing)|reduc(?:ed|ing)|clear(?:ed|ing)`

// denied reports whether a sentence says that something did not happen.
func denied(sentence string) bool {
	return negationRE.MatchString(inabilityRE.ReplaceAllStringFunc(sentence, func(s string) string {
		m := inabilityRE.FindStringSubmatch(s)
		if findingRE.MatchString(m[1]) || findingRE.MatchString(m[2]) {
			return s
		}

		return m[1] + " "
	}))
}

// plain reports whether nothing in a sentence makes its times mean others than
// those written.
func plain(sentence string) bool {
	for _, re := range []*regexp.Regexp{relativeRE, repeatedRE, vagueRE, partRE, numberDateRE} {
		if re.MatchString(sentence) {
			return false
		}
	}

	for _, m := range offsetRE.FindAllStringSubmatchIndex(sentence, -1) {
		if gmtRE.MatchString(sentence[m[0]:min(m[1]+1, len(sentence))]) {
			continue
		}

		if m[2] == m[3] || m[4] == m[5] || m[6] < 0 {
			return false
		}
	}

	return true
}

// aside reports whether the time after before is that of the recovery or of
// work on the problem: the last word of the clause that names either comes
// after the last one that names an effect.
func aside(before string) bool {
	if cut := strings.LastIndexAny(before, ",;:("); cut >= 0 {
		before = before[cut+1:]
	}

	work := workRE.FindAllStringIndex(before, -1)
	if work == nil {
		return false
	}

	effect := effectRE.FindAllStringIndex(before, -1)

	return effect == nil || effect[len(effect)-1][0] <= work[len(work)-1][0]
}

const anyMonth = `(?:(?i:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|june?|july?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)\.?|May|MAY)`

var (
	weekdayWord = regexp.MustCompile(`\b(?:(?i:(mon|tues|wednes|thurs|fri|satur|sun)day)|(Mon|Tue|Wed|Thu|Fri|Sat|Sun)(?:s|rs?)?)\b`)
	dayWord     = regexp.MustCompile(`(?:^|[^\w-])(\d{4})-(\d{2})-(\d{2})\b|\b(\d{1,2})(?:st|nd|rd|th)?\s+(?:of\s+)?(` + anyMonth + `)|\b(` + anyMonth + `)\s+(\d{1,2})(?:st|nd|rd|th)?\b|\b[Tt]he\s+(\d{1,2})(?:st|nd|rd|th)\b`)
	moreDays    = regexp.MustCompile(`^\s*(?:and|&|or|to|through|,|-|–)\s*(\d{1,2})(?:st|nd|rd|th)?\b`)
	startsClock = regexp.MustCompile(`(?i)^` + clockWord)
	zoneWord    = regexp.MustCompile(`(?i)\b(?:US/Pacific|US/Eastern|UTC|GMT|PST|PDT|PT|EST|EDT|ET)\b`)
)

// days compares every day a sentence names with those of the start and the end
// read from it, each in a zone the sentence names. A day named before the
// window is the start's. ok is false when one is another day; named is set
// when there is one.
func days(sentence string, at int, start, end time.Time) (named, ok bool) {
	zones := zoneWord.FindAllString(sentence, -1)
	if len(zones) == 0 {
		zones = []string{"UTC"}
	}

	var from, to []time.Time

	for _, z := range zones {
		loc, known := zoneAt(strings.ToUpper(z), start)
		if !known {
			continue
		}

		from = append(from, start.In(loc))
		if !end.IsZero() {
			to = append(to, end.In(loc))
		}
	}

	fits := func(pos int, is func(time.Time) bool) bool {
		list := from
		if pos >= at {
			list = append(list[:len(list):len(list)], to...)
		}

		for _, d := range list {
			if is(d) {
				return true
			}
		}

		return false
	}

	for _, m := range weekdayWord.FindAllStringSubmatchIndex(sentence, -1) {
		name := strings.ToLower(sentence[m[0] : m[0]+3])
		named = true

		if !fits(m[0], func(d time.Time) bool { return strings.ToLower(d.Weekday().String()[:3]) == name }) {
			return true, false
		}
	}

	for _, m := range dayWord.FindAllStringSubmatchIndex(sentence, -1) {
		part := func(n int) string {
			if m[2*n] < 0 {
				return ""
			}

			return sentence[m[2*n]:m[2*n+1]]
		}

		rest := sentence[m[1]:]
		if part(7) != "" && strings.HasPrefix(rest, ":") {
			continue // "December 5:20pm": a time
		}

		// "on December 14 and 15": more days than one. "December 9, 14:00"
		// goes on with a time.
		if more := moreDays.FindStringSubmatchIndex(rest); more != nil && !startsClock.MatchString(rest[more[2]:]) {
			return true, false
		}

		month, day := first(part(2), part(5), part(6)), first(part(3), part(4), part(7), part(8))
		named = true

		if !fits(m[0], func(d time.Time) bool {
			return number(day) == d.Day() && (month == "" || number(month) == int(d.Month()) || monthOf(month) == d.Month()) &&
				(part(1) == "" || number(part(1)) == d.Year())
		}) {
			return true, false
		}
	}

	return named, true
}

func number(s string) int {
	n := 0

	for _, c := range s {
		if c < '0' || c > '9' {
			return -1
		}

		n = n*10 + int(c-'0')
	}

	return n
}

// Plainly reports whether from and to are plainly what a vendor means where
// its text says the words said. It is for a reader that found the window by
// itself.
func Plainly(text, said string, from, to time.Time) bool {
	for _, s := range sentences(text) {
		at := strings.Index(s, said)
		if at < 0 {
			continue
		}

		named, same := days(s, at, from, to)
		out := Stated{Start: from, End: to, Sentence: s, dated: named}

		return same && plain(s) && !denied(s) && !out.elsewhere(text)
	}

	return false
}
