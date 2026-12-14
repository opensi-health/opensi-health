package probe

import (
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

func TestUsageReadsWhatEachProviderReports(t *testing.T) {
	tests := []struct {
		name   string
		frames []string
		want   Usage
	}{
		{"anthropic: the closing count, not the opening one", []string{
			`{"type":"message_start","message":{"usage":{"input_tokens":17,"output_tokens":1}}}`,
			`{"type":"message_delta","usage":{"output_tokens":40}}`,
		}, Usage{In: 17, Out: 40, Final: true}},
		{"anthropic: cut off before the closing count", []string{
			`{"type":"message_start","message":{"usage":{"input_tokens":17,"output_tokens":1}}}`,
		}, Usage{In: 17, Out: 1}},
		{"anthropic: cached input is input", []string{
			`{"usage":{"input_tokens":2,"cache_creation_input_tokens":3,"cache_read_input_tokens":5,"output_tokens":4}}`,
		}, Usage{In: 10, Out: 4, Final: true}},
		{"openai: completion tokens hold the reasoning", []string{
			`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":200,"total_tokens":212,"completion_tokens_details":{"reasoning_tokens":198}}}`,
		}, Usage{In: 12, Out: 200, Final: true}},
		{"a compatible API that counts reasoning only in the total", []string{
			`{"usage":{"prompt_tokens":12,"completion_tokens":1,"total_tokens":113}}`,
		}, Usage{In: 12, Out: 101, Final: true}},
		{"openrouter names the price", []string{
			`{"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17,"cost":0.00042}}`,
		}, Usage{In: 12, Out: 5, USD: 0.00042, Final: true}},
		{"openai: usage is null until the last chunk", []string{`{"choices":[],"usage":null}`}, Usage{}},
		{"gemini: thoughts are billed as output", []string{
			`{"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":1,"thoughtsTokenCount":60,"totalTokenCount":70}}`,
		}, Usage{In: 9, Out: 61, Final: true}},
		{"bedrock", []string{`{"usage":{"inputTokens":14,"outputTokens":3,"totalTokens":17}}`}, Usage{In: 14, Out: 3, Final: true}},
		{"not json", []string{`<html>`}, Usage{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var u Usage
			for _, f := range tc.frames {
				u.Read([]byte(f))
			}

			if u != tc.want {
				t.Errorf("usage = %+v, want %+v", u, tc.want)
			}
		})
	}
}

func TestACallOfUnknownCostIsChargedTheMost(t *testing.T) {
	m := &catalog.Monitor{MaxTokens: 256}

	tests := []struct {
		name     string
		u        Usage
		complete bool
		in, out  int
		usd      float64
	}{
		{"known", Usage{In: 12, Out: 3, USD: 0.1, Final: true}, true, 12, 3, 0.1},
		{"never said", Usage{}, true, PromptCeiling, 256, 0},
		{"broke off", Usage{In: 12, Out: 3, USD: 0.1, Final: true}, false, PromptCeiling, 256, 0},
		{"only the opening count", Usage{In: 100, Out: 1}, true, 100, 256, 0},
	}

	for _, tc := range tests {
		var r Result

		r.Charge(m, tc.u, tc.complete)

		if r.TokensIn != tc.in || r.TokensOut != tc.out || r.USD != tc.usd {
			t.Errorf("%s: charged %d in, %d out, $%v", tc.name, r.TokensIn, r.TokensOut, r.USD)
		}
	}
}
