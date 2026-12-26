package main

import (
	"slices"
	"testing"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// The providers offered for a check the customer runs come from the real
// catalog: each with how it is called, where, and its cheapest model; a
// service we have no model monitor of is not offered.
func TestCallableServicesComeFromTheCatalog(t *testing.T) {
	b, err := (&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()}).Load()
	if err != nil {
		t.Fatal(err)
	}

	refs := map[string]struct{ kind, base, model string }{}
	offered := 0

	for _, def := range b.Catalog.Services {
		ref := callable(def)
		if ref.ID != def.ID || ref.Slug != def.Slug || ref.Name != def.Name {
			t.Fatalf("%s: %+v", def.Slug, ref)
		}

		if ref.Kind != "" {
			offered++

			if ref.Model == "" {
				t.Errorf("%s is offered with no model", def.Slug)
			}
		}

		refs[def.Slug] = struct{ kind, base, model string }{ref.Kind, ref.BaseURL, ref.Model}
	}

	if got := refs["openai"]; got.kind != "llm.openai" || got.base != "https://api.openai.com/v1" || got.model != "gpt-6-luna" {
		t.Errorf("openai = %+v", got)
	}

	if got := refs["anthropic"]; got.kind != "llm.anthropic" || got.base != "https://api.anthropic.com" || got.model != "claude-haiku-5-5" {
		t.Errorf("anthropic = %+v", got)
	}

	if offered < 5 || offered == len(b.Catalog.Services) {
		t.Errorf("%d of %d services offered", offered, len(b.Catalog.Services))
	}
}

// A product's name finds its service in a search, as on the home page.
func TestI57ServicesCarryTheirProductNames(t *testing.T) {
	b, err := (&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()}).Load()
	if err != nil {
		t.Fatal(err)
	}

	for slug, want := range map[string]string{"openai": "ChatGPT", "anthropic": "Claude", "xai": "Grok API", "grok": "grok-app"} {
		if got := callable(b.Catalog.Resolve(slug)).Aliases; !slices.Contains(got, want) {
			t.Errorf("%s is searched by %v, not %s", slug, got, want)
		}
	}
}
