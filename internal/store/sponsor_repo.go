package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

// SponsorSettings is the one row of sponsor_settings: prices in whole units
// of Currency, before tax.
type SponsorSettings struct {
	On                  bool
	Currency            string
	Week, Month, Secure int
}

// States of a SponsorOrder.
const (
	SponsorAsked    = "asked"
	SponsorApproved = "approved"
	SponsorRefused  = "refused"
)

// SponsorOrder is one company's ask for a sign, and what became of it. A time
// that is NULL is zero.
type SponsorOrder struct {
	ID               uint64
	Token            string
	Name, URL, Email string
	LogoID           string
	Length           string // week, month or secured
	Price            int    // in the smallest unit of Currency
	Currency         string
	Test             bool // made while the payment provider was in test mode
	State            string
	Reason           string // why it was refused, as the sender reads it
	CreatedAt        time.Time
	AnsweredAt       time.Time

	// Set once it is paid. StartsAt to EndsAt is what was paid for, CutAt an
	// earlier end.
	StartsAt, EndsAt       time.Time
	CutAt                  time.Time
	CutWhy                 string
	SecuredFrom, SecuredTo time.Time
	Seat                   int // which of the places for a sign it has, from 0

	// Who asked may speak for the website. ProofKey is the random part of the
	// tag they may put on it; Code is the sum of the code that was mailed.
	Proved    string // how it was shown, or empty
	ProofKey  string
	Code      string
	CodeUntil time.Time

	// The last look at the website, since when it fails and why, and since when
	// the sign is dark for that.
	CheckedAt, FailedAt, DarkAt time.Time
	FailedWhy                   string
	Unsure                      int // looks in a row that could not tell
}

// End is when the sign goes dark.
func (o SponsorOrder) End() time.Time {
	if !o.CutAt.IsZero() {
		return o.CutAt
	}

	return o.EndsAt
}

// Paid reports whether the order has its days.
func (o SponsorOrder) Paid() bool { return !o.StartsAt.IsZero() }

// SponsorCheckout is a checkout page that we opened: what it asks, before tax,
// and the days that the buyer was told.
type SponsorCheckout struct {
	SessionID string
	OrderID   uint64
	Kind      string // slot or secure
	Price     int
	Currency  string
	From, To  time.Time
	OpenedAt  time.Time
}

// SponsorPayment is what was paid on one, and the days it pays for. Total is
// with tax, in the smallest unit of the currency the buyer paid in.
type SponsorPayment struct {
	ID        uint64
	OrderID   uint64
	Kind      string
	PaymentID string
	ProductID string
	Total     int
	Currency  string
	PaidAt    time.Time
	From, To  time.Time
}

// States of a SponsorRefund.
const (
	RefundOwed   = "owed"   // waits to be sent
	RefundAsked  = "asked"  // pressed: the provider was asked and has not said yes or no
	RefundSent   = "sent"   // the provider took it and is working on it
	RefundDone   = "done"   // the money is on its way back
	RefundFailed = "failed" // it did not go through and waits for an operator, Note says why
	RefundByHand = "by_hand"
)

// SponsorRefund is what is owed back of a payment.
type SponsorRefund struct {
	ID         uint64
	Payment    uint64 // SponsorPayment.ID
	OrderID    uint64
	Why        string
	Unused, Of int // days
	Amount     int
	Currency   string
	State      string
	RefundID   string
	Note       string
	MadeAt     time.Time
	PressedAt  time.Time
	DoneAt     time.Time
	Tries      int       // how often it could not be sent
	NextAt     time.Time // not before this
}

// SponsorMail is an email that is owed.
type SponsorMail struct {
	ID      uint64
	OrderID uint64
	Kind    string
	Ref     uint64
	MadeAt  time.Time
}

// SponsorBook is what a change of the signs is decided on: the orders that are
// up or still to come, the one it is about among them, with their payments and
// refunds.
type SponsorBook struct {
	Settings SponsorSettings
	Orders   []SponsorOrder
	Payments []SponsorPayment
	Refunds  []SponsorRefund
}

// SponsorChange is what was decided. Orders and Payments are written as they
// stand; Refunds and Mails are added,
// Dropped are refunds to take out, and Sooner are refunds that are due earlier
// than was written.
type SponsorChange struct {
	Orders   []SponsorOrder
	Payments []SponsorPayment
	Refunds  []SponsorRefund
	Dropped  []uint64 // refunds that are not owed any more
	Sooner   []SponsorRefund
	Mails    []SponsorMail
}

// SponsorSettings reads the row.
func (s *Store) SponsorSettings(ctx context.Context) (SponsorSettings, error) {
	return sponsorSettings(s.DB.QueryRowContext(ctx, sponsorSettingsQ))
}

const sponsorSettingsQ = `SELECT is_on, currency, week_price, month_price, secure_price FROM sponsor_settings WHERE id = 1`

func sponsorSettings(row scanner) (SponsorSettings, error) {
	var c SponsorSettings

	err := row.Scan(&c.On, &c.Currency, &c.Week, &c.Month, &c.Secure)

	return c, err
}

// ChangeSponsorSettings writes it.
func (s *Store) ChangeSponsorSettings(ctx context.Context, c SponsorSettings, now time.Time) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE sponsor_settings SET is_on = ?, currency = ?, week_price = ?, month_price = ?, secure_price = ?, changed_at = ? WHERE id = 1`,
		c.On, c.Currency, c.Week, c.Month, c.Secure, T(now))

	return err
}

const sponsorCols = `id, token, name, url, email, logo_id, length, price, currency, test, state, reason, created_at, answered_at,
	starts_at, ends_at, cut_at, cut_why, secured_from, secured_to, proved, proof_key, code, code_until, checked_at, failed_at, failed_why, dark_at, unsure, seat`

func scanSponsor(row scanner) (SponsorOrder, error) {
	var (
		o                                             SponsorOrder
		made, answered, starts, ends, cut, from, upto Time
		until, checked, failed, dark                  Time
	)

	err := row.Scan(&o.ID, &o.Token, &o.Name, &o.URL, &o.Email, &o.LogoID, &o.Length, &o.Price, &o.Currency, &o.Test, &o.State, &o.Reason, &made, &answered,
		&starts, &ends, &cut, &o.CutWhy, &from, &upto, &o.Proved, &o.ProofKey, &o.Code, &until, &checked, &failed, &o.FailedWhy, &dark, &o.Unsure, &o.Seat)
	o.CreatedAt, o.AnsweredAt, o.StartsAt, o.EndsAt, o.CutAt = made.Time, answered.Time, starts.Time, ends.Time, cut.Time
	o.SecuredFrom, o.SecuredTo = from.Time, upto.Time
	o.CodeUntil, o.CheckedAt, o.FailedAt, o.DarkAt = until.Time, checked.Time, failed.Time, dark.Time

	return o, err
}

const paymentCols = `id, order_id, kind, payment_id, product_id, total, currency, paid_at, from_at, to_at`

func scanSponsorPayment(row scanner) (SponsorPayment, error) {
	var (
		p              SponsorPayment
		paid, from, to Time
	)

	err := row.Scan(&p.ID, &p.OrderID, &p.Kind, &p.PaymentID, &p.ProductID, &p.Total, &p.Currency, &paid, &from, &to)
	p.PaidAt, p.From, p.To = paid.Time, from.Time, to.Time

	return p, err
}

const refundCols = `id, payment, order_id, why, unused, of_days, amount, currency, state, refund_id, note, made_at, pressed_at, done_at, tries, next_at`

func scanSponsorRefund(row scanner) (SponsorRefund, error) {
	var (
		r                         SponsorRefund
		made, pressed, done, next Time
	)

	err := row.Scan(&r.ID, &r.Payment, &r.OrderID, &r.Why, &r.Unused, &r.Of, &r.Amount, &r.Currency, &r.State, &r.RefundID, &r.Note, &made, &pressed, &done, &r.Tries, &next)
	r.MadeAt, r.PressedAt, r.DoneAt, r.NextAt = made.Time, pressed.Time, done.Time, next.Time

	return r, err
}

func scanSponsorMail(row scanner) (SponsorMail, error) {
	var (
		m    SponsorMail
		made Time
	)

	err := row.Scan(&m.ID, &m.OrderID, &m.Kind, &m.Ref, &made)
	m.MadeAt = made.Time

	return m, err
}

// sponsorRows reads all rows of a query.
func sponsorRows[V any](ctx context.Context, db DB, scan func(scanner) (V, error), q string, args ...any) ([]V, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []V

	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}

		out = append(out, v)
	}

	return out, rows.Err()
}

func ids[V any](list []V, id func(V) uint64) []any {
	out := make([]any, len(list))
	for i, v := range list {
		out[i] = id(v)
	}

	return out
}

// AddSponsorOrder stores an ask whose website passed. logo is what was found
// there, and may be empty.
func (s *Store) AddSponsorOrder(ctx context.Context, o SponsorOrder, logo []byte) (uint64, error) {
	if logo == nil {
		logo = []byte{}
	}

	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO sponsor_orders (token, name, url, email, logo_id, logo, length, price, currency, test, state, created_at, proof_key, checked_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.Token, o.Name, o.URL, o.Email, o.LogoID, logo, o.Length, o.Price, o.Currency, o.Test, SponsorAsked, T(o.CreatedAt), o.ProofKey, NT(o.CheckedAt))
	if err != nil {
		return 0, err
	}

	id, err := res.LastInsertId()

	return uint64(id), err
}

// SaveSponsorAsk keeps the name and, when there is a new one, the logo of an ask
// that is not finished. Nothing of it counts before it is approved.
func (s *Store) SaveSponsorAsk(ctx context.Context, o SponsorOrder, logo []byte) (bool, error) {
	q, args := `UPDATE sponsor_orders SET name = ?`, []any{o.Name}

	if len(logo) > 0 {
		q, args = q+`, logo_id = ?, logo = ?`, append(args, o.LogoID, logo)
	}

	return s.changedSponsor(ctx, q+` WHERE id = ? AND state = ?`, append(args, o.ID, SponsorAsked)...)
}

// ApproveSponsorAsk approves an ask once, with everything that was checked in
// the same statement: of two forms at once the one that passed says what the
// sign shows. logo is empty when it is the one that the ask had.
func (s *Store) ApproveSponsorAsk(ctx context.Context, o SponsorOrder, logo []byte, now time.Time) (bool, error) {
	q := `UPDATE sponsor_orders SET state = ?, reason = '', answered_at = ?, name = ?, url = ?, email = ?, proved = ?, checked_at = ?`
	args := []any{SponsorApproved, T(now), o.Name, o.URL, o.Email, o.Proved, NT(o.CheckedAt)}

	if len(logo) > 0 {
		return affected(s.DB.ExecContext(ctx, q+`, logo_id = ?, logo = ? WHERE id = ? AND state = ?`, append(args, o.LogoID, logo, o.ID, SponsorAsked)...))
	}

	return affected(s.DB.ExecContext(ctx, q+` WHERE id = ? AND state = ? AND logo_id = ?`, append(args, o.ID, SponsorAsked, o.LogoID)...))
}

// DropSponsorCode takes back a code whose email did not go out. uncount says that
// it surely did not, so that it takes none of the day's.
func (s *Store) DropSponsorCode(ctx context.Context, id uint64, code string, uncount bool) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		ok, err := affected(tx.ExecContext(ctx, `UPDATE sponsor_orders SET code = '', code_until = NULL WHERE id = ? AND code = ?`, id, code))
		if err != nil || !ok || !uncount {
			return err
		}

		_, err = tx.ExecContext(ctx, `DELETE FROM sponsor_mails WHERE order_id = ? AND kind = 'code' ORDER BY id DESC LIMIT 1`, id)

		return err
	})
}

// changedSponsor is affected for an UPDATE that may write what was there
// already, which MySQL does not count.
func (s *Store) changedSponsor(ctx context.Context, q string, args ...any) (bool, error) {
	res, err := s.DB.ExecContext(ctx, q, args...)
	if err != nil {
		return false, err
	}

	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return n > 0, err
	}

	var there bool

	ok, err := found(s.DB.QueryRowContext(ctx, `SELECT 1 FROM sponsor_orders WHERE id = ? AND state = ?`, args[len(args)-2:]...).Scan(&there))

	return ok, err
}

// NewSponsorCode gives an ask a new code, by its sum, and counts the email that
// carries it. It is false when the day has had dayCap of them or the order its
// orderCap.
func (s *Store) NewSponsorCode(ctx context.Context, id uint64, email, code string, until, now time.Time, dayCap, orderCap int) (bool, error) {
	done := false

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var day, order int

		// The one row of the settings puts two asks at once in a line.
		if _, err := sponsorSettings(tx.QueryRowContext(ctx, sponsorSettingsQ+` FOR UPDATE`)); err != nil {
			return err
		}

		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(taken_at >= ?), 0), COALESCE(SUM(order_id = ?), 0) FROM sponsor_mails WHERE kind = 'code'`,
			T(now.UTC().Truncate(24*time.Hour)), id).Scan(&day, &order); err != nil {
			return err
		}

		if day >= dayCap || order >= orderCap {
			return nil
		}

		var err error

		done, err = affected(tx.ExecContext(ctx, `UPDATE sponsor_orders SET email = ?, code = ?, code_until = ?, code_tries = 0 WHERE id = ? AND state = ?`,
			email, code, T(until), id, SponsorAsked))
		if err != nil || !done {
			return err
		}

		_, err = tx.ExecContext(ctx, `INSERT INTO sponsor_mails (order_id, kind, made_at, taken_at) VALUES (?, 'code', ?, ?)`, id, T(now), T(now))

		return err
	})

	return done, err
}

// TrySponsorCode counts a try at an ask's code before it is compared. It is
// false when the code has had its tries.
func (s *Store) TrySponsorCode(ctx context.Context, id uint64, tries int) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `UPDATE sponsor_orders SET code_tries = code_tries + 1 WHERE id = ? AND code_tries < ?`, id, tries))
}

// SaveSponsorCheck writes what a look at a sponsor's website found, and the
// email about it. was is when the look before it was: of two at once one counts.
// The email that a website is closed is owed once from the time it fails.
func (s *Store) SaveSponsorCheck(ctx context.Context, o SponsorOrder, was time.Time, mail string) (bool, error) {
	done := false

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error

		done, err = affected(tx.ExecContext(ctx, `UPDATE sponsor_orders SET checked_at = ?, failed_at = ?, failed_why = ?, dark_at = ?, unsure = ? WHERE id = ? AND checked_at <=> ?`,
			NT(o.CheckedAt), NT(o.FailedAt), o.FailedWhy, NT(o.DarkAt), o.Unsure, o.ID, NT(was)))
		if err != nil || !done || mail == "" {
			return err
		}

		if mail == "closed" {
			var there bool

			told, err := found(tx.QueryRowContext(ctx, `SELECT 1 FROM sponsor_mails WHERE order_id = ? AND kind = ? AND made_at >= ? LIMIT 1`, o.ID, mail, T(o.FailedAt)).Scan(&there))
			if err != nil || told {
				return err
			}
		}

		return addSponsorMail(ctx, tx, SponsorMail{OrderID: o.ID, Kind: mail, MadeAt: o.CheckedAt})
	})

	return done, err
}

// OwedSponsorMail owes an email once per order and kind.
func (s *Store) OwedSponsorMail(ctx context.Context, id uint64, kind string, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO sponsor_mails (order_id, kind, made_at)
		SELECT ?, ?, ? FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sponsor_mails WHERE order_id = ? AND kind = ?)`, id, kind, T(now), id, kind)

	return err
}

func addSponsorMail(ctx context.Context, db DB, m SponsorMail) error {
	_, err := db.ExecContext(ctx, `INSERT INTO sponsor_mails (order_id, kind, ref, made_at) VALUES (?, ?, ?, ?)`, m.OrderID, m.Kind, m.Ref, T(m.MadeAt))

	return err
}

// SponsorOrder reads one by its number, SponsorByToken by its link.
func (s *Store) SponsorOrder(ctx context.Context, id uint64) (SponsorOrder, bool, error) {
	o, err := scanSponsor(s.DB.QueryRowContext(ctx, `SELECT `+sponsorCols+` FROM sponsor_orders WHERE id = ?`, id))
	ok, err := found(err)

	return o, ok, err
}

// SponsorByToken reads the order a link is for.
func (s *Store) SponsorByToken(ctx context.Context, token string) (SponsorOrder, bool, error) {
	o, err := scanSponsor(s.DB.QueryRowContext(ctx, `SELECT `+sponsorCols+` FROM sponsor_orders WHERE token = ?`, token))
	ok, err := found(err)

	return o, ok, err
}

// SponsorOrders lists orders for the operators: the ones that were paid first,
// then those that are not finished, the newest first.
func (s *Store) SponsorOrders(ctx context.Context, limit int) ([]SponsorOrder, error) {
	return sponsorRows(ctx, s.DB, scanSponsor, `SELECT `+sponsorCols+` FROM sponsor_orders ORDER BY starts_at IS NOT NULL DESC, state = 'asked' DESC, id DESC LIMIT ?`, limit)
}

// SponsorsToCome lists those that are up or still to come, the first first:
// the real ones, or those of a test.
func (s *Store) SponsorsToCome(ctx context.Context, test bool, now time.Time) ([]SponsorOrder, error) {
	return sponsorRows(ctx, s.DB, scanSponsor, sponsorsToComeQ, test, T(now))
}

const sponsorsToComeQ = `SELECT ` + sponsorCols + ` FROM sponsor_orders
	WHERE test = ? AND starts_at IS NOT NULL AND COALESCE(cut_at, ends_at) > ? ORDER BY starts_at, id`

// SponsorLogo reads a logo, our own copy of it.
func (s *Store) SponsorLogo(ctx context.Context, logoID string) ([]byte, bool, error) {
	var b []byte

	ok, err := found(s.DB.QueryRowContext(ctx, `SELECT logo FROM sponsor_orders WHERE logo_id = ? LIMIT 1`, logoID).Scan(&b))

	return b, ok, err
}

// AnswerSponsor approves or refuses an ask, once. mail is what its sender is
// sent, "" for nothing. The name and the logo have to be those that were looked
// at.
func (s *Store) AnswerSponsor(ctx context.Context, o SponsorOrder, state, reason, mail string, now time.Time) (bool, error) {
	done := false

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error

		done, err = affected(tx.ExecContext(ctx, `UPDATE sponsor_orders SET state = ?, reason = ?, answered_at = ?, proved = ? WHERE id = ? AND state = ? AND name = ? AND logo_id = ?`,
			state, reason, T(now), o.Proved, o.ID, SponsorAsked, o.Name, o.LogoID))
		if err != nil || !done || mail == "" {
			return err
		}

		return addSponsorMail(ctx, tx, SponsorMail{OrderID: o.ID, Kind: mail, MadeAt: now})
	})

	return done, err
}

// OpenedSponsorCheckout remembers a checkout page before the buyer is sent to
// it: a payment on a page that is not known here is not taken for one of ours.
func (s *Store) OpenedSponsorCheckout(ctx context.Context, c SponsorCheckout) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO sponsor_checkouts (session_id, order_id, kind, price, currency, from_at, to_at, opened_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		c.SessionID, c.OrderID, c.Kind, c.Price, c.Currency, T(c.From), T(c.To), T(c.OpenedAt))

	return err
}

// SponsorCheckout reads one.
func (s *Store) SponsorCheckout(ctx context.Context, sessionID string) (SponsorCheckout, bool, error) {
	c := SponsorCheckout{SessionID: sessionID}

	var from, to, at Time

	ok, err := found(s.DB.QueryRowContext(ctx, `SELECT order_id, kind, price, currency, from_at, to_at, opened_at FROM sponsor_checkouts WHERE session_id = ?`, sessionID).
		Scan(&c.OrderID, &c.Kind, &c.Price, &c.Currency, &from, &to, &at))
	c.From, c.To, c.OpenedAt = from.Time, to.Time, at.Time

	return c, ok, err
}

// ChangeSponsors decides and writes a change of the signs in one transaction.
// The row of the settings is locked first, so that of two changes at once the
// second sees what the first one did. pay, when there is one, is stored too;
// one that is there already changes nothing, and fresh is then false.
func (s *Store) ChangeSponsors(ctx context.Context, orderID uint64, pay *SponsorPayment, now time.Time,
	decide func(SponsorBook) (SponsorChange, error)) (fresh bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var b SponsorBook

		if b.Settings, err = sponsorSettings(tx.QueryRowContext(ctx, sponsorSettingsQ+` FOR UPDATE`)); err != nil {
			return err
		}

		if pay != nil {
			res, err := tx.ExecContext(ctx,
				`INSERT IGNORE INTO sponsor_payments (order_id, kind, payment_id, product_id, total, currency, paid_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				pay.OrderID, pay.Kind, pay.PaymentID, pay.ProductID, pay.Total, pay.Currency, T(pay.PaidAt))
			if ok, err := affected(res, err); err != nil || !ok {
				return err
			}
		}

		if err := sponsorBook(ctx, tx, orderID, now, &b); err != nil {
			return err
		}

		c, err := decide(b)
		if err != nil {
			return err
		}

		fresh = true

		return writeSponsors(ctx, tx, c, now)
	})
	if err != nil {
		fresh = false
	}

	return fresh, err
}

func sponsorBook(ctx context.Context, tx *sql.Tx, orderID uint64, now time.Time, b *SponsorBook) error {
	o, err := scanSponsor(tx.QueryRowContext(ctx, `SELECT `+sponsorCols+` FROM sponsor_orders WHERE id = ?`, orderID))
	if err != nil {
		return err
	}

	if b.Orders, err = sponsorRows(ctx, tx, scanSponsor, sponsorsToComeQ, o.Test, T(now)); err != nil {
		return err
	}

	if !slices.ContainsFunc(b.Orders, func(k SponsorOrder) bool { return k.ID == o.ID }) {
		b.Orders = append(b.Orders, o)
	}

	in := ids(b.Orders, func(o SponsorOrder) uint64 { return o.ID })

	if b.Payments, err = sponsorRows(ctx, tx, scanSponsorPayment,
		`SELECT `+paymentCols+` FROM sponsor_payments WHERE order_id IN (`+placeholders(len(in))+`) ORDER BY id`, in...); err != nil {
		return err
	}

	b.Refunds, err = sponsorRows(ctx, tx, scanSponsorRefund,
		`SELECT `+refundCols+` FROM sponsor_refunds WHERE order_id IN (`+placeholders(len(in))+`) ORDER BY id`, in...)

	return err
}

var errRefundGone = errors.New("a refund that was to be dropped is on its way")

func writeSponsors(ctx context.Context, tx *sql.Tx, c SponsorChange, now time.Time) error {
	for _, o := range c.Orders {
		if _, err := tx.ExecContext(ctx, `UPDATE sponsor_orders SET starts_at = ?, ends_at = ?, cut_at = ?, cut_why = ?, secured_from = ?, secured_to = ?, seat = ? WHERE id = ?`,
			NT(o.StartsAt), NT(o.EndsAt), NT(o.CutAt), o.CutWhy, NT(o.SecuredFrom), NT(o.SecuredTo), o.Seat, o.ID); err != nil {
			return err
		}
	}

	for _, p := range c.Payments {
		if _, err := tx.ExecContext(ctx, `UPDATE sponsor_payments SET from_at = ?, to_at = ? WHERE id = ?`, NT(p.From), NT(p.To), p.ID); err != nil {
			return err
		}
	}

	for _, r := range c.Refunds {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO sponsor_refunds (payment, order_id, why, unused, of_days, amount, currency, state, made_at, next_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.Payment, r.OrderID, r.Why, r.Unused, r.Of, r.Amount, r.Currency, RefundOwed, T(now), NT(r.NextAt)); err != nil {
			return err
		}
	}

	// One that was sent a moment ago undoes the whole change.
	for _, id := range c.Dropped {
		ok, err := affected(tx.ExecContext(ctx, `DELETE FROM sponsor_refunds WHERE id = ? AND state = ?`, id, RefundOwed))
		if err == nil && !ok {
			err = errRefundGone
		}

		if err != nil {
			return err
		}
	}

	for _, r := range c.Sooner {
		if _, err := tx.ExecContext(ctx, `UPDATE sponsor_refunds SET next_at = ? WHERE id = ? AND state = ? AND tries = 0`, NT(r.NextAt), r.ID, RefundOwed); err != nil {
			return err
		}
	}

	for _, m := range c.Mails {
		m.MadeAt = now
		if err := addSponsorMail(ctx, tx, m); err != nil {
			return err
		}
	}

	return nil
}

// SponsorPayments lists what was paid for these orders.
func (s *Store) SponsorPayments(ctx context.Context, orders []uint64) ([]SponsorPayment, error) {
	if len(orders) == 0 {
		return nil, nil
	}

	return sponsorRows(ctx, s.DB, scanSponsorPayment, `SELECT `+paymentCols+` FROM sponsor_payments WHERE order_id IN (`+placeholders(len(orders))+`) ORDER BY id`,
		ids(orders, func(id uint64) uint64 { return id })...)
}

// SponsorRefunds lists what is or was owed back for these orders.
func (s *Store) SponsorRefunds(ctx context.Context, orders []uint64) ([]SponsorRefund, error) {
	if len(orders) == 0 {
		return nil, nil
	}

	return sponsorRows(ctx, s.DB, scanSponsorRefund, `SELECT `+refundCols+` FROM sponsor_refunds WHERE order_id IN (`+placeholders(len(orders))+`) ORDER BY id`,
		ids(orders, func(id uint64) uint64 { return id })...)
}

// OpenSponsorRefunds lists those that are not finished, the oldest first.
func (s *Store) OpenSponsorRefunds(ctx context.Context) ([]SponsorRefund, error) {
	return sponsorRows(ctx, s.DB, scanSponsorRefund, `SELECT `+refundCols+` FROM sponsor_refunds WHERE state NOT IN (?, ?) ORDER BY id`, RefundDone, RefundByHand)
}

// SponsorRefund reads one with its payment.
func (s *Store) SponsorRefund(ctx context.Context, id uint64) (SponsorRefund, SponsorPayment, bool, error) {
	r, err := scanSponsorRefund(s.DB.QueryRowContext(ctx, `SELECT `+refundCols+` FROM sponsor_refunds WHERE id = ?`, id))

	ok, err := found(err)
	if err != nil || !ok {
		return r, SponsorPayment{}, false, err
	}

	p, err := scanSponsorPayment(s.DB.QueryRowContext(ctx, `SELECT `+paymentCols+` FROM sponsor_payments WHERE id = ?`, r.Payment))

	return r, p, err == nil, err
}

// PressSponsorRefund takes a refund for sending. It is true for one press
// only: a second one, or one that comes while the first is under way, is false.
func (s *Store) PressSponsorRefund(ctx context.Context, id uint64, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `UPDATE sponsor_refunds SET state = ?, note = '', pressed_at = ? WHERE id = ? AND state IN (?, ?)`,
		RefundAsked, T(now), id, RefundOwed, RefundFailed))
}

// MoveSponsorRefund writes what became of a refund. It moves only from one of
// the states in from, and tells the sponsor once when mail is not empty.
func (s *Store) MoveSponsorRefund(ctx context.Context, r SponsorRefund, from []string, mail string, now time.Time) (bool, error) {
	moved := false

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		args := []any{r.State, r.RefundID, r.Note, NT(r.DoneAt), r.Tries, NT(r.NextAt), r.ID}
		for _, f := range from {
			args = append(args, f)
		}

		var err error

		moved, err = affected(tx.ExecContext(ctx,
			`UPDATE sponsor_refunds SET state = ?, refund_id = ?, note = ?, done_at = ?, tries = ?, next_at = ? WHERE id = ? AND state IN (`+placeholders(len(from))+`)`, args...))
		if err != nil || !moved || mail == "" {
			return err
		}

		return addSponsorMail(ctx, tx, SponsorMail{OrderID: r.OrderID, Kind: mail, Ref: r.ID, MadeAt: now})
	})

	return moved, err
}

// SponsorMailsDue lists the emails that are owed, the oldest first.
func (s *Store) SponsorMailsDue(ctx context.Context, limit int) ([]SponsorMail, error) {
	return sponsorRows(ctx, s.DB, scanSponsorMail, `SELECT id, order_id, kind, ref, made_at FROM sponsor_mails WHERE taken_at IS NULL ORDER BY id LIMIT ?`, limit)
}

// TakeSponsorMail claims one for sending; ReleaseSponsorMail gives it back.
func (s *Store) TakeSponsorMail(ctx context.Context, id uint64, now time.Time) (bool, error) {
	return affected(s.DB.ExecContext(ctx, `UPDATE sponsor_mails SET taken_at = ? WHERE id = ? AND taken_at IS NULL`, T(now), id))
}

// ReleaseSponsorMail lets a later run try it again.
func (s *Store) ReleaseSponsorMail(ctx context.Context, id uint64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE sponsor_mails SET taken_at = NULL WHERE id = ?`, id)

	return err
}

// SponsorMailsSince counts those that were sent, for the day's share. Codes have
// a cap of their own.
func (s *Store) SponsorMailsSince(ctx context.Context, since time.Time) (int, error) {
	var n int

	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sponsor_mails WHERE taken_at >= ? AND kind <> 'code'`, T(since)).Scan(&n)

	return n, err
}

// PruneSponsors removes the asks that came to nothing before a time: nobody
// paid for them, and their price holds no more. A paid one stays: it is a record of a sale.
func (s *Store) PruneSponsors(ctx context.Context, before time.Time) (int64, error) {
	var n int64

	err := s.inTx(ctx, func(tx *sql.Tx) error {
		const gone = `SELECT id FROM (SELECT o.id FROM sponsor_orders o LEFT JOIN sponsor_payments p ON p.order_id = o.id
			WHERE o.starts_at IS NULL AND p.id IS NULL AND COALESCE(o.answered_at, o.created_at) < ?) x`

		for _, table := range []string{"sponsor_mails", "sponsor_checkouts"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE order_id IN (`+gone+`)`, T(before)); err != nil {
				return err
			}
		}

		res, err := tx.ExecContext(ctx, `DELETE FROM sponsor_orders WHERE id IN (`+gone+`)`, T(before))
		if err != nil {
			return err
		}

		n, err = res.RowsAffected()

		return err
	})

	return n, err
}
