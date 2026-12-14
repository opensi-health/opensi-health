package gemini

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

const secret = "AIza-test-secret"

const okStream = `data: {"candidates":[{"content":{"parts":[{"text":"O"}],"role":"model"}}]}

data: {"candidates":[{"content":{"parts":[{"text":"K"}],"role":"model"},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":17,"candidatesTokenCount":2,"thoughtsTokenCount":7}}

`

// A thought that mentions OK is not a reply.
const wrongStream = `data: {"candidates":[{"content":{"parts":[{"text":"say OK","thought":true}],"role":"model"}}]}

data: {"candidates":[{"content":{"parts":[{"text":"Hi"}],"role":"model"},"finishReason":"MAX_TOKENS"}]}

`

func TestProbe(t *testing.T) {
	kittest.Run(t, kittest.LLM{
		New: New,
		Monitor: func(base, mode string) *catalog.Monitor {
			return &catalog.Monitor{Kind: Kind, Mode: mode, Target: "gemini-test", BaseURL: base + "/v1beta", KeyEnv: "GEMINI_API_KEY"}
		},
		Env: map[string]string{"GEMINI_API_KEY": secret}, KeyEnv: "GEMINI_API_KEY",
		OK: []byte(okStream), Wrong: []byte(wrongStream), ContentType: "text/event-stream",
		Check: func(t *testing.T, r *http.Request) {
			if r.Header.Get("x-goog-api-key") != secret {
				t.Errorf("x-goog-api-key = %q", r.Header.Get("x-goog-api-key"))
			}

			if strings.Contains(r.URL.String(), secret) || r.URL.Query().Has("key") {
				t.Errorf("key leaked into the URL: %s", r.URL)
			}

			switch r.Method {
			case http.MethodGet:
				if r.URL.Path != "/v1beta/models" {
					t.Errorf("liveness path = %s", r.URL.Path)
				}
			case http.MethodPost:
				if r.URL.Path != "/v1beta/models/gemini-test:streamGenerateContent" || r.URL.Query().Get("alt") != "sse" {
					t.Errorf("inference URL = %s", r.URL)
				}

				var body struct {
					GenerationConfig struct {
						MaxOutputTokens int `json:"maxOutputTokens"`
					} `json:"generationConfig"`
				}

				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &body)

				if body.GenerationConfig.MaxOutputTokens != probe.MaxTokens || !strings.Contains(string(raw), probe.Prompt) {
					t.Errorf("body = %s", raw)
				}
			}
		},
	})
}
