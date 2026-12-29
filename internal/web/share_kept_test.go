package web

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A share image has one address, is drawn once a minute, and few of them are
// held at a time. Past the number of incidents drawn in one minute a link shows
// the picture of the incident's service.
func TestAShareImageIsDrawnOnceAMinute(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	if len(s.Incidents) == 0 {
		t.Fatal("the sample has no incident")
	}

	id := idOf(s.Incidents[0])

	for _, name := range []string{"incident-0" + id, "incident-000" + id, "incident-+" + id, "incident-", "incident-99999999999999999999"} {
		if _, err := w.picture(name); err == nil {
			t.Errorf("%s has a picture", name)
		}
	}

	first, err := w.picture("incident-" + id)
	if err != nil {
		t.Fatal(err)
	}

	if again, _ := w.picture("incident-" + id); &again[0] != &first[0] || w.pictures.incidents != 1 {
		t.Error("the same picture was drawn twice in a minute")
	}

	w.pictures.incidents = incidentPictures
	delete(w.pictures.of, "incident-"+id)

	if _, err := w.picture("incident-" + id); err != nil {
		t.Fatal(err)
	}

	if _, ok := w.pictures.of[s.Incidents[0].Service]; !ok || len(w.pictures.of) != 1 {
		t.Errorf("held %d pictures, want that of the service alone", len(w.pictures.of))
	}

	for i := range picturesKept {
		w.pictures.of[strconv.Itoa(i)] = cached{at: w.Now()}
	}

	if _, err := w.picture("site"); err != nil || len(w.pictures.of) > picturesKept {
		t.Errorf("%d pictures are held, want at most %d (%v)", len(w.pictures.of), picturesKept, err)
	}

	if fetch(t, w, "/incidents/00"+id).code != 404 {
		t.Error("an incident has a second address")
	}
}

// Every name of every service, asked for twice in a minute, is drawn once: one
// picture for a service, and one for each product with a page of its own.
func TestAServicesNamesShareOnePicture(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	var names []string
	for _, v := range s.Services {
		names = append(append(names, v.Def.Slug), v.Def.Aliases...)
	}

	drawn := map[string]*byte{}

	for round := range 2 {
		for _, name := range names {
			b, err := w.picture(name)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}

			if round == 1 && drawn[name] != &b[0] {
				t.Errorf("%s was drawn again", name)
			}

			drawn[name] = &b[0]
		}
	}

	if n := len(w.pictures.of); n >= len(names) || n >= picturesKept/2 {
		t.Errorf("%d names hold %d pictures, too near the limit of %d", len(names), n, picturesKept)
	}
}

// What the image says of a state in which there is no plain level of now.
func TestTheShareImageSaysWhatIsNotKnown(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := *w.Engine.Snapshot().Public()
	v := *s.Service("openai")

	inc := &incident.Incident{ID: 1, ServiceID: v.Def.ID, Service: "openai", ServiceName: v.Def.Name, StartedAt: now.AddDate(-1, 0, 0), Severity: status.Degraded, Current: status.Degraded}
	inc.Detail.Source, inc.Detail.OfficialTitle, inc.Detail.LongRunning = incident.SourceOfficial, "Login page slow", true

	got := w.shareOfIncident(&s, inc, now)
	if got.State != "Long-running" || got.Status != status.NoData || !strings.Contains(got.Line, strconv.Itoa(now.Year()-1)) || !strings.Contains(got.Line, "not counted as down") {
		t.Errorf("a long-running incident says %+v", got)
	}

	// The page's own words stand under a level the page gives, and under no
	// worse one of ours.
	inc.Detail.LongRunning, inc.StartedAt = false, now.Add(-time.Hour)
	v.Open, v.Status, v.Official = inc, status.Major, status.Degraded

	if got := w.shareOfService(&s, &v, now); got.Line == "Login page slow" {
		t.Errorf("a level of ours stands over the page's words: %+v", got)
	}

	v.Official = status.Major
	if got := w.shareOfService(&s, &v, now); got.Line != "Login page slow" {
		t.Errorf("the page's level is without its words: %+v", got)
	}

	s.MonitoringDegraded = true
	if got := w.shareOfIncident(&s, inc, now); got.State != "No fresh reading" || got.Status != status.NoData {
		t.Errorf("with late checks an incident says %+v", got)
	}

	if got := statusShareDesc(&v, true); got != checksLate {
		t.Errorf("with late checks the line says %q", got)
	}
}
