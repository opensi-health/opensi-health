package migrations

// issuesKey adds what visitors report through /report-an-issue: a wrong
// status, a missing website, a fault of this site, a question about billing.
//
// The key must be higher than every key that has run: a lower one is skipped.
const issuesKey = 20261226015001

// A report holds what was typed and an address to answer at, if one was
// given. There is no column for an IP address, a user agent or an account.
// closed_at is the operators' switch: a closed report stays.
//
// What people asked for with "Suggest a service" is copied in, so there is
// one list to read. The suggestions table stays as it is. MySQL commits the
// table on its own, so a start cut off before the migration was recorded runs
// both statements again: the copy is made only into an empty table.
var issueTables = []string{
	`CREATE TABLE IF NOT EXISTS issue_reports (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		created_at DATETIME(3)   NOT NULL,
		about      VARCHAR(16)   NOT NULL,
		name       VARCHAR(128)  NOT NULL DEFAULT '',
		link       VARCHAR(512)  NOT NULL DEFAULT '',
		page       VARCHAR(255)  NOT NULL DEFAULT '',
		body       VARCHAR(2000) NOT NULL DEFAULT '',
		email      VARCHAR(254)  NOT NULL DEFAULT '',
		known      TINYINT(1)    NOT NULL DEFAULT 0,
		closed_at  DATETIME(3)   NULL,
		PRIMARY KEY (id),
		KEY ix_issue_reports_open (closed_at, id)
	)` + tableOpts,
	`INSERT INTO issue_reports (created_at, about, name, link)
	  SELECT created_at, 'website', name, url FROM suggestions
	  WHERE NOT EXISTS (SELECT 1 FROM issue_reports) ORDER BY id`,
}
