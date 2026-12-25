package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// submitted stands for the submitted websites: one we check, and one whose
// status page we read.
func submitted(host string) (SiteJSON, bool) {
	since := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	checks, answered := 288, 287

	switch host {
	case "acmebot.ai":
		return SiteJSON{Host: host, Source: "website", State: "answering", Since: since, Checks24h: &checks, Answered24h: &answered}, true
	case "paged.ai":
		return SiteJSON{Host: host, Source: "official", State: "operational", Since: since}, true
	}

	return SiteJSON{}, false
}

// The answer about a website claims nothing about a product: it has neither a
// status nor an uptime, whatever is added to it later.
func TestASubmittedWebsiteHasNoStatusAndNoUptime(t *testing.T) {
	f := newFixture(t)

	get := func(host string) (map[string]any, error) {
		out, err := f.site(&gofr.Context{
			Context: httpx.With(context.Background(), &httpx.Exchange{IP: "203.0.113.9"}), Request: request{path: map[string]string{"host": host}},
		})
		if err != nil {
			return nil, err
		}

		b, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}

		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}

		return m, nil
	}

	own, err := get("acmebot.ai")
	if err != nil || own["checks_24h"] != 288.0 || own["answered_24h"] != 287.0 || own["source"] != "website" || own["state"] != "answering" ||
		own["since"] != "2026-12-20T08:00:00Z" {
		t.Errorf("%v, %v", own, err)
	}

	paged, err := get("paged.ai")
	if err != nil || paged["source"] != "official" {
		t.Errorf("%v, %v", paged, err)
	}

	if _, has := paged["checks_24h"]; has {
		t.Error("a site read from its status page has a count of our checks")
	}

	for _, m := range []map[string]any{own, paged} {
		for _, never := range []string{"status", "uptime", "uptime_24h", "uptime_90d"} {
			if _, has := m[never]; has {
				t.Errorf("the answer has the key %q", never)
			}
		}
	}

	if _, err := get("nobody.ai"); err == nil {
		t.Error("a website we do not track has an answer")
	}

	// It shares the public limit.
	var last error
	for range f.PublicLimit.Max() + 1 {
		_, last = get("acmebot.ai")
	}

	if e, ok := last.(httpx.Error); !ok || e.Code != 429 {
		t.Errorf("past the limit: %v", last)
	}
}

// Without the switch there is no such endpoint in the document either.
func TestTheDocumentLeavesOutWebsitesWhereThereAreNone(t *testing.T) {
	f := newFixture(t)
	f.Site = nil

	if _, has := f.Spec()["paths"].(obj)["/sites/{host}"]; has {
		t.Error("the document lists an endpoint that does not exist")
	}
}
