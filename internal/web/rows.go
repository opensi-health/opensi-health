package web

import (
	"strings"
	"time"
	"unicode"

	"github.com/opensi-health/opensi-health/internal/incident"
)

// byPageNote is said of an incident read from a shared status page before
// the page was split by product, in place of "From the official page"
// (LeadNote).
const byPageNote = "From the shared page; product not known"

// rowTitleMax is how many characters of an incident's title a list shows.
const rowTitleMax = 80

// IncidentLine is what a row of an incident list says of the incident: what
// it was, and when, for how long, how bad and whether it is over.
//
//	Elevated errors for multiple models
//	7 Dec 07:30 UTC · 49 min · Partial outage · Resolved
type IncidentLine struct {
	Title string // the provider's title, or the first clause of our summary
	// Posted is the provider's own title when it is not in English (a
	// Chinese title from DeepSeek's page): Title is then our summary in
	// English, and Posted is shown beside it as the page gave it, in Lang.
	Posted, Lang string
	Facts        string // the whole line as it reads, "(as posted)" included
	// When is the line up to the duration and Rest what follows the
	// duration's label, for the row, which sets the label apart.
	When, Rest string
	// AsPosted is set when the duration runs from when the provider posted
	// the incident to when it marked it resolved (I36).
	AsPosted bool
}

// RowLine is the line of an incident in a list. The title is the one the
// provider's page gave it; an incident we measured, or one the page did not
// name, has the first clause of its summary instead. Either is cut at
// rowTitleMax characters. The start is in UTC, with the year only when it is
// not this one. The duration is the one the pages show (I36): for an
// incident read from the official page, the window of impact the provider
// stated, or else its posted-to-resolved time followed by "(as posted)".
// "Resolved" is said of a closed incident; an open one has its own mark
// beside the line.
func RowLine(inc *incident.Incident, now time.Time) IncidentLine {
	title, posted, lang := inc.Detail.OfficialTitle, "", ""
	if title != "" && hasHan(title) {
		// We do not translate a provider's words: the row says in English
		// what we know, and shows theirs as posted.
		what := "degraded service"
		if sev := strings.ToLower(inc.Severity.Label()); strings.HasSuffix(sev, "outage") {
			what = "a " + sev
		}

		title, posted, lang = "The official "+inc.ServiceName+" status page reported "+what, cut(title, rowTitleMax), "zh"
	}

	if title == "" {
		title = firstClause(Summary(inc, now))
	}

	title = cut(title, rowTitleMax)

	start := inc.StartedAt.UTC()

	layout := "2 Jan 15:04 UTC"
	if start.Year() != now.UTC().Year() {
		layout = "2 Jan 2006 15:04 UTC"
	}

	severity := inc.Severity.Label()
	if m := inc.Detail.Model; m != "" && !strings.Contains(title, m) {
		severity += " on " + m
	}

	l := IncidentLine{Title: title, Posted: posted, Lang: lang}

	// One already open, or a long-running event still open, says since when
	// from the provider, and no duration.
	if inc.Detail.AlreadyOpen || (inc.Detail.LongRunning && inc.Open()) {
		l.When = startNote(inc, func(t time.Time) string { return listDay(t, now) })
	} else {
		if inc.Detail.LongRunning {
			start, _ = inc.Began()
			start = start.UTC()

			if start.Year() != now.UTC().Year() {
				layout = "2 Jan 2006 15:04 UTC"
			}
		}

		l.When, l.AsPosted = start.Format(layout)+" · "+incident.Human(inc.ShownDuration(now)), inc.AsPosted()
	}

	l.Rest = " · " + severity
	if !inc.Open() {
		l.Rest += " · Resolved"
	}

	l.Facts = l.When
	if l.AsPosted {
		l.Facts += " " + asPosted
	}

	l.Facts += l.Rest

	return l
}

// asPosted follows the duration of an incident in a list when the duration
// runs from when the provider posted it to when it marked it resolved.
const asPosted = "(as posted)"

// firstClause is a summary up to its first full stop or semicolon.
func firstClause(s string) string {
	for _, sep := range []string{"; ", ". "} {
		if i := strings.Index(s, sep); i > 0 {
			s = s[:i]
		}
	}

	return strings.TrimRight(strings.TrimSpace(s), ".;")
}

// cut shortens s to at most n characters, ending with an ellipsis when it
// was cut.
func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}

	return strings.TrimRight(string(r[:n-1]), " ,;:·-") + "…"
}

// hasHan reports whether a text holds Chinese characters.
func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}

	return false
}
