package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

const secret = "sk-ant-test-secret"

const okStream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","role":"assistant","content":[],"usage":{"input_tokens":17,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: ping
data: {"type":"ping"}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}

event: message_stop
data: {"type":"message_stop"}

`

// A reply that only thinks never says OK, even if the thought contains it.
const wrongStream = `event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"I should say OK"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello"}}

event: message_stop
data: {"type":"message_stop"}

`

func TestProbe(t *testing.T) {
	kittest.Run(t, kittest.LLM{
		New: New,
		Monitor: func(base, mode string) *catalog.Monitor {
			return &catalog.Monitor{Kind: Kind, Mode: mode, Target: "claude-test", BaseURL: base, KeyEnv: "ANTHROPIC_API_KEY"}
		},
		Env: map[string]string{"ANTHROPIC_API_KEY": secret}, KeyEnv: "ANTHROPIC_API_KEY",
		OK: []byte(okStream), Wrong: []byte(wrongStream), ContentType: "text/event-stream",
		Check: func(t *testing.T, r *http.Request) {
			if r.Header.Get("x-api-key") != secret || r.Header.Get("anthropic-version") != apiVersion {
				t.Errorf("headers = %v", r.Header)
			}

			if strings.Contains(r.URL.String(), secret) {
				t.Errorf("key leaked into the URL: %s", r.URL)
			}

			switch r.Method {
			case http.MethodGet:
				if r.URL.Path != "/v1/models" {
					t.Errorf("liveness path = %s", r.URL.Path)
				}
			case http.MethodPost:
				if r.URL.Path != "/v1/messages" {
					t.Errorf("inference path = %s", r.URL.Path)
				}

				var body map[string]any

				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &body)

				if body["model"] != "claude-test" || body["stream"] != true || body["max_tokens"] != float64(probe.MaxTokens) {
					t.Errorf("body = %s", raw)
				}
			}
		},
	})
}

// A model that reasons first would spend the five tokens of a probe before
// its first visible word, so the catalog can tell it not to.
func TestThinkingIsSentOnlyWhereTheCatalogSaysSo(t *testing.T) {
	for _, thinking := range []string{"", "disabled"} {
		var body map[string]any

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, _ = io.WriteString(w, okStream)
		}))

		m := &catalog.Monitor{Kind: Kind, Mode: catalog.ModeInference, Target: "x", BaseURL: srv.URL, KeyEnv: "K", Thinking: thinking}
		New(kittest.Deps(map[string]string{"K": secret})).Probe(context.Background(), m)
		srv.Close()

		got, sent := body["thinking"].(map[string]any)
		if sent != (thinking != "") || (sent && got["type"] != thinking) {
			t.Errorf("thinking %q sent as %v", thinking, body["thinking"])
		}
	}
}
