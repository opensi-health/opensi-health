package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// The OpenAPI document is read by people, in an API explorer and on the docs
// page: every title, summary and description in it follows the site's
// wording rule. "Super Intelligence" in full, never "AI" or "SI".
func TestTheOpenAPIDocumentNamesTheSubjectInFull(t *testing.T) {
	f := newFixture(t)

	raw, err := f.openapi(&gofr.Context{Context: httpx.With(context.Background(), &httpx.Exchange{}), Request: request{}})
	if err != nil {
		t.Fatal(err)
	}

	b, err := json.Marshal(raw.(response.Raw).Data)
	if err != nil {
		t.Fatal(err)
	}

	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}

	n := 0

	var walk func(path string, v any)

	walk = func(path string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				walk(path+"."+k, val)
			}
		case []any:
			for _, val := range x {
				walk(path+"[]", val)
			}
		case string:
			if !strings.HasSuffix(path, ".description") && !strings.HasSuffix(path, ".summary") && !strings.HasSuffix(path, ".title") {
				return
			}

			n++

			for _, s := range wording.Slips(x) {
				t.Errorf("%s: %q", path, s)
			}
		}
	}

	walk("", doc)

	info := doc.(map[string]any)["info"].(map[string]any)
	if d, _ := info["description"].(string); wording.Count(d) != 1 {
		t.Errorf("the document's description does not name Super Intelligence once: %q", d)
	}

	if n < 20 {
		t.Fatalf("only %d human-readable strings were read", n)
	}
}

// I28 in docs/INVARIANTS.md: the data API says what a service's uptime
// figures were measured with. For a service whose only checks test that its
// API server answers, uptime_basis is "endpoint_answered" and the figures are
// also given as endpoint_answered_24h and _90d; a service we call says
// "model_calls" and has no endpoint fields.
func TestI28TheAPISaysWhatAnUptimeFigureMeasures(t *testing.T) {
	a := &API{}

	reached := &engine.Service{Def: &catalog.Service{Slug: "r", Name: "R"}}
	reached.HasUptime, reached.Uptime24h, reached.Has90d, reached.Uptime90d, reached.Reach = true, 1, true, 0.999, true

	got := a.serviceJSON(reached, false)
	if got.UptimeBasis != "endpoint_answered" || got.EndpointAnswered24h == nil || *got.EndpointAnswered24h != 1 ||
		got.EndpointAnswered90d == nil || *got.EndpointAnswered90d != 0.999 {
		t.Errorf("reached: basis %q, endpoint %v %v", got.UptimeBasis, got.EndpointAnswered24h, got.EndpointAnswered90d)
	}

	called := &engine.Service{Def: &catalog.Service{Slug: "c", Name: "C"}}
	called.HasUptime, called.Uptime24h = true, 0.98

	got = a.serviceJSON(called, false)
	if got.UptimeBasis != "model_calls" || got.EndpointAnswered24h != nil || got.Uptime24h == nil {
		t.Errorf("called: basis %q, endpoint %v, uptime %v", got.UptimeBasis, got.EndpointAnswered24h, got.Uptime24h)
	}

	none := &engine.Service{Def: &catalog.Service{Slug: "n", Name: "N"}}
	if got = a.serviceJSON(none, false); got.UptimeBasis != "" {
		t.Errorf("a service with no figure has basis %q", got.UptimeBasis)
	}
}
