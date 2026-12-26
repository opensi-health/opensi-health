package account

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/status"
)

// alertFrom says which problems an alert is for, from the least severe one it
// tells of.
func alertFrom(s status.Status) string {
	switch s {
	case status.Partial:
		return "Partial outage or worse"
	case status.Major:
		return "Major outage only"
	}

	return "Any problem"
}

// severities are the choices of "Alert me about", on marking the one in use.
func severities(on status.Status) []option {
	out := make([]option, 0, 3)
	for _, s := range []status.Status{status.Degraded, status.Partial, status.Major} {
		out = append(out, option{Value: s.Slug(), Label: alertFrom(s), On: s == on})
	}

	return out
}

// nowNames is how many services the overview's first line names.
const nowNames = 3

// watched is what the overview's first line says of the services a team
// watches: the worst of them, the ones with a problem by name, and how many
// have no reading.
type watched struct {
	Worst  status.Status
	Names  string
	Unread int
}

// watchNow reads the alerts, worst first, each service once.
func watchNow(alerts []alertView) watched {
	var (
		w     watched
		names []string
	)

	seen := map[string]bool{}

	for _, a := range alerts {
		if seen[a.Service] {
			continue
		}

		seen[a.Service] = true

		switch {
		case a.Status != nil && a.Status.Bad():
			w.Worst = max(w.Worst, *a.Status)
			names = append(names, a.Service)
		case a.Status == nil, *a.Status == status.NoData:
			w.Unread++
		}
	}

	w.Names = fewOf(names)

	return w
}

// fewOf writes the first few names, and how many more there are.
func fewOf(names []string) string {
	if more := len(names) - nowNames; more > 0 {
		names = append(slices.Clone(names[:nowNames]), strconv.Itoa(more)+" more")
	}

	if n := len(names); n > 1 {
		names = append(slices.Clone(names[:n-2]), names[n-2]+" and "+names[n-1])
	}

	return strings.Join(names, ", ")
}

// ownNow is what the overview says of the websites and endpoints a team
// added under My services.
type ownNow struct {
	Count int
	Down  int
	Names string // of those that do not answer
}

func ownNowOf(list []myservices.View) *ownNow {
	o := &ownNow{Count: len(list)}

	var names []string

	for _, v := range list {
		if v.Shown() == "down" {
			names = append(names, v.Name)
		}
	}

	o.Down, o.Names = len(names), fewOf(names)

	return o
}

// ownOverview adds that to the overview, where teams can add services of
// their own.
func (h *Handlers) ownOverview(ctx context.Context, s *Session, sec appPage, data map[string]any, note func(error)) {
	if h.d.My == nil || sec.Key != "overview" {
		return
	}

	list, err := h.d.My.List(ctx, s.TeamID, string(s.Plan))
	note(err)

	data["Own"] = ownNowOf(list)
}

// failing are the checks of the team's own calls whose last call failed.
func failing(probes []probeView) []probeView {
	return slices.DeleteFunc(slices.Clone(probes), func(p probeView) bool { return p.Pill != "pill-major" })
}
