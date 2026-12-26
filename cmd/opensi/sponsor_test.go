package main

import (
	"testing"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// Nobody whose status we show can buy the sign: the form knows a company by
// each website the catalog has of it, and by what is under one.
func TestTheSignIsNotForThoseWeTrack(t *testing.T) {
	holder, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	for _, host := range []string{
		"openai.com", "chatgpt.com", "anthropic.com", "claude.ai", "www.perplexity.ai", "groq.com", "cursor.com", "midjourney.com", "replicate.com", "status.cohere.com",
	} {
		if name, ok := listedAt(holder, host); !ok || name == "" {
			t.Errorf("%s is not known", host)
		}
	}

	for _, host := range []string{"acme.com", "notopenai.com", "com", ""} {
		if name, ok := listedAt(holder, host); ok {
			t.Errorf("%q is taken for %s", host, name)
		}
	}
}
