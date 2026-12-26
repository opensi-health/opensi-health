package migrations

import "gofr.dev/pkg/gofr/migration"

// writtenKey makes the tables of what operators write to people from /admin,
// and the column that says who may be written to.
//
// The key must be higher than every key that has run: a lower one is skipped.
const writtenKey = 20261228046001

// news_ok is 1 where the words somebody joined under allow news before the
// notice that a feature is ready. Every row from before, and every row the
// version before writes, is 0: it was promised that one email and nothing else.
const addNewsOK = `ALTER TABLE waitlist ADD COLUMN news_ok TINYINT(1) NOT NULL DEFAULT 0 AFTER asks`

// written_messages: one text an operator wrote, to people on the waitlist of
// feature, or as the answer to the message issue_id. form names the form it
// was sent with, so that a second press of the same form sends nothing. An
// answer goes with the message it answers.
//
// written_mails: one email of it, to one person. state is waiting, sending,
// sent or failed. taken_at is when the last try began; unsure_at is the first
// try that may have gone out though nobody said so: from then on the key of
// the email, which round is a part of, must not change for a day.
var writtenTables = []string{
	`CREATE TABLE IF NOT EXISTS written_messages (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		form       CHAR(32)        NOT NULL,
		created_at DATETIME(3)     NOT NULL,
		feature    VARCHAR(24)     NOT NULL DEFAULT '',
		issue_id   BIGINT UNSIGNED NULL,
		subject    VARCHAR(200)    NOT NULL,
		body       TEXT            NOT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_written_form (form),
		KEY ix_written_created (created_at),
		CONSTRAINT fk_written_issue FOREIGN KEY (issue_id) REFERENCES issue_reports (id) ON DELETE CASCADE
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS written_mails (
		id         BIGINT UNSIGNED   NOT NULL AUTO_INCREMENT,
		message_id BIGINT UNSIGNED   NOT NULL,
		email      VARCHAR(255)      NOT NULL,
		state      VARCHAR(8)        NOT NULL DEFAULT 'waiting',
		why        VARCHAR(8)        NOT NULL DEFAULT '',
		tries      SMALLINT UNSIGNED NOT NULL DEFAULT 0,
		round      SMALLINT UNSIGNED NOT NULL DEFAULT 1,
		next_at    DATETIME(3)       NOT NULL,
		taken_at   DATETIME(3)       NULL,
		unsure_at  DATETIME(3)       NULL,
		sent_at    DATETIME(3)       NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_written_mail (message_id, email),
		KEY ix_written_due (state, next_at),
		KEY ix_written_email (email),
		KEY ix_written_sent (sent_at),
		CONSTRAINT fk_written_message FOREIGN KEY (message_id) REFERENCES written_messages (id) ON DELETE CASCADE
	)` + tableOpts,
}

// addWritten can run again, as addLetters can: the column is added only where
// it is not there.
func addWritten(d migration.Datasource) error {
	for _, stmt := range writtenTables {
		if _, err := d.SQL.Exec(stmt); err != nil {
			return err
		}
	}

	var there int

	err := d.SQL.QueryRow(`SELECT COUNT(*) FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'waitlist' AND COLUMN_NAME = 'news_ok'`).Scan(&there)
	if err != nil || there > 0 {
		return err
	}

	_, err = d.SQL.Exec(addNewsOK)

	return err
}
