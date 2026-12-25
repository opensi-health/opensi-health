package migrations

// passkeysKey makes the table of the passkeys people sign in with: one row
// for each, under the SHA-256 of its ID. handle is the random name an
// authenticator keeps for the account, the same for all of one person's, and
// record is what checks a signature: a public key and its counter, never a
// secret.
const passkeysKey = 20261228040001

var passkeys = []string{
	`CREATE TABLE IF NOT EXISTS passkeys (
		id         CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
		user_id    BIGINT UNSIGNED NOT NULL,
		handle     CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
		name       VARCHAR(80)     NOT NULL,
		record     TEXT CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
		created_at DATETIME(3)     NOT NULL,
		used_at    DATETIME(3)     NULL,
		PRIMARY KEY (id),
		KEY ix_passkeys_user (user_id),
		CONSTRAINT fk_passkeys_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
	)` + tableOpts,
}
