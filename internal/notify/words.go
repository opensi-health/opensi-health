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
	if inc.ServerCheck() {
		v.sayServer(inc)

		return
	}

	if !inc.FromOfficial() {
		// One model of several is all that failed: it is named (I167).
		if m := inc.Detail.Lone; m != "" {
			v.Name += "’s " + m
		}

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

	// The incident's own sentence, without the stop the alert adds. The
	// summary under it ends with the same one: it is said once.
	shown := ""
	if !strings.Contains(v.Summary, inc.ShownLine()) {
		shown = ". " + strings.TrimSuffix(inc.ShownLine(), ".")
	}

	v.Head = page + " reports a problem" + shown
	if !inc.Current.Bad() {
		v.Head = page + " reports no problem"
		if inc.Current != status.Operational {
			v.Head = "We could not read " + page
		}
	}

	if reopened && inc.Current.Bad() {
		v.Head = page + " lists the incident as open again" + shown
	}

	v.NowHead, v.Changed = v.Head, v.Head+"."

	// The page may hold several open at once: say which one ended.
	which := "the incident"
	if t := incident.OneLine(inc.Detail.OfficialTitle); t != "" {
		which += " “" + t + "”"
	}

	v.Gone = page + " says " + which + " is resolved."
	if inc.EndIsOurs() {
		v.Gone = page + " no longer lists " + which + " as open."

		// It never listed one: it had a headline, or a part in trouble.
		if !inc.Listed() && (!v.StillBad || inc.Detail.StillBy == incident.StillCalls) {
			v.Gone = page + " reports no problem any more."
			// Our calls still fail, and the page may not have been read since.
			if inc.Detail.StillBy == incident.StillCalls {
				v.Gone = page + " reported no problem."
			}
		}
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
		v.Still = "Our own checks of " + v.Name + " still show a problem."
		if m := inc.Detail.StillModel; m != "" {
			v.Still = "Our calls to " + m + " still show a problem."
		}

		v.Gone += " " + v.Still
	default:
		v.Still = page + " still reports a problem."
		v.Gone += " It still reports a problem."
	}
}

// sayServer is say for an incident that only our checks of the API server
// found: whose checks, and what they check.
func (v *view) sayServer(inc *incident.Incident) {
	ours, back := "Our checks of "+v.Name, v.Name+"’s API server answers our checks again"

	what := map[status.Status]string{
		status.Degraded: "degraded service", status.Partial: "a partial outage", status.Major: "a major outage",
	}[inc.Current]

	v.Head, v.NowHead = ours+" show "+what+": its API server does not answer them", ours+" now show "+what
	v.Changed = "The incident on " + v.Name + " changed: our checks now show " + what + "."

	if what == "" {
		v.Head, v.NowHead, v.Changed = back, back, back+"."
	}

	v.Gone, v.GoneHead = back+".", back
}
