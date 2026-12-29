package notify

import (
	"context"
	"strconv"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Ongoing is the alert a team gets when it sets up, puts back or widens an
// alert for a service that already has an open incident: without it, nothing
// would be sent until the incident changed. The incident package never emits it.
const Ongoing incident.EventKind = "ongoing"

// ongoingKey is what makes that alert go out once: once more in each period of
// an incident that its provider opened again.
func ongoingKey(channelID, incidentID uint64, period ...string) string {
	return DedupeKey(0, channelID, incidentID, string(Ongoing), period...)
}

// HandleOngoing tells one team about an incident that was already open when
// the team added, put back or changed an alert for its service. It goes to
// the channels of the team's matching status alert that were not told of the
// incident yet, once per incident and channel, however often the alert is
// removed, added again or changed. It returns when every delivery has been
// tried.
func (d *Dispatcher) HandleOngoing(ctx context.Context, teamID uint64, inc incident.Incident) {
	d.QueueOngoing(teamID, inc)(ctx)
}

// QueueOngoing is to HandleOngoing what QueueIncident is to HandleIncident.
func (d *Dispatcher) QueueOngoing(teamID uint64, inc incident.Incident) func(context.Context) {
	// A recovering incident has no problem right now, and one of another
	// product on the provider's page is not this service. A long-running
	// regional event sends no alert.
	if !inc.Open() || inc.Current < status.Degraded || inc.Detail.Sample || inc.Detail.Other != "" || inc.Detail.LongRunning {
		return func(context.Context) {}
	}

	// A guest hears this before whatever comes next about the service.
	turn := d.events.take(uint64(inc.ServiceID))
	d.busy.Add(1)

	return func(ctx context.Context) {
		defer d.busy.Add(-1)

		d.handleOngoing(ctx, teamID, inc, turn)
	}
}

func (d *Dispatcher) handleOngoing(ctx context.Context, teamID uint64, inc incident.Incident, turn *turn) {
	defer turn.done()

	// Only this team's rules: the other teams' were told when the
	// incident opened.
	mine, err := d.repo.TeamMatchingRules(ctx, teamID, inc.ServiceID, store.RuleStatus, uint8(inc.Current))
	if err != nil {
		d.o.Logger.Errorf("notify: matching rules for service %d: %v", inc.ServiceID, err)

		return
	}

	if len(mine) == 0 {
		return
	}

	msg, err := incidentMessage(incident.Event{Kind: Ongoing, At: d.o.Now(), Incident: inc},
		d.o.IncidentURL(&inc), d.o.BaseURL, d.o.Now())
	if err != nil {
		d.o.Logger.Errorf("notify: incident %d: %v", inc.ID, err)

		return
	}

	// What came before about the incident is claimed by now.
	turn.wait()

	// Without this list a channel could be told a second time, so when it
	// cannot be read nothing is sent.
	told, err := d.repo.ToldOfIncident(ctx, teamID, inc.ID, d.started)
	if err != nil {
		d.o.Logger.Errorf("notify: who was told of incident %d: %v", inc.ID, err)

		return
	}

	// Where not all can be read, those that can are told; jobs logs it.
	jobs, _ := d.jobs(ctx, inc.ServiceID, mine, func(account.Plan) bool { return true }, 0)

	// One channel gets one such alert per incident, whichever rule led to it.
	seen := map[uint64]bool{}
	for _, id := range told {
		seen[id] = true
	}

	once := jobs[:0]

	for _, j := range jobs {
		if !seen[j.channel.ID] {
			seen[j.channel.ID] = true
			once = append(once, j)
		}
	}

	// One its provider opened again is told of again, as in HandleIncident.
	var period []string
	if n := len(inc.Detail.Periods); n > 0 {
		period = []string{"period " + strconv.Itoa(n+1)}
	}

	d.run(ctx, once, msg, inc.ID, string(Ongoing), func(j job) string {
		return ongoingKey(j.channel.ID, inc.ID, period...)
	}, turn, nil, nil)
}
