package ask

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/mcp"
)

// What the visitor reads. Every word of it is ours: of the model's reply only
// the numbers of pieces are taken, and the rest is neither shown nor kept.

// Answer is what the visitor gets.
type Answer struct {
	Text  string
	Links []Link
	// Now is the reading of each service the answer is about.
	Now []Reading
}

// Link leads to a page of ours.
type Link struct {
	Href string `json:"href"`
	Text string `json:"text"`
}

// Reading is a status as the pages show it.
type Reading struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Slug  string `json:"slug"` // of the status, for its colour
	Href  string `json:"href"`
	Read  string `json:"read"`
}

const (
	sayNothing = "I don’t have an answer to that. I can help with whether a service is down, what an error message means, and how to use OpenSI."
	sayUnknown = "I can’t tell which service you mean, or we don’t watch it, so I can’t say how it is doing."
	sayLate    = "Our own readings are late right now, so we can’t say how a service is doing."
	sayThree   = "I can look at three services at a time."

	// maxPicked is the most pieces of one answer, and maxAnswer about the most
	// characters: a piece that does not fit is left out whole.
	maxPicked = 4
	maxAnswer = 1000
)

// picked are the pieces a reply names, as places in a list of n: whole numbers
// from 1 to n, each once, and nothing else of the reply.
func picked(reply string, n int) []int {
	var out []int

	for _, word := range strings.FieldsFunc(reply, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(",;[]", r) }) {
		i, err := strconv.Atoi(strings.TrimSuffix(word, "."))
		if err == nil && i >= 1 && i <= n && !slices.Contains(out, i-1) && len(out) < maxPicked {
			out = append(out, i-1)
		}
	}

	return out
}

// compose makes the answer: our sentences on the status first, then the pieces
// the model picked, word for word. ok is false where neither says anything.
func compose(r Reply, f Facts) (out Answer, ok bool) {
	head := f.Lead
	if f.Unknown {
		head = append([]string{sayUnknown}, head...)
	}

	if f.More {
		head = append(slices.Clip(head), sayThree)
	}

	var (
		parts []string
		used  []int
		size  = utf8.RuneCountInString(strings.Join(head, " "))
	)

	// A reply that was refused or cut off picks nothing.
	if r.Stop != "refusal" && r.Stop != "max_tokens" {
		for _, i := range picked(r.Text, len(f.List)) {
			text := f.List[i].Text
			if n := utf8.RuneCountInString(text); !slices.Contains(parts, text) && size+n <= maxAnswer {
				parts, used, size = append(parts, text), append(used, i), size+n
			}
		}
	}

	if len(parts) == 0 && len(f.Lead) == 0 && !f.Unknown {
		return Answer{}, false
	}

	if len(head) > 0 {
		parts = append([]string{strings.Join(head, " ")}, parts...)
	}

	out = Answer{Text: strings.Join(parts, "\n")}
	f.point(&out, used)

	return out, true
}

// point adds the links and the readings.
func (f Facts) point(out *Answer, used []int) {
	seen := map[string]bool{}

	reading := func(r mcp.StatusRead) {
		href := "/status/" + r.Slug
		if f.Late || seen[href] {
			return
		}

		seen[href] = true
		at := ""

		if !r.ReadAt.IsZero() {
			at = r.ReadAt.UTC().Format("2 Jan 15:04 UTC")
		}

		out.Now = append(out.Now, Reading{Name: r.Name, Label: r.Status.Label(), Slug: r.Status.Slug(), Href: href, Read: at})
	}

	if len(f.Lead) > 0 {
		for _, r := range f.Services {
			reading(r)
		}
	}

	for _, i := range used {
		x := f.List[i]

		at := slices.IndexFunc(f.Services, func(r mcp.StatusRead) bool { return "/status/"+r.Slug == x.Href })
		if at >= 0 {
			reading(f.Services[at])

			continue
		}

		if x.Href == "" || seen[x.Href] || len(out.Links) == 3 {
			continue
		}

		seen[x.Href] = true
		out.Links = append(out.Links, Link{x.Href, linkText(x)})
	}
}

// linkText is what a link of ours says.
func linkText(x Fact) string {
	switch {
	case x.Href == "/":
		return "All services now"
	case x.Href == "/pricing":
		return "Pricing"
	case x.Href == "/down-or-me":
		return "Error help"
	case x.Href == "/contact":
		return "Talk to us"
	case strings.HasPrefix(x.Href, "/errors/"):
		return "What each error code means"
	}

	return x.Title
}
