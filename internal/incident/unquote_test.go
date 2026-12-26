package incident

import (
	"strings"
	"testing"
	"time"
)

// storedNamed is an incident as it was stored after a restart: the page named
// none, and our words for its state were kept as a title it gave.
func storedNamed(title, listed string) *Incident {
	at := time.Date(2026, 12, 24, 0, 9, 0, 0, time.UTC)

	return &Incident{
		Service: "vapi", StartedAt: at, ResolvedAt: at.Add(14 * time.Hour),
		Summary: "The official Vapi status page " + listed + ": “" + title + "”. We showed it as a partial outage. The incident lasted 14 h.",
		Detail: Detail{
			Source: SourceOfficial, OfficialTitle: title,
			Timeline: []Entry{{At: at, Text: "The official status page reports a problem. We show it as a partial outage."}},
		},
	}
}

func storedVapi() *Incident { return storedNamed("Partial outage", "listed an incident") }

func TestOurWordsForAStateAreNotQuotedAsATitle(t *testing.T) {
	for title, listed := range map[string]string{
		"Partial outage":              "listed an incident",
		"Degraded performance":        "lists an incident",
		"Experiencing issues":         "listed an incident",
		"Claude Code: partial outage": "listed an incident on another Anthropic product",
		"API, Console: major outage":  "lists an incident on another Acme product",
	} {
		inc := storedNamed(title, listed)

		if !Relabel(inc) || inc.Detail.OfficialTitle != "" || strings.Contains(inc.Summary, title) {
			t.Fatalf("%s was kept: %q", title, inc.Summary)
		}

		want := strings.NewReplacer("listed an incident", "reported a problem", "lists an incident", "reports a problem").Replace(listed)
		if !strings.HasPrefix(inc.Summary, "The official Vapi status page "+want+". We showed it") {
			t.Errorf("the summary says %q", inc.Summary)
		}

		if Relabel(inc) {
			t.Error("it was put right twice")
		}
	}
}

// An incident our checks opened is said to be acknowledged, without our words
// for the page's state as what it said.
func TestOurWordsAreNotAcknowledgedAsAPages(t *testing.T) {
	inc := &Incident{Detail: Detail{Timeline: []Entry{{Text: "Official status page acknowledges: Partial outage."}, {Text: "Official status page acknowledges: Calls fail."}}}}

	if !Relabel(inc) || inc.Detail.Timeline[0].Text != "Official status page acknowledges the problem." ||
		inc.Detail.Timeline[1].Text != "Official status page acknowledges: Calls fail." {
		t.Errorf("the lines say %+v", inc.Detail.Timeline)
	}
}

func TestATitleThePageGaveIsKept(t *testing.T) {
	for name, change := range map[string]func(*Incident){
		"an id of the page":   func(i *Incident) { i.Detail.VendorID = "123" },
		"the page's headline": func(i *Incident) { i.Detail.Headline = "Partial outage" },
		"opened with a title": func(i *Incident) {
			i.Detail.Timeline[0].Text = "The official status page lists an incident: “Partial outage”. We show it as a partial outage."
		},
		"opened with it after a colon": func(i *Incident) {
			i.Detail.Timeline[0].Text = "The official status page reports a partial outage: Partial outage."
		},
		"another title": func(i *Incident) { i.Detail.OfficialTitle = "Calls fail" },
		"a title like ours": func(i *Incident) {
			i.Detail.OfficialTitle = "Search: Partial outage"
		},
		"our own measurement": func(i *Incident) { i.Detail.Source, i.Detail.Timeline[0].Text = "", "Our checks fail." },
	} {
		inc := storedVapi()
		change(inc)
		title, summary := inc.Detail.OfficialTitle, inc.Summary

		Relabel(inc)

		if inc.Detail.OfficialTitle != title || !strings.Contains(inc.Summary, "“Partial outage”") {
			t.Errorf("%s: the title was taken back: %q was %q", name, inc.Summary, summary)
		}
	}
}
