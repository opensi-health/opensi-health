package migrations

// freeProKey makes the table of the Pro plans that were given for free.
const freeProKey = 20261228020001

// free_pro: a row is Pro given to one address for free, until ends_at (a
// midnight, UTC). open_email repeats the address while the row is not over,
// so that an address has at most one at a time; it is NULL once it is over.
// team_id and started_at are set when the owner of the address has signed in.
// raised says that this row, and no payment, is why the team is on Pro.
// mail_until is the end that the last email named, NULL while none went out.
var freeProTables = []string{
	`CREATE TABLE IF NOT EXISTS free_pro (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		email      VARCHAR(255)    NOT NULL,
		open_email VARCHAR(255)    NULL,
		team_id    BIGINT UNSIGNED NULL,
		note       VARCHAR(300)    NOT NULL DEFAULT '',
		raised     TINYINT(1)      NOT NULL DEFAULT 0,
		created_at DATETIME(3)     NOT NULL,
		ends_at    DATETIME(3)     NOT NULL,
		started_at DATETIME(3)     NULL,
		ended_at   DATETIME(3)     NULL,
		ended_by   VARCHAR(8)      NOT NULL DEFAULT '',
		mailed_at  DATETIME(3)     NULL,
		mail_until DATETIME(3)     NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_free_pro_open (open_email),
		KEY ix_free_pro_team (team_id, id),
		KEY ix_free_pro_ended (ended_at),
		CONSTRAINT fk_free_pro_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,
}
