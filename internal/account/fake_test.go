package account

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// fakeRepo is an in-memory Repo. It mirrors the rules the SQL enforces:
// unique keys, and team scoping on every private row.
type fakeRepo struct {
	mu sync.Mutex

	nextID                   uint64
	places                   *int  // what an operator set as the places of free Pro
	placesErr, placesReadErr error // of writing and reading it
	users                    map[uint64]store.User
	teams                    map[uint64]store.Team
	members                  []fakeMember
	sessions                 map[string]store.SessionRow
	links                    map[string]*fakeLink
	events                   map[string]bool
	subs                     map[uint64]store.Subscription
	keys                     map[uint64]*fakeKey
	usage                    map[usageKey]int64
	targets                  map[uint64]*store.PrivateTarget
	news                     map[string]*fakeNews
	// launch holds the waitlist and the weekly email's send record
	// (launch_fake_test.go).
	launch fakeLaunch
	// profile holds what people set about their own account, and alerts is
	// where their email channels are (profile_fake_test.go).
	profile fakeProfiles
	alerts  *fakeAlerts
	// app is the apps people connected (apps_fake_test.go).
	app         fakeApps
	agent       fakeAgents // agent_fake_test.go
	serviceUses map[uint64][]uint32
	// free is the Pros given for free (freepro_fake_test.go), and seen the
	// people who have signed in.
	free    []*store.FreePro
	offers  []*store.Offer
	written fakeWritten // write_fake_test.go
	pay     []string    // addresses whose account pays, for FreeProHopes
	// giveFails is what GiveFreePros answers with, once it is set.
	giveFails error
	floor     [2]int                     // the least that Pro is sold for, a month and a year
	sold      map[string]store.SoldPrice // by the subscription
	seen      map[uint64]bool

	passwords fakePasswords
	passkeys  map[string]store.Passkey
	github    map[uint64]uint64
	removed   map[[2]uint64]bool // GitHub number and person
	turning   sync.Mutex         // held while an offer is turned on

	// failPlan makes SetTeamPlan fail, to test that a failed webhook is
	// released for retry.
	failPlan bool
	planSets int
	// switches counts the sessions SwitchSessionTeam moved.
	switches int
}

type fakeMember struct {
	team, user uint64
	role       string
	at         time.Time
}

type fakeLink struct {
	email   string
	expires time.Time
	used    bool
}

type fakeKey struct {
	store.APIKey
	team uint64
	hash string
}

type fakeNews struct {
	hash                    string
	confirmed, unsubscribed bool
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		users: map[uint64]store.User{}, teams: map[uint64]store.Team{}, sessions: map[string]store.SessionRow{},
		links: map[string]*fakeLink{}, events: map[string]bool{}, subs: map[uint64]store.Subscription{},
		keys: map[uint64]*fakeKey{}, usage: map[usageKey]int64{}, targets: map[uint64]*store.PrivateTarget{},
		news: map[string]*fakeNews{},
	}
}

func (f *fakeRepo) id() uint64 {
	f.nextID++

	return f.nextID
}

func (f *fakeRepo) UserByEmail(_ context.Context, email string) (store.User, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, u := range f.users {
		if u.Email == email {
			return u, true, nil
		}
	}

	return store.User{}, false, nil
}

func (f *fakeRepo) UserByGoogleSub(_ context.Context, sub string) (store.User, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, u := range f.users {
		if u.GoogleSub == sub {
			return u, true, nil
		}
	}

	return store.User{}, false, nil
}

func (f *fakeRepo) CreateUser(_ context.Context, email, name, sub string, _ time.Time) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, u := range f.users {
		if u.Email == email {
			return 0, errors.New("duplicate email")
		}
	}

	id := f.id()
	f.users[id] = store.User{ID: id, Email: email, Name: name, GoogleSub: sub}

	return id, nil
}

func (f *fakeRepo) LinkGoogle(_ context.Context, userID uint64, sub, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	u := f.users[userID]
	u.GoogleSub = sub

	if u.Name == "" {
		u.Name = name
	}

	f.users[userID] = u

	return nil
}

func (f *fakeRepo) TouchLogin(_ context.Context, id uint64, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.seen == nil {
		f.seen = map[uint64]bool{}
	}

	f.seen[id] = true

	return nil
}

func (f *fakeRepo) CreateTeam(_ context.Context, name string, ownerID uint64, now time.Time) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	id := f.id()
	f.teams[id] = store.Team{ID: id, Name: name, OwnerID: ownerID, Plan: "free"}
	f.members = append(f.members, fakeMember{id, ownerID, store.RoleOwner, now})

	return id, nil
}

// seat mirrors store.seatPosition: the members of the team that sort at or
// before the user, the owner first, then by joining time, then by user ID.
// The caller holds the lock.
func (f *fakeRepo) seat(team, user uint64) int {
	var me *fakeMember

	for i := range f.members {
		if f.members[i].team == team && f.members[i].user == user {
			me = &f.members[i]
		}
	}

	if me == nil {
		return 0
	}

	n := 0

	for _, o := range f.members {
		if o.team != team {
			continue
		}

		oOwner, meOwner := o.role == store.RoleOwner, me.role == store.RoleOwner

		switch {
		case oOwner && !meOwner:
			n++
		case oOwner == meOwner && (o.at.Before(me.at) || (o.at.Equal(me.at) && o.user <= me.user)):
			n++
		}
	}

	return n
}

func (f *fakeRepo) Memberships(_ context.Context, userID uint64) ([]store.Membership, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.Membership

	for _, m := range f.members {
		if m.user == userID {
			t := f.teams[m.team]
			out = append(out, store.Membership{
				TeamID: m.team, Name: t.Name, Plan: t.Plan, Role: m.role, JoinedAt: m.at, Seat: f.seat(m.team, userID),
				Taken: f.agentRows().rows[m.team] != nil,
			})
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Role == store.RoleOwner) != (b.Role == store.RoleOwner) {
			return a.Role == store.RoleOwner
		}

		if !a.JoinedAt.Equal(b.JoinedAt) {
			return a.JoinedAt.Before(b.JoinedAt)
		}

		return a.TeamID < b.TeamID
	})

	return out, nil
}

func (f *fakeRepo) TeamByID(_ context.Context, teamID uint64) (store.Team, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	t, ok := f.teams[teamID]

	return t, ok, nil
}

func (f *fakeRepo) SetTeamPlan(_ context.Context, teamID uint64, plan string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.failPlan {
		return errors.New("database is down")
	}

	t := f.teams[teamID]
	t.Plan = plan
	f.teams[teamID] = t
	f.planSets++

	return nil
}

func (f *fakeRepo) plan(teamID uint64) string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.teams[teamID].Plan
}

func (f *fakeRepo) Members(_ context.Context, teamID uint64) ([]store.Member, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.Member

	for _, m := range f.members {
		if m.team == teamID {
			u := f.users[m.user]
			out = append(out, store.Member{UserID: u.ID, Email: u.Email, Name: u.Name, Role: m.role, Seat: f.seat(teamID, m.user)})
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Seat < out[j].Seat })

	return out, nil
}

func (f *fakeRepo) RemoveMember(_ context.Context, teamID, userID uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for i, m := range f.members {
		if m.team != teamID || m.user != userID || m.role == store.RoleOwner {
			continue
		}

		f.members = append(f.members[:i], f.members[i+1:]...)
		f.dropEmailChannels(teamID, userID)

		return true, nil
	}

	return false, nil
}

func (f *fakeRepo) DropSessionsIn(_ context.Context, teamID, userID uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for id, r := range f.sessions {
		if r.TeamID == teamID && r.UserID == userID {
			delete(f.sessions, id)
		}
	}

	return nil
}

func (f *fakeRepo) CountMembers(ctx context.Context, teamID uint64) (int, error) {
	m, _ := f.Members(ctx, teamID)

	return len(m), nil
}

func (f *fakeRepo) AddMember(_ context.Context, teamID, userID uint64, role string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, m := range f.members {
		if m.team == teamID && m.user == userID {
			return false, nil
		}
	}

	f.members = append(f.members, fakeMember{teamID, userID, role, now})

	return true, nil
}

func (f *fakeRepo) CreateSession(_ context.Context, id string, userID, teamID uint64, csrf string, _, expires time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.sessions[id] = store.SessionRow{ID: id, UserID: userID, TeamID: teamID, CSRF: csrf, ExpiresAt: expires}

	return nil
}

func (f *fakeRepo) SessionByID(_ context.Context, id string, now time.Time) (store.SessionRow, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	r, ok := f.sessions[id]
	if !ok || !r.ExpiresAt.After(now) {
		return store.SessionRow{}, false, nil
	}

	for _, m := range f.members {
		if m.team == r.TeamID && m.user == r.UserID {
			u, t := f.users[r.UserID], f.teams[r.TeamID]
			r.Email, r.Name, r.TeamName, r.Plan, r.Role = u.Email, u.Name, t.Name, t.Plan, m.role
			r.Seat = f.seat(r.TeamID, r.UserID)
			r.TimeZone, r.AlertEmail = f.profile.zones[r.UserID], f.profile.alertTo[r.UserID]

			return r, true, nil
		}
	}

	return store.SessionRow{}, false, nil
}

// SwitchSessionTeam mirrors the statement: the session moves only if its own
// user has a seat row in the team, and the CSRF token is replaced with it.
func (f *fakeRepo) SwitchSessionTeam(_ context.Context, id string, teamID uint64, csrf string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	r, ok := f.sessions[id]
	if !ok || !r.ExpiresAt.After(now) {
		return false, nil
	}

	for _, m := range f.members {
		if m.team == teamID && m.user == r.UserID {
			r.TeamID, r.CSRF = teamID, csrf
			f.sessions[id] = r
			f.switches++

			return true, nil
		}
	}

	return false, nil
}

func (f *fakeRepo) DeleteSession(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	delete(f.sessions, id)

	return nil
}

func (f *fakeRepo) SweepAuth(_ context.Context, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for id, s := range f.sessions {
		if !s.ExpiresAt.After(now) {
			delete(f.sessions, id)
		}
	}

	return nil
}

func (f *fakeRepo) CreateMagicLink(_ context.Context, hash, email string, _, expires time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.links[hash] = &fakeLink{email: email, expires: expires}

	return nil
}

func (f *fakeRepo) MagicLinkUsable(_ context.Context, hash string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	l, ok := f.links[hash]

	return ok && !l.used && l.expires.After(now), nil
}

func (f *fakeRepo) ConsumeMagicLink(_ context.Context, hash string, now time.Time) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	l, ok := f.links[hash]
	if !ok || l.used || !l.expires.After(now) {
		return "", false, nil
	}

	l.used = true

	for _, other := range f.links {
		if other.email == l.email && other.expires.Equal(l.expires) {
			other.used = true
		}
	}

	return l.email, true, nil
}

// errUnknownProvider is the fake's answer to a provider the provider columns
// do not take.
var errUnknownProvider = errors.New("provider is not a value of the column")

func (f *fakeRepo) InsertBillingEvent(_ context.Context, provider, eventID string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if !slices.Contains(Providers, provider) {
		return false, errUnknownProvider // the column refuses it, as MySQL does
	}

	k := provider + "/" + eventID
	if f.events[k] {
		return false, nil
	}

	f.events[k] = true

	return true, nil
}

func (f *fakeRepo) DeleteBillingEvent(_ context.Context, provider, eventID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	delete(f.events, provider+"/"+eventID)

	return nil
}

func (f *fakeRepo) UpdateSubscriptionIf(_ context.Context, was store.Subscription, status string, cancelAtEnd bool, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	cur, ok := f.subs[was.TeamID]
	if !ok || cur.ExternalID != was.ExternalID || cur.Status != was.Status || !cur.UpdatedAt.Equal(was.UpdatedAt) {
		return false, nil
	}

	cur.Status, cur.CancelAtPeriodEnd, cur.UpdatedAt = status, cancelAtEnd, now
	f.subs[was.TeamID] = cur

	return true, nil
}

func (f *fakeRepo) UpsertSubscription(_ context.Context, sub store.Subscription) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if !slices.Contains(Providers, sub.Provider) {
		return errUnknownProvider
	}

	if old, ok := f.subs[sub.TeamID]; ok && sub.CustomerID == "" {
		sub.CustomerID = old.CustomerID
	}

	f.subs[sub.TeamID] = sub

	return nil
}

func (f *fakeRepo) SubscriptionByTeam(_ context.Context, teamID uint64) (store.Subscription, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	s, ok := f.subs[teamID]

	return s, ok, nil
}

func (f *fakeRepo) SubscriptionByExternal(_ context.Context, provider, externalID string) (store.Subscription, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, s := range f.subs {
		if s.Provider == provider && s.ExternalID == externalID {
			return s, true, nil
		}
	}

	return store.Subscription{}, false, nil
}

func (f *fakeRepo) CreateAPIKey(_ context.Context, teamID uint64, name, hash, prefix string, now time.Time) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	id := f.id()
	f.keys[id] = &fakeKey{APIKey: store.APIKey{ID: id, Name: name, Prefix: prefix, CreatedAt: now}, team: teamID, hash: hash}

	return id, nil
}

func (f *fakeRepo) APIKeys(_ context.Context, teamID uint64) ([]store.APIKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.APIKey

	for _, k := range f.keys {
		if k.team == teamID {
			out = append(out, k.APIKey)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })

	return out, nil
}

func (f *fakeRepo) RevokeAPIKey(_ context.Context, teamID, id uint64, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	k, ok := f.keys[id]
	if !ok || k.team != teamID || !k.RevokedAt.IsZero() {
		return false, nil
	}

	k.RevokedAt = now

	return true, nil
}

func (f *fakeRepo) APIKeyByHash(_ context.Context, hash string) (store.APIKeyOwner, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, k := range f.keys {
		if k.hash == hash && k.RevokedAt.IsZero() {
			return store.APIKeyOwner{KeyID: k.ID, TeamID: k.team, Plan: f.teams[k.team].Plan}, true, nil
		}
	}

	return store.APIKeyOwner{}, false, nil
}

func (f *fakeRepo) TouchAPIKey(_ context.Context, id uint64, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if k, ok := f.keys[id]; ok {
		k.LastUsedAt = at
	}

	return nil
}

func (f *fakeRepo) AddAPIUsage(_ context.Context, teamID uint64, month string, calls int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.usage[usageKey{month, teamID}] += calls

	return nil
}

func (f *fakeRepo) APIUsage(_ context.Context, month string) (map[uint64]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := map[uint64]int64{}

	for k, n := range f.usage {
		if k.month == month {
			out[k.team] = n
		}
	}

	return out, nil
}

func (f *fakeRepo) CreatePrivateTarget(_ context.Context, t store.PrivateTarget, now time.Time) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	t.ID, t.Enabled, t.LastClass, t.LastTTFTMS, t.CreatedAt = f.id(), true, -1, -1, now
	t.Reported = t.ReportHash != ""
	f.targets[t.ID] = &t

	return t.ID, nil
}

func (f *fakeRepo) PrivateTargets(_ context.Context, teamID uint64) ([]store.PrivateTarget, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.PrivateTarget

	for _, t := range f.targets {
		if t.TeamID == teamID {
			out = append(out, *t)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	return out, nil
}

func (f *fakeRepo) CountPrivateTargets(ctx context.Context, teamID uint64) (int, error) {
	t, _ := f.PrivateTargets(ctx, teamID)

	return len(t), nil
}

func (f *fakeRepo) DeletePrivateTarget(_ context.Context, teamID, id uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	t, ok := f.targets[id]
	if !ok || t.TeamID != teamID {
		return false, nil
	}

	delete(f.targets, id)

	return true, nil
}

func (f *fakeRepo) DuePrivateTargets(_ context.Context, now time.Time) ([]store.DueTarget, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var all []store.PrivateTarget
	for _, t := range f.targets {
		all = append(all, *t)
	}

	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })

	var out []store.DueTarget

	position := map[uint64]int{}

	for _, t := range all {
		position[t.TeamID]++

		if !t.Enabled || t.Reported || (!t.LastCheckedAt.IsZero() && t.LastCheckedAt.Add(time.Duration(t.EveryS)*time.Second).After(now)) {
			continue
		}

		out = append(out, store.DueTarget{PrivateTarget: t, Plan: f.teams[t.TeamID].Plan, Position: position[t.TeamID]})
	}

	return out, nil
}

func (f *fakeRepo) ReportedTarget(_ context.Context, hash string) (store.DueTarget, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, t := range f.targets {
		if t.ReportHash == "" || t.ReportHash != hash {
			continue
		}

		position := 0

		for _, o := range f.targets {
			if o.TeamID == t.TeamID && o.ID <= t.ID {
				position++
			}
		}

		return store.DueTarget{PrivateTarget: *t, Plan: f.teams[t.TeamID].Plan, Position: position}, true, nil
	}

	return store.DueTarget{}, false, nil
}

func (f *fakeRepo) SavePrivateResult(_ context.Context, teamID, id uint64, r store.PrivateResult) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if t, ok := f.targets[id]; ok && t.TeamID == teamID {
		t.LastClass, t.LastTTFTMS, t.LastCheckedAt = int(r.Class), r.TTFTMS, r.At
		t.FailStreak, t.FailingSince = r.Streak, r.FailingSince
	}

	return nil
}

func (f *fakeRepo) NewsletterByEmail(_ context.Context, email string) (store.NewsletterSub, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	n, ok := f.news[email]
	if !ok {
		return store.NewsletterSub{}, false, nil
	}

	return store.NewsletterSub{Email: email, Confirmed: n.confirmed, Unsubscribed: n.unsubscribed}, true, nil
}

func (f *fakeRepo) InsertNewsletter(_ context.Context, email, hash string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.news[email] = &fakeNews{hash: hash}

	return nil
}

func (f *fakeRepo) ResetNewsletter(_ context.Context, email, hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.news[email] = &fakeNews{hash: hash}

	return nil
}

func (f *fakeRepo) NewsletterByToken(_ context.Context, hash string) (store.NewsletterSub, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for email, n := range f.news {
		if n.hash == hash {
			return store.NewsletterSub{Email: email, Confirmed: n.confirmed, Unsubscribed: n.unsubscribed}, true, nil
		}
	}

	return store.NewsletterSub{}, false, nil
}

func (f *fakeRepo) ConfirmNewsletter(_ context.Context, hash string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, n := range f.news {
		if n.hash == hash && !n.unsubscribed {
			n.confirmed = true

			return true, nil
		}
	}

	return false, nil
}

func (f *fakeRepo) UnsubscribeNewsletter(_ context.Context, hash string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, n := range f.news {
		if n.hash == hash {
			n.unsubscribed = true

			return true, nil
		}
	}

	return false, nil
}

func (f *fakeRepo) NewsletterRecipients(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []string

	for email, n := range f.news {
		if n.confirmed && !n.unsubscribed {
			out = append(out, email)
		}
	}

	sort.Strings(out)

	return out, nil
}

var _ Repo = (*fakeRepo)(nil)

// fakeMailer keeps what was sent.
type fakeMailer struct {
	mu   sync.Mutex
	sent []Message
	down error
}

func (m *fakeMailer) Send(_ context.Context, msg Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.down != nil {
		return m.down
	}

	m.sent = append(m.sent, msg)

	return nil
}

func (m *fakeMailer) last() Message {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.sent) == 0 {
		return Message{}
	}

	return m.sent[len(m.sent)-1]
}

func (m *fakeMailer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.sent)
}

// clock is a settable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.t = c.t.Add(d)
}

// fakeAuditRepo is an in-memory AuditRepo. It mirrors the statements: the
// team filter, the order (newest first, then the higher ID), the cursor that
// only finds a row of the same team, and one row more than the page.
type fakeAuditRepo struct {
	mu sync.Mutex

	next uint64
	rows []store.AuditRow
	// users, when set, is where the lists read the actor's name and address.
	users *fakeRepo
	// fail makes InsertAudit fail.
	fail error
	// prunes is the size of every batch PruneAudit removed.
	prunes []int64
	// batches is the size of every InsertAuditRows.
	batches []int
}

func (f *fakeAuditRepo) InsertAuditRows(ctx context.Context, rows []store.AuditRow) error {
	for _, r := range rows {
		if err := f.InsertAudit(ctx, r); err != nil {
			return err
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.batches = append(f.batches, len(rows))

	return nil
}

func (f *fakeAuditRepo) AuditPrev(_ context.Context, q store.AuditFilter, before uint64, limit int) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	cursor := f.find(before)
	if cursor == nil || (q.HasTeam && cursor.TeamID != q.TeamID) {
		return 0, nil
	}

	rows, _ := f.page(func(r store.AuditRow) bool {
		return (!q.HasTeam || r.TeamID == q.TeamID) && (!q.HasActor || r.ActorUserID == q.Actor) &&
			(q.ActionPrefix == "" || strings.HasPrefix(r.Action, q.ActionPrefix)) && (q.Outcome == "" || r.Outcome == q.Outcome)
	}, nil, len(f.rows))

	// rows is newest first; count up from the cursor row.
	at := slices.IndexFunc(rows, func(r store.AuditRow) bool { return r.ID == cursor.ID })
	if at-limit < 0 {
		return 0, nil
	}

	return rows[at-limit].ID, nil
}

func (f *fakeAuditRepo) InsertAudit(ctx context.Context, r store.AuditRow) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.fail != nil {
		return f.fail
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	f.next++
	r.ID = f.next
	f.rows = append(f.rows, r)

	return nil
}

// all returns every row in the order it was written.
func (f *fakeAuditRepo) all() []store.AuditRow {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]store.AuditRow(nil), f.rows...)
}

// page is the shared tail of the two lists. The caller holds the lock.
func (f *fakeAuditRepo) page(keep func(store.AuditRow) bool, cursor *store.AuditRow, limit int) ([]store.AuditRow, bool) {
	var out []store.AuditRow

	for _, r := range f.rows {
		if !keep(r) {
			continue
		}

		if cursor != nil && !(r.At.Before(cursor.At) || (r.At.Equal(cursor.At) && r.ID < cursor.ID)) {
			continue
		}

		if f.users != nil && r.ActorUserID != 0 {
			f.users.mu.Lock()
			u := f.users.users[r.ActorUserID]
			f.users.mu.Unlock()

			r.ActorName, r.ActorEmail = u.Name, u.Email
		}

		out = append(out, r)
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}

		return out[i].ID > out[j].ID
	})

	if len(out) > limit {
		return out[:limit], true
	}

	return out, false
}

func (f *fakeAuditRepo) find(id uint64) *store.AuditRow {
	for i := range f.rows {
		if f.rows[i].ID == id {
			return &f.rows[i]
		}
	}

	return nil
}

func (f *fakeAuditRepo) AuditByTeam(_ context.Context, teamID, actor, before uint64, limit int) ([]store.AuditRow, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var cursor *store.AuditRow

	if before != 0 {
		if cursor = f.find(before); cursor == nil || cursor.TeamID != teamID {
			return nil, false, nil
		}
	}

	rows, more := f.page(func(r store.AuditRow) bool {
		return r.TeamID == teamID && (actor == 0 || r.ActorUserID == actor)
	}, cursor, limit)

	return rows, more, nil
}

func (f *fakeAuditRepo) AuditSearch(_ context.Context, q store.AuditFilter, before uint64, limit int) ([]store.AuditRow, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var cursor *store.AuditRow

	if before != 0 {
		if cursor = f.find(before); cursor == nil {
			return nil, false, nil
		}
	}

	rows, more := f.page(func(r store.AuditRow) bool {
		switch {
		case q.HasTeam && r.TeamID != q.TeamID, q.HasActor && r.ActorUserID != q.Actor,
			q.ActionPrefix != "" && !strings.HasPrefix(r.Action, q.ActionPrefix),
			q.Outcome != "" && r.Outcome != q.Outcome,
			!q.From.IsZero() && r.At.Before(q.From), !q.To.IsZero() && !r.At.Before(q.To):
			return false
		}

		return true
	}, cursor, limit)

	return rows, more, nil
}

func (f *fakeAuditRepo) PruneAudit(_ context.Context, before time.Time, batch int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if batch <= 0 {
		return 0, errors.New("batch must be positive")
	}

	sort.SliceStable(f.rows, func(i, j int) bool { return f.rows[i].At.Before(f.rows[j].At) })

	var n int64

	kept := f.rows[:0:0]

	for _, r := range f.rows {
		if r.At.Before(before) && n < int64(batch) {
			n++

			continue
		}

		kept = append(kept, r)
	}

	f.rows = kept
	f.prunes = append(f.prunes, n)

	return n, nil
}

var _ AuditRepo = (*fakeAuditRepo)(nil)

// capLog keeps what was logged at error level.
type capLog struct {
	mu     sync.Mutex
	errors []string
}

func (*capLog) Infof(string, ...any) {}

func (l *capLog) Errorf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.errors = append(l.errors, fmt.Sprintf(format, args...))
}

func (l *capLog) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.errors...)
}

// ---- passwords ----

type fakePasswords struct {
	hash    map[uint64]string
	at      map[uint64]time.Time
	pending map[string]fakePending
}

type fakePending struct {
	email, hash string
	expires     time.Time
}

func (r *fakeRepo) pw() *fakePasswords {
	if r.passwords.hash == nil {
		r.passwords = fakePasswords{hash: map[uint64]string{}, at: map[uint64]time.Time{}, pending: map[string]fakePending{}}
	}

	return &r.passwords
}

func (r *fakeRepo) PasswordOf(_ context.Context, userID uint64) (string, time.Time, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	hash, ok := r.pw().hash[userID]

	return hash, r.pw().at[userID], ok, nil
}

func (r *fakeRepo) PasswordIs(_ context.Context, userID uint64, hash string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	now, ok := r.pw().hash[userID]

	return ok && now == hash, nil
}

func (r *fakeRepo) SetPassword(_ context.Context, userID uint64, was, hash, keep, fresh string, now time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	mine, ok := r.sessions[keep]
	if !ok || mine.UserID != userID || r.pw().hash[userID] != was {
		return false, nil
	}

	r.pw().hash[userID], r.pw().at[userID] = hash, now

	for id, s := range r.sessions {
		if s.UserID == userID {
			delete(r.sessions, id)
		}
	}

	mine.ID = fresh
	r.sessions[fresh] = mine

	return true, nil
}

func (r *fakeRepo) RehashPassword(_ context.Context, userID uint64, was, hash string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.pw().hash[userID] != was {
		return false, nil
	}

	r.pw().hash[userID] = hash

	return true, nil
}

func (r *fakeRepo) SavePendingPassword(_ context.Context, id, email, hash string, expires time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.pw().pending[id] = fakePending{email, hash, expires}

	return nil
}

func (r *fakeRepo) TakePendingPassword(_ context.Context, id, email string, now time.Time) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	p, ok := r.pw().pending[id]
	if !ok || p.email != email || !p.expires.After(now) {
		return "", false, nil
	}

	delete(r.pw().pending, id)

	return p.hash, true, nil
}

// ---- passkeys ----

func (r *fakeRepo) Passkeys(_ context.Context, userID uint64) ([]store.Passkey, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var out []store.Passkey

	for _, k := range r.passkeys {
		if k.UserID == userID {
			out = append(out, k)
		}
	}

	slices.SortFunc(out, func(a, b store.Passkey) int { return a.CreatedAt.Compare(b.CreatedAt) })

	return out, nil
}

func (r *fakeRepo) PasskeyByID(_ context.Context, id string) (store.Passkey, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	k, ok := r.passkeys[id]
	for _, u := range r.users {
		if u.ID == k.UserID {
			k.Email = u.Email
		}
	}

	return k, ok, nil
}

func (r *fakeRepo) AddPasskey(_ context.Context, k store.Passkey, session string, most int) (bool, error) {
	mine, _ := r.Passkeys(context.Background(), k.UserID)

	r.mu.Lock()
	defer r.mu.Unlock()

	if _, has := r.passkeys[k.ID]; has || len(mine) >= most || r.sessions[session].UserID != k.UserID {
		return false, nil
	}

	if r.passkeys == nil {
		r.passkeys = map[string]store.Passkey{}
	}

	r.passkeys[k.ID] = k

	return true, nil
}

func (r *fakeRepo) UsePasskey(_ context.Context, id, was, record string, now time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	k, ok := r.passkeys[id]
	if !ok || k.Record != was {
		return false, nil
	}

	k.Record, k.UsedAt = record, now
	r.passkeys[id] = k

	return true, nil
}

func (r *fakeRepo) DeletePasskey(_ context.Context, userID uint64, id string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.passkeys[id].UserID != userID {
		return false, nil
	}

	delete(r.passkeys, id)

	return true, nil
}

// ---- GitHub ----

func (r *fakeRepo) EmailByGitHub(_ context.Context, githubID uint64) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	id, ok := r.github[githubID]
	if !ok {
		return "", false, nil
	}

	return r.users[id].Email, true, nil
}

func (r *fakeRepo) GitHubRemoved(_ context.Context, githubID uint64, email string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for id, u := range r.users {
		if u.Email == email && r.removed[[2]uint64{githubID, id}] {
			return true, nil
		}
	}

	return false, nil
}

func (r *fakeRepo) DeleteOtherSessions(_ context.Context, userID uint64, keep string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	for id, s := range r.sessions {
		if s.UserID == userID && id != keep {
			delete(r.sessions, id)
		}
	}

	return nil
}

func (r *fakeRepo) LinkGitHub(_ context.Context, githubID uint64, email string, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	for id, u := range r.users {
		if u.Email == email {
			delete(r.removed, [2]uint64{githubID, id})
		}

		if _, has := r.github[githubID]; u.Email == email && !has {
			if r.github == nil {
				r.github = map[uint64]uint64{}
			}

			r.github[githubID] = id
		}
	}

	return nil
}

func (r *fakeRepo) GitHubLinks(_ context.Context, userID uint64) ([]store.GitHubLink, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var out []store.GitHubLink

	for id, user := range r.github {
		if user == userID {
			out = append(out, store.GitHubLink{ID: id})
		}
	}

	return out, nil
}

func (r *fakeRepo) UnlinkGitHub(_ context.Context, userID, githubID uint64, _ time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if user, ok := r.github[githubID]; !ok || user != userID {
		return false, nil
	}

	delete(r.github, githubID)

	if r.removed == nil {
		r.removed = map[[2]uint64]bool{}
	}

	r.removed[[2]uint64{githubID, userID}] = true

	return true, nil
}
