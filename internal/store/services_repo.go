package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

// ---- a team's own services ----
//
// A service is a private_targets row of the http kind: a website or an
// endpoint we check for one team. Every statement that serves a page or the
// API carries the team; the ones marked system are the runner's.

// ServiceKind is the kind of a private target that is a website or endpoint.
const ServiceKind = "http"

// Service is a website or an endpoint a team has us check.
type Service struct {
	ID      uint64
	TeamID  uint64
	Name    string
	Address string
	EveryS  uint32
	// ExpectStatus is the one status that counts as an answer; 0 is any 2xx
	// or 3xx.
	ExpectStatus int
	// ExpectText must be on the page; empty asks for none.
	ExpectText string
	// FailAfter is how many failures in a row mean "not answering".
	FailAfter int
	PausedAt  time.Time
	PausedWhy string
	CreatedAt time.Time
	Live      ServiceLive
	// Channels are the alert channels picked; none means every one.
	Channels []uint64
}

// ServiceLive is what the checks of a service have seen.
type ServiceLive struct {
	State     uint8
	Since     time.Time
	Fails     int
	Oks       int
	Unread    int
	FirstFail time.Time
	FirstOK   time.Time
	// ToldSince is the start of the failure the team was alerted about and
	// has not yet been told the end of.
	ToldSince time.Time
	LastAt    time.Time
	Reason    string
	Code      int
	MS        int
	// Hours is the last day's counts by the hour, as the runner writes them.
	Hours string
}

// WatchedService is a service with what its plan is judged by.
type WatchedService struct {
	Service
	Plan string
	// Position is the 1-based rank among all the team's private targets,
	// oldest first; ServicePosition among its services alone.
	Position        int
	ServicePosition int
}

// ServiceDay is one UTC day of a service's checks.
type ServiceDay struct {
	ServiceID uint64
	Day       time.Time
	Checks    int
	Answered  int
	NoReading int
	MedianMS  int
}

// ServiceOutage is a time a service did not answer. Cut says that we stopped
// watching before it answered again.
type ServiceOutage struct {
	ID        uint64
	ServiceID uint64
	StartedAt time.Time
	EndedAt   time.Time
	Cut       bool
	Reason    string
	Code      int
}

// TeamDomain is a domain a team has shown to be its own.
type TeamDomain struct {
	TeamID   uint64
	Domain   string
	ProvedAt time.Time
}

const serviceCols = `p.id, p.team_id, p.name, p.base_url, p.every_s, p.expect_status, p.expect_text, p.fail_after, p.paused_at, p.paused_why, p.created_at,
	COALESCE(l.state, 0), l.state_since, COALESCE(l.fails, 0), COALESCE(l.oks, 0), COALESCE(l.unread, 0), l.first_fail, l.first_ok, l.told_since,
	l.last_at, COALESCE(l.last_reason, ''), COALESCE(l.last_code, 0), COALESCE(l.last_ms, 0), COALESCE(l.hours, '')`

func scanService(rows *sql.Rows, extra ...any) (Service, error) {
	var (
		s                                                          Service
		paused, created, since, firstFail, firstOK, told, lastSeen Time
	)

	dest := append([]any{&s.ID, &s.TeamID, &s.Name, &s.Address, &s.EveryS, &s.ExpectStatus, &s.ExpectText, &s.FailAfter, &paused, &s.PausedWhy, &created,
		&s.Live.State, &since, &s.Live.Fails, &s.Live.Oks, &s.Live.Unread, &firstFail, &firstOK, &told,
		&lastSeen, &s.Live.Reason, &s.Live.Code, &s.Live.MS, &s.Live.Hours}, extra...)
	if err := rows.Scan(dest...); err != nil {
		return s, err
	}

	s.PausedAt, s.CreatedAt = paused.Time, created.Time
	s.Live.Since, s.Live.FirstFail, s.Live.FirstOK = since.Time, firstFail.Time, firstOK.Time
	s.Live.ToldSince, s.Live.LastAt = told.Time, lastSeen.Time

	return s, nil
}

// Services lists a team's services by name, with the channels picked.
func (s *Store) Services(ctx context.Context, teamID uint64) ([]Service, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+serviceCols+` FROM private_targets p LEFT JOIN private_live l ON l.target_id = p.id
		 WHERE p.team_id = ? AND p.kind = ? ORDER BY p.name, p.id`, teamID, ServiceKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Service

	at := map[uint64]int{}

	for rows.Next() {
		v, err := scanService(rows)
		if err != nil {
			return nil, err
		}

		at[v.ID] = len(out)
		out = append(out, v)
	}

	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}

	picks, err := s.DB.QueryContext(ctx,
		`SELECT c.target_id, c.channel_id FROM private_channels c JOIN private_targets p ON p.id = c.target_id
		 WHERE p.team_id = ? ORDER BY c.target_id, c.channel_id`, teamID)
	if err != nil {
		return nil, err
	}
	defer picks.Close()

	for picks.Next() {
		var target, channel uint64
		if err := picks.Scan(&target, &channel); err != nil {
			return nil, err
		}

		if i, ok := at[target]; ok {
			out[i].Channels = append(out[i].Channels, channel)
		}
	}

	return out, picks.Err()
}

// EachWatchedService is system: it gives the runner the services of a team,
// or with 0 every team's, by ID and one at a time, with the plan each is
// judged by now. None is kept in memory here.
func (s *Store) EachWatchedService(ctx context.Context, teamID uint64, f func(WatchedService)) error {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+serviceCols+`, t.plan, p.pos, p.spos
		 FROM (SELECT q.*, ROW_NUMBER() OVER (PARTITION BY q.team_id ORDER BY q.id) AS pos,
		              SUM(q.kind = ?) OVER (PARTITION BY q.team_id ORDER BY q.id) AS spos
		       FROM private_targets q WHERE ? = 0 OR q.team_id = ?) p
		 JOIN teams t ON t.id = p.team_id
		 LEFT JOIN private_live l ON l.target_id = p.id
		 WHERE p.kind = ? AND p.enabled = 1 ORDER BY p.id`, ServiceKind, teamID, teamID, ServiceKind)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var w WatchedService

		if w.Service, err = scanService(rows, &w.Plan, &w.Position, &w.ServicePosition); err != nil {
			return err
		}

		f(w)
	}

	return rows.Err()
}

// TeamSums is system: a checksum for each team that has a private target, of
// all that EachWatchedService reads of its rows and its plan. The runner holds
// them against the ones it saw last, and reads only the teams whose sum is
// another.
func (s *Store) TeamSums(ctx context.Context) (map[uint64]uint64, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT q.team_id, CRC32(t.plan) + SUM(CRC32(CONCAT_WS('|', q.id, q.kind, q.enabled, q.base_url, q.every_s, q.expect_status,
		        q.expect_text, q.fail_after, q.name, COALESCE(q.paused_at, ''))))
		 FROM private_targets q JOIN teams t ON t.id = q.team_id GROUP BY q.team_id, t.plan`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[uint64]uint64{}

	for rows.Next() {
		var id, sum uint64
		if err := rows.Scan(&id, &sum); err != nil {
			return nil, err
		}

		out[id] = sum
	}

	return out, rows.Err()
}

// serviceTx runs f in one transaction that first locks the team's row, so two
// requests of one team are counted one after the other.
func (s *Store) serviceTx(ctx context.Context, teamID uint64, f func(tx *sql.Tx) error) error {
	db, ok := s.DB.(beginner)
	if !ok {
		return errors.New("store: the database cannot open a transaction")
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback() }() // nothing to undo once committed

	var locked uint64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM teams WHERE id = ? FOR UPDATE`, teamID).Scan(&locked); err != nil {
		return err
	}

	if err := f(tx); err != nil {
		return err
	}

	return tx.Commit()
}

// CreateService adds a service unless the team already has limit of them
// (negative: no limit); id is 0 then. With models, the team's checks of model
// calls count too.
func (s *Store) CreateService(ctx context.Context, v Service, limit int, models bool, now time.Time) (id uint64, err error) {
	err = s.serviceTx(ctx, v.TeamID, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM private_targets WHERE team_id = ? AND (? OR kind = ?)`, v.TeamID, models, ServiceKind).Scan(&n); err != nil {
			return err
		}

		if limit >= 0 && n >= limit {
			return nil
		}

		res, err := tx.ExecContext(ctx,
			`INSERT INTO private_targets (team_id, name, kind, base_url, credentials_enc, service, every_s, expect_status, expect_text, fail_after, created_at)
			 VALUES (?, ?, ?, ?, '', 1, ?, ?, ?, ?, ?)`,
			v.TeamID, v.Name, ServiceKind, v.Address, v.EveryS, v.ExpectStatus, v.ExpectText, v.FailAfter, T(now))
		if err != nil {
			return err
		}

		last, err := res.LastInsertId()
		if err != nil {
			return err
		}

		id = uint64(last)

		return setChannels(ctx, tx, v.TeamID, []uint64{id}, v.Channels)
	})

	return id, err
}

// UpdateService changes one of the team's services.
func (s *Store) UpdateService(ctx context.Context, v Service) (bool, error) {
	found := false

	err := s.serviceTx(ctx, v.TeamID, func(tx *sql.Tx) error {
		var id uint64

		err := tx.QueryRowContext(ctx, `SELECT id FROM private_targets WHERE team_id = ? AND id = ? AND kind = ?`, v.TeamID, v.ID, ServiceKind).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}

		if err != nil {
			return err
		}

		found = true

		if _, err := tx.ExecContext(ctx,
			`UPDATE private_targets SET name = ?, base_url = ?, service = 1, every_s = ?, expect_status = ?, expect_text = ?, fail_after = ?
			 WHERE team_id = ? AND id = ?`,
			v.Name, v.Address, v.EveryS, v.ExpectStatus, v.ExpectText, v.FailAfter, v.TeamID, v.ID); err != nil {
			return err
		}

		return setChannels(ctx, tx, v.TeamID, []uint64{v.ID}, v.Channels)
	})

	return found, err
}

// setChannels replaces the picks of the team's services among ids with the
// team's own channels among picks.
func setChannels(ctx context.Context, tx *sql.Tx, teamID uint64, ids, picks []uint64) error {
	if len(ids) == 0 {
		return nil
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE c FROM private_channels c JOIN private_targets p ON p.id = c.target_id
		 WHERE p.team_id = ? AND p.kind = ? AND p.id IN (`+placeholders(len(ids))+`)`, append([]any{teamID, ServiceKind}, anys(ids)...)...); err != nil {
		return err
	}

	if len(picks) == 0 {
		return nil
	}

	args := append([]any{teamID}, anys(picks)...)
	args = append(args, teamID, ServiceKind)
	args = append(args, anys(ids)...)

	_, err := tx.ExecContext(ctx,
		`INSERT INTO private_channels (target_id, channel_id)
		 SELECT p.id, c.id FROM private_targets p JOIN alert_channels c ON c.team_id = ? AND c.id IN (`+placeholders(len(picks))+`)
		 WHERE p.team_id = ? AND p.kind = ? AND p.id IN (`+placeholders(len(ids))+`)`, args...)

	return err
}

func anys(ids []uint64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}

	return out
}

// SetServiceChannels picks the channels of several of the team's services;
// no pick means every channel.
func (s *Store) SetServiceChannels(ctx context.Context, teamID uint64, ids, picks []uint64) error {
	return s.serviceTx(ctx, teamID, func(tx *sql.Tx) error { return setChannels(ctx, tx, teamID, ids, picks) })
}

// PauseServices pauses the team's running services among ids. A failure that
// was open ends there, marked as the end of our watching only.
func (s *Store) PauseServices(ctx context.Context, teamID uint64, ids []uint64, why string, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}

	_, err := s.DB.ExecContext(ctx,
		`UPDATE private_targets SET paused_at = ?, paused_why = ? WHERE team_id = ? AND kind = ? AND paused_at IS NULL AND id IN (`+placeholders(len(ids))+`)`,
		append([]any{T(now), why, teamID, ServiceKind}, anys(ids)...)...)
	if err != nil {
		return err
	}

	return s.CutServiceOutages(ctx, teamID, ids, now)
}

// ResumeServices starts the team's paused services among ids again.
func (s *Store) ResumeServices(ctx context.Context, teamID uint64, ids []uint64) error {
	if len(ids) == 0 {
		return nil
	}

	_, err := s.DB.ExecContext(ctx,
		`UPDATE private_targets SET paused_at = NULL, paused_why = '' WHERE team_id = ? AND kind = ? AND id IN (`+placeholders(len(ids))+`)`,
		append([]any{teamID, ServiceKind}, anys(ids)...)...)

	return err
}

// DeleteServices removes the team's services among ids, with all they hold,
// and says how many there were.
func (s *Store) DeleteServices(ctx context.Context, teamID uint64, ids []uint64) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	res, err := s.DB.ExecContext(ctx,
		`DELETE FROM private_targets WHERE team_id = ? AND kind = ? AND id IN (`+placeholders(len(ids))+`)`,
		append([]any{teamID, ServiceKind}, anys(ids)...)...)
	if err != nil {
		return 0, err
	}

	n, err := res.RowsAffected()
	if err != nil {
		return int(n), err
	}

	// The lines kept for a digest hold the name. The rows stay: they are what
	// a day's emails are counted from.
	_, err = s.DB.ExecContext(ctx,
		`UPDATE alert_deliveries SET line = '', status = IF(status = ?, ?, status)
		 WHERE team_id = ? AND event LIKE 'service.%' AND line <> '' AND incident_id IN (`+placeholders(len(ids))+`)`,
		append([]any{DeliveryDigest, DeliveryDigested, teamID}, anys(ids)...)...)

	return int(n), err
}

// saveChunk is how many rows one batched write carries.
const saveChunk = 500

// SaveServiceLive is system: the runner writes what it knows of the services
// it checked, by ID. A service removed meanwhile is skipped (IGNORE).
func (s *Store) SaveServiceLive(ctx context.Context, live map[uint64]ServiceLive) error {
	args := make([]any, 0, len(live)*14)

	// By ID, as a team's own changes lock them, so that the two never wait
	// for each other.
	for _, id := range slices.Sorted(maps.Keys(live)) {
		l := live[id]
		args = append(args, id, l.State, NT(l.Since), l.Fails, l.Oks, l.Unread, NT(l.FirstFail), NT(l.FirstOK), NT(l.ToldSince), NT(l.LastAt),
			l.Reason, l.Code, l.MS, l.Hours)
	}

	return s.upsert(ctx, `INSERT IGNORE INTO private_live (target_id, state, state_since, fails, oks, unread, first_fail, first_ok, told_since, last_at,
		last_reason, last_code, last_ms, hours) VALUES `,
		` AS n ON DUPLICATE KEY UPDATE state = n.state, state_since = n.state_since, fails = n.fails, oks = n.oks, unread = n.unread,
		first_fail = n.first_fail, first_ok = n.first_ok, told_since = n.told_since, last_at = n.last_at, last_reason = n.last_reason,
		last_code = n.last_code, last_ms = n.last_ms, hours = n.hours`, 14, args)
}

// SaveServiceDays is system: the counts of a day, whole, over what is stored.
func (s *Store) SaveServiceDays(ctx context.Context, days []ServiceDay) error {
	args := make([]any, 0, len(days)*6)
	for _, d := range days {
		args = append(args, d.ServiceID, d.Day.UTC().Format(time.DateOnly), d.Checks, d.Answered, d.NoReading, d.MedianMS)
	}

	return s.upsert(ctx, `INSERT IGNORE INTO private_days (target_id, day, checks, answered, no_reading, median_ms) VALUES `,
		` AS n ON DUPLICATE KEY UPDATE checks = n.checks, answered = n.answered, no_reading = n.no_reading, median_ms = n.median_ms`, 6, args)
}

func (s *Store) upsert(ctx context.Context, head, tail string, width int, args []any) error {
	row := "(" + placeholders(width) + ")"

	for len(args) > 0 {
		n := min(len(args)/width, saveChunk)

		if _, err := s.DB.ExecContext(ctx, head+strings.TrimSuffix(strings.Repeat(row+", ", n), ", ")+tail, args[:n*width]...); err != nil {
			return err
		}

		args = args[n*width:]
	}

	return nil
}

// OpenServiceOutage is system: a service stopped answering. Writing the same
// start twice changes nothing.
func (s *Store) OpenServiceOutage(ctx context.Context, o ServiceOutage) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT IGNORE INTO private_outages (target_id, started_at, reason, code) VALUES (?, ?, ?, ?)`, o.ServiceID, T(o.StartedAt), o.Reason, o.Code)

	return err
}

// CloseServiceOutage is system: a service answers again, or with cut, its
// failure can no longer be followed.
func (s *Store) CloseServiceOutage(ctx context.Context, id uint64, at time.Time, cut bool) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE private_outages SET ended_at = GREATEST(?, started_at), cut = ? WHERE target_id = ? AND ended_at IS NULL`, T(at), cut, id)

	return err
}

// CutServiceOutages ends the open failures of the team's services among ids
// as the end of our watching.
func (s *Store) CutServiceOutages(ctx context.Context, teamID uint64, ids []uint64, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}

	_, err := s.DB.ExecContext(ctx,
		`UPDATE private_outages o JOIN private_targets p ON p.id = o.target_id
		 SET o.ended_at = GREATEST(?, o.started_at), o.cut = 1
		 WHERE p.team_id = ? AND o.ended_at IS NULL AND p.id IN (`+placeholders(len(ids))+`)`,
		append([]any{T(at), teamID}, anys(ids)...)...)

	return err
}

// ServiceDays lists the days of one of the team's services since a day,
// oldest first.
func (s *Store) ServiceDays(ctx context.Context, teamID, id uint64, since time.Time) ([]ServiceDay, error) {
	return s.serviceDays(ctx, `JOIN private_targets p ON p.id = d.target_id WHERE p.team_id = ? AND p.id = ? AND d.day >= ?`,
		teamID, id, since.UTC().Format(time.DateOnly))
}

// ServiceDaysOn is system: every service's counts of one day, for a runner
// that starts in the middle of it.
func (s *Store) ServiceDaysOn(ctx context.Context, day time.Time) ([]ServiceDay, error) {
	return s.serviceDays(ctx, `WHERE d.day = ?`, day.UTC().Format(time.DateOnly))
}

func (s *Store) serviceDays(ctx context.Context, where string, args ...any) ([]ServiceDay, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT d.target_id, d.day, d.checks, d.answered, d.no_reading, d.median_ms FROM private_days d `+where+` ORDER BY d.target_id, d.day`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ServiceDay

	for rows.Next() {
		var (
			d   ServiceDay
			day Time
		)

		if err := rows.Scan(&d.ServiceID, &day, &d.Checks, &d.Answered, &d.NoReading, &d.MedianMS); err != nil {
			return nil, err
		}

		d.Day = day.Time
		out = append(out, d)
	}

	return out, rows.Err()
}

// OpenServiceOutages is system: the services with a failure that is open.
func (s *Store) OpenServiceOutages(ctx context.Context) ([]uint64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT target_id FROM private_outages WHERE ended_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []uint64

	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}

		ids = append(ids, id)
	}

	return ids, rows.Err()
}

// ServiceOutages lists the failures of one of the team's services that were
// open at or after since, newest first, limit at most.
func (s *Store) ServiceOutages(ctx context.Context, teamID, id uint64, since time.Time, limit int) ([]ServiceOutage, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT o.id, o.target_id, o.started_at, o.ended_at, o.cut, o.reason, o.code
		 FROM private_outages o JOIN private_targets p ON p.id = o.target_id
		 WHERE p.team_id = ? AND p.id = ? AND (o.ended_at IS NULL OR o.ended_at >= ?)
		 ORDER BY o.started_at DESC, o.id DESC LIMIT ?`, teamID, id, T(since), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ServiceOutage

	for rows.Next() {
		var (
			o          ServiceOutage
			start, end Time
		)

		if err := rows.Scan(&o.ID, &o.ServiceID, &start, &end, &o.Cut, &o.Reason, &o.Code); err != nil {
			return nil, err
		}

		o.StartedAt, o.EndedAt = start.Time, end.Time
		out = append(out, o)
	}

	return out, rows.Err()
}

// PruneServices is system: it removes the days and the ended failures from
// before a time.
func (s *Store) PruneServices(ctx context.Context, before time.Time) error {
	var last sql.NullInt64
	if err := s.DB.QueryRowContext(ctx, `SELECT MAX(target_id) FROM private_days`).Scan(&last); err != nil {
		return err
	}

	// By service, some at a time: the rows are in that order, and the checks
	// write into the same table meanwhile.
	const part = 500

	for id := int64(0); id <= last.Int64; id += part {
		if _, err := s.DB.ExecContext(ctx, `DELETE FROM private_days WHERE target_id >= ? AND target_id < ? AND day < ?`,
			id, id+part, before.UTC().Format(time.DateOnly)); err != nil {
			return err
		}
	}

	_, err := s.DB.ExecContext(ctx, `DELETE FROM private_outages WHERE ended_at < ?`, T(before))

	return err
}

// ServicePicks is system: the channels picked for a service, for its alerts.
func (s *Store) ServicePicks(ctx context.Context, id uint64) ([]uint64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT channel_id FROM private_channels WHERE target_id = ? ORDER BY channel_id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []uint64

	for rows.Next() {
		var c uint64
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}

		out = append(out, c)
	}

	return out, rows.Err()
}

// OwnEmailsSince is system: how many emails about teams' own services went
// out on their own since a time: to one team, to the teams on Free, and to
// all. events are the alerts' event names.
func (s *Store) OwnEmailsSince(ctx context.Context, teamID uint64, since time.Time, events ...string) (team, free, all int, err error) {
	if len(events) == 0 {
		return 0, 0, 0, nil
	}

	args := []any{teamID, T(since), DeliverySent}
	for _, e := range events {
		args = append(args, e)
	}

	err = s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(d.team_id = ?), 0), COALESCE(SUM(t.plan = 'free'), 0), COUNT(*)
		 FROM alert_deliveries d JOIN alert_channels c ON c.id = d.channel_id JOIN teams t ON t.id = d.team_id
		 WHERE d.created_at >= ? AND d.status = ? AND c.kind = 'email' AND d.event IN (`+placeholders(len(events))+`)`,
		args...).Scan(&team, &free, &all)

	return team, free, all, err
}

// SiteOptOuts is system: the hosts whose owners asked us not to check them.
func (s *Store) SiteOptOuts(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT host FROM site_optouts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string

	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}

		out = append(out, h)
	}

	return out, rows.Err()
}

// TeamDomains is system: every domain a team has shown to be its own.
func (s *Store) TeamDomains(ctx context.Context) ([]TeamDomain, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT team_id, domain, proved_at FROM team_domains`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TeamDomain

	for rows.Next() {
		var (
			d  TeamDomain
			at Time
		)

		if err := rows.Scan(&d.TeamID, &d.Domain, &at); err != nil {
			return nil, err
		}

		d.ProvedAt = at.Time
		out = append(out, d)
	}

	return out, rows.Err()
}

// SaveTeamDomain records that a domain was just shown to be the team's.
func (s *Store) SaveTeamDomain(ctx context.Context, d TeamDomain) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO team_domains (team_id, domain, proved_at) VALUES (?, ?, ?) AS n ON DUPLICATE KEY UPDATE proved_at = n.proved_at`,
		d.TeamID, d.Domain, T(d.ProvedAt))

	return err
}

// DropTeamDomain forgets it.
func (s *Store) DropTeamDomain(ctx context.Context, teamID uint64, domain string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM team_domains WHERE team_id = ? AND domain = ?`, teamID, domain)

	return err
}
