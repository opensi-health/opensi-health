// Package wording states the site's wording rule in a form every package's
// tests can call. Text a visitor, a screen reader, a feed reader or a mail
// reader can read names the subject "Super Intelligence": two words, both
// capitalised, in full. It never uses "AI", "artificial intelligence" or the
// abbreviation "SI" as a word of ours, and never another spelling of the term
// (one word, a hyphen, lower case). A third party's own name ("Mistral AI",
// "Vercel AI Gateway") stays as its owner spells it; "OpenAI", "xAI" and
// "OpenSI" are single words and are not matched at all. Allowed lists the
// exceptions, each a whole text.
package wording

import (
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Term is the one spelling of the product's word.
const Term = "Super Intelligence"

// ThirdParty is the names of others that carry "AI" as a word of their own.
// A caller with a catalog adds the catalog's names to these.
var ThirdParty = []string{
	"Azure OpenAI", "Vercel AI Gateway", "Cloudflare AI Gateway", "Together AI", "Mistral AI", "Fireworks AI",
	"Google AI Studio", "Vertex AI", "Workers AI", "Notion AI",
}

// Allowed is the few texts of ours that say "AI" to a visitor, word for word
// (the owner’s decision, 2026-12-24/25). Any other use is still a slip.
var Allowed = []string{
	// The first screen, its picture and the title.
	"See which AI services are down", "We watch the AI services your app depends on, and your app too.",
	"Each building is an AI service", "AI services down? ChatGPT, Claude, Cursor",
	// The ways in from an AI app.
	"Use your AI", "Which AI do you use?", "Another AI app",
	// What we do.
	"See if an AI service you use has a problem.",
	"Connect your AI", "Or ask the AI you use", "another AI app", "open Settings, then AI, then MCP Servers",
	"We watch the AI services your app depends on.",
	// Adding an app.
	"Is it an AI app?", "We found no AI app at", "Public pages are for AI apps and what they run on.", "It is not an AI app",
}

var banned = []*regexp.Regexp{
	regexp.MustCompile(`\bAI\b`),
	regexp.MustCompile(`\bSI\b`),
	regexp.MustCompile(`(?i)artificial[\s-]+intelligence`),
}

// anySpelling finds the term however it is written; only Term is right.
var anySpelling = regexp.MustCompile(`(?i)super[\s-]*intelligen[a-z]*`)

// plain is the text with a non-breaking space read as a space: the two words
// of the term may be tied together on a page.
func plain(text string) string { return strings.ReplaceAll(text, " ", " ") }

// Misspelt returns every spelling of the term in the text that is not Term.
func Misspelt(text string) []string {
	var out []string

	for _, m := range anySpelling.FindAllString(plain(text), -1) {
		if m != Term {
			out = append(out, m)
		}
	}

	return out
}

// Count is how many times the text uses the term, spelt right.
func Count(text string) int { return strings.Count(plain(text), Term) }

// vendorQuote is a sentence of somebody else's, as the pages mark it. It is
// their wording, so the rule does not read it. Nothing else is skipped.
var vendorQuote = regexp.MustCompile(`(?s)<q class="vendor-quote">.*?</q>`)

// WithoutQuotes is a page without the vendors' quoted words.
func WithoutQuotes(page string) string { return vendorQuote.ReplaceAllString(page, " ") }

// Without is the text with the given names (and ThirdParty and Allowed) taken out,
// longest first, so that what is left is our own words.
func Without(text string, names ...string) string {
	all := slices.Concat(names, ThirdParty, Allowed)
	sort.SliceStable(all, func(i, j int) bool { return len(all[i]) > len(all[j]) })

	for _, n := range all {
		if n != "" {
			text = strings.ReplaceAll(text, n, " ")
		}
	}

	return text
}

// Slips returns every place the text breaks the rule, each with the words
// around it. Names are third parties' own names, which are left alone.
func Slips(text string, names ...string) []string {
	own := Without(plain(text), names...)

	var out []string

	for _, re := range append(append([]*regexp.Regexp(nil), banned...), anySpelling) {
		for _, loc := range re.FindAllStringIndex(own, -1) {
			if re == anySpelling && own[loc[0]:loc[1]] == Term {
				continue
			}

			from, to := max(loc[0]-50, 0), min(loc[1]+50, len(own))
			out = append(out, strings.Join(strings.Fields(strings.ToValidUTF8(own[from:to], "")), " "))
		}
	}

	return out
}
