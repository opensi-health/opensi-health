//go:build integration

package store

import (
	"errors"
	"testing"
	"time"
)

// AG2: an alert that is paused uses none of the plan's services, is not sent,
// and starts again as the same row; a place that is paused gets nothing.
func TestITPausedAlertsUseNoAllowance(t *testing.T) {
	s, _ := itStore(t)
	user, team := itTeam(t, s, "ada@example.test", "free")
	_, other := itTeam(t, s, "bob@example.test", "free")

	three := itRules(t, s, user, team, 1, 2, 3)

	add := func(services ...uint32) ([]AlertRule, error) {
		in := make([]AlertRule, len(services))
		for i, id := range services {
			in[i] = AlertRule{TeamID: team, UserID: user, ServiceID: id, Kind: RuleStatus, MinSeverity: 3}
		}

		return s.CreateAlertRules(itCtx, in, 3, at)
	}

	var over *AlertLimitError
	if _, err := add(4); !errors.As(err, &over) {
		t.Fatalf("a fourth service on a plan of three: %v", err)
	}

	if err := s.PauseAlertRules(itCtx, other, []uint64{three[0].ID}, true, 3); err != nil || !itAll(t, s, team)[0].Enabled {
		t.Fatalf("another team paused it: %v", err)
	}

	if err := s.PauseAlertRules(itCtx, team, []uint64{three[0].ID}, true, 3); err != nil || itAll(t, s, team)[0].Enabled {
		t.Fatalf("pause: %v", err)
	}

	if m, err := s.MatchingRules(itCtx, 1, RuleStatus, 4); err != nil || len(m) != 0 {
		t.Errorf("a paused alert fires: %+v, %v", m, err)
	}

	if n, err := s.CountAlertServices(itCtx, team, 0); err != nil || n != 2 {
		t.Errorf("counted %d, %v", n, err)
	}

	if added, err := add(4); err != nil || len(added) != 1 {
		t.Fatalf("pausing made no room: %+v, %v", added, err)
	}

	// It is the third that is on, so the plan covers it.
	if m, _ := s.MatchingRules(itCtx, 4, RuleStatus, 4); len(m) != 1 || m[0].Position != 3 {
		t.Errorf("position %+v", m)
	}

	if err := s.PauseAlertRules(itCtx, team, []uint64{three[0].ID}, false, 3); !errors.As(err, &over) || over.Covered != 3 || over.Adding != 1 {
		t.Errorf("resumed past the plan: %v", err)
	}

	if _, err := add(1); !errors.As(err, &over) {
		t.Errorf("added again past the plan: %v", err)
	}

	if err := s.PauseAlertRules(itCtx, team, []uint64{three[1].ID}, true, 3); err != nil {
		t.Fatal(err)
	}

	back, err := add(1)
	if err != nil || len(back) != 1 || back[0].ID != three[0].ID {
		t.Fatalf("adding it again: %+v, %v", back, err)
	}

	if all := itAll(t, s, team); len(all) != 4 || !all[0].Enabled || all[0].MinSeverity != 3 {
		t.Errorf("%+v", all)
	}

	// Taking a removal back counts what is on alone.
	_, undo, err := s.RemoveAlertRules(itCtx, team, []uint64{three[0].ID}, at)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok, err := s.RestoreAlertRules(itCtx, team, undo, at.Add(-time.Hour), 3); !ok || err != nil {
		t.Errorf("with a paused one there, taking back: %v, %v", ok, err)
	}

	id, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "slack", Target: "h", SecretEnc: []byte{1}}, at)
	if err != nil {
		t.Fatal(err)
	}

	for _, paused := range []bool{true, false} {
		if err := s.PauseAlertChannel(itCtx, other, id, !paused); err != nil {
			t.Fatal(err)
		}

		if err := s.PauseAlertChannel(itCtx, team, id, paused); err != nil {
			t.Fatal(err)
		}

		on, _ := s.EnabledChannels(itCtx, team)
		all, err := s.SealedChannels(itCtx, team)

		if (len(on) == 0) != paused || err != nil || len(all) != 1 || all[0].Enabled == paused || len(all[0].SecretEnc) != 1 {
			t.Errorf("paused %v: %+v, %+v, %v", paused, on, all, err)
		}
	}
}
