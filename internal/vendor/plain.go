package vendor

import (
	"regexp"
	"strings"
	"time"
)

// The days a text names, beside the times read from it.

const clockWord = `\d{1,2}(?::\d{2}|\s*[ap]\.?m\b)`

var clockRE = regexp.MustCompile(`(?i)\b` + clockWord)

var (
	// A day told from the day of writing, and a part of a day, which can make
	// "2:00" the afternoon.
	relativeRE = regexp.MustCompile(`(?i)\b(?:yesterday|today|tomorrow|tonight|overnight|morning|afternoon|evening|night|midnight|noon|ago|` +
		`(?:this|last|next|previous|prior|following|same)\s+(?:day|week|weekend|month|year|(?:mon|tues|wednes|thurs|fri|satur|sun)day)|` +
		`(?:days?|hours?|weeks?)\s+(?:before|after|earlier|later|prior))\b`)
	// A day of the month, said as one.
	namedRE = regexp.MustCompile(`(?i)\b` + months + `\s+\d|\d(?:st|nd|rd|th)?\s+` + months + `\b|\d{4}-\d{2}-\d{2}`)
)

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
