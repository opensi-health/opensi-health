package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

var at = time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

const atSQL = "2026-10-04 12:00:00.000"

func mock(t *testing.T) (*Store, sqlmock.Sqlmock) {
	t.Helper()

	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := m.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet expectations: %v", err)
		}

		_ = db.Close()
	})

	return New(db), m
}

// teamTables are the tables whose rows belong to one team.
var teamTables = []string{
	"alert_rules", "alert_channels", "private_targets", "api_keys", "subscriptions", "team_members",
}

// system lists the statements that are allowed to touch a team table without
// a team filter, and why. Anything else that does is a scoping bug.
var system = map[string]string{
	"APIKeyByHash":           "authentication: the key hash is the credential",
	"TouchAPIKey":            "usage flush: the ID comes from APIKeyByHash",
	"DuePrivateTargets":      "probe cron: reads every team's due targets",
	"ReportedTarget":         "report endpoint: the token hash is the credential",
	"MatchingRules":          "dispatcher: finds every team's rules for a service",
	"matchingRules":          "MatchingRules and TeamMatchingRules, which adds `r.team_id = ?`",
	"ChannelsOfTeams":        "dispatcher: the channels of the teams whose rules matched, by team_id IN (...)",
	"NotDue":                 "dispatcher: the ids of every team's alerts and places set up since a change",
	"DigestDue":              "digest cron: reads every team's alerts kept for the daily digest",
	"AlertEmailsSince":       "dispatcher: counts the site's alert emails against the daily cap",
	"SubscriptionByExternal": "billing webhook: finds the team by the provider's ID",
	"Memberships":            "sign-in and the team switcher: lists the user's own memberships",
	"SessionByID":            "session lookup: joins on the session's own team",
	"CreateAlertRule":        "insert: team_id is a column of the new row",
	"CreateAlertChannel":     "insert: team_id is a column of the new row",
	"CreatePrivateTarget":    "insert: team_id is a column of the new row",
	"CreateAPIKey":           "insert: team_id is a column of the new row",
	"UpsertSubscription":     "insert: team_id is a column of the new row",
	"AddMember":              "insert: team_id is a column of the new row",
}

var filter = regexp.MustCompile(`(?i)\b(\w+\.)?team_id\s*=\s*\?`)

// TestEveryTeamStatementIsScoped reads the SQL out of the repository source
// and fails for any statement on a team-owned table that has no
// `team_id = ?`. It is what keeps a handler from ever fetching, changing or
// deleting another team's row by ID: the filter is in the statement, so
// there is no code path that forgets it.
func TestEveryTeamStatementIsScoped(t *testing.T) {
	fset := token.NewFileSet()
	checked := 0

	for _, file := range []string{"account_repo.go", "notify_repo.go", "profile_repo.go"} {
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}

		consts := map[string]string{}

		ast.Inspect(f, func(n ast.Node) bool {
			if vs, ok := n.(*ast.ValueSpec); ok && len(vs.Names) == 1 && len(vs.Values) == 1 {
				if lit, ok := vs.Values[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					consts[vs.Names[0].Name], _ = strconv.Unquote(lit.Value)
				}
			}

			return true
		})

		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil {
				continue
			}

			// The SQL of a method: its string literals, with the column-list
			// constants it concatenates.
			var sb strings.Builder

			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BasicLit:
					if x.Kind == token.STRING {
						s, _ := strconv.Unquote(x.Value)
						sb.WriteString(s + " ")
					}
				case *ast.Ident:
					sb.WriteString(consts[x.Name] + " ")
				}

				return true
			})

			sql := sb.String()

			for _, table := range teamTables {
				if !regexp.MustCompile(`(?i)\b(FROM|UPDATE|INTO|JOIN)\s+` + table + `\b`).MatchString(sql) {
					continue
				}

				checked++

				if filter.MatchString(sql) {
					continue
				}

				if _, ok := system[fn.Name.Name]; !ok {
					t.Errorf("%s: %s touches %s without `team_id = ?`", file, fn.Name.Name, table)
				}
			}
		}
	}

	// A guard that inspects nothing would pass forever.
	if checked < 25 {
		t.Fatalf("only %d statements were inspected; the source scan is broken", checked)
	}
}

// A row of team A, addressed by its ID from team B, is not found: the
// statement carries both, and MySQL matches nothing.
func TestDeletesAndUpdatesBindTheTeam(t *testing.T) {
	ctx := context.Background()

	cases := map[string]struct {
		sql  string
		args []driver.Value
		call func(s *Store) (bool, error)
	}{
		"private target": {
			`DELETE FROM private_targets WHERE team_id = ? AND id = ?`, []driver.Value{uint64(2), uint64(41)},
			func(s *Store) (bool, error) { return s.DeletePrivateTarget(ctx, 2, 41) },
		},
		"alert rule": {
			`DELETE FROM alert_rules WHERE team_id = ? AND id = ?`, []driver.Value{uint64(2), uint64(41)},
			func(s *Store) (bool, error) { return s.DeleteAlertRule(ctx, 2, 41) },
		},
		"alert channel": {
			`DELETE FROM alert_channels WHERE team_id = ? AND id = ?`, []driver.Value{uint64(2), uint64(41)},
			func(s *Store) (bool, error) { return s.DeleteAlertChannel(ctx, 2, 41) },
		},
		"api key": {
			`UPDATE api_keys SET revoked_at = ? WHERE team_id = ? AND id = ? AND revoked_at IS NULL`,
			[]driver.Value{atSQL, uint64(2), uint64(41)},
			func(s *Store) (bool, error) { return s.RevokeAPIKey(ctx, 2, 41, at) },
		},
	}

	for name, c := range cases {
		// Team B's attempt on team A's row: no row matches, nothing changes.
		s, m := mock(t)

		m.ExpectExec(regexp.QuoteMeta(c.sql)).WithArgs(c.args...).WillReturnResult(sqlmock.NewResult(0, 0))

		if ok, err := c.call(s); ok || err != nil {
			t.Errorf("%s: a statement that matched no row reported %v, %v", name, ok, err)
		}

		// The owner's attempt: one row.
		s, m = mock(t)
		m.ExpectExec(regexp.QuoteMeta(c.sql)).WithArgs(c.args...).WillReturnResult(sqlmock.NewResult(0, 1))

		if ok, err := c.call(s); !ok || err != nil {
			t.Errorf("%s: %v, %v", name, ok, err)
		}
	}
}

func TestListsBindTheTeam(t *testing.T) {
	ctx := context.Background()

	s, m := mock(t)
	m.ExpectQuery(`FROM private_targets p WHERE p\.team_id = \? ORDER BY`).WithArgs(uint64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	if list, err := s.PrivateTargets(ctx, 2); err != nil || len(list) != 0 {
		t.Fatalf("PrivateTargets = %v, %v", list, err)
	}

	s, m = mock(t)
	m.ExpectQuery(`FROM api_keys\s+WHERE team_id = \? ORDER BY`).WithArgs(uint64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "prefix", "created_at", "last_used_at", "revoked_at"}).
			AddRow(5, "ci", "opensi_ab12c", []byte("2026-10-01 08:00:00.000"), nil, nil))

	keys, err := s.APIKeys(ctx, 2)
	if err != nil || len(keys) != 1 {
		t.Fatalf("APIKeys = %v, %v", keys, err)
	}

	if k := keys[0]; k.Prefix != "opensi_ab12c" || !k.CreatedAt.Equal(time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)) ||
		!k.LastUsedAt.IsZero() || !k.RevokedAt.IsZero() {
		t.Fatalf("key = %+v", k)
	}

	// The channel listing never selects the ciphertext itself.
	s, m = mock(t)
	m.ExpectQuery(`SELECT c.id, c.team_id, c.kind, c.name, c.target, c.secret_enc IS NOT NULL, c.enabled, .*, c.created_at,.*FROM alert_channels c.*WHERE c.team_id = \?`).
		WithArgs(uint64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "team_id", "kind", "name", "target", "has", "enabled", "left", "created_at", "st", "err", "at", "delivered"}).
			AddRow(3, 2, "webhook", "", "hooks.example.com ••••abcd", true, true, false, "2026-10-01 08:00:00", "", "", nil, false))

	chans, err := s.AlertChannels(ctx, 2)
	if err != nil || len(chans) != 1 || !chans[0].HasSecret || chans[0].SecretEnc != nil {
		t.Fatalf("AlertChannels = %+v, %v", chans, err)
	}
}

func TestConsumeMagicLinkIsOneStatement(t *testing.T) {
	ctx := context.Background()
	update := regexp.QuoteMeta(`UPDATE magic_links SET used_at = ? WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?`)

	// Used, expired or unknown: the UPDATE matches nothing and no email is read.
	s, m := mock(t)
	m.ExpectExec(update).WithArgs(atSQL, "hash", atSQL).WillReturnResult(sqlmock.NewResult(0, 0))

	if email, ok, err := s.ConsumeMagicLink(ctx, "hash", at); ok || email != "" || err != nil {
		t.Fatalf("spent link: %q, %v, %v", email, ok, err)
	}

	s, m = mock(t)
	m.ExpectExec(update).WithArgs(atSQL, "hash", atSQL).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery(`SELECT email, created_at FROM magic_links WHERE token_hash = \?`).WithArgs("hash").
		WillReturnRows(sqlmock.NewRows([]string{"email", "created_at"}).AddRow("ada@example.com", at))
	// The other half of the same email, link or code, ends with it.
	m.ExpectExec(regexp.QuoteMeta(`UPDATE magic_links SET used_at = ? WHERE email = ? AND created_at = ? AND used_at IS NULL`)).
		WithArgs(atSQL, "ada@example.com", sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))

	if email, ok, err := s.ConsumeMagicLink(ctx, "hash", at); !ok || email != "ada@example.com" || err != nil {
		t.Fatalf("fresh link: %q, %v, %v", email, ok, err)
	}
}

// Opening a sign-in link only looks: one SELECT, and nothing is written.
func TestMagicLinkUsableOnlyReads(t *testing.T) {
	ctx := context.Background()
	query := regexp.QuoteMeta(`SELECT 1 FROM magic_links WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?`)

	s, m := mock(t)
	m.ExpectQuery(query).WithArgs("hash", atSQL).WillReturnRows(sqlmock.NewRows([]string{"1"}))

	if ok, err := s.MagicLinkUsable(ctx, "hash", at); ok || err != nil {
		t.Fatalf("spent link: %v, %v", ok, err)
	}

	s, m = mock(t)
	m.ExpectQuery(query).WithArgs("hash", atSQL).WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow(1))

	if ok, err := s.MagicLinkUsable(ctx, "hash", at); !ok || err != nil {
		t.Fatalf("fresh link: %v, %v", ok, err)
	}
}

func TestBillingEventInsertIsTheIdempotencyCheck(t *testing.T) {
	ctx := context.Background()
	insert := `INSERT INTO billing_events \(provider, event_id, received_at\) VALUES \(\?, \?, \?\)\s+ON DUPLICATE KEY UPDATE event_id = event_id`

	s, m := mock(t)
	m.ExpectExec(insert).WithArgs("stripe", "evt_1", atSQL).WillReturnResult(sqlmock.NewResult(0, 1))

	if fresh, err := s.InsertBillingEvent(ctx, "stripe", "evt_1", at); !fresh || err != nil {
		t.Fatalf("first insert: %v, %v", fresh, err)
	}

	// The primary key already holds the event: zero rows, not an error.
	s, m = mock(t)
	m.ExpectExec(insert).WithArgs("stripe", "evt_1", atSQL).WillReturnResult(sqlmock.NewResult(0, 0))

	if fresh, err := s.InsertBillingEvent(ctx, "stripe", "evt_1", at); fresh || err != nil {
		t.Fatalf("duplicate insert: %v, %v", fresh, err)
	}
}

func TestSessionLookupFiltersOnExpiryAndMembership(t *testing.T) {
	s, m := mock(t)

	m.ExpectQuery(`JOIN team_members m ON m\.team_id = s\.team_id AND m\.user_id = s\.user_id\s+WHERE s\.id = \? AND s\.expires_at > \?`).
		WithArgs("hash", atSQL).
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "team_id", "csrf", "expires_at", "email", "name", "tname", "plan", "role", "seat", "zone", "alert"}).
			AddRow("hash", 1, 2, "csrf", "2026-11-03 12:00:00.000", "ada@example.com", "Ada", "Ada's team", "pro", "owner", 1, "Asia/Kolkata", "ops@example.org"))

	r, ok, err := s.SessionByID(context.Background(), "hash", at)
	if err != nil || !ok {
		t.Fatalf("SessionByID: %v, %v", ok, err)
	}

	if r.TimeZone != "Asia/Kolkata" || r.AlertEmail != "ops@example.org" {
		t.Fatalf("the person's own settings = %+v", r)
	}

	if r.TeamID != 2 || r.Plan != "pro" || r.Role != RoleOwner || r.Seat != 1 || !r.ExpiresAt.Equal(at.Add(30*24*time.Hour)) {
		t.Fatalf("row = %+v", r)
	}

	s, m = mock(t)
	m.ExpectQuery(`FROM sessions s`).WithArgs("gone", atSQL).WillReturnRows(sqlmock.NewRows([]string{"id"}))

	if _, ok, err := s.SessionByID(context.Background(), "gone", at); ok || err != nil {
		t.Fatalf("missing session: %v, %v", ok, err)
	}
}

func TestAddAPIUsageAccumulates(t *testing.T) {
	s, m := mock(t)

	m.ExpectExec(regexp.QuoteMeta(`ON DUPLICATE KEY UPDATE calls = calls + ?`)).
		WithArgs(uint64(2), "2026-10", int64(17), int64(17)).WillReturnResult(sqlmock.NewResult(0, 1))

	if err := s.AddAPIUsage(context.Background(), 2, "2026-10", 17); err != nil {
		t.Fatal(err)
	}
}

// Confirm and unsubscribe share one token, so the confirm link stays in the
// subscriber's mailbox after they unsubscribe. Opening it again (a second
// click, a mail scanner) must not undo the unsubscribe: coming back takes a
// new signup, which resets the row.
func TestConfirmNewsletterCannotUndoAnUnsubscribe(t *testing.T) {
	ctx := context.Background()
	count := `SELECT COUNT\(\*\) FROM newsletter_subscribers WHERE token_hash = \? AND unsubscribed_at IS NULL`
	update := `UPDATE newsletter_subscribers SET confirmed_at = COALESCE\(confirmed_at, \?\)\s+WHERE token_hash = \? AND unsubscribed_at IS NULL`

	// Unsubscribed, or unknown: no live row holds the token, nothing is written.
	s, m := mock(t)
	m.ExpectQuery(count).WithArgs("hash").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(0))

	if ok, err := s.ConfirmNewsletter(ctx, "hash", at); ok || err != nil {
		t.Fatalf("token of an unsubscribed address: %v, %v", ok, err)
	}

	s, m = mock(t)
	m.ExpectQuery(count).WithArgs("hash").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
	m.ExpectExec(update).WithArgs(atSQL, "hash").WillReturnResult(sqlmock.NewResult(0, 1))

	if ok, err := s.ConfirmNewsletter(ctx, "hash", at); !ok || err != nil {
		t.Fatalf("pending signup: %v, %v", ok, err)
	}

	// A second click changes no row and is still a success.
	s, m = mock(t)
	m.ExpectQuery(count).WithArgs("hash").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
	m.ExpectExec(update).WithArgs(atSQL, "hash").WillReturnResult(sqlmock.NewResult(0, 0))

	if ok, err := s.ConfirmNewsletter(ctx, "hash", at); !ok || err != nil {
		t.Fatalf("second click: %v, %v", ok, err)
	}
}

// Opening a link only reads: one SELECT by the token's hash.
func TestNewsletterByTokenOnlyReads(t *testing.T) {
	ctx := context.Background()
	q := `SELECT email, confirmed_at, unsubscribed_at FROM newsletter_subscribers WHERE token_hash = \?`

	s, m := mock(t)
	m.ExpectQuery(q).WithArgs("hash").WillReturnRows(sqlmock.NewRows([]string{"email", "confirmed_at", "unsubscribed_at"}).
		AddRow("ada@example.com", nil, nil))

	if n, ok, err := s.NewsletterByToken(ctx, "hash"); err != nil || !ok || n.Email != "ada@example.com" || n.Confirmed || n.Unsubscribed {
		t.Fatalf("NewsletterByToken = %+v, %v, %v", n, ok, err)
	}

	s, m = mock(t)
	m.ExpectQuery(q).WithArgs("none").WillReturnRows(sqlmock.NewRows([]string{"email", "confirmed_at", "unsubscribed_at"}))

	if _, ok, err := s.NewsletterByToken(ctx, "none"); err != nil || ok {
		t.Fatalf("unknown token: %v, %v", ok, err)
	}
}

var errDown = errors.New("connection refused")

// Every write binds exactly what it was given, and a database error comes
// back to the caller instead of being swallowed.
func TestAccountWrites(t *testing.T) {
	ctx := context.Background()
	later := at.Add(30 * 24 * time.Hour)

	const laterSQL = "2026-11-03 12:00:00.000"

	cases := map[string]struct {
		sql  string
		args []driver.Value
		call func(s *Store) error
	}{
		"link google": {
			`UPDATE users SET google_sub = ?, name = IF(name = '', ?, name) WHERE id = ?`, []driver.Value{"g-1", "Ada", uint64(7)},
			func(s *Store) error { return s.LinkGoogle(ctx, 7, "g-1", "Ada") },
		},
		"touch login": {
			`UPDATE users SET last_login_at = ? WHERE id = ?`, []driver.Value{atSQL, uint64(7)},
			func(s *Store) error { return s.TouchLogin(ctx, 7, at) },
		},
		"set plan": {
			`UPDATE teams SET plan = ? WHERE id = ?`, []driver.Value{"pro", uint64(2)},
			func(s *Store) error { return s.SetTeamPlan(ctx, 2, "pro") },
		},
		"create session": {
			`INSERT INTO sessions (id, user_id, team_id, csrf, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
			[]driver.Value{"hash", uint64(7), uint64(2), "csrf", atSQL, laterSQL},
			func(s *Store) error { return s.CreateSession(ctx, "hash", 7, 2, "csrf", at, later) },
		},
		"delete session": {
			`DELETE FROM sessions WHERE id = ?`, []driver.Value{"hash"},
			func(s *Store) error { return s.DeleteSession(ctx, "hash") },
		},
		"create magic link": {
			`INSERT INTO magic_links (token_hash, email, created_at, expires_at) VALUES (?, ?, ?, ?)`,
			[]driver.Value{"hash", "ada@example.com", atSQL, laterSQL},
			func(s *Store) error { return s.CreateMagicLink(ctx, "hash", "ada@example.com", at, later) },
		},
		"release billing event": {
			`DELETE FROM billing_events WHERE provider = ? AND event_id = ?`, []driver.Value{"stripe", "evt_1"},
			func(s *Store) error { return s.DeleteBillingEvent(ctx, "stripe", "evt_1") },
		},
		// No period end is NULL, and an empty customer keeps the stored one.
		"upsert subscription": {
			`ON DUPLICATE KEY UPDATE provider = ?, external_id = ?, customer_id = IF(? = '', customer_id, ?)`,
			[]driver.Value{
				uint64(2), "stripe", "sub_1", "", "pro", "active", nil, false, atSQL,
				"stripe", "sub_1", "", "", "pro", "active", nil, false, atSQL,
			},
			func(s *Store) error {
				return s.UpsertSubscription(ctx, Subscription{TeamID: 2, Provider: "stripe", ExternalID: "sub_1", Plan: "pro", Status: "active", UpdatedAt: at})
			},
		},
		"upsert subscription with a period": {
			`INSERT INTO subscriptions (team_id, provider, external_id, customer_id, plan, status, current_period_end, cancel_at_period_end, updated_at)`,
			[]driver.Value{
				uint64(2), "razorpay", "sub_2", "cust_1", "team", "pending", laterSQL, true, atSQL,
				"razorpay", "sub_2", "cust_1", "cust_1", "team", "pending", laterSQL, true, atSQL,
			},
			func(s *Store) error {
				return s.UpsertSubscription(ctx, Subscription{
					TeamID: 2, Provider: "razorpay", ExternalID: "sub_2", CustomerID: "cust_1", Plan: "team", Status: "pending",
					CurrentPeriodEnd: later, CancelAtPeriodEnd: true, UpdatedAt: at,
				})
			},
		},
		"touch api key": {
			`UPDATE api_keys SET last_used_at = ? WHERE id = ?`, []driver.Value{atSQL, uint64(5)},
			func(s *Store) error { return s.TouchAPIKey(ctx, 5, at) },
		},
		"save probe result": {
			`UPDATE private_targets SET last_class = ?, last_ttft_ms = ?, last_checked_at = ?, fail_streak = ?, failing_since = ?
		  WHERE team_id = ? AND id = ?`,
			[]driver.Value{uint8(0), 420, atSQL, 0, nil, uint64(2), uint64(41)},
			func(s *Store) error {
				return s.SavePrivateResult(ctx, 2, 41, PrivateResult{Class: 0, TTFTMS: 420, At: at})
			},
		},
		// A probe that measured no first token stores NULL, not -1.
		"save probe result without ttft": {
			`UPDATE private_targets SET last_class = ?, last_ttft_ms = ?, last_checked_at = ?, fail_streak = ?, failing_since = ?
		  WHERE team_id = ? AND id = ?`,
			[]driver.Value{uint8(6), nil, atSQL, 3, atSQL, uint64(2), uint64(41)},
			func(s *Store) error {
				return s.SavePrivateResult(ctx, 2, 41, PrivateResult{Class: 6, TTFTMS: -1, At: at, Streak: 3, FailingSince: at})
			},
		},
		"insert newsletter": {
			`INSERT IGNORE INTO newsletter_subscribers (email, token_hash, created_at) VALUES (?, ?, ?)`,
			[]driver.Value{"ada@example.com", "hash", atSQL},
			func(s *Store) error { return s.InsertNewsletter(ctx, "ada@example.com", "hash", at) },
		},
		"reset newsletter": {
			`UPDATE newsletter_subscribers SET token_hash = ?, confirmed_at = NULL, unsubscribed_at = NULL WHERE email = ?`,
			[]driver.Value{"hash", "ada@example.com"},
			func(s *Store) error { return s.ResetNewsletter(ctx, "ada@example.com", "hash") },
		},
	}

	for name, c := range cases {
		s, m := mock(t)
		m.ExpectExec(regexp.QuoteMeta(c.sql)).WithArgs(c.args...).WillReturnResult(sqlmock.NewResult(0, 1))

		if err := c.call(s); err != nil {
			t.Errorf("%s: %v", name, err)
		}

		s, m = mock(t)
		m.ExpectExec(regexp.QuoteMeta(c.sql)).WithArgs(c.args...).WillReturnError(errDown)

		if err := c.call(s); !errors.Is(err, errDown) {
			t.Errorf("%s: a failed statement reported %v", name, err)
		}
	}
}

func TestAccountInserts(t *testing.T) {
	ctx := context.Background()

	cases := map[string]struct {
		sql  string
		args []driver.Value
		call func(s *Store) (uint64, error)
	}{
		// No Google subject is NULL, so the unique index does not see it.
		"user by magic link": {
			`INSERT INTO users (email, name, google_sub, created_at) VALUES (?, ?, ?, ?)`, []driver.Value{"ada@example.com", "", nil, atSQL},
			func(s *Store) (uint64, error) { return s.CreateUser(ctx, "ada@example.com", "", "", at) },
		},
		"user by google": {
			`INSERT INTO users (email, name, google_sub, created_at) VALUES (?, ?, ?, ?)`, []driver.Value{"ada@example.com", "Ada", "g-1", atSQL},
			func(s *Store) (uint64, error) { return s.CreateUser(ctx, "ada@example.com", "Ada", "g-1", at) },
		},
		"api key": {
			`INSERT INTO api_keys (team_id, name, key_hash, prefix, created_at) VALUES (?, ?, ?, ?, ?)`,
			[]driver.Value{uint64(2), "ci", "hash", "opensi_ab12c", atSQL},
			func(s *Store) (uint64, error) { return s.CreateAPIKey(ctx, 2, "ci", "hash", "opensi_ab12c", at) },
		},
		"private target": {
			`INSERT INTO private_targets (team_id, name, kind, base_url, model, credentials_enc, report_hash, service_id, every_s, created_at)`,
			[]driver.Value{uint64(2), "prod", "llm.openai", "https://api.example.com/v1", "gpt-x", []byte{1, 2, 3}, nil, nil, uint32(300), atSQL},
			func(s *Store) (uint64, error) {
				return s.CreatePrivateTarget(ctx, PrivateTarget{
					TeamID: 2, Name: "prod", Kind: "llm.openai", BaseURL: "https://api.example.com/v1", Model: "gpt-x",
					CredentialsEnc: []byte{1, 2, 3}, EveryS: 300,
				}, at)
			},
		},
		// A reported check stores its token's hash and no credentials.
		"reported check": {
			`INSERT INTO private_targets (team_id, name, kind, base_url, model, credentials_enc, report_hash, service_id, every_s, created_at)`,
			[]driver.Value{uint64(2), "prod", "llm.openai", "", "gpt-x", []byte{}, "hash", uint32(7), uint32(60), atSQL},
			func(s *Store) (uint64, error) {
				return s.CreatePrivateTarget(ctx, PrivateTarget{
					TeamID: 2, Name: "prod", Kind: "llm.openai", Model: "gpt-x", CredentialsEnc: []byte{}, ReportHash: "hash", ServiceID: 7, EveryS: 60,
				}, at)
			},
		},
	}

	for name, c := range cases {
		s, m := mock(t)
		m.ExpectExec(regexp.QuoteMeta(c.sql)).WithArgs(c.args...).WillReturnResult(sqlmock.NewResult(77, 1))

		if id, err := c.call(s); id != 77 || err != nil {
			t.Errorf("%s: id %d, %v", name, id, err)
		}

		s, m = mock(t)
		m.ExpectExec(regexp.QuoteMeta(c.sql)).WithArgs(c.args...).WillReturnError(errDown)

		if id, err := c.call(s); id != 0 || !errors.Is(err, errDown) {
			t.Errorf("%s: a failed insert reported %d, %v", name, id, err)
		}

		s, m = mock(t)
		m.ExpectExec(regexp.QuoteMeta(c.sql)).WithArgs(c.args...).WillReturnResult(sqlmock.NewErrorResult(errDown))

		if _, err := c.call(s); !errors.Is(err, errDown) {
			t.Errorf("%s: an unreadable insert ID reported %v", name, err)
		}
	}
}

func TestCreateTeamSeatsItsOwner(t *testing.T) {
	ctx := context.Background()
	team := regexp.QuoteMeta(`INSERT INTO teams (name, owner_id, created_at) VALUES (?, ?, ?)`)
	seat := regexp.QuoteMeta(`INSERT IGNORE INTO team_members (team_id, user_id, role, created_at) VALUES (?, ?, ?, ?)`)

	s, m := mock(t)
	m.ExpectExec(team).WithArgs("Ada's team", uint64(7), atSQL).WillReturnResult(sqlmock.NewResult(3, 1))
	m.ExpectExec(seat).WithArgs(uint64(3), uint64(7), RoleOwner, atSQL).WillReturnResult(sqlmock.NewResult(0, 1))

	if id, err := s.CreateTeam(ctx, "Ada's team", 7, at); id != 3 || err != nil {
		t.Fatalf("CreateTeam = %d, %v", id, err)
	}

	// No team, no seat.
	s, m = mock(t)
	m.ExpectExec(team).WillReturnError(errDown)

	if id, err := s.CreateTeam(ctx, "Ada's team", 7, at); id != 0 || !errors.Is(err, errDown) {
		t.Fatalf("a failed team insert = %d, %v", id, err)
	}

	s, m = mock(t)
	m.ExpectExec(team).WillReturnResult(sqlmock.NewErrorResult(errDown))

	if id, err := s.CreateTeam(ctx, "Ada's team", 7, at); id != 0 || !errors.Is(err, errDown) {
		t.Fatalf("a team with no readable ID = %d, %v", id, err)
	}

	// The seat failing is reported: the caller must not open a session on it.
	s, m = mock(t)
	m.ExpectExec(team).WillReturnResult(sqlmock.NewResult(3, 1))
	m.ExpectExec(seat).WillReturnError(errDown)

	if _, err := s.CreateTeam(ctx, "Ada's team", 7, at); !errors.Is(err, errDown) {
		t.Fatalf("a failed seat insert = %v", err)
	}

	// AddMember tells a new seat from one that was already there.
	for rows, want := range map[int64]bool{1: true, 0: false} {
		s, m = mock(t)
		m.ExpectExec(seat).WithArgs(uint64(3), uint64(9), RoleMember, atSQL).WillReturnResult(sqlmock.NewResult(0, rows))

		if added, err := s.AddMember(ctx, 3, 9, RoleMember, at); added != want || err != nil {
			t.Errorf("%d rows: added %v, %v", rows, added, err)
		}
	}

	s, m = mock(t)
	m.ExpectExec(seat).WillReturnResult(sqlmock.NewErrorResult(errDown))

	if added, err := s.AddMember(ctx, 3, 9, RoleMember, at); added || !errors.Is(err, errDown) {
		t.Fatalf("an unreadable row count = %v, %v", added, err)
	}
}

func TestSweepAuthDropsWhatExpired(t *testing.T) {
	ctx := context.Background()
	sessions := regexp.QuoteMeta(`DELETE FROM sessions WHERE expires_at <= ?`)
	links := regexp.QuoteMeta(`DELETE FROM magic_links WHERE expires_at <= ?`)
	pending := regexp.QuoteMeta(`DELETE FROM pending_passwords WHERE expires_at <= ?`)
	alertLinks := regexp.QuoteMeta(`DELETE FROM alert_email_links WHERE expires_at <= ?`)

	s, m := mock(t)
	m.ExpectExec(sessions).WithArgs(atSQL).WillReturnResult(sqlmock.NewResult(0, 4))
	m.ExpectExec(links).WithArgs(atSQL).WillReturnResult(sqlmock.NewResult(0, 9))
	m.ExpectExec(pending).WithArgs(atSQL).WillReturnResult(sqlmock.NewResult(0, 2))
	m.ExpectExec(alertLinks).WithArgs(atSQL).WillReturnResult(sqlmock.NewResult(0, 1))

	if err := s.SweepAuth(ctx, at); err != nil {
		t.Fatal(err)
	}

	s, m = mock(t)
	m.ExpectExec(sessions).WillReturnError(errDown)

	if err := s.SweepAuth(ctx, at); !errors.Is(err, errDown) {
		t.Fatalf("a failed session sweep = %v", err)
	}

	s, m = mock(t)
	m.ExpectExec(sessions).WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectExec(links).WillReturnError(errDown)

	if err := s.SweepAuth(ctx, at); !errors.Is(err, errDown) {
		t.Fatalf("a failed link sweep = %v", err)
	}

	s, m = mock(t)
	m.ExpectExec(sessions).WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectExec(links).WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectExec(pending).WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectExec(alertLinks).WillReturnError(errDown)

	if err := s.SweepAuth(ctx, at); !errors.Is(err, errDown) {
		t.Fatalf("a failed sweep of alert links = %v", err)
	}
}

func TestUserAndTeamLookups(t *testing.T) {
	ctx := context.Background()
	userCols := []string{"id", "email", "name", "google_sub"}

	lookups := map[string]struct {
		sql  string
		arg  string
		call func(s *Store) (User, bool, error)
	}{
		"by email":  {`FROM users WHERE email = \?`, "ada@example.com", func(s *Store) (User, bool, error) { return s.UserByEmail(ctx, "ada@example.com") }},
		"by google": {`FROM users WHERE google_sub = \?`, "g-1", func(s *Store) (User, bool, error) { return s.UserByGoogleSub(ctx, "g-1") }},
	}

	for name, c := range lookups {
		s, m := mock(t)
		m.ExpectQuery(c.sql).WithArgs(c.arg).WillReturnRows(sqlmock.NewRows(userCols).AddRow(7, "ada@example.com", "Ada", ""))

		if u, ok, err := c.call(s); !ok || err != nil || u != (User{ID: 7, Email: "ada@example.com", Name: "Ada"}) {
			t.Errorf("%s: %+v, %v, %v", name, u, ok, err)
		}

		// Nobody is not an error.
		s, m = mock(t)
		m.ExpectQuery(c.sql).WithArgs(c.arg).WillReturnRows(sqlmock.NewRows(userCols))

		if u, ok, err := c.call(s); ok || err != nil || u != (User{}) {
			t.Errorf("%s, nobody: %+v, %v, %v", name, u, ok, err)
		}

		s, m = mock(t)
		m.ExpectQuery(c.sql).WithArgs(c.arg).WillReturnError(errDown)

		if _, ok, err := c.call(s); ok || !errors.Is(err, errDown) {
			t.Errorf("%s, database down: %v, %v", name, ok, err)
		}
	}

	s, m := mock(t)
	m.ExpectQuery(`SELECT id, name, COALESCE\(owner_id, 0\), plan FROM teams WHERE id = \?`).WithArgs(uint64(3)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "owner_id", "plan"}).AddRow(3, "Ada's team", 7, "team"))

	if team, ok, err := s.TeamByID(ctx, 3); !ok || err != nil || team != (Team{ID: 3, Name: "Ada's team", OwnerID: 7, Plan: "team"}) {
		t.Fatalf("TeamByID = %+v, %v, %v", team, ok, err)
	}

	s, m = mock(t)
	m.ExpectQuery(`FROM teams WHERE id = \?`).WithArgs(uint64(999)).WillReturnRows(sqlmock.NewRows([]string{"id"}))

	if _, ok, err := s.TeamByID(ctx, 999); ok || err != nil {
		t.Fatalf("a team that does not exist: %v, %v", ok, err)
	}

	// The list is in seat order: the owner, then by joining time, then by user.
	members := `FROM team_members m JOIN users u ON u\.id = m\.user_id\s+WHERE m\.team_id = \? ORDER BY seat`
	s, m = mock(t)
	m.ExpectQuery(members).WithArgs(uint64(3)).WillReturnRows(sqlmock.NewRows([]string{"id", "email", "name", "role", "seat"}).
		AddRow(7, "ada@example.com", "Ada", "owner", 1).AddRow(9, "bob@example.com", "", "member", 2))

	list, err := s.Members(ctx, 3)
	if err != nil || len(list) != 2 || list[0] != (Member{7, "ada@example.com", "Ada", RoleOwner, 1}) || list[1].Role != RoleMember || list[1].Seat != 2 {
		t.Fatalf("Members = %+v, %v", list, err)
	}

	s, m = mock(t)
	m.ExpectQuery(members).WillReturnError(errDown)

	if list, err := s.Members(ctx, 3); list != nil || !errors.Is(err, errDown) {
		t.Fatalf("Members with the database down = %v, %v", list, err)
	}

	// A row that cannot be read is an error, not a shorter list.
	s, m = mock(t)
	m.ExpectQuery(members).WillReturnRows(sqlmock.NewRows([]string{"id", "email", "name", "role", "seat"}).AddRow("not a number", "x", "y", "z", 1))

	if list, err := s.Members(ctx, 3); list != nil || err == nil {
		t.Fatalf("Members with an unreadable row = %v, %v", list, err)
	}

	s, m = mock(t)
	m.ExpectQuery(`SELECT COUNT\(\*\) FROM team_members WHERE team_id = \?`).WithArgs(uint64(3)).
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(10))

	if n, err := s.CountMembers(ctx, 3); n != 10 || err != nil {
		t.Fatalf("CountMembers = %d, %v", n, err)
	}
}

func TestSubscriptionLookups(t *testing.T) {
	ctx := context.Background()
	cols := []string{"team_id", "provider", "external_id", "customer_id", "plan", "status", "current_period_end", "cancel_at_period_end", "updated_at"}

	s, m := mock(t)
	m.ExpectQuery(`FROM subscriptions WHERE team_id = \?`).WithArgs(uint64(2)).
		WillReturnRows(sqlmock.NewRows(cols).AddRow(2, "stripe", "sub_1", "cus_1", "pro", "active", "2026-11-03 12:00:00.000", 1, atSQL))

	sub, ok, err := s.SubscriptionByTeam(ctx, 2)
	if err != nil || !ok || !sub.CancelAtPeriodEnd || sub.ExternalID != "sub_1" || sub.Plan != "pro" || !sub.CurrentPeriodEnd.Equal(at.Add(30*24*time.Hour)) || !sub.UpdatedAt.Equal(at) {
		t.Fatalf("SubscriptionByTeam = %+v, %v, %v", sub, ok, err)
	}

	// The webhook path finds the team by provider and ID together: one
	// provider's ID must not match the other's row. A NULL period is zero.
	s, m = mock(t)
	m.ExpectQuery(`FROM subscriptions WHERE provider = \? AND external_id = \?`).WithArgs("razorpay", "sub_9").
		WillReturnRows(sqlmock.NewRows(cols).AddRow(4, "razorpay", "sub_9", "", "team", "created", nil, 0, atSQL))

	sub, ok, err = s.SubscriptionByExternal(ctx, "razorpay", "sub_9")
	if err != nil || !ok || sub.TeamID != 4 || !sub.CurrentPeriodEnd.IsZero() || sub.CancelAtPeriodEnd {
		t.Fatalf("SubscriptionByExternal = %+v, %v, %v", sub, ok, err)
	}

	s, m = mock(t)
	m.ExpectQuery(`FROM subscriptions WHERE team_id = \?`).WithArgs(uint64(2)).WillReturnRows(sqlmock.NewRows(cols))

	if _, ok, err := s.SubscriptionByTeam(ctx, 2); ok || err != nil {
		t.Fatalf("no subscription: %v, %v", ok, err)
	}

	s, m = mock(t)
	m.ExpectQuery(`FROM subscriptions WHERE team_id = \?`).WillReturnError(errDown)

	if _, ok, err := s.SubscriptionByTeam(ctx, 2); ok || !errors.Is(err, errDown) {
		t.Fatalf("database down: %v, %v", ok, err)
	}
}

func TestAPIKeyAuthenticationAndUsage(t *testing.T) {
	ctx := context.Background()

	// A revoked key is not found at all, and the plan is the team's current one.
	byHash := `SELECT k\.id, k\.team_id, t\.plan FROM api_keys k JOIN teams t ON t\.id = k\.team_id\s+WHERE k\.key_hash = \? AND k\.revoked_at IS NULL`

	s, m := mock(t)
	m.ExpectQuery(byHash).WithArgs("hash").WillReturnRows(sqlmock.NewRows([]string{"id", "team_id", "plan"}).AddRow(5, 2, "pro"))

	if o, ok, err := s.APIKeyByHash(ctx, "hash"); !ok || err != nil || o != (APIKeyOwner{KeyID: 5, TeamID: 2, Plan: "pro"}) {
		t.Fatalf("APIKeyByHash = %+v, %v, %v", o, ok, err)
	}

	s, m = mock(t)
	m.ExpectQuery(byHash).WithArgs("revoked").WillReturnRows(sqlmock.NewRows([]string{"id", "team_id", "plan"}))

	if _, ok, err := s.APIKeyByHash(ctx, "revoked"); ok || err != nil {
		t.Fatalf("a key no row matches: %v, %v", ok, err)
	}

	s, m = mock(t)
	m.ExpectQuery(byHash).WillReturnError(errDown)

	if _, ok, err := s.APIKeyByHash(ctx, "hash"); ok || !errors.Is(err, errDown) {
		t.Fatalf("database down: %v, %v", ok, err)
	}

	usage := `SELECT team_id, calls FROM api_usage WHERE month = \?`

	s, m = mock(t)
	m.ExpectQuery(usage).WithArgs("2026-10").WillReturnRows(sqlmock.NewRows([]string{"team_id", "calls"}).AddRow(2, 9999).AddRow(4, 1))

	if got, err := s.APIUsage(ctx, "2026-10"); err != nil || len(got) != 2 || got[2] != 9999 || got[4] != 1 {
		t.Fatalf("APIUsage = %v, %v", got, err)
	}

	// A month nobody used is an empty map the caller can write to, not nil.
	s, m = mock(t)
	m.ExpectQuery(usage).WithArgs("2026-11").WillReturnRows(sqlmock.NewRows([]string{"team_id", "calls"}))

	if got, err := s.APIUsage(ctx, "2026-11"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("APIUsage of an unused month = %v, %v", got, err)
	}

	s, m = mock(t)
	m.ExpectQuery(usage).WillReturnError(errDown)

	if got, err := s.APIUsage(ctx, "2026-10"); got != nil || !errors.Is(err, errDown) {
		t.Fatalf("APIUsage with the database down = %v, %v", got, err)
	}

	s, m = mock(t)
	m.ExpectQuery(usage).WillReturnRows(sqlmock.NewRows([]string{"team_id", "calls"}).AddRow(2, "many"))

	if got, err := s.APIUsage(ctx, "2026-10"); got != nil || err == nil {
		t.Fatalf("APIUsage with an unreadable row = %v, %v", got, err)
	}

	s, m = mock(t)
	m.ExpectQuery(`FROM api_keys\s+WHERE team_id = \?`).WillReturnError(errDown)

	if got, err := s.APIKeys(ctx, 2); got != nil || !errors.Is(err, errDown) {
		t.Fatalf("APIKeys with the database down = %v, %v", got, err)
	}
}

var targetColumns = []string{
	"id", "team_id", "name", "kind", "base_url", "model", "credentials_enc", "reported", "service_id", "every_s", "enabled",
	"last_class", "last_ttft_ms", "last_checked_at", "fail_streak", "failing_since", "created_at", "service",
}

func TestPrivateTargetRows(t *testing.T) {
	ctx := context.Background()
	list := `FROM private_targets p WHERE p\.team_id = \? ORDER BY p\.id`

	s, m := mock(t)
	m.ExpectQuery(list).WithArgs(uint64(2)).WillReturnRows(sqlmock.NewRows(targetColumns).
		AddRow(41, 2, "prod", "llm.openai", "https://api.example.com/v1", "gpt-x", []byte{9, 9}, false, 0, 300, true, 4, 420, "2026-10-04 11:55:00.000", 3, "2026-10-04 11:53:00.000", "2026-10-01 08:00:00.000", false).
		AddRow(42, 2, "new", "http", "https://api.example.com/health", "", []byte{}, true, 7, 60, false, nil, nil, nil, 0, nil, "2026-10-04 11:59:00.000", false))

	targets, err := s.PrivateTargets(ctx, 2)
	if err != nil || len(targets) != 2 {
		t.Fatalf("PrivateTargets = %+v, %v", targets, err)
	}

	checked := targets[0]
	if checked.ID != 41 || checked.LastClass != 4 || checked.LastTTFTMS != 420 || !checked.Enabled || checked.EveryS != 300 ||
		!checked.LastCheckedAt.Equal(at.Add(-5*time.Minute)) || string(checked.CredentialsEnc) != "\x09\x09" ||
		checked.FailStreak != 3 || !checked.FailingSince.Equal(at.Add(-7*time.Minute)) {
		t.Fatalf("a checked target = %+v", checked)
	}

	if checked.Reported || !targets[1].Reported || checked.ServiceID != 0 || targets[1].ServiceID != 7 {
		t.Fatalf("reported marks = %v, %v", checked.Reported, targets[1].Reported)
	}

	// Never checked: the class is -1, which no real class is; zero would read as "ok".
	if fresh := targets[1]; fresh.LastClass != -1 || fresh.LastTTFTMS != -1 || !fresh.LastCheckedAt.IsZero() || fresh.Enabled ||
		fresh.FailStreak != 0 || !fresh.FailingSince.IsZero() {
		t.Fatalf("a target that never ran = %+v", fresh)
	}

	s, m = mock(t)
	m.ExpectQuery(list).WillReturnError(errDown)

	if got, err := s.PrivateTargets(ctx, 2); got != nil || !errors.Is(err, errDown) {
		t.Fatalf("PrivateTargets with the database down = %v, %v", got, err)
	}

	s, m = mock(t)
	m.ExpectQuery(`SELECT COUNT\(\*\) FROM private_targets WHERE team_id = \?`).WithArgs(uint64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(15))

	if n, err := s.CountPrivateTargets(ctx, 2); n != 15 || err != nil {
		t.Fatalf("CountPrivateTargets = %d, %v", n, err)
	}

	s, m = mock(t)
	m.ExpectQuery(`FROM private_targets WHERE team_id = \?`).WillReturnError(errDown)

	if _, err := s.CountPrivateTargets(ctx, 2); !errors.Is(err, errDown) {
		t.Fatalf("CountPrivateTargets with the database down = %v", err)
	}

	// The cron reads every team's due and enabled targets, with the plan and
	// the target's rank among its own team's.
	due := `\(SELECT COUNT\(\*\) FROM private_targets o WHERE o\.team_id = p\.team_id AND o\.id <= p\.id\)\s+` +
		`FROM private_targets p JOIN teams t ON t\.id = p\.team_id\s+WHERE p\.enabled = 1 AND p\.report_hash IS NULL\s+` +
		`AND \(p\.last_checked_at IS NULL OR p\.last_checked_at <= DATE_SUB\(\?, INTERVAL p\.every_s SECOND\)\)`

	s, m = mock(t)
	m.ExpectQuery(due).WithArgs(atSQL).WillReturnRows(sqlmock.NewRows(append(append([]string{}, targetColumns...), "plan", "position")).
		AddRow(43, 2, "third", "llm.openai", "", "gpt-x", []byte{1}, false, 0, 300, true, nil, nil, nil, 0, nil, "2026-10-04 11:59:00.000", false, "pro", 3))

	got, err := s.DuePrivateTargets(ctx, at)
	if err != nil || len(got) != 1 || got[0].ID != 43 || got[0].TeamID != 2 || got[0].Plan != "pro" || got[0].Position != 3 || got[0].LastClass != -1 {
		t.Fatalf("DuePrivateTargets = %+v, %v", got, err)
	}

	s, m = mock(t)
	m.ExpectQuery(due).WillReturnError(errDown)

	if got, err := s.DuePrivateTargets(ctx, at); got != nil || !errors.Is(err, errDown) {
		t.Fatalf("DuePrivateTargets with the database down = %v, %v", got, err)
	}

	s, m = mock(t)
	m.ExpectQuery(due).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))

	if got, err := s.DuePrivateTargets(ctx, at); got != nil || err == nil {
		t.Fatalf("DuePrivateTargets with an unreadable row = %v, %v", got, err)
	}

	// The report endpoint finds a check by its token's hash, with the plan
	// and rank the cron would use.
	byReport := `FROM private_targets p JOIN teams t ON t\.id = p\.team_id\s+WHERE p\.report_hash = \?`
	cols := append(append([]string{}, targetColumns...), "plan", "position")

	s, m = mock(t)
	m.ExpectQuery(byReport).WithArgs("hash").WillReturnRows(sqlmock.NewRows(cols).
		AddRow(44, 2, "mine", "llm.openai", "", "gpt-x", []byte{}, true, 7, 60, true, nil, nil, nil, 0, nil, "2026-10-04 11:59:00.000", false, "pro", 2))

	if d, ok, err := s.ReportedTarget(ctx, "hash"); !ok || err != nil || d.ID != 44 || !d.Reported || d.Plan != "pro" || d.Position != 2 {
		t.Fatalf("ReportedTarget = %+v, %v, %v", d, ok, err)
	}

	s, m = mock(t)
	m.ExpectQuery(byReport).WithArgs("unknown").WillReturnRows(sqlmock.NewRows(cols))

	if _, ok, err := s.ReportedTarget(ctx, "unknown"); ok || err != nil {
		t.Fatalf("ReportedTarget for an unknown token = %v, %v", ok, err)
	}

	for name, rows := range map[string]*sqlmock.Rows{"down": nil, "unreadable": sqlmock.NewRows([]string{"id"}).AddRow(1)} {
		s, m = mock(t)
		if rows == nil {
			m.ExpectQuery(byReport).WillReturnError(errDown)
		} else {
			m.ExpectQuery(byReport).WillReturnRows(rows)
		}

		if _, ok, err := s.ReportedTarget(ctx, "hash"); ok || err == nil {
			t.Fatalf("ReportedTarget %s = %v, %v", name, ok, err)
		}
	}
}

func TestNewsletterRows(t *testing.T) {
	ctx := context.Background()
	byEmail := `SELECT email, confirmed_at, unsubscribed_at FROM newsletter_subscribers WHERE email = \?`
	cols := []string{"email", "confirmed_at", "unsubscribed_at"}

	for name, c := range map[string]struct {
		confirmed, unsubscribed any
		want                    NewsletterSub
	}{
		"pending":      {nil, nil, NewsletterSub{Email: "ada@example.com"}},
		"confirmed":    {atSQL, nil, NewsletterSub{Email: "ada@example.com", Confirmed: true}},
		"unsubscribed": {atSQL, atSQL, NewsletterSub{Email: "ada@example.com", Confirmed: true, Unsubscribed: true}},
	} {
		s, m := mock(t)
		m.ExpectQuery(byEmail).WithArgs("ada@example.com").
			WillReturnRows(sqlmock.NewRows(cols).AddRow("ada@example.com", c.confirmed, c.unsubscribed))

		if got, ok, err := s.NewsletterByEmail(ctx, "ada@example.com"); !ok || err != nil || got != c.want {
			t.Errorf("%s: %+v, %v, %v", name, got, ok, err)
		}
	}

	s, m := mock(t)
	m.ExpectQuery(byEmail).WithArgs("new@example.com").WillReturnRows(sqlmock.NewRows(cols))

	if _, ok, err := s.NewsletterByEmail(ctx, "new@example.com"); ok || err != nil {
		t.Fatalf("an address never seen: %v, %v", ok, err)
	}

	count := `SELECT COUNT\(\*\) FROM newsletter_subscribers WHERE token_hash = \?`
	stop := regexp.QuoteMeta(`UPDATE newsletter_subscribers SET unsubscribed_at = COALESCE(unsubscribed_at, ?) WHERE token_hash = ?`)

	// An unknown token touches nothing.
	s, m = mock(t)
	m.ExpectQuery(count).WithArgs("unknown").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(0))

	if ok, err := s.UnsubscribeNewsletter(ctx, "unknown", at); ok || err != nil {
		t.Fatalf("unsubscribe with an unknown token: %v, %v", ok, err)
	}

	// The first unsubscribe keeps its time; a second click is still a success.
	for _, rows := range []int64{1, 0} {
		s, m = mock(t)
		m.ExpectQuery(count).WithArgs("hash").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
		m.ExpectExec(stop).WithArgs(atSQL, "hash").WillReturnResult(sqlmock.NewResult(0, rows))

		if ok, err := s.UnsubscribeNewsletter(ctx, "hash", at); !ok || err != nil {
			t.Fatalf("unsubscribe changing %d rows: %v, %v", rows, ok, err)
		}
	}

	for name, call := range map[string]func(s *Store) (bool, error){
		"confirm":     func(s *Store) (bool, error) { return s.ConfirmNewsletter(ctx, "hash", at) },
		"unsubscribe": func(s *Store) (bool, error) { return s.UnsubscribeNewsletter(ctx, "hash", at) },
	} {
		s, m = mock(t)
		m.ExpectQuery(count).WillReturnError(errDown)

		if ok, err := call(s); ok || !errors.Is(err, errDown) {
			t.Errorf("%s, lookup fails: %v, %v", name, ok, err)
		}

		s, m = mock(t)
		m.ExpectQuery(count).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
		m.ExpectExec(`UPDATE newsletter_subscribers`).WillReturnError(errDown)

		if ok, err := call(s); ok || !errors.Is(err, errDown) {
			t.Errorf("%s, update fails: %v, %v", name, ok, err)
		}
	}

	// The digest goes to those who confirmed and did not unsubscribe.
	recipients := `SELECT email FROM newsletter_subscribers WHERE confirmed_at IS NOT NULL AND unsubscribed_at IS NULL ORDER BY id`

	s, m = mock(t)
	m.ExpectQuery(recipients).WillReturnRows(sqlmock.NewRows([]string{"email"}).AddRow("ada@example.com").AddRow("bob@example.com"))

	if got, err := s.NewsletterRecipients(ctx); err != nil || len(got) != 2 || got[0] != "ada@example.com" || got[1] != "bob@example.com" {
		t.Fatalf("NewsletterRecipients = %v, %v", got, err)
	}

	s, m = mock(t)
	m.ExpectQuery(recipients).WillReturnError(errDown)

	if got, err := s.NewsletterRecipients(ctx); got != nil || !errors.Is(err, errDown) {
		t.Fatalf("NewsletterRecipients with the database down = %v, %v", got, err)
	}
}

// seatSQL is the seat of membership m, spelled out: the members of the same
// team that sort at or before it, the owner first, then by the time they
// joined, then by user ID.
const seatSQL = `(SELECT COUNT(*) FROM team_members o WHERE o.team_id = m.team_id AND (
	(o.role = 'owner') > (m.role = 'owner')
	OR ((o.role = 'owner') = (m.role = 'owner')
	  AND (o.created_at < m.created_at OR (o.created_at = m.created_at AND o.user_id <= m.user_id)))))`

// The seat order is one expression, shared by the session lookup, the member
// list and the list of a user's teams, so the three cannot disagree about who
// is over a plan's seat limit.
func TestSeatOrderIsOneExpression(t *testing.T) {
	if seatPosition != seatSQL {
		t.Fatalf("seatPosition = %s", seatPosition)
	}

	ctx := context.Background()
	seat := regexp.QuoteMeta(seatSQL)

	s, m := mock(t)
	m.ExpectQuery(`m\.role, `+seat+`,[^()]+COALESCE\(u\.alert_email, ''\)\s+FROM sessions s`).WithArgs("hash", atSQL).
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "team_id", "csrf", "expires_at", "email", "name", "tname", "plan", "role", "seat", "zone", "alert"}).
			AddRow("hash", 9, 3, "csrf", "2026-11-03 12:00:00.000", "bob@example.com", "", "Ada's team", "free", "member", 2, "", ""))

	if r, ok, err := s.SessionByID(ctx, "hash", at); !ok || err != nil || r.Seat != 2 || r.Role != RoleMember {
		t.Fatalf("SessionByID = %+v, %v, %v", r, ok, err)
	}

	s, m = mock(t)
	m.ExpectQuery(`m\.role, ` + seat + ` AS seat\s+FROM team_members m JOIN users u`).WithArgs(uint64(3)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "email", "name", "role", "seat"}))

	if _, err := s.Members(ctx, 3); err != nil {
		t.Fatal(err)
	}

	s, m = mock(t)
	m.ExpectQuery(`m\.created_at, ` + seat + `,\s+EXISTS \(SELECT 1 FROM agent_accounts a WHERE a\.team_id = t\.id\)\s+FROM team_members m JOIN teams t`).WithArgs(uint64(9)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "plan", "role", "created_at", "seat", "taken"}))

	if _, err := s.Memberships(ctx, 9); err != nil {
		t.Fatal(err)
	}
}

// Memberships lists every team of one user with the seat they hold there. It
// replaced DefaultTeam: which team a session opens on is decided in
// account.defaultTeam, from this list.
func TestMemberships(t *testing.T) {
	ctx := context.Background()
	query := `SELECT t\.id, t\.name, t\.plan, m\.role, m\.created_at, .+\s+FROM team_members m JOIN teams t ON t\.id = m\.team_id\s+WHERE m\.user_id = \? ORDER BY \(m\.role = 'owner'\) DESC, m\.created_at, m\.team_id`
	cols := []string{"id", "name", "plan", "role", "created_at", "seat", "taken"}

	s, m := mock(t)
	m.ExpectQuery(query).WithArgs(uint64(9)).WillReturnRows(sqlmock.NewRows(cols).
		AddRow(4, "Bob's team", "pro", "owner", "2026-09-01 08:00:00.000", 1, false).
		AddRow(3, "Ada's team", "free", "member", atSQL, 2, true))

	list, err := s.Memberships(ctx, 9)
	if err != nil || len(list) != 2 {
		t.Fatalf("Memberships = %+v, %v", list, err)
	}

	own := Membership{TeamID: 4, Name: "Bob's team", Plan: "pro", Role: RoleOwner, JoinedAt: time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC), Seat: 1}
	if list[0] != own || list[1] != (Membership{TeamID: 3, Name: "Ada's team", Plan: "free", Role: RoleMember, JoinedAt: at, Seat: 2, Taken: true}) {
		t.Fatalf("Memberships = %+v", list)
	}

	// A user who was invited and never signed in, then removed: no team.
	s, m = mock(t)
	m.ExpectQuery(query).WithArgs(uint64(9)).WillReturnRows(sqlmock.NewRows(cols))

	if list, err := s.Memberships(ctx, 9); len(list) != 0 || err != nil {
		t.Fatalf("Memberships of a user with no team = %+v, %v", list, err)
	}

	s, m = mock(t)
	m.ExpectQuery(query).WithArgs(uint64(9)).WillReturnError(errDown)

	if list, err := s.Memberships(ctx, 9); list != nil || !errors.Is(err, errDown) {
		t.Fatalf("Memberships with the database down = %v, %v", list, err)
	}

	// A row that cannot be read is an error, not a shorter list.
	s, m = mock(t)
	m.ExpectQuery(query).WithArgs(uint64(9)).WillReturnRows(sqlmock.NewRows(cols).AddRow("not a number", "x", "y", "z", atSQL, 1, false))

	if list, err := s.Memberships(ctx, 9); list != nil || err == nil {
		t.Fatalf("Memberships with an unreadable row = %v, %v", list, err)
	}
}

// Switching team is one statement: it moves the session only if the session's
// own user has a seat row in the target team, and it replaces the CSRF token,
// so a form rendered for the old team cannot be submitted into the new one.
func TestSwitchSessionTeamChecksMembershipInTheStatement(t *testing.T) {
	ctx := context.Background()
	update := regexp.QuoteMeta(`UPDATE sessions s JOIN team_members m ON m.user_id = s.user_id AND m.team_id = ?
		 SET s.team_id = m.team_id, s.csrf = ? WHERE s.id = ? AND s.expires_at > ?`)

	s, m := mock(t)
	m.ExpectExec(update).WithArgs(uint64(3), "new-csrf", "hash", atSQL).WillReturnResult(sqlmock.NewResult(0, 1))

	if ok, err := s.SwitchSessionTeam(ctx, "hash", 3, "new-csrf", at); !ok || err != nil {
		t.Fatalf("a member switching: %v, %v", ok, err)
	}

	// Not a member of team 5, removed from it, or the session is gone: the
	// join matches nothing and the session stays where it was.
	s, m = mock(t)
	m.ExpectExec(update).WithArgs(uint64(5), "new-csrf", "hash", atSQL).WillReturnResult(sqlmock.NewResult(0, 0))

	if ok, err := s.SwitchSessionTeam(ctx, "hash", 5, "new-csrf", at); ok || err != nil {
		t.Fatalf("switching into someone else's team: %v, %v", ok, err)
	}

	s, m = mock(t)
	m.ExpectExec(update).WillReturnError(errDown)

	if ok, err := s.SwitchSessionTeam(ctx, "hash", 3, "new-csrf", at); ok || !errors.Is(err, errDown) {
		t.Fatalf("switching with the database down: %v, %v", ok, err)
	}
}
