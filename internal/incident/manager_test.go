package incident

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

var t0 = time.Date(2026, 10, 4, 14, 21, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func obs(s status.Status, fresh bool) Observation {
	return Observation{
		ServiceID: 7, Service: "acme", Name: "Acme", Status: s, Fresh: fresh, Source: "measured",
		Success:    map[status.Status]float64{status.Operational: 1, status.Degraded: 0.95, status.Partial: 0.64, status.Major: 0.1}[s],
		HasSuccess: s != status.NoData, Affected: []string{"big"}, Healthy: []string{"small"}, Region: "bom",
	}
}

func kinds(evs []Event) string {
	var out []string
	for _, e := range evs {
		out = append(out, string(e.Kind))
	}

	return strings.Join(out, ",")
}

func TestOpenNeedsTwoFreshBadWindows(t *testing.T) {
	tests := []struct {
		name  string
		steps []Observation
		want  []string // event kinds per step
	}{
		{"one bad window opens nothing", []Observation{obs(status.Partial, true)}, []string{""}},
		{"two bad windows open", []Observation{obs(status.Partial, true), obs(status.Partial, true)}, []string{"", "opened"}},
		{"the same failed probe seen twice is one window",
			[]Observation{obs(status.Partial, true), obs(status.Partial, false), obs(status.Partial, false)}, []string{"", "", ""}},
		{"a good window in between resets the count",
			[]Observation{obs(status.Partial, true), obs(status.Operational, true), obs(status.Partial, true)}, []string{"", "", ""}},
		{"no data neither counts nor resets",
			[]Observation{obs(status.Partial, true), obs(status.NoData, false), obs(status.Partial, true)}, []string{"", "", "opened"}},
		{"degraded counts as bad", []Observation{obs(status.Degraded, true), obs(status.Degraded, true)}, []string{"", "opened"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager()

			for i, o := range tc.steps {
				if got := kinds(m.Observe(o, at(i))); got != tc.want[i] {
					t.Fatalf("step %d: events = %q, want %q", i, got, tc.want[i])
				}
			}
		})
	}
}

func TestLifecycle(t *testing.T) {
	m := NewManager()

	m.Observe(obs(status.Partial, true), at(0))

	evs := m.Observe(obs(status.Partial, true), at(2))
	if kinds(evs) != "opened" {
		t.Fatalf("events = %q", kinds(evs))
	}

	inc := evs[0].Incident
	if !inc.StartedAt.Equal(at(0)) {
		t.Fatalf("started at %v, want the first bad window %v", inc.StartedAt, at(0))
	}

	if inc.ID != ID(7, at(0)) || inc.Severity != status.Partial || !inc.Open() {
		t.Fatalf("incident = %+v", inc)
	}

	if len(inc.Detail.Timeline) != 2 || !strings.Contains(inc.Detail.Timeline[0].Text, "big from Mumbai") {
		t.Fatalf("timeline = %+v", inc.Detail.Timeline)
	}

	// Severity rises: one update, and the peak is remembered.
	if got := kinds(m.Observe(obs(status.Major, true), at(3))); got != "updated" {
		t.Fatalf("events = %q, want updated", got)
	}

	// Same severity again: nothing to say.
	if got := kinds(m.Observe(obs(status.Major, true), at(4))); got != "" {
		t.Fatalf("events = %q, want none", got)
	}

	// The vendor acknowledges it at minute 11.
	o := obs(status.Partial, true)
	o.OfficialBad, o.OfficialStarted, o.OfficialTitle = true, at(11), "Elevated errors"

	if got := kinds(m.Observe(o, at(12))); got != "updated" {
		t.Fatalf("events = %q, want updated (major -> partial)", got)
	}

	// Recovery: operational for less than 10 minutes does not resolve...
	// The first good reading is only saved: it alerts nobody.
	for min := 30; min < 40; min++ {
		want := map[bool]string{true: "noted"}[min == 30]
		if got := kinds(m.Observe(obs(status.Operational, true), at(min))); got != want {
			t.Fatalf("minute %d: events = %q, want %q", min, got, want)
		}
	}

	// ...a relapse restarts the clock...
	if got := kinds(m.Observe(obs(status.Partial, true), at(40))); got != "noted" {
		t.Fatalf("relapse: events = %q", got)
	}

	for min := 41; min < 51; min++ {
		want := map[bool]string{true: "noted"}[min == 41]
		if got := kinds(m.Observe(obs(status.Operational, true), at(min))); got != want {
			t.Fatalf("minute %d: events = %q, want %q", min, got, want)
		}
	}

	// ...and ten calm minutes resolve it. It ended at the first of them.
	evs = m.Observe(obs(status.Operational, true), at(51))
	if kinds(evs) != "resolved" {
		t.Fatalf("events = %q, want resolved", kinds(evs))
	}

	inc = evs[0].Incident
	if inc.Open() || !inc.ResolvedAt.Equal(at(41)) || inc.Severity != status.Major {
		t.Fatalf("resolved incident = %+v", inc)
	}

	lead, ok := inc.Lead()
	if !ok || lead != 11*time.Minute {
		t.Fatalf("lead = %v %v, want 11m", lead, ok)
	}

	if inc.Detail.MinSuccess != 0.1 {
		t.Fatalf("min success = %v, want 0.1", inc.Detail.MinSuccess)
	}

	if !strings.Contains(inc.Summary, "11 min before the official status page") || !strings.Contains(inc.Summary, "41 min") {
		t.Fatalf("summary = %q", inc.Summary)
	}

	if _, open := m.Open(7); open {
		t.Fatal("incident should be closed")
	}

	// A new problem opens a new incident with a new ID.
	m.Observe(obs(status.Degraded, true), at(60))

	evs = m.Observe(obs(status.Degraded, true), at(61))
	if kinds(evs) != "opened" || evs[0].Incident.ID == inc.ID {
		t.Fatalf("second incident: %q %d", kinds(evs), evs[0].Incident.ID)
	}
}

func TestLead(t *testing.T) {
	tests := []struct {
		name     string
		official time.Duration // relative to our start; 0 = never
		want     time.Duration
		ok       bool
	}{
		{"vendor never acknowledged", 0, 0, false},
		{"vendor 11 minutes later", 11 * time.Minute, 11 * time.Minute, true},
		{"vendor said so first", -4 * time.Minute, 0, false},
	}

	for _, tc := range tests {
		inc := Incident{StartedAt: t0}
		if tc.official != 0 {
			inc.OfficialStartedAt = t0.Add(tc.official)
		}

		if got, ok := inc.Lead(); got != tc.want || ok != tc.ok {
			t.Errorf("%s: Lead = %v %v, want %v %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestVendorBackdatingGetsNoLead(t *testing.T) {
	m := NewManager()
	m.Observe(obs(status.Partial, true), at(0))
	m.Observe(obs(status.Partial, true), at(1))

	o := obs(status.Partial, true)
	o.OfficialBad, o.OfficialStarted = true, at(-5) // the page claims it started before we saw it

	m.Observe(o, at(9))

	inc, _ := m.Open(7)
	if _, ok := inc.Lead(); ok {
		t.Fatalf("a backdated vendor incident must not give us a lead: %+v", inc.OfficialStartedAt)
	}
}

func TestRestoreKeepsAnOpenIncidentOpen(t *testing.T) {
	m := NewManager()
	m.Restore([]Incident{{ID: 1, ServiceID: 7, StartedAt: at(0), Severity: status.Partial, Current: status.Partial}})

	if got := kinds(m.Observe(obs(status.Partial, true), at(1))); got != "" {
		t.Fatalf("a restored incident must not reopen: %q", got)
	}

	for min := 2; min <= 12; min++ {
		m.Observe(obs(status.Operational, true), at(min))
	}

	if _, open := m.Open(7); open {
		t.Fatal("restored incident should have resolved after 10 calm minutes")
	}
}

func TestHuman(t *testing.T) {
	for d, want := range map[time.Duration]string{
		20 * time.Second: "under a minute", 38 * time.Minute: "38 min", 2 * time.Hour: "2 h",
		125 * time.Minute: "2 h 5 min", 50 * time.Hour: "2 d 2 h",
	} {
		if got := Human(d); got != want {
			t.Errorf("Human(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestSummaryStaysReadable(t *testing.T) {
	many := []string{"A", "B", "C", "D", "E"}

	tests := []struct {
		name string
		inc  Incident
		want string
	}{
		{"one model", Incident{ServiceName: "Acme", Severity: status.Partial, StartedAt: t0, ResolvedAt: at(38),
			Detail: Detail{Models: []string{"Big"}, Healthy: []string{"Small"}, MinSuccess: 0.64, Series: []Point{{At: t0, Success: 0.64}}}},
			"About 1 in 3 of our requests to Big failed at the worst point; the incident lasted 38 min. Small was unaffected."},
		{"many models are counted, not listed", Incident{ServiceName: "Gate", Severity: status.Major, StartedAt: t0, ResolvedAt: at(20),
			Detail: Detail{Models: many, MinSuccess: 0.02, Series: []Point{{At: t0, Success: 0.02}}}},
			"Nearly all of our requests to 5 models failed at the worst point; the incident lasted 20 min."},
		{"a small share is given as a percentage", Incident{ServiceName: "Acme", Severity: status.Degraded, StartedAt: t0, ResolvedAt: at(9),
			Detail: Detail{MinSuccess: 0.96, Series: []Point{{At: t0, Success: 0.96}}}},
			"About 4% of our requests failed at the worst point; the incident lasted 9 min."},
		{"no success rate (official-only service)", Incident{ServiceName: "App", Severity: status.Major, StartedAt: t0, ResolvedAt: at(12), Detail: Detail{MinSuccess: 1}},
			"App had a major outage; the incident lasted 12 min."},
	}

	for _, tc := range tests {
		inc := tc.inc
		if got := Summarise(&inc, at(60)); got != tc.want {
			t.Errorf("%s:\n got  %q\n want %q", tc.name, got, tc.want)
		}
	}
}

// official is what the engine sends for a service with nothing measured: the
// vendor's page is the only signal, so there is no success rate.
func official(s status.Status) Observation {
	return Observation{
		ServiceID: 7, Service: "acme", Name: "Acme", Status: s, Fresh: true, Source: "official",
		OfficialBad: s.Bad(),
	}
}

// The chart of an official-only incident is drawn as a step, which is a
// picture and not a measurement: it must never become a success rate that
// the summary, the alerts and the API then report.
func TestOfficialOnlyIncidentReportsNoSuccessRate(t *testing.T) {
	tests := []struct {
		name  string
		steps []Observation
	}{
		{"opened and resolved on the page alone", []Observation{official(status.Major), official(status.Major)}},
		{"the step drawn before it opened", []Observation{official(status.Degraded), official(status.Major), official(status.Major)}},
		{"the step drawn while it is open", []Observation{official(status.Partial), official(status.Partial), official(status.Major)}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager()

			for i, o := range tc.steps {
				m.Observe(o, at(i))
			}

			inc, open := m.Open(7)
			if !open {
				t.Fatal("no incident opened")
			}

			if inc.Detail.MinSuccess != 1 {
				t.Errorf("min success = %v on a service with no measurement, want 1", inc.Detail.MinSuccess)
			}

			if strings.Contains(inc.Summary, "requests") {
				t.Errorf("summary states a failure share nobody measured: %q", inc.Summary)
			}

			if !strings.HasPrefix(inc.Summary, "The official Acme status page reports a problem. We show it as a major outage. Ongoing for ") {
				t.Errorf("summary = %q", inc.Summary)
			}
		})
	}

	// A measured window during the same incident does count.
	m := NewManager()
	m.Observe(official(status.Major), at(0))
	m.Observe(official(status.Major), at(1))
	m.Observe(obs(status.Partial, true), at(2))

	if inc, _ := m.Open(7); inc.Detail.MinSuccess != 0.64 {
		t.Fatalf("min success = %v, want the measured 0.64", inc.Detail.MinSuccess)
	}
}

// An incident we learned of from the vendor's page cannot be one we saw
// before the vendor did, whatever is observed afterwards.
func TestIncidentOpenedFromTheOfficialPageGetsNoLead(t *testing.T) {
	tests := []struct {
		name    string
		started time.Time // the vendor's own start time, zero if it gives none
	}{
		{"the page gives no start time", time.Time{}},
		{"the page gives a start time after ours", at(5)},
		{"the page gives a start time before ours", at(-30)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager()
			m.Observe(official(status.Major), at(0))
			m.Observe(official(status.Major), at(1))

			// Our own probes start reporting nine minutes in.
			o := obs(status.Major, true)
			o.OfficialBad, o.OfficialStarted = true, tc.started

			m.Observe(o, at(9))

			inc, _ := m.Open(7)
			if d, ok := inc.Lead(); ok {
				t.Fatalf("lead = %v for an incident the vendor reported first", d)
			}

			if inc.OfficialStartedAt.IsZero() {
				t.Fatal("the vendor's acknowledgement is not recorded")
			}

			if strings.Contains(inc.Summary, "before the official status page") {
				t.Fatalf("summary = %q", inc.Summary)
			}
		})
	}
}

func TestLeadIgnoresTheTimezone(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+1800)
	pst := time.FixedZone("PST", -8*3600)

	m := NewManager()
	m.Observe(obs(status.Partial, true), at(0).In(pst))
	m.Observe(obs(status.Partial, true), at(1).In(pst))

	o := obs(status.Partial, true)
	o.OfficialBad, o.OfficialStarted = true, at(7).In(ist)

	m.Observe(o, at(9))

	inc, _ := m.Open(7)
	if d, ok := inc.Lead(); !ok || d != 7*time.Minute {
		t.Fatalf("lead = %v %v, want 7m", d, ok)
	}

	// A start time in the future is a clock we cannot trust: the moment we
	// saw the page is used instead.
	m = NewManager()
	m.Observe(obs(status.Partial, true), at(0))
	m.Observe(obs(status.Partial, true), at(1))

	o.OfficialStarted = at(60)
	m.Observe(o, at(4))

	inc, _ = m.Open(7)
	if d, ok := inc.Lead(); !ok || d != 4*time.Minute {
		t.Fatalf("lead with a future vendor time = %v %v, want 4m", d, ok)
	}

	// The acknowledgement is taken once; a later, different time changes nothing.
	o.OfficialStarted = at(2)
	m.Observe(o, at(5))

	inc, _ = m.Open(7)
	if d, _ := inc.Lead(); d != 4*time.Minute {
		t.Fatalf("lead moved to %v on a second acknowledgement", d)
	}
}

func TestSummaryNamesAnUnaffectedModelThatIsNotASCII(t *testing.T) {
	inc := Incident{ServiceName: "Acme", Severity: status.Partial, StartedAt: t0, ResolvedAt: at(5),
		Detail: Detail{Models: []string{"big"}, Healthy: []string{"émile-large"}, MinSuccess: 1}}

	got := Summarise(&inc, at(9))
	if want := "Acme had a partial outage; the incident lasted 5 min. Émile-large was unaffected."; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

// The vendor's page already said so in our first bad window: opening the
// incident a window later is not a lead.
func TestPageAlreadyBadWhenWeFirstSawItGetsNoLead(t *testing.T) {
	tests := []struct {
		name  string
		first bool // the page is bad in our first bad window
		want  time.Duration
		ok    bool
	}{
		{"bad from our first window", true, 0, false},
		{"bad only from our second window", false, 3 * time.Minute, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager()

			o := obs(status.Partial, true)
			o.OfficialBad = tc.first
			m.Observe(o, at(0))

			o.OfficialBad = true
			if got := kinds(m.Observe(o, at(3))); got != "opened" {
				t.Fatalf("events = %q", got)
			}

			inc, _ := m.Open(7)
			if d, ok := inc.Lead(); d != tc.want || ok != tc.ok {
				t.Fatalf("lead = %v %v, want %v %v", d, ok, tc.want, tc.ok)
			}
		})
	}

	// A good window ends the run, and with it what the page said during it.
	m := NewManager()

	o := obs(status.Partial, true)
	o.OfficialBad = true
	m.Observe(o, at(0))
	m.Observe(obs(status.Operational, true), at(1))
	m.Observe(obs(status.Partial, true), at(2))
	m.Observe(obs(status.Partial, true), at(3))
	m.Observe(o, at(8))

	inc, _ := m.Open(7)
	if d, ok := inc.Lead(); !ok || d != 6*time.Minute {
		t.Fatalf("lead = %v %v, want 6m from the second run", d, ok)
	}
}

// step is one minute of a scripted incident.
type step struct {
	min    int
	status status.Status
	want   string // event kinds
}

func TestSeverityMovesBothWays(t *testing.T) {
	m := NewManager()

	steps := []step{
		{0, status.Degraded, ""}, {1, status.Degraded, "opened"},
		{2, status.Major, "updated"},   // escalates
		{3, status.Major, ""},          // nothing new
		{4, status.Partial, "updated"}, // eases
		{5, status.NoData, ""},         // unknown: neither better nor worse
		{6, status.Partial, ""},
		{7, status.Major, "updated"}, // and worsens again
		{8, status.Degraded, "updated"},
	}

	var last Incident

	for _, s := range steps {
		evs := m.Observe(obs(s.status, true), at(s.min))
		if got := kinds(evs); got != s.want {
			t.Fatalf("minute %d: events = %q, want %q", s.min, got, s.want)
		}

		for _, e := range evs {
			if !e.At.Equal(at(s.min)) || e.Incident.Current != s.status || !e.Incident.Open() {
				t.Fatalf("minute %d: event = %+v", s.min, e)
			}

			last = e.Incident
		}
	}

	// The worst status is remembered while the current one moves.
	if last.Severity != status.Major || last.Current != status.Degraded || last.ID != ID(7, at(0)) {
		t.Fatalf("incident = severity %v, current %v, id %d", last.Severity, last.Current, last.ID)
	}

	var changes []string

	for _, e := range last.Detail.Timeline {
		if strings.HasPrefix(e.Text, "Status changed to ") {
			changes = append(changes, strings.TrimSuffix(strings.TrimPrefix(e.Text, "Status changed to "), "."))
		}
	}

	if got := strings.Join(changes, ","); got != "major outage,partial outage,major outage,degraded" {
		t.Fatalf("status changes on the timeline = %q", got)
	}

	// What a receiver was handed is its own: changing it changes nothing here.
	last.Detail.Models[0], last.Detail.Timeline[0].Text = "tampered", "tampered"

	kept, _ := m.Open(7)
	if kept.Detail.Models[0] != "big" || kept.Detail.Timeline[0].Text == "tampered" {
		t.Fatal("an event shares memory with the manager")
	}
}

func TestNothingToResolve(t *testing.T) {
	tests := []struct {
		name  string
		steps []status.Status
	}{
		{"always operational", []status.Status{status.Operational, status.Operational, status.Operational}},
		{"no data at all", []status.Status{status.NoData, status.NoData}},
		{"one bad window, then calm for long", append([]status.Status{status.Major}, make([]status.Status, 15)...)},
	}

	for _, tc := range tests {
		m := NewManager()

		for i, s := range tc.steps {
			if evs := m.Observe(obs(s, true), at(i)); len(evs) != 0 {
				t.Errorf("%s, minute %d: events = %q", tc.name, i, kinds(evs))
			}
		}

		if _, open := m.Open(7); open {
			t.Errorf("%s: an incident is open", tc.name)
		}
	}

	if _, open := NewManager().Open(404); open {
		t.Error("a service never observed has an open incident")
	}
}

// A service that fails again right after it was resolved gets a new
// incident: two fresh bad windows, a new start and a new ID.
func TestFlappingOpensANewIncidentEachTime(t *testing.T) {
	m := NewManager()

	var ids []uint64

	min := 0

	for round := 0; round < 3; round++ {
		m.Observe(obs(status.Major, true), at(min))

		evs := m.Observe(obs(status.Major, true), at(min+1))
		if kinds(evs) != "opened" || !evs[0].Incident.StartedAt.Equal(at(min)) {
			t.Fatalf("round %d: %q", round, kinds(evs))
		}

		ids = append(ids, evs[0].Incident.ID)

		// Still open: more bad windows do not open it again.
		if got := kinds(m.Observe(obs(status.Major, true), at(min+2))); got != "" {
			t.Fatalf("round %d: a second open: %q", round, got)
		}

		for i := 3; i < 13; i++ {
			if got := kinds(m.Observe(obs(status.Operational, true), at(min+i))); got != map[bool]string{true: "noted"}[i == 3] {
				t.Fatalf("round %d minute %d: %q", round, i, got)
			}
		}

		evs = m.Observe(obs(status.Operational, true), at(min+13))
		if kinds(evs) != "resolved" || evs[0].Incident.ID != ids[round] || evs[0].Incident.Duration(at(999)) != 3*time.Minute {
			t.Fatalf("round %d: %q %+v", round, kinds(evs), evs)
		}

		// One bad window straight after is not an incident yet.
		min += 14
	}

	if ids[0] == ids[1] || ids[1] == ids[2] {
		t.Fatalf("flapping reused an incident ID: %v", ids)
	}
}

func TestSampleFlagFollowsTheIncident(t *testing.T) {
	for _, sample := range []bool{true, false} {
		m := NewManager()

		o := obs(status.Major, true)
		o.Sample = sample

		m.Observe(o, at(0))

		evs := m.Observe(o, at(1))
		evs = append(evs, m.Observe(obs(status.Partial, true), at(2))...)

		for i := 3; i <= 13; i++ {
			evs = append(evs, m.Observe(obs(status.Operational, true), at(i))...)
		}

		if kinds(evs) != "opened,updated,noted,resolved" {
			t.Fatalf("events = %q", kinds(evs))
		}

		for _, e := range evs {
			if e.Incident.Detail.Sample != sample {
				t.Errorf("sample=%v: the %s event says %v", sample, e.Kind, e.Incident.Detail.Sample)
			}
		}
	}
}

func TestTimelineNotes(t *testing.T) {
	m := NewManager()

	o := obs(status.Partial, true)
	o.Reports = 4
	m.Observe(o, at(0))
	m.Observe(o, at(1))

	// The crowd notices: said once, with the multiple of the usual level.
	o.Reports, o.Baseline, o.CrowdSpike = 60, 12, true
	m.Observe(o, at(2))

	o.Reports = 90
	m.Observe(o, at(3))

	// The vendor acknowledges it, with a title.
	o.Reports, o.OfficialBad, o.OfficialTitle = 10, true, "Elevated error rates"
	m.Observe(o, at(4))
	m.Observe(o, at(5))

	inc, _ := m.Open(7)

	var texts []string
	for _, e := range inc.Detail.Timeline {
		texts = append(texts, e.Tone+": "+e.Text)
	}

	want := []string{
		"bad: Our probes see failing requests on big from Mumbai.",
		"bad: Incident opened: our checks showed a problem on 2 readings in a row.",
		"info: User reports climb to 5× the usual level for this hour.",
		"official: Official status page acknowledges: Elevated error rates.",
	}

	if strings.Join(texts, "\n") != strings.Join(want, "\n") {
		t.Fatalf("timeline:\n%s\nwant:\n%s", strings.Join(texts, "\n"), strings.Join(want, "\n"))
	}

	if inc.Detail.PeakReports != 90 {
		t.Errorf("peak reports = %d, want 90", inc.Detail.PeakReports)
	}

	if !inc.OfficialStartedAt.Equal(at(4)) {
		t.Errorf("acknowledged at %v, want the minute we saw it", inc.OfficialStartedAt)
	}

	// Without a baseline or a title the lines say less; from the official
	// page alone the first line says where it came from.
	m = NewManager()
	o = Observation{ServiceID: 8, Name: "App", Status: status.Degraded, Fresh: true, Source: "official", CrowdSpike: true}
	m.Observe(o, at(0))
	m.Observe(o, at(1))

	inc, _ = m.Open(8)
	if got := inc.Detail.Timeline[0].Text; got != "The official status page reports a problem. We show it as degraded." {
		t.Errorf("first line = %q", got)
	}

	if got := inc.Detail.Timeline[2].Text; got != "User reports climb well above the usual level for this hour." {
		t.Errorf("crowd line = %q", got)
	}

	if len(inc.Detail.Regions) != 0 || inc.Summary != "The official App status page reports a problem. We show it as degraded. Ongoing for 1 min." {
		t.Errorf("regions %v, summary %q", inc.Detail.Regions, inc.Summary)
	}

	m = NewManager()
	o = obs(status.Major, true)
	o.Affected, o.Region = nil, ""
	m.Observe(o, at(0))
	m.Observe(o, at(1))

	o.OfficialBad = true
	m.Observe(o, at(2))

	inc, _ = m.Open(7)
	if got := inc.Detail.Timeline[0].Text; got != "Our probes see most requests failing." {
		t.Errorf("first line = %q", got)
	}

	if got := inc.Detail.Timeline[len(inc.Detail.Timeline)-1].Text; got != "Official status page acknowledges the problem." {
		t.Errorf("acknowledgement = %q", got)
	}
}

func TestRecoveringLine(t *testing.T) {
	m := NewManager()
	m.Observe(obs(status.Partial, true), at(0))
	m.Observe(obs(status.Partial, true), at(1))
	m.Observe(obs(status.Operational, true), at(2))
	m.Observe(obs(status.Operational, true), at(3))

	inc, _ := m.Open(7)
	if n := len(inc.Detail.Timeline); n != 3 || inc.Detail.Timeline[2].Text != "Success rate recovering; small never affected." {
		t.Fatalf("timeline = %+v", inc.Detail.Timeline)
	}

	// A relapse and a second recovery say so again.
	m.Observe(obs(status.Partial, true), at(4))
	m.Observe(obs(status.Operational, true), at(5))

	inc, _ = m.Open(7)
	if n := len(inc.Detail.Timeline); n != 4 || inc.Detail.Timeline[3].Tone != ToneInfo {
		t.Fatalf("timeline after a relapse = %+v", inc.Detail.Timeline)
	}

	// No model stayed healthy: the plain line.
	m = NewManager()
	o := obs(status.Partial, true)
	o.Healthy = nil
	m.Observe(o, at(0))
	m.Observe(o, at(1))

	ok := obs(status.Operational, true)
	ok.Healthy = nil
	m.Observe(ok, at(2))

	inc, _ = m.Open(7)
	if got := inc.Detail.Timeline[2].Text; got != "Success rate recovering." {
		t.Fatalf("recovering line = %q", got)
	}
}

func TestRestoreSkipsWhatIsClosed(t *testing.T) {
	m := NewManager()
	m.Restore([]Incident{
		{ID: 1, ServiceID: 7, StartedAt: at(0), ResolvedAt: at(5), Severity: status.Major},
		{ID: 2, ServiceID: 8, StartedAt: at(0), Severity: status.Partial, Current: status.Partial, OfficialStartedAt: at(3)},
	})

	if _, open := m.Open(7); open {
		t.Error("a resolved incident was restored as open")
	}

	inc, open := m.Open(8)
	if !open || inc.ID != 2 {
		t.Fatalf("restored = %+v, %v", inc, open)
	}

	// What was known before the restart is kept.
	if d, ok := inc.Lead(); !ok || d != 3*time.Minute {
		t.Errorf("restored lead = %v %v", d, ok)
	}

	m.Restore(nil)

	if _, open := m.Open(8); !open {
		t.Error("restoring nothing closed an incident")
	}
}

func TestSeriesIsBounded(t *testing.T) {
	m := NewManager()

	// A long quiet stretch before, then a very long incident.
	for i := 0; i < 50; i++ {
		m.Observe(obs(status.Operational, true), at(i))
	}

	m.Observe(obs(status.NoData, false), at(50))
	m.Observe(obs(status.Major, true), at(51))
	m.Observe(obs(status.Major, true), at(52))

	inc, _ := m.Open(7)
	if len(inc.Detail.Series) != seriesLead || !inc.Detail.Series[0].At.Equal(at(32)) {
		t.Fatalf("series at open: %d points from %v, want %d ending at the open", len(inc.Detail.Series), inc.Detail.Series[0].At, seriesLead)
	}

	for i := 53; i < 53+seriesMax+40; i++ {
		m.Observe(obs(status.Major, true), at(i))
	}

	inc, _ = m.Open(7)
	if len(inc.Detail.Series) != seriesMax {
		t.Fatalf("series = %d points, want it capped at %d", len(inc.Detail.Series), seriesMax)
	}
}

func TestWording(t *testing.T) {
	for code, want := range map[string]string{
		"bom": "Mumbai", "FRA": "Frankfurt", "cbf": "Iowa", "iad": "Virginia", "sin": "Singapore", "sfo": "San Francisco",
		"lhr": "London", "nrt": "Tokyo", "syd": "SYD", "": "",
	} {
		if got := RegionName(code); got != want {
			t.Errorf("RegionName(%q) = %q, want %q", code, got, want)
		}
	}

	for _, tc := range []struct {
		failed float64
		want   string
	}{
		{1, "Nearly all"}, {0.95, "Nearly all"}, {0.94, "About 9 in 10"}, {0.85, "About 9 in 10"}, {0.84, "About 3 in 4"}, {0.7, "About 3 in 4"},
		{0.69, "About 2 in 3"}, {0.6, "About 2 in 3"}, {0.59, "About half of"},
		{0.42, "About half of"}, {0.41, "About 1 in 3"}, {0.28, "About 1 in 3"}, {0.27, "About 1 in 5"}, {0.17, "About 1 in 5"},
		{0.16, "About 1 in 10"}, {0.07, "About 1 in 10"}, {0.06, "About 6% of"}, {0.001, "About 1% of"},
	} {
		if got := share(tc.failed); got != tc.want {
			t.Errorf("share(%v) = %q, want %q", tc.failed, got, tc.want)
		}
	}

	for _, tc := range []struct {
		in   []string
		want string
	}{
		{nil, ""}, {[]string{"a"}, "a"}, {[]string{"a", "b"}, "a and b"}, {[]string{"a", "b", "c"}, "a, b and c"},
		{[]string{"a", "b", "c", "d"}, "4 models"},
	} {
		if got := list(tc.in); got != tc.want {
			t.Errorf("list(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}

	for s, want := range map[status.Status]string{
		status.Degraded: "slow or failing responses", status.Partial: "failing requests", status.Major: "most requests failing",
	} {
		if got := symptom(s); got != want {
			t.Errorf("symptom(%v) = %q", s, got)
		}
	}

	if capitalise("") != "" || capitalise("gpt") != "Gpt" || wasWere(1) != "was" || wasWere(2) != "were" {
		t.Error("capitalise or wasWere")
	}

	if got := Title(&Incident{ServiceName: "Acme", Severity: status.Major}); got != "Acme major outage" {
		t.Errorf("Title = %q", got)
	}

	for d, want := range map[time.Duration]string{
		-time.Hour: "under a minute", 29 * time.Second: "under a minute", 30 * time.Second: "under a minute", 59 * time.Minute: "59 min",
		60 * time.Minute: "1 h", 24 * time.Hour: "1 d", 47*time.Hour + 58*time.Minute: "1 d 23 h", 48*time.Hour + 20*time.Minute: "2 d", 24*time.Hour - time.Minute: "23 h 59 min",
	} {
		if got := Human(d); got != want {
			t.Errorf("Human(%v) = %q, want %q", d, got, want)
		}
	}

	// IDs: distinct per service at the same second, and per second.
	if ID(7, t0) == ID(8, t0) || ID(7, t0) == ID(7, t0.Add(time.Second)) || ID(7, t0) != uint64(t0.Unix())*100000+7 {
		t.Error("incident IDs collide or changed")
	}
}

func TestSummaryWording(t *testing.T) {
	tests := []struct {
		name string
		inc  Incident
		now  time.Time
		want string
	}{
		{"open, measured, several unaffected", Incident{ServiceName: "Acme", Severity: status.Major, StartedAt: t0,
			Detail: Detail{Models: []string{"a", "b"}, Healthy: []string{"c", "d"}, MinSuccess: 0.5, Series: []Point{{At: t0, Success: 0.5}}}},
			at(7), "About half of our requests to a and b failed at the worst point; ongoing for 7 min. C and d were unaffected."},
		{"healthy models with none affected are not mentioned", Incident{ServiceName: "Acme", Severity: status.Partial, StartedAt: t0,
			ResolvedAt: at(3), Detail: Detail{Healthy: []string{"c"}, MinSuccess: 1}},
			at(9), "Acme had a partial outage; the incident lasted 3 min."},
		{"with a lead", Incident{ServiceName: "Acme", Severity: status.Degraded, StartedAt: t0, ResolvedAt: at(90),
			OfficialStartedAt: at(61), Detail: Detail{MinSuccess: 1}},
			at(99), "Acme was degraded, with slow or failing responses; the incident lasted 1 h 30 min. We detected it 1 h 1 min before the official status page."},
		{"the vendor was first: no lead is claimed", Incident{ServiceName: "Acme", Severity: status.Major, StartedAt: t0, ResolvedAt: at(4),
			OfficialStartedAt: at(-1), Detail: Detail{MinSuccess: 1}},
			at(9), "Acme had a major outage; the incident lasted 4 min."},
		{"a series with nothing below one", Incident{ServiceName: "Acme", Severity: status.Major, Current: status.Major, StartedAt: t0,
			Detail: Detail{MinSuccess: 1, Series: []Point{{At: t0, Success: 1}}}},
			t0, "Acme had a major outage; ongoing for under a minute."},
	}

	for _, tc := range tests {
		inc := tc.inc
		if got := Summarise(&inc, tc.now); got != tc.want {
			t.Errorf("%s:\n got  %q\n want %q", tc.name, got, tc.want)
		}
	}
}

// An incident opened from the provider's page says so in its own record, in
// its timeline and in its summary, and one stored before the record carried a
// source is still told apart by its first line.
func TestAnIncidentKnowsItCameFromTheOfficialPage(t *testing.T) {
	m := NewManager()

	var inc Incident

	for i := 0; i < 3; i++ {
		for _, ev := range m.Observe(official(status.Major), at(i)) {
			inc = ev.Incident
		}
	}

	if inc.ID == 0 || inc.Detail.Source != SourceOfficial || !inc.FromOfficial() {
		t.Fatalf("source = %q, from official = %v", inc.Detail.Source, inc.FromOfficial())
	}

	if got, want := inc.Detail.Timeline[1].Text, fmt.Sprintf("Incident opened: the official status page reported a problem on %d readings in a row.", OpenAfter); got != want {
		t.Errorf("timeline = %q, want %q", got, want)
	}

	for _, line := range inc.Detail.Timeline {
		if strings.Contains(line.Text, "windows") || strings.Contains(line.Text, "Success rate") || strings.Contains(line.Text, "Our probes") {
			t.Errorf("the timeline claims a measurement: %q", line.Text)
		}
	}

	// Recovery is what the page says, not a success rate.
	for i := 3; i < 16; i++ {
		for _, ev := range m.Observe(official(status.Operational), at(i)) {
			inc = ev.Incident
		}
	}

	if inc.Open() {
		t.Fatal("the incident did not resolve")
	}

	for _, line := range inc.Detail.Timeline {
		if strings.Contains(line.Text, "Success rate") {
			t.Errorf("the timeline claims a measurement: %q", line.Text)
		}
	}

	if !strings.HasPrefix(inc.Summary, "The official Acme status page reported a problem. We showed it as a major outage. The incident lasted ") {
		t.Errorf("summary = %q", inc.Summary)
	}

	// Stored before Detail.Source existed.
	old := Incident{Detail: Detail{Timeline: []Entry{{Text: "The official status page reports major outage."}}}}
	if !old.FromOfficial() {
		t.Error("an older official incident is not recognised by its first line")
	}

	measured := Incident{Detail: Detail{Timeline: []Entry{{Text: "Our probes see most requests failing."}}}}
	if measured.FromOfficial() {
		t.Error("a measured incident is taken for an official one")
	}
}

// A lead that rounds to no minutes is not claimed in the summary either.
func TestALeadUnderHalfAMinuteIsNotClaimed(t *testing.T) {
	inc := Incident{ServiceName: "Acme", Severity: status.Major, StartedAt: at(0), ResolvedAt: at(30),
		OfficialStartedAt: at(0).Add(20 * time.Second), Detail: Detail{MinSuccess: 1}}

	if got := Summarise(&inc, at(40)); strings.Contains(got, "before the official status page") {
		t.Errorf("summary claims a lead of 20 seconds: %q", got)
	}

	inc.OfficialStartedAt = at(0).Add(31 * time.Second)

	if got := Summarise(&inc, at(40)); !strings.Contains(got, "1 min before the official status page") {
		t.Errorf("summary = %q", got)
	}
}
