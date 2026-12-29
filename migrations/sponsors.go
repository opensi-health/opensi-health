package migrations

// sponsorsKey makes the tables of the sponsor's sign in the city of the home
// page.
//
// The key must be higher than every key that has run: a lower one is skipped.
const sponsorsKey = 20261228050001

// sponsor_settings: one row. is_on switches the whole feature; the prices are
// whole units of currency, before tax. secure_price is what a secured week
// costs on top of a week. Every change of the slot locks this row, so that two
// payments at once are taken one after the other.
//
// sponsor_orders: one company's ask for a sign, and what became of it. token
// opens its page, for whoever has the link. price is what the page said when it
// was sent, in the smallest unit of currency. test marks an order made while the
// payment provider was in test mode: it never meets a real one. starts_at to ends_at is the time
// that was paid for, and cut_at an earlier end, with cut_why. While secured_to
// lies ahead nobody can take the slot. The logo is our own small copy, never
// the file that was sent.
//
// sponsor_checkouts: the checkout pages we opened. A payment counts only when
// it was made on one of them. from_at to to_at is what the buyer was told.
//
// sponsor_payments: what was paid, and the days it pays for. sponsor_refunds:
// what is owed back of a payment.
//
// sponsor_mails: the emails that are owed, each of them once.
var sponsors = []string{
	`CREATE TABLE IF NOT EXISTS sponsor_settings (
		id            TINYINT UNSIGNED NOT NULL,
		is_on         TINYINT(1)       NOT NULL,
		currency      CHAR(3)          NOT NULL,
		week_price    INT UNSIGNED     NOT NULL,
		month_price   INT UNSIGNED     NOT NULL,
		secure_price  INT UNSIGNED     NOT NULL,
		changed_at    DATETIME(3)      NOT NULL,
		PRIMARY KEY (id)
	)` + tableOpts,
	`INSERT INTO sponsor_settings (id, is_on, currency, week_price, month_price, secure_price, changed_at)
	 SELECT 1, 1, 'USD', 29, 99, 1000, UTC_TIMESTAMP(3) FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM sponsor_settings)`,
	`CREATE TABLE IF NOT EXISTS sponsor_orders (
		id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		token        CHAR(40)        NOT NULL,
		name         VARCHAR(60)     NOT NULL,
		url          VARCHAR(300)    NOT NULL,
		email        VARCHAR(254)    NOT NULL,
		logo_id      CHAR(24)        NOT NULL,
		logo         MEDIUMBLOB      NOT NULL,
		length       VARCHAR(8)      NOT NULL,
		price        INT UNSIGNED    NOT NULL,
		currency     CHAR(3)         NOT NULL,
		test         TINYINT(1)      NOT NULL DEFAULT 0,
		state        VARCHAR(8)      NOT NULL,
		reason       VARCHAR(300)    NOT NULL DEFAULT '',
		created_at   DATETIME(3)     NOT NULL,
		answered_at  DATETIME(3)     NULL,
		starts_at    DATETIME(3)     NULL,
		ends_at      DATETIME(3)     NULL,
		cut_at       DATETIME(3)     NULL,
		cut_why      VARCHAR(12)     NOT NULL DEFAULT '',
		secured_from DATETIME(3)     NULL,
		secured_to   DATETIME(3)     NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_sponsor_orders_token (token),
		KEY ix_sponsor_orders_logo (logo_id),
		KEY ix_sponsor_orders_ends (ends_at),
		KEY ix_sponsor_orders_state (state, created_at)
	)` + tableOpts,
	`CREATE TABLE IF NOT EXISTS sponsor_checkouts (
		session_id VARCHAR(100)    NOT NULL,
		order_id   BIGINT UNSIGNED NOT NULL,
		kind       VARCHAR(8)      NOT NULL,
		price      INT UNSIGNED    NOT NULL,
		currency   CHAR(3)         NOT NULL,
		from_at    DATETIME(3)     NOT NULL,
		to_at      DATETIME(3)     NOT NULL,
		opened_at  DATETIME(3)     NOT NULL,
		PRIMARY KEY (session_id),
		KEY ix_sponsor_checkouts_order (order_id)
	)` + tableOpts,
	`CREATE TABLE IF NOT EXISTS sponsor_payments (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		order_id   BIGINT UNSIGNED NOT NULL,
		kind       VARCHAR(8)      NOT NULL,
		payment_id VARCHAR(100)    NOT NULL,
		product_id VARCHAR(100)    NOT NULL,
		total      BIGINT UNSIGNED NOT NULL,
		currency   CHAR(3)         NOT NULL,
		paid_at    DATETIME(3)     NOT NULL,
		from_at    DATETIME(3)     NULL,
		to_at      DATETIME(3)     NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_sponsor_payments_payment (payment_id),
		KEY ix_sponsor_payments_order (order_id)
	)` + tableOpts,
	`CREATE TABLE IF NOT EXISTS sponsor_refunds (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		payment    BIGINT UNSIGNED NOT NULL,
		order_id   BIGINT UNSIGNED NOT NULL,
		why        VARCHAR(12)     NOT NULL,
		unused     INT UNSIGNED    NOT NULL,
		of_days    INT UNSIGNED    NOT NULL,
		amount     BIGINT UNSIGNED NOT NULL,
		currency   CHAR(3)         NOT NULL,
		state      VARCHAR(8)      NOT NULL,
		refund_id  VARCHAR(100)    NOT NULL DEFAULT '',
		note       VARCHAR(300)    NOT NULL DEFAULT '',
		made_at    DATETIME(3)     NOT NULL,
		pressed_at DATETIME(3)     NULL,
		done_at    DATETIME(3)     NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_sponsor_refunds_why (payment, why),
		KEY ix_sponsor_refunds_state (state)
	)` + tableOpts,
	`CREATE TABLE IF NOT EXISTS sponsor_mails (
		id       BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		order_id BIGINT UNSIGNED NOT NULL,
		kind     VARCHAR(12)     NOT NULL,
		ref      BIGINT UNSIGNED NOT NULL DEFAULT 0,
		made_at  DATETIME(3)     NOT NULL,
		taken_at DATETIME(3)     NULL,
		PRIMARY KEY (id),
		KEY ix_sponsor_mails_due (taken_at, id)
	)` + tableOpts,
}

// sponsorChecksKey lets a sign go up with nobody looking: what was checked of an
// order, and what is retried of a refund.
const sponsorChecksKey = 20261228060001

// proved says how the sender showed that the website is theirs, proof_key is the
// random part of the tag for it. code is the sum of the code that was mailed,
// never the code. checked_at is the last look at the website, failed_at since
// when it fails and dark_at since when the sign is dark for it. unsure counts the
// looks in a row that could not tell.
var sponsorChecks = []string{
	`ALTER TABLE sponsor_orders
		ADD COLUMN proved     VARCHAR(8)       NOT NULL DEFAULT '',
		ADD COLUMN proof_key  VARCHAR(32)      NOT NULL DEFAULT '',
		ADD COLUMN code       VARCHAR(64)      NOT NULL DEFAULT '',
		ADD COLUMN code_until DATETIME(3)      NULL,
		ADD COLUMN code_tries TINYINT UNSIGNED NOT NULL DEFAULT 0,
		ADD COLUMN checked_at DATETIME(3)      NULL,
		ADD COLUMN failed_at  DATETIME(3)      NULL,
		ADD COLUMN failed_why VARCHAR(400)     NOT NULL DEFAULT '',
		ADD COLUMN dark_at    DATETIME(3)      NULL,
		ADD COLUMN unsure     TINYINT UNSIGNED NOT NULL DEFAULT 0`,
	`ALTER TABLE sponsor_refunds
		ADD COLUMN tries   TINYINT UNSIGNED NOT NULL DEFAULT 0,
		ADD COLUMN next_at DATETIME(3)      NULL`,
}

// sponsorSeatsKey lets three signs be lit at once.
const sponsorSeatsKey = 20261228080001

// seat is which of the places a sign has. The one sign there was has the first.
// A sign can be cut short more than once, so a payment can be owed back in more
// than one part for the same reason.
var sponsorSeats = []string{
	`ALTER TABLE sponsor_orders ADD COLUMN seat TINYINT UNSIGNED NOT NULL DEFAULT 0`,
	`ALTER TABLE sponsor_refunds ADD KEY ix_sponsor_refunds_payment (payment)`,
	`ALTER TABLE sponsor_refunds DROP KEY uq_sponsor_refunds_why`,
}
