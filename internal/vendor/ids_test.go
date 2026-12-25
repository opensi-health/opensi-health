package vendor

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// An id the page gives decides alone: a record with the same title and start
// and another id is another incident.
func TestI120AnIDIsNeverGuessedOver(t *testing.T) {
	list := claudeBook(t).On(claude)
	q := Query{
		Title: "Elevated errors for Claude Mythos 5.2 and Claude Fable 5.2", Started: ts(t, "2026-12-18 15:27"),
		From: ts(t, "2026-12-18 15:29"), Now: ts(t, "2026-12-22 19:00"),
	}

	if r := Find(list, q); r == nil || r.VendorID != "2bh29nlrjdcv" {
		t.Fatalf("with no id: %+v", r)
	}

	q.ID = "gone"
	if r := Find(list, q); r != nil {
		t.Errorf("an id with no record took %s", r.VendorID)
	}

	// One that we made of a title and a start is no id of the page's.
	q.ID = probe.NoticeKey("Elevated errors", q.Started)
	if r := Find(list, q); r == nil {
		t.Error("an incident of a page that gives no ids found no record")
	}
}

func TestWhetherTheVendorOpenedItAgain(t *testing.T) {
	for want, list := range map[bool][][]string{
		true:  {{"investigating", "resolved", "investigating", "resolved"}, {"resolved", "monitoring"}, {"", "resolved", "", "resolved"}},
		false: {{"investigating", "resolved"}, {"resolved", "postmortem"}, {"resolved", "resolved"}, {"resolved", ""}, {"investigating"}, nil},
	} {
		for _, states := range list {
			var i Incident
			for _, s := range states {
				i.Updates = append(i.Updates, Update{State: s, Text: "x"})
			}

			if i.Reopened() != want {
				t.Errorf("%q: reopened %v", states, !want)
			}
		}
	}
}
