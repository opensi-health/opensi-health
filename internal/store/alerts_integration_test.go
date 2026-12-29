//go:build integration

package store

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// itRules adds a status alert for each service and returns them.
func itRules(t *testing.T, s *Store, user, team uint64, services ...uint32) []AlertRule {
	t.Helper()

	in := make([]AlertRule, len(services))
	for i, id := range services {
		in[i] = AlertRule{TeamID: team, UserID: user, ServiceID: id, Kind: RuleStatus, MinSeverity: 2}
	}

	if _, err := s.CreateAlertRules(itCtx, in, -1, at); err != nil {
		t.Fatal(err)
	}

	return itAll(t, s, team)
}

func itAll(t *testing.T, s *Store, team uint64) []AlertRule {
	t.Helper()

	rules, err := s.AlertRules(itCtx, team)
	if err != nil {
		t.Fatal(err)
	}

	return rules
}

// itSent adds a delivery that ended with a status.
func itSent(t *testing.T, s *Store, d Delivery, status, errText string, when time.Time) uint64 {
	t.Helper()

	if d.DedupeKey == "" {
		d.DedupeKey = fmt.Sprintf("%064d", when.UnixNano()+int64(d.TeamID)<<20+int64(d.ChannelID))
	}

	if d.Event == "" {
		d.Event = "opened"
	}

	id, fresh, err := s.InsertDelivery(itCtx, d, when)
	if err != nil || !fresh {
		t.Fatalf("InsertDelivery = %v, %v", fresh, err)
	}

	if status != DeliveryPending {
		if err := s.FinishDelivery(itCtx, id, status, errText, when); err != nil {
			t.Fatal(err)
		}
	}

	return id
}

func TestITAnAlertsChannels(t *testing.T) {
	s, _ := itStore(t)
	user, team := itTeam(t, s, "a@example.test", "pro")
	_, other := itTeam(t, s, "b@example.test", "pro")

	// Added with a choice, and without one.
	if _, err := s.CreateAlertRules(itCtx, []AlertRule{
		{TeamID: team, UserID: user, ServiceID: 1, Kind: RuleStatus, MinSeverity: 2, Channels: []uint64{5, 6}},
	}, -1, at); err != nil {
		t.Fatal(err)
	}

	rules := itRules(t, s, user, team, 2)
	if !slices.Equal(rules[0].Channels, []uint64{5, 6}) || rules[1].Channels != nil {
		t.Fatalf("read back as %v and %v", rules[0].Channels, rules[1].Channels)
	}

	for _, want := range [][]uint64{{7}, {}, nil, {1<<64 - 1}} {
		if ok, err := s.SetAlertRule(itCtx, team, rules[0].ID, 4, want); !ok || err != nil {
			t.Fatalf("SetAlertRule = %v, %v", ok, err)
		}

		// The same again changes no row and is still its alert.
		if ok, err := s.SetAlertRule(itCtx, team, rules[0].ID, 4, want); !ok || err != nil {
			t.Fatalf("the same again = %v, %v", ok, err)
		}

		got := itAll(t, s, team)[0]
		if !reflect.DeepEqual(got.Channels, want) || got.MinSeverity != 4 {
			t.Fatalf("read back as %#v at %d, want %#v", got.Channels, got.MinSeverity, want)
		}

		for what, ms := range map[string][]RuleMatch{
			"MatchingRules": first(s.MatchingRules(itCtx, 1, RuleStatus, 4)), "TeamMatchingRules": first(s.TeamMatchingRules(itCtx, team, 1, RuleStatus, 4)),
		} {
			if len(ms) != 1 || !reflect.DeepEqual(ms[0].Channels, want) {
				t.Fatalf("%s = %+v, want %#v", what, ms, want)
			}
		}
	}

	before := itAll(t, s, team)

	if ok, err := s.SetAlertRule(itCtx, other, rules[0].ID, 2, nil); ok || err != nil {
		t.Fatalf("through another team = %v, %v", ok, err)
	}

	if after := itAll(t, s, team); !reflect.DeepEqual(after, before) {
		t.Fatalf("another team changed it: %+v", after)
	}
}

func first[T any](v T, _ error) T { return v }

func TestITChannelNames(t *testing.T) {
	s, _ := itStore(t)
	_, team := itTeam(t, s, "a@example.test", "pro")
	_, other := itTeam(t, s, "b@example.test", "pro")

	id, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "email", Name: "Zählung 🚨", Target: "a@example.test"}, at)
	if err != nil {
		t.Fatal(err)
	}

	names := func(want string) {
		t.Helper()

		list, _ := s.AlertChannels(itCtx, team)
		on, _ := s.EnabledChannels(itCtx, team)
		many, _ := s.ChannelsOfTeams(itCtx, []uint64{team})

		for what, cs := range map[string][]AlertChannel{"AlertChannels": list, "EnabledChannels": on, "ChannelsOfTeams": many[team]} {
			if len(cs) != 1 || cs[0].Name != want {
				t.Errorf("%s = %+v, want the name %q", what, cs, want)
			}
		}
	}

	names("Zählung 🚨")

	if ok, err := s.RenameAlertChannel(itCtx, other, id, "Mine"); ok || err != nil {
		t.Fatalf("through another team = %v, %v", ok, err)
	}

	names("Zählung 🚨")

	for _, name := range []string{"Ops", "Ops", ""} {
		if ok, err := s.RenameAlertChannel(itCtx, team, id, name); !ok || err != nil {
			t.Fatalf("RenameAlertChannel = %v, %v", ok, err)
		}

		names(name)
	}
}

func TestITRemovedAlertsComeBackAsTheyWere(t *testing.T) {
	s, db := itStore(t)
	user, team := itTeam(t, s, "a@example.test", "free")
	otherUser, other := itTeam(t, s, "b@example.test", "pro")

	itRules(t, s, user, team, 1, 2, 3)
	theirs := itRules(t, s, otherUser, other, 1)[0]

	if _, err := s.SetAlertRule(itCtx, team, itAll(t, s, team)[1].ID, 4, []uint64{5}); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`UPDATE alert_rules SET enabled = 0 WHERE id = ?`, itAll(t, s, team)[2].ID); err != nil {
		t.Fatal(err)
	}

	before := itAll(t, s, team)

	if n, undo, err := s.RemoveAlertRules(itCtx, team, nil, at); n != 0 || undo != 0 || err != nil {
		t.Fatalf("removing none = %d, %d, %v", n, undo, err)
	}

	if n, undo, err := s.RemoveAlertRules(itCtx, team, []uint64{theirs.ID}, at); n != 0 || undo != 0 || err != nil || len(itAll(t, s, other)) != 1 {
		t.Fatalf("removing another team's = %d, %d, %v", n, undo, err)
	}

	n, undo, err := s.RemoveAlertRules(itCtx, team, []uint64{before[1].ID, before[2].ID, theirs.ID}, at)
	if n != 2 || undo == 0 || err != nil || len(itAll(t, s, team)) != 1 || len(itAll(t, s, other)) != 1 {
		t.Fatalf("RemoveAlertRules = %d, %d, %v", n, undo, err)
	}

	// Seen by its team, while it is recent.
	if r, ok, err := s.RemovedItem(itCtx, team, undo, at); !ok || err != nil || r.ID != undo || len(r.Rules) != 2 || r.Channel != nil {
		t.Fatalf("RemovedItem = %+v, %v, %v", r, ok, err)
	}

	if _, ok, err := s.RemovedItem(itCtx, other, undo, at); ok || err != nil {
		t.Fatalf("another team sees it: %v, %v", ok, err)
	}

	for what, try := range map[string]func() ([]AlertRule, bool, error){
		"another team": func() ([]AlertRule, bool, error) { return s.RestoreAlertRules(itCtx, other, undo, at, -1) },
		"too late": func() ([]AlertRule, bool, error) {
			return s.RestoreAlertRules(itCtx, team, undo, at.Add(time.Millisecond), -1)
		},
		"no such ID": func() ([]AlertRule, bool, error) { return s.RestoreAlertRules(itCtx, team, undo+1, at, -1) },
	} {
		if back, ok, err := try(); ok || err != nil || len(back) != 0 {
			t.Fatalf("%s: %+v, %v, %v", what, back, ok, err)
		}
	}

	if ok, err := s.RestoreAlertChannel(itCtx, team, undo, at); ok || err != nil {
		t.Fatalf("alerts put back as a channel: %v, %v", ok, err)
	}

	// One of two places is free, and it is taken in between. Of the two that
	// come back one is paused, and that one takes no place.
	itRules(t, s, user, team, 9)

	var over *AlertLimitError
	if _, ok, err := s.RestoreAlertRules(itCtx, team, undo, at, 2); ok || !errors.As(err, &over) || over.Covered != 2 || over.Adding != 1 {
		t.Fatalf("past the limit: %v, %v", ok, err)
	}

	if len(itAll(t, s, team)) != 2 {
		t.Fatal("a refused restore put something back")
	}

	if _, err := s.DeleteAlertRules(itCtx, team, []uint64{itAll(t, s, team)[1].ID}); err != nil {
		t.Fatal(err)
	}

	// Of many presses at once one puts them back.
	var (
		wg   sync.WaitGroup
		wins atomic.Int32
	)

	for range 8 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			back, ok, err := s.RestoreAlertRules(itCtx, team, undo, at, 3)
			if err != nil {
				t.Error(err)
			}

			if ok && len(back) == 2 {
				wins.Add(1)
			}
		}()
	}

	wg.Wait()

	if after := itAll(t, s, team); wins.Load() != 1 || !reflect.DeepEqual(after, before) {
		t.Fatalf("%d put them back:\nbefore %+v\nafter  %+v", wins.Load(), before, after)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM removed_items`); n != 0 {
		t.Errorf("%d removals are still kept", n)
	}
}

// An alert the team added again in between is left as it is; the rest come
// back. A second kind for a service that is covered takes no room.
func TestITRestoreBesideAnAlertAddedAgain(t *testing.T) {
	s, _ := itStore(t)
	user, team := itTeam(t, s, "a@example.test", "free")

	old := itRules(t, s, user, team, 1, 2)
	if _, err := s.CreateAlertRule(itCtx, AlertRule{TeamID: team, UserID: user, ServiceID: 1, Kind: RuleDrift, MinSeverity: 1}, at); err != nil {
		t.Fatal(err)
	}

	drift := itAll(t, s, team)[2]

	_, undo, err := s.RemoveAlertRules(itCtx, team, []uint64{old[0].ID, old[1].ID, drift.ID}, at)
	if err != nil {
		t.Fatal(err)
	}

	again := itRules(t, s, user, team, 1)[0]

	back, ok, err := s.RestoreAlertRules(itCtx, team, undo, at, 2)
	if !ok || err != nil || len(back) != 2 || back[0].ID != old[1].ID || back[1].ID != drift.ID {
		t.Fatalf("RestoreAlertRules = %+v, %v, %v", back, ok, err)
	}

	var ids []uint64
	for _, r := range itAll(t, s, team) {
		ids = append(ids, r.ID)
	}

	if !slices.Equal(ids, []uint64{old[1].ID, drift.ID, again.ID}) {
		t.Fatalf("the team has %v", ids)
	}

	// All of it added again: nothing to put back, and the undo is used up.
	_, undo, _ = s.RemoveAlertRules(itCtx, team, []uint64{again.ID}, at)
	itRules(t, s, user, team, 1)

	if back, ok, err := s.RestoreAlertRules(itCtx, team, undo, at, 2); !ok || err != nil || len(back) != 0 {
		t.Fatalf("nothing left to put back: %+v, %v, %v", back, ok, err)
	}
}

func TestITARemovedChannelComesBack(t *testing.T) {
	s, _ := itStore(t)
	user, team := itTeam(t, s, "a@example.test", "pro")
	_, other := itTeam(t, s, "b@example.test", "pro")

	secret := []byte{0, 1, 2, 0xff, 0xfe, '\'', '\\', 0}

	hook, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "webhook", Name: "Payments", Target: "hooks.example.test ••••abcd", SecretEnc: secret}, at)
	if err != nil {
		t.Fatal(err)
	}

	mail := itChannel(t, s, team, "email", "a@example.test")
	rule := itRules(t, s, user, team, 1)[0]

	if _, err := s.SetAlertRule(itCtx, team, rule.ID, 2, []uint64{hook}); err != nil {
		t.Fatal(err)
	}

	before, _ := s.AlertChannels(itCtx, team)

	if undo, err := s.RemoveAlertChannel(itCtx, other, hook, at); undo != 0 || err != nil {
		t.Fatalf("through another team = %d, %v", undo, err)
	}

	for _, id := range []uint64{hook, mail} {
		undo, err := s.RemoveAlertChannel(itCtx, team, id, at)
		if undo == 0 || err != nil {
			t.Fatalf("RemoveAlertChannel = %d, %v", undo, err)
		}

		if again, err := s.RemoveAlertChannel(itCtx, team, id, at); again != 0 || err != nil {
			t.Fatalf("a second time = %d, %v", again, err)
		}

		if left, _ := s.AlertChannels(itCtx, team); len(left) != 1 {
			t.Fatalf("left: %+v", left)
		}

		if r, ok, err := s.RemovedItem(itCtx, team, undo, at); !ok || err != nil || r.Channel == nil || r.Channel.ID != id || len(r.Rules) != 0 {
			t.Fatalf("RemovedItem = %+v, %v, %v", r, ok, err)
		}

		if ok, err := s.RestoreAlertChannel(itCtx, other, undo, at); ok || err != nil {
			t.Fatalf("another team put it back: %v, %v", ok, err)
		}

		if ok, err := s.RestoreAlertChannel(itCtx, team, undo, at.Add(time.Millisecond)); ok || err != nil {
			t.Fatalf("too late: %v, %v", ok, err)
		}

		if _, ok, err := s.RestoreAlertRules(itCtx, team, undo, at, -1); ok || err != nil {
			t.Fatalf("a channel put back as alerts: %v, %v", ok, err)
		}

		var (
			wg   sync.WaitGroup
			wins atomic.Int32
		)

		for range 8 {
			wg.Add(1)

			go func() {
				defer wg.Done()

				if ok, err := s.RestoreAlertChannel(itCtx, team, undo, at); err != nil {
					t.Error(err)
				} else if ok {
					wins.Add(1)
				}
			}()
		}

		wg.Wait()

		if wins.Load() != 1 {
			t.Fatalf("put back %d times", wins.Load())
		}
	}

	if after, _ := s.AlertChannels(itCtx, team); !reflect.DeepEqual(after, before) {
		t.Fatalf("before %+v\nafter  %+v", before, after)
	}

	on, err := s.EnabledChannels(itCtx, team)
	if err != nil || len(on) != 2 || on[0].ID != hook || !slices.Equal(on[0].SecretEnc, secret) || on[1].HasSecret {
		t.Fatalf("EnabledChannels = %+v, %v", on, err)
	}

	// The alert that chose it still does.
	if got := itAll(t, s, team)[0].Channels; !slices.Equal(got, []uint64{hook}) {
		t.Fatalf("the alert goes to %v", got)
	}
}

func TestITSentAlerts(t *testing.T) {
	s, db := itStore(t)
	user, team := itTeam(t, s, "a@example.test", "pro")
	_, other := itTeam(t, s, "b@example.test", "pro")

	hook := itChannel(t, s, team, "webhook", "hooks.example.test")
	mail := itChannel(t, s, team, "email", "a@example.test")
	rule := itRules(t, s, user, team, 4)[0]

	min := func(n int) time.Time { return at.Add(time.Duration(n) * time.Minute) }

	// As one was stored before the history was kept: no service, no heading.
	if _, err := db.Exec(`INSERT INTO alert_deliveries (team_id, rule_id, channel_id, incident_id, event, dedupe_key, status, created_at, sent_at)
		VALUES (?, ?, ?, 77, 'opened', 'old', 'sent', ?, ?)`, team, rule.ID, hook, T(at), T(at)); err != nil {
		t.Fatal(err)
	}

	var ids []uint64

	for i, d := range []struct {
		Delivery
		status, err string
	}{
		{Delivery{ServiceID: 5, IncidentID: 78, Subject: "OpenAI: major outage", Channel: "Payments", ChannelID: hook, RuleID: rule.ID}, DeliveryFailed, "endpoint answered 404"},
		{Delivery{ServiceID: 5, IncidentID: 78, ChannelID: mail}, DeliveryCapped, "used up"},
		{Delivery{ServiceID: 5, IncidentID: 78, ChannelID: mail}, DeliverySent, ""},
		{Delivery{Event: "test", ChannelID: hook}, DeliveryPending, ""},
	} {
		d.TeamID = team
		ids = append(ids, itSent(t, s, d.Delivery, d.status, d.err, min(i+1)))
	}

	itSent(t, s, Delivery{TeamID: other, ChannelID: hook, ServiceID: 5}, DeliveryFailed, "theirs", min(9))

	if err := s.SaveMessage(itCtx, team, ids[0], "text", at); err != nil {
		t.Fatal(err)
	}

	list := func(f SentFilter, before uint64, limit int) ([]SentAlert, bool) {
		t.Helper()

		out, more, err := s.SentAlerts(itCtx, team, f, before, limit)
		if err != nil {
			t.Fatal(err)
		}

		return out, more
	}

	all, more := list(SentFilter{}, 0, 25)
	if len(all) != 5 || more {
		t.Fatalf("%d, more %v", len(all), more)
	}

	want := SentAlert{ID: ids[0], ChannelID: hook, IncidentID: 78, ServiceID: 5, Event: "opened", Subject: "OpenAI: major outage",
		Channel: "Payments", Kind: "webhook", Target: "hooks.example.test", Status: DeliveryFailed, Error: "endpoint answered 404", CreatedAt: min(1), CanRetry: true}
	if all[3] != want {
		t.Errorf("the failed one = %+v\nwant %+v", all[3], want)
	}

	// Its service comes through the alert, while the team still has that.
	if o := all[4]; o.ServiceID != 4 || o.Subject != "" || o.Channel != "" || o.IncidentID != 77 || !o.SentAt.Equal(at) || o.CanRetry {
		t.Errorf("the old one = %+v", o)
	}

	if all[0].Event != "test" || all[0].ServiceID != 0 || all[2].CanRetry {
		t.Errorf("list = %+v", all)
	}

	// Two at a time, newest first.
	var seen []uint64

	for before, pages := uint64(0), 0; ; pages++ {
		page, more := list(SentFilter{}, before, 2)
		for _, a := range page {
			seen = append(seen, a.ID)
		}

		if want := pages < 2; more != want {
			t.Fatalf("page %d: more = %v", pages, more)
		}

		if !more {
			break
		}

		before = page[len(page)-1].ID
	}

	if len(seen) != 5 || !slices.IsSortedFunc(seen, func(a, b uint64) int { return int(int64(b) - int64(a)) }) {
		t.Errorf("paged through %v", seen)
	}

	if got, more := list(SentFilter{}, 0, 5); len(got) != 5 || more {
		t.Errorf("exactly a page: %d, %v", len(got), more)
	}

	if got, _ := list(SentFilter{Failed: true}, 0, 25); len(got) != 2 || got[0].ID != ids[1] || got[1].ID != ids[0] {
		t.Errorf("failed = %+v", got)
	}

	if got, _ := list(SentFilter{Channel: mail}, 0, 25); len(got) != 2 {
		t.Errorf("one channel's = %+v", got)
	}

	if got, _ := list(SentFilter{Failed: true, Channel: mail}, 0, 25); len(got) != 1 || got[0].ID != ids[1] {
		t.Errorf("one channel's failed = %+v", got)
	}

	// With the channel and the alert removed it is still told of, as it was
	// called, and cannot be sent again.
	if _, err := s.RenameAlertChannel(itCtx, team, hook, "Renamed"); err != nil {
		t.Fatal(err)
	}

	if got, _ := list(SentFilter{Failed: true}, 0, 25); got[1].Name != "Renamed" || got[1].Channel != "Payments" {
		t.Errorf("renamed = %+v", got[1])
	}

	if _, err := s.RemoveAlertChannel(itCtx, team, hook, at); err != nil {
		t.Fatal(err)
	}

	if _, _, err := s.RemoveAlertRules(itCtx, team, []uint64{rule.ID}, at); err != nil {
		t.Fatal(err)
	}

	got, _ := list(SentFilter{Channel: hook}, 0, 25)
	if len(got) != 3 || got[1].Kind != "" || got[1].Channel != "Payments" || got[1].CanRetry || got[2].ServiceID != 0 {
		t.Errorf("removed = %+v", got)
	}
}

func TestITAFailedAlertIsTakenOnce(t *testing.T) {
	s, db := itStore(t)
	_, team := itTeam(t, s, "a@example.test", "pro")
	_, other := itTeam(t, s, "b@example.test", "pro")
	mail := itChannel(t, s, team, "email", "a@example.test")

	at2 := at.Add(time.Minute)
	key := strings.Repeat("f", 64)
	failed := itSent(t, s, Delivery{TeamID: team, ChannelID: mail, DedupeKey: key}, DeliveryFailed, "server is down", at)
	// The latest alert of an incident to a channel, whatever became of it.
	itSent(t, s, Delivery{TeamID: team, ChannelID: mail, IncidentID: 44, Event: "updated", Subject: "X: now degraded", DedupeKey: strings.Repeat("1", 64)}, DeliverySent, "", at)
	itSent(t, s, Delivery{TeamID: team, ChannelID: mail, IncidentID: 44, Event: "updated", Subject: "X: now a major outage", DedupeKey: strings.Repeat("2", 64)}, DeliveryCapped, CappedKept, at2)

	if got, err := s.LastSaid(itCtx, team, mail, 44, 0, at); got != "X: now a major outage" || err != nil {
		t.Errorf("LastSaid = %q, %v", got, err)
	}

	if got, err := s.LastSaid(itCtx, other, mail, 44, 0, at); got != "" || err != nil {
		t.Errorf("another team's LastSaid = %q, %v", got, err)
	}

	// Before a delivery, and passing over one left pending.
	major := itSent(t, s, Delivery{TeamID: team, ChannelID: mail, IncidentID: 45, Event: "updated", Subject: "X: now degraded", DedupeKey: strings.Repeat("3", 64)}, DeliverySent, "", at)
	pending := itSent(t, s, Delivery{TeamID: team, ChannelID: mail, IncidentID: 45, Event: "updated", Subject: "X: now a major outage", DedupeKey: strings.Repeat("4", 64)}, DeliveryPending, "", at)

	for _, c := range []struct {
		before    uint64
		abandoned time.Time
		want      string
	}{{0, at, "X: now a major outage"}, {0, at2, "X: now degraded"}, {pending, at, "X: now degraded"}, {major, at, ""}} {
		if got, err := s.LastSaid(itCtx, team, mail, 45, c.before, c.abandoned); got != c.want || err != nil {
			t.Errorf("LastSaid before %d, abandoned %v = %q, %v; want %q", c.before, c.abandoned, got, err, c.want)
		}
	}

	capped := itSent(t, s, Delivery{TeamID: team, ChannelID: mail}, DeliveryCapped, "used up", at2)
	sent := itSent(t, s, Delivery{TeamID: team, ChannelID: mail}, DeliverySent, "", at.Add(2*time.Minute))
	textless := itSent(t, s, Delivery{TeamID: team, ChannelID: mail}, DeliveryFailed, "x", at.Add(3*time.Minute))

	body := `{"Subject":"` + strings.Repeat("é🚨", 40000) + `"}` // more than TEXT holds

	for _, id := range []uint64{failed, capped, sent} {
		if err := s.SaveMessage(itCtx, team, id, body, at); err != nil {
			t.Fatal(err)
		}
	}

	// The first text stays, and so does its age.
	if err := s.SaveMessage(itCtx, team, failed, "second", at2); err != nil {
		t.Fatal(err)
	}

	for what, args := range map[string][2]uint64{"another team's": {other, failed}, "one that arrived": {team, sent}, "one without its text": {team, textless}} {
		if _, ok, err := s.TakeFailed(itCtx, args[0], args[1]); ok || err != nil {
			t.Errorf("%s: %v, %v", what, ok, err)
		}
	}

	var (
		wg   sync.WaitGroup
		wins atomic.Int32
	)

	for range 10 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			f, ok, err := s.TakeFailed(itCtx, team, failed)
			if err != nil {
				t.Error(err)
			}

			if !ok {
				return
			}

			wins.Add(1)

			if f != (Failed{ChannelID: mail, Plan: "pro", Body: body, Status: DeliveryFailed, Error: "server is down", Key: key, Event: "opened", CreatedAt: at}) {
				t.Errorf("taken as %.300v", f)
			}
		}()
	}

	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("taken %d times", wins.Load())
	}

	if st := itText(t, db, `SELECT status FROM alert_deliveries WHERE id = ?`, failed); st != DeliveryPending {
		t.Fatalf("status = %s", st)
	}

	// Put in the daily email it is no failure any more.
	if err := s.HoldForDigest(itCtx, failed, "line"); err != nil {
		t.Fatal(err)
	}

	if got := itText(t, db, `SELECT CONCAT_WS('|', status, line, error) FROM alert_deliveries WHERE id = ?`, failed); got != "digest|line|" {
		t.Fatalf("held as %s", got)
	}

	if f, ok, err := s.TakeFailed(itCtx, team, capped); !ok || err != nil || f.Status != DeliveryCapped {
		t.Fatalf("a capped one = %v, %v, %v", f.Status, ok, err)
	}

	if err := s.DropMessage(itCtx, failed); err != nil || itCount(t, db, `SELECT COUNT(*) FROM alert_messages`) != 2 {
		t.Fatalf("DropMessage: %v", err)
	}
}

func TestITSweepAlerts(t *testing.T) {
	s, db := itStore(t)
	user, team := itTeam(t, s, "a@example.test", "pro")

	rules := itRules(t, s, user, team, 1, 2)

	for i, when := range []time.Time{at, at.Add(time.Minute)} {
		if _, _, err := s.RemoveAlertRules(itCtx, team, []uint64{rules[i].ID}, when); err != nil {
			t.Fatal(err)
		}

		if err := s.SaveMessage(itCtx, team, uint64(i+1), "text", when); err != nil {
			t.Fatal(err)
		}
	}

	left := func(removed, texts int) {
		t.Helper()

		if r, m := itCount(t, db, `SELECT COUNT(*) FROM removed_items`), itCount(t, db, `SELECT COUNT(*) FROM alert_messages`); r != removed || m != texts {
			t.Errorf("%d removals and %d texts, want %d and %d", r, m, removed, texts)
		}
	}

	for _, step := range []struct {
		undo, retry    time.Time
		removed, texts int
	}{
		{at, at, 2, 2}, // exactly as old as allowed
		{at.Add(time.Second), at, 1, 2},
		{at, at.Add(time.Second), 1, 1},
		{at.Add(time.Hour), at.Add(time.Hour), 0, 0},
	} {
		if err := s.SweepAlerts(itCtx, step.undo, step.retry); err != nil {
			t.Fatal(err)
		}

		left(step.removed, step.texts)
	}
}

// Moving to another alert address keeps an alert that was sent only to the
// old one coming to the person, and takes nobody else's away.
func TestITI62ChosenChannelsFollowTheAddress(t *testing.T) {
	s, db := itStore(t)
	p := itTwo(t, s)

	move := func(user uint64, to string) {
		t.Helper()

		if err := s.CreateAlertEmailLink(itCtx, fmt.Sprint(user, to), user, to, at, at.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}

		if _, ok, err := s.ConfirmAlertEmail(itCtx, fmt.Sprint(user, to), at); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}

	hook := itChannel(t, s, p.adas, "webhook", "hooks.example.test")
	his := itChannel(t, s, p.adas, "email", "bob@example.test")
	old, have := itChannel(t, s, p.bobs, "email", "bob@example.test"), itChannel(t, s, p.bobs, "email", "bob@other.test")

	hers := itRules(t, s, p.ada, p.adas, 1, 2)
	mine := itRules(t, s, p.bob, p.bobs, 1, 2, 3)

	for _, c := range []struct {
		team, rule uint64
		to         []uint64
	}{
		{p.adas, hers[0].ID, []uint64{his}}, {p.bobs, mine[0].ID, []uint64{old}}, {p.bobs, mine[1].ID, []uint64{old, have}},
	} {
		if _, err := s.SetAlertRule(itCtx, c.team, c.rule, 2, c.to); err != nil {
			t.Fatal(err)
		}
	}

	// A channel removed a moment ago does not come back with the old address.
	undo, err := s.RemoveAlertChannel(itCtx, p.adas, itChannel(t, s, p.adas, "email", "x@example.test"), at)
	if err != nil {
		t.Fatal(err)
	}

	move(p.bob, "bob@other.test")

	if _, ok, _ := s.RemovedItem(itCtx, p.adas, undo, at); ok {
		t.Error("a removal from before the move can be taken back")
	}

	goes := func(team uint64, i int, want ...uint64) {
		t.Helper()

		on, _ := s.EnabledChannels(itCtx, team)

		var got []uint64

		for _, c := range on {
			if slices.Contains(itAll(t, s, team)[i].Channels, c.ID) {
				got = append(got, c.ID)
			}
		}

		if !slices.Equal(got, want) {
			t.Errorf("team %d, alert %d goes to %v, want %v", team, i, got, want)
		}
	}

	goes(p.adas, 0, his) // the same channel, at the new address
	goes(p.bobs, 0, have)
	goes(p.bobs, 1, have)

	if itAll(t, s, p.adas)[1].Channels != nil || itAll(t, s, p.bobs)[2].Channels != nil {
		t.Error("an alert to every channel was narrowed")
	}

	// Shared: the old channel stays for the other, and the alert goes to
	// both.
	if _, err := s.SetAlertRule(itCtx, p.adas, hers[0].ID, 2, []uint64{his, hook}); err != nil {
		t.Fatal(err)
	}

	move(p.ada, "bob@other.test")
	move(p.bob, "bob@third.test")

	var third uint64
	if err := db.QueryRow(`SELECT id FROM alert_channels WHERE team_id = ? AND target = 'bob@third.test'`, p.adas).Scan(&third); err != nil {
		t.Fatal(err)
	}

	goes(p.adas, 0, hook, his, third)
}

// Leaving a team forgets its recent removals, so that a channel to the
// person who left does not come back.
func TestITI64LeavingForgetsRemovedChannels(t *testing.T) {
	s, _ := itStore(t)
	p := itTwo(t, s)

	undo, err := s.RemoveAlertChannel(itCtx, p.adas, itChannel(t, s, p.adas, "email", "bob@example.test"), at)
	if err != nil {
		t.Fatal(err)
	}

	elsewhere, err := s.RemoveAlertChannel(itCtx, p.bobs, itChannel(t, s, p.bobs, "email", "bob@example.test"), at)
	if err != nil {
		t.Fatal(err)
	}

	if ok, err := s.RemoveMember(itCtx, p.adas, p.bob); !ok || err != nil {
		t.Fatal(ok, err)
	}

	if ok, err := s.RestoreAlertChannel(itCtx, p.adas, undo, at); ok || err != nil || len(itTargets(t, s, p.adas)) != 0 {
		t.Fatalf("it came back: %v, %v", ok, err)
	}

	if ok, err := s.RestoreAlertChannel(itCtx, p.bobs, elsewhere, at); !ok || err != nil {
		t.Fatalf("his own team's: %v, %v", ok, err)
	}
}

// I166: what was claimed and not sent is found, taken again by one only, and
// gives its key up once the channel has heard other news since.
func TestITI166WhatWasNotSent(t *testing.T) {
	s, _ := itStore(t)

	const team, a, b = 7, 11, 12

	at := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	later := at.Add(2 * time.Minute)
	key := func(c string) string { return strings.Repeat(c, 64) }
	row := func(channel uint64, k, event, subject, status string) uint64 {
		t.Helper()

		return itSent(t, s, Delivery{TeamID: team, RuleID: 3, ChannelID: channel, IncidentID: 90, Event: event, Subject: subject, DedupeKey: key(k)}, status, "", at)
	}

	row(a, "a", "opened", "X: Partial outage", DeliverySent)
	old := row(a, "b", "updated", "X: now a major outage", DeliveryPending)
	row(b, "c", "opened", "X: Partial outage", DeliveryPending)
	sent := row(b, "d", "updated", "X: now degraded", DeliverySent)

	said, err := s.LastSaidAll(itCtx, 90, []TeamChannel{{team, a}, {team, b}, {team, 99}}, later)
	if err != nil || len(said) != 2 || said[a] != "X: Partial outage" || said[b] != "X: now degraded" {
		t.Errorf("LastSaidAll = %v, %v", said, err)
	}

	unsent, err := s.Unsent(itCtx, at, later)
	if err != nil || len(unsent) != 1 || unsent[0].ID != old || unsent[0].Key != key("b") || unsent[0].RuleID != 3 {
		t.Fatalf("Unsent = %+v, %v", unsent, err)
	}

	for _, want := range []bool{true, false} {
		got, err := s.Retake(itCtx, old, key("b"), key("e"), "updated", "X: now degraded", later, later)
		if err != nil || got != want {
			t.Errorf("Retake = %v, %v; want %v", got, err, want)
		}
	}

	if id, got, err := s.RetakeDelivery(itCtx, key("e"), later, later); got || err != nil {
		t.Errorf("RetakeDelivery of a fresh claim = %d, %v, %v", id, got, err)
	}

	if id, got, err := s.RetakeDelivery(itCtx, key("e"), later.Add(time.Minute), later.Add(time.Minute)); !got || id != old || err != nil {
		t.Errorf("RetakeDelivery = %d, %v, %v; want %d", id, got, err, old)
	}

	// The latest of its channel keeps its key; an earlier one gives it up.
	if got, err := s.FreeSuperseded(itCtx, key("d"), later); got || err != nil {
		t.Errorf("the latest: %v, %v", got, err)
	}

	if got, err := s.FreeSuperseded(itCtx, key("c"), later); !got || err != nil {
		t.Errorf("an earlier one: %v, %v", got, err)
	}

	if _, fresh, err := s.InsertDelivery(itCtx, Delivery{TeamID: team, RuleID: 3, ChannelID: b, IncidentID: 90, Event: "updated", DedupeKey: key("c")}, later); !fresh || err != nil {
		t.Errorf("the key is not free: %v, %v (row %d)", fresh, err, sent)
	}
}
