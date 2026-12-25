package api

import (
	"encoding/json"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
)

// StatusSample is the body GET /api/v1/status answers for s, cut to one
// service: the first with a status. It is made by the code that answers the
// request, so the sample the docs show cannot drift from the answer. It is
// "" when none has a status.
func StatusSample(s *engine.Snapshot, baseURL string, now func() time.Time) string {
	a := &API{Deps{BaseURL: baseURL, Now: now}}

	for _, v := range s.Services {
		j := a.serviceJSON(v, false)
		if j.Status == "no-data" {
			continue
		}

		b, err := json.MarshalIndent(map[string]any{"data": map[string]any{
			"generated_at": s.At, "monitoring_degraded": s.MonitoringDegraded, "sample_data": s.Sample, "services": []ServiceJSON{j},
		}}, "", "  ")
		if err != nil {
			return ""
		}

		return string(b)
	}

	return ""
}
