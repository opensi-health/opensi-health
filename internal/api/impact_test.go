package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/httpx"
)

func TestTheImpactAPIKeepsTheClaimsApart(t *testing.T) {
	f := newFixture(t)
	f.cat.Links = []*catalog.Link{{Service: "hush", Uses: "acme", Kind: "hosting", Strength: "part", Part: "the dashboard",
		Source: "https://hush.example.test/s", Quote: "We run on Acme.", SaidBy: "service", Checked: "2026-12-12", CheckedAt: now}}
	f.eng.Build(now)

	ex := &httpx.Exchange{IP: "203.0.113.9"}
	ctx := &gofr.Context{Context: httpx.With(context.Background(), ex), Request: request{path: map[string]string{"slug": "acme"}}}

	read := func(v any, err error) string {
		if err != nil {
			t.Fatal(err)
		}

		b, _ := json.Marshal(v.(response.Response).Data)

		return string(b)
	}

	all, one := read(f.impactAll(ctx)), read(f.impactOne(ctx))

	for _, body := range []string{all, one} {
		for _, want := range []string{`"slug":"acme"`, `"status_known":true`, `"service":"hush"`, `"claim":"uses"`, `"strength":"part"`,
			`"part":"the dashboard"`, `"quote":"We run on Acme."`, `"checked":"2026-12-12"`, `"same_incident":false`} {
			if !strings.Contains(body, want) {
				t.Errorf("lacks %s: %s", want, body)
			}
		}

		if strings.Contains(body, `"cause"`) || strings.Contains(body, "caused") {
			t.Errorf("says a cause: %s", body)
		}
	}

	if got := ex.ResponseHeader("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("origin %q", got)
	}

	svc := f.serviceJSON(f.eng.Snapshot().Service("hush"), true)
	f.links(&svc, f.eng.Snapshot())

	if len(svc.Uses) != 1 || svc.Uses[0].Slug != "acme" || svc.Uses[0].Claim != "uses" || len(svc.UsedBy) != 0 {
		t.Errorf("uses %+v used_by %+v", svc.Uses, svc.UsedBy)
	}

	ctx.Request = request{path: map[string]string{"slug": "nope"}}
	if _, err := f.impactOne(ctx); err == nil {
		t.Error("an unknown slug answers")
	}

	spec, _ := json.Marshal(f.Spec())
	for _, want := range []string{`"/impact"`, `"/impact/{slug}"`, "used_by", "vendor_named_it"} {
		if !strings.Contains(string(spec), want) {
			t.Errorf("the OpenAPI document lacks %s", want)
		}
	}

	if strings.Contains(string(spec), "both_in_trouble") {
		t.Error("the OpenAPI document still holds both_in_trouble")
	}
}
