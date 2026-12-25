package migrations

// connectedAppsKey makes the two tables of the apps a person connects to
// their account, Claude for one. app_grants is one connection: who allowed
// it, for which team, and what the app calls itself. app_tokens holds the
// SHA-256 of what the app was given and never the thing itself; a row lives
// until it expires, so that a refresh token used a second time is noticed.
const connectedAppsKey = 20261226030050

var connectedApps = []string{
	`CREATE TABLE IF NOT EXISTS app_grants (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		user_id    BIGINT UNSIGNED NOT NULL,
		team_id    BIGINT UNSIGNED NOT NULL,
		client     CHAR(64) CHARACTER SET ascii NOT NULL,
		name       VARCHAR(80)     NOT NULL,
		host       VARCHAR(253)    NOT NULL,
		created_at DATETIME(3)     NOT NULL,
		used_at    DATETIME(3)     NULL,
		PRIMARY KEY (id),
		KEY ix_app_grants_user (user_id, id),
		KEY ix_app_grants_team (team_id),
		CONSTRAINT fk_app_grants_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE,
		CONSTRAINT fk_app_grants_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,

	// redirect and challenge are those of a code: the address it was sent to
	// and the proof its taker has to give.
	`CREATE TABLE IF NOT EXISTS app_tokens (
		hash       CHAR(64) CHARACTER SET ascii NOT NULL,
		grant_id   BIGINT UNSIGNED NOT NULL,
		kind       ENUM('code','access','refresh') NOT NULL,
		redirect   CHAR(64) CHARACTER SET ascii NOT NULL DEFAULT '',
		challenge  VARCHAR(128) CHARACTER SET ascii NOT NULL DEFAULT '',
		created_at DATETIME(3)     NOT NULL,
		expires_at DATETIME(3)     NOT NULL,
		spent_at   DATETIME(3)     NULL,
		PRIMARY KEY (hash),
		KEY ix_app_tokens_grant (grant_id),
		KEY ix_app_tokens_expires (expires_at),
		CONSTRAINT fk_app_tokens_grant FOREIGN KEY (grant_id) REFERENCES app_grants (id) ON DELETE CASCADE
	)` + tableOpts,
}

// serviceUsesKey adds the AI services a team says one of its own services
// uses, so that an alert can say what those report at that moment. They are
// one value, "3,17,42": it is always read and written whole.
const serviceUsesKey = 20261226030051

var serviceUses = []string{
	`CREATE TABLE IF NOT EXISTS private_uses (
		target_id  BIGINT UNSIGNED NOT NULL,
		services   VARCHAR(255) CHARACTER SET ascii NOT NULL,
		PRIMARY KEY (target_id),
		CONSTRAINT fk_private_uses_target FOREIGN KEY (target_id) REFERENCES private_targets (id) ON DELETE CASCADE
	)` + tableOpts,
}
