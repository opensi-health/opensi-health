package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// MaxChannelsPerTeam bounds the channels of one team. It is a safety limit,
// not a plan feature.
const MaxChannelsPerTeam = 20

// minSecret is the shortest signing secret a customer may choose.
const minSecret = 16

// ManageRepo is the storage rule and channel management needs. *store.Store
// implements it. Every method takes the team ID and filters on it.
type ManageRepo interface {
	AlertRules(ctx context.Context, teamID uint64) ([]store.AlertRule, error)
	CreateAlertRules(ctx context.Context, rules []store.AlertRule, limit int, now time.Time) ([]store.AlertRule, error)
	DeleteAlertRules(ctx context.Context, teamID uint64, ids []uint64) (int, error)
	SetAlertRulesSeverity(ctx context.Context, teamID uint64, ids []uint64, sev uint8) (int, error)
	AlertChannels(ctx context.Context, teamID uint64) ([]store.AlertChannel, error)
	SealedChannels(ctx context.Context, teamID uint64) ([]store.AlertChannel, error)
	PauseAlertRules(ctx context.Context, teamID uint64, ids []uint64, paused bool, limit int) error
	PauseAlertChannel(ctx context.Context, teamID, id uint64, paused bool) error
	CreateAlertChannel(ctx context.Context, c store.AlertChannel, now time.Time) (uint64, error)
	SetAlertRule(ctx context.Context, teamID, id uint64, sev uint8, channels []uint64) (bool, error)
	RenameAlertChannel(ctx context.Context, teamID, id uint64, name string) (bool, error)
	RemoveAlertRules(ctx context.Context, teamID uint64, ids []uint64, now time.Time) (n int, undo uint64, err error)
	RemoveAlertChannel(ctx context.Context, teamID, id uint64, now time.Time) (undo uint64, err error)
	RemovedItem(ctx context.Context, teamID, id uint64, since time.Time) (store.Removed, bool, error)
	RestoreAlertRules(ctx context.Context, teamID, id uint64, since time.Time, limit int) ([]store.AlertRule, bool, error)
	RestoreAlertChannel(ctx context.Context, teamID, id uint64, since time.Time) (bool, error)
	SentAlerts(ctx context.Context, teamID uint64, f store.SentFilter, before uint64, limit int) ([]store.SentAlert, bool, error)
}

var _ ManageRepo = (*store.Store)(nil)

// Manager is the rule and channel management behind the dashboard. It
// implements account.Alerts.
type Manager struct {
	repo   ManageRepo
	cipher *account.Cipher
	now    func() time.Time
	// Resolver checks webhook hosts at save time; nil is the system's.
	Resolver account.Resolver
}

var _ account.Alerts = (*Manager)(nil)

// NewManager builds the manager. A nil cipher means Slack and webhook
// channels cannot be added.
func NewManager(repo ManageRepo, cipher *account.Cipher, now func() time.Time) *Manager {
	if now == nil {
		now = time.Now
	}

	return &Manager{repo: repo, cipher: cipher, now: now}
}

// Rules lists a team's rules.
func (m *Manager) Rules(ctx context.Context, teamID uint64) ([]store.AlertRule, error) {
	return m.repo.AlertRules(ctx, teamID)
}

// AddRule adds an alert rule, within the plan's allowance.
func (m *Manager) AddRule(ctx context.Context, in account.RuleInput) error {
	added, err := m.AddRules(ctx, []account.RuleInput{in})
	if err != nil {
		return err
	}

	if len(added) == 0 {
		return httpx.BadRequest("You already have that alert.")
	}

	return nil
}

// AddRules adds the alerts of one team, kind, severity and channels, as the
// first of in gives them, in one write. It returns those it added: a service
// that has the alert is left as it is. A pick past the plan's allowance is
// refused whole.
func (m *Manager) AddRules(ctx context.Context, in []account.RuleInput) ([]store.AlertRule, error) {
	if len(in) == 0 {
		return nil, nil
	}

	kind, sev, plan := in[0].Kind, in[0].MinSeverity, in[0].Plan

	switch kind {
	case "":
		kind = store.RuleStatus
	case store.RuleStatus:
	case store.RuleDrift:
		if err := account.CanUseDriftAlerts(plan); err != nil {
			return nil, err
		}
	default:
		return nil, httpx.BadRequest("Unknown alert kind.")
	}

	// Operational and No data are not things to be alerted about.
	if sev < status.Degraded || sev > status.Major {
		sev = status.Degraded
	}

	channels, err := m.chosen(ctx, in[0].TeamID, in[0].Channels)
	if err != nil {
		return nil, err
	}

	rules := make([]store.AlertRule, len(in))
	for i, r := range in {
		rules[i] = store.AlertRule{
			TeamID: in[0].TeamID, UserID: in[0].UserID, ServiceID: r.ServiceID, Kind: kind, MinSeverity: uint8(sev), Channels: channels,
		}
	}

	// The store counts and inserts under a lock on the team, so two requests
	// at once cannot pass the limit between them.
	added, err := m.repo.CreateAlertRules(ctx, rules, account.LimitsFor(plan).MaxAlertServices, m.now())

	var over *store.AlertLimitError
	if errors.As(err, &over) {
		if len(rules) == 1 {
			return nil, account.CanAddAlert(plan, over.Covered)
		}

		return nil, account.CanAddAlerts(plan, over.Covered, over.Adding)
	}

	return added, err
}

// DeleteRules removes those of ids that are the team's rules.
func (m *Manager) DeleteRules(ctx context.Context, teamID uint64, ids []uint64) (int, error) {
	return m.repo.DeleteAlertRules(ctx, teamID, ids)
}

// SetRuleSeverity changes what those of ids that are the team's rules alert
// from, and says how many they are.
func (m *Manager) SetRuleSeverity(ctx context.Context, teamID uint64, ids []uint64, sev status.Status) (int, error) {
	if sev < status.Degraded || sev > status.Major {
		return 0, httpx.BadRequest("Choose what to be alerted about.")
	}

	return m.repo.SetAlertRulesSeverity(ctx, teamID, ids, uint8(sev))
}

// chosen checks the channels picked for an alert: nil is every channel, and
// otherwise at least one, each the team's.
func (m *Manager) chosen(ctx context.Context, teamID uint64, ids []uint64) ([]uint64, error) {
	if ids == nil {
		return nil, nil
	}

	list, err := m.repo.AlertChannels(ctx, teamID)
	if err != nil {
		return nil, err
	}

	out := []uint64{}

	for _, c := range list {
		if slices.Contains(ids, c.ID) {
			out = append(out, c.ID)
		}
	}

	switch {
	case len(ids) == 0:
		return nil, httpx.BadRequest("Pick at least one channel, or send the alert to every channel.")
	case slices.ContainsFunc(ids, func(id uint64) bool { return !slices.Contains(out, id) }):
		return nil, httpx.BadRequest("A channel you picked is no longer there. Pick again.")
	}

	return out, nil
}

// SetRule sets what one of the team's alerts alerts from and where it goes:
// channels nil is every channel, those added later too.
func (m *Manager) SetRule(ctx context.Context, teamID, id uint64, sev status.Status, channels []uint64) error {
	if sev < status.Degraded || sev > status.Major {
		return httpx.BadRequest("Choose what to be alerted about.")
	}

	channels, err := m.chosen(ctx, teamID, channels)
	if err != nil {
		return err
	}

	ok, err := m.repo.SetAlertRule(ctx, teamID, id, uint8(sev), channels)
	if err == nil && !ok {
		err = errNoRule
	}

	return err
}

var (
	errNoRule    = httpx.NotFound("That alert is not here any more.")
	errNoChannel = httpx.NotFound("That channel is not here any more.")
	// errUndoGone answers an undo that comes too late or a second time.
	errUndoGone = httpx.NotFound("That can no longer be undone. A removal can be taken back for 10 minutes, once.")
)

// RemoveRules removes those of ids that are the team's alerts. undo takes
// the removal back, for account.UndoFor.
func (m *Manager) RemoveRules(ctx context.Context, teamID uint64, ids []uint64) (n int, undo uint64, err error) {
	return m.repo.RemoveAlertRules(ctx, teamID, ids, m.now())
}

// CanUndo reports whether undo is a removal of the team's that can still be
// taken back.
func (m *Manager) CanUndo(ctx context.Context, teamID, undo uint64) (bool, error) {
	_, ok, err := m.repo.RemovedItem(ctx, teamID, undo, m.now().Add(-account.UndoFor))

	return ok, err
}

// Undo puts back what a removal took: the alerts, each as it was, or the
// channel. It is refused, whole, when it no longer fits the plan or the team
// has added the same channel again. It returns what is back.
func (m *Manager) Undo(ctx context.Context, teamID uint64, plan account.Plan, undo uint64) (store.Removed, error) {
	since := m.now().Add(-account.UndoFor)

	r, ok, err := m.repo.RemovedItem(ctx, teamID, undo, since)
	if err != nil {
		return r, err
	}

	if !ok {
		return r, errUndoGone
	}

	if r.Channel != nil {
		return r, m.undoChannel(ctx, teamID, *r.Channel, undo, since)
	}

	r.Rules, ok, err = m.repo.RestoreAlertRules(ctx, teamID, undo, since, account.LimitsFor(plan).MaxAlertServices)

	var over *store.AlertLimitError

	switch {
	case errors.As(err, &over):
		return r, account.CanAddAlerts(plan, over.Covered, over.Adding)
	case err == nil && !ok:
		return r, errUndoGone
	}

	return r, err
}

func (m *Manager) undoChannel(ctx context.Context, teamID uint64, c store.AlertChannel, undo uint64, since time.Time) error {
	existing, err := m.repo.AlertChannels(ctx, teamID)
	if err != nil {
		return err
	}

	if len(existing) >= MaxChannelsPerTeam {
		return errChannelsFull
	}

	// Its name may have been given to another channel in between.
	if _, err := channelName(existing, 0, c.Name); err != nil {
		return err
	}

	url, key := "", ""

	if c.Kind != account.ChannelEmail {
		// One sealed under a key we no longer hold compares equal to none.
		if raw, err := m.cipher.Open(c.SecretEnc); err == nil {
			var ep endpoint
			if json.Unmarshal(raw, &ep) == nil {
				url, key = ep.URL, ep.Key
			}
		}
	}

	c.TeamID = teamID

	dup, err := m.duplicate(ctx, existing, c, url, key)
	if err != nil {
		return err
	}

	if dup != nil {
		return same(dup)
	}

	ok, err := m.repo.RestoreAlertChannel(ctx, teamID, undo, since)
	if err == nil && !ok {
		err = errUndoGone
	}

	return err
}

// Sent lists what was sent for a team, newest first.
func (m *Manager) Sent(ctx context.Context, teamID uint64, f store.SentFilter, before uint64, limit int) ([]store.SentAlert, bool, error) {
	return m.repo.SentAlerts(ctx, teamID, f, before, limit)
}

// Channels lists a team's channels. Targets are display hints; the real
// Slack and webhook URLs are never returned.
func (m *Manager) Channels(ctx context.Context, teamID uint64) ([]store.AlertChannel, error) {
	return m.repo.AlertChannels(ctx, teamID)
}

// AddChannel adds a channel the plan allows. For a webhook with no secret
// given, one is generated and returned so it can be shown once.
func (m *Manager) AddChannel(ctx context.Context, in account.ChannelInput) (string, error) {
	if err := account.CanUseChannel(in.Plan, in.Kind); err != nil {
		return "", err
	}

	existing, err := m.repo.AlertChannels(ctx, in.TeamID)
	if err != nil {
		return "", err
	}

	if len(existing) >= MaxChannelsPerTeam {
		return "", errChannelsFull
	}

	name, err := channelName(existing, 0, in.Name)
	if err != nil {
		return "", err
	}

	c := store.AlertChannel{TeamID: in.TeamID, Kind: in.Kind, Name: name}
	generated := ""

	switch in.Kind {
	case account.ChannelEmail:
		email, ok := account.NormalizeEmail(in.Email)
		if !ok {
			return "", account.ErrBadEmail
		}

		c.Target = email

	case account.ChannelSlack, account.ChannelDiscord, account.ChannelWebhook:
		if !m.cipher.Enabled() {
			return "", httpx.BadRequest(account.NoKeyMessage)
		}

		if strings.TrimSpace(in.URL) == "" {
			return "", httpx.BadRequest("Paste the webhook URL.")
		}

		u, err := account.CheckPublicURL(ctx, in.URL, m.Resolver)
		if err != nil {
			return "", httpx.BadRequest(netguard.Say(err))
		}

		ep := endpoint{URL: in.URL, Key: in.Key}

		switch in.Kind {
		case account.ChannelSlack:
			if !slackHost(u) {
				return "", httpx.BadRequest("A Slack channel needs an incoming-webhook URL from hooks.slack.com.")
			}
		case account.ChannelDiscord:
			if !discordHook(u) {
				return "", httpx.BadRequest("A Discord channel needs a webhook URL from discord.com/api/webhooks/.")
			}
		default:
			// Google Chat reads its own {"text": ...} and no signature:
			// a secret would be shown once and never used.
			if account.IsGoogleChat(in.URL) {
				break
			}

			if ep.Secret = in.Secret; ep.Secret == "" {
				ep.Secret = httpx.Token(32)
				generated = ep.Secret
			}

			if len(ep.Secret) < minSecret || len(ep.Secret) > 256 {
				return "", httpx.BadRequest("The signing secret must be 16 to 256 characters.")
			}
		}

		raw, err := json.Marshal(ep)
		if err != nil {
			return "", err
		}

		if c.SecretEnc, err = m.cipher.Seal(raw); err != nil {
			return "", err
		}

		// What the UI may show: the host, and the tail of the URL.
		if c.Target = account.PlaceOf(in.URL); in.Place != "" {
			c.Target = in.Place
		}
	}

	dup, err := m.duplicate(ctx, existing, c, in.URL, in.Key)
	if err != nil {
		return "", err
	}

	if dup != nil {
		return "", same(dup)
	}

	if _, err := m.repo.CreateAlertChannel(ctx, c, m.now()); err != nil {
		return "", err
	}

	return generated, nil
}

// same says that a channel is there already, and how to use it when it is
// paused.
func same(c *store.AlertChannel) error {
	if !c.Enabled {
		return errPausedChannel
	}

	return errSameChannel
}

// ChannelAt finds the team's channel with an address, paused or not.
func (m *Manager) ChannelAt(ctx context.Context, teamID uint64, kind, rawURL string) (store.AlertChannel, bool, error) {
	c, err := m.duplicate(ctx, nil, store.AlertChannel{TeamID: teamID, Kind: kind}, rawURL, "")
	if err != nil || c == nil {
		return store.AlertChannel{}, false, err
	}

	c.SecretEnc = nil

	return *c, true, nil
}

// PauseRules stops those of ids that are the team's alerts, or starts them
// again, within the plan's allowance.
func (m *Manager) PauseRules(ctx context.Context, teamID uint64, plan account.Plan, ids []uint64, paused bool) error {
	err := m.repo.PauseAlertRules(ctx, teamID, ids, paused, account.LimitsFor(plan).MaxAlertServices)

	var over *store.AlertLimitError
	if errors.As(err, &over) {
		return account.CanAddAlerts(plan, over.Covered, over.Adding)
	}

	return err
}

// PauseChannel stops sending to one of the team's channels, or starts again.
func (m *Manager) PauseChannel(ctx context.Context, teamID, id uint64, paused bool) error {
	return m.repo.PauseAlertChannel(ctx, teamID, id, paused)
}

// duplicate is the channel of the team's that c already is, or nil. An email channel
// is its address. A Slack or webhook channel is its URL, which only the sealed
// endpoint holds: the target is a display hint, and two endpoints on one host
// whose URLs end alike share it. One picked on Slack's or Discord's page is
// that channel, by key, whatever address it came with.
func (m *Manager) duplicate(ctx context.Context, existing []store.AlertChannel, c store.AlertChannel, rawURL, key string) (*store.AlertChannel, error) {
	if c.Kind == account.ChannelEmail {
		for _, e := range existing {
			if e.Kind == c.Kind && e.Target == c.Target {
				return &e, nil
			}
		}

		return nil, nil
	}

	sealed, err := m.repo.SealedChannels(ctx, c.TeamID)
	if err != nil {
		return nil, err
	}

	for _, e := range sealed {
		if e.Kind != c.Kind {
			continue
		}

		// An endpoint sealed under a key we no longer hold cannot be
		// compared, and cannot be delivered to either.
		raw, err := m.cipher.Open(e.SecretEnc)
		if err != nil {
			continue
		}

		var ep endpoint
		if json.Unmarshal(raw, &ep) == nil && (ep.URL == rawURL || key != "" && ep.Key == key) {
			return &e, nil
		}
	}

	return nil, nil
}

func slackHost(u *url.URL) bool {
	h := strings.ToLower(u.Hostname())

	return h == "hooks.slack.com" || h == "hooks.slack-gov.com"
}

// discordHook reports whether a URL is a Discord channel webhook.
func discordHook(u *url.URL) bool {
	h := strings.ToLower(u.Hostname())

	return (h == "discord.com" || h == "discordapp.com" || h == "ptb.discord.com" || h == "canary.discord.com") &&
		strings.HasPrefix(u.Path, "/api/webhooks/")
}

var (
	errChannelsFull  = httpx.BadRequest("This team has the maximum number of channels. Remove one first.")
	errSameChannel   = httpx.BadRequest("You already have that channel.")
	errPausedChannel = httpx.BadRequest("You already have that channel. It is paused: press Resume.")
)

// maxChannelName is the longest name a channel may have, in characters.
const maxChannelName = 40

// channelName cleans the name given to the channel id of a team (0 for a new
// one). Two channels of one name could not be told apart where an alert
// picks its channels, so the second is refused.
func channelName(existing []store.AlertChannel, id uint64, name string) (string, error) {
	name = strings.TrimSpace(oneLine(name))
	if utf8.RuneCountInString(name) > maxChannelName {
		return "", httpx.BadRequest("The name is too long. Use up to 40 characters.")
	}

	for _, c := range existing {
		if name != "" && c.ID != id && strings.EqualFold(c.Name, name) {
			return "", httpx.BadRequest("You already have a channel with that name.")
		}
	}

	return name, nil
}

// RenameChannel names one of the team's channels. An empty name takes its
// name away: it is listed by what it is again.
func (m *Manager) RenameChannel(ctx context.Context, teamID, id uint64, name string) error {
	existing, err := m.repo.AlertChannels(ctx, teamID)
	if err != nil {
		return err
	}

	if name, err = channelName(existing, id, name); err != nil {
		return err
	}

	ok, err := m.repo.RenameAlertChannel(ctx, teamID, id, name)
	if err == nil && !ok {
		err = errNoChannel
	}

	return err
}

// RemoveChannel removes one of the team's channels. undo takes the removal
// back, for account.UndoFor.
func (m *Manager) RemoveChannel(ctx context.Context, teamID, id uint64) (undo uint64, err error) {
	undo, err = m.repo.RemoveAlertChannel(ctx, teamID, id, m.now())
	if err == nil && undo == 0 {
		err = errNoChannel
	}

	return undo, err
}
