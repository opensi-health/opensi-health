package sim

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

func TestSimulateCauseGivesAServiceAnIncidentThatNamesTheProvider(t *testing.T) {
	b := simBundle(t)
	s := &Sim{Catalog: func() *catalog.Catalog { return b.Catalog }, Getenv: func(string) string { return "" }, Cause: "acme:app", ForceFrom: t0}
	svc := b.Catalog.Service("acme")

	if st := s.official(svc, t0.Add(30*time.Second)); st.State != probe.OfficialOperational || st.Said != "" {
		t.Errorf("before the page says anything: %+v", st)
	}

	st := s.official(svc, t0.Add(2*time.Minute))
	words := probe.UnpackWords(st.Said)

	if st.State != probe.OfficialPartial || words.Title != st.IncidentTitle || len(words.Updates) != 1 ||
		!strings.Contains(words.Updates[0].Text, "due to an ongoing App outage.") {
		t.Errorf("state = %+v, words = %+v", st, words)
	}

	if other := s.official(b.Catalog.Service("app"), t0.Add(2*time.Minute)); other.Said != "" {
		t.Errorf("another service says it too: %q", other.Said)
	}
}
