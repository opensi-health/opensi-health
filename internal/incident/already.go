package incident

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// FirstReadWindow is how soon after our first reading of a service its page
// must report a problem for the incident to count as already open then.
const FirstReadWindow = 15 * time.Minute

// openedLine starts the timeline line that says when we opened an incident.
// One that was already open has no such line: we did not see it open.
const openedLine = "Incident opened"

// dayFormat and stampFormat write the dates and times of a text.
const (
	dayFormat   = "2 Jan 2006"
	stampFormat = "2 Jan 2006, 15:04 UTC"
)

// What the page showed at our first reading: an incident it lists, or no more
// than a problem.
const (
	alreadyListed   = "The official status page already listed an incident when we started watching"
	alreadyReported = "The official status page already reported a problem when we started watching"
)

// What it shows at the first reading without the problem.
const (
	noLongerListed = "The official status page no longer lists this incident as open."
	noLongerBad    = "The official status page reports no problem any more."
)

// alreadyLines are the first timeline lines of an incident that was already
// open when we started watching.
func alreadyLines(inc *Incident) []Entry {
	text := alreadyReported
	if inc.Listed() {
		text = alreadyListed
	}

	if inc.Detail.OfficialTitle != "" {
		text += ": “" + inc.Detail.OfficialTitle + "”"
	}

	text += ". " + inc.ShownLine()

	out := []Entry{{At: inc.StartedAt, Text: text, Tone: ToneOfficial}}

	if at := inc.Detail.VendorStarted; !at.IsZero() {
		out = append(out, Entry{
			At: inc.StartedAt, Text: "The provider gives " + at.UTC().Format(stampFormat) + " as the start.", Tone: ToneOfficial,
		})
	}

	return out
}

// MarkAlreadyOpen puts right an incident stored before AlreadyOpen was
// recorded: the provider's page reported it at our first reading, and gives
// vendorStarted as its start. Its texts no longer date it from our reading.
func MarkAlreadyOpen(inc *Incident, vendorStarted, now time.Time) {
	inc.Detail.Source = SourceOfficial
	inc.Detail.AlreadyOpen = true
	inc.Detail.VendorStarted = vendorStarted.UTC()

	lines := alreadyLines(inc)

	for i, e := range inc.Detail.Timeline {
		switch {
		case i == 0 && strings.HasPrefix(e.Text, officialFirstLine), strings.HasPrefix(e.Text, openedLine):
			continue
		case strings.HasPrefix(e.Text, calmLine), strings.HasPrefix(e.Text, quietLine):
			e.Text = resolvedText(inc, now)
		}

		lines = append(lines, e)
	}

	inc.Detail.Timeline = lines
	inc.Summary = Summarise(inc, now)
}

// quietLine and measuredLine say how an incident closed, one read from the
// provider's page and one we measured. calmLine is what texts stored before
// them have.
var (
	quietLine = "Resolved: the official status page has shown no problem for " + Human(ResolveAfter) + "."
	// callsLine and goneCalls close one our checks still find a problem after. The page may not have
	// been read since, so it says no length of time.
	callsLine    = "Resolved: the official status page reported no problem, and our checks still find one."
	goneCalls    = "Resolved: the official status page no longer listed it, and our checks still find a problem."
	measuredLine = "Closed: our checks have found no problem for " + Human(ResolveAfter) + "."
	goneLine     = "Resolved: the official status page has not listed it as open for " + Human(ResolveAfter) + "."
)

const (
	calmLine = "Resolved after 10 calm minutes."
	ownEnd   = " The end is our own reading."
)

// resolvedText is the timeline line, written at the time at, that closes an
// incident once nothing was wrong for ResolveAfter. The incident ended when
// that time began, so the line says which of the two is its end.
func resolvedText(inc *Incident, at time.Time) string {
	if !inc.HasDuration() {
		return closedText(inc, at)
	}

	return closedText(inc, at) + " Total " + inc.DurationText(at) + "."
}

func closedText(inc *Incident, at time.Time) string {
	switch {
	case !inc.FromOfficial():
		return measuredLine
	case inc.Detail.StillBy == StillCalls && inc.Detail.DurationSource == DurationRead:
		return callsLine + endTaken(inc, at, "our first reading with no problem on the status page")
	case inc.Detail.StillBy == StillCalls:
		return callsLine
	case inc.Detail.DurationSource == DurationRead:
		return quietLine + endTaken(inc, at, "our first reading with no problem")
	}

	return quietLine
}

// endTaken says which time is the end of an incident whose page gave none.
func endTaken(inc *Incident, at time.Time, what string) string {
	end, layout := inc.ResolvedAt.UTC(), "15:04 UTC"
	if end.Format(dayFormat) != at.UTC().Format(dayFormat) {
		layout = stampFormat
	}

	return " We take " + end.Format(layout) + ", " + what + ", as the end."
}

// reclose puts right the closing line of a stored incident, and reports
// whether it changed one: "10 calm minutes", and an end that is "our own
// reading" without the time of it. A line that closed an earlier stretch of
// an incident opened again since is not given the end of the last one.
func reclose(inc *Incident) bool {
	if inc.Open() {
		return false
	}

	changed := false
	lines := slices.Clone(inc.Detail.Timeline)

	for i, e := range lines {
		text := e.Text

		switch {
		case strings.HasPrefix(text, calmLine) && e.At.Before(inc.Detail.ReopenedAt) && inc.FromOfficial():
			text = quietLine + totalOf(text)
		case strings.HasPrefix(text, calmLine):
			text = closedText(inc, e.At) + totalOf(text)
		case strings.HasPrefix(text, goneLine+ownEnd) && !e.At.Before(inc.Detail.ReopenedAt):
			text = goneLine + endTaken(inc, e.At, "when it was first gone") + totalOf(text)
		default:
			continue
		}

		lines[i].Text, changed = text, true
	}

	inc.Detail.Timeline = lines

	return changed
}

// acknowledgedLine says of a measured incident that the page reports it too,
// and acknowledgedQuote gives what was taken for the page's words.
const (
	acknowledgedLine  = "Official status page acknowledges the problem."
	acknowledgedQuote = "Official status page acknowledges: "
)

// idsKept is when every incident a page lists had come to be kept under the
// page's own id. One with none that opened later with a title quoted was opened
// from what was stored before a restart.
var idsKept = time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)

// quotedTitle is the sentence that quotes a title as an incident the page
// lists: of the service, or of another product of the page.
var quotedTitle = regexp.MustCompile(` (lists|listed) an incident( on another [^“”]+ product)?: “([^”]*)”\.`)

// unquote takes back a title that the page never gave. After a restart our own
// words for its state ("Partial outage") were taken for one, and the incident
// said that the page listed it.
func unquote(inc *Incident) bool {
	d := &inc.Detail
	changed := retext(inc, func(s string) string {
		if said, ok := strings.CutPrefix(s, acknowledgedQuote); ok && probe.OwnWords(strings.TrimSuffix(said, ".")) {
			return acknowledgedLine
		}

		return s
	})

	if !probe.OwnWords(d.OfficialTitle) || len(d.Timeline) == 0 {
		return changed
	}

	// Opened with the title after a colon, or quoted while an incident the
	// page named could still have no id: the page did name it so.
	first := d.Timeline[0].Text
	if strings.Contains(first, ": "+d.OfficialTitle+".") ||
		strings.Contains(first, "“") && (inc.StartedAt.Before(idsKept) || !strings.Contains(first, "“"+d.OfficialTitle+"”")) {
		return changed
	}

	return Unname(inc) || changed
}

// Unname takes back the title of an incident read from a page that names none,
// and reports whether it changed something. One under an id of the page, or
// with the page's headline, is left as it is.
func Unname(inc *Incident) bool {
	d := &inc.Detail
	if d.VendorID != "" || d.Headline != "" {
		return false
	}

	changed := retext(inc, func(s string) string {
		if strings.HasPrefix(s, acknowledgedQuote) {
			return acknowledgedLine
		}

		return s
	})

	title := d.OfficialTitle
	if !inc.FromOfficial() || title == "" {
		return changed
	}

	d.OfficialTitle = ""

	retext(inc, func(s string) string {
		s = quotedTitle.ReplaceAllStringFunc(s, func(m string) string {
			found := quotedTitle.FindStringSubmatch(m)
			if found[3] != title {
				return m
			}

			reports := " reports"
			if found[1] == "listed" {
				reports = " reported"
			}

			return reports + " a problem" + found[2] + "."
		})

		// The first line of one that opened so, or was open when we started.
		for _, line := range []string{alreadyListed, alreadyReported} {
			s = strings.Replace(s, line+": “"+title+"”.", alreadyReported+".", 1)
		}

		return strings.Replace(s, officialListsLine+"“"+title+"”.", officialFirstLine+"a problem.", 1)
	})
	unstart(inc)

	return true
}

// unstart takes back the start of an incident the page did not name: it gave
// none, and what was kept as its own is the time of our reading.
func unstart(inc *Incident) {
	if inc.Detail.VendorStarted.IsZero() {
		return
	}

	inc.Detail.VendorStarted = time.Time{}
	inc.Detail.Timeline = slices.DeleteFunc(inc.Detail.Timeline, func(e Entry) bool {
		return strings.HasPrefix(e.Text, "The provider gives ") && strings.HasSuffix(e.Text, " as the start.")
	})

	at := inc.ResolvedAt
	if inc.Open() {
		at = time.Now()
	}

	inc.Summary = Summarise(inc, at)
}

// unlist puts right the stored lines that say of an incident the page never
// listed as one (Listed) that it did, and reports whether it changed one.
func unlist(inc *Incident) bool {
	if !inc.FromOfficial() || inc.Listed() || inc.Detail.StillBad {
		return false
	}

	changed := false
	lines := slices.Clone(inc.Detail.Timeline)

	for i, e := range lines {
		text := e.Text

		switch {
		case strings.HasPrefix(text, alreadyListed):
			text = alreadyReported + strings.TrimPrefix(text, alreadyListed)
		case text == noLongerListed:
			text = noLongerBad
		case strings.HasPrefix(text, goneLine) && !inc.Open():
			text = closedText(inc, e.At) + totalOf(text)
		default:
			continue
		}

		lines[i].Text, changed = text, true
	}

	inc.Detail.Timeline = lines

	return changed
}

// retotal gives the stored texts of a closed incident the length its page
// shows, and reports whether it changed one: they were written when seconds
// that no page shows were counted.
func retotal(inc *Incident) bool {
	if inc.Open() || !inc.HasDuration() {
		return false
	}

	long, changed := inc.DurationText(inc.ResolvedAt), false

	// A measured incident's summary is kept as it was written.
	const lasted = "he incident lasted "
	if i := strings.Index(inc.Summary, lasted); i >= 0 {
		head, rest := inc.Summary[:i+len(lasted)], inc.Summary[i+len(lasted):]
		if old, tail, ok := strings.Cut(rest, "."); ok && old != long {
			inc.Summary, changed = head+long+"."+tail, true
		}
	}

	// The last closing line: one before it closed an earlier period.
	for i, e := range slices.Backward(inc.Detail.Timeline) {
		total := totalOf(e.Text)
		if total == "" || !strings.HasPrefix(e.Text, "Resolved") && !strings.HasPrefix(e.Text, measuredLine) {
			continue
		}

		if want := " Total " + long + "."; total != want {
			inc.Detail.Timeline = slices.Clone(inc.Detail.Timeline)
			inc.Detail.Timeline[i].Text, changed = strings.TrimSuffix(e.Text, total)+want, true
		}

		break
	}

	return changed
}

// totalOf is the " Total 25 min." that ends a closing line, or "".
func totalOf(line string) string {
	if i := strings.Index(line, " Total "); i >= 0 {
		return line[i:]
	}

	return ""
}
