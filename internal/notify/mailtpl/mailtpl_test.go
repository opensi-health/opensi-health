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
		WriteLink:   true,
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

	for _, never := range []string{"target=\"_blank\"", ">Unsubscribe<", "If the button does not open", "border-radius:999px"} {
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

// What is given, what to do first and who writes are each in the email once,
// escaped, and the link of the button is not written out unless asked for.
func TestAPassPointsAndASignature(t *testing.T) {
	const bad = `<i>x</i>`

	page, err := HTML(Email{
		Heading: "A gift", Pass: Pass{Title: "Pro" + bad, Text: "Free until March", Small: "Sign in as ada@example.com"},
		PointsTitle: "First", Points: []Row{{Lead: "Pick" + bad, Text: "Some services."}}, Sign: []string{"Ada" + bad, "OpenSI Health"},
		Button: Link{Label: "Start", URL: "https://health.example/signin"},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"Pro&lt;i&gt;", ">Free until March</p>", "Sign in as ada@example.com", "Pick&lt;i&gt;", "Some services.", "Ada&lt;i&gt;"} {
		if strings.Count(page, want) != 1 {
			t.Errorf("%q is there %d times", want, strings.Count(page, want))
		}
	}

	if strings.Contains(page, bad) || strings.Contains(page, "If the button does not open") {
		t.Error("something is not escaped, or the button's link is written out")
	}

	if ButtonURL(page) != "https://health.example/signin" {
		t.Error("the button leads nowhere")
	}
}

// Outlook on Windows knows no max-width, and the cell around the card centres:
// the table for Outlook opens and closes, and the text is set to the left.
func TestTheCardHasAWidthEverywhere(t *testing.T) {
	page, err := HTML(Email{Heading: "Hello"})
	if err != nil {
		t.Fatal(err)
	}

	open, end := strings.Index(page, `<!--[if mso]><table`), strings.Index(page, `<!--[if mso]></td></tr></table><![endif]-->`)
	if open < 0 || end < open || strings.Count(page, "<!--[if mso]>") != 2 || strings.Count(page, "<![endif]-->") != 2 {
		t.Errorf("Outlook's table opens at %d and closes at %d", open, end)
	}

	if !strings.Contains(page, "max-width:560px;margin:0 auto;text-align:left;") {
		t.Error("the text of the card is not set to the left")
	}
}

func TestALetterAQuoteACodeAndACalmButton(t *testing.T) {
	page, err := HTML(Email{
		Heading: "Your message", Letter: true, Lead: []string{"Hi Ada,"}, Note: "One.\n\nTwo.", Calm: true,
		Button: Link{Label: "It was not me", URL: "https://health.example/keys"},
		Sections: []Section{
			{Title: "You wrote", Lines: []string{"One <b>", "two"}, Quote: true}, {Title: "Markdown", Lines: []string{"[![x](y)](z)"}, Code: true},
			{Title: "Most", Rows: []Row{{Lead: "OpenAI", Text: "Down."}}, Stack: true}, {Title: "Rest", Rows: []Row{{Lead: "Groq", Text: "1 incident"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"<title>Your message</title>", "One &lt;b&gt;<br>\ntwo</td>", "border-left:3px", "ui-monospace", "[![x](y)](z)</td>", `class="btn calm"`,
		">One.</p>", ">Two.</p>", "OpenAI</b><br>\nDown.", "Groq</b>&nbsp; 1 incident",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the email lacks %q", want)
		}
	}

	if strings.Contains(page, "<h1") || strings.Contains(page, "If the button does not open") {
		t.Error("a letter has a heading, or its link is written out")
	}

	if ButtonURL(page) != "https://health.example/keys" {
		t.Error("the calm button leads nowhere")
	}
}

func TestRepeats(t *testing.T) {
	page := Part(Email{Heading: "OpenAI is down", Preheader: "OpenAI is down.", Lead: []string{"OpenAI is down."}})
	if got := wording.Repeats("OpenAI is down", page); len(got) != 3 {
		t.Errorf("found %q", got)
	}

	if got := wording.Repeats("OpenAI: Major outage", Part(Email{Heading: "OpenAI is down", Preheader: "Since 11:40 UTC.", Lead: []string{"Requests fail."}})); len(got) != 0 {
		t.Errorf("found %q", got)
	}
}
