package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/sched"
	"github.com/opensi-health/opensi-health/internal/status"
)

// chunk is how many rows go into one multi-row statement.
const chunk = 500

// bulk runs one multi-row INSERT per chunk of rows. head ends with "VALUES",
// row is the placeholder group for one row, tail is the ON DUPLICATE clause.
func (s *Store) bulk(ctx context.Context, head, row, tail string, args []any, perRow int) error {
	for start := 0; start < len(args); start += chunk * perRow {
		end := min(start+chunk*perRow, len(args))
		n := (end - start) / perRow

		q := head + " " + strings.TrimSuffix(strings.Repeat(row+",", n), ",") + " " + tail
		if _, err := s.DB.ExecContext(ctx, q, args[start:end]...); err != nil {
			return err
		}
	}

	return nil
}

// SyncCatalog makes the services and monitors tables match the catalog.
// Rows that left the catalog are disabled rather than deleted, so their
// history stays attributable.
func (s *Store) SyncCatalog(ctx context.Context, b *config.Bundle) error {
	var svc, mon []any

	for _, sv := range b.Catalog.Services {
		svc = append(svc, sv.ID, sv.Slug, sv.Name, string(sv.Category), sv.OfficialPage())

		for _, m := range sv.Monitors {
			tier := m.Tier
			if m.Mode != catalog.ModeInference {
				tier = m.Mode
			}

			mon = append(mon, m.ID, sv.ID, m.Kind, m.Target, tier, int(b.Interval(m)/time.Second))
		}
	}

	if _, err := s.DB.ExecContext(ctx, `UPDATE monitors SET enabled = 0`); err != nil {
		return err
	}

	if _, err := s.DB.ExecContext(ctx, `UPDATE services SET enabled = 0`); err != nil {
		return err
	}

	if err := s.bulk(ctx,
		`INSERT INTO services (id, slug, name, category, official_url, enabled) VALUES`, `(?,?,?,?,?,1)`,
		`AS new ON DUPLICATE KEY UPDATE slug = new.slug, name = new.name, category = new.category,
		 official_url = new.official_url, enabled = 1`, svc, 5); err != nil {
		return fmt.Errorf("sync services: %w", err)
	}

	if err := s.bulk(ctx,
		`INSERT INTO monitors (id, service_id, kind, target, tier, every_s, enabled) VALUES`, `(?,?,?,?,?,?,1)`,
		`AS new ON DUPLICATE KEY UPDATE service_id = new.service_id, kind = new.kind, target = new.target,
		 tier = new.tier, every_s = new.every_s, enabled = 1`, mon, 6); err != nil {
		return fmt.Errorf("sync monitors: %w", err)
	}

	return nil
}

// --- probes and rollups ------------------------------------------------------

func ms16(d time.Duration) uint16 {
	v := d.Milliseconds()
	if v > 65535 {
		return 65535
	}

	if v < 0 {
		return 0
	}

	return uint16(v)
}

// regionCol is a region as probes.region, a CHAR(3), holds it.
func regionCol(region string) string {
	if len(region) > 3 {
		return region[:3]
	}

	return region
}

// InsertProbes writes raw results in multi-row batches. A duplicate (same
// monitor, time and region) is ignored, so a retried flush is harmless.
func (s *Store) InsertProbes(ctx context.Context, rs []probe.Result) error {
	args := make([]any, 0, len(rs)*7)

	for i := range rs {
		r := &rs[i]

		var ttft any
		if r.TTFT > 0 {
			ttft = ms16(r.TTFT)
		}

		args = append(args, r.MonitorID, T(r.At), regionCol(r.Region), uint8(r.Class), ttft, ms16(r.Total), r.HTTP)
	}

	return s.bulk(ctx,
		`INSERT IGNORE INTO probes (monitor_id, at, region, class, ttft_ms, total_ms, http) VALUES`,
		`(?,?,?,?,?,?,?)`, ``, args, 7)
}

// Rollup is one row of the rollups table.
type Rollup struct {
	Monitor uint32
	Grain   string
	engine.Bucket
}

// UpsertRollups writes rollup rows, replacing any row for the same bucket.
func (s *Store) UpsertRollups(ctx context.Context, rows []Rollup) error {
	args := make([]any, 0, len(rows)*10)

	for _, r := range rows {
		var p50, p95 any
		if r.P95 > 0 {
			p50, p95 = r.P50, r.P95
		}

		args = append(args, r.Monitor, r.Grain, T(r.At), r.N, r.OK, p50, p95, r.T50, r.T95, r.T99)
	}

	return s.bulk(ctx,
		`INSERT INTO rollups (monitor_id, grain, bucket, n, ok, ttft_p50_ms, ttft_p95_ms, total_p50_ms, total_p95_ms, total_p99_ms) VALUES`,
		`(?,?,?,?,?,?,?,?,?,?)`,
		`AS new ON DUPLICATE KEY UPDATE n = new.n, ok = new.ok, ttft_p50_ms = new.ttft_p50_ms, ttft_p95_ms = new.ttft_p95_ms,
		 total_p50_ms = new.total_p50_ms, total_p95_ms = new.total_p95_ms, total_p99_ms = new.total_p99_ms`, args, 10)
}

// MinuteRollups groups results by monitor and minute and computes the
// percentiles in Go. Results where the failure was ours are left out. For an
// official monitor "ok" means the vendor's page said operational.
func MinuteRollups(rs []probe.Result) []Rollup {
	type key struct {
		m uint32
		t int64
	}

	type acc struct {
		n, ok  uint32
		ttft   []time.Duration
		totals []time.Duration
	}

	by := map[key]*acc{}

	for i := range rs {
		r := &rs[i]
		if r.Class.Ours() {
			continue
		}

		k := key{r.MonitorID, r.At.UTC().Truncate(time.Minute).Unix()}

		a := by[k]
		if a == nil {
			a = &acc{}
			by[k] = a
		}

		if r.Official != nil {
			a.n++

			if r.Official.State == probe.OfficialOperational {
				a.ok++
			}

			continue
		}

		a.n++
		a.totals = append(a.totals, r.Total)

		if r.Class == probe.OK {
			a.ok++

			if r.TTFT > 0 {
				a.ttft = append(a.ttft, r.TTFT)
			}
		}
	}

	out := make([]Rollup, 0, len(by))

	for k, a := range by {
		b := engine.Bucket{At: time.Unix(k.t, 0).UTC(), N: a.n, OK: a.ok}

		if len(a.ttft) > 0 {
			b.P50 = uint32(engine.Percentile(a.ttft, 0.50).Milliseconds())
			b.P95 = uint32(engine.Percentile(a.ttft, 0.95).Milliseconds())
		}

		if len(a.totals) > 0 {
			b.T50 = uint32(engine.Percentile(a.totals, 0.50).Milliseconds())
			b.T95 = uint32(engine.Percentile(a.totals, 0.95).Milliseconds())
			b.T99 = uint32(engine.Percentile(a.totals, 0.99).Milliseconds())
		}

		out = append(out, Rollup{Monitor: k.m, Grain: engine.Grain1m, Bucket: b})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Monitor != out[j].Monitor {
			return out[i].Monitor < out[j].Monitor
		}

		return out[i].At.Before(out[j].At)
	})

	return out
}

// PruneRollups drops rollups past what the pages and plans can ever show.
func (s *Store) PruneRollups(ctx context.Context, now time.Time) error {
	for grain, keep := range map[string]time.Duration{
		engine.Grain1m: 3 * 24 * time.Hour, engine.Grain1h: 40 * 24 * time.Hour, engine.Grain1d: 400 * 24 * time.Hour,
	} {
		if _, err := s.DB.ExecContext(ctx, `DELETE FROM rollups WHERE grain = ? AND bucket < ?`, grain, T(now.Add(-keep))); err != nil {
			return err
		}
	}

	return nil
}

// LoadHistory fills the in-memory history: minutes for a day, hours for 30
// days, days for 90. It runs at boot, never on a request.
func (s *Store) LoadHistory(ctx context.Context, h *engine.History, now time.Time) (int, error) {
	n := 0

	for grain, span := range map[string]time.Duration{
		engine.Grain1m: 24 * time.Hour, engine.Grain1h: 30 * 24 * time.Hour, engine.Grain1d: engine.DaySlots * 24 * time.Hour,
	} {
		rows, err := s.DB.QueryContext(ctx, `
			SELECT monitor_id, bucket, n, ok, COALESCE(ttft_p50_ms, 0), COALESCE(ttft_p95_ms, 0), total_p50_ms, total_p95_ms, total_p99_ms
			  FROM rollups WHERE grain = ? AND bucket >= ?`, grain, T(now.Add(-span)))
		if err != nil {
			return n, err
		}

		for rows.Next() {
			var (
				id uint32
				at Time
				b  engine.Bucket
			)

			if err := rows.Scan(&id, &at, &b.N, &b.OK, &b.P50, &b.P95, &b.T50, &b.T95, &b.T99); err != nil {
				rows.Close()
				return n, err
			}

			b.At = at.Time
			h.Load(id, grain, b)
			n++
		}

		if err := rows.Err(); err != nil {
			rows.Close()
			return n, err
		}

		rows.Close()
	}

	return n, nil
}

// Baselines returns the 7-day p95 TTFT per monitor.
func (s *Store) Baselines(ctx context.Context, now time.Time) (map[uint32]time.Duration, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT monitor_id, ROUND(SUM(ttft_p95_ms * ok) / SUM(ok))
		  FROM rollups
		 WHERE grain = '1h' AND bucket >= ? AND ttft_p95_ms IS NOT NULL AND ok > 0
		 GROUP BY monitor_id`, T(now.Add(-7*24*time.Hour)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[uint32]time.Duration{}

	for rows.Next() {
		var (
			id uint32
			ms float64
		)

		if err := rows.Scan(&id, &ms); err != nil {
			return nil, err
		}

		out[id] = time.Duration(ms) * time.Millisecond
	}

	return out, rows.Err()
}

// Metrics returns rollups of one monitor for the data API.
func (s *Store) Metrics(ctx context.Context, monitor uint32, grain string, from, to time.Time, limit int) ([]engine.Bucket, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT bucket, n, ok, COALESCE(ttft_p50_ms, 0), COALESCE(ttft_p95_ms, 0), total_p50_ms, total_p95_ms, total_p99_ms
		  FROM rollups WHERE monitor_id = ? AND grain = ? AND bucket >= ? AND bucket < ?
		 ORDER BY bucket LIMIT ?`, monitor, grain, T(from), T(to), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []engine.Bucket

	for rows.Next() {
		var (
			at Time
			b  engine.Bucket
		)

		if err := rows.Scan(&at, &b.N, &b.OK, &b.P50, &b.P95, &b.T50, &b.T95, &b.T99); err != nil {
			return nil, err
		}

		b.At = at.Time
		out = append(out, b)
	}

	return out, rows.Err()
}

// --- partitions --------------------------------------------------------------

func partName(day time.Time) string { return "p" + day.UTC().Format("20060102") }

// Partitions lists the day partitions of probes (without the catch-all).
func (s *Store) Partitions(ctx context.Context) ([]time.Time, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT PARTITION_NAME FROM information_schema.PARTITIONS
		 WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'probes' AND PARTITION_NAME IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []time.Time

	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}

		if d, err := time.ParseInLocation("p20060102", name, time.UTC); err == nil {
			out = append(out, d)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })

	return out, rows.Err()
}

// EnsurePartitions creates one partition per day in [from, to] by splitting
// the catch-all. Only days after the newest existing partition can be added,
// which is all the daily cron ever needs.
func (s *Store) EnsurePartitions(ctx context.Context, from, to time.Time) (int, error) {
	have, err := s.Partitions(ctx)
	if err != nil {
		return 0, err
	}

	start := from.UTC().Truncate(24 * time.Hour)
	if len(have) > 0 {
		if next := have[len(have)-1].Add(24 * time.Hour); next.After(start) {
			start = next
		}
	}

	var parts []string

	for d := start; !d.After(to.UTC().Truncate(24 * time.Hour)); d = d.Add(24 * time.Hour) {
		parts = append(parts, fmt.Sprintf("PARTITION %s VALUES LESS THAN (TO_DAYS('%s'))",
			partName(d), d.Add(24*time.Hour).Format("2006-01-02")))
	}

	if len(parts) == 0 {
		return 0, nil
	}

	// Names and dates are built from time values, never from input.
	q := "ALTER TABLE probes REORGANIZE PARTITION pmax INTO (" + strings.Join(parts, ", ") +
		", PARTITION pmax VALUES LESS THAN MAXVALUE)"

	if _, err := s.DB.ExecContext(ctx, q); err != nil {
		return 0, err
	}

	return len(parts), nil
}

// DropPartitions drops the day partitions older than keep days. Dropping a
// partition is a metadata operation: retention never scans rows.
func (s *Store) DropPartitions(ctx context.Context, now time.Time, keepDays int) (int, error) {
	have, err := s.Partitions(ctx)
	if err != nil {
		return 0, err
	}

	cutoff := now.UTC().Truncate(24 * time.Hour).Add(-time.Duration(keepDays) * 24 * time.Hour)

	var names []string

	for _, d := range have {
		if d.Before(cutoff) {
			names = append(names, partName(d))
		}
	}

	if len(names) == 0 {
		return 0, nil
	}

	if _, err := s.DB.ExecContext(ctx, "ALTER TABLE probes DROP PARTITION "+strings.Join(names, ", ")); err != nil {
		return 0, err
	}

	return len(names), nil
}

// --- incidents ---------------------------------------------------------------

// cut shortens s to at most n bytes for a VARCHAR column. Cutting bytes can
// split a character, and MySQL refuses the half that is left ("Data too long"
// or "Incorrect string value"): the row would never be written.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return strings.ToValidUTF8(s[:n], "")
}

// SaveIncident inserts or updates an incident.
func (s *Store) SaveIncident(ctx context.Context, inc *incident.Incident) error {
	detail, err := json.Marshal(inc.Detail)
	if err != nil {
		return err
	}

	summary := cut(inc.Summary, 500)

	_, err = s.DB.ExecContext(ctx, `
		INSERT INTO incidents (id, service_id, severity, started_at, resolved_at, official_started_at, summary, affected)
		VALUES (?,?,?,?,?,?,?,?) AS new
		ON DUPLICATE KEY UPDATE severity = new.severity, resolved_at = new.resolved_at,
		   official_started_at = new.official_started_at, summary = new.summary, affected = new.affected`,
		inc.ID, inc.ServiceID, uint8(inc.Severity), T(inc.StartedAt), NT(inc.ResolvedAt), NT(inc.OfficialStartedAt),
		summary, string(detail))

	return err
}

// Incidents returns incidents that started in [from, to), newest first, plus
// every open one. service 0 means all services.
func (s *Store) Incidents(ctx context.Context, c *catalog.Catalog, service uint32, from, to time.Time, limit int) ([]incident.Incident, error) {
	out, _, err := s.incidents(ctx, c, service, from, to, limit)

	return out, err
}

// IncidentsWithout is Incidents with those skip reports left out. They take
// no place in the limit: when they leave the list short and more rows may
// follow, a longer one is read.
func (s *Store) IncidentsWithout(ctx context.Context, c *catalog.Catalog, service uint32, from, to time.Time, limit int,
	skip func(incident.Incident) bool,
) ([]incident.Incident, error) {
	for n := limit; ; n *= 4 {
		list, read, err := s.incidents(ctx, c, service, from, to, n)
		if err != nil {
			return nil, err
		}

		list = slices.DeleteFunc(list, skip)
		if len(list) >= limit || read < n {
			return list[:min(len(list), limit)], nil
		}
	}
}

// incidents also returns how many rows were read, those left out included.
func (s *Store) incidents(ctx context.Context, c *catalog.Catalog, service uint32, from, to time.Time, limit int) ([]incident.Incident, int, error) {
	q := `SELECT id, service_id, severity, started_at, resolved_at, official_started_at, summary, affected
	        FROM incidents WHERE ((started_at >= ? AND started_at < ?) OR resolved_at IS NULL)`
	args := []any{T(from), T(to)}

	if service != 0 {
		q += ` AND service_id = ?`
		args = append(args, service)
	}

	q += ` ORDER BY started_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var (
		out  []incident.Incident
		read int
	)

	for rows.Next() {
		read++

		var (
			inc               incident.Incident
			sev               uint8
			started, res, off Time
			detail            []byte
		)

		if err := rows.Scan(&inc.ID, &inc.ServiceID, &sev, &started, &res, &off, &inc.Summary, &detail); err != nil {
			return nil, 0, err
		}

		inc.Severity, inc.StartedAt, inc.ResolvedAt, inc.OfficialStartedAt = status.Status(sev), started.Time, res.Time, off.Time
		inc.Current = inc.Severity

		if !inc.Open() {
			inc.Current = status.Operational
		}

		_ = json.Unmarshal(detail, &inc.Detail)

		if sv := c.ServiceByID(inc.ServiceID); sv != nil {
			inc.Service, inc.ServiceName = sv.Slug, sv.Name
		} else {
			continue // the service left the catalog
		}

		out = append(out, inc)
	}

	return out, read, rows.Err()
}

// SaveOfficialEvent records a vendor incident. The (service, started) pair is
// unique, so polling the same incident again only updates it.
func (s *Store) SaveOfficialEvent(ctx context.Context, service, state, title string, started, resolved time.Time) error {
	title = cut(title, 250)

	_, err := s.DB.ExecContext(ctx, `
		INSERT INTO official_events (service, state, title, started, resolved) VALUES (?,?,?,?,?) AS new
		ON DUPLICATE KEY UPDATE state = new.state, title = new.title, resolved = new.resolved`,
		service, state, title, T(started), NT(resolved))

	return err
}

// ResolveOtherOfficialEvents closes a service's open vendor incidents but the
// one that started at the given time. A status page is stored by the incident
// it names now: without this, one that ended while another was still open
// stayed open here, and a restart took it for what the page says.
func (s *Store) ResolveOtherOfficialEvents(ctx context.Context, service string, started, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE official_events SET resolved = ? WHERE service = ? AND resolved IS NULL AND started <> ?`,
		T(at), service, T(started))

	return err
}

// ResolveOfficialEvents closes a service's open vendor incidents.
func (s *Store) ResolveOfficialEvents(ctx context.Context, service string, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE official_events SET resolved = ? WHERE service = ? AND resolved IS NULL`, T(at), service)

	return err
}

// --- crowd and spend ---------------------------------------------------------

// SaveCrowd writes report counts. Only counts are stored, never an IP.
func (s *Store) SaveCrowd(ctx context.Context, rows []engine.CrowdRow) error {
	args := make([]any, 0, len(rows)*3)
	for _, r := range rows {
		args = append(args, r.Service, T(r.Bucket), r.N)
	}

	return s.bulk(ctx, `INSERT INTO crowd_reports (service_id, bucket, n) VALUES`, `(?,?,?)`,
		`AS new ON DUPLICATE KEY UPDATE n = new.n`, args, 3)
}

// LoadCrowd restores the last 8 days of report counts.
func (s *Store) LoadCrowd(ctx context.Context, c *engine.Crowd, now time.Time) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT service_id, bucket, n FROM crowd_reports WHERE bucket >= ?`, T(now.Add(-8*24*time.Hour)))
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id uint32
			at Time
			n  uint32
		)

		if err := rows.Scan(&id, &at, &n); err != nil {
			return err
		}

		c.Load(id, at.Time, n)
	}

	return rows.Err()
}

// microUSD rounds up to the column's six decimals, so that a restart never
// reads back less than was spent. The small term keeps a value that is
// already whole from going up by one through floating point.
func microUSD(usd float64) float64 { return math.Ceil(usd*1e6-1e-6) / 1e6 }

// SaveSpend writes today's spend rows as absolute values.
func (s *Store) SaveSpend(ctx context.Context, rows []sched.Spend) error {
	args := make([]any, 0, len(rows)*5)
	for _, r := range rows {
		args = append(args, r.Day, r.Service, r.Kind, r.Calls, microUSD(r.USD))
	}

	return s.bulk(ctx, `INSERT INTO spend_daily (day, service_id, kind, calls, usd) VALUES`, `(?,?,?,?,?)`,
		`AS new ON DUPLICATE KEY UPDATE calls = new.calls, usd = new.usd`, args, 5)
}

// Spend returns spend rows since a day, newest day first.
func (s *Store) Spend(ctx context.Context, since time.Time) ([]sched.Spend, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT DATE_FORMAT(day, '%Y-%m-%d'), service_id, kind, calls, usd FROM spend_daily
		 WHERE day >= ? ORDER BY day DESC, usd DESC`, since.UTC().Format("2006-01-02"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []sched.Spend

	for rows.Next() {
		var r sched.Spend
		if err := rows.Scan(&r.Day, &r.Service, &r.Kind, &r.Calls, &r.USD); err != nil {
			return nil, err
		}

		out = append(out, r)
	}

	return out, rows.Err()
}

// SaveContribution stores an offer made on /contribute.
func (s *Store) SaveContribution(ctx context.Context, kind, email, provider, note string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO contributions (kind, email, provider, note, created_at) VALUES (?,?,?,?,?)`,
		kind, email, provider, note, T(now))

	return err
}

// SaveSuggestion stores a "Suggest a service" submission.
func (s *Store) SaveSuggestion(ctx context.Context, name, url string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO suggestions (name, url, created_at) VALUES (?,?,?)`, name, url, T(now))

	return err
}
