package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Two long-running events are said as two, each by its own name and start.
func TestI47TwoLongRunningEventsAreSaidByTheirOwnNamesAndStarts(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	def := w.Config.Get().Catalog.Service("aws")

	uae, bahrain := longEventIn("UAE", "Amazon EC2 in UAE: Region Availability"), longEventIn("Bahrain", "Amazon EC2 in Bahrain: Increased Error Rates")
	bahrain.ID, bahrain.Detail.VendorStarted = 78, uae.Detail.VendorStarted.AddDate(0, 0, 1)

	v := officialOnlyView(def, status.Operational, "")
	v.LongEvents = []*incident.Incident{uae, bahrain}
	v.LongRunning, v.LongRunningMsg = uae, uae.Detail.OfficialTitle

	rows := longEvents(&engine.Snapshot{Services: []*engine.Service{v}})
	if len(rows) != 2 || rows[0].Title != uae.Detail.OfficialTitle || rows[1].Title != bahrain.Detail.OfficialTitle ||
		!strings.Contains(rows[0].Since, "1 Mar 2026") || !strings.Contains(rows[1].Since, "2 Mar 2026") {
		t.Errorf("rows %+v", rows)
	}

	want := "Long-running events are still open: “" + uae.Detail.OfficialTitle + "”, since 1 Mar 2026; “" +
		bahrain.Detail.OfficialTitle + "”, since 2 Mar 2026."
	if got := answerDetail(v, now, false); !strings.Contains(got, want) {
		t.Errorf("detail %q", got)
	}

	if got := Answer(v, false); got != "AWS’s status page reports no problem, except in UAE and Bahrain" {
		t.Errorf("answer %q", got)
	}

	steps := strings.Join(isDownSteps(v, false), " ")
	if !strings.Contains(steps, "Long-running events are open in UAE and Bahrain: “"+uae.Detail.OfficialTitle+"” and “"+bahrain.Detail.OfficialTitle+"”.") {
		t.Errorf("steps %q", steps)
	}
}

// A month's row counts every long-running event, not only the first.
func TestI49ARowNotesEveryLongRunningEvent(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	v := officialOnlyView(w.Config.Get().Catalog.Service("aws"), status.Operational, "")

	uae, bahrain := longEventIn("UAE", "u"), longEventIn("Bahrain", "b")
	uae.ServiceID, bahrain.ServiceID = v.Def.ID, v.Def.ID
	bahrain.ID, bahrain.Detail.VendorStarted = 78, uae.Detail.VendorStarted.AddDate(0, 0, 1)

	s := &engine.Snapshot{LongRunning: []*incident.Incident{bahrain, uae}}

	want := "2 long-running regional events, the first since 1 Mar 2026"
	if got := longNote(s, v, now.AddDate(0, -1, 0), now.AddDate(0, 0, 1)); got != want {
		t.Errorf("note %q", got)
	}
}
