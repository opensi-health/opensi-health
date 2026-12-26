package probe

import (
	"regexp"
	"strings"
)

// Our words for a page that shows a problem and names no incident. They are a
// description of its state, never a title it gave.
const (
	OwnDegraded = "Degraded performance"
	OwnPartial  = "Partial outage"
	OwnMajor    = "Major outage"
	OwnIssues   = "Experiencing issues"
)

// ownPart is our description of a page read by its components, as in
// "API: partial outage". The words after the name are in our own lower case.
var ownPart = regexp.MustCompile(`^.+: (degraded|partial outage|major outage)$`)

// OwnWords reports whether a stored title is one of our words for a page that
// named no incident: they were once stored where a title would be.
func OwnWords(title string) bool {
	switch title = strings.TrimSpace(title); title {
	case OwnDegraded, OwnPartial, OwnMajor, OwnIssues:
		return true
	}

	return ownPart.MatchString(title)
}

// PartsMax is how many of the parts a page names are kept.
const PartsMax = 60
