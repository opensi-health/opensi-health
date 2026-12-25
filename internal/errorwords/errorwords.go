// Package errorwords is what an error message from Claude or OpenAI
// likely means: a fault of theirs, a limit, or something on the reader's
// side. Each rule rests on the company's own documentation, or says that it
// is our reading. The page (/down-or-me) writes the rules out in full, and
// its script matches a pasted message against the same patterns in the
// visitor's browser: no message ever reaches this server.
//
// It imports the standard library only.
package errorwords

import (
	"regexp"
	"slices"
)

// Who a message points at. It is always "likely": a message is not an
// account, and a company can fail before it says so.
type Who string

const (
	Them   Who = "them"
	Limit  Who = "limit"
	You    Who = "you"
	Unsure Who = "unsure"
)

// Says is the answer in words.
func (w Who) Says() string {
	return map[Who]string{
		Them:   "Likely their side",
		Limit:  "Likely a limit on your account",
		You:    "Likely something on your side",
		Unsure: "Can’t tell from this message",
	}[w]
}

// Company is one set of messages.
type Company struct {
	ID, Name string
	Down     string // our page that says whether it is down now
	Names    string // a pattern of the words that show a message is from it
}

// Companies whose own error pages the rules were read from.
var Companies = []Company{
	{"claude", "Claude", "/is-claude-down", `\b(claude|anthropic|opus|sonnet|haiku|fable|mythos)\b`},
	{"openai", "OpenAI", "/is-openai-down", `\b(openai|chatgpt|codex|gpt-?\d[\w.-]*)`},
}

// Others are companies a message can come from whose words are not here. A
// message that names one is never explained with another company's words,
// also when that company serves the same model.
const Others = `\b(bedrock|amazonaws|aws|azure|vertex|openrouter|deepseek|mistral|groq|grok|xai|x\.ai|copilot|perplexity|ollama|litellm)\b|\bcursor(?:\s|:|$)|\bcursor\.(?:com|sh)\b`

// NotYet is the marks of a Gemini error: its names, and the wording and
// status words of its API. Its answers have not been compared with Google's
// own error page, so such a message gets no answer, not even a general one.
const NotYet = `\bgemini\b|generativelanguage|\bgoogle[._-](?:genai|generativeai|api[._-]core)\b|google ai studio|api key not valid|api_key_invalid|prepay credit balance|user location is not supported for the api|(?:\b\d{3}\b|"status")\W+(?:resource_exhausted|invalid_argument|failed_precondition|permission_denied|deadline_exceeded|unavailable\b[^a-z]*(?:$|the |")|internal\b\W*(?:$|"))`

// Covered is false for a message from Gemini, unless the reader says that it
// is from a company whose words are here.
func Covered(message, company string) bool {
	return company != "" && company != "other" || !fits(NotYet, message)
}

// Rule is one message and what it likely means.
type Rule struct {
	ID      string
	Company string // a Company's ID, or "" for a reading of ours that fits any
	Who     Who
	Shows   string // the message as it is printed
	Means   string // in our words
	Quote   string // the company's own words, exactly; "" when we have none
	Next    string
	Source  string // the page the rule was read from; "" for a reading of ours
	// Sure says the pattern is this company's alone, so it is enough
	// without the company's name.
	Sure bool
	// Match is a pattern that Go and a browser read alike, ignoring case,
	// line by line. Code is one more, tried only once the company is known:
	// a bare status code belongs to nobody.
	Match, Code string
}

// fits is how Go runs a pattern. The page's script adds the same two flags.
func fits(pattern, message string) bool {
	return pattern != "" && regexp.MustCompile("(?im)"+pattern).MatchString(message)
}

// code matches an HTTP status where a message states one, and not a number
// that happens to be there ("line 500", "500 ms").
func code(n string) string {
	return `(?:error|status|https?(?:/[\d.]+)?|code)["':\s(-]{0,6}(?:code)?["':\s(-]{0,4}(?:` + n + `)\b|^\W*(?:` + n + `)(?:\W*$|[ :-]+[a-ln-z{]|[ :-]+m[^s])`
}

// Judge is the answer for a message: the first rule that fits. Company is a
// Company's ID when the reader picked one, "other" for one that is not here,
// or "" to go by the words. It returns nil when no rule fits or the message is
// not covered, and the page then says which of the two. The page's script does the same; the two
// are tested on one list of messages.
func Judge(message, company string) *Rule {
	if !Covered(message, company) {
		return nil
	}

	if company == "" {
		company = From(message)
	}

	for i, r := range Rules {
		known := r.Company == "" || r.Company == company
		if (known || company == "" && r.Sure) && fits(r.Match, message) || known && fits(r.Code, message) {
			return &Rules[i]
		}
	}

	return nil
}

// From is the company a message names: its ID, "other", or "" when it names
// none or more than one.
func From(message string) string {
	if fits(Others, message) {
		return "other"
	}

	found := ""

	for _, c := range Companies {
		if fits(c.Names, message) {
			if found != "" {
				return ""
			}

			found = c.ID
		}
	}

	return found
}

// Order is the rule's place in Rules, for the page's script: the page lists
// them by company, and they are tried in this order.
func (r Rule) Order() int {
	return slices.IndexFunc(Rules, func(o Rule) bool { return o.ID == r.ID })
}

// Of is the rules of one company, or our own for "".
func Of(company string) []Rule {
	var out []Rule

	for _, r := range Rules {
		if r.Company == company {
			out = append(out, r)
		}
	}

	return out
}
