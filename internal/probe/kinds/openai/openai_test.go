package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

const secret = "sk-test-secret-value"

const okStream = `data: {"choices":[{"delta":{"role":"assistant","content":""}}]}

data: {"choices":[{"delta":{"content":"OK"}}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":17,"completion_tokens":9,"total_tokens":26}}

data: [DONE]

`

const wrongStream = `data: {"choices":[{"delta":{"content":"Sorry"}}]}

data: [DONE]

`

func TestProbe(t *testing.T) {
	kittest.Run(t, kittest.LLM{
		New: New,
		Monitor: func(base, mode string) *catalog.Monitor {
			return &catalog.Monitor{Kind: Kind, Mode: mode, Target: "small-model", BaseURL: base + "/v1", KeyEnv: "K"}
		},
		Env: map[string]string{"K": secret}, KeyEnv: "K",
		OK: []byte(okStream), Wrong: []byte(wrongStream), ContentType: "text/event-stream",
		Check: func(t *testing.T, r *http.Request) {
			if got := r.Header.Get("Authorization"); got != "Bearer "+secret {
				t.Errorf("Authorization = %q", got)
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
				if r.URL.Path != "/v1/chat/completions" {
					t.Errorf("inference path = %s", r.URL.Path)
				}

				var body map[string]any

				raw, _ := io.ReadAll(r.Body)
				if err := json.Unmarshal(raw, &body); err != nil {
					t.Fatalf("body: %v", err)
				}

				if o, _ := body["stream_options"].(map[string]any); o["include_usage"] != true {
					t.Errorf("the request does not ask for usage: %s", raw)
				}

				if body["model"] != "small-model" || body["stream"] != true ||
					body["max_tokens"] != float64(probe.MaxTokens) || body["temperature"] != float64(0) {
					t.Errorf("body = %s", raw)
				}

				if !strings.Contains(string(raw), probe.Prompt) {
					t.Errorf("prompt missing: %s", raw)
				}
			}
		},
	})
}

func TestAuthStyles(t *testing.T) {
	cases := []struct {
		auth  string
		check func(r *http.Request) bool
	}{
		{"", func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer "+secret }},
		{"bearer", func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer "+secret }},
		{"api-key", func(r *http.Request) bool {
			return r.Header.Get("api-key") == secret && r.Header.Get("Authorization") == ""
		}},
		{"x-api-key", func(r *http.Request) bool {
			return r.Header.Get("x-api-key") == secret && r.Header.Get("Authorization") == ""
		}},
		{"query", func(r *http.Request) bool {
			return r.URL.Query().Get("key") == secret && r.Header.Get("Authorization") == ""
		}},
	}

	for _, tc := range cases {
		t.Run("auth="+tc.auth, func(t *testing.T) {
			srv, _ := kittest.Server(t, func(w http.ResponseWriter, r *http.Request, _ <-chan struct{}) {
				if !tc.check(r) {
					t.Errorf("key not sent as %q: %v %s", tc.auth, r.Header, r.URL)
				}

				_, _ = w.Write([]byte(okStream))
			})

			m := &catalog.Monitor{Kind: Kind, Mode: catalog.ModeInference, Target: "m", BaseURL: srv.URL, KeyEnv: "K", Auth: tc.auth}

			got := New(kittest.Deps(map[string]string{"K": secret})).Probe(context.Background(), m)
			if got.Class != probe.OK {
				t.Fatalf("class = %s", got.Class)
			}
		})
	}
}

// Azure gives the endpoint through the environment and names the output cap
// differently; a bare resource URL gets the v1 path added.
func TestAzureBaseFromEnv(t *testing.T) {
	var path string

	var sent map[string]any

	srv, _ := kittest.Server(t, func(w http.ResponseWriter, r *http.Request, _ <-chan struct{}) {
		path = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &sent)
		_, _ = w.Write([]byte(okStream))
	})

	m := &catalog.Monitor{Kind: Kind, Mode: catalog.ModeInference, Target: "my-deployment",
		BaseEnv: "AZURE_OPENAI_ENDPOINT", KeyEnv: "AZURE_OPENAI_API_KEY", Auth: "api-key"}

	env := map[string]string{"AZURE_OPENAI_ENDPOINT": srv.URL + "/", "AZURE_OPENAI_API_KEY": secret}

	got := New(kittest.Deps(env)).Probe(context.Background(), m)
	if got.Class != probe.OK {
		t.Fatalf("class = %s", got.Class)
	}

	if path != "/openai/v1/chat/completions" {
		t.Errorf("path = %s", path)
	}

	if sent["max_completion_tokens"] != float64(probe.MaxTokens) {
		t.Errorf("body = %v", sent)
	}

	if _, has := sent["temperature"]; has {
		t.Errorf("temperature must be left out for OpenAI's own API: %v", sent)
	}

	if _, has := sent["max_tokens"]; has {
		t.Errorf("max_tokens must be left out for OpenAI's own API: %v", sent)
	}

	// No endpoint in the environment: not monitored, no request.
	delete(env, "AZURE_OPENAI_ENDPOINT")

	if got := New(kittest.Deps(env)).Probe(context.Background(), m); got.Class != probe.AuthError || got.HTTP != 0 {
		t.Errorf("missing endpoint: %+v", got)
	}
}

func TestExtract(t *testing.T) {
	cases := map[string]string{
		`{"choices":[{"delta":{"content":"OK"}}]}`:     "OK",
		`{"choices":[{"delta":{"role":"assistant"}}]}`: "",
		`{"choices":[]}`: "",
		`{"choices":[{"delta":{"reasoning":"thinking"}}]}`: "",
		`not json`: "",
	}

	for in, want := range cases {
		if got := Extract([]byte(in)); got != want {
			t.Errorf("Extract(%s) = %q, want %q", in, got, want)
		}
	}
}
