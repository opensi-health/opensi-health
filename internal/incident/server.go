package incident

import (
	"slices"
	"strconv"
	"strings"
)

// The texts of an incident our own checks found. serverBack and serverLine
// are of checks that the API server answers (Incident.ServerCheck).
var measuredOpened = "Incident opened: our checks showed a problem on " + strconv.Itoa(OpenAfter) + " readings in a row."

const serverBack = "Its API server answers our checks again."

func serverLine(region string) string {
	return "Our checks" + from(region) + " get no good answer from its API server."
}

// ofChecks says a share of our checks: "Nearly all of our checks failed at
// the worst point".
func ofChecks(share string) string {
	share = strings.TrimSuffix(strings.TrimSuffix(share, " of our"), " of")

	return share + " of our checks failed at the worst point"
}

// What the same texts were before.
const (
	probesSee       = "Our probes see "
	rateRecovering  = "Success rate recovering."
	requestsFailed  = " requests failed at the worst point"
	resolvedOurs    = "Resolved: our checks have found no problem"
	closedOurs      = "Closed: our checks have found no problem"
	openedAfter     = "Incident opened after "
	openedByWindows = " bad windows in a row."
)

// recheck puts right the stored texts of an incident our own checks found:
// one that names no failing model was found by the checks of its API server,
// and is told as that. It reports whether it changed anything.
func recheck(inc *Incident) bool {
	if inc.FromOfficial() || len(inc.Detail.Timeline) == 0 {
		return false
	}

	changed := false
	lines := slices.Clone(inc.Detail.Timeline)

	if first := lines[0].Text; !inc.Detail.Reach && len(inc.Detail.Models) == 0 && strings.HasPrefix(first, probesSee) && !strings.Contains(first, " on ") {
		inc.Detail.Reach, changed = true, true
	}

	for i, e := range lines {
		text := e.Text

		switch {
		case strings.HasPrefix(text, openedAfter) && strings.HasSuffix(text, openedByWindows):
			text = measuredOpened
		case strings.HasPrefix(text, resolvedOurs):
			text = closedOurs + strings.TrimPrefix(text, resolvedOurs)
		case !inc.ServerCheck():
		case strings.HasPrefix(text, probesSee):
			region := ""
			if len(inc.Detail.Regions) > 0 {
				region = inc.Detail.Regions[0]
			}

			text = serverLine(region)
		case text == rateRecovering:
			text = serverBack
		}

		if text != e.Text {
			lines[i].Text, changed = text, true
		}
	}

	inc.Detail.Timeline = lines

	if head, rest, ok := strings.Cut(inc.Summary, requestsFailed); ok && inc.ServerCheck() {
		inc.Summary, changed = ofChecks(head)+rest, true
	}

	return changed
}
