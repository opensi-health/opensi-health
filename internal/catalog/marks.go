package catalog

import (
	"strings"
	"unicode"
)

// setMarks gives every service its two letters, once, when the catalog is
// read. No two share a pair while another is free: in catalog order each takes
// the first one nobody has, so a service added at the end changes no other
// mark.
func setMarks(services []*Service) {
	used := map[string]bool{}

	for _, s := range services {
		s.Mark = mono2(s.Name)

		for _, c := range pairs(s.Name) {
			if !used[strings.ToLower(c)] {
				s.Mark = c

				break
			}
		}

		used[strings.ToLower(s.Mark)] = true
	}
}

// markWords are the words of a name, letters and digits only.
func markWords(name string) []string {
	return strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// mono2 is the two letters of a service's mark: the first letters of its
// first two words, else its first letter and its next capital or digit, else
// its first two letters. OpenAI is OA, Claude Code is CC, Groq is Gr.
func mono2(name string) string {
	words := markWords(name)
	if len(words) == 0 {
		return ""
	}

	first := []rune(words[0])
	if len(words) > 1 {
		return string(first[0]) + string([]rune(words[1])[0])
	}

	for _, r := range first[1:] {
		if unicode.IsUpper(r) || unicode.IsDigit(r) {
			return string(first[0]) + string(r)
		}
	}

	return string(first[:min(2, len(first))])
}

// pairs are the letters a name could go by, best first.
func pairs(name string) []string {
	words := markWords(name)
	if len(words) == 0 {
		return nil
	}

	first := []rune(words[0])
	out := []string{mono2(name)}

	for _, w := range words[1:] {
		out = append(out, string(first[0])+string([]rune(w)[0]))
	}

	for _, r := range first[1:] {
		out = append(out, string(first[0])+string(r))
	}

	return out
}
