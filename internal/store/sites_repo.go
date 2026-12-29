package store

import (
	"context"
	"strings"
	"time"
)

// The websites anyone may submit. They share no table with the private
// services of a team: a query for a public page cannot return a private row.

// Site is a row of sites.
type Site struct {
	ID         uint32
	Host       string // the name of its page
	CheckHost  string // the host that is asked, "www." included
	Source     string // SiteOwn or SiteOfficial
	StatusURL  string
	Format     string
	Fit        string
	Terms      string // the terms that decided, never the page's text
	State      uint8
	StateSince time.Time
	Fails      int
	ReviewedAt time.Time
	Name       string    // given by its owner or by a reviewer
	OwnerAt    time.Time // when somebody first showed that it is theirs
	Uses       []string  // slugs of the catalog's services its owner says it uses
	CreatedAt  time.Time
	OpenedOn   time.Time // the last day its page was open in a browser
	SweptOn    time.Time // the last day its name and robots.txt were looked at
	StoppedAt  time.Time
}

// Sources of a site's state.
const (
	SiteOwn      = "website"
	SiteOfficial = "official"
)

// SiteDay is a row of site_days: one UTC day of one site. Hours holds two
// bytes an hour, the checks and the answers.
type SiteDay struct {
	SiteID    uint32
	Day       time.Time
	Checks    int
	Answered  int
	NoReading int
	MedianMS  int // -1 for none
	Hours     []byte
}

// SiteOutage is a row of site_outages.
type SiteOutage struct {
	ID        uint64
	SiteID    uint32
	StartedAt time.Time
	EndedAt   time.Time // zero while it goes on
	Reason    string
}

// Why a site is on the review list.
const (
	ReviewFit    = "fit"
	ReviewHeld   = "held"
	ReviewReport = "report"
)

// SiteReview is a row of site_reviews. Verdict is "" until somebody, or the
// passing of time, has settled it.
type SiteReview struct {
	Host      string
	Why       string
	Said      string
	N         int
	CreatedAt time.Time
	ClosedAt  time.Time
	Verdict   string    // "yes", "no" or VerdictLapsed
	HeldFrom  time.Time // from when its wait is counted, where that is later
}

// VerdictLapsed is that of a name nobody showed to be theirs in time.
const VerdictLapsed = "lapsed"

// Who asked us not to check a site.
const (
	OptOutOwner  = "owner"
	OptOutRobots = "robots"
)

const siteCols = `id, host, check_host, source, status_url, format, fit, terms, state, state_since, fails, reviewed_at, name,
		 created_at, opened_on, swept_on, stopped_at, owner_at, uses`

// LoadSites reads every site. It runs at the start only.
func (s *Store) LoadSites(ctx context.Context) ([]Site, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+siteCols+` FROM sites ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Site

	for rows.Next() {
		var (
			v                                                        Site
			since, reviewed, created, opened, swept, stoppedT, owned Time
			uses                                                     string
		)

		if err := rows.Scan(&v.ID, &v.Host, &v.CheckHost, &v.Source, &v.StatusURL, &v.Format, &v.Fit, &v.Terms, &v.State, &since,
			&v.Fails, &reviewed, &v.Name, &created, &opened, &swept, &stoppedT, &owned, &uses); err != nil {
			return nil, err
		}

		v.StateSince, v.ReviewedAt, v.CreatedAt = since.Time, reviewed.Time, created.Time
		v.OpenedOn, v.SweptOn, v.StoppedAt = opened.Time, swept.Time, stoppedT.Time
		v.OwnerAt, v.Uses = owned.Time, strings.Fields(uses)
		out = append(out, v)
	}

	return out, rows.Err()
}

// nday writes an optional UTC day; the zero time becomes NULL.
func nday(t time.Time) any {
	if t.IsZero() {
		return nil
	}

	return t.UTC().Format(dayLayout)
}

// CreateSite adds a site and returns its ID. A host that has one already is
// an error: the unique key decides between two at once.
func (s *Store) CreateSite(ctx context.Context, v Site) (uint32, error) {
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO sites (host, check_host, source, status_url, format, fit, terms, state, state_since, fails, reviewed_at, name,
		   created_at, opened_on, swept_on, stopped_at, owner_at, uses)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.Host, v.CheckHost, v.Source, v.StatusURL, v.Format, v.Fit, v.Terms, v.State, T(v.StateSince), v.Fails, NT(v.ReviewedAt), v.Name,
		T(v.CreatedAt), nday(v.OpenedOn), nday(v.SweptOn), NT(v.StoppedAt), NT(v.OwnerAt),
		strings.Join(v.Uses, " "))
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()

	return uint32(id), err
}

// SaveSite writes what may change about a site.
func (s *Store) SaveSite(ctx context.Context, v Site) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE sites SET check_host = ?, source = ?, status_url = ?, format = ?, fit = ?, terms = ?, state = ?, state_since = ?, fails = ?,
		   reviewed_at = ?, name = ?, opened_on = ?, swept_on = ?, stopped_at = ?, owner_at = ?, uses = ?
		 WHERE id = ?`,
		v.CheckHost, v.Source, v.StatusURL, v.Format, v.Fit, v.Terms, v.State, T(v.StateSince), v.Fails,
		NT(v.ReviewedAt), v.Name, nday(v.OpenedOn), nday(v.SweptOn), NT(v.StoppedAt),
		NT(v.OwnerAt), strings.Join(v.Uses, " "), v.ID)

	return err
}

// DeleteSite removes a site with its days and its outages.
func (s *Store) DeleteSite(ctx context.Context, id uint32) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sites WHERE id = ?`, id)

	return err
}

const siteDayCols = `site_id, DATE_FORMAT(day, '%Y-%m-%d'), checks, answered, no_reading, COALESCE(median_ms, -1), hours`

func (s *Store) siteDays(ctx context.Context, where string, args ...any) ([]SiteDay, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+siteDayCols+` FROM site_days WHERE `+where+` ORDER BY site_id, day`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SiteDay

	for rows.Next() {
		var (
			d   SiteDay
			day string
		)

		if err := rows.Scan(&d.SiteID, &day, &d.Checks, &d.Answered, &d.NoReading, &d.MedianMS, &d.Hours); err != nil {
			return nil, err
		}

		if d.Day, err = time.Parse(dayLayout, day); err != nil {
			return nil, err
		}

		out = append(out, d)
	}

	return out, rows.Err()
}

// SiteDaysSince reads the days of every site from a day on.
func (s *Store) SiteDaysSince(ctx context.Context, from time.Time) ([]SiteDay, error) {
	return s.siteDays(ctx, `day >= ?`, from.UTC().Format(dayLayout))
}

// SiteDaysOf reads one site's days from a day on.
func (s *Store) SiteDaysOf(ctx context.Context, id uint32, from time.Time) ([]SiteDay, error) {
	return s.siteDays(ctx, `site_id = ? AND day >= ?`, id, from.UTC().Format(dayLayout))
}

// SaveSiteDays writes whole days: each row replaces what the day held.
func (s *Store) SaveSiteDays(ctx context.Context, days []SiteDay) error {
	args := make([]any, 0, len(days)*7)

	for _, d := range days {
		var median any
		if d.MedianMS >= 0 {
			median = d.MedianMS
		}

		args = append(args, d.SiteID, d.Day.UTC().Format(dayLayout), d.Checks, d.Answered, d.NoReading, median, d.Hours)
	}

	// IGNORE leaves out the days of a site removed a moment ago.
	return s.bulk(ctx, `INSERT IGNORE INTO site_days (site_id, day, checks, answered, no_reading, median_ms, hours) VALUES`, `(?,?,?,?,?,?,?)`,
		`AS new ON DUPLICATE KEY UPDATE checks = new.checks, answered = new.answered, no_reading = new.no_reading,
		   median_ms = new.median_ms, hours = new.hours`, args, 7)
}

func (s *Store) siteOutages(ctx context.Context, where string, args ...any) ([]SiteOutage, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, site_id, started_at, ended_at, reason FROM site_outages WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SiteOutage

	for rows.Next() {
		var (
			o              SiteOutage
			started, ended Time
		)

		if err := rows.Scan(&o.ID, &o.SiteID, &started, &ended, &o.Reason); err != nil {
			return nil, err
		}

		o.StartedAt, o.EndedAt = started.Time, ended.Time
		out = append(out, o)
	}

	return out, rows.Err()
}

// OpenSiteOutages reads the outages that go on, and those that ended since.
func (s *Store) OpenSiteOutages(ctx context.Context, since time.Time) ([]SiteOutage, error) {
	return s.siteOutages(ctx, `ended_at IS NULL OR ended_at >= ? ORDER BY id`, T(since))
}

// SiteOutagesOf reads one site's outages, the newest first, at most 100.
func (s *Store) SiteOutagesOf(ctx context.Context, id uint32, from time.Time) ([]SiteOutage, error) {
	return s.siteOutages(ctx, `site_id = ? AND (ended_at IS NULL OR ended_at >= ?) ORDER BY started_at DESC, id DESC LIMIT 100`, id, T(from))
}

// SitesWithOutage says which sites did not answer at least once.
func (s *Store) SitesWithOutage(ctx context.Context) (map[uint32]bool, error) {
	return s.siteIDs(ctx, `SELECT DISTINCT site_id FROM site_outages`)
}

func (s *Store) siteIDs(ctx context.Context, query string) (map[uint32]bool, error) {
	rows, err := s.DB.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[uint32]bool{}

	for rows.Next() {
		var id uint32
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}

		out[id] = true
	}

	return out, rows.Err()
}

// BeginSiteOutage records that a site stopped answering.
func (s *Store) BeginSiteOutage(ctx context.Context, id uint32, at time.Time, reason string) (uint64, error) {
	res, err := s.DB.ExecContext(ctx, `INSERT INTO site_outages (site_id, started_at, reason) VALUES (?, ?, ?)`, id, T(at), reason)
	if err != nil {
		return 0, err
	}

	n, err := res.LastInsertId()

	return uint64(n), err
}

// WorsenSiteOutage records that a status page reports something worse now.
func (s *Store) WorsenSiteOutage(ctx context.Context, outage uint64, reason string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE site_outages SET reason = ? WHERE id = ? AND ended_at IS NULL`, reason, outage)

	return err
}

// EndSiteOutage records that it answers again, or that we can no longer tell.
func (s *Store) EndSiteOutage(ctx context.Context, outage uint64, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE site_outages SET ended_at = ? WHERE id = ? AND ended_at IS NULL`, T(at), outage)

	return err
}

// SiteReviews reads the review list, settled entries included.
func (s *Store) SiteReviews(ctx context.Context) ([]SiteReview, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT host, why, said, n, created_at, closed_at, COALESCE(verdict, ''), held_from FROM site_reviews ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SiteReview

	for rows.Next() {
		var (
			r                     SiteReview
			created, closed, held Time
		)

		if err := rows.Scan(&r.Host, &r.Why, &r.Said, &r.N, &created, &closed, &r.Verdict, &held); err != nil {
			return nil, err
		}

		r.CreatedAt, r.ClosedAt, r.HeldFrom = created.Time, closed.Time, held.Time
		out = append(out, r)
	}

	return out, rows.Err()
}

// AskSiteReview puts a host on the review list, or counts one more who asked.
// A settled entry is opened again.
func (s *Store) AskSiteReview(ctx context.Context, host, why, said string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO site_reviews (host, why, said, n, created_at) VALUES (?, ?, ?, 1, ?) AS new
		 ON DUPLICATE KEY UPDATE n = site_reviews.n + 1, said = new.said,
		   created_at = IF(site_reviews.closed_at IS NULL, site_reviews.created_at, new.created_at), closed_at = NULL, verdict = NULL`,
		host, why, said, T(now))

	return err
}

// SettleSiteReview closes an entry with a verdict, making it where there was
// none, so that what was decided is remembered.
func (s *Store) SettleSiteReview(ctx context.Context, host, why, verdict string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO site_reviews (host, why, said, n, created_at, closed_at, verdict) VALUES (?, ?, '', 0, ?, ?, ?) AS new
		 ON DUPLICATE KEY UPDATE closed_at = new.closed_at, verdict = new.verdict`,
		host, why, T(now), T(now), verdict)

	return err
}

// LapseSiteReview closes an open entry as lapsed, if it still says what it
// did. It reports whether it closed it.
func (s *Store) LapseSiteReview(ctx context.Context, host, why, said string, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`UPDATE site_reviews SET closed_at = ?, verdict = ? WHERE host = ? AND why = ? AND said = ? AND closed_at IS NULL`,
		T(now), VerdictLapsed, host, why, said))
}

// ForgetSiteReviews removes the entries of these kinds that the review list
// holds on a host.
func (s *Store) ForgetSiteReviews(ctx context.Context, host string, whys ...string) error {
	if len(whys) == 0 {
		return nil
	}

	args := []any{host}
	for _, w := range whys {
		args = append(args, w)
	}

	_, err := s.DB.ExecContext(ctx, `DELETE FROM site_reviews WHERE host = ? AND why IN (?`+strings.Repeat(`, ?`, len(whys)-1)+`)`, args...)

	return err
}

// ForgetSiteClaim removes the entry of a host that somebody said fits, unless
// it says keep.
func (s *Store) ForgetSiteClaim(ctx context.Context, host, keep string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM site_reviews WHERE host = ? AND why = ? AND said <> ?`, host, ReviewFit, keep)

	return err
}

// SiteFits reads the domains a review found to fit.
func (s *Store) SiteFits(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT domain FROM site_fit`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string

	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}

		out = append(out, d)
	}

	return out, rows.Err()
}

// AddSiteFit remembers that a domain fits.
func (s *Store) AddSiteFit(ctx context.Context, domain string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `INSERT IGNORE INTO site_fit (domain, created_at) VALUES (?, ?)`, domain, T(now))

	return err
}

// RemoveSiteFit forgets that a domain fits.
func (s *Store) RemoveSiteFit(ctx context.Context, domain string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM site_fit WHERE domain = ?`, domain)

	return err
}

// SiteNos reads who asked us not to check their site, and how.
func (s *Store) SiteNos(ctx context.Context) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT host, how FROM site_optouts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]string{}

	for rows.Next() {
		var host, how string
		if err := rows.Scan(&host, &how); err != nil {
			return nil, err
		}

		out[host] = how
	}

	return out, rows.Err()
}

// AddSiteNo records an owner's no. An owner's own word is not replaced by
// what a robots.txt says.
func (s *Store) AddSiteNo(ctx context.Context, host, how string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO site_optouts (host, how, created_at) VALUES (?, ?, ?) AS new
		 ON DUPLICATE KEY UPDATE how = IF(site_optouts.how = 'owner', 'owner', new.how)`, host, how, T(now))

	return err
}

// RemoveSiteNo takes a no back.
func (s *Store) RemoveSiteNo(ctx context.Context, host string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM site_optouts WHERE host = ?`, host)

	return err
}

// PruneSites deletes the days and the outages no page shows any more.
func (s *Store) PruneSites(ctx context.Context, now time.Time, days int) error {
	from := now.UTC().Add(-time.Duration(days) * 24 * time.Hour)

	if _, err := s.DB.ExecContext(ctx, `DELETE FROM site_days WHERE day < ?`, from.Format(dayLayout)); err != nil {
		return err
	}

	_, err := s.DB.ExecContext(ctx, `DELETE FROM site_outages WHERE ended_at < ?`, T(from))

	return err
}
