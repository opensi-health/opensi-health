//go:build integration

package store

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

func svc(team uint64, name string) Service {
	return Service{TeamID: team, Name: name, Address: "https://" + name + ".example.com/x", EveryS: 300, FailAfter: 3}
}

func TestServicesOnRealMySQL(t *testing.T) {
	t.Parallel()

	s, db := itStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	_, a := itTeam(t, s, "a@example.com", "pro")
	_, b := itTeam(t, s, "b@example.com", "free")

	chA, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: a, Kind: "email", Target: "a@example.com"}, now)
	if err != nil {
		t.Fatal(err)
	}

	chB, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: b, Kind: "email", Target: "b@example.com"}, now)
	if err != nil {
		t.Fatal(err)
	}

	// A check of a model call, older than the services.
	if _, err := s.CreatePrivateTarget(itCtx, PrivateTarget{TeamID: a, Name: "call", Kind: "llm.openai", Model: "m", CredentialsEnc: []byte{}, EveryS: 60}, now); err != nil {
		t.Fatal(err)
	}

	in := svc(a, "one")
	in.ExpectStatus, in.ExpectText, in.FailAfter = 200, "Ünïcode ready", 5
	in.Channels = []uint64{chA, chB} // another team's channel is not taken

	one, err := s.CreateService(itCtx, in, 20, true, now)
	if err != nil || one == 0 {
		t.Fatal(one, err)
	}

	two, err := s.CreateService(itCtx, svc(a, "two"), 20, true, now)
	if err != nil {
		t.Fatal(err)
	}

	other, err := s.CreateService(itCtx, svc(b, "other"), 3, false, now)
	if err != nil {
		t.Fatal(err)
	}

	list, err := s.Services(itCtx, a)
	if err != nil || len(list) != 2 {
		t.Fatalf("%d services, %v", len(list), err)
	}

	got := list[0]
	if got.ID != one || got.Address != in.Address || got.ExpectStatus != 200 || got.ExpectText != in.ExpectText || got.FailAfter != 5 ||
		!slices.Equal(got.Channels, []uint64{chA}) || !got.CreatedAt.Equal(now) || got.Live.State != 0 {
		t.Errorf("stored %+v", got)
	}

	w, err := s.WatchedServices(itCtx)
	if err != nil || len(w) != 3 {
		t.Fatalf("%d watched, %v", len(w), err)
	}

	if w[0].Plan != "pro" || w[0].Position != 2 || w[0].ServicePosition != 1 || w[1].Position != 3 || w[1].ServicePosition != 2 || w[2].Plan != "free" || w[2].Position != 1 {
		t.Errorf("positions %+v", w)
	}

	// What the checks saw, written twice; a service that is gone is skipped.
	live := ServiceLive{State: 2, Since: now, Fails: 1, FirstFail: now, FirstOK: now, ToldSince: now, LastAt: now, Reason: "too_slow", Code: 500, MS: 12, Hours: "1:2:3:4"}
	for range 2 {
		if err := s.SaveServiceLive(itCtx, map[uint64]ServiceLive{one: live, two: {State: 1}, 9999: live}); err != nil {
			t.Fatal(err)
		}
	}

	list, _ = s.Services(itCtx, a)
	if list[0].Live != live || list[1].Live.State != 1 {
		t.Errorf("live %+v", list[0].Live)
	}

	day := now.Truncate(24 * time.Hour)
	for n := range 2 {
		if err := s.SaveServiceDays(itCtx, []ServiceDay{{ServiceID: one, Day: day, Checks: 10 + n, Answered: 9 + n, MedianMS: 80}, {ServiceID: 9999, Day: day}}); err != nil {
			t.Fatal(err)
		}
	}

	days, err := s.ServiceDays(itCtx, a, one, day)
	if err != nil || len(days) != 1 || days[0].Checks != 11 || days[0].Answered != 10 || !days[0].Day.Equal(day) {
		t.Errorf("days %+v, %v", days, err)
	}

	if on, err := s.ServiceDaysOn(itCtx, now); err != nil || len(on) != 1 {
		t.Errorf("days on %v: %+v, %v", now, on, err)
	}

	if days, _ := s.ServiceDays(itCtx, b, one, day); len(days) != 0 {
		t.Error("another team reads the days")
	}

	// Failures: opened once, closed, cut.
	for range 2 {
		if err := s.OpenServiceOutage(itCtx, ServiceOutage{ServiceID: one, StartedAt: now, Reason: "too_slow", Code: 0}); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.CutServiceOutages(itCtx, b, []uint64{one}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	out, err := s.ServiceOutages(itCtx, a, one, now.Add(-time.Hour), 10)
	if err != nil || len(out) != 1 || !out[0].EndedAt.IsZero() {
		t.Fatalf("failures %+v, %v (another team's cut must not reach them)", out, err)
	}

	if err := s.CloseServiceOutage(itCtx, one, now.Add(time.Minute), false); err != nil {
		t.Fatal(err)
	}

	out, _ = s.ServiceOutages(itCtx, a, one, now.Add(-time.Hour), 10)
	if !out[0].EndedAt.Equal(now.Add(time.Minute)) || out[0].Cut {
		t.Errorf("closed %+v", out[0])
	}

	if out, _ := s.ServiceOutages(itCtx, b, one, now.Add(-time.Hour), 10); len(out) != 0 {
		t.Error("another team reads the failures")
	}

	// A pause ends an open failure as the end of our watching.
	if err := s.OpenServiceOutage(itCtx, ServiceOutage{ServiceID: two, StartedAt: now, Reason: "no_name"}); err != nil {
		t.Fatal(err)
	}

	if err := s.PauseServices(itCtx, a, []uint64{two, other}, "team", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if out, _ := s.ServiceOutages(itCtx, a, two, now, 10); len(out) != 1 || !out[0].Cut {
		t.Errorf("paused %+v", out)
	}

	if itCount(t, db, `SELECT COUNT(*) FROM private_targets WHERE paused_at IS NOT NULL`) != 1 {
		t.Error("the pause reached another team, or nothing")
	}

	if err := s.ResumeServices(itCtx, a, []uint64{two}); err != nil {
		t.Fatal(err)
	}

	// Edit, and channels of several.
	in.ID, in.Name, in.Channels = one, "renamed", nil
	if ok, err := s.UpdateService(itCtx, in); !ok || err != nil {
		t.Fatal(ok, err)
	}

	in.TeamID = b
	if ok, err := s.UpdateService(itCtx, in); ok || err != nil {
		t.Errorf("another team's edit: %v, %v", ok, err)
	}

	if err := s.SetServiceChannels(itCtx, a, []uint64{one, two, other}, []uint64{chA}); err != nil {
		t.Fatal(err)
	}

	if itCount(t, db, `SELECT COUNT(*) FROM private_channels`) != 2 {
		t.Error("the picks reached another team's service")
	}

	if p, err := s.ServicePicks(itCtx, two); err != nil || !slices.Equal(p, []uint64{chA}) {
		t.Errorf("picks %v, %v", p, err)
	}

	// A channel that goes takes its picks along.
	if _, err := s.DeleteAlertChannel(itCtx, a, chA); err != nil {
		t.Fatal(err)
	}

	if itCount(t, db, `SELECT COUNT(*) FROM private_channels`) != 0 {
		t.Error("a pick of a removed channel stays")
	}

	// Old days and ended failures go; everything goes with the service.
	if err := s.PruneServices(itCtx, now.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}

	if n := itCount(t, db, `SELECT COUNT(*) FROM private_outages`); n != 2 {
		t.Errorf("%d failures left, want the 2 that ended after", n)
	}

	// What waits for the digest about a service goes too, and only that.
	mail, err := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: a, Kind: "email", Target: "a@example.com", Enabled: true}, now)
	if err != nil {
		t.Fatal(err)
	}

	for i, event := range []string{"service.failing", "incident.opened"} {
		id, _, err := s.InsertDelivery(itCtx, Delivery{TeamID: a, ChannelID: mail, IncidentID: one, Event: event, DedupeKey: fmt.Sprint("d", i)}, now)
		if err != nil {
			t.Fatal(err)
		}

		if err := s.HoldForDigest(itCtx, id, event); err != nil {
			t.Fatal(err)
		}
	}

	if due, err := s.DigestDue(itCtx, now.Add(time.Hour)); err != nil || len(due) != 2 || due[0].Plan != "pro" {
		t.Fatalf("due before %+v, %v", due, err)
	}

	defer func() {
		if due, err := s.DigestDue(itCtx, now.Add(time.Hour)); err != nil || len(due) != 1 || due[0].Line != "incident.opened" {
			t.Errorf("due after %+v, %v", due, err)
		}

		if n := itCount(t, db, `SELECT COUNT(*) FROM alert_deliveries WHERE line LIKE '%service%'`); n != 0 {
			t.Errorf("%d deliveries keep a removed service's line", n)
		}
	}()

	if n, err := s.DeleteServices(itCtx, a, []uint64{one, two, other}); n != 2 || err != nil {
		t.Errorf("removed %d, %v", n, err)
	}

	for _, table := range []string{"private_live", "private_days", "private_outages"} {
		if n := itCount(t, db, `SELECT COUNT(*) FROM `+table); n != 0 {
			t.Errorf("%s keeps %d rows", table, n)
		}
	}

	if itCount(t, db, `SELECT COUNT(*) FROM private_targets WHERE kind = 'llm.openai'`) != 1 {
		t.Error("removing services removed a check of a model call")
	}
}

func TestTwoAddsAtOnceCannotPassTheLimit(t *testing.T) {
	t.Parallel()

	s, db := itStore(t)
	_, team := itTeam(t, s, "a@example.com", "free")

	var wg sync.WaitGroup

	for i := range 12 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if _, err := s.CreateService(itCtx, svc(team, fmt.Sprint("s", i)), 3, false, time.Now()); err != nil {
				t.Error(err)
			}
		}()
	}

	wg.Wait()

	if n := itCount(t, db, `SELECT COUNT(*) FROM private_targets`); n != 3 {
		t.Errorf("%d services on a limit of 3", n)
	}
}

func TestTeamDomainsAndOptOuts(t *testing.T) {
	t.Parallel()

	s, db := itStore(t)
	_, team := itTeam(t, s, "a@example.com", "pro")
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	for i := range 2 {
		if err := s.SaveTeamDomain(itCtx, TeamDomain{TeamID: team, Domain: "example.com", ProvedAt: now.Add(time.Duration(i) * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}

	d, err := s.TeamDomains(itCtx)
	if err != nil || len(d) != 1 || !d[0].ProvedAt.Equal(now.Add(time.Hour)) {
		t.Errorf("%+v, %v", d, err)
	}

	if err := s.DropTeamDomain(itCtx, team, "example.com"); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`INSERT INTO site_optouts (host, how, created_at) VALUES ('example.ai', 'owner', NOW())`); err != nil {
		t.Fatal(err)
	}

	if o, err := s.SiteOptOuts(itCtx); err != nil || !slices.Equal(o, []string{"example.ai"}) {
		t.Errorf("%v, %v", o, err)
	}
}

func TestOwnEmailsAreCountedByTeamAndForAll(t *testing.T) {
	t.Parallel()

	s, _ := itStore(t)
	_, team := itTeam(t, s, "a@example.com", "pro")
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	mail, _ := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "email", Target: "a@example.com"}, now)
	hook, _ := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: team, Kind: "webhook", Target: "x"}, now)

	for i, d := range []Delivery{
		{ChannelID: mail, IncidentID: 1, Event: "service.failing"},
		{ChannelID: mail, IncidentID: 1, Event: "service.recovered"},
		{ChannelID: mail, IncidentID: 2, Event: "service.failing"},
		{ChannelID: hook, IncidentID: 1, Event: "service.failing"},
		{ChannelID: mail, IncidentID: 1, Event: "opened"},
	} {
		d.TeamID, d.DedupeKey = team, fmt.Sprintf("%064d", i)

		id, _, err := s.InsertDelivery(itCtx, d, now)
		if err != nil {
			t.Fatal(err)
		}

		if err := s.FinishDelivery(itCtx, id, DeliverySent, "", now); err != nil {
			t.Fatal(err)
		}
	}

	_, eve := itTeam(t, s, "eve@example.com", "free")
	hers, _ := s.CreateAlertChannel(itCtx, AlertChannel{TeamID: eve, Kind: "email", Target: "eve@example.com"}, now)

	id, _, _ := s.InsertDelivery(itCtx, Delivery{TeamID: eve, ChannelID: hers, IncidentID: 9, Event: "service.failing", DedupeKey: fmt.Sprintf("%064d", 99)}, now)
	if err := s.FinishDelivery(itCtx, id, DeliverySent, "", now); err != nil {
		t.Fatal(err)
	}

	mine, all, err := s.OwnEmailsSince(itCtx, team, now.Add(-time.Hour), "service.failing", "service.recovered")
	if err != nil || mine != 3 || all != 4 {
		t.Errorf("%d for the team and %d for all, %v", mine, all, err)
	}
}
