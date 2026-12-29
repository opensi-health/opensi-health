package store

import (
	"context"
	"time"
)

// OperatorWork is what the operators' overview counts across teams: what
// waits for a person, and how much each part of the site is used.
type OperatorWork struct {
	// Waiting for a person.
	Corrections int // an owner's requests nobody has answered
	// PaymentsLate are subscriptions whose payment failed and is tried again;
	// PaymentsStopped are those that are over until the owner pays. LateWho
	// and StoppedWho are the owners of the first of each.
	PaymentsLate, PaymentsStopped int
	LateWho, StoppedWho           []string
	SponsorOwed                   int // refunds to a sponsor that did not go through
	AlertsCapped                  int // emails of the last day left out by the day's limit
	WrittenFailed                 int // emails an operator wrote within writtenNews that did not arrive, or may not have
	// AlertsFailed are the alerts of the last day that never went out, by the
	// kind of place they were for.
	AlertsFailed map[string]int

	// In use.
	Claims       int            // services whose owner has shown they own the domain
	Websites     int            // people's own websites and endpoints we check
	WebsitesDown int            // of those, not answering now
	NoAccount    int            // places that get alerts with no account behind them
	Places       map[string]int // where alerts go, by kind: email, slack, discord, webhook
	Weekly       int            // people who get the weekly email
}

// writtenNews is how long an email that did not arrive is news. Its page keeps
// saying so.
const writtenNews = 14 * 24 * time.Hour

// OperatorWork reads the counts in three statements, and who to write to about
// failed payments in up to two more.
func (s *Store) OperatorWork(ctx context.Context, now time.Time) (OperatorWork, error) {
	w := OperatorWork{Places: map[string]int{}, AlertsFailed: map[string]int{}}
	day := T(now.Add(-24 * time.Hour))

	// past_due keeps the plan while the provider tries again; halted and
	// unpaid are over until the owner pays.
	err := s.DB.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM owner_requests WHERE state = 'open'),
		(SELECT COUNT(*) FROM subscriptions WHERE status = 'past_due'),
		(SELECT COUNT(*) FROM subscriptions WHERE status IN ('unpaid','halted')),
		(SELECT COUNT(*) FROM sponsor_refunds WHERE state = 'failed'),
		(SELECT COUNT(*) FROM alert_deliveries WHERE status = ? AND created_at >= ? AND event <> 'test'),
		(SELECT COUNT(DISTINCT service_id) FROM owner_claims WHERE proved_at IS NOT NULL),
		(SELECT COUNT(*) FROM private_targets WHERE service = 1 AND paused_at IS NULL),
		(SELECT COUNT(*) FROM private_outages o JOIN private_targets t ON t.id = o.target_id
			WHERE o.ended_at IS NULL AND t.service = 1 AND t.paused_at IS NULL),
		(SELECT COUNT(DISTINCT c.team_id) FROM alert_channels c JOIN teams t ON t.id = c.team_id WHERE t.owner_id IS NULL AND c.enabled = 1),
		(SELECT COUNT(*) FROM newsletter_subscribers WHERE confirmed_at IS NOT NULL AND unsubscribed_at IS NULL),
		(SELECT COUNT(*) FROM written_mails r JOIN written_messages m ON m.id = r.message_id LEFT JOIN issue_reports i ON i.id = m.issue_id
			WHERE r.state = 'failed' AND r.why IN ('refused','tired','unsure') AND m.created_at >= ? AND i.answered_at IS NULL)`,
		DeliveryCapped, day, T(now.Add(-writtenNews))).
		Scan(&w.Corrections, &w.PaymentsLate, &w.PaymentsStopped, &w.SponsorOwed, &w.AlertsCapped, &w.Claims, &w.Websites, &w.WebsitesDown, &w.NoAccount, &w.Weekly, &w.WrittenFailed)
	if err != nil {
		return w, err
	}

	if w.PaymentsLate > 0 {
		if w.LateWho, err = s.stuckOwners(ctx, "past_due", "past_due"); err != nil {
			return w, err
		}
	}

	if w.PaymentsStopped > 0 {
		if w.StoppedWho, err = s.stuckOwners(ctx, "unpaid", "halted"); err != nil {
			return w, err
		}
	}

	if err := s.byKind(ctx, w.Places, `SELECT kind, COUNT(*) FROM alert_channels c WHERE enabled = 1 AND `+notUnclaimed+` GROUP BY kind`); err != nil {
		return w, err
	}

	return w, s.byKind(ctx, w.AlertsFailed, `SELECT c.kind, COUNT(*) FROM alert_deliveries d JOIN alert_channels c ON c.id = d.channel_id
		 WHERE d.status = ? AND d.created_at >= ? AND d.event <> 'test' AND `+notUnclaimed+` GROUP BY c.kind`, DeliveryFailed, day)
}

// notUnclaimed leaves out the places of accounts that agents opened and nobody
// has taken over: anyone can add one, so they say nothing of the site's health.
const notUnclaimed = `NOT EXISTS (SELECT 1 FROM agent_accounts a WHERE a.team_id = c.team_id AND a.claimed_at IS NULL)`

// stuckMost is how many owners the overview names.
const stuckMost = 3

// stuckOwners are the addresses of the owners of subscriptions in either
// status.
func (s *Store) stuckOwners(ctx context.Context, one, other string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT u.email FROM subscriptions p JOIN teams t ON t.id = p.team_id JOIN users u ON u.id = t.owner_id
		WHERE p.status IN (?, ?) ORDER BY u.email LIMIT ?`, one, other, stuckMost)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string

	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return nil, err
		}

		out = append(out, email)
	}

	return out, rows.Err()
}

// byKind fills a count for each kind of place alerts go to.
func (s *Store) byKind(ctx context.Context, into map[string]int, q string, args ...any) error {
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			kind string
			n    int
		)

		if err := rows.Scan(&kind, &n); err != nil {
			return err
		}

		into[kind] = n
	}

	return rows.Err()
}
