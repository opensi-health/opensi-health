package notify

import (
	"strings"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// say fills the sentences of an incident alert. An incident our checks
// measured is said in the service's name. One read from the provider's page
// is said as what that page does, followed by the status we show it as: our
// status words are never the provider's (I108).
func (v *view) say(inc *incident.Incident, reopened bool) {
	if !inc.FromOfficial() {
		has, now := clauses(inc.Current)
		v.Head, v.NowHead = v.Name+" "+has, v.Name+" "+now
		v.Changed = "The incident on " + v.Name + " changed: it " + now + "."
		v.Gone, v.GoneHead = v.Name+" has recovered.", v.Name+" has recovered"

		return
	}

	page := v.Name + "’s status page"
	if inc.Detail.PageOwner != "" {
		page = inc.Detail.PageOwner + "’s status page"
	}

	// The incident's own sentence, without the stop the alert adds.
	shown := strings.TrimSuffix(inc.ShownLine(), ".")

	v.Head = page + " reports a problem. " + shown
	if !inc.Current.Bad() {
		v.Head = page + " reports no problem"
		if inc.Current != status.Operational {
			v.Head = "We could not read " + page
		}
	}

	if reopened && inc.Current.Bad() {
		v.Head = page + " lists the incident as open again. " + shown
	}

	v.NowHead, v.Changed = v.Head, v.Head+"."

	// The page may hold several open at once: say which one ended.
	which := "the incident"
	if t := incident.OneLine(inc.Detail.OfficialTitle); t != "" {
		which += " “" + t + "”"
	}

	v.Gone = page + " says " + which + " is resolved."
	if inc.Detail.DurationSource == "read" {
		v.Gone = page + " no longer lists " + which + " as open."
	}

	v.GoneHead = strings.TrimSuffix(v.Gone, ".")

	// Another problem of the service is still there.
	if !v.StillBad {
		return
	}

	switch inc.Detail.StillBy {
	case incident.StillListed:
		v.Still = page + " still lists another open incident."
		v.Gone += " It still lists another open incident."
	case incident.StillCalls:
		v.Still = "Our own calls to " + v.Name + " still show a problem."
		v.Gone += " " + v.Still
	default:
		v.Still = page + " still reports a problem."
		v.Gone += " It still reports a problem."
	}
}
