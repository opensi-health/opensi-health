package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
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
	DeleteAlertRule(ctx context.Context, teamID, id uint64) (bool, error)
	DeleteAlertRules(ctx context.Context, teamID uint64, ids []uint64) (int, error)
	SetAlertRulesSeverity(ctx context.Context, teamID uint64, ids []uint64, sev uint8) (int, error)
	AlertChannels(ctx context.Context, teamID uint64) ([]store.AlertChannel, error)
	EnabledChannels(ctx context.Context, teamID uint64) ([]store.AlertChannel, error)
	CreateAlertChannel(ctx context.Context, c store.AlertChannel, now time.Time) (uint64, error)
	DeleteAlertChannel(ctx context.Context, teamID, id uint64) (bool, error)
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

// AddRules adds the alerts of one team, kind and severity, as the first of in
// gives them, in one write. It returns those it added: a service that has the
// alert is left as it is. A pick past the plan's allowance is refused whole.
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

	rules := make([]store.AlertRule, len(in))
	for i, r := range in {
		rules[i] = store.AlertRule{
			TeamID: in[0].TeamID, UserID: in[0].UserID, ServiceID: r.ServiceID, Kind: kind, MinSeverity: uint8(sev),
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
		return 0, httpx.BadRequest("Choose what to be alerted from.")
	}

	return m.repo.SetAlertRulesSeverity(ctx, teamID, ids, uint8(sev))
}

// DeleteRule removes one of the team's rules.
func (m *Manager) DeleteRule(ctx context.Context, teamID, id uint64) error {
	ok, err := m.repo.DeleteAlertRule(ctx, teamID, id)
	if err != nil {
		return err
	}

	if !ok {
		return httpx.NotFound("No such alert.")
	}

	return nil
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
		return "", httpx.BadRequest("This team has the maximum number of channels. Remove one first.")
	}

	c := store.AlertChannel{TeamID: in.TeamID, Kind: in.Kind}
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

		u, err := account.CheckPublicURL(ctx, in.URL, m.Resolver)
		if err != nil {
			return "", httpx.BadRequest("The URL was refused: " + err.Error() + ".")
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

	if dup {
		return "", httpx.BadRequest("You already have that channel.")
	}

	if _, err := m.repo.CreateAlertChannel(ctx, c, m.now()); err != nil {
		return "", err
	}

	return generated, nil
}

// duplicate reports whether the team already has channel c. An email channel
// is its address. A Slack or webhook channel is its URL, which only the sealed
// endpoint holds: the target is a display hint, and two endpoints on one host
// whose URLs end alike share it. One picked on Slack's or Discord's page is
// that channel, by key, whatever address it came with.
func (m *Manager) duplicate(ctx context.Context, existing []store.AlertChannel, c store.AlertChannel, rawURL, key string) (bool, error) {
	if c.Kind == account.ChannelEmail {
		for _, e := range existing {
			if e.Kind == c.Kind && e.Target == c.Target {
				return true, nil
			}
		}

		return false, nil
	}

	sealed, err := m.repo.EnabledChannels(ctx, c.TeamID)
	if err != nil {
		return false, err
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
			return true, nil
		}
	}

	return false, nil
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

// DeleteChannel removes one of the team's channels.
func (m *Manager) DeleteChannel(ctx context.Context, teamID, id uint64) error {
	ok, err := m.repo.DeleteAlertChannel(ctx, teamID, id)
	if err != nil {
		return err
	}

	if !ok {
		return httpx.NotFound("No such channel.")
	}

	return nil
}
