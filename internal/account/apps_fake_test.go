package account

import (
	"context"
	"slices"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// fakeApps is the connections of fakeRepo, with the rules of the SQL: a
// token is found until it expires, spent once, and gone with its connection.
type fakeApps struct {
	grants map[uint64]*store.AppGrant
	tokens map[string]*store.AppToken
}

func (r *fakeRepo) apps() *fakeApps {
	if r.app.grants == nil {
		r.app = fakeApps{grants: map[uint64]*store.AppGrant{}, tokens: map[string]*store.AppToken{}}
	}

	return &r.app
}

func (r *fakeRepo) CreateAppGrant(ctx context.Context, g store.AppGrant, t store.AppToken, keep int, now time.Time) (uint64, error) {
	r.mu.Lock()
	r.nextID++
	g.ID, g.CreatedAt, t.GrantID = r.nextID, now, r.nextID
	a := r.apps()
	a.grants[g.ID] = &g

	var mine []uint64

	for id, x := range a.grants {
		if x.UserID == g.UserID {
			mine = append(mine, id)
		}
	}

	slices.Sort(mine)

	for len(mine) > keep {
		a.drop(mine[0])
		mine = mine[1:]
	}

	r.mu.Unlock()

	return g.ID, r.AddAppTokens(ctx, []store.AppToken{t}, now)
}

func (a *fakeApps) drop(id uint64) {
	delete(a.grants, id)

	for h, t := range a.tokens {
		if t.GrantID == id {
			delete(a.tokens, h)
		}
	}
}

func (r *fakeRepo) AddAppTokens(_ context.Context, list []store.AppToken, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, t := range list {
		r.apps().tokens[t.Hash] = &t
	}

	return nil
}

func (r *fakeRepo) AppTokenByHash(_ context.Context, hash string, now time.Time) (store.AppCaller, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	t := r.apps().tokens[hash]
	if t == nil || !t.ExpiresAt.After(now) {
		return store.AppCaller{}, false, nil
	}

	g := r.apps().grants[t.GrantID]

	a := r.agentRows().rows[g.TeamID]

	return store.AppCaller{Token: *t, Grant: *g, Email: r.users[g.UserID].Email, Name: r.users[g.UserID].Name,
		Unclaimed: a != nil && a.ClaimedAt.IsZero()}, true, nil
}

func (r *fakeRepo) SpendAppToken(_ context.Context, hash string, now time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	t := r.apps().tokens[hash]
	if t == nil || !t.SpentAt.IsZero() || !t.ExpiresAt.After(now) {
		return false, nil
	}

	t.SpentAt = now

	return true, nil
}

func (r *fakeRepo) TouchAppGrant(_ context.Context, id uint64, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if g := r.apps().grants[id]; g != nil {
		g.UsedAt = now
	}

	return nil
}

func (r *fakeRepo) AppGrants(_ context.Context, userID uint64, now time.Time) ([]store.AppGrant, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var out []store.AppGrant

	for id, g := range r.apps().grants {
		if g.UserID != userID {
			continue
		}

		for _, t := range r.apps().tokens {
			if t.GrantID == id && t.Kind != store.AppCode && t.SpentAt.IsZero() && t.ExpiresAt.After(now) {
				out = append(out, *g)

				break
			}
		}
	}

	slices.SortFunc(out, func(a, b store.AppGrant) int { return int(b.ID) - int(a.ID) })

	return out, nil
}

func (r *fakeRepo) DeleteAppGrant(_ context.Context, userID, id uint64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	g := r.apps().grants[id]
	if g == nil || g.UserID != userID {
		return false, nil
	}

	r.apps().drop(id)

	return true, nil
}

func (r *fakeRepo) SweepApps(context.Context, time.Time) error { return nil }

func (r *fakeRepo) SetServiceUses(_ context.Context, _, id uint64, uses []uint32) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.serviceUses == nil {
		r.serviceUses = map[uint64][]uint32{}
	}

	r.serviceUses[id] = uses

	return nil
}

func (r *fakeRepo) TeamUses(context.Context, uint64) (map[uint64][]uint32, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.serviceUses, nil
}
