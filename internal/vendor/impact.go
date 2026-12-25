package vendor

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the names of the Pacific and Eastern zones, on any host
)

// A vendor states when people were affected in its own words. The times are
// read only where they are plain: both a start and an end (or a start alone),
// each with a clock time, in a stated zone, in a sentence that speaks of an
// effect on people. "Around 04:00", a time in no zone, a day told as
// "yesterday" or two different windows in one update are not plain, and then
// nothing is read (plain.go).

// resolvedSlack is how far after the vendor closed an incident a stated end
// may lie. Both times are typed by people.
const resolvedSlack = 5 * time.Minute

// postedSlack is how long after its first post a vendor may say the effect
// began, and longestBefore how long before it.
const (
	postedSlack   = 10 * time.Minute
	longestBefore = 14 * 24 * time.Hour
)

type tokenKind uint8

const (
	tokTime  tokenKind = iota // a clock time
	tokZone                   // a named zone
	tokDate                   // a day, with or without its year
	tokSlash                  // the same moment said again in another zone
	tokOpen                   // the same window said again in another zone
	tokClose                  // the end of that
	tokTo                     // from here to there
	tokFill                   // "on", "at", a comma
)

type token struct {
	kind tokenKind

	clock  time.Duration // since midnight
	half   string        // "am", "pm" or ""
	day24  bool          // written as no clock of twelve hours is: "07:08", "13:22"
	and    bool          // a tokTo that is "and", which can also end a window
	zone   string
	year   int // 0 when not said
	month  time.Month
	day    int
	length int
}

const months = `(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|june?|july?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)\.?`

var (
	timeRE    = regexp.MustCompile(`(?i)^(\d{1,2}):(\d{2})(?::\d{2})?(?:\s*([ap])\.?m\b\.?)?`)
	hourRE    = regexp.MustCompile(`(?i)^(\d{1,2})\s*([ap])\.?m\b\.?`)
	zoneRE    = regexp.MustCompile(`(?i)^(US/Pacific|US/Eastern|UTC|GMT(?:\+0)?|PST|PDT|PT|EST|EDT|ET)\b`)
	isoRE     = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})`)
	monthDay  = regexp.MustCompile(`(?i)^(` + months + `)\s+(\d{1,2})(?:st|nd|rd|th)?\b(?:,?\s+(\d{4})\b)?`)
	dayMonth  = regexp.MustCompile(`(?i)^(\d{1,2})(?:st|nd|rd|th)?\s+(` + months + `)(?:,?\s+(\d{4})\b)?`)
	weekdayRE = regexp.MustCompile(`(?i)^(?:mon|tues?|wed(?:nes)?|thu(?:rs)?|fri|sat(?:ur)?|sun)(?:day)?\b,?`)
	toRE      = regexp.MustCompile(`(?i)^(?:to|and|until|till|through)\b|^[–—-]`)
	fillRE    = regexp.MustCompile(`(?i)^(?:on|at|the|of)\b|^,`)

	windowRE = regexp.MustCompile(`(?i)\b(?:between|from)\s+`)
	// "It began failing at A, and this stopped at B" is "from A to B".
	beganRE = regexp.MustCompile(`(?i)\b(?:began|started)(?:\s+\w+ing)?\s+at\s+([^;]{4,80}?),?\s+and\s+(?:this|it|that)\s+(?:stopped|ended)\s+at\s+`)
	sinceRE = regexp.MustCompile(`(?i)\b(?:since|starting\s+(?:at|from|on)|beginning\s+(?:at|on)|started\s+at|began\s+at)\s+`)

	// The day a window is on, said just before it: "On December 17, between".
	leadDateRE = regexp.MustCompile(`(?i)(?:^|\bon\s+|\s)((?:(?:mon|tues?|wed(?:nes)?|thu(?:rs)?|fri|sat(?:ur)?|sun)(?:day)?,?\s+)?(?:` + months + `\s+\d{1,2}(?:st|nd|rd|th)?(?:,?\s+\d{4})?|\d{1,2}(?:st|nd|rd|th)?\s+` + months + `(?:,?\s+\d{4})?|\d{4}-\d{2}-\d{2})),?\s*$`)

	// A sentence that speaks of an effect on people or requests.
	effectRE = regexp.MustCompile(`(?i)\b(impact\w*|affect\w*|experienc\w*|errors?|fail\w*|unavailab\w*|degrad\w*|elevated|disrupt\w*|outages?|latency|unable|time[- ]?outs?|slow\w*|reject\w*|blocked|unreachable|missing|disappear\w*|down)\b`)
	// Words of a sentence about something else: planned work, or the
	// recovery, whose time is not a start.
	plannedRE  = regexp.MustCompile(`(?i)\b(maintenance|will be|will perform|planned|scheduled|expected|next update|provide (?:an|another) update)\b`)
	recoveryRE = regexp.MustCompile(`(?i)\b(normal\w*|resolved|recover\w*|restored|stable|mitigated|fixed|succeed\w*|operational|completed)\b`)
)

// Stated is the times people were affected as one text gives them.
type Stated struct {
	Start, End time.Time // End is zero when only the start is stated
	Sentence   string

	dated bool // the sentence names the day
}

// Impact reads the window people were affected in from a text the vendor
// posted. posted is when it first posted about the incident and resolved when
// it closed it, zero while it is open; the two place a time that carries no
// date and rule out one that cannot be true.
func Impact(text string, posted, resolved time.Time) (Stated, bool) {
	if posted.IsZero() {
		return Stated{}, false
	}

	var out Stated

	for _, sentence := range sentences(text) {
		if !effectRE.MatchString(sentence) || plannedRE.MatchString(sentence) || denied(sentence) {
			continue
		}

		told := beganRE.ReplaceAllString(sentence, "from ${1} to ")
		other := told // what is left of the sentence beside its windows

		for _, at := range windowRE.FindAllStringIndex(told, -1) {
			before, after := told[:at[0]], told[at[1]:]
			if aside(before) || ourWorkRE.MatchString(told) || fellRE.MatchString(told) {
				other = "" // times of something else

				continue
			}

			start, end, rest, ok := window(after, leadDate(before), posted)
			if !ok || !end.After(start) {
				// A window that is there and cannot be read may be the
				// incident's.
				if soon.MatchString(after) {
					return Stated{}, false
				}

				continue
			}

			named, right := days(told, at[0], start, end)
			if !right || !plain(told) || onsetRE.MatchString(before) && strings.EqualFold(told[at[0]:at[0]+7], "between") {
				return Stated{}, false
			}

			// Two different windows: which one is the incident's is not plain.
			if !out.Start.IsZero() && (!out.Start.Equal(start) || !out.End.Equal(end)) {
				return Stated{}, false
			}

			other = strings.Replace(other, told[at[0]:len(told)-len(rest)], " ", 1)
			out = Stated{Start: start, End: end, Sentence: sentence, dated: named}
		}

		// One more time in the sentence: the window may not be all of it.
		if out.Sentence == sentence && clockRE.MatchString(other) {
			return Stated{}, false
		}
	}

	if out.Start.IsZero() || !believed(out.Start, out.End, posted, resolved) || out.elsewhere(text) {
		return Stated{}, false
	}

	return out, true
}

// soon finds a clock time near the start of what follows "between" or
// "since".
var soon = regexp.MustCompile(`(?i)^.{0,40}?\b` + clockWord)

// ImpactSince reads the start alone: "Since 14:21 UTC, many requests are
// failing". A sentence that also speaks of a recovery is left: "back to
// normal since 08:46 UTC" is an end.
func ImpactSince(text string, posted, resolved time.Time) (Stated, bool) {
	if posted.IsZero() {
		return Stated{}, false
	}

	var out Stated

	for _, sentence := range sentences(text) {
		if !effectRE.MatchString(sentence) || plannedRE.MatchString(sentence) || recoveryRE.MatchString(sentence) || denied(sentence) ||
			easingRE.MatchString(sentence) || ourWorkRE.MatchString(sentence) || beenRE.MatchString(sentence) {
			continue
		}

		for _, at := range sinceRE.FindAllStringIndex(sentence, -1) {
			before, after := sentence[:at[0]], sentence[at[1]:]
			if aside(before + sentence[at[0]:at[1]]) {
				continue
			}

			toks, rest := lex(after, false)

			start, ok := moment(toks, token{}, posted)
			if ok = ok && !unknownZone(toks, rest); !ok {
				if soon.MatchString(after) {
					return Stated{}, false
				}

				continue
			}

			named, right := days(sentence, at[0], start, time.Time{})
			if !right || !plain(sentence) || clockRE.MatchString(before) || clockRE.MatchString(rest) {
				return Stated{}, false
			}

			if !believed(start, time.Time{}, posted, resolved) {
				continue
			}

			if !out.Start.IsZero() && !out.Start.Equal(start) {
				return Stated{}, false
			}

			out = Stated{Start: start, Sentence: sentence, dated: named}
		}
	}

	if out.Start.IsZero() || out.elsewhere(text) {
		return Stated{}, false
	}

	return out, true
}

// elsewhere reports whether the sentence of the times names no day and
// another one of the text names a day that is not theirs: "This happened
// yesterday. Requests failed between ...".
func (s *Stated) elsewhere(text string) bool {
	if s.dated {
		return false
	}

	_, same := days(text, 0, s.Start, s.End)

	return !same || relativeRE.MatchString(text)
}

// believed reports whether the times can be true of an incident first posted
// at posted and closed at resolved.
func believed(start, end, posted, resolved time.Time) bool {
	switch {
	case start.After(posted.Add(postedSlack)), posted.Sub(start) > longestBefore:
		return false
	case end.IsZero():
		return resolved.IsZero() || start.Before(resolved)
	case !end.After(start):
		return false
	case !resolved.IsZero() && end.After(resolved.Add(resolvedSlack)):
		return false
	}

	return true
}

// lex reads the tokens a run of times is made of, up to the first word that
// is none of them. With one set, a second window in brackets is read too.
func lex(s string, brackets bool) (toks []token, rest string) {
	depth := 0

	for {
		s = strings.TrimLeft(s, " \t\n\u00a0")

		var t token

		switch {
		case s == "":
			return toks, s
		case zoneRE.MatchString(s):
			m := zoneRE.FindString(s)
			t = token{kind: tokZone, zone: strings.ToUpper(m), length: len(m)}
		case isoRE.MatchString(s):
			m := isoRE.FindStringSubmatch(s)
			y, _ := strconv.Atoi(m[1])
			mo, _ := strconv.Atoi(m[2])
			d, _ := strconv.Atoi(m[3])
			t = token{kind: tokDate, year: y, month: time.Month(mo), day: d, length: len(m[0])}
		case monthDay.MatchString(s):
			m := monthDay.FindStringSubmatch(s)
			t = dateToken(m[1], m[2], m[3], len(m[0]))
		case dayMonth.MatchString(s):
			m := dayMonth.FindStringSubmatch(s)
			t = dateToken(m[2], m[1], m[3], len(m[0]))
		case timeRE.MatchString(s):
			m := timeRE.FindStringSubmatch(s)
			t = clockToken(m[1], m[2], m[3], len(m[0]))
		case hourRE.MatchString(s):
			m := hourRE.FindStringSubmatch(s)
			t = clockToken(m[1], "00", m[2], len(m[0]))
		case weekdayRE.MatchString(s):
			t = token{kind: tokFill, length: len(weekdayRE.FindString(s))}
		case s[0] == '/':
			t = token{kind: tokSlash, length: 1}
		case s[0] == '(' && brackets && depth == 0:
			depth++
			t = token{kind: tokOpen, length: 1}
		case s[0] == ')' && depth == 1:
			t = token{kind: tokClose, length: 1}

			return append(toks, t), s[1:]
		case toRE.MatchString(s):
			m := toRE.FindString(s)
			t = token{kind: tokTo, and: strings.EqualFold(m, "and"), length: len(m)}
		case fillRE.MatchString(s):
			t = token{kind: tokFill, length: len(fillRE.FindString(s))}
		default:
			return toks, s
		}

		if t.length == 0 { // a day or an hour no calendar or clock shows
			return toks, s
		}

		toks = append(toks, t)
		s = s[t.length:]
	}
}

func dateToken(month, day, year string, length int) token {
	m := monthOf(month)
	d, _ := strconv.Atoi(day)
	y, _ := strconv.Atoi(year)

	if m == 0 || d < 1 || d > 31 {
		return token{}
	}

	return token{kind: tokDate, year: y, month: m, day: d, length: length}
}

func monthOf(s string) time.Month {
	if len(s) < 3 {
		return 0
	}

	at := strings.Index("janfebmaraprmayjunjulaugsepoctnovdec", strings.ToLower(s[:3]))
	if at < 0 || at%3 != 0 {
		return 0
	}

	return time.Month(at/3 + 1)
}

func clockToken(hour, minute, half string, length int) token {
	h, _ := strconv.Atoi(hour)
	m, _ := strconv.Atoi(minute)
	half = strings.ToLower(half)

	if m > 59 || h > 23 || (half != "" && (h < 1 || h > 12)) {
		return token{}
	}

	if half != "" {
		h %= 12
		if half == "p" {
			h += 12
		}
	}

	return token{
		kind: tokTime, clock: time.Duration(h)*time.Hour + time.Duration(m)*time.Minute, half: half, length: length,
		day24: half == "" && (h == 0 || h > 12 || hour[0] == '0'),
	}
}

// leadDate is the day said just before a window, or no token.
func leadDate(before string) token {
	m := leadDateRE.FindStringSubmatch(before)
	if m == nil {
		return token{}
	}

	toks, _ := lex(m[1], false)
	for _, t := range toks {
		if t.kind == tokDate {
			return t
		}
	}

	return token{}
}

// said is one way a moment is given: a time, and a zone and a day when the
// vendor gives them there.
type said struct {
	clock, zone, date token
	hasClock          bool
}

// window reads "A to B" off the start of s, and returns what follows it.
func window(s string, lead token, posted time.Time) (start, end time.Time, rest string, ok bool) {
	toks, rest := lex(s, true)
	if unknownZone(toks, rest) {
		return start, end, rest, false
	}

	for i, t := range toks {
		if t.kind != tokOpen {
			continue
		}

		// The same window in another zone, in brackets after it. UTC there
		// is taken before local time. Two that differ are not plain.
		inner := toks[i+1:]
		if n := len(inner); n > 0 && inner[n-1].kind == tokClose {
			if a, b, good := span(inner[:n-1], token{}, posted); good {
				c, d, also := span(toks[:i], lead, posted)

				return a, b, rest, !also || a.Equal(c) && b.Equal(d)
			}
		}

		toks = toks[:i]

		break
	}

	start, end, ok = span(toks, lead, posted)

	return start, end, rest, ok
}

// abroad is a zone that is not known here, or a place's own time, after a
// clock time.
var abroad = regexp.MustCompile(`^(?:[A-Z]{2,5}\b|(?i:local|your|their)\b|[-+−]\s?\d)`)

// unknownZone reports whether the last time read is followed by a zone that
// was not: the zone of another time may not be taken for it.
func unknownZone(toks []token, rest string) bool {
	return len(toks) > 0 && toks[len(toks)-1].kind == tokTime && abroad.MatchString(strings.TrimLeft(rest, " ("))
}

// span reads two moments with a "to" between them. Where they are given in
// more zones than one, all must say the same moments.
func span(toks []token, lead token, posted time.Time) (start, end time.Time, ok bool) {
	cut := -1

	for i, t := range toks {
		if t.kind == tokTo {
			if cut < 0 {
				cut = i

				continue
			}

			// "from A to B and ..." ends at the second one, unless one more
			// time follows.
			if !t.and || slices.ContainsFunc(toks[i:], func(t token) bool { return t.kind == tokTime }) {
				return start, end, false
			}

			toks = toks[:i]

			break
		}
	}

	if cut < 0 {
		return start, end, false
	}

	as, bs := ways(toks[:cut]), ways(toks[cut+1:])
	dated := false

	for _, zone := range zonesOf(as, bs) {
		a, okA := pick(as, zone)
		b, okB := pick(bs, zone)

		if !okA || !okB {
			continue
		}

		from, to, good := between(a, b, lead, posted)
		if !good {
			continue
		}

		day := lead.day != 0 || a.date.day != 0 || b.date.day != 0

		switch {
		case !ok:
			start, end, ok, dated = from, to, true, day
		case !sameMoment(from, start, day == dated) || !sameMoment(to, end, day == dated):
			return time.Time{}, time.Time{}, false
		case day && !dated:
			start, end, dated = from, to, true
		}
	}

	return start, end, ok
}

// sameMoment reports whether two readings are one moment, or, where only one of
// them came with a day, the same time of some day.
func sameMoment(a, b time.Time, alike bool) bool {
	return a.Equal(b) || !alike && a.Sub(b)%(24*time.Hour) == 0
}

// zonesOf is the zones that moments are given in, UTC first, then "" for the
// first way of each.
func zonesOf(lists ...[]said) []string {
	out := []string{"UTC", "GMT", "GMT+0"}

	for _, list := range lists {
		for _, s := range list {
			if z := s.zone.zone; z != "" && !slices.Contains(out, z) {
				out = append(out, z)
			}
		}
	}

	return append(out, "")
}

// ways splits the tokens of one moment into the ways it is given.
func ways(toks []token) []said {
	var out []said

	cur := said{}

	push := func() {
		if cur.hasClock {
			out = append(out, cur)
		}

		cur = said{}
	}

	for _, t := range toks {
		switch t.kind {
		case tokSlash:
			push()
		case tokTime:
			if cur.hasClock {
				return nil // two times for one moment
			}

			cur.clock, cur.hasClock = t, true
		case tokZone:
			cur.zone = t
		case tokDate:
			cur.date = t
		}
	}

	push()

	return out
}

// pick is the way given in a zone; with "" the first way there is.
func pick(list []said, zone string) (said, bool) {
	for _, s := range list {
		if zone == "" || s.zone.zone == zone {
			return s, true
		}
	}

	// "between 14:21 and 15:44 UTC": the zone is said once, for both.
	if len(list) == 1 && list[0].zone.zone == "" {
		return list[0], true
	}

	return said{}, false
}

// between places two moments of one window.
func between(a, b said, lead token, posted time.Time) (start, end time.Time, ok bool) {
	if a.zone.zone == "" {
		a.zone = b.zone
	}

	if b.zone.zone == "" {
		b.zone = a.zone
	}

	if !a.clock.day24 && !b.clock.day24 && a.clock.half == "" && b.clock.half == "" && american(a.zone.zone, b.zone.zone) {
		return start, end, false
	}

	// "6:02 and 7:01 PM": the half of the day is said once. "11:50 to 1:10
	// PM" is left: the first could be either.
	if a.clock.half != b.clock.half {
		if a.clock.half != "" || b.clock.half != "p" || a.clock.clock < time.Hour || a.clock.clock >= 12*time.Hour || a.clock.clock+12*time.Hour > b.clock.clock {
			return start, end, false
		}

		a.clock.clock += 12 * time.Hour
	}

	if lead.day != 0 {
		if a.date.day == 0 {
			a.date = lead
		}
	}

	switch {
	case a.date.day != 0:
		start, ok = place(a.clock, a.zone.zone, a.date, posted)
		if !ok {
			return start, end, false
		}

		if b.date.day != 0 {
			end, ok = place(b.clock, b.zone.zone, b.date, posted)

			return start, end, ok && end.After(start)
		}

		end, ok = follow(start, b.clock, b.zone.zone)

		return start, end, ok
	case b.date.day != 0:
		// "21:45 to 22:11 UTC on November 2": the day is the end's, and the
		// start's too unless that would put it after the end.
		if end, ok = place(b.clock, b.zone.zone, b.date, posted); !ok {
			return start, end, false
		}

		start, ok = place(a.clock, a.zone.zone, b.date, posted)
		if ok && !start.Before(end) {
			start = start.Add(-24 * time.Hour)
		}

		return start, end, ok
	}

	if start, ok = nearest(a.clock, a.zone.zone, posted); !ok {
		return start, end, false
	}

	end, ok = follow(start, b.clock, b.zone.zone)

	return start, end, ok
}

// american reports whether a zone is one of the United States, where "2:15"
// may be the afternoon.
func american(zones ...string) bool {
	return slices.ContainsFunc(zones, func(z string) bool { return z != "UTC" && z != "GMT" && z != "GMT+0" })
}

// moment is one moment on its own: "14:21 UTC", "13 November 2026 17:20 UTC".
func moment(toks []token, lead token, posted time.Time) (time.Time, bool) {
	for i, t := range toks {
		if t.kind == tokTo {
			return time.Time{}, false // a window, which Impact reads
		}

		if t.kind == tokOpen || t.kind == tokClose {
			toks = toks[:i]

			break
		}
	}

	list := ways(toks)

	var (
		out          time.Time
		found, dated bool
	)

	for _, zone := range zonesOf(list) {
		s, ok := pick(list, zone)
		if !ok || s.zone.zone == "" || !s.clock.day24 && s.clock.half == "" && american(s.zone.zone) {
			continue
		}

		if s.date.day == 0 {
			s.date = lead
		}

		var at time.Time

		day := s.date.day != 0
		if day {
			at, ok = place(s.clock, s.zone.zone, s.date, posted)
		} else {
			at, ok = nearest(s.clock, s.zone.zone, posted)
		}

		switch {
		case !ok:
		case !found:
			out, found, dated = at, true, day
		case !sameMoment(at, out, day == dated):
			return time.Time{}, false
		case day && !dated:
			out, dated = at, true
		}
	}

	return out, found
}

// zoneAt is the zone a name means on a day. "PST" said on a day the Pacific
// coast is on summer time is a slip that could be read either way, so it
// means nothing then.
func zoneAt(name string, day time.Time) (*time.Location, bool) {
	place, abbr := "", ""

	switch name {
	case "UTC", "GMT", "GMT+0":
		return time.UTC, true
	case "PT", "US/PACIFIC":
		place = "America/Los_Angeles"
	case "PST", "PDT":
		place, abbr = "America/Los_Angeles", name
	case "ET", "US/EASTERN":
		place = "America/New_York"
	case "EST", "EDT":
		place, abbr = "America/New_York", name
	default:
		return nil, false
	}

	loc, err := time.LoadLocation(place)
	if err != nil {
		return nil, false
	}

	if now, _ := day.In(loc).Zone(); abbr != "" && now != abbr {
		return nil, false
	}

	return loc, true
}

// on is a clock time on a day in a named zone.
func on(clock token, zone string, y int, m time.Month, d int) (time.Time, bool) {
	loc, ok := zoneAt(zone, time.Date(y, m, d, 12, 0, 0, 0, time.UTC).Add(clock.clock))
	if !ok {
		return time.Time{}, false
	}

	at := time.Date(y, m, d, int(clock.clock/time.Hour), int(clock.clock%time.Hour/time.Minute), 0, 0, loc)
	if at.In(loc).Day() != d {
		return time.Time{}, false // 31 November
	}

	return at.UTC(), true
}

// place puts a time on a stated day. A day with no year is the one nearest
// the vendor's first post.
func place(clock token, zone string, date token, posted time.Time) (time.Time, bool) {
	if date.year != 0 {
		return on(clock, zone, date.year, date.month, date.day)
	}

	var best time.Time

	for y := posted.Year() - 1; y <= posted.Year()+1; y++ {
		at, ok := on(clock, zone, y, date.month, date.day)
		if ok && (best.IsZero() || at.Sub(posted).Abs() < best.Sub(posted).Abs()) {
			best = at
		}
	}

	return best, !best.IsZero()
}

// nearest puts a time with no day on the day that brings it nearest the
// vendor's first post.
func nearest(clock token, zone string, posted time.Time) (time.Time, bool) {
	loc, ok := zoneAt(zone, posted)
	if !ok {
		return time.Time{}, false
	}

	var best time.Time

	local := posted.In(loc)

	for d := -1; d <= 1; d++ {
		day := local.AddDate(0, 0, d)

		at, ok := on(clock, zone, day.Year(), day.Month(), day.Day())
		if ok && (best.IsZero() || at.Sub(posted).Abs() < best.Sub(posted).Abs()) {
			best = at
		}
	}

	return best, !best.IsZero()
}

// follow is the next time a clock shows after start.
func follow(start time.Time, clock token, zone string) (time.Time, bool) {
	loc, ok := zoneAt(zone, start)
	if !ok {
		return time.Time{}, false
	}

	for d := 0; d <= 1; d++ {
		day := start.In(loc).AddDate(0, 0, d)

		at, ok := on(clock, zone, day.Year(), day.Month(), day.Day())
		if ok && at.After(start) {
			return at, true
		}
	}

	return time.Time{}, false
}

// sentences cuts a text at the ends of its sentences and lines. A full stop
// inside a number or a name ("5.2", "claude.ai", "p.m. PT") ends none.
func sentences(text string) []string {
	var out []string

	for _, line := range strings.Split(text, "\n") {
		from := 0

		for i := 0; i < len(line); i++ {
			if c := line[i]; c != '.' && c != '!' && c != '?' {
				continue
			}

			if i+2 >= len(line) || line[i+1] != ' ' || (line[i+2] >= 'a' && line[i+2] <= 'z') {
				continue
			}

			out = append(out, strings.TrimSpace(line[from:i+1]))
			from = i + 1
		}

		if rest := strings.TrimSpace(line[from:]); rest != "" {
			out = append(out, rest)
		}
	}

	return out
}

// readImpact fills in when people were affected from the incident's updates.
// The words of a closed incident's last updates are read first: an earlier
// one may name a window the vendor was still looking into. Only the start is
// read from an update posted while it was open.
func (i *Incident) readImpact() {
	if i.Maintenance || !i.ImpactStart.IsZero() {
		return
	}

	for n := len(i.Updates) - 1; n >= 0; n-- {
		u := i.Updates[n]
		if u.State != "" && !closing(u.State) {
			continue
		}

		if u.State == "" && i.Open() {
			continue
		}

		if s, ok := Impact(u.Text, i.PostedAt, i.ResolvedAt); ok && !i.Open() && i.oneDay(s, u) {
			i.ImpactStart, i.ImpactEnd, i.ImpactFrom, i.ImpactText = s.Start, s.End, FromText, s.Sentence

			return
		}
	}

	for n := len(i.Updates) - 1; n >= 0; n-- {
		if s, ok := ImpactSince(i.Updates[n].Text, i.PostedAt, i.ResolvedAt); ok && i.oneDay(s, i.Updates[n]) {
			i.ImpactStart, i.ImpactEnd, i.ImpactFrom, i.ImpactText = s.Start, time.Time{}, FromText, s.Sentence

			return
		}
	}
}

// oneDay reports whether a clock time with no day can only be the one that was
// read. By the time of an update posted a day later the clock has shown it
// twice.
func (i *Incident) oneDay(s Stated, u Update) bool {
	told := u.At
	if told.IsZero() || (!i.Open() && told.After(i.ResolvedAt)) {
		told = i.ResolvedAt
	}

	return s.dated || told.Before(s.Start.Add(24*time.Hour))
}
