package probe

import (
	"encoding/json"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// PromptCeiling is the input size an inference call is held to cost before
// the provider has said. Prompt is about 12 tokens; a provider that wraps it
// in a template of its own bills more.
const PromptCeiling = 64

// Usage is what a provider says one call used.
type Usage struct {
	In, Out int
	// USD is the price of the call where the provider names it (OpenRouter
	// does); 0 where it does not.
	USD float64
	// Final reports whether a closing count was seen. Anthropic opens a
	// stream with a count of the output so far, which is not one.
	Final bool
}

// usageCounts holds the names the supported APIs use for the same two counts.
type usageCounts struct {
	// Anthropic. Cached input is reported apart from the rest.
	InputTokens   int `json:"input_tokens"`
	CacheCreation int `json:"cache_creation_input_tokens"`
	CacheRead     int `json:"cache_read_input_tokens"`
	OutputTokens  int `json:"output_tokens"`
	// OpenAI and the APIs compatible with it.
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	Cost             float64 `json:"cost"`
	// Bedrock.
	BedrockIn  int `json:"inputTokens"`
	BedrockOut int `json:"outputTokens"`
}

func (c usageCounts) in() int {
	return max(c.InputTokens+c.CacheCreation+c.CacheRead, c.PromptTokens, c.BedrockIn)
}

// out counts reasoning too. Some compatible APIs leave it out of
// completion_tokens and include it only in the total.
func (c usageCounts) out() int {
	out := max(c.OutputTokens, c.CompletionTokens, c.BedrockOut)
	if c.TotalTokens > 0 {
		out = max(out, c.TotalTokens-c.PromptTokens)
	}

	return out
}

// Read adds what one stream frame, or one whole reply, says about usage. Every
// API reports running totals, so the largest count seen is the count.
func (u *Usage) Read(data []byte) {
	var v struct {
		Usage   *usageCounts `json:"usage"`
		Message struct {
			Usage *usageCounts `json:"usage"`
		} `json:"message"`
		Gemini *struct {
			Prompt     int `json:"promptTokenCount"`
			Candidates int `json:"candidatesTokenCount"`
			Thoughts   int `json:"thoughtsTokenCount"`
			Total      int `json:"totalTokenCount"`
		} `json:"usageMetadata"`
	}

	if json.Unmarshal(data, &v) != nil {
		return
	}

	if c := v.Message.Usage; c != nil {
		u.In, u.Out = max(u.In, c.in()), max(u.Out, c.out())
	}

	if c := v.Usage; c != nil {
		u.In, u.Out, u.USD = max(u.In, c.in()), max(u.Out, c.out()), max(u.USD, c.Cost)
		u.Final = true
	}

	if g := v.Gemini; g != nil {
		u.In = max(u.In, g.Prompt)
		u.Out = max(u.Out, g.Candidates+g.Thoughts, g.Total-g.Prompt)
		u.Final = true
	}
}

// Charge sets what the spend guard counts for a call that the provider
// accepted. complete says the reply was read to its end. A call whose usage
// is not known for certain is charged the most it can have used, never less:
// a stream that broke off was still generated, and still billed.
func (r *Result) Charge(m *catalog.Monitor, u Usage, complete bool) {
	r.TokensIn, r.TokensOut, r.USD = u.In, u.Out, u.USD

	if !complete || !u.Final || u.In == 0 {
		r.TokensIn = max(u.In, PromptCeiling)
		r.TokensOut = max(u.Out, TokenLimit(m))
		r.USD = 0
	}
}
