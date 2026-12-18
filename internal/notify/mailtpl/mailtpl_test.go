package mailtpl

import (
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/wording"
)

var button = regexp.MustCompile(`<a href="([^"]*)" target="_blank"`)

// ButtonURL is the href of the email's one button, unescaped, or "".
func ButtonURL(page string) string {
	m := button.FindAllStringSubmatch(page, -1)
	if len(m) != 1 {
		return ""
	}

	return html.UnescapeString(m[0][1])
}

func full() Email {
	return Email{
		Preheader:   "Started 4 Oct 2026 11:40 UTC.",
		Chip:        Chip{Label: "Major outage", Slug: "major-outage"},
		Heading:     "OpenAI has a major outage",
		Lead:        []string{"Requests fail."},
		Facts:       []Fact{{Key: "Service", Value: "OpenAI", URL: "https://health.example/status/openai"}, {Key: "Started", Value: "4 Oct 2026 11:40 UTC"}},
		Items:       []Item{{When: "4 Oct 11:40 UTC", Title: "OpenAI: Major outage", URL: "https://health.example/incidents/1"}},
		Sections:    []Section{{Title: "Incidents", Lines: []string{"None this week."}}},
		Button:      Link{Label: "View the incident", URL: "https://health.example/incidents/1?a=1&b=2"},
		Secondary:   Link{Label: "All of OpenAI", URL: "https://health.example/status/openai"},
		Note:        "It works once.",
		Why:         "You get this because of an alert rule.",
		Manage:      Link{Label: "Manage alerts", URL: "https://health.example/app/alerts"},
		Unsubscribe: "https://health.example/newsletter/unsubscribe?token=t",
	}
}

func TestTheButtonGoesToTheLinkAndTheLinkIsWrittenOut(t *testing.T) {
	e := full()

	page, err := HTML(e)
	if err != nil {
		t.Fatal(err)
	}

	if got := ButtonURL(page); got != e.Button.URL {
		t.Errorf("button goes to %q, want %q", got, e.Button.URL)
	}

	// The fallback: the same link as text, for a client that hides the button.
	if !strings.Contains(page, ">"+html.EscapeString(e.Button.URL)+"</a>") {
		t.Error("the button's link is not written out below it")
	}

	for _, want := range []string{
		"OpenSI Health", "https://opensi.health", `href="https://health.example/app/alerts"`,
		`href="https://health.example/newsletter/unsubscribe?token=t"`, ">Unsubscribe</a>",
		"c-major-outage", "#F5DADA", "prefers-color-scheme: dark", `name="color-scheme"`,
		"4 Oct 2026 11:40 UTC", `href="https://health.example/status/openai"`, "None this week.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the email lacks %q", want)
		}
	}
}

func TestEveryValueIsEscaped(t *testing.T) {
	bad := `<script>alert(1)</script>"><img src=x onerror=1>`
	e := Email{
		Preheader: bad, Chip: Chip{Label: bad, Slug: `x"><b>`}, Heading: bad, Lead: []string{bad},
		Facts:    []Fact{{Key: bad, Value: bad, URL: "javascript:alert(1)"}},
		Items:    []Item{{When: bad, Title: bad, URL: "javascript:alert(1)"}},
		Sections: []Section{{Title: bad, Lines: []string{bad}}},
		Button:   Link{Label: bad, URL: "javascript:alert(1)"}, Secondary: Link{Label: bad, URL: "https://x/" + bad},
		Note: bad, Why: bad, Manage: Link{Label: bad, URL: "https://x"}, Unsubscribe: "https://x/?q=" + bad,
	}

	page, err := HTML(e)
	if err != nil {
		t.Fatal(err)
	}

	for _, never := range []string{"<script>", "<img", `href="javascript:`, `x"><b>`} {
		if strings.Contains(page, never) {
			t.Errorf("the email carries %q unescaped", never)
		}
	}

	if !strings.Contains(page, "&lt;script&gt;") {
		t.Error("the heading is not in the email, escaped")
	}

	// An unknown chip colour is the neutral grey.
	if !strings.Contains(page, `class="c-none"`) {
		t.Error("an unknown chip is not grey")
	}
}

func TestAPlainEmailHasNoEmptyParts(t *testing.T) {
	page, err := HTML(Email{Heading: "Hello"})
	if err != nil {
		t.Fatal(err)
	}

	for _, never := range []string{"target=\"_blank\"", ">Unsubscribe<", "If the button does not work", "border-radius:999px"} {
		if strings.Contains(page, never) {
			t.Errorf("an email with no %q part shows one", never)
		}
	}

	if _, err := HTML(Email{}); err == nil {
		t.Error("an email with no heading rendered")
	}

	if Part(Email{}) != "" {
		t.Error("Part of an email that fails is not empty")
	}
}

func TestTheLayoutSaysNoAI(t *testing.T) {
	page, err := HTML(full())
	if err != nil {
		t.Fatal(err)
	}

	for _, s := range wording.Slips(page) {
		t.Errorf("layout: %q", s)
	}
}
