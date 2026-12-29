package account

import (
	"context"
	"errors"
	"slices"
	"sort"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// The free Pros of fakeRepo. They follow the statements in
// internal/store/freepro_repo.go, which the integration tests run.

func (f *fakeRepo) freeOpen() []*store.FreePro {
	var out []*store.FreePro

	for _, r := range f.free {
		if r.EndedAt.IsZero() {
			out = append(out, r)
		}
	}

	return out
}

func (f *fakeRepo) GiveFreePro(_ context.Context, email, note, words string, ends, now time.Time, limit int) (uint64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	open := f.freeOpen()
	for _, r := range open {
		if r.Email == email {
			return 0, false, store.ErrFreeProTaken
		}
	}

	if len(open) >= limit {
		return 0, false, nil
	}

	id := f.id()
	f.free = append(f.free, &store.FreePro{ID: id, Email: email, Note: note, Words: words, CreatedAt: now, EndsAt: ends})

	return id, true, nil
}

func (f *fakeRepo) GiveFreePros(ctx context.Context, g store.FreeProGift, now time.Time, limit int) (given []store.FreePro, letter uint64, err error) {
	f.mu.Lock()

	if f.giveFails != nil {
		f.mu.Unlock()

		return nil, 0, f.giveFails
	}

	for _, w := range f.written.texts {
		if w.Form == g.Letter.Form && w.Form != "" {
			f.mu.Unlock()

			return nil, w.ID, nil
		}
	}

	if len(f.freeOpen())+len(g.Emails) > limit || slices.ContainsFunc(g.Emails, f.hasFree) {
		f.mu.Unlock()

		return nil, 0, store.ErrFreeProChanged
	}

	for _, email := range g.Emails {
		r := &store.FreePro{ID: f.id(), Email: email, Note: g.Note, Words: g.Words, CreatedAt: now, EndsAt: g.Ends}
		f.free, given = append(f.free, r), append(given, *r)
	}

	f.mu.Unlock()

	if g.Letter.Form != "" {
		letter, _, err = f.AddWritten(ctx, g.Letter, g.Emails, now)
	}

	return given, letter, err
}

func (f *fakeRepo) FreeProHopes(_ context.Context, feature string, ids []uint64, paying []string) (out []store.FreeProHope, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, r := range f.launch.rows {
		if r.Feature != feature || ids != nil && !slices.Contains(ids, r.ID) ||
			slices.ContainsFunc(out, func(h store.FreeProHope) bool { return h.Email == r.Email }) {
			continue
		}

		out = append(out, store.FreeProHope{ID: r.ID, Email: r.Email, Has: f.hasFree(r.Email), Pays: slices.Contains(f.pay, r.Email)})
	}

	slices.SortFunc(out, func(a, b store.FreeProHope) int { return int(a.ID) - int(b.ID) })

	return out, nil
}

func (f *fakeRepo) KeepFreeProMail(_ context.Context, id uint64, claimed, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	r := f.freeByID(id)
	if r == nil || !r.EndedAt.IsZero() || !r.MailedAt.Equal(claimed) || !r.MailUntil.Equal(r.EndsAt) {
		return false, nil
	}

	r.MailedAt = now

	return true, nil
}

func (f *fakeRepo) freeByID(id uint64) *store.FreePro {
	for _, r := range f.free {
		if r.ID == id {
			return r
		}
	}

	return nil
}

func (f *fakeRepo) FreeProByID(_ context.Context, id uint64) (store.FreePro, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if r := f.freeByID(id); r != nil {
		return *r, true, nil
	}

	return store.FreePro{}, false, nil
}

func (f *fakeRepo) FreeProPlaces(context.Context) (int, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.places == nil || f.placesReadErr != nil {
		return 0, false, f.placesReadErr
	}

	return *f.places, true, nil
}

func (f *fakeRepo) SetFreeProPlaces(_ context.Context, places int, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.placesErr == nil {
		f.places = &places
	}

	return f.placesErr
}

func (f *fakeRepo) FreeProOpen(context.Context) ([]store.FreePro, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.FreePro
	for _, r := range f.freeOpen() {
		out = append(out, *r)
	}

	slices.Reverse(out)

	return out, nil
}

func (f *fakeRepo) FreeProEnded(_ context.Context, limit int) ([]store.FreePro, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.FreePro

	for _, r := range f.free {
		if !r.EndedAt.IsZero() {
			out = append(out, *r)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].EndedAt.After(out[j].EndedAt) })

	return out[:min(limit, len(out))], nil
}

func (f *fakeRepo) FreeProOfTeam(_ context.Context, teamID uint64) (store.FreePro, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for i := len(f.free) - 1; i >= 0; i-- {
		if f.free[i].TeamID == teamID && teamID != 0 {
			return *f.free[i], true, nil
		}
	}

	return store.FreePro{}, false, nil
}

func (f *fakeRepo) ChangeFreePro(_ context.Context, id uint64, note, words string, ends, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	r := f.freeByID(id)
	if r == nil || !r.EndedAt.IsZero() || !r.EndsAt.After(now) {
		return false, nil
	}

	r.EndsAt, r.Note, r.Words = ends, note, words

	return true, nil
}

func (f *fakeRepo) FreeProToStart(_ context.Context, email string, now time.Time) ([]store.FreeProDue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.FreeProDue

	for _, r := range f.freeOpen() {
		if !r.StartedAt.IsZero() || !r.EndsAt.After(now) || (email != "" && email != r.Email) {
			continue
		}

		for _, u := range f.users {
			if u.Email == r.Email && f.seen[u.ID] {
				out = append(out, store.FreeProDue{ID: r.ID, UserID: u.ID})
			}
		}
	}

	return out, nil
}

func (f *fakeRepo) FreeProOver(_ context.Context, now time.Time) ([]uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []uint64

	for _, r := range f.freeOpen() {
		if !r.EndsAt.After(now) {
			out = append(out, r.ID)
		}
	}

	return out, nil
}

func (f *fakeRepo) FreeProDropped(_ context.Context, now time.Time) ([]uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []uint64

	for _, r := range f.freeOpen() {
		if r.TeamID != 0 && r.EndsAt.After(now) && f.teams[r.TeamID].Plan == "free" {
			out = append(out, r.TeamID)
		}
	}

	return out, nil
}

func (f *fakeRepo) setPlan(team uint64, plan string) {
	t := f.teams[team]
	t.Plan = plan
	f.teams[team] = t
}

func (f *fakeRepo) StartFreePro(_ context.Context, id, teamID uint64, now time.Time) (started, raised bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	r := f.freeByID(id)
	if r == nil || !r.StartedAt.IsZero() || !r.EndedAt.IsZero() || !r.EndsAt.After(now) {
		return false, false, nil
	}

	r.TeamID, r.StartedAt = teamID, now

	if f.teams[teamID].Plan == "free" {
		f.setPlan(teamID, "pro")

		r.Raised = true
	}

	return true, r.Raised, nil
}

func (f *fakeRepo) KeepFreePro(_ context.Context, teamID uint64, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.failPlan {
		return false, errors.New("database is down")
	}

	for _, r := range f.freeOpen() {
		if r.TeamID == teamID && r.EndsAt.After(now) {
			f.setPlan(teamID, "pro")

			r.Raised = true

			return true, nil
		}
	}

	return false, nil
}

func (f *fakeRepo) EndFreePro(_ context.Context, id uint64, by string, now time.Time, paying []string) (store.FreePro, bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	r := f.freeByID(id)
	if r == nil || !r.EndedAt.IsZero() {
		return store.FreePro{}, false, false, nil
	}

	before := *r
	r.EndedAt, r.EndedBy = now, by

	sub, has := f.subs[r.TeamID]
	if r.Raised && f.teams[r.TeamID].Plan == "pro" && (!has || !slices.Contains(paying, sub.Status)) {
		f.setPlan(r.TeamID, "free")

		return before, true, true, nil
	}

	return before, true, false, nil
}

func (f *fakeRepo) ClaimFreeProMail(_ context.Context, id uint64, ends, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	r := f.freeByID(id)
	if r == nil || !r.EndedAt.IsZero() || !r.EndsAt.Equal(ends) || !r.EndsAt.After(now) || r.MailUntil.Equal(r.EndsAt) {
		return false, nil
	}

	r.MailedAt, r.MailUntil = now, r.EndsAt

	return true, nil
}

func (f *fakeRepo) ReleaseFreeProMail(_ context.Context, was store.FreePro, claimed time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if r := f.freeByID(was.ID); r.MailedAt.Equal(claimed) {
		r.MailedAt, r.MailUntil = was.MailedAt, was.MailUntil
	}

	return nil
}

func (f *fakeRepo) SettleWaitlist(_ context.Context, email, feature string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, r := range f.launch.rows {
		if r.Email == email && r.Feature == feature && r.NotifiedAt.IsZero() {
			r.NotifiedAt = now
		}
	}

	return nil
}

func (f *fakeRepo) FreeProEmails(context.Context, time.Time) (int, error) { return 3, nil }

func (f *fakeRepo) FreeProRaised(_ context.Context, paying []string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := 0

	for _, r := range f.freeOpen() {
		if r.Raised && !slices.Contains(paying, f.subs[r.TeamID].Status) {
			n++
		}
	}

	return n, nil
}

func (f *fakeRepo) PruneFreePro(_ context.Context, before time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := len(f.free)
	f.free = slices.DeleteFunc(f.free, func(r *store.FreePro) bool { return !r.EndedAt.IsZero() && r.EndedAt.Before(before) })

	return int64(n - len(f.free)), nil
}
