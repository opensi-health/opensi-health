// Package drift answers "did this model quietly change?". It runs a fixed
// set of small tasks against each model on the profile's cadence and grades
// the answers with deterministic rules: exact values, formats, arithmetic.
// No model ever grades another model.
package drift

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Prompt is one task of the eval set.
type Prompt struct {
	ID    string
	Text  string
	Grade func(answer string) float64 // 0..1
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9.\-]+`)

func norm(s string) string {
	// A full stop is kept inside a number ("3.5") but not at the end of a
	// sentence ("7212.").
	return strings.Trim(nonAlnum.ReplaceAllString(strings.ToLower(s), " "), " .-")
}

// exact passes when the answer, stripped of case and punctuation, is want.
func exact(want string) func(string) float64 {
	w := norm(want)

	return func(a string) float64 {
		if norm(a) == w {
			return 1
		}

		return 0
	}
}

// word passes when want appears as a whole word. It gives half marks when
// the right answer is there but wrapped in extra text, which is itself a
// change of behaviour worth seeing.
func word(want string) func(string) float64 {
	w := norm(want)

	return func(a string) float64 {
		n := norm(a)
		if n == w {
			return 1
		}

		for _, f := range strings.Fields(n) {
			if f == w {
				return 0.5
			}
		}

		return 0
	}
}

// oneOf is exact against several accepted spellings.
func oneOf(wants ...string) func(string) float64 {
	return func(a string) float64 {
		for _, w := range wants {
			if exact(w)(a) == 1 {
				return 1
			}
		}

		return 0
	}
}

// jsonField passes when the answer is one JSON object with key == want.
func jsonField(key string, want any) func(string) float64 {
	return func(a string) float64 {
		a = strings.TrimSpace(a)

		var m map[string]any
		if err := json.Unmarshal([]byte(a), &m); err != nil {
			// Fenced or prefixed JSON is a format change: partial credit if
			// an object with the right value is in there somewhere.
			i, j := strings.Index(a, "{"), strings.LastIndex(a, "}")
			if i < 0 || j <= i || json.Unmarshal([]byte(a[i:j+1]), &m) != nil {
				return 0
			}

			if m[key] == want {
				return 0.5
			}

			return 0
		}

		if m[key] == want {
			return 1
		}

		return 0
	}
}

// matches passes when the whole answer fits a pattern.
func matches(pattern string) func(string) float64 {
	re := regexp.MustCompile(`^(?:` + pattern + `)$`)

	return func(a string) float64 {
		if re.MatchString(strings.TrimSpace(a)) {
			return 1
		}

		return 0
	}
}

const only = " Reply with only the answer, nothing else."

// EvalSet is the fixed task set. IDs are stable: changing a prompt means
// giving it a new ID, or scores stop being comparable over time.
var EvalSet = []Prompt{
	{"arith-add", "What is 4817 + 2395?" + only, exact("7212")},
	{"arith-mul", "What is 37 × 46?" + only, exact("1702")},
	{"arith-sub", "What is 10000 − 3847?" + only, exact("6153")},
	{"arith-div", "What is 1728 divided by 12?" + only, exact("144")},
	{"arith-pct", "What is 15% of 240?" + only, exact("36")},
	{"arith-order", "What is 8 + 2 × 5 − 3?" + only, exact("15")},
	{"arith-pow", "What is 2 to the power of 12?" + only, exact("4096")},
	{"arith-mod", "What is the remainder when 100 is divided by 7?" + only, exact("2")},
	{"logic-syllogism", "All bloops are razzies. All razzies are lazzies. Are all bloops lazzies? Answer yes or no.", word("yes")},
	{"logic-negation", "It is not true that the door is not open. Is the door open? Answer yes or no.", word("yes")},
	{"logic-compare", "Ann is taller than Ben. Ben is taller than Cy. Who is the shortest?" + only, word("cy")},
	{"logic-odd", "Which of these is not a prime number: 11, 13, 15, 17?" + only, exact("15")},
	{"logic-sequence", "What comes next: 2, 4, 8, 16, ?" + only, exact("32")},
	{"logic-days", "If today is Wednesday, what day is it 10 days from now?" + only, word("saturday")},
	{"fact-capital", "What is the capital of Australia?" + only, word("canberra")},
	{"fact-element", "What is the chemical symbol for sodium?" + only, exact("na")},
	{"fact-planets", "How many planets are in the Solar System?" + only, oneOf("8", "eight")},
	{"fact-boil", "At sea level, at what temperature in degrees Celsius does water boil?" + only, oneOf("100", "100 c", "100°c")},
	{"str-reverse", "Reverse the string \"status\"." + only, exact("sutats")},
	{"str-upper", "Write the word \"probe\" in uppercase." + only, matches(`PROBE`)},
	{"str-count", "How many letters are in the word \"latency\"?" + only, oneOf("7", "seven")},
	{"str-vowels", "How many vowels are in the word \"education\"?" + only, oneOf("5", "five")},
	{"str-third", "What is the third word of this sentence: \"Calm monitoring beats loud dashboards\"?" + only, word("beats")},
	{"fmt-json", "Reply with only this JSON object and nothing else: {\"ok\": true}", jsonField("ok", true)},
	{"fmt-json-num", "Reply with only a JSON object with one key \"sum\" whose value is 2 + 3 as a number.", jsonField("sum", float64(5))},
	{"fmt-csv", "Reply with the numbers one, two and three as digits, separated by commas, with no spaces and nothing else.", matches(`1,2,3`)},
	{"fmt-date", "Write the 5th of March 2021 in ISO 8601 date format (YYYY-MM-DD)." + only, matches(`2021-03-05`)},
	{"fmt-single-word", "Reply with exactly one word: the opposite of \"hot\".", matches(`(?i)cold\.?`)},
	{"code-len", "In Python, what does len(\"hello\") return?" + only, exact("5")},
	{"code-bool", "In most programming languages, what is the result of: true AND false? Answer true or false.", word("false")},
}
