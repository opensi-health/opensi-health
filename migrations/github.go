package migrations

// githubKey makes the table that says whose account a GitHub account signs in
// to, by GitHub's own number for it: an address there can change hands, the
// number can't. It keeps no key of GitHub's.
const githubKey = 20261228041001

var github = []string{
	`CREATE TABLE IF NOT EXISTS github_accounts (
		github_id  BIGINT UNSIGNED NOT NULL,
		user_id    BIGINT UNSIGNED NOT NULL,
		created_at DATETIME(3)     NOT NULL,
		PRIMARY KEY (github_id),
		KEY ix_github_accounts_user (user_id),
		CONSTRAINT fk_github_accounts_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
	)` + tableOpts,
}
