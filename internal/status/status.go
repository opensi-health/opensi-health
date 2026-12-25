// Package status is the vocabulary every other package shares: the five
// states a service can be in, in order of severity.
package status

import "strings"

// Status of a monitor or a service. Higher is worse, so two statuses can be
// compared directly.
type Status uint8

const (
	NoData Status = iota
	Operational
	Degraded
	Partial
	Major
)

var labels = [...]string{"No data", "Operational", "Degraded", "Partial outage", "Major outage"}
var slugs = [...]string{"no-data", "operational", "degraded", "partial-outage", "major-outage"}

// Label is the text shown beside the colour. A status is never shown as
// colour alone.
func (s Status) Label() string {
	if int(s) < len(labels) {
		return labels[s]
	}

	return labels[NoData]
}

// Shown finishes "we show it as …": "degraded", "a partial outage".
func (s Status) Shown() string {
	switch s {
	case Partial:
		return "a partial outage"
	case Major:
		return "a major outage"
	}

	return strings.ToLower(s.Label())
}

// Slug is the machine name used in the API, badges and CSS classes.
func (s Status) Slug() string {
	if int(s) < len(slugs) {
		return slugs[s]
	}

	return slugs[NoData]
}

func (s Status) String() string { return s.Slug() }

// Bad reports whether the status counts towards opening an incident.
func (s Status) Bad() bool { return s >= Degraded }

// Parse reads a slug; unknown input is NoData.
func Parse(v string) Status {
	for i, s := range slugs {
		if s == v {
			return Status(i)
		}
	}

	return NoData
}

// Worst returns the more severe of two statuses.
func Worst(a, b Status) Status {
	if b > a {
		return b
	}

	return a
}
