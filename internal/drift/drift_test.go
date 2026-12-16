package drift

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/store"
)

func TestEvalSetIsWellFormed(t *testing.T) {
	if len(EvalSet) != 30 {
		t.Fatalf("eval set has %d prompts, want 30", len(EvalSet))
	}

	seen := map[string]bool{}
	for _, p := range EvalSet {
		if p.ID == "" || p.Text == "" || p.Grade == nil || seen[p.ID] {
			t.Fatalf("bad or duplicate prompt %q", p.ID)
		}

		seen[p.ID] = true

		if g := p.Grade(""); g != 0 {
			t.Errorf("%s: an empty answer scored %v", p.ID, g)
		}
	}
}

func TestGraders(t *testing.T) {
	by := map[string]Prompt{}
	for _, p := range EvalSet {
		by[p.ID] = p
	}

	tests := []struct {
		id, answer string
		want       float64
	}{
		{"arith-add", "7212", 1}, {"arith-add", " 7212.\n", 1}, {"arith-add", "7213", 0}, {"arith-add", "The answer is 7212", 0},
		{"logic-syllogism", "Yes", 1}, {"logic-syllogism", "Yes, all bloops are lazzies.", 0.5}, {"logic-syllogism", "No", 0},
		{"fact-capital", "Canberra", 1}, {"fact-capital", "Sydney", 0},
		{"fact-planets", "eight", 1}, {"fact-planets", "8", 1}, {"fact-planets", "9", 0},
		{"str-upper", "PROBE", 1}, {"str-upper", "probe", 0},
		{"fmt-json", `{"ok": true}`, 1}, {"fmt-json", "```json\n{\"ok\": true}\n```", 0.5}, {"fmt-json", `{"ok": false}`, 0}, {"fmt-json", "ok", 0},
		{"fmt-json-num", `{"sum":5}`, 1}, {"fmt-json-num", `{"sum":"5"}`, 0},
		{"fmt-csv", "1,2,3", 1}, {"fmt-csv", "1, 2, 3", 0},
		{"fmt-date", "2021-03-05", 1}, {"fmt-date", "05/03/2021", 0},
		{"fmt-single-word", "Cold", 1}, {"fmt-single-word", "The opposite is cold", 0},
		{"code-bool", "false", 1}, {"code-bool", "true", 0},
	}

	for _, tc := range tests {
		if got := by[tc.id].Grade(tc.answer); got != tc.want {
			t.Errorf("%s(%q) = %v, want %v", tc.id, tc.answer, got, tc.want)
		}
	}
}

func TestScore(t *testing.T) {
	prompts := []Prompt{{"a", "", exact("1")}, {"b", "", exact("2")}, {"c", "", word("yes")}, {"d", "", exact("4")}}
	score, rows := Score(prompts, map[string]string{"a": "1", "b": "wrong", "c": "yes it is"}, nil)

	// 1 + 0 + 0.5 + 0 (no answer) over 4 = 37.5
	if score != 37.5 || len(rows) != 4 {
		t.Fatalf("score = %v, rows = %d", score, len(rows))
	}

	if !rows[0].Passed || rows[1].Passed || rows[2].Passed || rows[2].Score != 50 || rows[3].Score != 0 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestDrifted(t *testing.T) {
	tests := []struct {
		name  string
		score float64
		prev  engine.DriftScore
		had   bool
		want  bool
		base  float64
	}{
		{"no history", 50, engine.DriftScore{}, false, false, 0},
		{"too little history", 50, engine.DriftScore{Score: 90, Avg14: 90, Trend: []float64{90, 90}}, true, false, 0},
		{"steady", 89.5, engine.DriftScore{Score: 90, Avg14: 90, Trend: []float64{90, 90, 90, 90}}, true, false, 90},
		{"drops three points", 87, engine.DriftScore{Score: 90, Avg14: 90, Trend: []float64{90, 90, 90, 90}}, true, true, 90},
		{"rises four points", 94, engine.DriftScore{Score: 90, Avg14: 90, Trend: []float64{90, 90, 90, 90}}, true, true, 90},
		{"just under the threshold", 87.1, engine.DriftScore{Score: 90, Avg14: 90, Trend: []float64{90, 90, 90, 90}}, true, false, 90},
	}

	for _, tc := range tests {
		base, got := Drifted(tc.score, tc.prev, tc.had)
		if got != tc.want || base != tc.base {
			t.Errorf("%s: Drifted = %v (baseline %v), want %v (%v)", tc.name, got, base, tc.want, tc.base)
		}
	}
}

const costYAML = `
cost: { profile: lean, daily_budget_usd: 1 }
profiles: { lean: { liveness: 60s, inference: 5m, flagship: 15m, drift: weekly, official: 2m, http: 2m } }
adaptive: { enabled: false }
prices: { default: { in: 1, out: 4 } }
flags: { drift: true, crowd: true, social_posting: false }
`

const catYAML = `
- slug: acme
  name: Acme
  category: llm-api
  monitors:
    - { kind: llm.openai, base_url: "https://api.acme.test/v1", key_env: ACME_KEY, models: [{ id: small, tier: cheap }, { id: big, tier: flagship }] }
- slug: quiet
  name: Quiet
  category: llm-api
  hide_comparisons: true
  monitors:
    - { kind: llm.openai, base_url: "https://api.quiet.test/v1", key_env: ACME_KEY, models: [{ id: q, tier: cheap }] }
- slug: gate
  name: Gate
  category: gateway
  monitors:
    - { kind: llm.openai, base_url: "https://gate.test/v1", key_env: ACME_KEY, models: [{ id: acme/small, tier: cheap, provider: acme }] }
- slug: nokey
  name: NoKey
  category: llm-api
  monitors:
    - { kind: llm.openai, base_url: "https://api.nokey.test/v1", key_env: NOKEY, models: [{ id: n, tier: cheap }] }
`

func bundle(t *testing.T) *config.Bundle {
	t.Helper()

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(costYAML)}, "catalog/c.yaml": {Data: []byte(catYAML)},
	}, Kinds: map[string]bool{"llm.openai": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	return b
}

type fakeRepo struct {
	last   map[uint32]time.Time
	scores map[uint32]engine.DriftScore
	saved  map[uint32]float64
	rows   map[uint32]int // prompt rows stored per monitor, when set
}

func (f *fakeRepo) LastEvalRuns(context.Context) (map[uint32]time.Time, error) { return f.last, nil }
func (f *fakeRepo) DriftScores(context.Context, time.Time) (map[uint32]engine.DriftScore, error) {
	return f.scores, nil
}

func (f *fakeRepo) SaveEvalRun(_ context.Context, m uint32, _, _ time.Time, score float64, rows []store.EvalResult) error {
	f.saved[m] = score

	if f.rows != nil {
		f.rows[m] = len(rows)
	}

	return nil
}

func TestDueAndRun(t *testing.T) {
	b := bundle(t)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	env := func(k string) string { return map[string]string{"ACME_KEY": "k"}[k] }

	var small, big *catalog.Monitor

	for _, m := range b.Catalog.Service("acme").Monitors {
		switch m.Target {
		case "small":
			small = m
		case "big":
			big = m
		}
	}

	// Only acme's two models are due: quiet forbids comparisons, gate is a
	// gateway route, nokey has no key.
	due := Due(b, nil, env, now)
	if len(due) != 2 || due[0].Service != "acme" || due[1].Service != "acme" {
		t.Fatalf("due = %v", due)
	}

	// Weekly cadence: a run six days ago is not due, eight days ago is.
	due = Due(b, map[uint32]time.Time{small.ID: now.Add(-6 * 24 * time.Hour), big.ID: now.Add(-8 * 24 * time.Hour)}, env, now)
	if len(due) != 1 || due[0] != big {
		t.Fatalf("due after recent runs = %v", due)
	}

	repo := &fakeRepo{
		saved:  map[uint32]float64{},
		scores: map[uint32]engine.DriftScore{small.ID: {Score: 100, Avg14: 100, Trend: []float64{100, 100, 100, 100}}},
	}

	var findings []Finding

	prompts := []Prompt{{"a", "one", exact("1")}, {"b", "two", exact("2")}}
	r := NewRunner(Options{
		Store: repo, Config: config.Static(b), Getenv: env, Now: func() time.Time { return now }, Prompts: prompts,
		OnDrift: func(_ context.Context, f Finding) { findings = append(findings, f) },
		Complete: func(_ context.Context, m *catalog.Monitor, prompt string) (string, error) {
			if m == big {
				return "", errors.New("api down") // every call fails
			}

			if prompt == "one" {
				return "1", nil
			}

			return "nope", nil
		},
	})

	n, err := r.RunDue(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}

	// small scored 50 against an average of 100: stored, and reported as
	// drift. big's API was down: not stored, so no fake drop appears.
	if n != 1 || repo.saved[small.ID] != 50 {
		t.Fatalf("ran %d, saved %v", n, repo.saved)
	}

	if _, stored := repo.saved[big.ID]; stored {
		t.Fatal("a run whose calls all failed must not be stored as a score")
	}

	if len(findings) != 1 || findings[0].Model != small.Name || findings[0].Score != 50 || findings[0].Baseline != 100 {
		t.Fatalf("findings = %+v", findings)
	}
}

const manyYAML = `
- slug: acme
  name: Acme
  category: llm-api
  monitors:
    - kind: llm.openai
      base_url: https://api.acme.test/v1
      key_env: ACME_KEY
      models:
        - { id: gone1, tier: cheap }
        - { id: gone2, tier: cheap }
        - { id: gone3, tier: cheap }
        - { id: gone4, tier: cheap }
        - { id: gone5, tier: cheap }
        - { id: gone6, tier: cheap }
        - { id: alive1, tier: cheap }
        - { id: alive2, tier: cheap }
`

func manyBundle(t *testing.T) *config.Bundle {
	t.Helper()

	b, err := (&config.Loader{Embedded: fstest.MapFS{
		"configs/cost.yaml": {Data: []byte(costYAML)}, "catalog/c.yaml": {Data: []byte(manyYAML)},
	}, Kinds: map[string]bool{"llm.openai": true}}).Load()
	if err != nil {
		t.Fatal(err)
	}

	return b
}

// A model the provider has withdrawn fails every call, is never stored and
// so is always "due". MaxPerRun of those must not take every place in every
// pass, or nothing else is ever evaluated.
func TestModelsThatCannotBeEvaluatedDoNotStarveTheRest(t *testing.T) {
	b := manyBundle(t)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	env := func(string) string { return "k" }

	repo := &fakeRepo{saved: map[uint32]float64{}, last: map[uint32]time.Time{}}
	calls := map[string]int{}

	r := NewRunner(Options{
		Store: repo, Config: config.Static(b), Getenv: env, Now: func() time.Time { return now },
		Prompts: []Prompt{{"a", "one", exact("1")}},
		Complete: func(_ context.Context, m *catalog.Monitor, _ string) (string, error) {
			calls[m.Target]++

			if strings.HasPrefix(m.Target, "gone") {
				return "", errors.New("404 model not found")
			}

			return "1", nil
		},
	})

	if n, err := r.RunDue(context.Background(), now); err != nil || n != 0 {
		t.Fatalf("first pass: ran %d, err %v; the first six models are all gone", n, err)
	}

	// The cron runs again an hour later.
	now = now.Add(time.Hour)

	n, err := r.RunDue(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}

	if n != 2 || len(repo.saved) != 2 {
		t.Fatalf("second pass ran %d and stored %d scores, want the two models that answer (calls: %v)", n, len(repo.saved), calls)
	}

	if calls["gone1"] != 1 {
		t.Errorf("gone1 was tried %d times in an hour, want once", calls["gone1"])
	}

	// A model that failed is tried again later: it may only have been down.
	now = now.Add(RetryAfter)

	if _, err := r.RunDue(context.Background(), now); err != nil {
		t.Fatal(err)
	}

	if calls["gone1"] != 2 {
		t.Errorf("gone1 was tried %d times after the retry delay, want 2", calls["gone1"])
	}
}

// A call that fails is the API being unavailable, not the model answering
// worse. A run that lost a few calls must be scored on the answers it got.
func TestAFewFailedCallsAreNotAScoreDrop(t *testing.T) {
	b := bundle(t)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	env := func(k string) string { return map[string]string{"ACME_KEY": "k"}[k] }

	scores := map[uint32]engine.DriftScore{}
	for _, m := range b.Catalog.Service("acme").Monitors {
		scores[m.ID] = engine.DriftScore{Score: 100, Avg14: 100, Trend: []float64{100, 100, 100, 100}}
	}

	repo := &fakeRepo{saved: map[uint32]float64{}, scores: scores, rows: map[uint32]int{}}

	var findings []Finding

	prompts := make([]Prompt, 0, 30)
	for i := range 30 {
		prompts = append(prompts, Prompt{ID: "p" + strconv.Itoa(i), Text: strconv.Itoa(i), Grade: exact("right")})
	}

	r := NewRunner(Options{
		Store: repo, Config: config.Static(b), Getenv: env, Now: func() time.Time { return now }, Prompts: prompts,
		OnDrift: func(_ context.Context, f Finding) { findings = append(findings, f) },
		Complete: func(_ context.Context, _ *catalog.Monitor, prompt string) (string, error) {
			if prompt == "7" { // one call in thirty is rate limited
				return "", errors.New("429")
			}

			return "right", nil
		},
	})

	if n, err := r.RunDue(context.Background(), now); err != nil || n != 2 {
		t.Fatalf("ran %d, err %v", n, err)
	}

	for id, score := range repo.saved {
		if score != 100 {
			t.Errorf("monitor %d scored %v: every answer it gave was right", id, score)
		}

		if repo.rows[id] != 29 {
			t.Errorf("monitor %d stored %d prompt rows, want the 29 that were answered", id, repo.rows[id])
		}
	}

	if len(findings) != 0 {
		t.Errorf("a rate-limited call was reported as drift: %+v", findings)
	}
}

func TestScoreAndCadenceEdges(t *testing.T) {
	if s, rows := Score(nil, map[string]string{"a": "1"}, nil); s != 0 || len(rows) != 0 {
		t.Errorf("no prompts: score %v rows %d", s, len(rows))
	}

	prompts := []Prompt{{"a", "", exact("1")}, {"b", "", word("yes")}, {"c", "", exact("3")}}
	s, rows := Score(prompts, map[string]string{"a": " 1. ", "b": "Yes, it is", "c": "4"}, map[string]time.Duration{"a": time.Second})

	// 1 + 0.5 + 0 of 3 = 50.0, to one decimal.
	if s != 50 || len(rows) != 3 || !rows[0].Passed || rows[1].Passed || rows[1].Score != 50 || rows[0].Latency != time.Second {
		t.Errorf("score %v rows %+v", s, rows)
	}

	// The hash is of the trimmed answer, so stray whitespace is not a change.
	_, again := Score(prompts[:1], map[string]string{"a": "1."}, nil)
	_, spaced := Score(prompts[:1], map[string]string{"a": "  1.\n"}, nil)

	if again[0].AnswerHash != spaced[0].AnswerHash || again[0].AnswerHash == rows[2].AnswerHash {
		t.Error("answer hashes do not follow the trimmed answer")
	}

	for profile, want := range map[string]time.Duration{"daily": 24 * time.Hour, "weekly": 7 * 24 * time.Hour, "": 7 * 24 * time.Hour} {
		if got := Cadence(profile); got != want {
			t.Errorf("Cadence(%q) = %s", profile, got)
		}
	}

	for kind, want := range map[string]bool{"llm.openai": true, "llm.anthropic": true, "llm.gemini": true, "llm.bedrock": false, "http": false} {
		if Supported(kind) != want {
			t.Errorf("Supported(%q) = %v", kind, !want)
		}
	}
}

func TestDueHonoursTheFlagTheCadenceEdgeAndTheLimit(t *testing.T) {
	b := manyBundle(t)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	env := func(string) string { return "k" }

	all := Due(b, nil, env, now)
	if len(all) != MaxPerRun {
		t.Fatalf("due = %d, want the first %d of 8", len(all), MaxPerRun)
	}

	first := all[0]
	week := 7 * 24 * time.Hour

	// Exactly one cadence ago is due; a second less is not.
	if got := Due(b, map[uint32]time.Time{first.ID: now.Add(-week)}, env, now); got[0] != first {
		t.Error("a model evaluated exactly a week ago must be due")
	}

	if got := Due(b, map[uint32]time.Time{first.ID: now.Add(-week + time.Second)}, env, now); got[0] == first {
		t.Error("a model evaluated under a week ago is not due")
	}

	off := *b
	cost := *b.Cost
	cost.Flags.Drift = false
	off.Cost = &cost

	if got := Due(&off, nil, env, now); got != nil {
		t.Errorf("due with the drift flag off = %v", got)
	}
}

type failingRepo struct {
	fakeRepo
	lastErr, scoresErr, saveErr error
}

func (f *failingRepo) LastEvalRuns(ctx context.Context) (map[uint32]time.Time, error) {
	if f.lastErr != nil {
		return nil, f.lastErr
	}

	return f.fakeRepo.LastEvalRuns(ctx)
}

func (f *failingRepo) DriftScores(ctx context.Context, now time.Time) (map[uint32]engine.DriftScore, error) {
	if f.scoresErr != nil {
		return nil, f.scoresErr
	}

	return f.fakeRepo.DriftScores(ctx, now)
}

func (f *failingRepo) SaveEvalRun(ctx context.Context, m uint32, a, b time.Time, score float64, rows []store.EvalResult) error {
	if f.saveErr != nil {
		return f.saveErr
	}

	return f.fakeRepo.SaveEvalRun(ctx, m, a, b, score, rows)
}

func TestRunDueReportsStoreErrorsAndRunsOnePassAtATime(t *testing.T) {
	b := bundle(t)
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	env := func(k string) string { return map[string]string{"ACME_KEY": "k"}[k] }
	boom := errors.New("mysql is away")

	for name, repo := range map[string]*failingRepo{
		"last runs": {lastErr: boom}, "scores": {scoresErr: boom}, "save": {saveErr: boom},
	} {
		repo.saved = map[uint32]float64{}

		r := NewRunner(Options{
			Store: repo, Config: config.Static(b), Getenv: env, Prompts: []Prompt{{"a", "one", exact("1")}},
			Complete: func(context.Context, *catalog.Monitor, string) (string, error) { return "1", nil },
		})

		if n, err := r.RunDue(context.Background(), now); !errors.Is(err, boom) || n != 0 {
			t.Errorf("%s failing: ran %d, err %v", name, n, err)
		}
	}

	// Nothing due: no scores are read and nothing is stored.
	repo := &failingRepo{scoresErr: boom}
	repo.saved = map[uint32]float64{}
	repo.last = map[uint32]time.Time{}

	for _, m := range b.Catalog.Monitors {
		repo.last[m.ID] = now
	}

	r := NewRunner(Options{Store: repo, Config: config.Static(b), Getenv: env})
	if n, err := r.RunDue(context.Background(), now); n != 0 || err != nil {
		t.Errorf("nothing due: ran %d, err %v", n, err)
	}

	// A pass that is still running is not joined by a second one.
	// started holds one signal, so the first call's signal is kept even
	// when it is sent before the test waits for it.
	started, release := make(chan struct{}, 1), make(chan struct{})
	slow := NewRunner(Options{
		Store: &fakeRepo{saved: map[uint32]float64{}}, Config: config.Static(b), Getenv: env, Prompts: []Prompt{{"a", "one", exact("1")}},
		Complete: func(context.Context, *catalog.Monitor, string) (string, error) {
			select {
			case started <- struct{}{}:
			default:
			}

			<-release

			return "1", nil
		},
	})

	done := make(chan int)
	go func() {
		n, _ := slow.RunDue(context.Background(), now)
		done <- n
	}()

	<-started

	if n, err := slow.RunDue(context.Background(), now); n != 0 || err != nil {
		t.Errorf("a second pass ran %d models beside the first (err %v)", n, err)
	}

	close(release)

	if n := <-done; n != 2 {
		t.Errorf("the first pass ran %d models, want 2", n)
	}
}

// The real completer, against a local server for each API shape.
func TestCompleterSpeaksEachAPI(t *testing.T) {
	type seen struct {
		path   string
		header http.Header
		body   map[string]any
	}

	var got seen

	status := http.StatusOK
	reply := ""

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = seen{path: r.URL.Path, header: r.Header.Clone()}
		_ = json.NewDecoder(r.Body).Decode(&got.body)

		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()

	c := &httpCompleter{getenv: func(k string) string { return map[string]string{"KEY": "sk-test", "BASE": srv.URL + "/"}[k] }, client: srv.Client(), spend: func(*catalog.Monitor, string, probe.Usage) {}}

	tests := []struct {
		name     string
		m        catalog.Monitor
		reply    string
		wantPath string
		wantHdr  [2]string
		want     string
		check    func(t *testing.T, body map[string]any)
	}{
		{
			name: "openai compatible", m: catalog.Monitor{Kind: "llm.openai", BaseURL: srv.URL + "/v1", KeyEnv: "KEY", Target: "m1"},
			reply:    `{"choices":[{"message":{"content":"4096"}}]}`,
			wantPath: "/v1/chat/completions", wantHdr: [2]string{"Authorization", "Bearer sk-test"}, want: "4096",
			check: func(t *testing.T, body map[string]any) {
				if body["model"] != "m1" || body["max_tokens"] != float64(AnswerTokens) || body["temperature"] != float64(0) {
					t.Errorf("body = %v", body)
				}
			},
		},
		{
			name:  "azure style key header and a base URL from the environment",
			m:     catalog.Monitor{Kind: "llm.openai", BaseEnv: "BASE", KeyEnv: "KEY", Auth: "api-key", Target: "dep"},
			reply: `{"choices":[]}`, wantPath: "/chat/completions", wantHdr: [2]string{"Api-Key", "sk-test"}, want: "",
		},
		{
			name: "x-api-key", m: catalog.Monitor{Kind: "llm.openai", BaseURL: srv.URL, KeyEnv: "KEY", Auth: "x-api-key", Target: "m"},
			reply: `not json`, wantPath: "/chat/completions", wantHdr: [2]string{"X-Api-Key", "sk-test"}, want: "",
		},
		{
			name: "anthropic", m: catalog.Monitor{Kind: "llm.anthropic", BaseURL: srv.URL, KeyEnv: "KEY", Target: "claude"},
			reply:    `{"content":[{"type":"text","text":"Can"},{"type":"text","text":"berra"}]}`,
			wantPath: "/v1/messages", wantHdr: [2]string{"X-Api-Key", "sk-test"}, want: "Canberra",
			check: func(t *testing.T, body map[string]any) {
				if body["max_tokens"] != float64(AnswerTokens) || body["temperature"] != nil {
					t.Errorf("body = %v", body)
				}
			},
		},
		{
			name: "gemini", m: catalog.Monitor{Kind: "llm.gemini", BaseURL: srv.URL + "/v1beta", KeyEnv: "KEY", Target: "gemini-x"},
			reply:    `{"candidates":[{"content":{"parts":[{"text":"sut"},{"text":"ats"}]}}]}`,
			wantPath: "/v1beta/models/gemini-x:generateContent", wantHdr: [2]string{"X-Goog-Api-Key", "sk-test"}, want: "sutats",
		},
		{
			name: "gemini with no candidates", m: catalog.Monitor{Kind: "llm.gemini", BaseURL: srv.URL, KeyEnv: "KEY", Target: "g"},
			reply: `{"candidates":[]}`, wantPath: "/models/g:generateContent", wantHdr: [2]string{"X-Goog-Api-Key", "sk-test"}, want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reply = tc.reply

			a, err := c.complete(context.Background(), &tc.m, "question")
			if err != nil {
				t.Fatal(err)
			}

			if a != tc.want || got.path != tc.wantPath || got.header.Get(tc.wantHdr[0]) != tc.wantHdr[1] {
				t.Errorf("answer %q path %q header %q", a, got.path, got.header.Get(tc.wantHdr[0]))
			}

			if tc.check != nil {
				tc.check(t, got.body)
			}
		})
	}

	// A refused call is an error, and the error does not carry the key.
	status, reply = http.StatusTooManyRequests, `{"error":"slow down"}`

	m := catalog.Monitor{Kind: "llm.openai", Service: "acme", BaseURL: srv.URL, KeyEnv: "KEY", Target: "m"}
	if _, err := c.complete(context.Background(), &m, "q"); err == nil || strings.Contains(err.Error(), "sk-test") {
		t.Errorf("a 429 gave err = %v", err)
	}

	srv.Close()

	if _, err := c.complete(context.Background(), &m, "q"); err == nil || strings.Contains(err.Error(), "sk-test") {
		t.Errorf("an unreachable API gave err = %v", err)
	}

	m.BaseURL = "://bad"
	if _, err := c.complete(context.Background(), &m, "q"); err == nil {
		t.Error("a base URL that cannot be parsed must be an error")
	}
}

func TestI13AnEvaluationStaysInsideTheDailyBudget(t *testing.T) {
	now := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		budget float64
		runs   int
	}{{1, 2}, {0.0001, 0}, {0, 0}} {
		b := bundle(t)
		b.Cost.Cost.DailyBudgetUSD = tc.budget

		calls := 0
		r := NewRunner(Options{
			Store: &fakeRepo{saved: map[uint32]float64{}}, Config: config.Static(b), Guard: sched.NewGuard(),
			Getenv: func(k string) string { return map[string]string{"ACME_KEY": "k"}[k] }, Now: func() time.Time { return now },
			Complete: func(context.Context, *catalog.Monitor, string) (string, error) { calls++; return "1", nil },
			Prompts:  []Prompt{{"a", "one", exact("1")}},
		})

		n, err := r.RunDue(context.Background(), now)
		if err != nil || n != tc.runs || calls != tc.runs {
			t.Errorf("budget $%v: %d runs, %d calls, %v; want %d", tc.budget, n, calls, err, tc.runs)
		}
	}
}

func TestEvaluationCallsAreCountedAsTheProviderReportsThem(t *testing.T) {
	status, reply := 200, ""

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()

	b := bundle(t)
	m := &catalog.Monitor{Kind: "llm.anthropic", BaseURL: srv.URL, Target: "x"}

	for _, tc := range []struct {
		name   string
		status int
		reply  string
		want   float64 // at $1 in and $4 out per 1M tokens
	}{
		{"reported", 200, `{"content":[],"usage":{"input_tokens":100,"output_tokens":50}}`, 0.0003},
		{"not reported: the most it can be", 200, `{"content":[]}`, sched.Estimate(config.Price{In: 1, Out: 4}, 3+probe.PromptCeiling, maxAnswer)},
		{"refused: not billed", 402, `{}`, 0},
	} {
		g := sched.NewGuard()
		r := NewRunner(Options{Config: config.Static(b), Guard: g, Now: time.Now})
		status, reply = tc.status, tc.reply

		_, _ = r.o.Complete(context.Background(), m, "ask")

		if usd, _ := g.Today(time.Now()); math.Abs(usd-tc.want) > 1e-12 {
			t.Errorf("%s: $%v, want $%v", tc.name, usd, tc.want)
		}
	}
}
