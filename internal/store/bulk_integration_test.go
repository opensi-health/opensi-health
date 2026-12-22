//go:build integration

package store

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestITI53BulkStaysInsideItsTeam(t *testing.T) {
	s, _ := itStore(t)
	user, team := itTeam(t, s, "a@example.test", "pro")
	_, other := itTeam(t, s, "b@example.test", "pro")

	mine, err := s.CreateAlertRules(itCtx, []AlertRule{
		{TeamID: team, UserID: user, ServiceID: 1, Kind: RuleStatus, MinSeverity: 2},
		{TeamID: team, UserID: user, ServiceID: 2, Kind: RuleStatus, MinSeverity: 2},
	}, -1, at)
	if err != nil || len(mine) != 2 || mine[0].ID == 0 || mine[1].ID == mine[0].ID {
		t.Fatalf("CreateAlertRules = %+v, %v", mine, err)
	}

	theirs, err := s.CreateAlertRules(itCtx, []AlertRule{{TeamID: other, UserID: user, ServiceID: 1, Kind: RuleStatus, MinSeverity: 2}}, -1, at)
	if err != nil || len(theirs) != 1 {
		t.Fatalf("the other team's: %+v, %v", theirs, err)
	}

	// The same pick again adds nothing.
	if again, err := s.CreateAlertRules(itCtx, []AlertRule{{TeamID: team, UserID: user, ServiceID: 1, Kind: RuleStatus, MinSeverity: 4}}, -1, at); err != nil || len(again) != 0 {
		t.Fatalf("again = %+v, %v", again, err)
	}

	ids := []uint64{mine[0].ID, mine[1].ID, theirs[0].ID}

	// Matched, not changed: one row already has the value after the first.
	for range 2 {
		if n, err := s.SetAlertRulesSeverity(itCtx, team, ids, 4); err != nil || n != 2 {
			t.Fatalf("SetAlertRulesSeverity = %d, %v; want 2", n, err)
		}
	}

	if n, err := s.DeleteAlertRules(itCtx, team, ids); err != nil || n != 2 {
		t.Fatalf("DeleteAlertRules = %d, %v; want 2", n, err)
	}

	left, err := s.AlertRules(itCtx, other)
	if err != nil || len(left) != 1 || left[0].MinSeverity != 2 {
		t.Fatalf("the other team's rules = %+v, %v", left, err)
	}
}

// Two batches at once cannot pass the limit between them, and nor can two
// single adds.
func TestITI56TheLimitHoldsForTwoAtOnce(t *testing.T) {
	s, _ := itStore(t)

	for round := range 20 {
		user, team := itTeam(t, s, "limit"+string(rune('a'+round))+"@example.test", "")

		batches := [][]uint32{{1, 2}, {3, 4}, {5}, {6}, {7}}

		var (
			wg    sync.WaitGroup
			start = make(chan struct{})
			errs  = make([]error, len(batches))
		)

		for i, services := range batches {
			wg.Add(1)

			go func() {
				defer wg.Done()

				var rules []AlertRule
				for _, id := range services {
					rules = append(rules, AlertRule{TeamID: team, UserID: user, ServiceID: id, Kind: RuleStatus, MinSeverity: 2})
				}

				<-start
				_, errs[i] = s.CreateAlertRules(itCtx, rules, 3, at)
			}()
		}

		close(start)
		wg.Wait()

		refused := 0

		for _, err := range errs {
			var over *AlertLimitError

			switch {
			case errors.As(err, &over):
				refused++
			case err != nil:
				t.Fatalf("round %d: %v", round, err)
			}
		}

		n, err := s.CountAlertServices(itCtx, team, 0)
		if err != nil || n > 3 || n < 2 || refused == 0 {
			t.Fatalf("round %d: %d services, %d refused, %v", round, n, refused, err)
		}
	}
}

// The previous page of the audit log, against the list itself.
func TestITI58AuditPrev(t *testing.T) {
	s, _ := itStore(t)

	var rows []AuditRow
	for i := range 25 {
		// Pairs share a time, so the ID decides their order.
		rows = append(rows, AuditRow{At: at.Add(time.Duration(i/2) * time.Second), TeamID: 1, ActorUserID: 1, Action: "signin", Outcome: "ok", Detail: "{}"})
	}

	if err := s.InsertAuditRows(itCtx, rows); err != nil {
		t.Fatalf("InsertAuditRows: %v", err)
	}

	f := AuditFilter{HasTeam: true, TeamID: 1}
	cursors := []uint64{0}

	for {
		page, more, err := s.AuditSearch(itCtx, f, cursors[len(cursors)-1], 7)
		if err != nil {
			t.Fatal(err)
		}

		if !more {
			break
		}

		cursors = append(cursors, page[len(page)-1].ID)
	}

	if len(cursors) != 4 {
		t.Fatalf("cursors %v", cursors)
	}

	for i := 1; i < len(cursors); i++ {
		if prev, err := s.AuditPrev(itCtx, f, cursors[i], 7); err != nil || prev != cursors[i-1] {
			t.Errorf("AuditPrev of page %d = %d, %v; want %d", i+1, prev, err, cursors[i-1])
		}
	}

	// Another team's row is no cursor.
	if prev, err := s.AuditPrev(itCtx, AuditFilter{HasTeam: true, TeamID: 2}, cursors[2], 7); err != nil || prev != 0 {
		t.Errorf("another team's cursor gave %d, %v", prev, err)
	}
}
