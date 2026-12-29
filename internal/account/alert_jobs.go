package account

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// What can be done to a team's alerts and channels, apart from the forms
// that ask for it. Each takes who does it (the session's user, team and
// plan) and plain values, checks them, does it and writes the audit row, so
// that a caller that is not a web page does the same thing in the same way.
//
// RemoveAlerts, RemoveChannel and Undo are for a signed-in person alone:
// removing is not offered to an API key.

// AlertPick is what to add alerts for.
type AlertPick struct {
	Services []string // slugs; one we do not know is left out
	Kind     string   // "" and store.RuleStatus are status alerts
	// MinSeverity is what to alert from. Anything else than a problem is any
	// problem.
	MinSeverity status.Status
	// Drift adds a drift alert too, for the services drift checks run on.
	Drift bool
	// Channels is where they go, nil for every channel.
	Channels []uint64
}

// AddAlerts adds an alert for each service picked, and says how many it
// added. A pick that would take the team past its plan's number of services
// is refused whole, before anything is added.
func (h *Handlers) AddAlerts(ctx context.Context, s *Session, p AlertPick) (int, error) {
	if h.d.Alerts == nil || h.d.Services == nil {
		return 0, errNoAlerts
	}

	var (
		ids  []uint32
		seen = map[uint32]bool{}
	)

	for _, slug := range p.Services {
		slug = strings.TrimSpace(slug)

		id, name, ok := h.d.Services(slug)
		if !ok {
			continue
		}

		if h.unwatched(slug) {
			return 0, httpx.BadRequest("We have no status source for " + name + " yet, so no alert can be sent for it. Nothing was added.")
		}

		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}

	if len(ids) == 0 {
		return 0, httpx.BadRequest("Pick a service to be alerted about.")
	}

	kind, sev := p.Kind, p.MinSeverity
	withDrift := false

	if kind == "" {
		kind = store.RuleStatus
		withDrift = p.Drift && LimitsFor(s.Plan).DriftAlerts
	}

	if sev < status.Degraded || sev > status.Major {
		sev = status.Degraded // any problem
	}

	n, err := h.addRules(ctx, s, ids, kind, sev, p.Channels)
	if err != nil || !withDrift {
		return n, err
	}

	return n, h.addDrift(ctx, s, ids, sev, p.Channels)
}

// EditAlert sets what one of the team's alerts alerts from, and where it
// goes: channels nil is every channel, those added later too.
func (h *Handlers) EditAlert(ctx context.Context, s *Session, id uint64, sev status.Status, channels []uint64) error {
	if h.d.Alerts == nil {
		return errNoAlerts
	}

	rules, err := h.d.Alerts.Rules(ctx, s.TeamID)
	if err != nil {
		return err
	}

	at := slices.IndexFunc(rules, func(r store.AlertRule) bool { return r.ID == id })
	if at < 0 {
		h.audit(ctx, s, ActAlertSeverity, targetAlert, id, "", errNoSuchAlert)

		return errNoSuchAlert
	}

	was := rules[at]

	if err := h.d.Alerts.SetRule(ctx, s.TeamID, id, sev, channels); err != nil {
		h.audit(ctx, s, ActAlertSeverity, targetAlert, id, "", err)

		return err
	}

	// A row for what changed, and none for what was already so.
	if was.MinSeverity != uint8(sev) {
		h.auditRules(ctx, s, ActAlertSeverity, []store.AlertRule{was}, Detail{To: sev.Label()})
	}

	if (was.Channels == nil) != (channels == nil) || !sameIDs(was.Channels, channels) {
		chans, _ := h.d.Alerts.Channels(ctx, s.TeamID)
		where, _ := sentTo(channels, chans)
		h.auditRules(ctx, s, ActAlertChannels, []store.AlertRule{was}, Detail{To: cut(where, auditNameMax)})
	}

	// An alert that now tells of more, or goes to more channels, is as good
	// as a new one for an incident that is open already.
	if uint8(sev) < was.MinSeverity || moreChannels(was.Channels, channels) {
		h.tellOngoing(ctx, s, []store.AlertRule{was})
	}

	return nil
}

// moreChannels reports whether an alert goes to a channel it did not go to
// before; nil is every channel.
func moreChannels(was, now []uint64) bool {
	if was == nil {
		return false
	}

	return now == nil || slices.ContainsFunc(now, func(id uint64) bool { return !slices.Contains(was, id) })
}

func sameIDs(a, b []uint64) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)

	return slices.Equal(a, b)
}

// RemoveAlerts removes those of ids that are the team's alerts, says how
// many they were, and returns what Undo takes it back by.
func (h *Handlers) RemoveAlerts(ctx context.Context, s *Session, ids []uint64) (n int, undo uint64, err error) {
	if h.d.Alerts == nil {
		return 0, 0, errNoAlerts
	}

	// Read before they are gone: the audit rows name what was removed.
	var gone []store.AlertRule

	rules, err := h.d.Alerts.Rules(ctx, s.TeamID)
	if err == nil {
		for _, r := range rules {
			if slices.Contains(ids, r.ID) {
				gone = append(gone, r)
			}
		}

		n, undo, err = h.d.Alerts.RemoveRules(ctx, s.TeamID, ids)
	}

	if err == nil && n == 0 {
		err = errNoSuchAlert
	}

	if err != nil {
		id := uint64(0)
		if len(ids) == 1 {
			id = ids[0]
		}

		h.audit(ctx, s, ActAlertDelete, targetAlert, id, "", err)

		return 0, 0, err
	}

	h.auditRules(ctx, s, ActAlertDelete, gone, Detail{})

	return n, undo, nil
}

// NewChannel is a channel to add. An email channel takes no address: it goes
// to the person's own alert address, since any other would let anyone aim
// alert mail at a stranger.
type NewChannel struct {
	Kind, Name, URL, Secret string
}

// AddChannel adds a channel. secret is the signing secret of a webhook that
// came with none: it is made here, returned once and never shown again.
func (h *Handlers) AddChannel(ctx context.Context, s *Session, c NewChannel) (secret string, err error) {
	// One address, one channel, however many add it at once.
	defer h.addingPlace(s.TeamID)()

	return h.addChannel(ctx, s, c)
}

// addChannel is AddChannel for a caller that holds the team's lock.
func (h *Handlers) addChannel(ctx context.Context, s *Session, c NewChannel) (secret string, err error) {
	if h.d.Alerts == nil {
		return "", errNoAlerts
	}

	had := h.channelIDs(ctx, s)

	secret, err = h.d.Alerts.AddChannel(ctx, ChannelInput{
		TeamID: s.TeamID, Plan: s.Plan, Kind: c.Kind, Name: c.Name, Email: s.AlertAddress(),
		URL: strings.TrimSpace(c.URL), Secret: strings.TrimSpace(c.Secret),
	})

	// The row names the channel as the dashboard does: its kind and masked
	// target, never the URL or the secret that were given.
	id, hint := uint64(0), ""
	if err == nil {
		id, hint = h.newChannel(ctx, s, had)
	}

	h.audit(ctx, s, ActChannelAdd, targetChannel, id, hint, err)

	return secret, err
}

// RenameChannel names one of the team's channels; "" takes the name away.
func (h *Handlers) RenameChannel(ctx context.Context, s *Session, id uint64, name string) error {
	if h.d.Alerts == nil {
		return errNoAlerts
	}

	hint := h.channelName(ctx, s, id)
	err := h.d.Alerts.RenameChannel(ctx, s.TeamID, id, name)

	h.audit(ctx, s, ActChannelRename, targetChannel, id, hint, err)

	return err
}

// RemoveChannel removes one of the team's channels and returns what Undo
// takes it back by.
func (h *Handlers) RemoveChannel(ctx context.Context, s *Session, id uint64) (undo uint64, err error) {
	if h.d.Alerts == nil {
		return 0, errNoAlerts
	}

	hint := h.channelName(ctx, s, id)
	undo, err = h.d.Alerts.RemoveChannel(ctx, s.TeamID, id)

	h.audit(ctx, s, ActChannelDelete, targetChannel, id, hint, err)

	return undo, err
}

// Undo puts back what a removal took, and returns it. It works once, for
// UndoFor.
func (h *Handlers) Undo(ctx context.Context, s *Session, undo uint64) (store.Removed, error) {
	if h.d.Alerts == nil {
		return store.Removed{}, errNoAlerts
	}

	r, err := h.d.Alerts.Undo(ctx, s.TeamID, s.Plan, undo)

	switch {
	case err != nil && r.Channel != nil:
		h.audit(ctx, s, ActChannelRestore, targetChannel, r.Channel.ID, channelHint(*r.Channel), err)
	case err != nil:
		h.audit(ctx, s, ActAlertRestore, targetAlert, 0, "", err)
	case r.Channel != nil:
		h.audit(ctx, s, ActChannelRestore, targetChannel, r.Channel.ID, channelHint(*r.Channel), nil)
		h.tellOngoing(ctx, s, h.rulesReaching(ctx, s, r.Channel.ID))
	default:
		h.auditRules(ctx, s, ActAlertRestore, r.Rules, Detail{})
		h.tellOngoing(ctx, s, r.Rules)
	}

	return r, err
}

// rulesReaching lists the team's alerts that go to a channel: those for
// every channel, and those it was chosen for. When a channel comes back, a
// service that has an open incident is told of there too; a channel that was
// told of the incident before is left out, as for an alert put back.
func (h *Handlers) rulesReaching(ctx context.Context, s *Session, channel uint64) []store.AlertRule {
	rules, err := h.d.Alerts.Rules(ctx, s.TeamID)
	if err != nil {
		h.d.Logger.Errorf("account: alerts of team %d after a channel was put back: %v", s.TeamID, err)

		return nil
	}

	return slices.DeleteFunc(rules, func(r store.AlertRule) bool { return r.Channels != nil && !slices.Contains(r.Channels, channel) })
}

// TestChannel sends one test alert to one of the team's channels, now. An
// error says why the endpoint did not take it, in words for the page.
func (h *Handlers) TestChannel(ctx context.Context, s *Session, id uint64) error {
	if h.d.Alerts == nil || h.channelTest == nil {
		return errNoAlerts
	}

	return notTaken("The test did not go through: ", h.channelTest(ctx, s.TeamID, id, s.Plan))
}

// notTaken words the error of a send. One already written for a visitor is
// left as it is; any other is why the endpoint did not take it.
func notTaken(what string, err error) error {
	var (
		worded  httpx.Error
		refusal Refusal
	)

	if err == nil || errors.As(err, &worded) || errors.As(err, &refusal) {
		return err
	}

	return httpx.BadRequest(what + strings.TrimSuffix(err.Error(), ".") + ".")
}

// SentPage is how many sent alerts one page of the history holds.
const SentPage = 25

// SentAlerts lists what was sent for the team, newest first: those before
// the alert before, 0 for the newest. more says that older ones follow.
func (h *Handlers) SentAlerts(ctx context.Context, s *Session, f store.SentFilter, before uint64) (list []store.SentAlert, more bool, err error) {
	if h.d.Alerts == nil {
		return nil, false, errNoAlerts
	}

	return h.d.Alerts.Sent(ctx, s.TeamID, f, before, SentPage)
}

var (
	errRetrySoon = httpx.TooMany("You sent this alert again less than a minute ago. Wait a minute, then try again.")
	errRetryMany = httpx.TooMany("You can send 10 alerts again in an hour. Try again later.")
)

// RetryAlert sends one of the team's alerts that did not arrive again, to
// the same channel: one alert once a minute, and 10 an hour for a team. daily is true when the plan's email waits for the daily
// email and the alert was put in it.
func (h *Handlers) RetryAlert(ctx context.Context, s *Session, id uint64) (daily bool, err error) {
	if h.d.Alerts == nil || h.alertRetry == nil {
		return false, errNoAlerts
	}

	switch team := strconv.FormatUint(s.TeamID, 10); {
	case !h.retryOne.Allow(team + "/" + strconv.FormatUint(id, 10)):
		return false, errRetrySoon
	case !h.retryTeam.Allow(team):
		return false, errRetryMany
	}

	daily, err = h.alertRetry(ctx, s.TeamID, id)
	err = notTaken("It still did not go through: ", err)

	h.audit(ctx, s, ActAlertRetry, targetSent, id, "", err)

	return daily, err
}

// sentTo says where an alert goes: "Every channel", or the channels chosen
// for it that the team still has and that go to nobody who left it. nowhere
// is true when none of them is left.
func sentTo(ids []uint64, chans []store.AlertChannel) (words string, nowhere bool) {
	if ids == nil {
		return "Every channel", false
	}

	var names []string

	for _, c := range reached(chans) {
		if slices.Contains(ids, c.ID) {
			names = append(names, ChannelName(c))
		}
	}

	if len(names) == 0 {
		return "Nowhere", true
	}

	return strings.Join(names, ", "), false
}
