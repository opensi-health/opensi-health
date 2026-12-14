//go:build integration

package store

import (
	"testing"

	"gofr.dev/pkg/gofr/migration"

	"github.com/opensi-health/opensi-health/migrations"
)

// I34 on MySQL: migration 20261213120002 sorts the status.x.ai incidents
// whose titles name a product in their words. For Cursor ("Grok Build") a
// title that names another Grok product becomes "Other xAI product" and
// stops counting; for xAI's API only "Grok Bot" and "Grok Build" do. A title
// that names no product, or Cursor's own, is left as it was, and so is every
// row outside the migration's reach. A second run changes nothing.
func TestI34UnprefixedSharedPageIncidentsAreSortedOnRealMySQL(t *testing.T) {
	_, db := itStore(t)

	const cursor, xai, other = 2052879802, 2968825406, 1234

	rows := []struct {
		id      int
		service int
		started string
		affect  string
		want    string // affected afterwards; "" is unchanged
	}{
		{1, cursor, "2026-12-05 10:00:00", `{"source": "official", "by_page": true, "official_title": "Elevated error rates affecting Grok Bot"}`,
			`{"other": "xAI", "source": "official", "official_title": "Elevated error rates affecting Grok Bot"}`},
		{2, cursor, "2026-12-11 08:00:00", `{"source": "official", "by_page": true, "official_title": "Degraded performance affecting Grok models"}`,
			`{"other": "xAI", "source": "official", "official_title": "Degraded performance affecting Grok models"}`},
		{3, cursor, "2026-12-07 09:00:00", `{"source": "official", "by_page": true, "official_title": "Slow responses in Grok Build"}`, ""},
		{4, cursor, "2026-12-08 09:00:00", `{"source": "official", "by_page": true, "official_title": "Cursor tab completions failing on Grok"}`, ""},
		{5, cursor, "2026-12-09 09:00:00", `{"source": "official", "by_page": true, "official_title": "Elevated error rates"}`, ""},
		{6, cursor, "2026-12-09 10:00:00", `{"source": "official", "by_page": true, "official_title": "Grokking the logs: Elevated latency"}`, ""},
		{7, cursor, "2026-10-01 09:00:00", `{"source": "official", "by_page": true, "official_title": "Elevated error rates affecting Grok Bot"}`, ""},
		{8, cursor, "2026-12-05 10:00:00", `{"source": "measured", "by_page": true, "official_title": "Elevated error rates affecting Grok Bot"}`, ""},
		{9, cursor, "2026-12-05 10:00:00", `{"source": "official", "other": "xAI", "official_title": "[Grok API: Chat] API model outage"}`, ""},
		{10, xai, "2026-12-05 10:00:00", `{"source": "official", "by_page": true, "official_title": "Elevated error rates affecting Grok Bot"}`,
			`{"other": "xAI", "source": "official", "official_title": "Elevated error rates affecting Grok Bot"}`},
		{11, xai, "2026-12-11 08:00:00", `{"source": "official", "by_page": true, "official_title": "Degraded performance affecting Grok models"}`, ""},
		{12, other, "2026-12-05 10:00:00", `{"source": "official", "by_page": true, "official_title": "Elevated error rates affecting Grok Bot"}`, ""},
	}

	for _, r := range rows {
		if _, err := db.Exec(`INSERT INTO incidents (id, service_id, severity, started_at, summary, affected) VALUES (?, ?, 3, ?, 's', ?)`,
			r.id, r.service, r.started, r.affect); err != nil {
			t.Fatal(err)
		}
	}

	read := func() map[int]string {
		got := map[int]string{}

		for _, r := range rows {
			got[r.id] = itText(t, db, `SELECT CAST(affected AS CHAR) FROM incidents WHERE id = ?`, r.id)
		}

		return got
	}

	before := read()

	up := migrations.All()[20261213120002]
	if up.UP == nil {
		t.Fatal("there is no migration 20261213120002")
	}

	if err := up.UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatal(err)
	}

	after := read()

	for _, r := range rows {
		want := before[r.id]
		if r.want != "" {
			want = itText(t, db, `SELECT CAST(CAST(? AS JSON) AS CHAR)`, r.want)
		}

		if after[r.id] != want {
			t.Errorf("row %d: affected = %s, want %s", r.id, after[r.id], want)
		}
	}

	if err := up.UP(migration.Datasource{SQL: db}); err != nil {
		t.Fatal(err)
	}

	if again := read(); len(again) != len(after) {
		t.Fatal("rows changed in number")
	} else {
		for id, v := range again {
			if after[id] != v {
				t.Errorf("row %d changed on a second run: %s, then %s", id, after[id], v)
			}
		}
	}
}
