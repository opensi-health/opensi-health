package incident

import (
	"strings"
	"testing"
)

// The count we once put after a long-running event's title is not the
// provider's, so it leaves the stored texts that quote it.
func TestRelabelDropsTheCountFromALongEventsQuotedTitle(t *testing.T) {
	quoted := "The official status page already listed an incident when we started watching: “" + bahrainTitle + " (and 1 more event)”."
	stored := Incident{Summary: quoted, Detail: Detail{LongRunning: true, Timeline: []Entry{{Text: quoted}}}}

	if !Relabel(&stored) || strings.Contains(stored.Summary+stored.Detail.Timeline[0].Text, "more event") ||
		!strings.Contains(stored.Summary, "“"+bahrainTitle+"”") {
		t.Errorf("%q, %q", stored.Summary, stored.Detail.Timeline[0].Text)
	}

	if Relabel(&stored) {
		t.Error("a second time changes again")
	}
}
