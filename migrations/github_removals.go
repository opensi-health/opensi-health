package migrations

// githubRemovalsKey makes the mark that somebody took a GitHub account off
// their account here: it is not linked to them again by itself. The row goes
// with the account.
const githubRemovalsKey = 20261228043001

var githubRemovals = []string{
	`CREATE TABLE IF NOT EXISTS github_removals (
		github_id  BIGINT UNSIGNED NOT NULL,
		user_id    BIGINT UNSIGNED NOT NULL,
		removed_at DATETIME(3)     NOT NULL,
		PRIMARY KEY (github_id, user_id),
		KEY ix_github_removals_user (user_id),
		CONSTRAINT fk_github_removals_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
	)` + tableOpts,
}
