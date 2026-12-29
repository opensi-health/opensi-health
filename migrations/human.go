package migrations

// humanKey stands above the keys of the sponsors' places and below those of the
// agents, which were written before it and wait for their own releases: GoFr
// skips a key that is lower than one that has run.
const humanKey = 20261228090001

var humanTables = []string{
	`CREATE TABLE IF NOT EXISTS human_feed (
 id TINYINT PRIMARY KEY, next_at DATETIME(3) NOT NULL, failures INT UNSIGNED NOT NULL DEFAULT 0,
 minutes TINYINT UNSIGNED NOT NULL DEFAULT 1, read_at DATETIME(3) NULL, snapshot MEDIUMBLOB NULL
)` + tableOpts,
	`INSERT IGNORE INTO human_feed(id,next_at) VALUES (1,UTC_TIMESTAMP(3))`,
	`CREATE TABLE IF NOT EXISTS human_watches (
 user_id BIGINT UNSIGNED NOT NULL, target VARCHAR(128) NOT NULL, schedule VARCHAR(16) NOT NULL, since DATETIME(3) NULL,
 PRIMARY KEY(user_id,target), FOREIGN KEY(user_id) REFERENCES users (id) ON DELETE CASCADE
)` + tableOpts,
	`CREATE TABLE IF NOT EXISTS human_deliveries (
 user_id BIGINT UNSIGNED NOT NULL, opening BINARY(32) NOT NULL, bucket CHAR(10) NOT NULL, ordinal TINYINT UNSIGNED NOT NULL,
 claimed_at DATETIME(3) NOT NULL, sent_at DATETIME(3) NULL,
 PRIMARY KEY(user_id,opening), UNIQUE KEY daily(user_id,bucket,ordinal), KEY sent(sent_at),
 FOREIGN KEY(user_id) REFERENCES users (id) ON DELETE CASCADE
)` + tableOpts,
	`CREATE TABLE IF NOT EXISTS human_passes (
 checkout_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
 user_id BIGINT UNSIGNED NOT NULL, product VARCHAR(128) NOT NULL, test_mode BOOLEAN NOT NULL,
 payment_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin UNIQUE,
 opened_at DATETIME(3) NOT NULL, expires_at DATETIME(3) NULL, revoked BOOLEAN NOT NULL DEFAULT FALSE,
 FOREIGN KEY(user_id) REFERENCES users (id) ON DELETE CASCADE
)` + tableOpts,
}
