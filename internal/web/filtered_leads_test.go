package web

import (
	"strings"
	"testing"
	"time"
)

// A narrowed incident list says what we noticed first of its own services
// only, and not of the rest.
func TestFilteredIncidentsKeepTheirOwnLeads(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	incs := w.Engine.Snapshot().Incidents
	if len(incs) == 0 {
		t.Fatal("the fixture has no incident")
	}

	for _, inc := range incs {
		inc.OfficialStartedAt = inc.StartedAt.Add(12 * time.Minute)
	}

	const heading = "When we noticed first"

	if !strings.Contains(do(t, w.incidents, in{}).body, heading) {
		t.Fatal("the whole list does not say what we noticed first")
	}

	if body := do(t, w.incidents, in{query: map[string]string{"service": "openai"}}).body; strings.Contains(body, heading) {
		t.Error("a list narrowed to OpenAI says what we noticed first of another service")
	}

	if body := do(t, w.incidents, in{query: map[string]string{"service": "anthropic"}}).body; !strings.Contains(body, heading) {
		t.Error("a list narrowed to Anthropic lost its own lead")
	}
}
