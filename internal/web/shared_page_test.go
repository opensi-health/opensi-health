package web

import (
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// We read one part of a page that another owner publishes. Its other parts
// may be in trouble, so the sentence names the part and never speaks of the
// whole page.
func TestAPartOfAnotherOwnersPageIsNotTheWholePage(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	v := &engine.Service{
		Def: &catalog.Service{Name: "Replicate", Official: &catalog.OfficialSpec{
			Owner: "Cloudflare", URL: "https://www.cloudflarestatus.com/api/v2/summary.json#component=Replicate",
		}},
		Status: status.Operational, Official: status.Operational, HasO: true,
		Source: engine.SourceOfficial, OfficialAt: now,
	}

	if got, want := Answer(v, false), "Cloudflare’s status page reports no problem with Replicate"; got != want {
		t.Errorf("answer = %q, want %q", got, want)
	}

	if got, want := answerDetail(v, now, false), "We last read it just now, and we don’t make our own calls to this service."; got != want {
		t.Errorf("detail = %q, want %q", got, want)
	}

	// A page read whole keeps the plain sentence.
	v.Def.Official.URL = "https://www.cloudflarestatus.com/api/v2/summary.json"
	if got, want := Answer(v, false), "Cloudflare’s status page reports no problem"; got != want {
		t.Errorf("whole page: answer = %q, want %q", got, want)
	}
}
