package migrations

// appScopeKey adds what a person allowed an app: its own services alone, as
// every connection made before this, or its alerts too. An app that was
// allowed less has to ask again.
const appScopeKey = 20261229010001

var appScope = []string{
	`ALTER TABLE app_grants ADD COLUMN scope VARCHAR(60) CHARACTER SET ascii NOT NULL DEFAULT 'projects' AFTER host`,
}

// agentAccountsKey holds the accounts an agent opened by itself. The team and
// its placeholder owner are rows like any other; this one says which they
// are, until a person takes the team over and after. A key is a token of the
// team's one connection that has no end date of its own.
const agentAccountsKey = 20261229010002

var agentAccounts = []string{
	`CREATE TABLE IF NOT EXISTS agent_accounts (
		team_id    BIGINT UNSIGNED NOT NULL,
		user_id    BIGINT UNSIGNED NOT NULL,
		agent      VARCHAR(80)     NOT NULL,
		claim_hash CHAR(64) CHARACTER SET ascii NULL,
		created_at DATETIME(3)     NOT NULL,
		warned_at  DATETIME(3)     NULL,
		claimed_at DATETIME(3)     NULL,
		PRIMARY KEY (team_id),
		UNIQUE KEY uq_agent_accounts_user (user_id),
		UNIQUE KEY uq_agent_accounts_claim (claim_hash),
		KEY ix_agent_accounts_created (created_at),
		CONSTRAINT fk_agent_accounts_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,
	`ALTER TABLE app_tokens MODIFY kind ENUM('code','access','refresh','key') NOT NULL`,
	// When a payment page was last opened for the team: it is not removed while
	// a payment for it may still come in.
	`ALTER TABLE teams ADD COLUMN checkout_at DATETIME(3) NULL`,
}
