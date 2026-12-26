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

// fakeLaunch is the waitlist and the weekly send record of fakeRepo. It
// mirrors the statements: one row per address and feature, a claim that only
// one caller wins, a release that never undoes a notice, and a weekly claim
// keyed by subscriber and week.
type fakeLaunch struct {
	rows    []*store.WaitlistRow
	nextRow uint64

	subscriber map[string]uint64 // email -> newsletter_subscribers.id
	sends      map[digestKey]*time.Time
	asked      map[uint64]bool   // users who answered the offer
	failed     map[string]int    // week -> failed sends
	notes      map[string]string // week -> why

	// failInsert makes InsertWaitlist fail, failRead the reads.
	failInsert, failRead error
	// reads counts the statements that read recipients.
	reads int
}

type digestKey struct {
	id   uint64
	week string
}

var errStorage = errors.New("database is down")

func (f *fakeRepo) InsertWaitlist(_ context.Context, email, feature, source, service string, news bool, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.launch.failInsert != nil {
		return f.launch.failInsert
	}

	for _, r := range f.launch.rows {
		if r.Email == email && r.Feature == feature {
			r.News = r.News || news

			return nil
		}
	}

	f.launch.nextRow++
	f.launch.rows = append(f.launch.rows, &store.WaitlistRow{
		ID: f.launch.nextRow, Email: email, Feature: feature, Source: source, Service: service, CreatedAt: now, News: news,
	})

	return nil
}

func (f *fakeRepo) WaitlistFeatures(_ context.Context, email string, features []string) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.launch.failRead != nil {
		return nil, f.launch.failRead
	}

	on := map[string]bool{}

	for _, r := range f.launch.rows {
		if r.Email == email && slices.Contains(features, r.Feature) {
			on[r.Feature] = true
		}
	}

	return on, nil
}

func (f *fakeRepo) WaitlistCounts(context.Context) ([]store.WaitlistCount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.launch.failRead != nil {
		return nil, f.launch.failRead
	}

	by := map[string]*store.WaitlistCount{}

	for _, r := range f.launch.rows {
		c := by[r.Feature]
		if c == nil {
			c = &store.WaitlistCount{Feature: r.Feature}
			by[r.Feature] = c
		}

		c.Total++

		if r.NotifiedAt.IsZero() {
			c.Waiting++

			if !r.ClaimedAt.IsZero() {
				c.Stuck++
			}
		}
	}

	out := make([]store.WaitlistCount, 0, len(by))
	for _, c := range by {
		out = append(out, *c)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Feature < out[j].Feature })

	return out, nil
}

func (f *fakeRepo) WaitlistList(_ context.Context, feature string, before uint64, limit int) ([]store.WaitlistRow, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.launch.failRead != nil {
		return nil, false, f.launch.failRead
	}

	var out []store.WaitlistRow

	for i := len(f.launch.rows) - 1; i >= 0; i-- {
		r := f.launch.rows[i]
		if (feature != "" && r.Feature != feature) || (before != 0 && r.ID >= before) {
			continue
		}

		out = append(out, *r)
	}

	if len(out) > limit {
		return out[:limit], true, nil
	}

	return out, false, nil
}

func (f *fakeRepo) WaitlistPending(_ context.Context, features []string, after uint64, limit int) ([]store.WaitlistRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.launch.failRead != nil {
		return nil, f.launch.failRead
	}

	var out []store.WaitlistRow

	for _, r := range f.launch.rows {
		if r.ID <= after || !r.NotifiedAt.IsZero() || !r.ClaimedAt.IsZero() || len(out) == limit {
			continue
		}

		if r.Feature == FeaturePlanPro && slices.ContainsFunc(f.freeOpen(), func(p *store.FreePro) bool { return p.Email == r.Email }) {
			continue
		}

		for _, want := range features {
			if r.Feature == want {
				out = append(out, *r)
			}
		}
	}

	return out, nil
}

func (f *fakeRepo) waitRow(id uint64) *store.WaitlistRow {
	for _, r := range f.launch.rows {
		if r.ID == id {
			return r
		}
	}

	return nil
}

func (f *fakeRepo) ClaimWaitlist(_ context.Context, id uint64, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	r := f.waitRow(id)
	if r == nil || !r.ClaimedAt.IsZero() || !r.NotifiedAt.IsZero() {
		return false, nil
	}

	r.ClaimedAt = now

	return true, nil
}

func (f *fakeRepo) ReleaseWaitlist(_ context.Context, id uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if r := f.waitRow(id); r != nil && r.NotifiedAt.IsZero() {
		r.ClaimedAt = time.Time{}
	}

	return nil
}

func (f *fakeRepo) MarkWaitlistNotified(_ context.Context, id uint64, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if r := f.waitRow(id); r != nil && r.NotifiedAt.IsZero() {
		r.NotifiedAt = now
	}

	return nil
}

// waitlist returns a copy of the stored rows.
func (f *fakeRepo) waitlist() []store.WaitlistRow {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := make([]store.WaitlistRow, 0, len(f.launch.rows))
	for _, r := range f.launch.rows {
		out = append(out, *r)
	}

	return out
}

// subscriberID gives a newsletter address the ID its row would have. Caller
// holds the lock.
func (f *fakeRepo) subscriberID(email string) uint64 {
	if f.launch.subscriber == nil {
		f.launch.subscriber = map[string]uint64{}
	}

	id, ok := f.launch.subscriber[email]
	if !ok {
		id = uint64(len(f.launch.subscriber) + 1)
		f.launch.subscriber[email] = id
	}

	return id
}

func (f *fakeRepo) DigestRecipients(_ context.Context, week string, after uint64, limit int) ([]store.DigestRecipient, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.launch.reads++

	if f.launch.failRead != nil {
		return nil, f.launch.failRead
	}

	emails := make([]string, 0, len(f.news))
	for e := range f.news {
		emails = append(emails, e)
	}

	sort.Strings(emails)

	var out []store.DigestRecipient

	for _, e := range emails {
		n := f.news[e]
		if !n.confirmed || n.unsubscribed {
			continue
		}

		id := f.subscriberID(e)
		if _, taken := f.launch.sends[digestKey{id, week}]; taken || id <= after {
			continue
		}

		out = append(out, store.DigestRecipient{ID: id, Email: e})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	if len(out) > limit {
		out = out[:limit]
	}

	return out, nil
}

func (f *fakeRepo) ClaimDigest(_ context.Context, id uint64, week string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.launch.sends == nil {
		f.launch.sends = map[digestKey]*time.Time{}
	}

	k := digestKey{id, week}
	if _, taken := f.launch.sends[k]; taken {
		return false, nil
	}

	f.launch.sends[k] = &time.Time{}

	return true, nil
}

func (f *fakeRepo) ReleaseDigest(_ context.Context, id uint64, week string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	k := digestKey{id, week}
	if at, ok := f.launch.sends[k]; ok && at.IsZero() {
		delete(f.launch.sends, k)
	}

	return nil
}

func (f *fakeRepo) MarkDigestSent(_ context.Context, id uint64, week string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if at, ok := f.launch.sends[digestKey{id, week}]; ok && at.IsZero() {
		*at = now
	}

	return nil
}

func (f *fakeRepo) JoinNewsletter(_ context.Context, email, hash string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.news[email] = &fakeNews{hash: hash, confirmed: true}
	f.subscriberID(email)

	return nil
}

func (f *fakeRepo) LeaveNewsletter(_ context.Context, email string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if n := f.news[email]; n != nil {
		n.unsubscribed = true
	}

	return nil
}

func (f *fakeRepo) WeeklyAsked(_ context.Context, id uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.launch.asked[id], nil
}

func (f *fakeRepo) MarkWeeklyAsked(_ context.Context, id uint64, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.launch.asked == nil {
		f.launch.asked = map[uint64]bool{}
	}

	f.launch.asked[id] = true

	return nil
}

func (f *fakeRepo) CountDigestFailure(_ context.Context, week string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.launch.failed == nil {
		f.launch.failed = map[string]int{}
	}

	f.launch.failed[week]++

	return nil
}

func (f *fakeRepo) NoteDigest(_ context.Context, week, note string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.launch.notes == nil {
		f.launch.notes = map[string]string{}
	}

	fresh := f.launch.notes[week] != note
	f.launch.notes[week] = note

	return fresh, nil
}

func (f *fakeRepo) DigestStatus(_ context.Context, week string) (store.DigestProgress, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	p := store.DigestProgress{Failed: f.launch.failed[week], Note: f.launch.notes[week]}

	if f.launch.failRead != nil {
		return p, f.launch.failRead
	}

	for _, n := range f.news {
		if n.confirmed && !n.unsubscribed {
			p.Recipients++
		}
	}

	for k, at := range f.launch.sends {
		if !at.IsZero() && at.After(p.LastSent) {
			p.LastSent = *at
		}

		if k.week != week {
			continue
		}

		p.Claimed++

		if !at.IsZero() {
			p.Sent++
		}
	}

	return p, nil
}

// digestSends counts the rows of a week: all, and the sent ones.
func (f *fakeRepo) digestSends(week string) (claimed, sent int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for k, at := range f.launch.sends {
		if k.week != week {
			continue
		}

		claimed++

		if !at.IsZero() {
			sent++
		}
	}

	return claimed, sent
}

// subscribe adds a confirmed newsletter subscriber.
func (f *fakeRepo) subscribe(email string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.news[email] = &fakeNews{hash: "h-" + email, confirmed: true}
	f.subscriberID(email)
}

// flakyMailer is a Mailer that can be told to fail, and to call a hook just
// before a send returns.
type flakyMailer struct {
	mu     sync.Mutex
	sent   []Message
	fail   func(Message) error
	before func(Message)
}

func (m *flakyMailer) Send(_ context.Context, msg Message) error {
	m.mu.Lock()
	fail, before := m.fail, m.before
	m.mu.Unlock()

	if before != nil {
		before(msg)
	}

	if fail != nil {
		if err := fail(msg); err != nil {
			return err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.sent = append(m.sent, msg)

	return nil
}

func (m *flakyMailer) to() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]string, 0, len(m.sent))
	for _, s := range m.sent {
		out = append(out, s.To)
	}

	return out
}

func (m *flakyMailer) all() []Message {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([]Message(nil), m.sent...)
}

func (m *flakyMailer) failing(fn func(Message) error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.fail = fn
}

// logLines keeps what was logged.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) Infof(format string, args ...any)  { l.add(format, args...) }
func (l *logLines) Errorf(format string, args ...any) { l.add(format, args...) }

func (l *logLines) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logLines) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return strings.Join(l.lines, "\n")
}
