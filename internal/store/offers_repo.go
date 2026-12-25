package store

import (
	"context"
	"database/sql"
	"time"
)

// Offer is a row of offers: a lower price of Pro for those who start within
// its days. A time that is NULL is zero.
type Offer struct {
	ID   uint64
	Name string
	Code string // "" is an offer to everybody

	Month, Year int // whole US dollars before tax
	StartsAt    time.Time
	EndsAt      time.Time // the midnight after its last day
	KeepYears   int       // how long a buyer keeps the price; 0 as long as they stay subscribed
	MaxBuyers   int       // 0 is no limit

	// Set when it is turned on.
	FullMonth, FullYear int
	Mode                string // test or live
	MonthCode, MonthRef string
	YearCode, YearRef   string

	CreatedAt time.Time
	OnAt      time.Time
	StoppedAt time.Time

	Buyers int // subscriptions that started through it
}

// SoldPrice is a row of subscription_prices.
type SoldPrice struct {
	Provider, ExternalID string
	OfferID              uint64
	USD                  int
	Yearly               bool
	KeepYears            int
	FullUSD              int
	SoldAt               time.Time
}

const offerCols = `o.id, o.name, o.code, o.month_usd, o.year_usd, o.starts_at, o.ends_at, o.keep_years, o.max_buyers, o.full_month, o.full_year,
	o.mode, o.month_code, o.month_ref, o.year_code, o.year_ref, o.created_at, o.on_at, o.stopped_at,
	(SELECT COUNT(*) FROM subscription_prices p WHERE p.offer_id = o.id)`

func scanOffer(row scanner) (Offer, error) {
	var (
		o                                Offer
		starts, ends, created, on, stopp Time
	)

	err := row.Scan(&o.ID, &o.Name, &o.Code, &o.Month, &o.Year, &starts, &ends, &o.KeepYears, &o.MaxBuyers, &o.FullMonth, &o.FullYear,
		&o.Mode, &o.MonthCode, &o.MonthRef, &o.YearCode, &o.YearRef, &created, &on, &stopp, &o.Buyers)
	o.StartsAt, o.EndsAt, o.CreatedAt, o.OnAt, o.StoppedAt = starts.Time, ends.Time, created.Time, on.Time, stopp.Time

	return o, err
}

// Offers lists the newest offers, drafts and old ones too.
func (s *Store) Offers(ctx context.Context, limit int) ([]Offer, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+offerCols+` FROM offers o ORDER BY o.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}

	return scanOffers(rows)
}

func scanOffers(rows *sql.Rows) ([]Offer, error) {
	defer rows.Close()

	var out []Offer

	for rows.Next() {
		o, err := scanOffer(rows)
		if err != nil {
			return nil, err
		}

		out = append(out, o)
	}

	return out, rows.Err()
}

// OfferByID reads one.
func (s *Store) OfferByID(ctx context.Context, id uint64) (Offer, bool, error) {
	o, err := scanOffer(s.DB.QueryRowContext(ctx, `SELECT `+offerCols+` FROM offers o WHERE o.id = ?`, id))
	ok, err := found(err)

	return o, ok, err
}

// CreateOffer stores a draft.
func (s *Store) CreateOffer(ctx context.Context, o Offer, now time.Time) (uint64, error) {
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO offers (name, code, month_usd, year_usd, starts_at, ends_at, keep_years, max_buyers, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.Name, o.Code, o.Month, o.Year, NT(o.StartsAt), NT(o.EndsAt), o.KeepYears, o.MaxBuyers, T(now))
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()

	return uint64(id), err
}

// ChangeOffer writes a draft again. One that was turned on is what people were
// told, and stays as it is: then this reports false.
func (s *Store) ChangeOffer(ctx context.Context, o Offer) (bool, error) {
	var there uint64

	// Asked for first: an update to what is there already affects no row.
	ok, err := found(s.DB.QueryRowContext(ctx, `SELECT id FROM offers WHERE id = ? AND on_at IS NULL`, o.ID).Scan(&there))
	if err != nil || !ok {
		return false, err
	}

	_, err = s.DB.ExecContext(ctx,
		`UPDATE offers SET name = ?, code = ?, month_usd = ?, year_usd = ?, starts_at = ?, ends_at = ?, keep_years = ?, max_buyers = ?
		 WHERE id = ? AND on_at IS NULL`,
		o.Name, o.Code, o.Month, o.Year, NT(o.StartsAt), NT(o.EndsAt), o.KeepYears, o.MaxBuyers, o.ID)

	return err == nil, err
}

// DeleteOffer removes a draft. One that was turned on stays in the list.
func (s *Store) DeleteOffer(ctx context.Context, id uint64) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `DELETE FROM offers WHERE id = ? AND on_at IS NULL`, id))
}

// TurnOnOffer opens a draft, exactly as it was read: with a draft that was
// changed, or turned on by somebody else, meanwhile it reports false. may is
// asked with the offers there are, and no other one is turned on between its
// answer and the change: the row of the lowest price is held for that long.
func (s *Store) TurnOnOffer(ctx context.Context, o Offer, now time.Time, limit int, may func([]Offer) error) (ok bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var id int
		if err := tx.QueryRowContext(ctx, `SELECT id FROM offer_floor WHERE id = 1 FOR UPDATE`).Scan(&id); err != nil {
			return err
		}

		rows, err := tx.QueryContext(ctx, `SELECT `+offerCols+` FROM offers o ORDER BY o.id DESC LIMIT ? FOR SHARE`, limit)
		if err != nil {
			return err
		}

		all, err := scanOffers(rows)
		if err != nil {
			return err
		}

		if err := may(all); err != nil {
			return err
		}

		ok, err = affected(tx.ExecContext(ctx,
			`UPDATE offers SET on_at = ?, full_month = ?, full_year = ?, mode = ?, month_code = ?, month_ref = ?, year_code = ?, year_ref = ?
			 WHERE id = ? AND on_at IS NULL AND code = ? AND month_usd = ? AND year_usd = ? AND starts_at = ? AND ends_at = ? AND keep_years = ? AND max_buyers = ?`,
			T(now), o.FullMonth, o.FullYear, o.Mode, o.MonthCode, o.MonthRef, o.YearCode, o.YearRef,
			o.ID, o.Code, o.Month, o.Year, T(o.StartsAt), T(o.EndsAt), o.KeepYears, o.MaxBuyers))

		return err
	})

	return ok && err == nil, err
}

// StopOffer closes one that is on, before its end.
func (s *Store) StopOffer(ctx context.Context, id uint64, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`UPDATE offers SET stopped_at = ? WHERE id = ? AND on_at IS NOT NULL AND stopped_at IS NULL AND ends_at > ?`, T(now), id, T(now)))
}

// OfferFloor reads the least that Pro is sold for, in whole dollars.
func (s *Store) OfferFloor(ctx context.Context) (month, year int, ok bool, err error) {
	ok, err = found(s.DB.QueryRowContext(ctx, `SELECT month_usd, year_usd FROM offer_floor WHERE id = 1`).Scan(&month, &year))

	return month, year, ok, err
}

// ChangeOfferFloor sets it, from the prices that were read (a month, a year) to
// others. It reports false when they changed meanwhile, and when an offer that
// is turned on and not over is below the new ones.
func (s *Store) ChangeOfferFloor(ctx context.Context, was, to [2]int, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx,
		`UPDATE offer_floor SET month_usd = ?, year_usd = ?, changed_at = ? WHERE id = 1 AND month_usd = ? AND year_usd = ?
		 AND NOT EXISTS (SELECT 1 FROM offers WHERE on_at IS NOT NULL AND stopped_at IS NULL AND ends_at > ? AND (month_usd < ? OR year_usd < ?))`,
		to[0], to[1], T(now), was[0], was[1], T(now), to[0], to[1]))
}

// KeepSoldPrice stores what a subscription was sold for. The first word
// stands: every later event of the subscription repeats it. A change between
// monthly and yearly is written, with the price it then has.
func (s *Store) KeepSoldPrice(ctx context.Context, p SoldPrice) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO subscription_prices (provider, external_id, offer_id, usd, yearly, keep_years, full_usd, sold_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON DUPLICATE KEY UPDATE usd = ?, yearly = ?, keep_years = ?, full_usd = ?`,
		p.Provider, p.ExternalID, p.OfferID, p.USD, p.Yearly, p.KeepYears, p.FullUSD, T(p.SoldAt),
		p.USD, p.Yearly, p.KeepYears, p.FullUSD)

	return err
}

// SoldPriceOf reads what a subscription was sold for.
func (s *Store) SoldPriceOf(ctx context.Context, provider, externalID string) (SoldPrice, bool, error) {
	p := SoldPrice{Provider: provider, ExternalID: externalID}

	var sold Time

	ok, err := found(s.DB.QueryRowContext(ctx,
		`SELECT offer_id, usd, yearly, keep_years, full_usd, sold_at FROM subscription_prices WHERE provider = ? AND external_id = ?`, provider, externalID).
		Scan(&p.OfferID, &p.USD, &p.Yearly, &p.KeepYears, &p.FullUSD, &sold))
	p.SoldAt = sold.Time

	return p, ok, err
}

// SoldPerMonth adds up what the subscriptions with these statuses and a known
// price bring in a month, a yearly one at a twelfth, and counts them. A price
// that was kept for some years counts as the full one once they are over:
// trial days after it was sold, and then those years.
func (s *Store) SoldPerMonth(ctx context.Context, paying []string, now time.Time, trialDays int) (usd float64, n int, err error) {
	args := []any{trialDays, T(now)}
	for _, p := range paying {
		args = append(args, p)
	}

	err = s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(x.usd / IF(x.yearly = 1, 12, 1)), 0), COUNT(*) FROM (
		   SELECT p.yearly, IF(p.keep_years > 0 AND p.full_usd > 0
		     AND TIMESTAMPADD(YEAR, p.keep_years, TIMESTAMPADD(DAY, ?, p.sold_at)) <= ?, p.full_usd, p.usd) AS usd
		   FROM subscription_prices p JOIN subscriptions b ON b.provider = p.provider AND b.external_id = p.external_id
		   WHERE p.usd > 0 AND b.status IN (`+placeholders(len(paying))+`)) x`, args...).Scan(&usd, &n)

	return usd, n, err
}

// OfferPricesHeld counts the subscriptions with one of these statuses that
// still pay the price of an offer: for good, or for years that are not over.
func (s *Store) OfferPricesHeld(ctx context.Context, statuses []string, now time.Time, trialDays int) (n int, err error) {
	args := []any{trialDays, T(now)}
	for _, st := range statuses {
		args = append(args, st)
	}

	err = s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM subscription_prices p JOIN subscriptions b ON b.provider = p.provider AND b.external_id = p.external_id
		 WHERE p.offer_id > 0 AND p.usd > 0 AND (p.keep_years = 0 OR TIMESTAMPADD(YEAR, p.keep_years, TIMESTAMPADD(DAY, ?, p.sold_at)) > ?)
		   AND b.status IN (`+placeholders(len(statuses))+`)`, args...).Scan(&n)

	return n, err
}

// KeepSoldPeriod notes that a subscription is by the month or the year while
// its price is not known. It changes nothing that is kept already.
func (s *Store) KeepSoldPeriod(ctx context.Context, provider, externalID string, yearly bool, at time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO subscription_prices (provider, external_id, usd, yearly, sold_at) VALUES (?, ?, 0, ?, ?)
		 ON DUPLICATE KEY UPDATE yearly = yearly`, provider, externalID, yearly, T(at))

	return err
}

// YearlyUnpriced counts the subscriptions to a plan with one of these
// statuses that are by the year and have no price kept.
func (s *Store) YearlyUnpriced(ctx context.Context, paying []string, plan string) (n int, err error) {
	args := []any{plan}
	for _, p := range paying {
		args = append(args, p)
	}

	err = s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM subscriptions b JOIN subscription_prices p ON p.provider = b.provider AND p.external_id = b.external_id
		 WHERE p.usd = 0 AND p.yearly = 1 AND b.plan = ? AND b.status IN (`+placeholders(len(paying))+`)`, args...).Scan(&n)

	return n, err
}

// Unpriced lists the subscriptions with a provider and one of these statuses
// whose price is not kept, the newest first.
func (s *Store) Unpriced(ctx context.Context, provider string, paying []string, limit int) ([]string, error) {
	args := []any{provider}
	for _, p := range paying {
		args = append(args, p)
	}

	rows, err := s.DB.QueryContext(ctx,
		`SELECT b.external_id FROM subscriptions b LEFT JOIN subscription_prices p ON p.provider = b.provider AND p.external_id = b.external_id
		 WHERE b.provider = ? AND b.status IN (`+placeholders(len(paying))+`) AND (p.external_id IS NULL OR p.usd = 0) ORDER BY b.updated_at DESC LIMIT ?`,
		append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string

	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}

		out = append(out, id)
	}

	return out, rows.Err()
}

// ForgetReadPrice drops a kept price of no offer whose period is not the one
// that is paid now.
func (s *Store) ForgetReadPrice(ctx context.Context, provider, externalID string, yearly bool) error {
	_, err := s.DB.ExecContext(ctx,
		`DELETE FROM subscription_prices WHERE provider = ? AND external_id = ? AND offer_id = 0 AND yearly <> ?`, provider, externalID, yearly)

	return err
}
