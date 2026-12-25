package mailtpl

import (
	"strings"
	"testing"
)

// A long unbroken word, such as an address, wraps in every running line and
// does not widen the mail on a narrow screen.
func TestALongWordWraps(t *testing.T) {
	page, err := HTML(Email{Heading: "h", Lead: []string{"lead-text"}, Sections: []Section{{
		Title: "t", Lines: []string{"line-text"}, Rows: []Row{{Lead: "row-lead", Text: "row-text"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}

	for _, text := range []string{"lead-text", "line-text", "row-lead"} {
		before, _, _ := strings.Cut(page, text)
		tag := before[strings.LastIndex(before, "<p "):]

		if !strings.Contains(tag, "overflow-wrap:anywhere;word-break:break-word") {
			t.Errorf("%s does not wrap: %s", text, tag)
		}
	}

	// A link a mail program makes of an address has the colour of the others,
	// in the dark too.
	_, dark, _ := strings.Cut(page, "prefers-color-scheme: dark")
	if !strings.Contains(dark, "a { color: #8FCBB7; }") {
		t.Error("an unclassed link keeps the light colour in the dark")
	}
}
