// Package migrations holds the GoFr migrations. Keys are timestamps and only
// ever grow; the body of a migration that has shipped is frozen.
package migrations

import (
	"errors"
	"strings"

	"github.com/go-sql-driver/mysql"
	"gofr.dev/pkg/gofr/migration"
)

// All returns every migration, keyed by version.
func All() map[int64]migration.Migrate {
	return map[int64]migration.Migrate{
		20261004120001:        run(coreTables...),
		20261004120002:        run(accountTables...),
		20261004120003:        run(growthTables...),
		20261006120001:        run(auditTables...),
		20261006120002:        run(waitlistTables...),
		20261006120003:        run(contributionTables...),
		20261006120004:        run(waitlistService...),
		20261007120001:        run(serviceInterest...),
		20261008120001:        run(launchCheckEntries...),
		20261008120002:        run(waitlistPerService...),
		20261008120003:        run(waitlistAsks...),
		sharedPageKey:         run(sharedPageIncidents...),
		unprefixedKey:         run(unprefixedIncidents...),
		privateStreakKey:      run(privateStreak...),
		reportedKey:           run(reportedChecks...),
		dodoProviderKey:       run(dodoProvider...),
		emailLimitsKey:        run(emailLimits...),
		deliveryIndexKey:      run(deliveryIndex...),
		categoriesKey:         run(categories...),
		weeklyKey:             {UP: addWeekly},
		alertChoiceKey:        run(alertChoice...),
		alertHistoryKey:       run(alertHistory...),
		removedKey:            run(removedItems...),
		profileKey:            run(profileColumns...),
		alertEmailKey:         run(alertEmailLinks...),
		cancelAtEndKey:        run(cancelAtEnd...),
		unreadKey:             run(unreadTables...),
		guestKey:              run(guests...),
		ownersKey:             run(ownerTables...),
		issuesKey:             run(issueTables...),
		myServicesKey:         {UP: addMyServices},
		connectedAppsKey:      run(connectedApps...),
		serviceUsesKey:        run(serviceUses...),
		sitesKey:              run(sitesTables...),
		humanKey:              run(humanTables...),
		vendorKey:             run(vendorIncidents...),
		freeProKey:            run(freeProTables...),
		passwordsKey:          run(passwords...),
		lettersKey:            {UP: addLetters},
		passkeysKey:           run(passkeys...),
		githubKey:             run(github...),
		offersKey:             run(offersTables...),
		githubRemovalsKey:     run(githubRemovals...),
		alertEmailAtKey:       run(alertEmailAt...),
		lettersOpenKey:        run(lettersOpen...),
		writtenKey:            {UP: addWritten},
		sponsorsKey:           run(sponsors...),
		sponsorChecksKey:      run(sponsorChecks...),
		freeProWordsKey:       run(freeProWords...),
		sponsorSeatsKey:       run(sponsorSeats...),
		appScopeKey:           run(appScope...),
		agentAccountsKey:      run(agentAccounts...),
		settleKey:             run(settle...),
		incidentDeliveriesKey: run(incidentDeliveries...),
		freeProPlacesKey:      run(freeProPlaces...),
		otherCategoryKey:      run(otherCategory...),
		usageKey:              run(usageTables...),
		chatKey:               run(chatTables...),
	}
}

// The stretches in which we had no reading of a service (service_id), or of
// any (0); see engine.Unread.
const unreadKey = 20261224120001

var unreadTables = []string{
	`CREATE TABLE IF NOT EXISTS unread (
		service_id INT UNSIGNED NOT NULL,
		from_at    DATETIME(3)  NOT NULL,
		to_at      DATETIME(3)  NOT NULL,
		PRIMARY KEY (service_id, from_at)
	)` + tableOpts,
}

// sharedPageKey is the migration that sorts the incidents read from
// status.x.ai before the page was split by product.
const sharedPageKey = 20261213120001

// status.x.ai is shared by Cursor ("Grok Build") and xAI's API ("Grok API").
// Until the page was split by product, every incident on it counted against
// both. An incident whose title names another product is marked as that
// product's ("Other xAI product"), so it no longer counts; one whose title
// names no product is marked as read from the shared page. The service IDs
// are catalog.Hash("service", "cursor") and catalog.Hash("service", "xai").
// Only incidents learned from the page since 6 October are touched, and a
// second run changes nothing it changed the first time.
var sharedPageIncidents = []string{
	`UPDATE incidents SET affected = JSON_SET(affected, '$.other', 'xAI')
	  WHERE service_id = 2052879802 AND started_at >= '2026-10-06'
	    AND affected->>'$.source' = 'official'
	    AND affected->>'$.official_title' LIKE '[%'
	    AND affected->>'$.official_title' NOT LIKE '[Grok Build%'`,
	`UPDATE incidents SET affected = JSON_SET(affected, '$.other', 'xAI')
	  WHERE service_id = 2968825406 AND started_at >= '2026-10-06'
	    AND affected->>'$.source' = 'official'
	    AND affected->>'$.official_title' LIKE '[%'
	    AND affected->>'$.official_title' NOT LIKE '[Grok API%'`,
	`UPDATE incidents SET affected = JSON_SET(affected, '$.by_page', true)
	  WHERE service_id IN (2052879802, 2968825406) AND started_at >= '2026-10-06'
	    AND affected->>'$.source' = 'official'
	    AND COALESCE(affected->>'$.official_title', '') NOT LIKE '[%'`,
}

// unprefixedKey is the migration that sorts the incidents from status.x.ai
// whose titles name a product in their words, not in a "[Product]" prefix.
const unprefixedKey = 20261213120002

// sharedPageKey could sort only titles that open with "[Product]". Some carry
// the product in their words: "Elevated error rates affecting Grok Bot",
// "Degraded performance affecting Grok models". Those were marked as read
// from the shared page, product not known, and so still counted against
// Cursor. Cursor is "Grok Build": a title that names Grok and neither "Grok
// Build" nor Cursor is another xAI product's for Cursor. For xAI's API, a
// title that names "Grok Bot" or "Grok Build" is another product's; one that
// names Grok's models stays as it was, since the API serves them. A title
// that names no product stays "product not known" for both. Only incidents
// that sharedPageKey marked by_page are touched, and a second run changes
// nothing: the rows it sorts lose by_page.
var unprefixedIncidents = []string{
	`UPDATE incidents SET affected = JSON_REMOVE(JSON_SET(affected, '$.other', 'xAI'), '$.by_page')
	  WHERE service_id = 2052879802 AND started_at >= '2026-10-06'
	    AND affected->>'$.source' = 'official'
	    AND affected->>'$.by_page' = 'true'
	    AND affected->>'$.official_title' REGEXP '(^|[^A-Za-z])Grok([^A-Za-z]|$)'
	    AND affected->>'$.official_title' NOT REGEXP 'Grok Build|Cursor'`,
	`UPDATE incidents SET affected = JSON_REMOVE(JSON_SET(affected, '$.other', 'xAI'), '$.by_page')
	  WHERE service_id = 2968825406 AND started_at >= '2026-10-06'
	    AND affected->>'$.source' = 'official'
	    AND affected->>'$.by_page' = 'true'
	    AND affected->>'$.official_title' REGEXP 'Grok (Bot|Build)([^A-Za-z]|$)'`,
}

// The entries typed into the live site to check its forms before launch. An
// address on example.com is never a person's (the domain is reserved), and
// the suggestion names are the ones the checks used. On any other database
// these statements remove nothing.
var launchCheckEntries = []string{
	`DELETE FROM waitlist WHERE email IN ('test-hero-alerts@example.com', 'test-signin@example.com', 'test-plan-pro@example.com')`,
	`DELETE FROM contributions WHERE email = 'test-contribute@example.com'`,
	`DELETE FROM suggestions WHERE name LIKE 'TEST Example Provider%(launch check)' OR name = 'deploy-check-please-ignore'`,
}

// One waitlist row for each service a person asks about. The first key held
// one row for an address and a feature, so "alert me about Anthropic" from a
// person already on the list for alerts was dropped. The new key keeps it;
// the same address, feature and service a second time is still one row.
var waitlistPerService = []string{
	`ALTER TABLE waitlist DROP INDEX uq_waitlist_email_feature, ` +
		`ADD UNIQUE KEY uq_waitlist_email_feature_service (email, feature, service)`,
}

// How many times a person asked for the same thing. A row that exists has
// been asked for once.
var waitlistAsks = []string{
	`ALTER TABLE waitlist ADD COLUMN asks INT UNSIGNED NOT NULL DEFAULT 1 AFTER service`,
}

// privateStreakKey adds to each private target how many checks in a row
// have failed, and since when. A customer is alerted when their own key
// fails three checks in a row, and told once more when it passes again.
const privateStreakKey = 20261213120003

var privateStreak = []string{
	`ALTER TABLE private_targets ADD COLUMN fail_streak SMALLINT UNSIGNED NOT NULL DEFAULT 0 AFTER last_checked_at, ` +
		`ADD COLUMN failing_since DATETIME(3) NULL AFTER fail_streak`,
}

// reportedKey lets a private target be a check the customer runs: it holds
// the SHA-256 of its report token and no credentials, and our cron never
// runs it. NULL marks a check we run with the customer's key. service_id is
// the catalog service whose official status is shown beside the check;
// NULL for a target stored before, which names none.
const reportedKey = 20261213190001

var reportedChecks = []string{
	`ALTER TABLE private_targets ADD COLUMN report_hash CHAR(64) NULL AFTER credentials_enc, ` +
		`ADD COLUMN service_id INT UNSIGNED NULL AFTER report_hash, ` +
		`ADD UNIQUE KEY uq_private_targets_report (report_hash)`,
}

// dodoProviderKey lets a subscription and a webhook event be Dodo's. Before
// it, the provider columns took only stripe and razorpay: a Dodo event was
// stored with an empty provider (INSERT IGNORE turns the bad value into a
// warning), its subscription could not be written, and the retry was taken
// for a duplicate of that empty row. Those rows name no provider and are
// removed, so Dodo's next delivery of each event is applied.
const dodoProviderKey = 20261215120001

var dodoProvider = []string{
	`DELETE FROM billing_events WHERE provider = ''`,
	`ALTER TABLE subscriptions MODIFY provider ENUM('stripe','razorpay','dodo') NOT NULL`,
	`ALTER TABLE billing_events MODIFY provider ENUM('stripe','razorpay','dodo') NOT NULL`,
}

// emailLimitsKey lets a team send alerts to Discord, and keeps a free
// team's email alerts for its daily digest: the line the digest gives each
// alert is stored with its delivery until the digest is sent.
const emailLimitsKey = 20261215120002

var emailLimits = []string{
	`ALTER TABLE alert_channels MODIFY kind ENUM('email','slack','webhook','discord') NOT NULL`,
	`ALTER TABLE alert_deliveries ADD COLUMN line VARCHAR(512) NOT NULL DEFAULT '' AFTER error, ` +
		`ADD KEY ix_alert_deliveries_status (status, created_at)`,
}

// categoriesKey adds the categories of coding tools, voice, image and video,
// and agent and context tools. A service of a category the column does not
// take cannot be stored, and the catalog sync that boots the server fails.
const categoriesKey = 20261222120002

var categories = []string{
	`ALTER TABLE services MODIFY category ENUM('llm-api','gateway','inference','coding','app','media','agents','infra') NOT NULL`,
}

// weeklyKey keeps two things about the weekly email. users.weekly_asked_at is
// when a signed-in person answered the offer of it, either way, so it is
// never offered twice. digest_weeks says what became of a week: how many
// sends failed and were tried again, and why nothing, or not all, went out.
const weeklyKey = 20261223000001

const weeklyWeeks = `CREATE TABLE IF NOT EXISTS digest_weeks (
		week     CHAR(8)      NOT NULL,
		failed   INT UNSIGNED NOT NULL DEFAULT 0,
		note     VARCHAR(255) NOT NULL DEFAULT '',
		noted_at DATETIME(3)  NOT NULL,
		PRIMARY KEY (week)
	)` + tableOpts

// guestKey is the migration that lets alerts be set up without an account: a
// team may have no owner, and guest_links holds the hash of the link that
// manages such a team. where_hash names the place its alerts go to, so that
// one place is set up once. Every statement can run again.
const guestKey = 20261225000001

var guests = []string{
	`ALTER TABLE teams MODIFY owner_id BIGINT UNSIGNED NULL`,
	`CREATE TABLE IF NOT EXISTS guest_links (
		token_hash CHAR(64)        NOT NULL,
		team_id    BIGINT UNSIGNED NOT NULL,
		where_hash CHAR(64)        NOT NULL,
		created_at DATETIME(3)     NOT NULL,
		PRIMARY KEY (token_hash),
		UNIQUE KEY uq_guest_links_team (team_id),
		UNIQUE KEY uq_guest_links_where (where_hash),
		CONSTRAINT fk_guest_links_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,
}

// addWeekly can run again. MySQL commits each table change on its own, so a
// start cut off before the migration was recorded leaves a part of it done.
// The table is made only if it is not there, and the column, which MySQL
// cannot add that way, only if the schema does not list it.
func addWeekly(d migration.Datasource) error {
	if _, err := d.SQL.Exec(weeklyWeeks); err != nil {
		return err
	}

	var there int

	err := d.SQL.QueryRow(`SELECT COUNT(*) FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'users' AND COLUMN_NAME = 'weekly_asked_at'`).Scan(&there)
	if err != nil || there > 0 {
		return err
	}

	_, err = d.SQL.Exec(`ALTER TABLE users ADD COLUMN weekly_asked_at DATETIME(3) NULL AFTER last_login_at`)

	return err
}

// cancelAtEndKey keeps that a subscription was cancelled at the end of its
// period: it stays active until then, and the Billing page says that it ends
// and that nothing more is charged.
const cancelAtEndKey = 20261228010006

var cancelAtEnd = []string{
	`ALTER TABLE subscriptions ADD COLUMN cancel_at_period_end TINYINT(1) NOT NULL DEFAULT 0 AFTER current_period_end`,
}

// alertChoiceKey lets an alert go to the channels chosen for it, and a
// channel have a name. channel_ids is NULL for every channel, those added
// later included, as every alert went before; otherwise it lists the IDs of
// the channels chosen. The ID of a channel that is removed stays in it and
// leads nowhere, so that the channel can be put back.
const alertChoiceKey = 20261228010001

var alertChoice = []string{
	`ALTER TABLE alert_rules ADD COLUMN channel_ids JSON NULL AFTER min_severity`,
	`ALTER TABLE alert_channels ADD COLUMN name VARCHAR(64) NOT NULL DEFAULT '' AFTER kind`,
}

// alertHistoryKey keeps with each delivery what the history shows of it: the
// service, the alert's heading and what the channel was called. The text of
// an alert that did not arrive is kept for some days in a table of its own,
// so that it can be sent again.
const alertHistoryKey = 20261228010002

var alertHistory = []string{
	`ALTER TABLE alert_deliveries ADD COLUMN service_id INT UNSIGNED NOT NULL DEFAULT 0 AFTER incident_id, ` +
		`ADD COLUMN subject VARCHAR(255) NOT NULL DEFAULT '' AFTER event, ` +
		`ADD COLUMN channel VARCHAR(64) NOT NULL DEFAULT '' AFTER subject, ` +
		`ADD KEY ix_alert_deliveries_history (team_id, id)`,
	`CREATE TABLE IF NOT EXISTS alert_messages (
		delivery_id BIGINT UNSIGNED NOT NULL,
		team_id     BIGINT UNSIGNED NOT NULL,
		body        MEDIUMTEXT      NOT NULL,
		created_at  DATETIME(3)     NOT NULL,
		PRIMARY KEY (delivery_id),
		KEY ix_alert_messages_created (created_at),
		CONSTRAINT fk_alert_messages_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,
}

// removedKey keeps what was just removed for the few minutes in which the
// removal can be taken back: alerts, or a channel with its secret still
// sealed. A sweep every minute deletes what is older.
const removedKey = 20261228010003

var removedItems = []string{
	`CREATE TABLE IF NOT EXISTS removed_items (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		team_id    BIGINT UNSIGNED NOT NULL,
		body       MEDIUMTEXT      NOT NULL,
		removed_at DATETIME(3)     NOT NULL,
		PRIMARY KEY (id),
		KEY ix_removed_items_at (removed_at),
		CONSTRAINT fk_removed_items_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,
}

// deliveryIndexKey indexes a channel's deliveries, so the latest delivery of
// each channel, which the dashboard shows as Last alert, is one lookup and
// not a scan of every delivery the team ever had.
const deliveryIndexKey = 20261222120001

var deliveryIndex = []string{
	`ALTER TABLE alert_deliveries ADD KEY ix_alert_deliveries_channel (team_id, channel_id, id)`,
}

// profileKey adds what a person chooses about their own account: the time
// zone the signed-in pages show times in (” is UTC), and the address their
// alerts go to (NULL is the one they sign in with). Both are one statement,
// so a run that fails leaves neither.
const profileKey = 20261228010004

var profileColumns = []string{
	`ALTER TABLE users ADD COLUMN time_zone VARCHAR(64) NOT NULL DEFAULT '' AFTER google_sub, ` +
		`ADD COLUMN alert_email VARCHAR(255) NULL AFTER time_zone, ` +
		`ADD KEY ix_users_alert_email (alert_email)`,
}

// alertEmailKey adds the links that confirm an alert address. An address is
// used for alerts only once its link was: until then it is a row here and
// nothing else. token_hash is the SHA-256 of the token in the link.
const alertEmailKey = 20261228010005

var alertEmailLinks = []string{
	`CREATE TABLE IF NOT EXISTS alert_email_links (
		token_hash CHAR(64)        NOT NULL,
		user_id    BIGINT UNSIGNED NOT NULL,
		email      VARCHAR(255)    NOT NULL,
		created_at DATETIME(3)     NOT NULL,
		expires_at DATETIME(3)     NOT NULL,
		used_at    DATETIME(3)     NULL,
		PRIMARY KEY (token_hash),
		KEY ix_alert_email_links_user (user_id),
		KEY ix_alert_email_links_expires (expires_at),
		CONSTRAINT fk_alert_email_links_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
	)` + tableOpts,
}

// vendorKey adds the incidents as the vendors' own status pages tell them:
// one row for one incident of a page, whichever services it touched. A
// vendor's identifier can differ from another by case alone. It only adds a
// table.
const vendorKey = 20261228010007

var vendorIncidents = []string{
	`CREATE TABLE IF NOT EXISTS vendor_incidents (
		page          VARCHAR(100) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
		vendor_id     VARCHAR(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
		also_ids      JSON          NOT NULL,
		url           VARCHAR(512)  NOT NULL DEFAULT '',
		title         VARCHAR(1000) NOT NULL,
		level         VARCHAR(40)   NOT NULL DEFAULT '',
		maintenance   TINYINT(1)    NOT NULL DEFAULT 0,
		posted_at     DATETIME(3)   NULL,
		resolved_at   DATETIME(3)   NULL,
		impact_start  DATETIME(3)   NULL,
		impact_end    DATETIME(3)   NULL,
		impact_from   VARCHAR(8)    NOT NULL DEFAULT '',
		impact_text   TEXT          NOT NULL,
		parts         JSON          NOT NULL,
		part_ids      JSON          NOT NULL,
		updates       JSON          NOT NULL,
		origin        VARCHAR(8)    NOT NULL,
		first_read_at DATETIME(3)   NOT NULL,
		read_at       DATETIME(3)   NOT NULL,
		PRIMARY KEY (page, vendor_id),
		KEY ix_vendor_incidents_posted (posted_at)
	)` + tableOpts,
}

// The service a waitlist row asks about: "alert me about OpenAI" is kept as
// the service's slug. It is empty for a row that is not about one service, and
// for every row stored before the column was there.
var waitlistService = []string{
	`ALTER TABLE waitlist ADD COLUMN service VARCHAR(64) NOT NULL DEFAULT '' AFTER source`,
}

// run makes a migration of statements. MySQL commits each ALTER and CREATE by
// itself, and GoFr records the version only once all of them ran: a process
// stopped in between runs the same statements again at its next start. So
// every statement has to be safe to run twice. A CREATE TABLE says IF NOT
// EXISTS; for an ALTER, see applied.
func run(stmts ...string) migration.Migrate {
	return migration.Migrate{UP: func(d migration.Datasource) error {
		for _, s := range stmts {
			if _, err := d.SQL.Exec(s); err != nil && !applied(s, err) {
				return err
			}
		}

		return nil
	}}
}

// The errors MySQL answers an ALTER with that adds what is already there, or
// drops what is gone.
const (
	errDuplicateColumn = 1060
	errDuplicateKey    = 1061
	errNothingToDrop   = 1091
)

// applied reports whether err says that the ALTER stmt ran before. MySQL
// names only the first column or key it finds, and says nothing of the
// others in the same statement. That is enough here for one reason: in
// MySQL 8.0 an ALTER is atomic, so either all of its clauses took effect or
// none did, and the one thing that adds these columns is this very statement.
// It would not be enough for a column that something else may have added: a
// migration must never add a column or key that another one adds, and a
// shipped statement is never edited to add one more. A key is dropped by an
// ALTER that does nothing else.
func applied(stmt string, err error) bool {
	var my *mysql.MySQLError

	return strings.HasPrefix(stmt, "ALTER TABLE ") && errors.As(err, &my) &&
		(my.Number == errDuplicateColumn || my.Number == errDuplicateKey || my.Number == errNothingToDrop && strings.Contains(stmt, " DROP KEY "))
}

const tableOpts = ` ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci`

// Every time column is DATETIME(3) holding UTC.
var coreTables = []string{
	// IDs of services and monitors are derived from the catalog (FNV-32a), so
	// they are assigned by the application rather than auto-incremented.
	`CREATE TABLE IF NOT EXISTS services (
		id           INT UNSIGNED NOT NULL,
		slug         VARCHAR(64)  NOT NULL,
		name         VARCHAR(128) NOT NULL,
		category     ENUM('llm-api','gateway','inference','app','infra') NOT NULL,
		official_url VARCHAR(512) NOT NULL DEFAULT '',
		enabled      TINYINT(1)   NOT NULL DEFAULT 1,
		PRIMARY KEY (id),
		UNIQUE KEY uq_services_slug (slug)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS monitors (
		id         INT UNSIGNED NOT NULL,
		service_id INT UNSIGNED NOT NULL,
		kind       VARCHAR(32)  NOT NULL,
		target     VARCHAR(255) NOT NULL,
		tier       VARCHAR(16)  NOT NULL DEFAULT '',
		every_s    INT UNSIGNED NOT NULL,
		enabled    TINYINT(1)   NOT NULL DEFAULT 1,
		PRIMARY KEY (id),
		UNIQUE KEY uq_monitors_target (service_id, kind, target),
		CONSTRAINT fk_monitors_service FOREIGN KEY (service_id) REFERENCES services (id)
	)` + tableOpts,

	// Raw probe results. One partition per day; the daily cron adds the days
	// ahead and drops the days past RETENTION_DAYS. No foreign keys: a
	// partitioned InnoDB table cannot have them, and dropping a partition has
	// to stay a metadata operation.
	`CREATE TABLE IF NOT EXISTS probes (
		monitor_id INT UNSIGNED      NOT NULL,
		at         DATETIME(3)       NOT NULL,
		region     CHAR(3)           NOT NULL,
		class      TINYINT UNSIGNED  NOT NULL,
		ttft_ms    SMALLINT UNSIGNED NULL,
		total_ms   SMALLINT UNSIGNED NOT NULL,
		http       SMALLINT UNSIGNED NOT NULL,
		PRIMARY KEY (monitor_id, at, region)
	)` + tableOpts + `
	PARTITION BY RANGE (TO_DAYS(at)) (
		PARTITION pmax VALUES LESS THAN MAXVALUE
	)`,

	`CREATE TABLE IF NOT EXISTS rollups (
		monitor_id   INT UNSIGNED NOT NULL,
		grain        ENUM('1m','1h','1d') NOT NULL,
		bucket       DATETIME(3)  NOT NULL,
		n            INT UNSIGNED NOT NULL,
		ok           INT UNSIGNED NOT NULL,
		ttft_p50_ms  INT UNSIGNED NULL,
		ttft_p95_ms  INT UNSIGNED NULL,
		total_p50_ms INT UNSIGNED NOT NULL DEFAULT 0,
		total_p95_ms INT UNSIGNED NOT NULL DEFAULT 0,
		total_p99_ms INT UNSIGNED NOT NULL DEFAULT 0,
		PRIMARY KEY (monitor_id, grain, bucket),
		KEY ix_rollups_grain_bucket (grain, bucket)
	)` + tableOpts,

	// The incident ID is minted by the engine (it is needed for a URL before
	// the row is written), hence no AUTO_INCREMENT.
	`CREATE TABLE IF NOT EXISTS incidents (
		id                  BIGINT UNSIGNED  NOT NULL,
		service_id          INT UNSIGNED     NOT NULL,
		severity            TINYINT UNSIGNED NOT NULL,
		started_at          DATETIME(3)      NOT NULL,
		resolved_at         DATETIME(3)      NULL,
		official_started_at DATETIME(3)      NULL,
		summary             VARCHAR(512)     NOT NULL,
		affected            JSON             NOT NULL,
		PRIMARY KEY (id),
		KEY ix_incidents_service (service_id, started_at),
		KEY ix_incidents_started (started_at)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS official_events (
		id       BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		service  VARCHAR(64)  NOT NULL,
		state    VARCHAR(24)  NOT NULL,
		title    VARCHAR(255) NOT NULL,
		started  DATETIME(3)  NOT NULL,
		resolved DATETIME(3)  NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_official_event (service, started)
	)` + tableOpts,

	// Counts only. An IP address is never written; per-IP limits live in memory.
	`CREATE TABLE IF NOT EXISTS crowd_reports (
		service_id INT UNSIGNED NOT NULL,
		bucket     DATETIME(3)  NOT NULL,
		n          INT UNSIGNED NOT NULL,
		PRIMARY KEY (service_id, bucket)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS eval_runs (
		id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		monitor_id  INT UNSIGNED    NOT NULL,
		started_at  DATETIME(3)     NOT NULL,
		finished_at DATETIME(3)     NULL,
		score       DECIMAL(5,2)    NOT NULL DEFAULT 0,
		n_prompts   INT UNSIGNED    NOT NULL DEFAULT 0,
		n_passed    INT UNSIGNED    NOT NULL DEFAULT 0,
		PRIMARY KEY (id),
		KEY ix_eval_runs_monitor (monitor_id, started_at)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS eval_results (
		run_id      BIGINT UNSIGNED NOT NULL,
		prompt_id   VARCHAR(48)     NOT NULL,
		passed      TINYINT(1)      NOT NULL,
		score       DECIMAL(5,2)    NOT NULL,
		latency_ms  INT UNSIGNED    NOT NULL DEFAULT 0,
		answer_hash CHAR(64)        NOT NULL DEFAULT '',
		PRIMARY KEY (run_id, prompt_id),
		CONSTRAINT fk_eval_results_run FOREIGN KEY (run_id) REFERENCES eval_runs (id) ON DELETE CASCADE
	)` + tableOpts,

	// Estimated spend, so the cost guard and /admin survive a restart.
	`CREATE TABLE IF NOT EXISTS spend_daily (
		day        DATE          NOT NULL,
		service_id INT UNSIGNED  NOT NULL,
		kind       VARCHAR(32)   NOT NULL,
		calls      INT UNSIGNED  NOT NULL DEFAULT 0,
		usd        DECIMAL(12,6) NOT NULL DEFAULT 0,
		PRIMARY KEY (day, service_id, kind)
	)` + tableOpts,
}

var accountTables = []string{
	`CREATE TABLE IF NOT EXISTS users (
		id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		email         VARCHAR(255) NOT NULL,
		name          VARCHAR(128) NOT NULL DEFAULT '',
		google_sub    VARCHAR(64)  NULL,
		created_at    DATETIME(3)  NOT NULL,
		last_login_at DATETIME(3)  NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_users_email (email),
		UNIQUE KEY uq_users_google (google_sub)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS teams (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		name       VARCHAR(128) NOT NULL,
		owner_id   BIGINT UNSIGNED NOT NULL,
		plan       ENUM('free','pro','team','enterprise') NOT NULL DEFAULT 'free',
		created_at DATETIME(3)  NOT NULL,
		PRIMARY KEY (id),
		KEY ix_teams_owner (owner_id),
		CONSTRAINT fk_teams_owner FOREIGN KEY (owner_id) REFERENCES users (id)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS team_members (
		team_id    BIGINT UNSIGNED NOT NULL,
		user_id    BIGINT UNSIGNED NOT NULL,
		role       ENUM('owner','member') NOT NULL DEFAULT 'member',
		created_at DATETIME(3) NOT NULL,
		PRIMARY KEY (team_id, user_id),
		KEY ix_team_members_user (user_id),
		CONSTRAINT fk_team_members_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE,
		CONSTRAINT fk_team_members_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
	)` + tableOpts,

	// id is the SHA-256 of the cookie value: a database read never yields a
	// usable session token.
	`CREATE TABLE IF NOT EXISTS sessions (
		id         CHAR(64)        NOT NULL,
		user_id    BIGINT UNSIGNED NOT NULL,
		team_id    BIGINT UNSIGNED NOT NULL,
		csrf       CHAR(64)        NOT NULL,
		created_at DATETIME(3)     NOT NULL,
		expires_at DATETIME(3)     NOT NULL,
		PRIMARY KEY (id),
		KEY ix_sessions_user (user_id),
		KEY ix_sessions_expires (expires_at),
		CONSTRAINT fk_sessions_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS magic_links (
		token_hash CHAR(64)     NOT NULL,
		email      VARCHAR(255) NOT NULL,
		created_at DATETIME(3)  NOT NULL,
		expires_at DATETIME(3)  NOT NULL,
		used_at    DATETIME(3)  NULL,
		PRIMARY KEY (token_hash),
		KEY ix_magic_links_email (email, created_at)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS subscriptions (
		id                 BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		team_id            BIGINT UNSIGNED NOT NULL,
		provider           ENUM('stripe','razorpay') NOT NULL,
		external_id        VARCHAR(128) NOT NULL,
		customer_id        VARCHAR(128) NOT NULL DEFAULT '',
		plan               ENUM('free','pro','team','enterprise') NOT NULL,
		status             VARCHAR(24)  NOT NULL,
		current_period_end DATETIME(3)  NULL,
		updated_at         DATETIME(3)  NOT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_subscriptions_team (team_id),
		UNIQUE KEY uq_subscriptions_external (provider, external_id),
		CONSTRAINT fk_subscriptions_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,

	// One row per webhook event ever processed: the insert is the idempotency
	// check.
	`CREATE TABLE IF NOT EXISTS billing_events (
		provider    ENUM('stripe','razorpay') NOT NULL,
		event_id    VARCHAR(128) NOT NULL,
		received_at DATETIME(3)  NOT NULL,
		PRIMARY KEY (provider, event_id)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS alert_rules (
		id           BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT,
		team_id      BIGINT UNSIGNED  NOT NULL,
		user_id      BIGINT UNSIGNED  NOT NULL,
		service_id   INT UNSIGNED     NOT NULL,
		kind         ENUM('status','drift') NOT NULL DEFAULT 'status',
		min_severity TINYINT UNSIGNED NOT NULL DEFAULT 1,
		enabled      TINYINT(1)       NOT NULL DEFAULT 1,
		created_at   DATETIME(3)      NOT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_alert_rules (team_id, service_id, kind),
		KEY ix_alert_rules_service (service_id, enabled),
		CONSTRAINT fk_alert_rules_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,

	// target is what the UI may show (an email address, or a masked hint for
	// a URL). secret_enc is the AES-256-GCM ciphertext of the real Slack or
	// webhook URL and signing secret; it is write-only from the UI.
	`CREATE TABLE IF NOT EXISTS alert_channels (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		team_id    BIGINT UNSIGNED NOT NULL,
		kind       ENUM('email','slack','webhook') NOT NULL,
		target     VARCHAR(512)    NOT NULL,
		secret_enc VARBINARY(4096) NULL,
		enabled    TINYINT(1)      NOT NULL DEFAULT 1,
		created_at DATETIME(3)     NOT NULL,
		PRIMARY KEY (id),
		KEY ix_alert_channels_team (team_id),
		CONSTRAINT fk_alert_channels_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS alert_deliveries (
		id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		team_id     BIGINT UNSIGNED NOT NULL,
		rule_id     BIGINT UNSIGNED NOT NULL,
		channel_id  BIGINT UNSIGNED NOT NULL,
		incident_id BIGINT UNSIGNED NOT NULL DEFAULT 0,
		event       VARCHAR(24)     NOT NULL,
		dedupe_key  CHAR(64)        NOT NULL,
		status      VARCHAR(16)     NOT NULL,
		error       VARCHAR(255)    NOT NULL DEFAULT '',
		created_at  DATETIME(3)     NOT NULL,
		sent_at     DATETIME(3)     NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_alert_deliveries_dedupe (dedupe_key),
		KEY ix_alert_deliveries_team (team_id, created_at)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS private_targets (
		id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		team_id         BIGINT UNSIGNED NOT NULL,
		name            VARCHAR(128)    NOT NULL,
		kind            VARCHAR(32)     NOT NULL,
		base_url        VARCHAR(512)    NOT NULL DEFAULT '',
		model           VARCHAR(255)    NOT NULL DEFAULT '',
		credentials_enc VARBINARY(4096) NOT NULL,
		every_s         INT UNSIGNED    NOT NULL DEFAULT 300,
		enabled         TINYINT(1)      NOT NULL DEFAULT 1,
		last_class      TINYINT UNSIGNED NULL,
		last_ttft_ms    INT UNSIGNED    NULL,
		last_checked_at DATETIME(3)     NULL,
		created_at      DATETIME(3)     NOT NULL,
		PRIMARY KEY (id),
		KEY ix_private_targets_team (team_id),
		CONSTRAINT fk_private_targets_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS api_keys (
		id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		team_id      BIGINT UNSIGNED NOT NULL,
		name         VARCHAR(128)    NOT NULL,
		key_hash     CHAR(64)        NOT NULL,
		prefix       VARCHAR(16)     NOT NULL,
		created_at   DATETIME(3)     NOT NULL,
		last_used_at DATETIME(3)     NULL,
		revoked_at   DATETIME(3)     NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_api_keys_hash (key_hash),
		KEY ix_api_keys_team (team_id),
		CONSTRAINT fk_api_keys_team FOREIGN KEY (team_id) REFERENCES teams (id) ON DELETE CASCADE
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS api_usage (
		team_id BIGINT UNSIGNED NOT NULL,
		month   CHAR(7)         NOT NULL,
		calls   BIGINT UNSIGNED NOT NULL DEFAULT 0,
		PRIMARY KEY (team_id, month)
	)` + tableOpts,
}

var growthTables = []string{
	`CREATE TABLE IF NOT EXISTS newsletter_subscribers (
		id              BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		email           VARCHAR(255) NOT NULL,
		token_hash      CHAR(64)     NOT NULL,
		created_at      DATETIME(3)  NOT NULL,
		confirmed_at    DATETIME(3)  NULL,
		unsubscribed_at DATETIME(3)  NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_newsletter_email (email),
		KEY ix_newsletter_token (token_hash)
	)` + tableOpts,

	// Monthly reliability reports, generated once and served from here.
	`CREATE TABLE IF NOT EXISTS reports (
		month        CHAR(7)     NOT NULL,
		generated_at DATETIME(3) NOT NULL,
		body         JSON        NOT NULL,
		PRIMARY KEY (month)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS suggestions (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		name       VARCHAR(128) NOT NULL,
		url        VARCHAR(512) NOT NULL DEFAULT '',
		created_at DATETIME(3)  NOT NULL,
		PRIMARY KEY (id)
	)` + tableOpts,
}

// The audit log: what was done in a team, by whom, and what was refused.
// Rows are only ever inserted, and removed by retention. There is no foreign
// key on purpose: a row has to outlive the user, the key or the channel it
// names. No default either: the code writes every column. A secret, an IP
// address or a user agent is never written here.
var auditTables = []string{
	`CREATE TABLE IF NOT EXISTS audit_log (
		id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		at            DATETIME(3)     NOT NULL,
		team_id       BIGINT UNSIGNED NOT NULL,
		actor_user_id BIGINT UNSIGNED NOT NULL,
		action        VARCHAR(48)     NOT NULL,
		target_type   VARCHAR(24)     NOT NULL,
		target_id     VARCHAR(64)     NOT NULL,
		outcome       VARCHAR(8)      NOT NULL,
		detail        VARCHAR(512)    NOT NULL,
		PRIMARY KEY (id),
		KEY ix_audit_log_team_at (team_id, at DESC, id DESC),
		KEY ix_audit_log_at (at DESC, id DESC)
	)` + tableOpts,
}

// An offer made on /contribute: API credits, sponsorship or help with the
// code. It holds the offer and the address to answer it at, never a key.
var contributionTables = []string{
	`CREATE TABLE IF NOT EXISTS contributions (
		id         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		kind       VARCHAR(16)   NOT NULL,
		email      VARCHAR(254)  NOT NULL,
		provider   VARCHAR(120)  NOT NULL DEFAULT '',
		note       VARCHAR(1000) NOT NULL DEFAULT '',
		created_at DATETIME(3)   NOT NULL,
		PRIMARY KEY (id),
		KEY ix_contributions_kind (kind, id)
	)` + tableOpts,
}

// The waitlist and the weekly email's send record. A waitlist row is one
// address waiting for one feature: no account, no IP address, no user agent.
// claimed_at is set while its one go-live notice is being sent, notified_at
// once it was. A digest_sends row is the claim of one subscriber's mail for
// one ISO week: the insert is the "exactly once", as in billing_events.
var waitlistTables = []string{
	`CREATE TABLE IF NOT EXISTS waitlist (
		id          BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
		email       VARCHAR(255) NOT NULL,
		feature     VARCHAR(24)  NOT NULL,
		source      VARCHAR(64)  NOT NULL,
		created_at  DATETIME(3)  NOT NULL,
		claimed_at  DATETIME(3)  NULL,
		notified_at DATETIME(3)  NULL,
		PRIMARY KEY (id),
		UNIQUE KEY uq_waitlist_email_feature (email, feature),
		KEY ix_waitlist_feature (feature, id),
		KEY ix_waitlist_pending (notified_at, feature)
	)` + tableOpts,

	`CREATE TABLE IF NOT EXISTS digest_sends (
		subscriber_id BIGINT UNSIGNED NOT NULL,
		week          CHAR(8)     NOT NULL,
		claimed_at    DATETIME(3) NOT NULL,
		sent_at       DATETIME(3) NULL,
		PRIMARY KEY (subscriber_id, week),
		KEY ix_digest_sends_week (week, sent_at)
	)` + tableOpts,
}

// How often each provider's page is opened and searched for, a number per
// day, so that the home board can rank by it. Counts only: an IP address, a
// cookie or a user agent is never written.
var serviceInterest = []string{
	`CREATE TABLE IF NOT EXISTS service_interest (
		day        DATE         NOT NULL,
		service_id INT UNSIGNED NOT NULL,
		opens      INT UNSIGNED NOT NULL DEFAULT 0,
		searches   INT UNSIGNED NOT NULL DEFAULT 0,
		PRIMARY KEY (day, service_id)
	)` + tableOpts,
}

// alertEmailAtKey keeps when a person confirmed their alert address. The link
// that stops alerts to an address is signed with it, so a link made before a
// confirmation does not undo it. NULL is an address confirmed before this, or
// none.
const alertEmailAtKey = 20261228010008

var alertEmailAt = []string{
	`ALTER TABLE users ADD COLUMN alert_email_at DATETIME(3) NULL AFTER alert_email`,
}

// otherCategoryKey adds the category of the big services outside the subject
// of the site (see categoriesKey for what happens without it).
const otherCategoryKey = 20261231010001

var otherCategory = []string{
	`ALTER TABLE services MODIFY category ENUM('llm-api','gateway','inference','coding','app','media','agents','infra','other') NOT NULL`,
}
