// Package gemini probes the Gemini API: the models list for liveness and
// streamGenerateContent for inference.
package gemini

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

const (
	// Kind is the catalog name of this prober.
	Kind = "llm.gemini"

	defaultBase = "https://generativelanguage.googleapis.com/v1beta"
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
			return request(ctx, http.MethodGet, base+"/models?pageSize=1", key, nil)
		})
	}

	payload, _ := json.Marshal(map[string]any{
		"contents": []map[string]any{{
			"role":  "user",
			"parts": []map[string]string{{"text": probe.Prompt}},
		}},
		"generationConfig": map[string]any{"maxOutputTokens": probe.TokenLimit(m)},
	})

	// The catalog may write the model with or without the "models/" prefix.
	model := url.PathEscape(strings.TrimPrefix(m.Target, "models/"))
	target := base + "/models/" + model + ":streamGenerateContent?alt=sse"

	return kit.Infer(ctx, p.d, m, func(ctx context.Context) (*http.Request, error) {
		return request(ctx, http.MethodPost, target, key, payload)
	}, Extract)
}

// request sends the key as a header. The API also takes ?key=, which would
// put the secret into every access log between here and Google.
func request(ctx context.Context, method, target, key string, payload []byte) (*http.Request, error) {
	req, err := kit.Request(ctx, method, target, payload)
	if err != nil {
		return nil, err
	}

	req.Header.Set("x-goog-api-key", key)

	return req, nil
}

// Extract returns the reply text of one GenerateContentResponse chunk,
// leaving out thought parts.
func Extract(data []byte) string {
	var chunk struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}

	if json.Unmarshal(data, &chunk) != nil || len(chunk.Candidates) == 0 {
		return ""
	}

	var sb strings.Builder

	for _, part := range chunk.Candidates[0].Content.Parts {
		if !part.Thought {
			sb.WriteString(part.Text)
		}
	}

	return sb.String()
}
