package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
)

// oneCalled is a fixture that calls one of Acme's two models.
func oneCalled(t *testing.T) *fixture {
	t.Helper()

	f := newFixture(t)
	f.b.Cost.Prices["big"] = config.Price{In: 1000, Out: 4000}
	f.b.Cost.Cost.MaxCallUSD = 0.001

	return f
}

// run plays a minute with one call to each model named, and with the check of
// Acme's API server, and keeps the latest state of its incident.
func (f *fixture) run(slug, target string, class probe.ErrClass, ttft time.Duration) {
	if slug == "acme" {
		f.eng.Ingest(probe.Result{MonitorID: f.monitor("acme", catalog.ModeLiveness, "").ID, At: f.now, Region: "bom", Class: probe.OK, HTTP: 200})
	}

	f.probe(slug, target, class, ttft)
	f.minute()
}

func (f *fixture) last() incident.Incident {
	f.t.Helper()

	if len(f.events) == 0 {
		f.t.Fatal("no incident opened: the test proves nothing")
	}

	return f.events[len(f.events)-1].Incident
}

// page is a reading of Acme's official page that lists its incidents.
func (f *fixture) page(state string, notices ...probe.Notice) {
	st := probe.OfficialState{State: state, Listed: true, Notices: probe.PackNotices(notices)}
	if len(notices) > 0 {
		st.IncidentTitle, st.IncidentStarted = notices[0].Title, notices[0].Started
	}

	f.eng.Ingest(probe.Result{MonitorID: f.monitor("acme", catalog.ModeOfficial, "").ID, At: f.now, Class: probe.OK, Official: &st})
}

// One missed call leaves a provider's incident in the provider's words.
func TestAMissedCallDoesNotReplaceTheProvidersWords(t *testing.T) {
	f := oneCalled(t)
	note := probe.Notice{ID: "a", Title: "Elevated errors", State: probe.OfficialPartial, Started: f.now.Add(10 * time.Minute)}

	for range 10 {
		f.page(probe.OfficialOperational)
		f.run("acme", "small", probe.OK, 300*time.Millisecond)
	}

	for range 3 {
		f.page(probe.OfficialPartial, note)
		f.run("acme", "small", probe.OK, 300*time.Millisecond)
	}

	// The page turns green and still lists it, and one call is missed.
	for i := range 8 {
		f.page(probe.OfficialOperational, note)

		class := probe.OK
		if i == 6 {
			class = probe.ServerError
		}

		f.run("acme", "small", class, 300*time.Millisecond)
	}

	inc := *f.eng.Snapshot().Service("acme").Open
	if got := incident.Summarise(&inc, f.now); !strings.HasPrefix(got, "The official Acme status page lists an incident: “Elevated errors”.") || strings.Contains(got, "requests") {
		t.Errorf("summary = %q", got)
	}
}

// A first call that fails is one miss: it is not the worst point of a problem
// in which every second call fails.
func TestEverySecondCallFailingIsNotNearlyAll(t *testing.T) {
	f := newFixture(t)

	for i := range 10 {
		class := probe.ServerError
		if i%2 == 1 {
			class = probe.OK
		}

		f.run("quiet", "q1", class, 300*time.Millisecond)
	}

	inc := f.last()
	if got := incident.Summarise(&inc, f.now); strings.Contains(got, "Nearly all") || !strings.Contains(got, "of our requests") {
		t.Errorf("summary = %q", got)
	}
}

// Slow answers are told of the model that gave them.
func TestSlowAnswersAreToldOfTheModel(t *testing.T) {
	f := oneCalled(t)
	f.eng.SetBaselines(map[uint32]time.Duration{f.monitor("acme", catalog.ModeInference, "small").ID: 100 * time.Millisecond})

	for range 6 {
		f.run("acme", "small", probe.OK, 3*time.Second)
	}

	inc := f.last()
	if got := incident.Summarise(&inc, f.now); !strings.HasPrefix(got, "Slow or failing responses from Small;") {
		t.Errorf("summary = %q", got)
	}
}

// The title of a problem of the one model we call names it.
func TestATitleNamesTheOneModelCalled(t *testing.T) {
	f := oneCalled(t)

	for range 5 {
		f.run("acme", "small", probe.ServerError, 0)
	}

	inc := f.last()
	if got := incident.Title(&inc); got != "Acme partial outage on Small" || inc.Detail.Lone != "Small" {
		t.Errorf("title = %q, model %q", got, inc.Detail.Lone)
	}

	// The API server fails too: it is no longer that model's alone.
	for range 8 {
		f.eng.Ingest(probe.Result{MonitorID: f.monitor("acme", catalog.ModeLiveness, "").ID, At: f.now, Region: "bom", Class: probe.ServerError, HTTP: 500})
		f.probe("acme", "small", probe.ServerError, 0)
		f.minute()
	}

	inc = f.last()
	if got := incident.Title(&inc); strings.Contains(got, "Small") {
		t.Errorf("with the server failing too the title is %q", got)
	}
}

// The page takes its incident off its list and shows no problem while our
// calls still fail: the time told is that reading's, the incident is followed
// to its end, and what our calls see is told apart, under the model's name.
func TestAnIncidentThePageDropsDoesNotWaitForOurCalls(t *testing.T) {
	f := oneCalled(t)
	note := probe.Notice{ID: "a", Title: "Elevated errors", State: probe.OfficialMajor, Started: f.now}

	for range 4 {
		f.page(probe.OfficialMajor, note)
		f.run("acme", "small", probe.ServerError, 0)
	}

	official := f.last().ID

	var without time.Time

	for i := range 8 {
		f.page(probe.OfficialOperational)
		f.run("acme", "small", probe.ServerError, 0)

		if i == 0 {
			without = f.now
		}
	}

	inc := f.last()
	if !inc.Recovering() || !inc.Detail.RecoveringSince.Equal(without) {
		t.Fatalf("recovering %v since %v, want since %v", inc.Recovering(), inc.Detail.RecoveringSince, without)
	}

	got := incident.Summarise(&inc, f.now)
	if !strings.HasPrefix(got, "The official Acme status page listed an incident") ||
		!strings.Contains(got, "no longer listed it as open was at "+without.Format("15:04 UTC")) {
		t.Errorf("summary = %q", got)
	}

	for range 12 {
		f.page(probe.OfficialOperational)
		f.run("acme", "small", probe.ServerError, 0)
	}

	var closed, ours *incident.Incident

	for i := range f.events {
		switch e := f.events[i]; {
		case e.Incident.ID == official && e.Kind == incident.Resolved:
			closed = &e.Incident
		case e.Incident.ID != official && e.Kind == incident.Opened:
			ours = &e.Incident
		}
	}

	if closed == nil || !closed.ResolvedAt.Equal(without) || closed.Detail.StillBy != incident.StillCalls || closed.Detail.StillModel != "Small" {
		t.Fatalf("closed = %+v", closed)
	}

	if ours == nil || ours.FromOfficial() || ours.Current != status.Partial || incident.Title(ours) != "Acme partial outage on Small" {
		t.Errorf("our own incident = %+v", ours)
	}
}

// The snapshot says whether the last reading of the page lists an incident.
func TestTheSnapshotSaysWhetherThePageListsAnIncident(t *testing.T) {
	f := newFixture(t)
	f.page(probe.OfficialOperational, probe.Notice{ID: "a", Title: "Errors", Started: f.now})

	if !f.minute().Service("acme").PageLists {
		t.Error("the page lists one")
	}

	f.page(probe.OfficialOperational)

	if f.minute().Service("acme").PageLists {
		t.Error("the page lists none")
	}
}

// An incident read from a page's headline or from the state of a part, with
// none listed, stops saying that the page reports it once the page is read as
// healthy, whatever our calls see. A page that can't be read is not healthy. The
// same holds of a page read in a format with no list of incidents.
func TestAnIncidentOfAPageThatListsNoneEndsWithThePage(t *testing.T) {
	for name, st := range map[string]probe.OfficialState{
		"headline": {State: probe.OfficialMajor, Listed: true, Headline: "Partial System Outage", IncidentTitle: "Partial System Outage"},
		"part":     {State: probe.OfficialMajor, Listed: true},
		"no list":  {State: probe.OfficialMajor, IncidentTitle: "Partial System Outage"},
		"bare":     {State: probe.OfficialMajor},
	} {
		for _, then := range []string{"healthy", "one reading", "unreadable between", "problem again"} {
			t.Run(name+", "+then, func(t *testing.T) { droppedByThePage(t, st, then) })
		}
	}
}

func droppedByThePage(t *testing.T, bad probe.OfficialState, then string) {
	f := oneCalled(t)
	read := func(st *probe.OfficialState) {
		if st != nil {
			c := *st
			f.eng.Ingest(probe.Result{MonitorID: f.monitor("acme", catalog.ModeOfficial, "").ID, At: f.now, Class: probe.OK, Official: &c})
		}

		f.run("acme", "small", probe.ServerError, 0)
	}
	ok := probe.OfficialState{State: probe.OfficialOperational, Listed: bad.Listed}

	for range 4 {
		read(&bad)
	}

	first := f.last()
	if !first.FromOfficial() || bad.Listed && first.Listed() {
		t.Fatalf("not the incident the test is of: %+v", first)
	}

	open := func() *incident.Incident {
		for _, inc := range f.eng.Snapshot().Incidents {
			if inc.ID == first.ID {
				return inc
			}
		}

		t.Fatal("the incident is gone")

		return nil
	}

	read(&ok)
	without := f.now
	said := incident.Summarise(open(), f.now)

	if !open().Recovering() || strings.Contains(said, "says") || strings.Contains(said, "reports") ||
		!strings.Contains(said, "no problem on the status page was at "+without.Format("15:04 UTC")) {
		t.Fatalf("after one healthy reading: %q", said)
	}

	switch then {
	case "one reading", "unreadable between":
		// The same reading stands, then grows too old to count. Our calls
		// don't wait for the page beyond 10 minutes.
		for range 25 {
			read(nil)
		}

		closing := ""
		if lines := open().Detail.Timeline; len(lines) > 0 {
			closing = lines[len(lines)-1].Text
		}

		if inc := open(); inc.Open() || !inc.ResolvedAt.Equal(without) || strings.Contains(closing, "has shown no problem for") {
			t.Fatalf("with the page unread: %q %+v", closing, inc)
		}

		if ours := f.eng.Snapshot().Service("acme").Open; ours == nil || ours.FromOfficial() || !ours.StartedAt.Equal(without) {
			t.Fatalf("our own incident = %+v", ours)
		}

		if then == "one reading" {
			return
		}
	case "problem again":
		for range 4 {
			read(&ok)
		}

		read(&bad)

		if inc := open(); inc.Recovering() || !strings.Contains(incident.Summarise(inc, f.now), "status page ") || !inc.Open() {
			t.Fatalf("with the problem back: %+v", inc)
		}

		for range 8 {
			read(&ok)
		}

		if inc := open(); !inc.Open() {
			t.Fatal("closed within 10 minutes of the page's last problem")
		}
	}

	for range 14 {
		read(&ok)
	}

	inc := open()
	if inc.Open() || inc.Detail.StillBy != incident.StillCalls || inc.Detail.StillModel != "Small" {
		t.Fatalf("not closed: %+v", inc)
	}

	if then != "problem again" && !inc.ResolvedAt.Equal(without) {
		t.Errorf("ends %v, want %v", inc.ResolvedAt, without)
	}

	if ours := f.eng.Snapshot().Service("acme").Open; ours == nil || ours.FromOfficial() || incident.Title(ours) != "Acme partial outage on Small" {
		t.Errorf("our own incident = %+v", ours)
	}
}
