package incident

import (
	"strings"
	"time"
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

// alreadyLines are the first timeline lines of an incident that was already
// open when we started watching.
func alreadyLines(inc *Incident) []Entry {
	text := officialAlreadyLine + strings.ToLower(inc.Severity.Label()) + " when we started watching"
	if inc.Detail.OfficialTitle != "" {
		text += ": " + inc.Detail.OfficialTitle
	}

	out := []Entry{{At: inc.StartedAt, Text: text + ".", Tone: ToneOfficial}}

	if at := inc.Detail.VendorStarted; !at.IsZero() {
		out = append(out, Entry{
			At: inc.StartedAt, Text: "The provider gives " + at.UTC().Format(stampFormat) + " as the start.", Tone: ToneOfficial,
		})
	}

	return out
}

const officialAlreadyLine = "The official status page already reported "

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
		case strings.HasPrefix(e.Text, resolvedLine):
			e.Text = resolvedText(inc, now)
		}

		lines = append(lines, e)
	}

	inc.Detail.Timeline = lines
	inc.Summary = Summarise(inc, now)
}

// resolvedLine starts the timeline line that closes an incident.
const resolvedLine = "Resolved after 10 calm minutes."

func resolvedText(inc *Incident, now time.Time) string {
	if !inc.HasDuration() {
		return resolvedLine
	}

	return resolvedLine + " Total " + inc.DurationText(now) + "."
}
