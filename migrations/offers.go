package migrations

// offersKey makes the tables of the offers on Pro.
const offersKey = 20261228042001

// offers: a lower price of Pro for those who start within its days. on_at is
// when an operator turned it on; until then it is a draft that nobody sees,
// and its days can be empty. code is empty for an offer to everybody, else
// only its link shows it. keep_years is how long a buyer keeps the price, 0
// for as long as they stay subscribed. full_month and full_year are the full
// prices that it was turned on against. The *_code and *_ref columns name the
// two discounts at the payment provider, and mode which side of it they are
// on, test or live.
//
// subscription_prices: what a subscription was sold for, in whole dollars
// before tax, and through which offer. It holds nothing about the buyer.
//
// offer_floor: one row, the least that Pro is sold for. An operator changes it on
// /admin/offers; no offer and no full price goes below it.
//
// The last statement leaves one offer ready, as a draft: nothing is offered
// before an operator gives it days and turns it on.
var offersTables = []string{
	`CREATE TABLE IF NOT EXISTS offers (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		name       VARCHAR(40)     NOT NULL,
		code       VARCHAR(32)     NOT NULL DEFAULT '',
		month_usd  INT UNSIGNED    NOT NULL,
		year_usd   INT UNSIGNED    NOT NULL,
		starts_at  DATETIME(3)     NULL,
		ends_at    DATETIME(3)     NULL,
		keep_years INT UNSIGNED    NOT NULL DEFAULT 0,
		max_buyers INT UNSIGNED    NOT NULL DEFAULT 0,
		full_month INT UNSIGNED    NOT NULL DEFAULT 0,
		full_year  INT UNSIGNED    NOT NULL DEFAULT 0,
		mode       VARCHAR(8)      NOT NULL DEFAULT '',
		month_code VARCHAR(40)     NOT NULL DEFAULT '',
		month_ref  VARCHAR(64)     NOT NULL DEFAULT '',
		year_code  VARCHAR(40)     NOT NULL DEFAULT '',
		year_ref   VARCHAR(64)     NOT NULL DEFAULT '',
		created_at DATETIME(3)     NOT NULL,
		on_at      DATETIME(3)     NULL,
		stopped_at DATETIME(3)     NULL,
		PRIMARY KEY (id),
		KEY ix_offers_on (on_at, ends_at)
	)` + tableOpts,
	`CREATE TABLE IF NOT EXISTS subscription_prices (
		provider    VARCHAR(16)     NOT NULL,
		external_id VARCHAR(191)    NOT NULL,
		offer_id    BIGINT UNSIGNED NOT NULL DEFAULT 0,
		usd         INT UNSIGNED    NOT NULL,
		yearly      TINYINT(1)      NOT NULL,
		keep_years  INT UNSIGNED    NOT NULL DEFAULT 0,
		full_usd    INT UNSIGNED    NOT NULL DEFAULT 0,
		sold_at     DATETIME(3)     NOT NULL,
		PRIMARY KEY (provider, external_id),
		KEY ix_subscription_prices_offer (offer_id)
	)` + tableOpts,
	`CREATE TABLE IF NOT EXISTS offer_floor (
		id         TINYINT UNSIGNED NOT NULL,
		month_usd  INT UNSIGNED     NOT NULL,
		year_usd   INT UNSIGNED     NOT NULL,
		changed_at DATETIME(3)      NOT NULL,
		PRIMARY KEY (id)
	)` + tableOpts,
	`INSERT INTO offer_floor (id, month_usd, year_usd, changed_at)
	 SELECT 1, 9, 79, UTC_TIMESTAMP(3) FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM offer_floor)`,
	`INSERT INTO offers (name, month_usd, year_usd, created_at)
	 SELECT 'Launch offer', 9, 79, UTC_TIMESTAMP(3) FROM DUAL WHERE NOT EXISTS (SELECT 1 FROM offers)`,
}
