package account

import (
	"context"
	"slices"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// fakeAgents are the accounts of fakeRepo that agents opened, with the rules
// of the SQL: a claim link works once, and nothing removes an account that a
// person took over.
type fakeAgents struct {
	rows      map[uint64]*store.AgentAccount
	claims    map[uint64]string
	delivered map[uint64]time.Time
	replaced  []uint64
	checkouts map[uint64]time.Time
}

func (r *fakeRepo) agentRows() *fakeAgents {
	if r.agent.rows == nil {
		r.agent = fakeAgents{rows: map[uint64]*store.AgentAccount{}, claims: map[uint64]string{}, delivered: map[uint64]time.Time{}, checkouts: map[uint64]time.Time{}}
	}

	return &r.agent
}

func (r *fakeRepo) CreateAgentAccount(_ context.Context, n store.NewAgentAccount, now time.Time) (teamID, userID uint64, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.nextID += 3
	userID, teamID = r.nextID-2, r.nextID-1
	r.users[userID] = store.User{ID: userID, Email: n.Email}
	r.teams[teamID] = store.Team{ID: teamID, Name: n.Team, OwnerID: userID, Plan: string(Free)}
	r.members = append(r.members, fakeMember{team: teamID, user: userID, role: store.RoleOwner, at: now})
	r.agentRows().rows[teamID] = &store.AgentAccount{TeamID: teamID, UserID: userID, Agent: n.Agent, CreatedAt: now}
	r.agentRows().claims[teamID] = n.ClaimHash
	r.apps().grants[r.nextID] = &store.AppGrant{ID: r.nextID, UserID: userID, TeamID: teamID, Name: n.Agent, Host: n.Host, Scope: n.Scope, CreatedAt: now}
	r.apps().tokens[n.KeyHash] = &store.AppToken{Hash: n.KeyHash, GrantID: r.nextID, Kind: store.AppKey, ExpiresAt: n.KeyUntil}

	return teamID, userID, nil
}

func (r *fakeRepo) agentRow(team uint64) store.AgentAccount {
	a := *r.agentRows().rows[team]
	a.DeliveredAt = r.agent.delivered[team]

	for _, g := range r.apps().grants {
		if g.TeamID == team {
			a.UsedAt = g.UsedAt
		}
	}

	if r.alerts != nil {
		chans, _ := r.alerts.Channels(context.Background(), team)
		a.Places = len(chans)
	}

	return a
}

func (r *fakeRepo) UnclaimedAgentAccount(_ context.Context, team uint64) (store.AgentAccount, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if a := r.agentRows().rows[team]; a == nil || !a.ClaimedAt.IsZero() {
		return store.AgentAccount{}, false, nil
	}

	return r.agentRow(team), true, nil
}

func (r *fakeRepo) AgentAccountByClaim(_ context.Context, hash string) (store.AgentAccount, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for team, h := range r.agentRows().claims {
		if h == hash {
			return r.agentRow(team), true, nil
		}
	}

	return store.AgentAccount{}, false, nil
}

func (r *fakeRepo) UnclaimedAgentAccounts(context.Context) ([]store.AgentAccount, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var out []store.AgentAccount

	for team, a := range r.agentRows().rows {
		if a.ClaimedAt.IsZero() {
			out = append(out, r.agentRow(team))
		}
	}

	return out, nil
}

func (r *fakeRepo) CountAgentAccounts(_ context.Context, since time.Time) (unclaimed, recent int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, a := range r.agentRows().rows {
		if a.ClaimedAt.IsZero() {
			unclaimed++
		}

		if !a.CreatedAt.Before(since) {
			recent++
		}
	}

	return unclaimed, recent, nil
}

func (r *fakeRepo) MarkAgentWarned(_ context.Context, team uint64, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.agentRows().rows[team].WarnedAt = at

	return nil
}

func (r *fakeRepo) ExtendAppKey(_ context.Context, hash string, until time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if t := r.apps().tokens[hash]; t != nil && t.Kind == store.AppKey {
		t.ExpiresAt = until
	}

	return nil
}

func (r *fakeRepo) ClaimAgentAccount(_ context.Context, hash string, user uint64, team, scope string, most, places int, now time.Time) (uint64, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	owned := 0

	for _, t := range r.teams {
		if t.OwnerID == user {
			owned++
		}
	}

	if owned >= most {
		return 0, false, store.ErrOwnsMany
	}

	for id, h := range r.agentRows().claims {
		if h != hash {
			continue
		}

		if r.agentRow(id).Places != places {
			return 0, false, store.ErrClaimChanged
		}

		a := r.agent.rows[id]
		delete(r.agent.claims, id)
		delete(r.users, a.UserID)
		a.ClaimedAt = now

		t := r.teams[id]
		t.OwnerID, t.Name = user, team
		r.teams[id] = t

		for i, m := range r.members {
			if m.team == id {
				r.members[i].user = user
			}
		}

		for gid, g := range r.apps().grants {
			switch {
			case g.TeamID != id:
			case scope == "":
				r.apps().drop(gid)
			default:
				g.UserID, g.Scope = user, scope
			}
		}

		return id, true, nil
	}

	return 0, false, nil
}

// ReplaceEmptyTeam does what the SQL does for a team that was never used.
// Whether one counts as empty is tested on MySQL.
func (r *fakeRepo) ReplaceEmptyTeam(ctx context.Context, user, empty, team uint64, salt string, since time.Time) (bool, error) {
	if r.alerts != nil {
		chans, _ := r.alerts.Channels(ctx, empty)
		rules, _ := r.alerts.Rules(ctx, empty)

		if len(chans)+len(rules) > 0 {
			return false, nil
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if empty == team || r.agentRows().rows[empty] != nil || r.agent.checkouts[empty].After(since) {
		return false, nil
	}

	for id, s := range r.sessions {
		if s.UserID == user && s.TeamID == empty {
			s.TeamID, s.CSRF = team, salt
			r.sessions[id] = s
		}
	}

	r.members = slices.DeleteFunc(r.members, func(m fakeMember) bool { return m.team == empty })
	delete(r.teams, empty)
	r.agentRows().replaced = append(r.agent.replaced, empty)

	return true, nil
}

func (r *fakeRepo) DeleteUnclaimed(_ context.Context, team uint64, may func(store.AgentAccount) bool) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	a := r.agentRows().rows[team]
	if a == nil || !a.ClaimedAt.IsZero() || !may(r.agentRow(team)) {
		return false, nil
	}

	delete(r.users, a.UserID)
	r.dropTeam(team)

	return true, nil
}

// RemoveTaken moves the sessions and removes the account. What keeps one from
// being removed is tested on MySQL.
func (r *fakeRepo) RemoveTaken(_ context.Context, user, team, to uint64, fresh, salt string, now, since time.Time) (uint64, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	a := r.agentRows().rows[team]
	if a == nil || a.ClaimedAt.IsZero() || r.teams[team].OwnerID != user || r.teams[team].Plan != string(Free) || r.agent.checkouts[team].After(since) {
		return to, false, nil
	}

	if to == 0 {
		r.nextID++
		to = r.nextID
		r.teams[to] = store.Team{ID: to, Name: fresh, OwnerID: user, Plan: string(Free)}
		r.members = append(r.members, fakeMember{team: to, user: user, role: store.RoleOwner, at: now})
	}

	for id, s := range r.sessions {
		if s.UserID == user && s.TeamID == team {
			s.TeamID, s.CSRF = to, salt
			r.sessions[id] = s
		}
	}

	r.dropTeam(team)

	return to, true, nil
}

func (r *fakeRepo) StillUnclaimed(ctx context.Context, team uint64) (bool, error) {
	_, ok, err := r.UnclaimedAgentAccount(ctx, team)

	return ok, err
}

func (r *fakeRepo) NoteCheckout(_ context.Context, team uint64, now time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.agentRows().checkouts[team] = now

	return r.teams[team].ID != 0, nil
}

func (r *fakeRepo) dropTeam(team uint64) {
	delete(r.agent.rows, team)
	delete(r.agent.claims, team)
	delete(r.teams, team)
	r.members = slices.DeleteFunc(r.members, func(m fakeMember) bool { return m.team == team })

	for id, g := range r.apps().grants {
		if g.TeamID == team {
			r.apps().drop(id)
		}
	}
}
