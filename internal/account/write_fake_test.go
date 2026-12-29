package account

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// fakeWritten is what operators wrote, and the messages they can answer. It
// follows internal/store/written_repo.go, which the integration tests run.
type fakeWritten struct {
	texts  []*store.Written
	mails  []*store.WrittenMail
	taken  map[uint64]time.Time
	issues []store.Issue
	pruned time.Time
}

func (f *fakeRepo) Issues(_ context.Context, q store.IssueFilter, _, _ int) ([]store.Issue, store.IssueCount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.Issue

	for _, i := range f.written.issues {
		if slices.Contains(q.IDs, i.ID) {
			out = append(out, i)
		}
	}

	return out, store.IssueCount{Total: len(out)}, nil
}

func (f *fakeRepo) text(id uint64) *store.Written {
	for _, w := range f.written.texts {
		if w.ID == id {
			return w
		}
	}

	return nil
}

func (f *fakeRepo) AddWritten(_ context.Context, w store.Written, to []string, now time.Time) (uint64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, t := range f.written.texts {
		if t.Form == w.Form {
			return t.ID, false, nil
		}
	}

	if w.IssueID != 0 {
		i := slices.IndexFunc(f.written.issues, func(i store.Issue) bool { return i.ID == w.IssueID && i.Email != "" })

		switch {
		case i < 0:
			return 0, false, store.ErrIssueGone
		case !f.written.issues[i].Answered.IsZero():
			return 0, false, store.ErrIssueAnswered
		case slices.ContainsFunc(f.written.mails, func(m *store.WrittenMail) bool { return m.IssueID == w.IssueID && going(m) }):
			return 0, false, store.ErrAnswerWaits
		}
	}

	w.ID, w.At = f.id(), now
	f.written.texts = append(f.written.texts, &w)

	for _, email := range to {
		f.written.mails = append(f.written.mails, &store.WrittenMail{
			ID: f.id(), Message: w.ID, Email: email, State: store.WrittenWaiting, Round: 1, Next: now, Made: now,
			Feature: w.Feature, IssueID: w.IssueID, Subject: w.Subject, Body: w.Body,
		})
	}

	return w.ID, true, nil
}

func going(m *store.WrittenMail) bool {
	return m.State == store.WrittenWaiting || m.State == store.WrittenSending
}

func (f *fakeRepo) readMails(want func(*store.WrittenMail) bool) []store.WrittenMail {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.WrittenMail

	for _, m := range f.written.mails {
		if !want(m) {
			continue
		}

		v := *m
		for _, r := range f.launch.rows {
			if r.Email == m.Email && r.Feature == m.Feature {
				v.ListID, v.News = r.ID, r.News
			}
		}

		v.Free = f.hasFree(m.Email)
		out = append(out, v)
	}

	return out
}

func (f *fakeRepo) hasFree(email string) bool {
	return slices.ContainsFunc(f.freeOpen(), func(p *store.FreePro) bool { return p.Email == email })
}

func (f *fakeRepo) WrittenDue(_ context.Context, message uint64, now time.Time, limit int) ([]store.WrittenMail, error) {
	out := f.readMails(func(m *store.WrittenMail) bool {
		return m.State == store.WrittenWaiting && !m.Next.After(now) && (message == 0 || m.Message == message)
	})

	slices.SortStableFunc(out, func(a, b store.WrittenMail) int {
		return cmp.Compare(b2i(a.IssueID == 0), b2i(b.IssueID == 0))
	})

	return out[:min(limit, len(out))], nil
}

func b2i(b bool) int {
	if b {
		return 1
	}

	return 0
}

func (f *fakeRepo) WrittenMails(_ context.Context, message uint64) ([]store.WrittenMail, error) {
	return f.readMails(func(m *store.WrittenMail) bool { return m.Message == message }), nil
}

// change runs do on one email while it is in one of the states.
func (f *fakeRepo) change(id uint64, do func(*store.WrittenMail), states ...string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, m := range f.written.mails {
		if m.ID == id && slices.Contains(states, m.State) {
			do(m)

			return true
		}
	}

	return false
}

func (f *fakeRepo) TakeWritten(_ context.Context, id uint64, now time.Time) (bool, error) {
	return f.change(id, func(m *store.WrittenMail) {
		if f.written.taken == nil {
			f.written.taken = map[uint64]time.Time{}
		}

		m.State, m.Taken, f.written.taken[id] = store.WrittenSending, now, now
	}, store.WrittenWaiting), nil
}

func (f *fakeRepo) unsure(m *store.WrittenMail, unsure bool) {
	if unsure && m.Unsure.IsZero() {
		m.Unsure = f.written.taken[m.ID]
	}
}

func (f *fakeRepo) WrittenWent(_ context.Context, id uint64, now time.Time) (answered bool, err error) {
	f.change(id, func(m *store.WrittenMail) {
		m.State, m.Sent = store.WrittenSent, now

		for i := range f.written.issues {
			if r := &f.written.issues[i]; r.ID == m.IssueID && r.Answered.IsZero() {
				r.Answered, r.Closed, answered = now, now, true
			}
		}
	}, store.WrittenSending)

	return answered, nil
}

func (f *fakeRepo) WrittenWaits(_ context.Context, id uint64, tries int, next time.Time, unsure bool) error {
	f.change(id, func(m *store.WrittenMail) {
		m.State, m.Tries, m.Next = store.WrittenWaiting, tries, next
		f.unsure(m, unsure)
	}, store.WrittenSending)

	return nil
}

func (f *fakeRepo) WrittenFails(_ context.Context, id uint64, why string, unsure bool) error {
	f.change(id, func(m *store.WrittenMail) {
		m.State, m.Why = store.WrittenFailed, why
		f.unsure(m, unsure)
	}, store.WrittenSending, store.WrittenWaiting)

	return nil
}

func (f *fakeRepo) HaltWritten(_ context.Context, message uint64) (n int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, m := range f.written.mails {
		if m.Message != message || m.State != store.WrittenWaiting {
			continue
		}

		if m.State, m.Why = store.WrittenFailed, store.WrittenHalted; !m.Unsure.IsZero() {
			m.Why = store.WrittenUnsure
		}

		n++
	}

	return n, nil
}

func (f *fakeRepo) WrittenStopped(_ context.Context, before time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, m := range f.written.mails {
		if m.State == store.WrittenSending && f.written.taken[m.ID].Before(before) {
			m.State = store.WrittenWaiting
			f.unsure(m, true)
		}
	}

	return nil
}

func (f *fakeRepo) SendWrittenAgain(_ context.Context, message, mail uint64, now time.Time) (n int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, m := range f.written.mails {
		sure := m.Why == store.WrittenRefused || m.Why == store.WrittenTired
		if m.Message != message || m.State != store.WrittenFailed || !sure && (mail == 0 || m.Why != store.WrittenUnsure && m.Why != store.WrittenHalted) || mail != 0 && m.ID != mail {
			continue
		}

		if m.Unsure.Before(now.Add(-store.WrittenKnown)) {
			m.Round++

			m.Unsure = time.Time{}
		}

		m.State, m.Why, m.Tries, m.Next = store.WrittenWaiting, "", 0, now
		n++
	}

	return n, nil
}

func (f *fakeRepo) summed(w store.Written) store.Written {
	for _, m := range f.written.mails {
		if m.Message != w.ID {
			continue
		}

		if w.People++; w.To == "" {
			w.To = m.Email
		}

		switch {
		case going(m):
			w.Wait++
		case m.State == store.WrittenSent:
			w.Sent++
		default:
			w.Failed++
		}
	}

	return w
}

func (f *fakeRepo) WrittenList(_ context.Context, before uint64, limit int) (out []store.Written, more bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, w := range slices.Backward(f.written.texts) {
		if before == 0 || w.ID < before {
			out = append(out, f.summed(*w))
		}
	}

	return out[:min(limit, len(out))], len(out) > limit, nil
}

func (f *fakeRepo) WrittenByID(_ context.Context, id uint64) (store.Written, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if w := f.text(id); w != nil {
		return f.summed(*w), true, nil
	}

	return store.Written{}, false, nil
}

func (f *fakeRepo) WrittenAs(_ context.Context, form string) (uint64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, w := range f.written.texts {
		if w.Form == form {
			return w.ID, true, nil
		}
	}

	return 0, false, nil
}

func (f *fakeRepo) WrittenToList(_ context.Context, feature string) (map[string]store.WrittenTo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := map[string]store.WrittenTo{}

	for _, m := range f.written.mails {
		if was, ok := out[m.Email]; m.Feature == feature && (!ok || m.State != store.WrittenFailed || was.State == store.WrittenFailed) {
			out[m.Email] = store.WrittenTo{Message: m.Message, State: m.State, At: m.Sent}
		}
	}

	return out, nil
}

func (f *fakeRepo) PruneWritten(_ context.Context, before time.Time) (int64, error) {
	f.written.pruned = before

	return 0, nil
}

// untold: no notice, and nothing written that went out, may have or will.
func (f *fakeRepo) untold(r *store.WaitlistRow) bool {
	return r.NotifiedAt.IsZero() && !slices.ContainsFunc(f.written.mails, func(m *store.WrittenMail) bool {
		return m.Email == r.Email && m.Feature == r.Feature && (m.State != store.WrittenFailed || m.Why == store.WrittenUnsure || m.Why == store.WrittenRefused)
	})
}

func (f *fakeRepo) people(feature string, want func(*store.WaitlistRow) bool) (out []store.WaitlistRow, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.launch.failRead != nil {
		return nil, f.launch.failRead
	}

	for _, r := range f.launch.rows {
		if r.Feature == feature && r.News && want(r) && (feature != FeaturePlanPro || !f.hasFree(r.Email)) {
			out = append(out, *r)
		}
	}

	return out, nil
}

func (f *fakeRepo) WaitlistUntold(context.Context) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := map[string]int{}

	for _, r := range f.launch.rows {
		if f.untold(r) {
			out[r.Feature]++
		}
	}

	return out, nil
}

func (f *fakeRepo) WaitlistPromised(context.Context) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := map[string]int{}

	for _, r := range f.launch.rows {
		if !r.News && (r.Feature != FeaturePlanPro || !f.hasFree(r.Email)) {
			out[r.Feature]++
		}
	}

	return out, nil
}

func (f *fakeRepo) WaitlistPeople(_ context.Context, feature string, untold bool, limit int) ([]store.WaitlistRow, error) {
	out, err := f.people(feature, func(r *store.WaitlistRow) bool { return f.untold(r) == untold })
	if !untold {
		slices.Reverse(out)
	}

	return out[:min(limit, len(out))], err
}

func (f *fakeRepo) WaitlistPicked(_ context.Context, feature string, ids []uint64) ([]store.WaitlistRow, error) {
	return f.people(feature, func(r *store.WaitlistRow) bool { return slices.Contains(ids, r.ID) })
}

func (f *fakeRepo) WaitlistByID(_ context.Context, id uint64) (store.WaitlistRow, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if r := f.waitRow(id); r != nil {
		return *r, true, nil
	}

	return store.WaitlistRow{}, false, nil
}

func (f *fakeRepo) LeaveWaitlist(_ context.Context, email string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := len(f.launch.rows)
	f.launch.rows = slices.DeleteFunc(f.launch.rows, func(r *store.WaitlistRow) bool { return r.Email == email })
	f.written.mails = slices.DeleteFunc(f.written.mails, func(m *store.WrittenMail) bool { return m.Email == email && m.IssueID == 0 })

	return len(f.launch.rows) < n, nil
}
