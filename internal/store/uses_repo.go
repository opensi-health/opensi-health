package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
)

// MaxUses is how many AI services one of a team's own services may name.
const MaxUses = 20

// SetServiceUses replaces the AI services that one of the team's own
// services uses. Another team's service is left as it is.
func (s *Store) SetServiceUses(ctx context.Context, teamID, id uint64, uses []uint32) error {
	if len(uses) == 0 {
		_, err := s.DB.ExecContext(ctx,
			`DELETE u FROM private_uses u JOIN private_targets p ON p.id = u.target_id WHERE p.team_id = ? AND p.id = ?`, teamID, id)

		return err
	}

	uses = slices.Clone(uses[:min(len(uses), MaxUses)])
	slices.Sort(uses)

	list := make([]string, 0, len(uses))
	for _, u := range slices.Compact(uses) {
		list = append(list, strconv.FormatUint(uint64(u), 10))
	}

	// One statement, so that of two at once one is kept whole.
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO private_uses (target_id, services) SELECT id, ? FROM private_targets WHERE team_id = ? AND id = ?
		 ON DUPLICATE KEY UPDATE services = VALUES(services)`, strings.Join(list, ","), teamID, id)

	return err
}

// TeamUses is what each of a team's own services uses, by the service's ID.
func (s *Store) TeamUses(ctx context.Context, teamID uint64) (map[uint64][]uint32, error) {
	return s.uses(ctx, `WHERE p.team_id = ?`, teamID)
}

// ServiceUses is system: what one service uses, for its alert.
func (s *Store) ServiceUses(ctx context.Context, id uint64) ([]uint32, error) {
	m, err := s.uses(ctx, `WHERE p.id = ?`, id)

	return m[id], err
}

func (s *Store) uses(ctx context.Context, where string, arg uint64) (map[uint64][]uint32, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT u.target_id, u.services FROM private_uses u JOIN private_targets p ON p.id = u.target_id `+where, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[uint64][]uint32{}

	for rows.Next() {
		var (
			id   uint64
			list string
		)

		if err := rows.Scan(&id, &list); err != nil {
			return nil, err
		}

		for _, v := range strings.Split(list, ",") {
			if n, err := strconv.ParseUint(v, 10, 32); err == nil {
				out[id] = append(out[id], uint32(n))
			}
		}
	}

	return out, rows.Err()
}
