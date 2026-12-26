// Package mailtpl renders the HTML part of every email the site sends: the
// sign-in link, team invites, waitlist and weekly-email mail, and the alerts
// and digests. One layout serves them all, so every email reads the same way:
// the OpenSI Health mark, a white card with a heading and a few short lines,
// one button, and a muted
// footer that says why the reader got the email and how to stop it.
//
// The layout is tables with inline styles, which is what Gmail, Outlook and
// Apple Mail all render alike. A dark-mode block in the head recolours it for
// clients that read prefers-color-scheme. html/template escapes every value.
//
// The package imports nothing of the site's, so account and notify can both
// use it.
package mailtpl

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"
	"strings"
)

// Site is the footer's link home.
const Site = "https://opensi.health"

// Chip is a coloured label, such as an incident's status.
type Chip struct {
	Label string
	// Slug picks the colour: operational, degraded, partial-outage,
	// major-outage, or anything else for a neutral grey.
	Slug string
}

// Fact is one row of a key and value table under the heading.
type Fact struct {
	Key, Value string
	// URL, when set, makes Value a link.
	URL string
}

// Item is one row of a list, such as an alert in the daily digest.
type Item struct {
	When, Title, URL string
	Chip             Chip
}

// Link is a label and where it goes.
type Link struct {
	Label, URL string
}

// Section is a small heading over lines of its own, as the weekly email has.
type Section struct {
	Title string
	Lines []string
	Rows  []Row
	// Quote shows the lines as what somebody wrote, and Code as something to
	// copy.
	Quote, Code bool
	// Stack puts the text of each row on a line under its name.
	Stack bool
}

// Row is a line that opens with a name in bold, which can be a link.
type Row struct {
	Lead, Text, URL string
}

// Pass is a dark panel, like a card you are handed: what it is, until when,
// and whose it is.
type Pass struct {
	Title, Text, Small string
}

// Email is what one email says. Only Heading is required.
type Email struct {
	// Preheader is the line inbox lists show after the subject.
	Preheader string
	Chip      Chip
	Heading   string
	// Letter leaves the heading out of the card, for what a person wrote: it
	// opens with their first line.
	Letter bool
	Lead   []string
	// Pass is what the reader is given, large, above the button.
	Pass     Pass
	Facts    []Fact
	Items    []Item
	Sections []Section
	// Button is the one action.
	Button Link
	// Calm makes it an outline: most readers have nothing to do.
	Calm bool
	// WriteLink also writes the button's link out, small, at the end. It is
	// for a link that is in no other place, such as one to sign in with, and
	// for a reader whose mail program does not open the button.
	WriteLink bool
	// Points are what to do first, each a name in bold over a line, under
	// the button. PointsTitle is the small heading above them.
	PointsTitle string
	Points      []Row
	// Code is a code to type, large, under the button, with what it is for.
	Code Fact
	// Secondary is a quieter link under the button, such as the provider's page.
	Secondary Link
	// Note is a line or two, with an empty line between them, on expiry, or what to do if it was not asked for.
	Note string
	// Sign is who writes, a line each, at the end of the card.
	Sign []string
	// Why says in the footer why the reader got the email.
	Why string
	// Manage is a footer link to the settings that sent it.
	Manage Link
	// Unsubscribe is a footer link that stops this kind of email.
	Unsubscribe string
}

//go:embed layout.html
var layout string

type chipStyle struct{ Class, BG, FG string }

// chips are the status colours of the site's own status pills.
var chips = map[string]chipStyle{
	"operational":    {"c-operational", "#E3EFEA", "#1E4A40"},
	"degraded":       {"c-degraded", "#F6EAD2", "#7A4F0A"},
	"partial-outage": {"c-partial-outage", "#F8E0CD", "#8A3D0A"},
	"major-outage":   {"c-major-outage", "#F5DADA", "#7F2323"},
}

// neutral is the grey of any other chip. The dark-mode colours of all five
// are in layout.html.
var neutral = chipStyle{"c-none", "#EEF3F1", "#4D5F5C"}

func style(slug string) chipStyle {
	if s, ok := chips[slug]; ok {
		return s
	}

	return neutral
}

var page = template.Must(template.New("layout").Funcs(template.FuncMap{
	"chip": style,
	// css lets a chip's colour, which is one of the fixed values above, into
	// a style attribute.
	"css": func(s string) template.CSS { return template.CSS(s) },
	// outlook opens and closes a table that only Outlook on Windows reads: it
	// knows no max-width. The template engine drops comments of its own.
	"outlook": func(open bool) template.HTML {
		if open {
			return `<!--[if mso]><table role="presentation" align="center" width="560" cellpadding="0" cellspacing="0" border="0"><tr><td align="left"><![endif]-->`
		}

		return `<!--[if mso]></td></tr></table><![endif]-->`
	},
	// paras splits a note into its paragraphs.
	"paras": func(s string) []string {
		return strings.FieldsFunc(strings.ReplaceAll(s, "\n\n", "\x00"), func(r rune) bool { return r == 0 })
	},
	// lines keeps the line ends that a person typed inside a paragraph.
	"lines": func(s string) []string { return strings.Split(s, "\n") },
}).Parse(layout))

// HTML is the email as a whole HTML document.
func HTML(e Email) (string, error) {
	if strings.TrimSpace(e.Heading) == "" {
		return "", fmt.Errorf("mailtpl: an email needs a heading")
	}

	var b bytes.Buffer
	if err := page.Execute(&b, e); err != nil {
		return "", fmt.Errorf("mailtpl: %w", err)
	}

	return b.String(), nil
}

// Part is HTML for a caller that cannot act on an error: if rendering fails,
// it returns "" and the email goes out as text alone.
func Part(e Email) string {
	s, err := HTML(e)
	if err != nil {
		return ""
	}

	return s
}
