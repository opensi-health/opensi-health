package drift

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Tunables.
const (
	// MaxPerRun bounds how many models one RunDue evaluates, so that a fresh
	// instance spreads its first evaluations over a few hours.
	MaxPerRun = 6
	// AnswerTokens is the output limit of one eval call.
	AnswerTokens = 64
	// Threshold is how many points a score must move from its 14-day average
	// to count as drift.
	Threshold = 3.0
	// MinHistory is how many earlier runs the average needs before a move
	// is believed.
	MinHistory = 3
	// RetryAfter is how long a model whose run could not be scored waits for
	// its next try. Such a run is not stored, so the model stays due; without
	// the wait, MaxPerRun models that always fail (withdrawn by the provider,
	// a key without access) would take every place in every pass.
	RetryAfter = 6 * time.Hour
)

// Repo is what the runner needs from the store.
type Repo interface {
	LastEvalRuns(ctx context.Context) (map[uint32]time.Time, error)
	SaveEvalRun(ctx context.Context, monitor uint32, started, finished time.Time, score float64, results []store.EvalResult) error
	DriftScores(ctx context.Context, now time.Time) (map[uint32]engine.DriftScore, error)
}

// Completer gets one answer from a model.
type Completer func(ctx context.Context, m *catalog.Monitor, prompt string) (string, error)

// Finding is a model whose score moved.
type Finding struct {
	RunID       uint64
	ServiceID   uint32
	Service     string
	ServiceName string
	Model       string
	At          time.Time
	Score       float64
	Baseline    float64
	Summary     string
}

// Options wire a Runner.
type Options struct {
	Store    Repo
	Config   *config.Holder
	Getenv   func(string) string
	Now      func() time.Time
	Logf     func(string, ...any)
	OnDrift  func(ctx context.Context, f Finding)
	Complete Completer // nil uses real HTTP calls
	Prompts  []Prompt  // nil uses EvalSet
	// Guard holds the daily budget that evaluations share with the probes.
	// nil uses one of its own, under the same budget.
	Guard *sched.Guard
}

// Runner evaluates models when they are due.
type Runner struct {
	o  Options
	mu sync.Mutex // one evaluation pass at a time
	// skipped is when each model's run was last thrown away. Guarded by mu.
	skipped map[uint32]time.Time
}

// NewRunner builds a runner.
func NewRunner(o Options) *Runner {
	if o.Now == nil {
		o.Now = time.Now
	}

	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}

	if o.Getenv == nil {
		o.Getenv = func(string) string { return "" }
	}

	if o.Prompts == nil {
		o.Prompts = EvalSet
	}

	if o.Guard == nil {
		o.Guard = sched.NewGuard()
	}

	r := &Runner{o: o, skipped: map[uint32]time.Time{}}

	if r.o.Complete == nil {
		r.o.Complete = (&httpCompleter{getenv: o.Getenv, client: &http.Client{Timeout: 30 * time.Second}, spend: r.spend}).complete
	}

	return r
}

// maxAnswer is the highest output limit any evaluation call sends: the
// models that reason first get eight times AnswerTokens.
const maxAnswer = AnswerTokens * 8

// longest is the length of the longest prompt of the evaluation set.
var longest = func() int {
	n := 0
	for _, p := range EvalSet {
		n = max(n, len(p.Text))
	}

	return n
}()

// ceiling is the most one evaluation of m can cost. A token is at least one
// byte, so the length of a prompt bounds its tokens.
func (r *Runner) ceiling(m *catalog.Monitor, cost *config.Cost) float64 {
	in := 0
	for _, p := range r.o.Prompts {
		in += len(p.Text) + probe.PromptCeiling
	}

	return sched.Estimate(cost.PriceFor(m.Target), in, len(r.o.Prompts)*maxAnswer)
}

// spend records what one call cost: what the provider says it used, or the
// most it can have used.
func (r *Runner) spend(m *catalog.Monitor, prompt string, u probe.Usage) {
	res := probe.Result{At: r.o.Now().UTC(), TokensIn: u.In, TokensOut: u.Out, USD: u.USD}
	if !u.Final || u.In == 0 {
		res.TokensIn, res.TokensOut, res.USD = len(prompt)+probe.PromptCeiling, maxAnswer, 0
	}

	r.o.Guard.Record(m, res, r.o.Config.Get().Cost)
}

// Cadence turns the profile's drift setting into a duration.
func Cadence(profile string) time.Duration {
	if profile == "daily" {
		return 24 * time.Hour
	}

	return 7 * 24 * time.Hour
}

// Supported reports whether a monitor's kind can be evaluated.
func Supported(kind string) bool {
	return kind == "llm.openai" || kind == "llm.anthropic" || kind == "llm.gemini"
}

// Due lists the monitors to evaluate now: keyed, direct (not through a
// gateway), allowed to be compared, and not evaluated within the cadence.
func Due(b *config.Bundle, last map[uint32]time.Time, getenv func(string) string, now time.Time) []*catalog.Monitor {
	if !b.Cost.Flags.Drift {
		return nil
	}

	every := Cadence(b.Cost.Active().Drift)

	var out []*catalog.Monitor

	for _, m := range b.Catalog.Monitors {
		if !checked(b, m, getenv) {
			continue
		}

		if t, ok := last[m.ID]; ok && now.Sub(t) < every {
			continue
		}

		out = append(out, m)

		if len(out) == MaxPerRun {
			break
		}
	}

	return out
}

// Services lists the services that have a model drift checks run on: the
// ones a drift alert can be set for. None while the drift flag is off.
func Services(b *config.Bundle, getenv func(string) string) map[uint32]bool {
	out := map[uint32]bool{}

	if !b.Cost.Flags.Drift {
		return out
	}

	for _, m := range b.Catalog.Monitors {
		if checked(b, m, getenv) {
			out[m.ServiceID] = true
		}
	}

	return out
}

// checked reports whether drift checks run on a model: keyed, direct (not
// through a gateway), of a kind we can grade, and allowed to be compared.
func checked(b *config.Bundle, m *catalog.Monitor, getenv func(string) string) bool {
	if m.Mode != catalog.ModeInference || m.Provider != "" || !Supported(m.Kind) || !m.Keyed(getenv) {
		return false
	}

	// A model whose checks are switched off is not called at all. One that
	// is checked rarely still gets the eval set: the set has its own
	// cadence, and whether it runs is the drift flag's to say.
	if m.Off() {
		return false
	}

	// Its answers are longer than a check's, so one of its calls can cost more
	// than one call may (cost.max_call_usd) where a check does not.
	if !sched.Allowed(sched.Estimate(b.Cost.PriceFor(m.Target), longest+probe.PromptCeiling, maxAnswer), b.Cost) {
		return false
	}

	s := b.Catalog.ServiceByID(m.ServiceID)

	return s != nil && !s.HideComparisons
}

// Score grades answers. It returns the 0..100 score and the per-prompt rows.
func Score(prompts []Prompt, answers map[string]string, latency map[string]time.Duration) (float64, []store.EvalResult) {
	var (
		sum  float64
		rows []store.EvalResult
	)

	for _, p := range prompts {
		a, ok := answers[p.ID]

		g := 0.0
		if ok {
			g = p.Grade(a)
		}

		sum += g
		h := sha256.Sum256([]byte(strings.TrimSpace(a)))
		rows = append(rows, store.EvalResult{
			Prompt: p.ID, Passed: g == 1, Score: g * 100, Latency: latency[p.ID], AnswerHash: hex.EncodeToString(h[:]),
		})
	}

	if len(prompts) == 0 {
		return 0, rows
	}

	return math.Round(sum/float64(len(prompts))*1000) / 10, rows
}

// Drifted applies the drift rule to a new score.
func Drifted(score float64, prev engine.DriftScore, had bool) (baseline float64, drifted bool) {
	if !had || len(prev.Trend) < MinHistory {
		return 0, false
	}

	// The baseline is the average of the earlier runs: prev.Avg14 excludes
	// prev's own latest run, so fold that in.
	n := float64(len(prev.Trend))
	if n > 14 {
		n = 14
	}

	baseline = (prev.Avg14*(n-1) + prev.Score) / n

	return baseline, math.Abs(score-baseline) >= Threshold
}

// RunDue evaluates the models that are due and returns how many it ran.
func (r *Runner) RunDue(ctx context.Context, now time.Time) (int, error) {
	if !r.mu.TryLock() {
		return 0, nil // the previous pass is still running
	}
	defer r.mu.Unlock()

	b := r.o.Config.Get()

	last, err := r.o.Store.LastEvalRuns(ctx)
	if err != nil {
		return 0, err
	}

	due := Due(b, r.waiting(last, now), r.o.Getenv, now)
	if len(due) == 0 {
		return 0, nil
	}

	prev, err := r.o.Store.DriftScores(ctx, now)
	if err != nil {
		return 0, err
	}

	n := 0

	for _, m := range due {
		started := r.o.Now().UTC()

		// The whole evaluation has to fit: half of one scores nothing. A
		// model that does not fit waits like one whose run was thrown away.
		release, ok := r.o.Guard.Reserve(r.ceiling(m, b.Cost), b.Cost, started)
		if !ok {
			r.o.Logf("drift: %s/%s not evaluated: the daily budget has no room for it", m.Service, m.Target)
			r.skipped[m.ID] = now

			continue
		}

		answers, latency := map[string]string{}, map[string]time.Duration{}
		failed := 0
		asked := make([]Prompt, 0, len(r.o.Prompts))

		for _, p := range r.o.Prompts {
			t0 := time.Now()

			a, err := r.o.Complete(ctx, m, p.Text)
			if err != nil {
				failed++
				continue
			}

			answers[p.ID], latency[p.ID] = a, time.Since(t0)
			asked = append(asked, p)
		}

		release()

		// A run where the API mostly failed measures availability, not
		// quality. Storing it would show up as a fake drop in score.
		if failed*2 > len(r.o.Prompts) {
			r.o.Logf("drift: skipped %s/%s: %d of %d calls failed", m.Service, m.Target, failed, len(r.o.Prompts))

			r.skipped[m.ID] = now

			continue
		}

		// The same holds for the calls that failed in a run that is kept:
		// the score is of the answers the model gave.
		score, rows := Score(asked, answers, latency)
		finished := r.o.Now().UTC()

		if err := r.o.Store.SaveEvalRun(ctx, m.ID, started, finished, score, rows); err != nil {
			return n, err
		}

		n++

		p, had := prev[m.ID]
		if baseline, yes := Drifted(score, p, had); yes && r.o.OnDrift != nil {
			s := b.Catalog.ServiceByID(m.ServiceID)
			dir := "dropped"

			if score > baseline {
				dir = "rose"
			}

			r.o.OnDrift(ctx, Finding{
				RunID: uint64(finished.Unix())*100000 + uint64(m.ID%100000), ServiceID: s.ID, Service: s.Slug,
				ServiceName: s.Name, Model: m.Name, At: finished, Score: score, Baseline: baseline,
				Summary: fmt.Sprintf("%s on %s %s to %.1f from %.1f, the average of its earlier runs, on our fixed task set.",
					m.Name, s.Name, dir, score, baseline),
			})
		}
	}

	return n, nil
}

// waiting returns last with the models whose run was thrown away less than
// RetryAfter ago marked as just evaluated, so that Due passes them over.
// r.mu held.
func (r *Runner) waiting(last map[uint32]time.Time, now time.Time) map[uint32]time.Time {
	if len(r.skipped) == 0 {
		return last
	}

	out := make(map[uint32]time.Time, len(last)+len(r.skipped))
	for id, t := range last {
		out[id] = t
	}

	for id, t := range r.skipped {
		if now.Sub(t) < RetryAfter {
			out[id] = now
		} else {
			delete(r.skipped, id)
		}
	}

	return out
}

// httpCompleter makes the non-streaming calls of an evaluation.
type httpCompleter struct {
	getenv func(string) string
	client *http.Client
	spend  func(m *catalog.Monitor, prompt string, u probe.Usage)
}

func (c *httpCompleter) complete(ctx context.Context, m *catalog.Monitor, prompt string) (string, error) {
	key := c.getenv(m.KeyEnv)

	base := m.BaseURL
	if base == "" && m.BaseEnv != "" {
		base = strings.TrimRight(c.getenv(m.BaseEnv), "/")
	}

	var (
		endpoint string
		body     map[string]any
		header   = http.Header{"Content-Type": {"application/json"}}
		pick     func(raw []byte) string
	)

	switch m.Kind {
	case "llm.anthropic":
		endpoint = base + "/v1/messages"
		header.Set("x-api-key", key)
		header.Set("anthropic-version", "2023-06-01")

		body = map[string]any{"model": m.Target, "max_tokens": AnswerTokens, "messages": []map[string]string{{"role": "user", "content": prompt}}}
		pick = func(raw []byte) string {
			var v struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			}

			_ = json.Unmarshal(raw, &v)

			var sb strings.Builder
			for _, p := range v.Content {
				sb.WriteString(p.Text)
			}

			return sb.String()
		}

	case "llm.gemini":
		endpoint = base + "/models/" + url.PathEscape(m.Target) + ":generateContent"
		header.Set("x-goog-api-key", key)

		body = map[string]any{
			"contents":         []map[string]any{{"parts": []map[string]string{{"text": prompt}}}},
			"generationConfig": map[string]any{"maxOutputTokens": AnswerTokens, "temperature": 0},
		}
		pick = func(raw []byte) string {
			var v struct {
				Candidates []struct {
					Content struct {
						Parts []struct {
							Text string `json:"text"`
						} `json:"parts"`
					} `json:"content"`
				} `json:"candidates"`
			}

			_ = json.Unmarshal(raw, &v)

			var sb strings.Builder

			if len(v.Candidates) > 0 {
				for _, p := range v.Candidates[0].Content.Parts {
					sb.WriteString(p.Text)
				}
			}

			return sb.String()
		}

	default: // llm.openai and every OpenAI-compatible API
		endpoint = base + "/chat/completions"

		switch m.Auth {
		case "api-key":
			header.Set("api-key", key)
		case "x-api-key":
			header.Set("x-api-key", key)
		default:
			header.Set("Authorization", "Bearer "+key)
		}

		body = map[string]any{"model": m.Target, "messages": []map[string]string{{"role": "user", "content": prompt}}}

		// OpenAI's own newer models take max_completion_tokens and reject a
		// temperature other than the default.
		if u, err := url.Parse(base); err == nil && (strings.HasSuffix(u.Host, "openai.com") || strings.HasSuffix(u.Host, "openai.azure.com")) {
			body["max_completion_tokens"] = maxAnswer
		} else {
			body["max_tokens"], body["temperature"] = AnswerTokens, 0
		}

		pick = func(raw []byte) string {
			var v struct {
				Choices []struct {
					Message struct {
						Content string `json:"content"`
					} `json:"message"`
				} `json:"choices"`
			}

			_ = json.Unmarshal(raw, &v)

			if len(v.Choices) == 0 {
				return ""
			}

			return v.Choices[0].Message.Content
		}
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}

	req.Header = header

	resp, err := c.client.Do(req)
	if err != nil {
		c.spend(m, prompt, probe.Usage{})

		// The error text of net/http includes the URL, never a header, so
		// the key cannot leak through it.
		return "", err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	// A request the provider refused is not billed.
	if resp.StatusCode/100 == 2 {
		var used probe.Usage

		if err == nil {
			used.Read(raw)
		}

		c.spend(m, prompt, used)
	}

	if err != nil {
		return "", err
	}

	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("drift: %s answered %d", m.Service, resp.StatusCode)
	}

	return pick(raw), nil
}
