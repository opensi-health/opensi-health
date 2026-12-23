package incident

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/status"
)

// The count we once put after a long-running event's title is not the
// provider's, so it leaves the stored title and the texts that quote it.
func TestRelabelDropsTheCountFromALongEventsQuotedTitle(t *testing.T) {
	counted := bahrainTitle + " (and 1 more event)"
	quoted := "The official status page already listed an incident when we started watching: “" + counted + "”."
	stored := Incident{
		ServiceName: "Acme", Severity: status.Degraded, StartedAt: at(0), ResolvedAt: at(9), Summary: quoted,
		Detail: Detail{
			Source: SourceOfficial, LongRunning: true, LongRegions: "Bahrain and UAE",
			OfficialTitle: counted, VendorName: counted, Timeline: []Entry{{Text: quoted}},
		},
	}

	open := stored
	open.ResolvedAt = Incident{}.ResolvedAt

	if !Relabel(&stored) {
		t.Fatal("nothing changed")
	}

	got := stored.Summary + stored.Detail.Timeline[0].Text + stored.Detail.OfficialTitle + stored.Detail.VendorName + Summarise(&stored, at(10))
	if strings.Contains(got, "more event") || !strings.Contains(stored.Summary, "“"+bahrainTitle+"”") {
		t.Errorf("%q", got)
	}

	// One that is over covered both places, and keeps them.
	if stored.Detail.LongRegions != "Bahrain and UAE" {
		t.Errorf("a closed one is in %q", stored.Detail.LongRegions)
	}

	if Relabel(&stored) {
		t.Error("a second time changes again")
	}

	// One still open goes on as the event its title names, in that place:
	// the others are followed on their own from here.
	if !Relabel(&open) || open.Detail.LongRegions != "Bahrain" {
		t.Errorf("an open one is in %q", open.Detail.LongRegions)
	}
}
