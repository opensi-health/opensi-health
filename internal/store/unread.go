package store

import (
	"context"
	"math"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
)

// unreadStart is the service_id of the row that says where the record of the
// time without a reading starts. Its from_at and to_at are that moment.
const unreadStart uint32 = math.MaxUint32

// SaveUnread writes the changed records, and where the record starts if that
// is not stored yet. A row is replaced before the ones it no longer needs are
// removed, so that a write cut short loses nothing.
func (s *Store) SaveUnread(ctx context.Context, since time.Time, changes []engine.UnreadChange) error {
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO unread (service_id, from_at, to_at)
		SELECT ?, ?, ? FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM unread WHERE service_id = ?)`,
		unreadStart, T(since), T(since), unreadStart); err != nil {
		return err
	}

	var args []any

	for _, ch := range changes {
		for _, p := range ch.Gaps {
			args = append(args, ch.Service, T(p.From), T(p.To))
		}
	}

	if err := s.bulk(ctx, `INSERT INTO unread (service_id, from_at, to_at) VALUES`, `(?,?,?)`,
		`AS new ON DUPLICATE KEY UPDATE to_at = new.to_at`, args, 3); err != nil {
		return err
	}

	for _, ch := range changes {
		q, a := `DELETE FROM unread WHERE service_id = ? AND to_at > ?`, []any{ch.Service, T(ch.After)}

		if len(ch.Gaps) > 0 {
			q += ` AND from_at NOT IN (` + placeholders(len(ch.Gaps)) + `)`

			for _, p := range ch.Gaps {
				a = append(a, T(p.From))
			}
		}

		if _, err := s.DB.ExecContext(ctx, q, a...); err != nil {
			return err
		}
	}

	return nil
}

// LoadUnread reads the record: where it starts, and the stretches that ended
// after after. It runs at boot, never on a request.
func (s *Store) LoadUnread(ctx context.Context, after time.Time) (engine.Unread, error) {
	u := engine.Unread{Gaps: map[uint32][]incident.Period{}}

	rows, err := s.DB.QueryContext(ctx, `SELECT service_id, from_at, to_at FROM unread
		 WHERE to_at > ? OR service_id = ? ORDER BY service_id, from_at`, T(after), unreadStart)
	if err != nil {
		return u, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id       uint32
			from, to Time
		)

		if err := rows.Scan(&id, &from, &to); err != nil {
			return u, err
		}

		if id == unreadStart {
			u.Since = from.Time
			continue
		}

		u.Gaps[id] = append(u.Gaps[id], incident.Period{From: from.Time, To: to.Time})
	}

	return u, rows.Err()
}

// LastMinute is the newest minute rollup held, zero when there is none.
func (s *Store) LastMinute(ctx context.Context) (time.Time, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT bucket FROM rollups WHERE grain = '1m' ORDER BY bucket DESC LIMIT 1`)
	if err != nil {
		return time.Time{}, err
	}
	defer rows.Close()

	var at Time

	if rows.Next() {
		if err := rows.Scan(&at); err != nil {
			return time.Time{}, err
		}
	}

	return at.Time, rows.Err()
}

// Minutes are the minute rollups from from on, without their percentiles of
// the first token. Boot reads them when the record of the time without a
// reading has to reach further back than the history in memory.
func (s *Store) Minutes(ctx context.Context, from time.Time) ([]engine.Reading, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT monitor_id, bucket, n, ok, total_p50_ms, total_p95_ms, total_p99_ms
		  FROM rollups WHERE grain = '1m' AND bucket >= ?`, T(from))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []engine.Reading

	for rows.Next() {
		var (
			r  engine.Reading
			at Time
		)

		if err := rows.Scan(&r.Monitor, &at, &r.N, &r.OK, &r.T50, &r.T95, &r.T99); err != nil {
			return nil, err
		}

		r.At = at.Time
		out = append(out, r)
	}

	return out, rows.Err()
}

// PruneUnread drops stretches as old as the oldest daily rollups.
func (s *Store) PruneUnread(ctx context.Context, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM unread WHERE to_at < ? AND service_id <> ?`,
		T(now.Add(-400*24*time.Hour)), unreadStart)

	return err
}
