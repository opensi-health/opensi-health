package web

import (
	"slices"
	"strings"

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
// a small typing slip away.
func matchServices(s *engine.Snapshot, q string) (exact *engine.Service, matches []*engine.Service) {
	q = searchQuery(q)
	sq := plainName(q)

	if sq == "" {
		return nil, nil
	}

	holds := func(name string) bool {
		return strings.Contains(strings.ToLower(name), q) || strings.Contains(plainName(name), sq)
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
		return exact, append([]*engine.Service{exact}, matches...)
	}

	if len(matches) == 0 {
		if v := nearest(s, q); v != nil {
			matches = append(matches, v)
		}
	}

	return nil, matches
}
