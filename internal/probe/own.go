package probe

import "strings"

// Our words for a page that says how it is by a code alone, and names no
// incident. They are a description of its state, never a title it gave.
const (
	OwnDegraded = "Degraded performance"
	OwnPartial  = "Partial outage"
	OwnMajor    = "Major outage"
)

// OwnWords reports whether a stored title is one of our words for a page that
// named no incident: they are stored where a title would be.
func OwnWords(title string) bool {
	title = strings.TrimSpace(title)

	return strings.EqualFold(title, OwnDegraded) || strings.EqualFold(title, OwnPartial) || strings.EqualFold(title, OwnMajor)
}
