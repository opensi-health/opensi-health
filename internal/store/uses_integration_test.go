//go:build integration

package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestServiceUsesOnRealMySQL(t *testing.T) {
	t.Parallel()

	s, db := itStore(t)
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	_, a := itTeam(t, s, "a@example.com", "pro")
	_, b := itTeam(t, s, "b@example.com", "pro")

	add := func(team uint64, name string) uint64 {
		t.Helper()

		id, err := s.CreateService(itCtx, svc(team, name), 20, true, now)
		if err != nil || id == 0 {
			t.Fatal(id, err)
		}

		return id
	}

	one, two, other := add(a, "one"), add(a, "two"), add(b, "other")

	set := func(team, id uint64, uses ...uint32) {
		t.Helper()

		if err := s.SetServiceUses(itCtx, team, id, uses); err != nil {
			t.Fatal(err)
		}
	}

	is := func(what string, id uint64, want ...uint32) {
		t.Helper()

		got, err := s.ServiceUses(itCtx, id)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v, %v, want %v", what, got, err, want)
		}
	}

	is("before", one)

	// The IDs of the catalog fill a whole INT UNSIGNED.
	set(a, one, 3, 1, 4294967295, 3)
	is("set, one named twice", one, 1, 3, 4294967295)

	set(a, two, 7)
	set(b, other, 8, 9)
	set(a, one, 2, 3)
	is("replaced", one, 2, 3)
	is("the team's other one", two, 7)

	// Another team's service is not theirs to change, nor to read.
	set(b, one, 99)
	is("after another team's set", one, 2, 3)

	set(b, one)
	is("after another team's clear", one, 2, 3)

	mine, err := s.TeamUses(itCtx, a)
	if err != nil || len(mine) != 2 || !slices.Equal(mine[one], []uint32{2, 3}) || !slices.Equal(mine[two], []uint32{7}) {
		t.Errorf("the team's: %v, %v", mine, err)
	}

	if m, err := s.TeamUses(itCtx, b); err != nil || len(m) != 1 || !slices.Equal(m[other], []uint32{8, 9}) {
		t.Errorf("the other team's: %v, %v", m, err)
	}

	// One that does not exist is no error, and makes no row.
	set(a, 999999, 1)

	if n := itCount(t, db, `SELECT COUNT(*) FROM private_uses`); n != 3 {
		t.Errorf("%d rows, want one for each service", n)
	}

	// Cleared.
	set(a, one)
	is("cleared", one)
	is("the team's other one", two, 7)

	// At most twenty.
	var many []uint32
	for i := range uint32(MaxUses + 5) {
		many = append(many, 100+i)
	}

	set(a, one, many...)
	is("too many", one, many[:MaxUses]...)

	// They go with the service, and with the team.
	if n, err := s.DeleteServices(itCtx, a, []uint64{one}); n != 1 || err != nil {
		t.Fatal(n, err)
	}

	is("removed", one)

	if n := itCount(t, db, `SELECT COUNT(*) FROM private_uses`); n != 2 {
		t.Errorf("%d rows after the service went, want 2", n)
	}

	itDo(t, db, `DELETE FROM teams WHERE id = ?`, b)
	is("of a removed team", other)

	if n := itCount(t, db, `SELECT COUNT(*) FROM private_uses`); n != 1 {
		t.Errorf("%d rows after the team went, want 1", n)
	}
}

// betweenDB runs something once, right before the first statement that holds
// a fragment.
type betweenDB struct {
	DB
	at  string
	run func()
}

func (d *betweenDB) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if run := d.run; run != nil && strings.Contains(q, d.at) {
		d.run = nil

		run()
	}

	return d.DB.ExecContext(ctx, q, args...)
}

// Two sets of the same service at once, a form sent twice or a person and
// their app: what stays is one of the two, and never more than twenty.
func TestTwoSetsOfUsesAtOnce(t *testing.T) {
	t.Parallel()

	s, db := itStore(t)
	_, team := itTeam(t, s, "a@example.com", "pro")

	id, err := s.CreateService(itCtx, svc(team, "one"), 20, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	var first, second []uint32
	for i := range uint32(MaxUses) {
		first, second = append(first, 100+i), append(second, 200+i)
	}

	slow := New(&betweenDB{DB: db, at: "INTO private_uses", run: func() {
		if err := s.SetServiceUses(itCtx, team, id, second); err != nil {
			t.Error(err)
		}
	}})

	if err := slow.SetServiceUses(itCtx, team, id, first); err != nil {
		t.Fatal(err)
	}

	got, err := s.ServiceUses(itCtx, id)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) == 2*MaxUses {
		t.Errorf("two at once left both lists, %d services where %d is the most", len(got), MaxUses)
	}

	if !slices.Equal(got, first) && !slices.Equal(got, second) {
		t.Errorf("left %v", got)
	}
}
