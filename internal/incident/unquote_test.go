package incident

import (
	"strings"
	"testing"
	"time"
)

// storedVapi is an incident as it was stored after a restart: the page named
// none, and our word for its state was kept as a title it gave.
func storedVapi() *Incident {
	at := time.Date(2026, 12, 24, 0, 9, 0, 0, time.UTC)

	return &Incident{
		Service: "vapi", StartedAt: at, ResolvedAt: at.Add(14 * time.Hour),
		Summary: "The official Vapi status page listed an incident: “Partial outage”. We showed it as a partial outage. The incident lasted 14 h.",
		Detail: Detail{
			Source: SourceOfficial, OfficialTitle: "Partial outage",
			Timeline: []Entry{{At: at, Text: "The official status page reports a problem. We show it as a partial outage."}},
		},
	}
}

func TestOurWordForAStateIsNotQuotedAsATitle(t *testing.T) {
	inc := storedVapi()

	if !unquote(inc) || inc.Detail.OfficialTitle != "" {
		t.Fatalf("the title was kept: %q", inc.Detail.OfficialTitle)
	}

	if want := "The official Vapi status page reported a problem. We showed it"; !strings.HasPrefix(inc.Summary, want) {
		t.Errorf("the summary says %q", inc.Summary)
	}

	if unquote(inc) {
		t.Error("it was put right twice")
	}
}

func TestATitleThePageGaveIsKept(t *testing.T) {
	for name, change := range map[string]func(*Incident){
		"an id of the page": func(i *Incident) { i.Detail.VendorID = "123" },
		"opened with a title": func(i *Incident) {
			i.Detail.Timeline[0].Text = "The official status page lists an incident: “Partial outage”."
		},
		"another title":       func(i *Incident) { i.Detail.OfficialTitle = "Calls fail" },
		"our own measurement": func(i *Incident) { i.Detail.Source, i.Detail.Timeline[0].Text = "", "Our checks fail." },
	} {
		inc := storedVapi()
		change(inc)
		title, summary := inc.Detail.OfficialTitle, inc.Summary

		if unquote(inc) || inc.Detail.OfficialTitle != title || inc.Summary != summary {
			t.Errorf("%s: it was changed", name)
		}
	}
}
