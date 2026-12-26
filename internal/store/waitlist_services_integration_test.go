//go:build integration

package store

import (
	"context"
	"testing"
	"time"
)

// A person who asks for alerts from the home page and then from the page of
// one provider, and of another, has asked for three things. Each is kept.
// Until this change the table held one row for an address and a feature, so
// the first one won and the others were dropped without a word.
//
// The notice that a feature is live still goes once to a person, not once
// for each provider they named.
func TestWaitlistKeepsEachServiceAPersonAskedForOnRealMySQL(t *testing.T) {
	st, db := itStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 8, 16, 0, 0, 0, time.UTC)

	const who = "person@company.com"

	joins := []struct{ source, service string }{
		{"/", ""}, {"/status/{id}", "anthropic"}, {"/status/{id}", "openai"},
		{"/is-{slug}-down", "anthropic"}, // the same provider again, from another page
		{"/", ""},                        // and the home page again
	}

	for i, j := range joins {
		if err := st.InsertWaitlist(ctx, who, "alerts", j.source, j.service, true, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}

	if err := st.InsertWaitlist(ctx, "other@company.com", "alerts", "/", "", true, now); err != nil {
		t.Fatal(err)
	}

	if err := st.InsertWaitlist(ctx, who, "signin", "/", "", true, now); err != nil {
		t.Fatal(err)
	}

	if got := itText(t, db, `SELECT GROUP_CONCAT(service ORDER BY id SEPARATOR ',') FROM waitlist WHERE email = ? AND feature = 'alerts'`, who); got != ",anthropic,openai" {
		t.Fatalf("services kept for one person = %q, want the home page entry, anthropic and openai, each once", got)
	}

	// Asking again for the same thing adds no row; the row counts it.
	if got := itText(t, db, `SELECT GROUP_CONCAT(asks ORDER BY id SEPARATOR ',') FROM waitlist WHERE email = ? AND feature = 'alerts'`, who); got != "2,2,1" {
		t.Fatalf("times asked, by row = %q, want 2 for the home page, 2 for anthropic, 1 for openai", got)
	}

	if got := itText(t, db, `SELECT asks FROM waitlist WHERE email = 'other@company.com'`); got != "1" {
		t.Fatalf("a person who asked once has asks = %q", got)
	}

	// The same provider asked again keeps the page it was first asked from.
	if got := itText(t, db, `SELECT source FROM waitlist WHERE email = ? AND feature = 'alerts' AND service = 'anthropic'`, who); got != "/status/{id}" {
		t.Errorf("source of the anthropic entry = %q, want the first page it was asked from", got)
	}

	// The counts are of people, not of rows.
	counts, err := st.WaitlistCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range counts {
		want := map[string]int{"alerts": 2, "signin": 1}[c.Feature]
		if c.Total != want || c.Waiting != want || c.Stuck != 0 {
			t.Errorf("%s: total %d, waiting %d, stuck %d; want %d people, all waiting", c.Feature, c.Total, c.Waiting, c.Stuck, want)
		}
	}

	// One notice a person: of three rows, one is offered for sending.
	pending, err := st.WaitlistPending(ctx, []string{"alerts"}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}

	if len(pending) != 2 {
		t.Fatalf("%d rows offered for the alerts notice, want 2: one for each person", len(pending))
	}

	var mine uint64

	for _, r := range pending {
		if r.Email == who {
			mine = r.ID
		}
	}

	if won, err := st.ClaimWaitlist(ctx, mine, now); err != nil || !won {
		t.Fatalf("claim = %v %v", won, err)
	}

	// While it is claimed, no other row of the person is offered.
	if again, _ := st.WaitlistPending(ctx, []string{"alerts"}, 0, 50); len(again) != 1 || again[0].Email == who {
		t.Errorf("while one row is claimed: %d rows offered, want only the other person's", len(again))
	}

	if err := st.MarkWaitlistNotified(ctx, mine, now); err != nil {
		t.Fatal(err)
	}

	// The notice covers every row of the person for that feature.
	if n := itCount(t, db, `SELECT COUNT(*) FROM waitlist WHERE email = ? AND feature = 'alerts' AND notified_at IS NULL`, who); n != 0 {
		t.Errorf("%d rows of the person are still without a notice after it was sent", n)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM waitlist WHERE email = ? AND feature = 'signin' AND notified_at IS NOT NULL`, who); n != 0 {
		t.Error("the alerts notice marked the person's row of another feature")
	}

	if left, _ := st.WaitlistPending(ctx, []string{"alerts"}, 0, 50); len(left) != 1 || left[0].Email != "other@company.com" {
		t.Errorf("after the notice: %d rows offered, want the other person's one", len(left))
	}

	// A provider named after the notice went out starts no second notice.
	if err := st.InsertWaitlist(ctx, who, "alerts", "/status/{id}", "cursor", true, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if late, _ := st.WaitlistPending(ctx, []string{"alerts"}, 0, 50); len(late) != 1 || late[0].Email != "other@company.com" {
		t.Errorf("a provider named after the notice was offered for a second notice: %+v", late)
	}

	counts, _ = st.WaitlistCounts(ctx)
	for _, c := range counts {
		if c.Feature == "alerts" && (c.Total != 2 || c.Waiting != 1) {
			t.Errorf("alerts after one notice: total %d, waiting %d; want 2 people, 1 waiting", c.Total, c.Waiting)
		}
	}
}
