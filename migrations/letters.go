package migrations

// lettersKey adds what "Talk to us" needs to the reports: which ones are for
// a person to answer, when a copy of one went out by email, and when it was
// answered.
//
// The key must be higher than every key that has run: a lower one is skipped.
const lettersKey = 20261228031001

var letters = []string{
	`ALTER TABLE issue_reports
		ADD COLUMN direct      TINYINT(1)  NOT NULL DEFAULT 0,
		ADD COLUMN mailed_at   DATETIME(3) NULL,
		ADD COLUMN answered_at DATETIME(3) NULL`,

	// One row for each email, whatever becomes of the messages it is about:
	// a day's emails are counted here. It holds nothing but the time.
	`CREATE TABLE IF NOT EXISTS issue_mails (
		id      BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		sent_at DATETIME(3)     NOT NULL,
		PRIMARY KEY (id),
		KEY ix_issue_mails_sent (sent_at)
	)` + tableOpts,
}
