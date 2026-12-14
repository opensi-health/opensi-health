// Package store holds every MySQL statement in the program. The live request
// path never calls it: pages are served from the in-memory snapshot. MySQL is
// written once a minute in a batch and read at boot, by the data API and by
// the signed-in app.
package store

import (
	"context"
	"database/sql"
	"time"
)

// DB is the part of GoFr's SQL datasource the repositories use. Both
// container.DB (ctx.SQL) and *sql.DB satisfy it.
type DB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Store is the root of the repositories. Files in this package add methods to
// it, one file per area.
type Store struct {
	DB DB
}

// New wraps a GoFr SQL datasource.
func New(db DB) *Store { return &Store{DB: db} }

// TimeLayout is how a UTC time is written into a DATETIME(3) column. Times
// are passed as strings so that the result does not depend on the driver's
// loc/parseTime settings.
const TimeLayout = "2006-01-02 15:04:05.000"

// T formats a time for a DATETIME(3) column.
func T(t time.Time) string { return t.UTC().Format(TimeLayout) }

// NT formats an optional time; the zero time becomes NULL.
func NT(t time.Time) any {
	if t.IsZero() {
		return nil
	}

	return T(t)
}

// Time is a scan target for DATETIME columns that works whether or not the
// driver was opened with parseTime.
type Time struct {
	time.Time
	Valid bool
}

// Scan implements sql.Scanner.
func (t *Time) Scan(v any) error {
	switch x := v.(type) {
	case nil:
		t.Time, t.Valid = time.Time{}, false
	case time.Time:
		// GoFr opens MySQL with loc=Local, so the driver labels the stored
		// wall clock with the machine's zone. We always store UTC: take the
		// wall clock as it is and call it UTC, rather than converting.
		t.Time = time.Date(x.Year(), x.Month(), x.Day(), x.Hour(), x.Minute(), x.Second(), x.Nanosecond(), time.UTC)
		t.Valid = true
	case []byte:
		return t.parse(string(x))
	case string:
		return t.parse(x)
	}

	return nil
}

func (t *Time) parse(s string) error {
	for _, layout := range []string{"2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05", "2006-01-02"} {
		if v, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			t.Time, t.Valid = v, true
			return nil
		}
	}

	t.Time, t.Valid = time.Time{}, false

	return nil
}
