package migrations

// ownersKey makes the tables behind "Is this your service?": who proved
// that a service's domain is theirs, and what they asked us to correct.
const ownersKey = 20261226010001

// owner_claims: a row is one person and one service. token is the value they
// put on their domain, stop the value of the link in their emails that ends
// them. proved_at is NULL until we found the token. The three pairs of times
// are the emails a person can ask for: asked for or due, and sent.
//
// owner_requests: a correction a proven owner asked for. It changes nothing by
// itself: a person compares it with its source and answers it. told_at is when
// the operators were written to about it.
//
// owner_mails: one row for each email that went out, with nothing but its
// time. It outlasts the claim, so the day's count can't be started over.
var ownerTables = []string{
	`CREATE TABLE IF NOT EXISTS owner_claims (
		id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		user_id       BIGINT UNSIGNED NOT NULL,
		service_id    INT UNSIGNED    NOT NULL,
		domain        VARCHAR(253)    NOT NULL,
		token         CHAR(32)        NOT NULL,
		stop          CHAR(32)        NOT NULL,
		created_at    DATETIME(3)     NOT NULL,
		proved_at     DATETIME(3)     NULL,
		proved_by     VARCHAR(8)      NOT NULL DEFAULT '',
		code_asked_at DATETIME(3)     NULL,
		code_sent_at  DATETIME(3)     NULL,
		remind_at     DATETIME(3)     NULL,
		reminded_at   DATETIME(3)     NULL,
		mail_off      TINYINT(1)      NOT NULL DEFAULT 0,
		PRIMARY KEY (id),
		UNIQUE KEY uq_owner_claims (user_id, service_id),
		UNIQUE KEY uq_owner_claims_stop (stop),
		KEY ix_owner_claims_service (service_id, proved_at),
		CONSTRAINT fk_owner_claims_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS owner_requests (
		id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		claim_id    BIGINT UNSIGNED NOT NULL,
		field       VARCHAR(16)     NOT NULL,
		value       VARCHAR(500)    NOT NULL,
		source_url  VARCHAR(500)    NOT NULL,
		state       ENUM('open','done','no') NOT NULL DEFAULT 'open',
		answer      VARCHAR(500)    NOT NULL DEFAULT '',
		created_at  DATETIME(3)     NOT NULL,
		answered_at DATETIME(3)     NULL,
		mailed_at   DATETIME(3)     NULL,
		told_at     DATETIME(3)     NULL,
		PRIMARY KEY (id),
		KEY ix_owner_requests_claim (claim_id, id),
		KEY ix_owner_requests_state (state, id),
		CONSTRAINT fk_owner_requests_claim FOREIGN KEY (claim_id) REFERENCES owner_claims (id) ON DELETE CASCADE
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS owner_mails (
		id      BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		sent_at DATETIME(3)     NOT NULL,
		PRIMARY KEY (id),
		KEY ix_owner_mails_sent (sent_at)
	)` + tableOpts,
}
