package main

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/vendor"
)

// I170 in docs/INVARIANTS.md: a record loaded at boot counts as read since the
// start only once its page was read.
func TestI170ARecordLoadedAtBootIsNotReadSinceTheStart(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 12, 26, 12, 30, 0, 0, time.UTC)
	stored := "2026-12-26 05:28:00"

	m.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{"page", "vendor_id", "also_ids", "url", "title", "level", "maintenance",
		"posted_at", "resolved_at", "impact_start", "impact_end", "impact_from", "impact_text", "parts", "part_ids", "updates", "origin", "first_read_at", "read_at"}).
		AddRow("status.mistral.ai", "x", "[]", "", "Errors", "", false, stored, nil, nil, nil, "", "", "[]", "[]", "[]", vendor.OriginRead, stored, stored))

	book := &vendor.Book{}
	if err := loadVendor(context.Background(), &store.Store{DB: db}, book, now); err != nil {
		t.Fatal(err)
	}

	got := book.Get("status.mistral.ai/x")
	if got == nil || got.ReadSinceStart() {
		t.Fatalf("loaded: %+v", got)
	}

	// A late reading from before the stored one tells nothing new.
	late := vendor.Incident{Page: got.Page, VendorID: got.VendorID, Title: got.Title, PostedAt: got.PostedAt, FirstReadAt: got.FirstReadAt, ReadAt: got.ReadAt.Add(-time.Hour)}
	if book.Put([]vendor.Incident{late}); book.Get(got.Key()).ReadSinceStart() {
		t.Error("an older reading made the stored time the last")
	}

	late.ReadAt = now
	if changed := book.Put([]vendor.Incident{late}); len(changed) != 0 {
		t.Errorf("a reading with nothing new gives %d records to store", len(changed))
	}

	if got := book.Get(got.Key()); !got.ReadSinceStart() || !got.ReadAt.Equal(now) {
		t.Errorf("read again: %v, since the start %v", got.ReadAt, got.ReadSinceStart())
	}
}
