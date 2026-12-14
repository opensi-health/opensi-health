package official

import (
	"strings"
	"unicode"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// modelOf is the model an incident title is about, on a page that files an
// incident per model: the words after its last " for " or " on ", as in
// "Service Degradation for DeepSeek V4.1 Flash 1017 Flex". It is "" when the
// title names no one model. A model's name carries a version number, so words
// with no digit are not one ("the dashboard"), and words that speak of models
// ("multiple models") are more than one.
func modelOf(title string) string {
	title = strings.TrimSpace(title)
	lower := strings.ToLower(title)

	at, sep := -1, ""

	for _, s := range []string{" for ", " on "} {
		if i := strings.LastIndex(lower, s); i > at {
			at, sep = i, s
		}
	}

	if at < 0 {
		return ""
	}

	name := strings.TrimRight(strings.TrimSpace(title[at+len(sep):]), ".")
	if l := strings.ToLower(name); strings.HasPrefix(l, "the ") {
		name = strings.TrimSpace(name[len("the "):])
	}

	if name == "" || !strings.ContainsFunc(name, unicode.IsDigit) || strings.Contains(strings.ToLower(name), "model") {
		return ""
	}

	return name
}

// capPerModel applies the per-model rule to a reading of a format that gives
// only its latest incident (a feed, Instatus): a page that files an incident
// per model says nothing more than degraded service while that incident is
// about one model.
func capPerModel(state *probe.OfficialState) {
	model := modelOf(state.IncidentTitle)
	if model == "" || state.State == probe.OfficialMaintenance {
		return
	}

	state.IncidentModel = model
	state.State = atMost(state.State, probe.OfficialDegraded)
}
