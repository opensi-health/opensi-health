package catalog

import (
	"strings"
	"testing"
)

func named(names ...string) []*Service {
	out := make([]*Service, len(names))
	for i, n := range names {
		out[i] = &Service{Name: n}
	}

	return out
}

func TestAMarkIsTwoLettersOfTheName(t *testing.T) {
	for name, want := range map[string]string{
		"OpenAI": "OA", "Claude Code": "CC", "Groq": "Gr", "xAI": "xA", "v0": "v0", "Otter.ai": "Oa", "fal": "fa", "": "", "X": "X",
	} {
		if got := mono2(name); got != want {
			t.Errorf("mono2(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestMarksAreUniqueWhileAFreePairExists(t *testing.T) {
	list := named("Cursor", "Cua", "Cub", "Claude Code", "Crisp Cloud")
	setMarks(list)

	seen := map[string]string{}

	for _, s := range list {
		k := strings.ToLower(s.Mark)
		if len([]rune(s.Mark)) != 2 {
			t.Errorf("%s has the mark %q", s.Name, s.Mark)
		}

		if o := seen[k]; o != "" {
			t.Errorf("%s and %s share the mark %q", o, s.Name, s.Mark)
		}

		seen[k] = s.Name
	}

	// With no pair free the mark is shared rather than empty.
	twins := named("Aa", "Aa")
	if setMarks(twins); twins[0].Mark != "Aa" || twins[1].Mark != "Aa" {
		t.Errorf("two services of one name have the marks %q and %q", twins[0].Mark, twins[1].Mark)
	}
}

func TestAServiceAddedAtTheEndChangesNoOtherMark(t *testing.T) {
	before, after := named("OpenAI", "Cursor", "Groq"), named("OpenAI", "Cursor", "Groq", "Oak AI")
	setMarks(before)
	setMarks(after)

	for i, s := range before {
		if after[i].Mark != s.Mark {
			t.Errorf("%s went from %q to %q", s.Name, s.Mark, after[i].Mark)
		}
	}
}
