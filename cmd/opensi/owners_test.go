package main

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/store"
)

// What a public page says about an owner comes from memory: the claims are
// read once at start, and after that no page asks the database.
func TestAPageReadsTheOwnerFromMemory(t *testing.T) {
	a, _ := testAccounts(t)

	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if d, at := a.owned(1); d != "" || !at.IsZero() {
		t.Errorf("before the wiring: %q, %v", d, at)
	}

	holder, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	openai, cursor := holder.Get().Catalog.Service("openai"), holder.Get().Catalog.Service("cursor")

	a.holder = holder
	a.owners = account.NewOwners(a.h, account.OwnersDeps{ByID: ownedByID(holder), Repo: store.New(db)})

	m.ExpectQuery(`SELECT service_id, domain, proved_at FROM owner_claims`).
		WillReturnRows(sqlmock.NewRows([]string{"service_id", "domain", "proved_at"}).
			AddRow(openai.ID, "openai.com", testNow).AddRow(cursor.ID, "x.ai", testNow))

	if err := a.owners.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	if d, at := a.owned(openai.ID); d != "openai.com" || !at.Equal(testNow) {
		t.Errorf("openai: %q, %v", d, at)
	}

	// Cursor stands on another company's status page: no domain is asked for,
	// and a claim made with that company's is not shown.
	if d, at := a.owned(cursor.ID); d != "" || at != (time.Time{}) {
		t.Errorf("cursor: %q, %v", d, at)
	}
}
