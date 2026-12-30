package migrations

// chatKey makes the tables of the visitor chat (package ask).
//
// GoFr skips a key at or below the newest one it has run: a migration merged
// after this one needs a higher key.
const chatKey = 20270102090001

// chat_days: what the chat cost on a UTC day, in billionths of a dollar, and
// how many questions there were. spent holds the most every call under way can
// cost, and is put right once the call's own usage is known. free_spent is the
// part of it that visitors without an account asked for, shared_spent that of
// those and of Free accounts together.
//
// chat_refusals: how many questions were turned down, by reason.
//
// chat_people: how many questions an account asked on a UTC day. It goes with
// the account, and after two days.
//
// No table has a column for what was asked or answered.
var chatTables = []string{
	`CREATE TABLE IF NOT EXISTS chat_days (
		day        DATE   NOT NULL,
		spent      BIGINT NOT NULL DEFAULT 0,
		free_spent BIGINT NOT NULL DEFAULT 0,
		shared_spent BIGINT NOT NULL DEFAULT 0,
		asked      INT    NOT NULL DEFAULT 0,
		free_asked INT    NOT NULL DEFAULT 0,
		answered   INT    NOT NULL DEFAULT 0,
		looks      INT    NOT NULL DEFAULT 0,
		PRIMARY KEY (day)
	)` + tableOpts,
	`CREATE TABLE IF NOT EXISTS chat_refusals (
		day DATE        NOT NULL,
		why VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
		n   INT         NOT NULL DEFAULT 0,
		PRIMARY KEY (day, why)
	)` + tableOpts,
	`CREATE TABLE IF NOT EXISTS chat_people (
		day     DATE            NOT NULL,
		user_id BIGINT UNSIGNED NOT NULL,
		n       INT             NOT NULL DEFAULT 0,
		PRIMARY KEY (day, user_id),
		KEY ix_chat_people_user (user_id),
		CONSTRAINT fk_chat_people_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
	)` + tableOpts,
}
