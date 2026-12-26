package account

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// KeyPrefix starts every API key, so a leaked one is recognisable in a log
// or a secret scanner.
const KeyPrefix = "opensi_"

// MaxKeysPerTeam bounds the keys of one team. It is a safety limit, not a
// plan feature.
const MaxKeysPerTeam = 20

// ErrAPIKey is returned by Authenticate for a missing, unknown or revoked key.
var ErrAPIKey = httpx.Unauthorized("API key is not valid")

// KeyRepo is the storage API keys need. *store.Store implements it.
type KeyRepo interface {
	CreateAPIKey(ctx context.Context, teamID uint64, name, keyHash, prefix string, now time.Time) (uint64, error)
	APIKeys(ctx context.Context, teamID uint64) ([]store.APIKey, error)
	RevokeAPIKey(ctx context.Context, teamID, id uint64, now time.Time) (bool, error)
	APIKeyByHash(ctx context.Context, keyHash string) (store.APIKeyOwner, bool, error)
	TouchAPIKey(ctx context.Context, id uint64, at time.Time) error
	AddAPIUsage(ctx context.Context, teamID uint64, month string, calls int64) error
	APIUsage(ctx context.Context, month string) (map[uint64]int64, error)
}

type usageKey struct {
	month string
	team  uint64
}

// APIKeys issues and checks API keys and meters their use. The request path
// touches only memory; MySQL is written by Flush, from a cron.
type APIKeys struct {
	repo KeyRepo
	now  func() time.Time

	mu     sync.Mutex
	month  string             // the month `stored` is for
	stored map[uint64]int64   // calls already in api_usage
	delta  map[usageKey]int64 // calls not yet written
	used   map[uint64]time.Time
}

// NewAPIKeys builds the service. Call Load once at boot.
func NewAPIKeys(repo KeyRepo, now func() time.Time) *APIKeys {
	return &APIKeys{
		repo: repo, now: now,
		stored: map[uint64]int64{}, delta: map[usageKey]int64{}, used: map[uint64]time.Time{},
	}
}

func monthOf(t time.Time) string { return t.UTC().Format("2006-01") }

// Create issues a key. The raw key is returned once and never stored: the
// table keeps its SHA-256 and a short prefix to tell keys apart in the UI.
func (k *APIKeys) Create(ctx context.Context, teamID uint64, plan Plan, name string) (string, error) {
	if err := CanCreateAPIKey(plan); err != nil {
		return "", err
	}

	name = strings.TrimSpace(name)
	if name == "" {
		name = "API key"
	}

	if len(name) > 128 {
		return "", httpx.BadRequest("The key name is too long.")
	}

	keys, err := k.repo.APIKeys(ctx, teamID)
	if err != nil {
		return "", err
	}

	active := 0

	for _, key := range keys {
		if key.RevokedAt.IsZero() {
			active++
		}
	}

	if active >= MaxKeysPerTeam {
		return "", httpx.BadRequest("This team has as many keys as it can have. Revoke one first.")
	}

	raw := KeyPrefix + httpx.Token(24)

	if _, err := k.repo.CreateAPIKey(ctx, teamID, name, HashToken(raw), raw[:len(KeyPrefix)+5], k.now()); err != nil {
		return "", err
	}

	return raw, nil
}

// List returns a team's keys.
func (k *APIKeys) List(ctx context.Context, teamID uint64) ([]store.APIKey, error) {
	return k.repo.APIKeys(ctx, teamID)
}

// Revoke revokes one of the team's keys.
func (k *APIKeys) Revoke(ctx context.Context, teamID, id uint64) error {
	ok, err := k.repo.RevokeAPIKey(ctx, teamID, id, k.now())
	if err != nil {
		return err
	}

	if !ok {
		return httpx.NotFound("That API key is not here any more.")
	}

	return nil
}

// Authenticate resolves a raw key to its team and plan.
func (k *APIKeys) Authenticate(ctx context.Context, rawKey string) (teamID uint64, plan Plan, err error) {
	rawKey = strings.TrimSpace(rawKey)
	if !strings.HasPrefix(rawKey, KeyPrefix) {
		return 0, Free, ErrAPIKey
	}

	o, ok, err := k.repo.APIKeyByHash(ctx, HashToken(rawKey))
	if err != nil {
		return 0, Free, err
	}

	if !ok {
		return 0, Free, ErrAPIKey
	}

	k.mu.Lock()
	k.used[o.KeyID] = k.now()
	k.mu.Unlock()

	return o.TeamID, ParsePlan(o.Plan), nil
}

// roll moves to the current month. Callers hold the lock.
func (k *APIKeys) roll() string {
	if m := monthOf(k.now()); m != k.month {
		k.month, k.stored = m, map[uint64]int64{}
	}

	return k.month
}

// Allow counts one call for a team and reports whether it is within the
// plan's monthly quota. A refused call is not counted.
func (k *APIKeys) Allow(teamID uint64, plan Plan) bool {
	k.mu.Lock()
	defer k.mu.Unlock()

	key := usageKey{k.roll(), teamID}
	if !APICallAllowed(plan, k.stored[teamID]+k.delta[key]) {
		return false
	}

	k.delta[key]++

	return true
}

// Usage is the number of calls a team has made this month.
func (k *APIKeys) Usage(teamID uint64) int64 {
	k.mu.Lock()
	defer k.mu.Unlock()

	// roll replaces k.stored when the month has turned, so it runs before
	// k.stored is read; inside one expression Go does not fix that order.
	month := k.roll()

	return k.stored[teamID] + k.delta[usageKey{month, teamID}]
}

// Forget drops what was counted for teams that no longer exist, so that the
// next Flush does not write a row for them.
func (k *APIKeys) Forget(teamIDs []uint64) {
	k.mu.Lock()
	defer k.mu.Unlock()

	for _, id := range teamIDs {
		delete(k.stored, id)

		for key := range k.delta {
			if key.team == id {
				delete(k.delta, key)
			}
		}
	}
}

// Load reads this month's counts. Call it once at boot, before serving.
func (k *APIKeys) Load(ctx context.Context) error {
	month := monthOf(k.now())

	stored, err := k.repo.APIUsage(ctx, month)
	if err != nil {
		return err
	}

	k.mu.Lock()
	k.month, k.stored = month, stored
	k.mu.Unlock()

	return nil
}

// Flush adds the calls counted since the last flush to api_usage, and stamps
// last_used_at on the keys that were used. Call it from a one-minute cron
// and once at shutdown. Calls that fail to write are kept for the next run.
func (k *APIKeys) Flush(ctx context.Context) error {
	k.mu.Lock()
	delta, used := k.delta, k.used
	k.delta, k.used = map[usageKey]int64{}, map[uint64]time.Time{}
	k.mu.Unlock()

	var errs []error

	for key, n := range delta {
		err := k.repo.AddAPIUsage(ctx, key.team, key.month, n)

		k.mu.Lock()

		switch {
		case err != nil:
			k.delta[key] += n
		case key.month == k.roll():
			k.stored[key.team] += n
		}

		k.mu.Unlock()

		if err != nil {
			errs = append(errs, err)
		}
	}

	for id, at := range used {
		if err := k.repo.TouchAPIKey(ctx, id, at); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}
