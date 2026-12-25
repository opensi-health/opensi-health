package main

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/store"
)

func auditAccounts(t *testing.T, retentionDays int) (*accounts, sqlmock.Sqlmock, *logSpy) {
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

	st, log := store.New(db), &logSpy{}

	return &accounts{st: st, log: log, audit: account.NewAudit(st, retentionDays, func() time.Time { return testNow }, log)}, m, log
}

// A config reload that succeeded is a row of the system's, in no team.
func TestConfigReloadIsAudited(t *testing.T) {
	a, m, _ := auditAccounts(t, 365)

	m.ExpectExec(regexp.QuoteMeta(`INSERT INTO audit_log (at, team_id, actor_user_id, action, target_type, target_id, outcome, detail)`)).
		WithArgs("2026-10-04 12:00:00.000", uint64(0), uint64(0), "admin.config_reload", "config", "", "ok", "{}").
		WillReturnResult(sqlmock.NewResult(1, 1))

	a.configReloaded(nil)

	// Before the database is there (a reload during boot) and with the audit
	// log off there is nothing to write to, and nothing breaks.
	a.st.DB = nil
	a.configReloaded(nil)

	(&accounts{}).configReloaded(nil)
	(&accounts{st: store.New(nil)}).configReloaded(nil)
}

// The retention cron removes audit rows older than AUDIT_RETENTION_DAYS, in
// one bounded statement per batch.
func TestAuditRetentionCron(t *testing.T) {
	a, m, log := auditAccounts(t, 365)
	ctx := &gofr.Context{Context: context.Background()}

	del := `DELETE FROM audit_log WHERE at < \? AND NOT .* ORDER BY at LIMIT \?`

	m.ExpectExec(del).WithArgs("2025-10-04 12:00:00.000", 5000).WillReturnResult(sqlmock.NewResult(0, 5000))
	m.ExpectExec(del).WithArgs("2025-10-04 12:00:00.000", 5000).WillReturnResult(sqlmock.NewResult(0, 12))

	a.pruneAudit(ctx)

	if lines := log.all(); len(lines) != 1 || !strings.Contains(lines[0], "5012 audit rows older than 365 days") {
		t.Fatalf("log = %q", lines)
	}

	// Kept forever: no statement at all.
	forever, _, log := auditAccounts(t, 0)
	forever.pruneAudit(ctx)

	if lines := log.all(); len(lines) != 0 {
		t.Fatalf("retention 0 logged %q", lines)
	}

	// Off: nothing.
	(&accounts{}).pruneAudit(ctx)
}

// The audit log says what an operator did to the reports, and to how many.
func TestWhatHappenedToReportsIsLogged(t *testing.T) {
	for what, want := range map[string]string{"closed": "admin.issues_close", "opened": "admin.issues_open", "removed": "admin.issues_remove"} {
		if e := issuesEntry(2, what); e.Action != want || e.Detail.Name != "2 reports" || e.TargetID != "" {
			t.Errorf("%s: %+v", what, e)
		}
	}

	if e := issuesEntry(1, "removed"); e.Detail.Name != "1 report" {
		t.Errorf("one: %+v", e)
	}
}

// And what an operator did to submitted websites, and to how many.
func TestWhatHappenedToWebsitesIsLogged(t *testing.T) {
	for what, want := range map[string]string{"kept": "admin.sites_keep", "removed": "admin.sites_remove"} {
		if e := sitesEntry(2, what); e.Action != want || e.Detail.Name != "2 websites" || e.TargetID != "" {
			t.Errorf("%s: %+v", what, e)
		}
	}
}
