package migrations

// sitesKey is the migration that makes the tables of the websites anyone may
// submit.
const sitesKey = 20261227060001

// The websites anyone may submit. Only the host is kept: never the path, the
// query or who sent it. They share no table with the services a team checks
// privately, so a query for a public page cannot return a private row.
//
// site_optouts is read by the private side too: an owner's no covers both.
var sitesTables = []string{
	`CREATE TABLE IF NOT EXISTS sites (
		id          INT UNSIGNED     NOT NULL AUTO_INCREMENT,
		host        VARCHAR(253) CHARACTER SET ascii NOT NULL,
		check_host  VARCHAR(253) CHARACTER SET ascii NOT NULL,
		source      ENUM('website','official') NOT NULL,
		status_url  VARCHAR(300) CHARACTER SET ascii NOT NULL DEFAULT '',
		format      VARCHAR(16)      NOT NULL DEFAULT '',
		fit         ENUM('list','terms','review','owner') NOT NULL,
		terms       VARCHAR(160)     NOT NULL DEFAULT '',
		state       TINYINT UNSIGNED NOT NULL DEFAULT 0,
		state_since DATETIME(3)      NOT NULL,
		fails       TINYINT UNSIGNED NOT NULL DEFAULT 0,
		reviewed_at DATETIME(3)      NULL,
		name        VARCHAR(80)      NOT NULL DEFAULT '',
		created_at  DATETIME(3)      NOT NULL,
		opened_on   DATE             NULL,
		swept_on    DATE             NULL,
		stopped_at  DATETIME(3)      NULL,
		owner_at    DATETIME(3)      NULL,
		uses        VARCHAR(500) CHARACTER SET ascii NOT NULL DEFAULT '',
		PRIMARY KEY (id),
		UNIQUE KEY uq_sites_host (host)
	)` + tableOpts,

	// hours is two bytes an hour of the day: checks, and answers.
	`CREATE TABLE IF NOT EXISTS site_days (
		site_id    INT UNSIGNED      NOT NULL,
		day        DATE              NOT NULL,
		checks     SMALLINT UNSIGNED NOT NULL DEFAULT 0,
		answered   SMALLINT UNSIGNED NOT NULL DEFAULT 0,
		no_reading SMALLINT UNSIGNED NOT NULL DEFAULT 0,
		median_ms  INT UNSIGNED      NULL,
		hours      VARBINARY(48)     NOT NULL DEFAULT '',
		PRIMARY KEY (site_id, day),
		KEY ix_site_days_day (day),
		CONSTRAINT fk_site_days_site FOREIGN KEY (site_id) REFERENCES sites (id) ON DELETE CASCADE
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS site_outages (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		site_id    INT UNSIGNED    NOT NULL,
		started_at DATETIME(3)     NOT NULL,
		ended_at   DATETIME(3)     NULL,
		reason     VARCHAR(24)     NOT NULL DEFAULT '',
		PRIMARY KEY (id),
		KEY ix_site_outages_site (site_id, started_at),
		KEY ix_site_outages_open (ended_at),
		CONSTRAINT fk_site_outages_site FOREIGN KEY (site_id) REFERENCES sites (id) ON DELETE CASCADE
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS site_reviews (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		host       VARCHAR(253) CHARACTER SET ascii NOT NULL,
		why        ENUM('fit','held','report') NOT NULL,
		said       VARCHAR(24)     NOT NULL DEFAULT '',
		n          INT UNSIGNED    NOT NULL DEFAULT 1,
		created_at DATETIME(3)     NOT NULL,
		closed_at  DATETIME(3)     NULL,
		verdict    ENUM('yes','no') NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_site_reviews (host, why)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS site_fit (
		domain     VARCHAR(253) CHARACTER SET ascii NOT NULL,
		created_at DATETIME(3) NOT NULL,
		PRIMARY KEY (domain)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS site_optouts (
		host       VARCHAR(253) CHARACTER SET ascii NOT NULL,
		how        ENUM('owner','robots') NOT NULL,
		created_at DATETIME(3) NOT NULL,
		PRIMARY KEY (host)
	)` + tableOpts,
}
