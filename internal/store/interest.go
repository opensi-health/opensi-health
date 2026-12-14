package store

import (
	"context"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
)

// dayLayout is how a UTC day is written into a DATE column. Like a time, it
// is passed and read as a string so that the driver's loc does not move it.
const dayLayout = "2006-01-02"

// SaveInterest adds page counts to their day's rows. The rows are additions,
// not totals: two flushes of one day, or of two processes, add up. Only
// numbers are stored, never who opened a page.
func (s *Store) SaveInterest(ctx context.Context, rows []engine.InterestRow) error {
	args := make([]any, 0, len(rows)*4)
	for _, r := range rows {
		args = append(args, r.Day.UTC().Format(dayLayout), r.Service, r.Opens, r.Searches)
	}

	return s.bulk(ctx, `INSERT INTO service_interest (day, service_id, opens, searches) VALUES`, `(?,?,?,?)`,
		`AS new ON DUPLICATE KEY UPDATE opens = service_interest.opens + new.opens, searches = service_interest.searches + new.searches`, args, 4)
}

// LoadInterest restores the week of page counts that ends at now, so that a
// restart does not reset the order of the home board. It runs at boot, never
// on a request.
func (s *Store) LoadInterest(ctx context.Context, i *engine.Interest, now time.Time) error {
	from := now.UTC().Add(-(engine.InterestDays - 1) * 24 * time.Hour)

	rows, err := s.DB.QueryContext(ctx, `SELECT DATE_FORMAT(day, '%Y-%m-%d'), service_id, opens, searches FROM service_interest WHERE day >= ?`,
		from.Format(dayLayout))
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			day string
			id  uint32
			n   engine.InterestCount
		)

		if err := rows.Scan(&day, &id, &n.Opens, &n.Searches); err != nil {
			return err
		}

		at, err := time.Parse(dayLayout, day)
		if err != nil {
			return err
		}

		i.Load(id, at, n)
	}

	return rows.Err()
}

// PruneInterest deletes the page counts older than days, the time single
// check results are kept. The ranking reads a week; the rest is not needed.
func (s *Store) PruneInterest(ctx context.Context, now time.Time, days int) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM service_interest WHERE day < ?`,
		now.UTC().Add(-time.Duration(days)*24*time.Hour).Format(dayLayout))

	return err
}
