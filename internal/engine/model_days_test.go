package engine

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// A model's day is coloured only by incidents about that model: ones our
// calls to it opened, and ones the provider filed for it. An outage of the
// whole service, or of another model, leaves a model that answered every
// call that day operational, beside its 100% figure.
func TestAModelsDayIsColouredOnlyByItsOwnIncidents(t *testing.T) {
	f := newFixture(t)
	small := f.monitor("acme", catalog.ModeInference, "small")

	started := f.now.Add(-30 * time.Minute)
	inc := func(sev status.Status, d incident.Detail) *incident.Incident {
		return &incident.Incident{ServiceID: 1, Severity: sev, StartedAt: started, ResolvedAt: started.Add(10 * time.Minute), Detail: d}
	}

	today := func(incs []*incident.Incident) Day {
		days := f.eng.history([]uint32{small.ID}, modelIncidents(incs, small), nil, f.now).Days

		return days[len(days)-1]
	}

	service := inc(status.Partial, incident.Detail{Source: incident.SourceOfficial})
	other := inc(status.Degraded, incident.Detail{Source: incident.SourceOfficial, Model: "Big"})

	if d := today([]*incident.Incident{service, other}); d.Status.Bad() {
		t.Fatalf("with only the service's and another model's incidents, today = %s, want no outage colour", d.Status.Label())
	}

	// The provider's incident for this model, named as its page writes it.
	filed := inc(status.Degraded, incident.Detail{Source: incident.SourceOfficial, Model: "small"})
	if d := today([]*incident.Incident{service, filed}); d.Status != status.Degraded {
		t.Errorf("with the provider's incident for the model, today = %s, want degraded", d.Status.Label())
	}

	// One our calls opened, listing the model among those that failed.
	measured := inc(status.Major, incident.Detail{Models: []string{"Small"}})
	if d := today([]*incident.Incident{service, measured}); d.Status != status.Major {
		t.Errorf("with our incident on the model, today = %s, want major outage", d.Status.Label())
	}
}

func TestNamesModelComparesNamesLoosely(t *testing.T) {
	m := &catalog.Monitor{Name: "Claude Haiku 5.5", Target: "claude-haiku-5-5"}

	for model, want := range map[string]bool{
		"Claude Haiku 5.5": true, "claude haiku 5.5": true, "claude-haiku-5-5": true,
		"Claude Haiku 5": false, "Claude Sonnet 5.5": false, "": false,
	} {
		if got := namesModel(&incident.Incident{Detail: incident.Detail{Model: model}}, m); got != want {
			t.Errorf("namesModel(%q) = %v, want %v", model, got, want)
		}
	}
}
