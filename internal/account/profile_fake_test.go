package account

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// fakeProfiles is what fakeRepo keeps for ProfileRepo. It mirrors the
// statements of store/profile_repo.go, which the integration tests check.
type fakeProfiles struct {
	zones   map[uint64]string
	alertTo map[uint64]string
	alertAt map[uint64]time.Time
	links   map[string]*fakeAlertLink
}

type fakeAlertLink struct {
	user    uint64
	email   string
	expires time.Time
	used    bool
}

func (f *fakeRepo) Profile(_ context.Context, userID uint64, now time.Time) (store.Profile, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	u, ok := f.users[userID]
	if !ok {
		return store.Profile{}, false, nil
	}

	p := store.Profile{UserID: userID, Email: u.Email, TimeZone: f.profile.zones[userID], AlertEmail: f.profile.alertTo[userID],
		AlertEmailAt: f.profile.alertAt[userID]}

	for _, l := range f.profile.links {
		if l.user == userID && !l.used && l.expires.After(now) {
			p.Pending, p.PendingUntil = l.email, l.expires
		}
	}

	return p, true, nil
}

func (f *fakeRepo) SetTimeZone(_ context.Context, userID uint64, zone string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.profile.zones == nil {
		f.profile.zones = map[uint64]string{}
	}

	f.profile.zones[userID] = zone

	return nil
}

func (f *fakeRepo) CreateAlertEmailLink(ctx context.Context, hash string, userID uint64, email string, _, expires time.Time) error {
	_ = f.CancelAlertEmailLink(ctx, userID)

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.profile.links == nil {
		f.profile.links = map[string]*fakeAlertLink{}
	}

	f.profile.links[hash] = &fakeAlertLink{user: userID, email: email, expires: expires}

	return nil
}

func (f *fakeRepo) CancelAlertEmailLink(_ context.Context, userID uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	maps.DeleteFunc(f.profile.links, func(_ string, l *fakeAlertLink) bool { return l.user == userID })

	return nil
}

func (f *fakeRepo) AlertEmailLink(_ context.Context, hash string, now time.Time) (store.AlertEmailLink, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	l, ok := f.profile.links[hash]
	if !ok || l.used || !l.expires.After(now) {
		return store.AlertEmailLink{}, false, nil
	}

	return store.AlertEmailLink{Email: l.email, Account: f.users[l.user].Email}, true, nil
}

func (f *fakeRepo) ConfirmAlertEmail(_ context.Context, hash string, now time.Time) (store.AlertEmailChange, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	l, ok := f.profile.links[hash]
	if !ok || l.used || !l.expires.After(now) {
		return store.AlertEmailChange{}, false, nil
	}

	l.used = true

	c := f.setAlertEmail(l.user, l.email)

	if f.profile.alertAt == nil {
		f.profile.alertAt = map[uint64]time.Time{}
	}

	f.profile.alertAt[l.user] = now

	return c, true, nil
}

func (f *fakeRepo) ResetAlertEmail(ctx context.Context, userID uint64, _ time.Time) (store.AlertEmailChange, error) {
	_ = f.CancelAlertEmailLink(ctx, userID)

	f.mu.Lock()
	defer f.mu.Unlock()

	return f.setAlertEmail(userID, ""), nil
}

// setAlertEmail mirrors store.setAlertEmail. The caller holds the lock.
func (f *fakeRepo) setAlertEmail(userID uint64, to string) store.AlertEmailChange {
	signin := f.users[userID].Email
	c := store.AlertEmailChange{UserID: userID, From: f.addressOf(userID), To: to, SignIn: signin}

	if f.profile.alertTo == nil {
		f.profile.alertTo = map[uint64]string{}
	}

	if to == "" || to == signin {
		c.To = signin
		delete(f.profile.alertTo, userID)
	} else {
		f.profile.alertTo[userID] = to
	}

	if c.From == c.To || f.alerts == nil {
		return c
	}

	for _, m := range f.members {
		if m.user != userID {
			continue
		}

		has := func(to string) bool {
			return slices.ContainsFunc(f.alerts.channels, func(ch store.AlertChannel) bool {
				return ch.TeamID == m.team && ch.Kind == ChannelEmail && ch.Target == to
			})
		}

		if !has(c.From) {
			continue
		}

		c.Teams = append(c.Teams, m.team)

		if f.othersUse(m.team, userID, c.From) {
			if !has(c.To) {
				f.alerts.next++
				f.alerts.channels = append(f.alerts.channels, store.AlertChannel{ID: f.alerts.next, TeamID: m.team, Kind: ChannelEmail, Target: c.To})
			}

			continue
		}

		if has(c.To) {
			f.dropChannels(m.team, c.From)

			continue
		}

		for i := range f.alerts.channels {
			if ch := &f.alerts.channels[i]; ch.TeamID == m.team && ch.Kind == ChannelEmail && ch.Target == c.From {
				ch.Target = c.To
			}
		}
	}

	return c
}

func (f *fakeRepo) addressOf(userID uint64) string {
	if a := f.profile.alertTo[userID]; a != "" {
		return a
	}

	return f.users[userID].Email
}

// othersUse mirrors store.othersUse.
func (f *fakeRepo) othersUse(team, userID uint64, target string) bool {
	return slices.ContainsFunc(f.members, func(m fakeMember) bool {
		return m.team == team && m.user != userID && (f.users[m.user].Email == target || f.profile.alertTo[m.user] == target)
	})
}

func (f *fakeRepo) dropChannels(team uint64, target string) {
	f.alerts.channels = slices.DeleteFunc(f.alerts.channels, func(c store.AlertChannel) bool {
		return c.TeamID == team && c.Kind == ChannelEmail && c.Target == target
	})
}

// dropEmailChannels mirrors store.dropEmailChannels.
func (f *fakeRepo) dropEmailChannels(team, userID uint64) {
	if f.alerts == nil {
		return
	}

	for _, a := range []string{f.users[userID].Email, f.profile.alertTo[userID]} {
		if a != "" && !f.othersUse(team, userID, a) {
			f.dropChannels(team, a)
		}
	}
}

func (f *fakeRepo) Holdings(_ context.Context, userID uint64) (store.Holdings, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	h, ok := f.holdings(userID)

	return h, ok, nil
}

func (f *fakeRepo) holdings(userID uint64) (store.Holdings, bool) {
	u, ok := f.users[userID]
	if !ok {
		return store.Holdings{}, false
	}

	h := store.Holdings{Email: u.Email, AlertEmail: f.profile.alertTo[userID]}

	for _, m := range f.members {
		if m.user != userID {
			continue
		}

		if m.role != store.RoleOwner {
			h.Member = append(h.Member, f.teams[m.team].Name)

			continue
		}

		t := store.OwnedTeam{ID: m.team, Name: f.teams[m.team].Name}
		t.Sub, t.HasSub = f.subs[m.team]

		for _, o := range f.members {
			if o.team == m.team && o.user != userID {
				t.Others++
			}
		}

		if f.alerts != nil {
			for _, r := range f.alerts.rules {
				if r.TeamID == m.team {
					t.Alerts++
				}
			}

			for _, c := range f.alerts.channels {
				if c.TeamID == m.team {
					t.Channels++
				}
			}
		}

		for _, k := range f.keys {
			if k.team == m.team && k.RevokedAt.IsZero() {
				t.Keys++
			}
		}

		for _, p := range f.targets {
			if p.TeamID == m.team {
				t.Checks++
			}
		}

		h.Owned = append(h.Owned, t)
	}

	return h, true
}

func (f *fakeRepo) DeleteAccount(_ context.Context, userID uint64, may func(store.Holdings) error) (store.Holdings, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	h, ok := f.holdings(userID)
	if !ok {
		return h, false, nil
	}

	if err := may(h); err != nil {
		return h, false, err
	}

	for _, m := range slices.Clone(f.members) {
		if m.user == userID && m.role != store.RoleOwner {
			f.dropEmailChannels(m.team, userID)
		}
	}

	for _, t := range h.Owned {
		delete(f.teams, t.ID)
		delete(f.subs, t.ID)

		if f.alerts != nil {
			f.alerts.rules = slices.DeleteFunc(f.alerts.rules, func(r store.AlertRule) bool { return r.TeamID == t.ID })
			f.alerts.channels = slices.DeleteFunc(f.alerts.channels, func(c store.AlertChannel) bool { return c.TeamID == t.ID })
		}

		maps.DeleteFunc(f.keys, func(_ uint64, k *fakeKey) bool { return k.team == t.ID })
		maps.DeleteFunc(f.targets, func(_ uint64, p *store.PrivateTarget) bool { return p.TeamID == t.ID })
		maps.DeleteFunc(f.usage, func(k usageKey, _ int64) bool { return k.team == t.ID })
		f.members = slices.DeleteFunc(f.members, func(m fakeMember) bool { return m.team == t.ID })
	}

	for _, a := range []string{h.Email, h.AlertEmail} {
		maps.DeleteFunc(f.links, func(_ string, l *fakeLink) bool { return l.email == a })
		delete(f.news, a)
	}

	f.members = slices.DeleteFunc(f.members, func(m fakeMember) bool { return m.user == userID })
	maps.DeleteFunc(f.sessions, func(_ string, s store.SessionRow) bool { return s.UserID == userID })
	maps.DeleteFunc(f.profile.links, func(_ string, l *fakeAlertLink) bool { return l.user == userID })
	delete(f.profile.zones, userID)
	delete(f.profile.alertTo, userID)
	delete(f.users, userID)

	return h, true, nil
}

func (f *fakeRepo) AlertEmailUsers(_ context.Context, email string) ([]uint64, error) {
	f.mu.Lock()
	ids := make([]uint64, 0, len(f.users))
	for _, u := range f.users {
		ids = append(ids, u.ID)
	}
	f.mu.Unlock()

	var out []uint64

	for _, id := range ids {
		if p, ok, err := f.Profile(context.Background(), id, time.Time{}); err != nil {
			return nil, err
		} else if ok && p.AlertEmail == email {
			out = append(out, id)
		}
	}

	slices.Sort(out)

	f.mu.Lock()
	defer f.mu.Unlock()

	slices.SortStableFunc(out, func(a, b uint64) int { return f.profile.alertAt[a].Compare(f.profile.alertAt[b]) })

	return out, nil
}
