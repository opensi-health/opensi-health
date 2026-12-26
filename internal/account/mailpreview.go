package account

import "regexp"

var hrefs = regexp.MustCompile(` href="[^"]*"`)

// Page is the email's HTML part for the page that shows an operator an email
// before it goes: the same document, with links that lead nowhere. The page
// puts it into a frame that runs no script.
// It is a string: a template then writes every tag into the frame's srcdoc,
// where of template.HTML it keeps the words alone.
func (m Message) Page() string { return hrefs.ReplaceAllString(m.HTML, "") }
