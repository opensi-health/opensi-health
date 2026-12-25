package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/vendor"
)

const vendorColumns = `page, vendor_id, also_ids, url, title, level, maintenance, posted_at, resolved_at, impact_start, impact_end, ` +
	`impact_from, impact_text, parts, part_ids, updates, origin, first_read_at, read_at`

// vendorBatch is how many records one statement writes. A record holds every
// update of its incident, so a statement is kept well under MySQL's packet.
const vendorBatch = 50

// SaveVendorIncidents stores incidents as the vendors' own pages tell them,
// past ones and open ones alike. A record that is there already is replaced;
// the day it was first read is kept.
func (s *Store) SaveVendorIncidents(ctx context.Context, list []vendor.Incident) error {
	for len(list) > 0 {
		n := min(vendorBatch, len(list))

		if err := s.saveVendorIncidents(ctx, list[:n]); err != nil {
			return err
		}

		list = list[n:]
	}

	return nil
}

func (s *Store) saveVendorIncidents(ctx context.Context, list []vendor.Incident) error {
	args := make([]any, 0, len(list)*19)

	for i := range list {
		v := &list[i]

		parts, err := json.Marshal(orEmpty(v.Parts))
		if err != nil {
			return err
		}

		ids, err := json.Marshal(orEmpty(v.PartIDs))
		if err != nil {
			return err
		}

		also, err := json.Marshal(orEmpty(v.Also))
		if err != nil {
			return err
		}

		updates, err := json.Marshal(orEmpty(v.Updates))
		if err != nil {
			return err
		}

		args = append(args,
			v.Page, v.VendorID, string(also), cut(v.URL, 512), cut(v.Title, 1000), cut(v.Level, 40), v.Maintenance,
			NT(v.PostedAt), NT(v.ResolvedAt), NT(v.ImpactStart), NT(v.ImpactEnd), v.ImpactFrom, cut(v.ImpactText, 4000),
			string(parts), string(ids), string(updates), v.Origin, T(v.FirstReadAt), T(v.ReadAt))
	}

	q := `INSERT INTO vendor_incidents (` + vendorColumns + `) VALUES ` +
		strings.TrimSuffix(strings.Repeat(`(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?),`, len(list)), ",") + ` AS new
		ON DUPLICATE KEY UPDATE also_ids = new.also_ids, url = new.url, title = new.title, level = new.level, maintenance = new.maintenance,
		   posted_at = new.posted_at, resolved_at = new.resolved_at, impact_start = new.impact_start, impact_end = new.impact_end,
		   impact_from = new.impact_from, impact_text = new.impact_text, parts = new.parts, part_ids = new.part_ids,
		   updates = new.updates, origin = new.origin, read_at = new.read_at`

	_, err := s.DB.ExecContext(ctx, q, args...)

	return err
}

func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}

	return list
}

// VendorIncidents returns the records that began or were closed in [from, to),
// those that lasted over it, and every one the vendor has not closed, newest
// first. page "" means every page.
func (s *Store) VendorIncidents(ctx context.Context, page string, from, to time.Time) ([]vendor.Incident, error) {
	q := `SELECT ` + vendorColumns + ` FROM vendor_incidents
	       WHERE ((COALESCE(posted_at, impact_start, resolved_at, first_read_at) < ?
	          AND (COALESCE(posted_at, impact_start, resolved_at, first_read_at) >= ? OR resolved_at >= ?)) OR resolved_at IS NULL)`
	args := []any{T(to), T(from), T(from)}

	if page != "" {
		q += ` AND page = ?`
		args = append(args, page)
	}

	q += ` ORDER BY COALESCE(posted_at, impact_start, resolved_at, first_read_at) DESC, vendor_id`

	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanVendor(rows)
}

func scanVendor(rows *sql.Rows) ([]vendor.Incident, error) {
	var out []vendor.Incident

	for rows.Next() {
		var (
			v                                           vendor.Incident
			posted, resolved, start, end, firstRead, at Time
			also, parts, ids, updates                   []byte
		)

		if err := rows.Scan(&v.Page, &v.VendorID, &also, &v.URL, &v.Title, &v.Level, &v.Maintenance, &posted, &resolved, &start, &end,
			&v.ImpactFrom, &v.ImpactText, &parts, &ids, &updates, &v.Origin, &firstRead, &at); err != nil {
			return nil, err
		}

		v.PostedAt, v.ResolvedAt, v.ImpactStart, v.ImpactEnd = posted.Time, resolved.Time, start.Time, end.Time
		v.FirstReadAt, v.ReadAt = firstRead.Time, at.Time

		for _, f := range []struct {
			from []byte
			to   any
		}{{also, &v.Also}, {parts, &v.Parts}, {ids, &v.PartIDs}, {updates, &v.Updates}} {
			if err := json.Unmarshal(f.from, f.to); err != nil {
				return nil, err
			}
		}

		// What an earlier release read from the words may not be read now.
		v.Reread()

		out = append(out, v)
	}

	return out, rows.Err()
}
