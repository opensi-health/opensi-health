package notify

import (
	"context"
	"encoding/json"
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
	CountAlertServices(ctx context.Context, teamID uint64, except uint32) (int, error)
	CreateAlertRule(ctx context.Context, r store.AlertRule, now time.Time) (bool, error)
	DeleteAlertRule(ctx context.Context, teamID, id uint64) (bool, error)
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
	switch in.Kind {
	case "":
		in.Kind = store.RuleStatus
	case store.RuleStatus:
	case store.RuleDrift:
		if err := account.CanUseDriftAlerts(in.Plan); err != nil {
			return err
		}
	default:
		return httpx.BadRequest("Unknown alert kind.")
	}

	// Operational and No data are not things to be alerted about.
	if in.MinSeverity < status.Degraded || in.MinSeverity > status.Major {
		in.MinSeverity = status.Degraded
	}

	covered, err := m.repo.CountAlertServices(ctx, in.TeamID, in.ServiceID)
	if err != nil {
		return err
	}

	if err := account.CanAddAlert(in.Plan, covered); err != nil {
		return err
	}

	created, err := m.repo.CreateAlertRule(ctx, store.AlertRule{
		TeamID: in.TeamID, UserID: in.UserID, ServiceID: in.ServiceID, Kind: in.Kind, MinSeverity: uint8(in.MinSeverity),
	}, m.now())
	if err != nil {
		return err
	}

	if !created {
		return httpx.BadRequest("You already have that alert.")
	}

	return nil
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

		ep := endpoint{URL: in.URL}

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
		c.Target = u.Hostname() + " " + account.Mask(in.URL)
	}

	dup, err := m.duplicate(ctx, existing, c, in.URL)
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
// whose URLs end alike share it.
func (m *Manager) duplicate(ctx context.Context, existing []store.AlertChannel, c store.AlertChannel, rawURL string) (bool, error) {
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
		if json.Unmarshal(raw, &ep) == nil && ep.URL == rawURL {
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
