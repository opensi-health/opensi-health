// Package anthropic probes the Claude API: the models list for liveness and
// a streaming Messages call for inference.
package anthropic

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kit"
)

const (
	// Kind is the catalog name of this prober.
	Kind = "llm.anthropic"

	defaultBase = "https://api.anthropic.com"
	apiVersion  = "2023-06-01"
)

func init() { probe.Register(Kind, New) }

type prober struct{ d probe.Deps }

// New builds the prober.
func New(d probe.Deps) probe.Prober { return &prober{d: d} }

func (*prober) Kind() string { return Kind }

func (p *prober) Probe(ctx context.Context, m *catalog.Monitor) probe.Result {
	key := p.d.Getenv(m.KeyEnv)
	if key == "" {
		return kit.Refuse(p.d, m)
	}

	base := kit.Base(p.d, m)
	if base == "" {
		base = defaultBase
	}

	if m.Mode == catalog.ModeLiveness {
		return kit.Live(ctx, p.d, m, func(ctx context.Context) (*http.Request, error) {
			return request(ctx, http.MethodGet, base+"/v1/models?limit=1", key, nil)
		})
	}

	// No temperature: the current Claude models reject sampling parameters
	// other than the default.
	body := map[string]any{
		"model":      m.Target,
		"max_tokens": probe.TokenLimit(m),
		"stream":     true,
		"messages":   []map[string]string{{"role": "user", "content": probe.Prompt}},
	}

	// Claude models reason unless told not to, and the output limit of a
	// probe is gone before the first visible word.
	if m.Thinking != "" {
		body["thinking"] = map[string]string{"type": m.Thinking}
	}

	payload, _ := json.Marshal(body)

	return kit.Infer(ctx, p.d, m, func(ctx context.Context) (*http.Request, error) {
		return request(ctx, http.MethodPost, base+"/v1/messages", key, payload)
	}, Extract)
}

func request(ctx context.Context, method, target, key string, payload []byte) (*http.Request, error) {
	req, err := kit.Request(ctx, method, target, payload)
	if err != nil {
		return nil, err
	}

	req.Header.Set("x-api-key", key)
	req.Header.Set("anthropic-version", apiVersion)

	return req, nil
}

// Extract returns the text of a content_block_delta frame. Thinking deltas
// and every other event type carry no reply text.
func Extract(data []byte) string {
	var ev struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	}

	if json.Unmarshal(data, &ev) != nil || ev.Type != "content_block_delta" || ev.Delta.Type != "text_delta" {
		return ""
	}

	return ev.Delta.Text
}
