package account

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"
)

// The script runs as written: under plain sh it calls the provider with the
// customer's key and sends OpenSI a body of exactly the three fields, with
// neither the key nor the answer in it.
func TestReportScriptRunsAndSendsOnlyTheOutcome(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl is not installed")
	}

	const key, token = "sk-customer-secret-123", ReportPrefix + "abc"

	for _, c := range []struct {
		kind, header, path string
		code               int
		want               Report
	}{
		{"llm.openai", "Authorization: Bearer " + key, "/v1/chat/completions", 200, Report{Status: 200}},
		{"llm.anthropic", "X-Api-Key: " + key, "/v1/messages", 529, Report{Status: 529}},
		{"llm.gemini", "X-Goog-Api-Key: " + key, "/v1beta/models/gemini-x:generateContent", 429, Report{Status: 429}},
	} {
		t.Run(c.kind, func(t *testing.T) {
			var (
				mu        sync.Mutex
				seen      []string
				gotHeader string
				reported  []byte
				auth      string
			)

			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()

				b, _ := io.ReadAll(r.Body)
				seen = append(seen, r.Method+" "+r.URL.Path+" "+string(b))

				name, value, _ := strings.Cut(c.header, ": ")
				gotHeader = name + ": " + r.Header.Get(name)

				if value == "" {
					t.Error("no header value to check")
				}

				w.WriteHeader(c.code)
				_, _ = io.WriteString(w, `{"answer":"the reply text"}`)
			}))
			defer provider.Close()

			opensi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()

				if r.URL.Path != ReportPath {
					t.Errorf("reported to %s", r.URL.Path)
				}

				reported, _ = io.ReadAll(r.Body)
				auth = r.Header.Get("Authorization")

				w.WriteHeader(http.StatusAccepted)
			}))
			defer opensi.Close()

			base := provider.URL + "/v1"
			if c.kind == "llm.gemini" {
				base = provider.URL + "/v1beta"
			}

			if c.kind == "llm.anthropic" {
				base = provider.URL
			}

			s, ok := setupFor(opensi.URL, "prod", c.kind, base, "gemini-x")
			if !ok {
				t.Fatal("no setup")
			}

			cmd := exec.Command("sh", "-c", s.Script)
			cmd.Env = append(os.Environ(), "PROVIDER_API_KEY="+key, "OPENSI_REPORT_TOKEN="+token)

			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the script failed: %v\n%s", err, out)
			}

			mu.Lock()
			defer mu.Unlock()

			if len(seen) != 1 || !strings.HasPrefix(seen[0], "POST "+c.path+" ") || gotHeader != c.header {
				t.Fatalf("provider saw %q with %q", seen, gotHeader)
			}

			if auth != "Bearer "+token {
				t.Fatalf("report Authorization = %q", auth)
			}

			var got map[string]any
			if err := json.Unmarshal(reported, &got); err != nil || len(got) != 3 {
				t.Fatalf("report body %s: %v", reported, err)
			}

			var r Report

			dec := json.NewDecoder(strings.NewReader(string(reported)))
			dec.DisallowUnknownFields()

			if err := dec.Decode(&r); err != nil || r.Status != c.want.Status || r.Error != "" || r.LatencyMS < 0 || r.LatencyMS > 60000 {
				t.Fatalf("report %s = %+v, %v", reported, r, err)
			}

			for _, leak := range []string{key, "reply text", "one word"} {
				if strings.Contains(string(reported), leak) {
					t.Fatalf("the report carries %q: %s", leak, reported)
				}
			}
		})
	}

	// A provider that cannot be reached is a network failure with status 0.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	closed := "http://" + ln.Addr().String()
	_ = ln.Close()

	var reported []byte

	opensi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reported, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer opensi.Close()

	s, _ := setupFor(opensi.URL, "prod", "llm.openai", closed+"/v1", "gpt-x")
	cmd := exec.Command("sh", "-c", s.Script)
	cmd.Env = append(os.Environ(), "PROVIDER_API_KEY="+key, "OPENSI_REPORT_TOKEN="+token)

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the script failed: %v\n%s", err, out)
	}

	var r Report
	if err := json.Unmarshal(reported, &r); err != nil || r.Status != 0 || r.Error != "network" {
		t.Fatalf("an unreachable provider reported %s", reported)
	}

	if class, err := r.Class(); err != nil || class.String() != "network" {
		t.Fatalf("its class: %v, %v", class, err)
	}
}

// The workflow and the crontab name the secrets and never hold a value, and
// OpenAI's own API is asked with the parameter it takes.
func TestSetupNamesSecretsAndNeverHoldsThem(t *testing.T) {
	s, ok := setupFor("https://opensi.health/", "prod: main #1", "llm.openai", "https://api.openai.com/v1", "gpt-6-luna")
	if !ok {
		t.Fatal("no setup")
	}

	for _, want := range []string{
		"https://opensi.health" + ReportPath, "${{ secrets.PROVIDER_API_KEY }}", "${{ secrets.OPENSI_REPORT_TOKEN }}",
		`"max_completion_tokens":1`, "'https://api.openai.com/v1/chat/completions'", "      - name: Check prod  main  1 and report to OpenSI Health\n",
	} {
		if !strings.Contains(s.Action, want) {
			t.Errorf("the workflow lacks %q:\n%s", want, s.Action)
		}
	}

	// It parses as a workflow, and its step runs the script unchanged.
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string            `yaml:"name"`
				Env  map[string]string `yaml:"env"`
				Run  string            `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
		On map[string]any `yaml:"on"`
	}

	if err := yaml.Unmarshal([]byte(s.Action), &wf); err != nil {
		t.Fatalf("the workflow is not YAML: %v", err)
	}

	steps := wf.Jobs["check"].Steps
	if len(steps) != 1 || steps[0].Run != s.Script || len(steps[0].Env) != 2 || wf.On["schedule"] == nil {
		t.Fatalf("the workflow reads as %+v", wf)
	}

	if other, _ := setupFor("https://opensi.health", "x", "llm.openai", "https://api.groq.example/openai/v1", "llama"); !strings.Contains(other.Script, `"max_tokens":1`) {
		t.Errorf("an OpenAI-style provider gets max_tokens:\n%s", other.Script)
	}

	if strings.Contains(s.Action+s.Cron+s.Script, ReportPrefix) || !strings.Contains(s.Cron, "OPENSI_REPORT_TOKEN=...") {
		t.Errorf("a setup holds a token, or the crontab names none")
	}

	for _, bad := range []string{`gpt"x`, "gpt x", "a'b", ""} {
		if _, ok := setupFor("https://opensi.health", "x", "llm.openai", "https://api.openai.com/v1", bad); ok {
			t.Errorf("model %q got a setup", bad)
		}
	}

	if _, ok := setupFor("https://opensi.health", "x", "http", "https://a.example", "m"); ok {
		t.Error("an HTTP check got a setup")
	}
}
