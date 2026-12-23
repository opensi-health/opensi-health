package web

import (
	"slices"
	"strings"
	"unicode"

	"github.com/opensi-health/opensi-health/internal/engine"
)

// What a search box finds. The directory and the report search both go by
// these, over the names the home page's search box offers and their aliases.

// searchQuery is what a visitor typed without the words that ask about a
// service rather than name it: "is chatgpt down" searches for "chatgpt".
func searchQuery(q string) string {
	words := strings.Fields(strings.ToLower(q))
	asked := slices.ContainsFunc(words, asksAbout)
	words = slices.DeleteFunc(words, asksAbout)

	if asked && len(words) > 1 && words[0] == "is" {
		words = words[1:]
	}

	return strings.Join(words, " ")
}

func asksAbout(word string) bool {
	switch strings.TrimRight(word, "?!.") {
	case "down", "status":
		return true
	}

	return false
}

// matchServices is what q names. exact is the service whose name or alias q
// is, whatever its case, spaces and hyphens, or nil. matches is every service
// whose name or one of whose models holds q, exact first; with none, the one
// a small typing slip away. What is not exact is a suggestion, and a page
// says first that it does not track what was asked (I99).
func matchServices(s *engine.Snapshot, q string) (exact *engine.Service, matches []*engine.Service, guessed bool) {
	q = searchQuery(q)
	sq := plainName(q)

	if sq == "" {
		return nil, nil, false
	}

	// A name holds q where q starts it or one of its words: letters in the
	// middle of another word are not that product's name.
	holds := func(name string) bool {
		if strings.HasPrefix(plainName(name), sq) {
			return true
		}

		words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})

		for i := range words {
			if strings.HasPrefix(strings.Join(words[i:], " "), q) || strings.HasPrefix(strings.Join(words[i:], ""), sq) {
				return true
			}
		}

		return false
	}

	for _, v := range s.Services {
		names := append(searchNames(v.Def), v.Def.Slug, v.Def.FullName())
		names = append(names, v.Def.Aliases...)

		if exact == nil && slices.ContainsFunc(names, func(n string) bool { return plainName(n) == sq }) {
			exact = v

			continue
		}

		if slices.ContainsFunc(names, holds) ||
			slices.ContainsFunc(v.Models, func(m *engine.Model) bool { return m.Via == "" && holds(m.Name) }) {
			matches = append(matches, v)
		}
	}

	if exact != nil {
		return exact, append([]*engine.Service{exact}, matches...), false
	}

	if len(matches) == 0 {
		if v := nearest(s, q); v != nil {
			matches, guessed = append(matches, v), true
		}
	}

	return nil, matches, guessed
}
