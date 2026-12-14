// Package openai probes OpenAI and every API that speaks its chat
// completions protocol: Azure OpenAI, Groq, Mistral, DeepSeek, xAI, Together,
// Fireworks, Cerebras, Perplexity, OpenRouter, DashScope, Moonshot, Vercel.
package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kit"
)

// Kind is the catalog name of this prober.
const Kind = "llm.openai"

func init() { probe.Register(Kind, New) }

type prober struct{ d probe.Deps }

// New builds the prober.
func New(d probe.Deps) probe.Prober { return &prober{d: d} }

func (*prober) Kind() string { return Kind }

func (p *prober) Probe(ctx context.Context, m *catalog.Monitor) probe.Result {
	key := p.d.Getenv(m.KeyEnv)
	base := baseURL(p.d, m)

	if base == "" || (m.KeyEnv != "" && key == "") {
		return kit.Refuse(p.d, m)
	}

	if m.Mode == catalog.ModeLiveness {
		return kit.Live(ctx, p.d, m, func(ctx context.Context) (*http.Request, error) {
			return request(ctx, m, http.MethodGet, base+"/models", key, nil)
		})
	}

	return kit.Infer(ctx, p.d, m, func(ctx context.Context) (*http.Request, error) {
		return request(ctx, m, http.MethodPost, base+"/chat/completions", key, body(base, m))
	}, Extract)
}

// baseURL resolves the API root. An Azure endpoint from the environment is
// the bare resource URL ("https://x.openai.azure.com"), so the OpenAI v1 path
// is added unless the operator already wrote one.
func baseURL(d probe.Deps, m *catalog.Monitor) string {
	base := kit.Base(d, m)
	if base == "" || m.BaseURL != "" {
		return base
	}

	if u, err := url.Parse(base); err == nil && strings.Trim(u.Path, "/") == "" {
		return base + "/openai/v1"
	}

	return base
}

func request(ctx context.Context, m *catalog.Monitor, method, target, key string, payload []byte) (*http.Request, error) {
	req, err := kit.Request(ctx, method, target, payload)
	if err != nil {
		return nil, err
	}

	if payload != nil {
		req.Header.Set("Accept", "text/event-stream")
	}

	if key == "" {
		return req, nil
	}

	switch m.Auth {
	case "api-key":
		req.Header.Set("api-key", key)
	case "x-api-key":
		req.Header.Set("x-api-key", key)
	case "query":
		// The only style that puts the key in the URL. Nothing here logs or
		// returns the request, and no catalog entry uses it.
		q := req.URL.Query()
		q.Set("key", key)
		req.URL.RawQuery = q.Encode()
	default:
		req.Header.Set("Authorization", "Bearer "+key)
	}

	return req, nil
}

// body is the chat completions request. OpenAI's own API (and Azure's copy of
// it) names the output cap max_completion_tokens and rejects a non-default
// temperature on its reasoning models; everyone else takes the classic pair.
func body(base string, m *catalog.Monitor) []byte {
	req := map[string]any{
		"model":    m.Target,
		"messages": []map[string]string{{"role": "user", "content": probe.Prompt}},
		"stream":   true,
		// Without this the stream never says what the call used.
		"stream_options": map[string]bool{"include_usage": true},
	}

	if firstParty(base, m) {
		req["max_completion_tokens"] = probe.TokenLimit(m)
	} else {
		req["max_tokens"] = probe.TokenLimit(m)
		req["temperature"] = 0
	}

	b, _ := json.Marshal(req)

	return b
}

func firstParty(base string, m *catalog.Monitor) bool {
	if m.BaseEnv != "" && m.BaseURL == "" {
		return true
	}

	u, err := url.Parse(base)
	if err != nil {
		return false
	}

	host := u.Hostname()

	return host == "api.openai.com" || strings.HasSuffix(host, ".openai.azure.com") ||
		strings.HasSuffix(host, ".cognitiveservices.azure.com")
}

// Extract returns the text carried by one chat completions chunk.
func Extract(data []byte) string {
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
		} `json:"choices"`
	}

	if json.Unmarshal(data, &chunk) != nil || len(chunk.Choices) == 0 {
		return ""
	}

	return chunk.Choices[0].Delta.Content
}
