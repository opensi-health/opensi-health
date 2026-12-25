package migrations

// passwordsKey makes the two tables of signing in with a password.
//
// passwords holds one row for a person who has set one: its argon2id hash,
// with the salt and the cost in it, and the day. pending_passwords holds the
// hash of one typed to open an account until the address is proved, under the
// SHA-256 of what the browser that typed it keeps. It is nobody's until then:
// it is taken once, by that browser alone, or it expires.
const passwordsKey = 20261228025001

var passwords = []string{
	`CREATE TABLE IF NOT EXISTS passwords (
		user_id BIGINT UNSIGNED NOT NULL,
		hash    VARCHAR(255) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
		set_at  DATETIME(3)     NOT NULL,
		PRIMARY KEY (user_id),
		CONSTRAINT fk_passwords_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS pending_passwords (
		id         CHAR(64) CHARACTER SET ascii NOT NULL,
		email      VARCHAR(255)    NOT NULL,
		hash       VARCHAR(255) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
		expires_at DATETIME(3)     NOT NULL,
		PRIMARY KEY (id),
		KEY ix_pending_passwords_expires (expires_at)
	)` + tableOpts,
}
