package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestInsertDeliveryClaimsOnce(t *testing.T) {
	ctx := context.Background()
	d := Delivery{TeamID: 2, RuleID: 3, ChannelID: 4, IncidentID: 5, Event: "opened", DedupeKey: strings.Repeat("a", 64),
		ServiceID: 7, Subject: strings.Repeat("é", 256), Channel: "Payments"}

	insert := `INSERT IGNORE INTO alert_deliveries \(team_id, rule_id, channel_id, incident_id, event, dedupe_key, status, created_at, service_id, subject, channel\)`

	s, m := mock(t)
	m.ExpectExec(insert).
		WithArgs(uint64(2), uint64(3), uint64(4), uint64(5), "opened", d.DedupeKey, DeliveryPending, atSQL,
			uint32(7), strings.Repeat("é", 254)+"…", "Payments").
		WillReturnResult(sqlmock.NewResult(77, 1))

	if id, fresh, err := s.InsertDelivery(ctx, d, at); id != 77 || !fresh || err != nil {
		t.Fatalf("first claim: %d, %v, %v", id, fresh, err)
	}

	// The unique key already holds it: no row, so no send.
	s, m = mock(t)
	m.ExpectExec(insert).WillReturnResult(sqlmock.NewResult(0, 0))

	if id, fresh, err := s.InsertDelivery(ctx, d, at); id != 0 || fresh || err != nil {
		t.Fatalf("duplicate claim: %d, %v, %v", id, fresh, err)
	}
}

func TestFinishDelivery(t *testing.T) {
	ctx := context.Background()
	update := regexp.QuoteMeta(`UPDATE alert_deliveries SET status = ?, error = ?, sent_at = ? WHERE id = ?`)

	s, m := mock(t)
	m.ExpectExec(update).WithArgs(DeliverySent, "", atSQL, uint64(77)).WillReturnResult(sqlmock.NewResult(0, 1))

	if err := s.FinishDelivery(ctx, 77, DeliverySent, "", at); err != nil {
		t.Fatal(err)
	}

	// A failure has no sent_at, and its text is cut to the column without
	// splitting a character.
	long := strings.Repeat("x", 254) + "é" + strings.Repeat("y", 50)

	s, m = mock(t)
	m.ExpectExec(update).WithArgs(DeliveryFailed, strings.Repeat("x", 254), nil, uint64(77)).WillReturnResult(sqlmock.NewResult(0, 1))

	if err := s.FinishDelivery(ctx, 77, DeliveryFailed, long, at); err != nil {
		t.Fatal(err)
	}
}

func TestMatchingRules(t *testing.T) {
	s, m := mock(t)

	m.ExpectQuery(`WHERE r\.service_id = \? AND r\.enabled = 1 AND r\.kind = \? AND r\.min_severity <= \?`).
		WithArgs(uint32(7), RuleStatus, uint8(4)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "team_id", "plan", "position", "channel_ids", "guest", "agent"}).
			AddRow(11, 2, "free", 4, nil, 1, 0).AddRow(12, 3, "pro", 1, []byte("[5, 6]"), 0, 0))

	got, err := s.MatchingRules(context.Background(), 7, RuleStatus, 4)
	if err != nil || len(got) != 2 {
		t.Fatalf("MatchingRules = %v, %v", got, err)
	}

	if !reflect.DeepEqual(got[0], RuleMatch{RuleID: 11, TeamID: 2, Plan: "free", Position: 4, Guest: true}) {
		t.Fatalf("first match = %+v", got[0])
	}

	if !slices.Equal(got[1].Channels, []uint64{5, 6}) {
		t.Fatalf("second match = %+v", got[1])
	}
}

func TestCreateAlertRuleReportsDuplicates(t *testing.T) {
	ctx := context.Background()
	r := AlertRule{TeamID: 2, UserID: 1, ServiceID: 7, Kind: RuleStatus, MinSeverity: 2}

	for affected, want := range map[int64]bool{1: true, 0: false} {
		s, m := mock(t)
		m.ExpectExec(`INSERT IGNORE INTO alert_rules`).
			WithArgs(uint64(2), uint64(1), uint32(7), RuleStatus, uint8(2), nil, atSQL).
			WillReturnResult(sqlmock.NewResult(1, affected))

		if created, err := s.CreateAlertRule(ctx, r, at); created != want || err != nil {
			t.Errorf("%d rows affected: created=%v, %v", affected, created, err)
		}
	}
}

func TestEnabledChannelsReadsSecretsForOneTeam(t *testing.T) {
	s, m := mock(t)

	m.ExpectQuery(`FROM alert_channels c\s+WHERE c.team_id = \? AND c.enabled = 1`).WithArgs(uint64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"id", "team_id", "kind", "name", "target", "secret_enc", "left"}).
			AddRow(3, 2, "email", "", "ada@example.com", nil, true).AddRow(4, 2, "webhook", "Payments", "masked", []byte{1, 2, 3}, false))

	got, err := s.EnabledChannels(context.Background(), 2)
	if err != nil || len(got) != 2 {
		t.Fatalf("EnabledChannels = %v, %v", got, err)
	}

	if got[0].HasSecret || !got[1].HasSecret || len(got[1].SecretEnc) != 3 || got[1].Name != "Payments" || !got[0].Left || got[1].Left {
		t.Fatalf("channels = %+v", got)
	}
}

func TestAlertRules(t *testing.T) {
	const query = `SELECT id, team_id, user_id, service_id, kind, min_severity, channel_ids, enabled, created_at\s+FROM alert_rules WHERE team_id = \? ORDER BY id`
	cols := []string{"id", "team_id", "user_id", "service_id", "kind", "min_severity", "channel_ids", "enabled", "created_at"}
	ctx := context.Background()

	s, m := mock(t)
	m.ExpectQuery(query).WithArgs(uint64(2)).WillReturnRows(sqlmock.NewRows(cols).
		AddRow(11, 2, 1, 7, "status", 2, nil, true, at).AddRow(12, 2, 1, 8, "drift", 1, []byte("[]"), false, at))

	got, err := s.AlertRules(ctx, 2)
	if err != nil || len(got) != 2 {
		t.Fatalf("AlertRules = %+v, %v", got, err)
	}

	if !reflect.DeepEqual(got[0], AlertRule{ID: 11, TeamID: 2, UserID: 1, ServiceID: 7, Kind: RuleStatus, MinSeverity: 2, Enabled: true, CreatedAt: at}) {
		t.Errorf("first rule = %+v", got[0])
	}

	if got[1].Kind != RuleDrift || got[1].Enabled || got[1].ServiceID != 8 || got[1].Channels == nil || len(got[1].Channels) != 0 {
		t.Errorf("second rule = %+v", got[1])
	}

	// A team with none.
	s, m = mock(t)
	m.ExpectQuery(query).WithArgs(uint64(3)).WillReturnRows(sqlmock.NewRows(cols))

	if got, err := s.AlertRules(ctx, 3); err != nil || len(got) != 0 {
		t.Errorf("no rules: %+v, %v", got, err)
	}

	failures(t, cols, []any{11, 2, 1, 7, "status", "not a number", nil, true, at}, func(m sqlmock.Sqlmock) *sqlmock.ExpectedQuery {
		return m.ExpectQuery(query)
	}, func(s *Store) error {
		_, err := s.AlertRules(ctx, 2)

		return err
	})
}

func TestAlertChannelsNeverReadsTheSecret(t *testing.T) {
	const query = `SELECT c.id, c.team_id, c.kind, c.name, c.target, c.secret_enc IS NOT NULL, c.enabled, .*, c.created_at,.*FROM alert_channels c\s+LEFT JOIN alert_deliveries d.*WHERE c.team_id = \? ORDER BY c.id`
	cols := []string{"id", "team_id", "kind", "name", "target", "has_secret", "enabled", "left", "created_at", "last_status", "last_error", "last_at", "delivered"}
	ctx := context.Background()

	s, m := mock(t)
	m.ExpectQuery(query).WithArgs(uint64(2)).WillReturnRows(sqlmock.NewRows(cols).
		AddRow(3, 2, "email", "", "ada@example.com", false, true, true, at, "", "", nil, false).
		AddRow(4, 2, "webhook", "Payments", "hooks.example.com ••••EN99", true, true, false, at, "failed", "endpoint answered 404", at, true))

	got, err := s.AlertChannels(ctx, 2)
	if err != nil || len(got) != 2 {
		t.Fatalf("AlertChannels = %+v, %v", got, err)
	}

	if got[0].HasSecret || !got[1].HasSecret || got[1].SecretEnc != nil || got[1].Target != "hooks.example.com ••••EN99" ||
		!got[1].Enabled || !got[1].CreatedAt.Equal(at) || got[1].TeamID != 2 || got[1].ID != 4 || got[1].Name != "Payments" {
		t.Errorf("channels = %+v", got)
	}

	if !got[0].Left || got[1].Left {
		t.Errorf("who left = %v, %v", got[0].Left, got[1].Left)
	}

	if got[0].LastStatus != "" || !got[0].LastAt.IsZero() || got[1].LastStatus != "failed" ||
		got[1].LastError != "endpoint answered 404" || !got[1].LastAt.Equal(at) {
		t.Errorf("last deliveries = %+v", got)
	}

	failures(t, cols, []any{3, 2, "email", "", "ada@example.com", "neither", true, false, at, "", "", nil, false}, func(m sqlmock.Sqlmock) *sqlmock.ExpectedQuery {
		return m.ExpectQuery(query)
	}, func(s *Store) error {
		_, err := s.AlertChannels(ctx, 2)

		return err
	})
}

// failures runs a listing against a query that fails, a row that does not
// scan, and a result that breaks half way; each must come back as an error.
func failures(t *testing.T, cols []string, badRow []any, expect func(sqlmock.Sqlmock) *sqlmock.ExpectedQuery, call func(*Store) error) {
	t.Helper()

	down := errors.New("connection lost")

	cases := map[string]func(*sqlmock.ExpectedQuery){
		"query fails": func(q *sqlmock.ExpectedQuery) { q.WillReturnError(down) },
		"row does not scan": func(q *sqlmock.ExpectedQuery) {
			values := make([]driver.Value, len(badRow))
			for i, v := range badRow {
				values[i] = v
			}

			q.WillReturnRows(sqlmock.NewRows(cols).AddRow(values...))
		},
		"rows break": func(q *sqlmock.ExpectedQuery) {
			q.WillReturnRows(sqlmock.NewRows(cols).RowError(0, down).AddRow(make([]driver.Value, len(cols))...))
		},
	}

	for name, arrange := range cases {
		s, m := mock(t)
		arrange(expect(m))

		if err := call(s); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestMatchingRulesAndEnabledChannelsFailures(t *testing.T) {
	ctx := context.Background()

	failures(t, []string{"id", "team_id", "plan", "position", "channel_ids", "guest"}, []any{11, 2, "free", "fourth", nil, 0},
		func(m sqlmock.Sqlmock) *sqlmock.ExpectedQuery {
			return m.ExpectQuery(`FROM alert_rules r JOIN teams t`)
		},
		func(s *Store) error {
			_, err := s.MatchingRules(ctx, 7, RuleDrift, 4)

			return err
		})

	failures(t, []string{"id", "team_id", "kind", "name", "target", "secret_enc"}, []any{"x", 2, "email", "", "a@example.com", nil},
		func(m sqlmock.Sqlmock) *sqlmock.ExpectedQuery { return m.ExpectQuery(`FROM alert_channels`) },
		func(s *Store) error {
			_, err := s.EnabledChannels(ctx, 2)

			return err
		})

	// No rule matches: an empty answer, not an error.
	s, m := mock(t)
	// The position is counted up to the first rule of the rule's service.
	m.ExpectQuery(`r\.id, r\.team_id, t\.plan,\s+\(SELECT COUNT\(DISTINCT o\.service_id\) FROM alert_rules o WHERE o\.team_id = r\.team_id AND o\.enabled = 1 AND o\.id <=\s+`+
		`\(SELECT MIN\(f\.id\) FROM alert_rules f WHERE f\.team_id = r\.team_id AND f\.service_id = r\.service_id AND f\.enabled = 1\)\),\s+r\.channel_ids, t\.owner_id IS NULL`).
		WithArgs(uint32(7), RuleDrift, uint8(4)).WillReturnRows(sqlmock.NewRows([]string{"id", "team_id", "plan", "position", "channel_ids", "guest"}))

	if got, err := s.MatchingRules(ctx, 7, RuleDrift, 4); err != nil || len(got) != 0 {
		t.Errorf("no match: %+v, %v", got, err)
	}
}

func TestCountAlertServicesLeavesOneOut(t *testing.T) {
	const query = `SELECT COUNT\(DISTINCT service_id\) FROM alert_rules WHERE team_id = \? AND service_id <> \?`
	ctx := context.Background()

	s, m := mock(t)
	m.ExpectQuery(query).WithArgs(uint64(2), uint32(7)).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(3))

	if n, err := s.CountAlertServices(ctx, 2, 7); n != 3 || err != nil {
		t.Fatalf("CountAlertServices = %d, %v", n, err)
	}

	s, m = mock(t)
	m.ExpectQuery(query).WillReturnError(errors.New("connection lost"))

	if _, err := s.CountAlertServices(ctx, 2, 7); err == nil {
		t.Fatal("a failed count was reported as a number")
	}
}

// Deleting is scoped by team in the statement itself: another team's ID
// matches no row.
func TestDeleteAlertRuleAndChannelAreTeamScoped(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name  string
		query string
		call  func(*Store) (bool, error)
	}{
		{"rule", `DELETE FROM alert_rules WHERE team_id = ? AND id = ?`,
			func(s *Store) (bool, error) { return s.DeleteAlertRule(ctx, 2, 11) }},
		{"channel", `DELETE FROM alert_channels WHERE team_id = ? AND id = ?`,
			func(s *Store) (bool, error) { return s.DeleteAlertChannel(ctx, 2, 11) }},
	}

	for _, tc := range tests {
		for affected, want := range map[int64]bool{1: true, 0: false} {
			s, m := mock(t)
			m.ExpectExec(regexp.QuoteMeta(tc.query)).WithArgs(uint64(2), uint64(11)).WillReturnResult(sqlmock.NewResult(0, affected))

			if ok, err := tc.call(s); ok != want || err != nil {
				t.Errorf("%s, %d rows: %v, %v", tc.name, affected, ok, err)
			}
		}

		s, m := mock(t)
		m.ExpectExec(regexp.QuoteMeta(tc.query)).WillReturnError(errors.New("connection lost"))

		if ok, err := tc.call(s); ok || err == nil {
			t.Errorf("%s: a failed delete reported %v, %v", tc.name, ok, err)
		}
	}
}

func TestCreateAlertChannel(t *testing.T) {
	const insert = `INSERT INTO alert_channels \(team_id, kind, name, target, secret_enc, created_at\) VALUES \(\?, \?, \?, \?, \?, \?\)`
	ctx := context.Background()

	// Email has no secret: NULL is stored, so "secret_enc IS NOT NULL" is false.
	s, m := mock(t)
	m.ExpectExec(insert).WithArgs(uint64(2), "email", "", "ada@example.com", nil, atSQL).WillReturnResult(sqlmock.NewResult(5, 1))

	if id, err := s.CreateAlertChannel(ctx, AlertChannel{TeamID: 2, Kind: "email", Target: "ada@example.com", SecretEnc: []byte{}}, at); id != 5 || err != nil {
		t.Fatalf("email channel: %d, %v", id, err)
	}

	s, m = mock(t)
	m.ExpectExec(insert).WithArgs(uint64(2), "webhook", "Payments", "masked", []byte{1, 2, 3}, atSQL).WillReturnResult(sqlmock.NewResult(6, 1))

	if id, err := s.CreateAlertChannel(ctx, AlertChannel{TeamID: 2, Kind: "webhook", Name: "Payments", Target: "masked", SecretEnc: []byte{1, 2, 3}}, at); id != 6 || err != nil {
		t.Fatalf("webhook channel: %d, %v", id, err)
	}

	s, m = mock(t)
	m.ExpectExec(insert).WillReturnError(errors.New("connection lost"))

	if id, err := s.CreateAlertChannel(ctx, AlertChannel{TeamID: 2, Kind: "email"}, at); id != 0 || err == nil {
		t.Fatalf("failed insert: %d, %v", id, err)
	}
}

func TestInsertDeliveryFailures(t *testing.T) {
	ctx := context.Background()
	d := Delivery{TeamID: 2, RuleID: 3, ChannelID: 4, IncidentID: 5, Event: "opened", DedupeKey: strings.Repeat("a", 64)}

	tests := []struct {
		name   string
		result func(*sqlmock.ExpectedExec)
	}{
		{"the insert fails", func(e *sqlmock.ExpectedExec) { e.WillReturnError(errors.New("connection lost")) }},
		{"the row count is unknown", func(e *sqlmock.ExpectedExec) {
			e.WillReturnResult(sqlmock.NewErrorResult(errors.New("no row count")))
		}},
	}

	for _, tc := range tests {
		s, m := mock(t)
		tc.result(m.ExpectExec(`INSERT IGNORE INTO alert_deliveries`))

		// Not fresh: a claim that cannot be confirmed must not be sent on.
		if id, fresh, err := s.InsertDelivery(ctx, d, at); id != 0 || fresh || err == nil {
			t.Errorf("%s: %d, %v, %v", tc.name, id, fresh, err)
		}
	}

	// Social posts claim with team, rule and channel zero.
	s, m := mock(t)
	m.ExpectExec(`INSERT IGNORE INTO alert_deliveries`).
		WithArgs(uint64(0), uint64(0), uint64(0), uint64(5), "social-bluesky-resolved", d.DedupeKey, DeliveryPending, atSQL, uint32(0), "", "").
		WillReturnResult(sqlmock.NewResult(9, 1))

	if id, fresh, err := s.InsertDelivery(ctx, Delivery{IncidentID: 5, Event: "social-bluesky-resolved", DedupeKey: d.DedupeKey}, at); id != 9 || !fresh || err != nil {
		t.Fatalf("social claim: %d, %v, %v", id, fresh, err)
	}
}

func TestFinishDeliveryBoundaries(t *testing.T) {
	ctx := context.Background()
	update := regexp.QuoteMeta(`UPDATE alert_deliveries SET status = ?, error = ?, sent_at = ? WHERE id = ?`)

	tests := []struct {
		name, text, stored string
	}{
		{"empty", "", ""},
		{"exactly the column", strings.Repeat("x", 255), strings.Repeat("x", 255)},
		{"one over", strings.Repeat("x", 256), strings.Repeat("x", 255)},
		{"a character across the cut", strings.Repeat("x", 253) + "€", strings.Repeat("x", 253)},
		{"a character ending at the cut", strings.Repeat("x", 252) + "€", strings.Repeat("x", 252) + "€"},
	}

	for _, tc := range tests {
		s, m := mock(t)
		m.ExpectExec(update).WithArgs(DeliveryFailed, tc.stored, nil, uint64(77)).WillReturnResult(sqlmock.NewResult(0, 1))

		if err := s.FinishDelivery(ctx, 77, DeliveryFailed, tc.text, at); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}

	s, m := mock(t)
	m.ExpectExec(update).WillReturnError(errors.New("connection lost"))

	if err := s.FinishDelivery(ctx, 77, DeliverySent, "", at); err == nil {
		t.Error("a failed update was reported as recorded")
	}
}

// A channel was told of an incident when its last word of it is not that it
// is over. What failed or was skipped is no word at all, and only the team's
// own deliveries are read.
func TestToldOfIncident(t *testing.T) {
	ctx := context.Background()
	query := `SELECT channel_id, event FROM alert_deliveries\s+WHERE team_id = \? AND incident_id = \? AND event IN \('opened', 'updated', 'resolved', 'ongoing'\) ` +
		`AND status NOT IN \(\?, \?, \?, \?\)\s+AND \(status <> \? OR created_at >= \?\)\s+ORDER BY id DESC`

	s, m := mock(t)
	m.ExpectQuery(query).WithArgs(uint64(2), uint64(5), DeliveryFailed, DeliveryCapped, DeliveryLeft, DeliveryPaused, DeliveryPending, sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"channel_id", "event"}).
			AddRow(11, "updated").AddRow(12, "resolved").AddRow(11, "opened").AddRow(12, "opened").AddRow(13, "ongoing"))

	if got, err := s.ToldOfIncident(ctx, 2, 5, time.Time{}); err != nil || !slices.Equal(got, []uint64{11, 13}) {
		t.Errorf("told = %v, %v; want 11 and 13", got, err)
	}

	s, m = mock(t)
	m.ExpectQuery(query).WillReturnError(errors.New("down"))

	if _, err := s.ToldOfIncident(ctx, 2, 5, time.Time{}); err == nil {
		t.Error("a failed read says that nobody was told")
	}
}
