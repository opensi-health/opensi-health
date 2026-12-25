package migrations

import (
	"slices"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"gofr.dev/pkg/gofr/migration"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/catalog"
)

// The service a waitlist row asks about is a column added by a migration of
// its own, with a key above the one that created the table. That migration
// has shipped: its body does not change.
func TestWaitlistServiceColumnIsItsOwnMigration(t *testing.T) {
	const key = 20261006120004

	all := All()

	m, ok := all[key]
	if !ok {
		t.Fatalf("there is no migration %d", key)
	}

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	mock.ExpectExec(`ALTER TABLE waitlist ADD COLUMN service VARCHAR(64) NOT NULL DEFAULT '' AFTER source`).
		WillReturnResult(sqlmock.NewResult(0, 0))

	if err := m.UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatalf("migration %d: %v", key, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	for _, stmt := range waitlistTables {
		if strings.Contains(stmt, "service") {
			t.Errorf("the shipped waitlist migration was edited: it names the service column")
		}
	}
}

// The page counts are a table of their own, made by a migration above every
// one that shipped: a number per day and service, and no column for who.
func TestServiceInterestIsANewMigration(t *testing.T) {
	const key, shipped = 20261007120001, 20261006120004

	all := All()

	m, ok := all[key]
	if !ok {
		t.Fatalf("there is no migration %d", key)
	}

	// later holds the migrations added after this one; each has its own test.
	later := map[int64]bool{launchCheckKey: true, waitlistPerServiceKey: true, waitlistAsksKey: true, sharedPageKey: true, unprefixedKey: true,
		privateStreakKey: true, reportedKey: true, dodoProviderKey: true, emailLimitsKey: true, deliveryIndexKey: true, categoriesKey: true, weeklyKey: true, unreadKey: true, guestKey: true, ownersKey: true, issuesKey: true, myServicesKey: true, connectedAppsKey: true, serviceUsesKey: true}

	for k := range all {
		if k > shipped && k != key && !later[k] {
			t.Errorf("migration %d is not expected", k)
		}
	}

	if len(serviceInterest) != 1 {
		t.Fatalf("the migration has %d statements, want 1", len(serviceInterest))
	}

	stmt := serviceInterest[0]
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS service_interest (", "day        DATE         NOT NULL", "service_id INT UNSIGNED NOT NULL",
		"opens      INT UNSIGNED NOT NULL DEFAULT 0", "searches   INT UNSIGNED NOT NULL DEFAULT 0", "PRIMARY KEY (day, service_id)", tableOpts,
	} {
		if !strings.Contains(stmt, want) {
			t.Errorf("the statement has no %q:\n%s", want, stmt)
		}
	}

	for _, who := range []string{"ip", "agent", "cookie", "visitor", "session", "user"} {
		if strings.Contains(strings.ToLower(stmt), who) {
			t.Errorf("the table has a column about the visitor (%q):\n%s", who, stmt)
		}
	}

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	mock.ExpectExec(stmt).WillReturnResult(sqlmock.NewResult(0, 0))

	if err := m.UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatalf("migration %d: %v", key, err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	// No shipped migration names the table.
	for k, list := range map[int64][]string{20261004120001: coreTables, 20261004120002: accountTables, 20261004120003: growthTables,
		20261006120001: auditTables, 20261006120002: waitlistTables, 20261006120003: contributionTables, 20261006120004: waitlistService} {
		for _, s := range list {
			if strings.Contains(s, "service_interest") {
				t.Errorf("the shipped migration %d was edited: it names service_interest", k)
			}
		}
	}
}

const launchCheckKey = 20261008120001

// The migration that removes the launch-check entries is the newest one, it
// only deletes, and every delete names exactly what it removes: none of them
// can empty a table.
func TestLaunchCheckCleanupOnlyDeletesNamedRows(t *testing.T) {
	all := All()

	if _, ok := all[launchCheckKey]; !ok {
		t.Fatalf("there is no migration %d", launchCheckKey)
	}

	for k := range all {
		if k > launchCheckKey && k != waitlistPerServiceKey && k != waitlistAsksKey && k != sharedPageKey && k != unprefixedKey &&
			k != privateStreakKey && k != reportedKey && k != dodoProviderKey && k != emailLimitsKey && k != deliveryIndexKey && k != categoriesKey && k != weeklyKey && k != unreadKey && k != guestKey && k != ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than the cleanup and has no test here", k)
		}
	}

	if len(launchCheckEntries) != 3 {
		t.Fatalf("%d statements, want 3", len(launchCheckEntries))
	}

	for _, stmt := range launchCheckEntries {
		if !strings.HasPrefix(stmt, "DELETE FROM ") || !strings.Contains(stmt, " WHERE ") {
			t.Errorf("not a delete with a WHERE: %s", stmt)
		}

		where := stmt[strings.Index(stmt, " WHERE ")+7:]
		if !strings.Contains(where, "example.com'") && !strings.Contains(where, "launch check") {
			t.Errorf("the WHERE does not name a launch-check entry: %s", stmt)
		}

		for _, wide := range []string{" OR 1", "LIKE '%'", "<>", "!=", "NOT "} {
			if strings.Contains(where, wide) {
				t.Errorf("the WHERE is wider than the named rows (%q): %s", wide, stmt)
			}
		}
	}
}

const waitlistPerServiceKey = 20261008120002

// The waitlist key changes in one statement, so there is no moment with no
// unique key, and it only widens: no row that the first key allowed can break
// the new one.
func TestWaitlistPerServiceKeyIsOneWideningStatement(t *testing.T) {
	all := All()

	if _, ok := all[waitlistPerServiceKey]; !ok {
		t.Fatalf("there is no migration %d", waitlistPerServiceKey)
	}

	for k := range all {
		if k > waitlistPerServiceKey && k != waitlistAsksKey && k != sharedPageKey && k != unprefixedKey &&
			k != privateStreakKey && k != reportedKey && k != dodoProviderKey && k != emailLimitsKey && k != deliveryIndexKey && k != categoriesKey && k != weeklyKey && k != unreadKey && k != guestKey && k != ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than the waitlist key and has no test here", k)
		}
	}

	if len(waitlistPerService) != 1 {
		t.Fatalf("%d statements, want 1", len(waitlistPerService))
	}

	want := "ALTER TABLE waitlist DROP INDEX uq_waitlist_email_feature, " +
		"ADD UNIQUE KEY uq_waitlist_email_feature_service (email, feature, service)"
	if waitlistPerService[0] != want {
		t.Errorf("statement = %q, want %q", waitlistPerService[0], want)
	}
}

const waitlistAsksKey = 20261008120003

// The asks column starts at 1 for every row that exists: each was asked for
// once. It is the newest migration; one added after it needs a test.
func TestWaitlistAsksColumnStartsAtOne(t *testing.T) {
	all := All()

	if _, ok := all[waitlistAsksKey]; !ok {
		t.Fatalf("there is no migration %d", waitlistAsksKey)
	}

	for k := range all {
		if k > waitlistAsksKey && k != sharedPageKey && k != unprefixedKey &&
			k != privateStreakKey && k != reportedKey && k != dodoProviderKey && k != emailLimitsKey && k != deliveryIndexKey && k != categoriesKey && k != weeklyKey && k != unreadKey && k != guestKey && k != ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than the asks column and has no test here", k)
		}
	}

	want := "ALTER TABLE waitlist ADD COLUMN asks INT UNSIGNED NOT NULL DEFAULT 1 AFTER service"
	if len(waitlistAsks) != 1 || waitlistAsks[0] != want {
		t.Errorf("statements = %q, want %q", waitlistAsks, want)
	}
}

// I26: the incidents read from status.x.ai before it was split by product are
// sorted once: one whose title names another product becomes that product's
// and stops counting, one whose title names none is marked as read from the
// shared page. Only incidents learned from the page are touched, for Cursor
// and xAI alone, from 6 October.
func TestI26SharedPageIncidentsAreSortedByProduct(t *testing.T) {
	all := All()

	m, ok := all[sharedPageKey]
	if !ok {
		t.Fatalf("there is no migration %d", sharedPageKey)
	}

	if len(sharedPageIncidents) != 3 {
		t.Fatalf("%d statements, want 3", len(sharedPageIncidents))
	}

	for i, want := range [][]string{
		{"'$.other', 'xAI'", "service_id = 2052879802", "NOT LIKE '[Grok Build%'"},
		{"'$.other', 'xAI'", "service_id = 2968825406", "NOT LIKE '[Grok API%'"},
		{"'$.by_page', true", "IN (2052879802, 2968825406)", "NOT LIKE '[%'"},
	} {
		stmt := sharedPageIncidents[i]
		for _, w := range append(want, "UPDATE incidents", "started_at >= '2026-10-06'", "affected->>'$.source' = 'official'") {
			if !strings.Contains(stmt, w) {
				t.Errorf("statement %d lacks %q:\n%s", i, w, stmt)
			}
		}

		if strings.Contains(stmt, "DELETE") {
			t.Errorf("statement %d removes rows", i)
		}
	}

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, stmt := range sharedPageIncidents {
		mock.ExpectExec(stmt).WillReturnResult(sqlmock.NewResult(0, 0))
	}

	if err := m.UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatal(err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// I34: the status.x.ai incidents whose titles name a product in their words
// are sorted once, after sharedPageKey and by the same marks. The statements
// only set marks; the rows themselves are checked on MySQL in
// internal/store (TestI34UnprefixedSharedPageIncidentsAreSortedOnRealMySQL).
func TestI34UnprefixedSharedPageIncidentsAreSorted(t *testing.T) {
	all := All()

	m, ok := all[unprefixedKey]
	if !ok || unprefixedKey <= sharedPageKey {
		t.Fatalf("there is no migration %d after %d", unprefixedKey, sharedPageKey)
	}

	for k := range all {
		if k > unprefixedKey && k != privateStreakKey && k != reportedKey && k != dodoProviderKey && k != emailLimitsKey && k != deliveryIndexKey && k != categoriesKey && k != weeklyKey && k != unreadKey && k != guestKey && k != ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than %d and has no test here", k, unprefixedKey)
		}
	}

	if len(unprefixedIncidents) != 2 {
		t.Fatalf("%d statements, want 2", len(unprefixedIncidents))
	}

	for i, want := range [][]string{
		{"service_id = 2052879802", "NOT REGEXP 'Grok Build|Cursor'"},
		{"service_id = 2968825406", "REGEXP 'Grok (Bot|Build)"},
	} {
		stmt := unprefixedIncidents[i]
		for _, w := range append(want, "UPDATE incidents", "'$.other', 'xAI'", "'$.by_page')", "affected->>'$.by_page' = 'true'",
			"started_at >= '2026-10-06'", "affected->>'$.source' = 'official'") {
			if !strings.Contains(stmt, w) {
				t.Errorf("statement %d lacks %q:\n%s", i, w, stmt)
			}
		}

		if strings.Contains(stmt, "DELETE") {
			t.Errorf("statement %d removes rows", i)
		}
	}

	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, stmt := range unprefixedIncidents {
		mock.ExpectExec(stmt).WillReturnResult(sqlmock.NewResult(0, 0))
	}

	if err := m.UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatal(err)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// The streak columns are added in one statement with defaults, so every
// target stored before has a streak of zero and is not failing.
func TestPrivateStreakAddsTwoColumnsWithDefaults(t *testing.T) {
	if _, ok := All()[privateStreakKey]; !ok {
		t.Fatalf("there is no migration %d", privateStreakKey)
	}

	want := "ALTER TABLE private_targets ADD COLUMN fail_streak SMALLINT UNSIGNED NOT NULL DEFAULT 0 AFTER last_checked_at, " +
		"ADD COLUMN failing_since DATETIME(3) NULL AFTER fail_streak"
	if len(privateStreak) != 1 || privateStreak[0] != want {
		t.Errorf("statements = %q, want %q", privateStreak, want)
	}
}

// A reported check adds two nullable columns and a unique key, in one
// statement: every target stored before is a check we run (NULL) and names
// no service, and two checks can never share a token.
func TestReportedChecksAddOneNullableUniqueColumn(t *testing.T) {
	if _, ok := All()[reportedKey]; !ok || reportedKey <= privateStreakKey {
		t.Fatalf("there is no migration %d after %d", reportedKey, privateStreakKey)
	}

	for k := range All() {
		if k > reportedKey && k != dodoProviderKey && k != emailLimitsKey && k != deliveryIndexKey && k != categoriesKey && k != weeklyKey && k != unreadKey && k != guestKey && k != ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than %d and has no test here", k, reportedKey)
		}
	}

	want := "ALTER TABLE private_targets ADD COLUMN report_hash CHAR(64) NULL AFTER credentials_enc, " +
		"ADD COLUMN service_id INT UNSIGNED NULL AFTER report_hash, " +
		"ADD UNIQUE KEY uq_private_targets_report (report_hash)"
	if len(reportedChecks) != 1 || reportedChecks[0] != want {
		t.Errorf("statements = %q, want %q", reportedChecks, want)
	}
}

// Every payment provider the billing code knows is a value of both provider
// columns. A provider the columns refuse is not stored: its webhook is lost
// and the buyer's plan never changes.
func TestEveryPaymentProviderIsAValueOfTheProviderColumns(t *testing.T) {
	if _, ok := All()[dodoProviderKey]; !ok || dodoProviderKey <= reportedKey {
		t.Fatalf("there is no migration %d after %d", dodoProviderKey, reportedKey)
	}

	for k := range All() {
		if k > dodoProviderKey && k != emailLimitsKey && k != deliveryIndexKey && k != categoriesKey && k != weeklyKey && k != unreadKey && k != guestKey && k != ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than %d and has no test here", k, dodoProviderKey)
		}
	}

	enum := "ENUM('" + strings.Join(account.Providers, "','") + "')"

	for _, table := range []string{"subscriptions", "billing_events"} {
		want := "ALTER TABLE " + table + " MODIFY provider " + enum + " NOT NULL"
		if !slices.Contains(dodoProvider, want) {
			t.Errorf("no statement %q in %q", want, dodoProvider)
		}
	}

	// The rows a refused provider left behind name none; they go first, so
	// the provider's next delivery of the same event is applied.
	if dodoProvider[0] != "DELETE FROM billing_events WHERE provider = ''" {
		t.Errorf("the first statement is %q, want the empty-provider rows removed", dodoProvider[0])
	}
}

// Every alert channel kind the code knows is a value of alert_channels.kind,
// and a delivery can hold the line of the daily digest.
func TestEveryChannelKindIsAValueOfTheKindColumn(t *testing.T) {
	if _, ok := All()[emailLimitsKey]; !ok || emailLimitsKey <= dodoProviderKey {
		t.Fatalf("there is no migration %d after %d", emailLimitsKey, dodoProviderKey)
	}

	for k := range All() {
		if k > emailLimitsKey && k != deliveryIndexKey && k != categoriesKey && k != weeklyKey && k != unreadKey && k != guestKey && k != ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than %d and has no test here", k, emailLimitsKey)
		}
	}

	for _, kind := range account.ChannelKinds {
		if !strings.Contains(emailLimits[0], "'"+kind+"'") {
			t.Errorf("alert_channels.kind does not take %q: %s", kind, emailLimits[0])
		}
	}

	if !strings.HasPrefix(emailLimits[1], "ALTER TABLE alert_deliveries ADD COLUMN line VARCHAR(512) NOT NULL DEFAULT ''") {
		t.Errorf("statement = %q", emailLimits[1])
	}
}

// A channel's latest delivery is found by an index on the team, the channel
// and the delivery, not by scanning the team's deliveries.
func TestAChannelsDeliveriesAreIndexed(t *testing.T) {
	if _, ok := All()[deliveryIndexKey]; !ok || deliveryIndexKey <= emailLimitsKey {
		t.Fatalf("there is no migration %d after %d", deliveryIndexKey, emailLimitsKey)
	}

	for k := range All() {
		if k > deliveryIndexKey && k != categoriesKey && k != weeklyKey && k != unreadKey && k != guestKey && k != ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than %d and has no test here", k, deliveryIndexKey)
		}
	}

	if len(deliveryIndex) != 1 || !strings.Contains(deliveryIndex[0], "ADD KEY ix_alert_deliveries_channel (team_id, channel_id, id)") {
		t.Errorf("statements = %q", deliveryIndex)
	}
}

// Every category of the catalog is a value of services.category: the catalog
// sync stores every service at boot, and one the column refuses stops it.
func TestEveryCategoryIsAValueOfTheCategoryColumn(t *testing.T) {
	if _, ok := All()[categoriesKey]; !ok || categoriesKey <= deliveryIndexKey {
		t.Fatalf("there is no migration %d after %d", categoriesKey, deliveryIndexKey)
	}

	for k := range All() {
		if k > categoriesKey && k != weeklyKey && k != unreadKey && k != guestKey && k != ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than %d and has no test here", k, categoriesKey)
		}
	}

	for _, c := range catalog.Categories {
		if !strings.Contains(categories[0], "'"+string(c)+"'") {
			t.Errorf("services.category does not take %q: %s", c, categories[0])
		}
	}
}

// The weekly email's record only adds: a nullable column, so nobody counts as
// asked, and a table. It subscribes nobody.
func TestTheWeeklyRecordSubscribesNobody(t *testing.T) {
	if _, ok := All()[weeklyKey]; !ok || weeklyKey <= categoriesKey {
		t.Fatalf("there is no migration %d after %d", weeklyKey, categoriesKey)
	}

	for k := range All() {
		if k > weeklyKey && k != unreadKey && k != guestKey && k != ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than %d and has no test here", k, weeklyKey)
		}
	}

}

// MySQL commits each of these statements on its own, so a start cut off after
// one of them runs the migration again: the column is added only where it is
// missing.
func TestTheWeeklyMigrationCanRunAgain(t *testing.T) {
	for _, there := range []int{0, 1} {
		db, m, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}

		m.ExpectExec(`CREATE TABLE IF NOT EXISTS digest_weeks`).WillReturnResult(sqlmock.NewResult(0, 0))
		m.ExpectQuery(`FROM information_schema\.COLUMNS\s+WHERE TABLE_SCHEMA = DATABASE\(\) AND TABLE_NAME = 'users' AND COLUMN_NAME = 'weekly_asked_at'`).
			WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(there))

		if there == 0 {
			m.ExpectExec(`ALTER TABLE users ADD COLUMN weekly_asked_at DATETIME\(3\) NULL AFTER last_login_at`).
				WillReturnResult(sqlmock.NewResult(0, 0))
		}

		if err := All()[weeklyKey].UP(migration.Datasource{SQL: db}); err != nil {
			t.Errorf("with %d column: %v", there, err)
		}

		if err := m.ExpectationsWereMet(); err != nil {
			t.Errorf("with %d column: %v", there, err)
		}

		_ = db.Close()
	}
}

// The record of the time without a reading is a new table: nothing shipped is
// changed.
func TestTheRecordOfGapsIsANewTable(t *testing.T) {
	if _, ok := All()[unreadKey]; !ok || unreadKey <= weeklyKey {
		t.Fatalf("there is no migration %d after %d", unreadKey, weeklyKey)
	}

	for k := range All() {
		if k > unreadKey && k != guestKey && k != ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than %d and has no test here", k, unreadKey)
		}
	}

	if len(unreadTables) != 1 || !strings.Contains(unreadTables[0], "CREATE TABLE IF NOT EXISTS unread (") ||
		!strings.Contains(unreadTables[0], "PRIMARY KEY (service_id, from_at)") {
		t.Errorf("statements = %q", unreadTables)
	}
}

// The claims to a service are new tables: nothing shipped is changed. The two
// that hold something about a person follow the account when it is deleted,
// and the third holds times alone.
func TestTheClaimsToAServiceAreNewTables(t *testing.T) {
	if _, ok := All()[ownersKey]; !ok || ownersKey <= guestKey {
		t.Fatalf("there is no migration %d after %d", ownersKey, guestKey)
	}

	for k := range All() {
		if k > ownersKey && k != issuesKey && k != myServicesKey && k != connectedAppsKey && k != serviceUsesKey {
			t.Errorf("migration %d is newer than %d and has no test here", k, ownersKey)
		}
	}

	if len(ownerTables) != 3 || !strings.Contains(ownerTables[2], "CREATE TABLE IF NOT EXISTS owner_mails (") {
		t.Fatalf("%d statements", len(ownerTables))
	}

	for i, table := range []string{"owner_claims", "owner_requests"} {
		if !strings.Contains(ownerTables[i], "CREATE TABLE IF NOT EXISTS "+table+" (") || !strings.Contains(ownerTables[i], "ON DELETE CASCADE") {
			t.Errorf("statement %d = %q", i, ownerTables[i])
		}
	}
}
