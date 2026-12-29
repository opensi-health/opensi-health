package notify

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
)

// EventNotice is the event of a message about the account itself, in the
// webhook body.
const EventNotice = "account.notice"

type noticePayload struct {
	Event   string    `json:"event"`
	SentAt  time.Time `json:"sent_at"`
	Subject string    `json:"subject"`
	Text    string    `json:"text"`
}

// Note posts one message about the account to each of its places that is on,
// never by email. It is no alert, so it is not among the deliveries, and it is
// no sign that the account is in use.
func (d *Dispatcher) Note(ctx context.Context, teamID uint64, subject, body string) {
	list, err := d.repo.EnabledChannels(ctx, teamID)
	if err != nil {
		d.o.Logger.Errorf("notify: channels of team %d: %v", teamID, err)

		return
	}

	raw, err := json.Marshal(noticePayload{Event: EventNotice, SentAt: d.o.Now().UTC(), Subject: subject, Text: strings.TrimSpace(body)})
	if err != nil {
		return
	}

	msg := Message{
		Subject: subject, Text: body, Payload: raw,
		Slack:   "*" + slackEscape(subject) + "*\n" + slackEscape(body),
		Discord: discordText(subject, body),
		Chat:    chatText(subject, body),
	}

	for _, c := range list {
		if c.Kind == account.ChannelEmail || c.Left {
			continue
		}

		if err := d.attemptGuest(ctx, c, msg); err != nil {
			d.o.Logger.Errorf("notify: notice to channel %d of team %d failed: %s", c.ID, teamID, safeError(err))
		}
	}
}
