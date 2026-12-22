package official

import (
	"slices"
	"strings"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// The words each format uses for its lowest mark of an incident, and for the
// marks above it, in lower case. A word on neither list is no mark: rhealth
// pages have no such field at all.
var (
	minorWords  = []string{"minor", "degraded_performance", "degradedperformance", "minoroutage", "service_information", "degraded", "degraded performance", "info", "1"}
	higherWords = []string{"major", "critical", "partial_outage", "full_outage", "major_outage", "partialoutage", "majoroutage",
		"service_disruption", "service_outage", "downtime", "disruption", "partial outage", "partial", "outage", "major outage", "2", "3"}
)

// markOf is the vendor's mark that one word gives, "" for none.
func markOf(word string) string {
	switch word = strings.ToLower(word); {
	case slices.Contains(minorWords, word):
		return probe.ImpactMinor
	case slices.Contains(higherWords, word):
		return probe.ImpactHigher
	}

	return ""
}

// marks is the mark of several open incidents: higher when one is, minor only
// when every one is.
func marks(words []string) string {
	out := ""

	for i, w := range words {
		switch m := markOf(w); {
		case m == probe.ImpactHigher:
			return m
		case i == 0:
			out = m
		case m != out:
			out = ""
		}
	}

	return out
}
