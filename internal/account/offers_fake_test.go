package account

import (
	"context"
	"slices"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// The offers of fakeRepo. They follow the statements in
// internal/store/offers_repo.go, which the integration tests run.

func (f *fakeRepo) offer(id uint64) *store.Offer {
	for _, o := range f.offers {
		if o.ID == id {
			return o
		}
	}

	return nil
}

func (f *fakeRepo) read(o *store.Offer) store.Offer {
	out := *o

	for _, p := range f.sold {
		if p.OfferID == o.ID {
			out.Buyers++
		}
	}

	return out
}

func (f *fakeRepo) Offers(context.Context, int) ([]store.Offer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.Offer
	for _, o := range f.offers {
		out = append(out, f.read(o))
	}

	slices.Reverse(out)

	return out, nil
}

func (f *fakeRepo) OfferByID(_ context.Context, id uint64) (store.Offer, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if o := f.offer(id); o != nil {
		return f.read(o), true, nil
	}

	return store.Offer{}, false, nil
}

func (f *fakeRepo) CreateOffer(_ context.Context, o store.Offer, now time.Time) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	o.ID, o.CreatedAt = f.id(), now
	f.offers = append(f.offers, &o)

	return o.ID, nil
}

func (f *fakeRepo) ChangeOffer(_ context.Context, o store.Offer) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	was := f.offer(o.ID)
	if was == nil || !was.OnAt.IsZero() {
		return false, nil
	}

	o.CreatedAt = was.CreatedAt
	*was = o

	return true, nil
}

func (f *fakeRepo) DeleteOffer(_ context.Context, id uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := len(f.offers)
	f.offers = slices.DeleteFunc(f.offers, func(o *store.Offer) bool { return o.ID == id && o.OnAt.IsZero() })

	return len(f.offers) < n, nil
}

func (f *fakeRepo) TurnOnOffer(ctx context.Context, o store.Offer, now time.Time, limit int, may func([]store.Offer) error) (bool, error) {
	// One at a time, as the store's lock has it.
	f.turning.Lock()
	defer f.turning.Unlock()

	all, err := f.Offers(ctx, limit)
	if err != nil {
		return false, err
	}

	if err := may(all); err != nil {
		return false, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	was := f.offer(o.ID)
	if was == nil || !was.OnAt.IsZero() || was.Month != o.Month || was.Year != o.Year || !was.EndsAt.Equal(o.EndsAt) {
		return false, nil
	}

	*was = o
	was.OnAt = now

	return true, nil
}

func (f *fakeRepo) StopOffer(_ context.Context, id uint64, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	o := f.offer(id)
	if o == nil || o.OnAt.IsZero() || !o.StoppedAt.IsZero() || !o.EndsAt.After(now) {
		return false, nil
	}

	o.StoppedAt = now

	return true, nil
}

func (f *fakeRepo) KeepSoldPrice(_ context.Context, p store.SoldPrice) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.sold == nil {
		f.sold = map[string]store.SoldPrice{}
	}

	if was, ok := f.sold[p.ExternalID]; ok {
		p.OfferID, p.SoldAt = was.OfferID, was.SoldAt
	}

	f.sold[p.ExternalID] = p

	return nil
}

func (f *fakeRepo) SoldPriceOf(_ context.Context, _, externalID string) (store.SoldPrice, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	p, ok := f.sold[externalID]

	return p, ok, nil
}

func (f *fakeRepo) SoldPerMonth(context.Context, []string, time.Time, int) (float64, int, error) {
	return 0, 0, nil
}

func (f *fakeRepo) ForgetReadPrice(_ context.Context, _, externalID string, yearly bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if p, ok := f.sold[externalID]; ok && p.OfferID == 0 && p.Yearly != yearly {
		delete(f.sold, externalID)
	}

	return nil
}

func (f *fakeRepo) Unpriced(_ context.Context, provider string, paying []string, limit int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []string

	for _, s := range f.subs {
		if p := f.sold[s.ExternalID]; p.USD == 0 && s.Provider == provider && slices.Contains(paying, s.Status) && len(out) < limit {
			out = append(out, s.ExternalID)
		}
	}

	return out, nil
}

func (f *fakeRepo) OfferFloor(context.Context) (month, year int, ok bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.floor[0], f.floor[1], f.floor[0] != 0, nil
}

func (f *fakeRepo) ChangeOfferFloor(_ context.Context, was, to [2]int, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.floor != was {
		return false, nil
	}

	for _, o := range f.offers {
		if !o.OnAt.IsZero() && o.StoppedAt.IsZero() && o.EndsAt.After(now) && (o.Month < to[0] || o.Year < to[1]) {
			return false, nil
		}
	}

	f.floor = to

	return true, nil
}

func (f *fakeRepo) OfferPricesHeld(_ context.Context, statuses []string, now time.Time, trialDays int) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := 0

	for _, s := range f.subs {
		p := f.sold[s.ExternalID]
		if p.OfferID > 0 && p.USD > 0 && slices.Contains(statuses, s.Status) && (p.KeepYears == 0 || p.SoldAt.AddDate(p.KeepYears, 0, trialDays).After(now)) {
			n++
		}
	}

	return n, nil
}

func (f *fakeRepo) KeepSoldPeriod(_ context.Context, provider, externalID string, yearly bool, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.sold == nil {
		f.sold = map[string]store.SoldPrice{}
	}

	if _, ok := f.sold[externalID]; !ok {
		f.sold[externalID] = store.SoldPrice{Provider: provider, ExternalID: externalID, Yearly: yearly, SoldAt: at}
	}

	return nil
}

func (f *fakeRepo) YearlyUnpriced(_ context.Context, paying []string, plan string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := 0

	for _, s := range f.subs {
		if p, ok := f.sold[s.ExternalID]; ok && p.USD == 0 && p.Yearly && s.Plan == plan && slices.Contains(paying, s.Status) {
			n++
		}
	}

	return n, nil
}
