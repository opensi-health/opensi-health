package migrations

import "gofr.dev/pkg/gofr/migration"

// myServicesKey makes private_targets hold a team's own services: a website
// or an endpoint we check for them. What a check needs stays on the target;
// what it saw is beside it, so that the many small writes of the checks touch
// tables of their own. A public page reads none of them.
//
// GoFr skips a key at or below the newest one it has run: a migration merged
// after this one needs a higher key.
const myServicesKey = 20261226030001

var myServices = []string{
	// service marks a target added under My services: it runs only while
	// SITES_PRIVATE is on. expect_status 0 is any 2xx or 3xx.
	`ALTER TABLE private_targets
		ADD COLUMN service       TINYINT(1)        NOT NULL DEFAULT 0,
		ADD COLUMN paused_at     DATETIME(3)       NULL,
		ADD COLUMN paused_why    VARCHAR(16)       NOT NULL DEFAULT '',
		ADD COLUMN expect_status SMALLINT UNSIGNED NOT NULL DEFAULT 0,
		ADD COLUMN expect_text   VARCHAR(100)      NOT NULL DEFAULT '',
		ADD COLUMN fail_after    TINYINT UNSIGNED  NOT NULL DEFAULT 3`,

	`CREATE TABLE IF NOT EXISTS private_live (
		target_id   BIGINT UNSIGNED   NOT NULL,
		state       TINYINT UNSIGNED  NOT NULL DEFAULT 0,
		state_since DATETIME(3)       NULL,
		fails       SMALLINT UNSIGNED NOT NULL DEFAULT 0,
		oks         TINYINT UNSIGNED  NOT NULL DEFAULT 0,
		unread      TINYINT UNSIGNED  NOT NULL DEFAULT 0,
		first_fail  DATETIME(3)       NULL,
		first_ok    DATETIME(3)       NULL,
		told_since  DATETIME(3)       NULL,
		last_at     DATETIME(3)       NULL,
		last_reason VARCHAR(24)       NOT NULL DEFAULT '',
		last_code   SMALLINT UNSIGNED NOT NULL DEFAULT 0,
		last_ms     INT UNSIGNED      NOT NULL DEFAULT 0,
		hours       VARCHAR(1024)     NOT NULL DEFAULT '',
		PRIMARY KEY (target_id),
		CONSTRAINT fk_private_live_target FOREIGN KEY (target_id) REFERENCES private_targets (id) ON DELETE CASCADE
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS private_days (
		target_id  BIGINT UNSIGNED   NOT NULL,
		day        DATE              NOT NULL,
		checks     SMALLINT UNSIGNED NOT NULL,
		answered   SMALLINT UNSIGNED NOT NULL,
		no_reading SMALLINT UNSIGNED NOT NULL,
		median_ms  INT UNSIGNED      NOT NULL,
		PRIMARY KEY (target_id, day),
		CONSTRAINT fk_private_days_target FOREIGN KEY (target_id) REFERENCES private_targets (id) ON DELETE CASCADE
	)` + tableOpts,

	// cut marks an end that is only the end of our watching: the service was
	// paused, edited, or turned our checker away while it was not answering.
	`CREATE TABLE IF NOT EXISTS private_outages (
		id         BIGINT UNSIGNED   NOT NULL AUTO_INCREMENT,
		target_id  BIGINT UNSIGNED   NOT NULL,
		started_at DATETIME(3)       NOT NULL,
		ended_at   DATETIME(3)       NULL,
		cut        TINYINT(1)        NOT NULL DEFAULT 0,
		reason     VARCHAR(24)       NOT NULL,
		code       SMALLINT UNSIGNED NOT NULL DEFAULT 0,
		PRIMARY KEY (id),
		UNIQUE KEY uq_private_outages_start (target_id, started_at),
		CONSTRAINT fk_private_outages_target FOREIGN KEY (target_id) REFERENCES private_targets (id) ON DELETE CASCADE
	)` + tableOpts,

	// The channels picked for a service. No row means every channel.
	`CREATE TABLE IF NOT EXISTS private_channels (
		target_id  BIGINT UNSIGNED NOT NULL,
		channel_id BIGINT UNSIGNED NOT NULL,
		PRIMARY KEY (target_id, channel_id),
		KEY ix_private_channels_channel (channel_id),
		CONSTRAINT fk_private_channels_target FOREIGN KEY (target_id) REFERENCES private_targets (id) ON DELETE CASCADE,
		CONSTRAINT fk_private_channels_channel FOREIGN KEY (channel_id) REFERENCES alert_channels (id) ON DELETE CASCADE
	)` + tableOpts,

	// The domains a team has shown to be its own.
	`CREATE TABLE IF NOT EXISTS team_domains (
		team_id   BIGINT UNSIGNED NOT NULL,
		domain    VARCHAR(253) CHARACTER SET ascii NOT NULL,
		proved_at DATETIME(3)     NOT NULL,
		PRIMARY KEY (team_id, domain),
		CONSTRAINT fk_team_domains_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,

	// The websites whose owners asked us not to check them, publicly or for
	// a team. Both sides read it before a check.
	`CREATE TABLE IF NOT EXISTS site_optouts (
		host       VARCHAR(253) CHARACTER SET ascii NOT NULL,
		how        ENUM('owner','robots') NOT NULL,
		created_at DATETIME(3)  NOT NULL,
		PRIMARY KEY (host)
	)` + tableOpts,
}

// addMyServices can run again, as addWeekly can: the columns, which MySQL
// cannot add only where they are missing, are added by one statement and so
// all or none, and only if the schema does not list them. Every table is made
// only if it is not there.
func addMyServices(d migration.Datasource) error {
	var there int

	err := d.SQL.QueryRow(`SELECT COUNT(*) FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'private_targets' AND COLUMN_NAME = 'service'`).Scan(&there)
	if err != nil {
		return err
	}

	stmts := myServices
	if there > 0 {
		stmts = myServices[1:]
	}

	return run(stmts...).UP(d)
}
