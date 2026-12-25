//go:build integration

package store

import (
	"slices"
	"testing"
	"time"
)

// A service of the team's own that sends to a channel by choice sends there
// again once the removal of the channel is taken back.
func TestITARestoredChannelIsStillTheOnePicked(t *testing.T) {
	s, _ := itStore(t)
	_, team := itTeam(t, s, "a@example.com", "pro")

	kept, gone := itChannel(t, s, team, "email", "a@example.com"), itChannel(t, s, team, "slack", "hooks.slack.com ••••1234")

	add := func(name string, picks ...uint64) uint64 {
		t.Helper()

		v := svc(team, name)
		v.Channels = picks

		id, err := s.CreateService(itCtx, v, 20, true, at)
		if err != nil {
			t.Fatal(err)
		}

		return id
	}

	both, every, left := add("both", kept, gone), add("every"), add("left", gone)

	undo, err := s.RemoveAlertChannel(itCtx, team, gone, at)
	if undo == 0 || err != nil {
		t.Fatal(undo, err)
	}

	if _, err := s.DB.ExecContext(itCtx, `DELETE FROM private_targets WHERE id = ?`, left); err != nil {
		t.Fatal(err)
	}

	if ok, err := s.RestoreAlertChannel(itCtx, team, undo, at.Add(-time.Minute)); !ok || err != nil {
		t.Fatal(ok, err)
	}

	for id, want := range map[uint64][]uint64{both: {kept, gone}, every: nil, left: nil} {
		if got, err := s.ServicePicks(itCtx, id); err != nil || !slices.Equal(got, want) {
			t.Errorf("the channels of service %d = %v, %v; want %v", id, got, err, want)
		}
	}
}
