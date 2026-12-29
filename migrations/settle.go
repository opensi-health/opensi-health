package migrations

// settleKey lets a held name lapse, and keeps when the operators were last
// written to of what waits for them.
const settleKey = 20261230010001

var settle = []string{
	`ALTER TABLE site_reviews MODIFY verdict ENUM('yes','no','lapsed') NULL`,

	// A name that already waits for its owner waits its days from now.
	`ALTER TABLE site_reviews ADD COLUMN held_from DATETIME(3) NULL`,
	`UPDATE site_reviews SET held_from = UTC_TIMESTAMP(3) WHERE why = 'held' AND said = 'name' AND closed_at IS NULL AND held_from IS NULL`,

	`CREATE TABLE IF NOT EXISTS operator_mails (
		kind    VARCHAR(24) CHARACTER SET ascii NOT NULL,
		sent_at DATETIME(3) NOT NULL,
		n       SMALLINT UNSIGNED NOT NULL DEFAULT 0,
		PRIMARY KEY (kind)
	)` + tableOpts,
}
