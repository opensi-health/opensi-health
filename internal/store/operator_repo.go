package store

import (
	"context"
	"time"
)

// OperatorWork is what the operators' overview counts across teams: what
// waits for a person, and how much each part of the site is used. Counts only.
type OperatorWork struct {
	// Waiting for a person.
	Corrections   int // an owner's requests nobody has answered
	PaymentsStuck int // subscriptions whose payment failed or is on hold
	SponsorAsks   int // companies that ask for the sponsor's sign
	SponsorOwed   int // refunds to a sponsor that nobody has sent, or that did not go through
	AlertsCapped  int // emails of the last day left out by the day's limit
	WrittenFailed int // emails an operator wrote within writtenNews that did not arrive, or may not have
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

// OperatorWork reads the counts in three statements.
func (s *Store) OperatorWork(ctx context.Context, now time.Time) (OperatorWork, error) {
	w := OperatorWork{Places: map[string]int{}, AlertsFailed: map[string]int{}}
	day := T(now.Add(-24 * time.Hour))

	// past_due keeps the plan while the provider tries again; halted and
	// unpaid are over until the owner pays.
	err := s.DB.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM owner_requests WHERE state = 'open'),
		(SELECT COUNT(*) FROM subscriptions WHERE status IN ('past_due','unpaid','halted')),
		(SELECT COUNT(*) FROM sponsor_orders WHERE state = 'asked'),
		(SELECT COUNT(*) FROM sponsor_refunds WHERE state IN ('owed','failed','asked')),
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
		Scan(&w.Corrections, &w.PaymentsStuck, &w.SponsorAsks, &w.SponsorOwed, &w.AlertsCapped, &w.Claims, &w.Websites, &w.WebsitesDown, &w.NoAccount, &w.Weekly, &w.WrittenFailed)
	if err != nil {
		return w, err
	}

	if err := s.byKind(ctx, w.Places, `SELECT kind, COUNT(*) FROM alert_channels WHERE enabled = 1 GROUP BY kind`); err != nil {
		return w, err
	}

	return w, s.byKind(ctx, w.AlertsFailed, `SELECT c.kind, COUNT(*) FROM alert_deliveries d JOIN alert_channels c ON c.id = d.channel_id
		 WHERE d.status = ? AND d.created_at >= ? AND d.event <> 'test' GROUP BY c.kind`, DeliveryFailed, day)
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
