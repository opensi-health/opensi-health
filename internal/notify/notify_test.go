package notify

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/wording"
)

const keyHex = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

var t0 = time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

// fakeRepo is an in-memory Repo and ManageRepo with the SQL's rules: a
// unique dedupe key, a unique (team, service, kind), and team scoping.
type fakeRepo struct {
	// appointmentsToday are the emails about open appointments sent before a restart.
	appointmentsToday int
	newRules          []uint64 // made after the change that is looked back on
	mu                sync.Mutex

	next       uint64
	plans      map[uint64]string
	rules      []store.AlertRule
	channels   []store.AlertChannel
	deliveries map[string]*delivery
	texts      map[uint64]string // alert_messages
	removed    map[uint64]removal

	emailsToday int
	batches     int // ChannelsOfTeams calls
	swept       [2]time.Time
	guests      map[uint64]bool
	agents      map[uint64]bool // guests that an agent opened

	picks map[uint64][]uint64 // a service's channels

	freePros map[uint64]bool // teams whose Pro was given for free
	freeErr  error
	asked    int // ProIsFree calls
}

func (f *fakeRepo) ServicePicks(_ context.Context, id uint64) ([]uint64, error) {
	return f.picks[id], nil
}

func (f *fakeRepo) OwnEmailsSince(_ context.Context, teamID uint64, since time.Time, events ...string) (team, free, all int, err error) {
	// Every delivery here is made at t0.
	if since.After(t0) {
		return 0, 0, 0, nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	for _, d := range f.deliveries {
		if d.status != store.DeliverySent || !slices.Contains(events, d.Event) || !slices.ContainsFunc(f.channels, func(c store.AlertChannel) bool {
			return c.ID == d.ChannelID && c.Kind == account.ChannelEmail
		}) {
			continue
		}

		all++

		if account.ParsePlan(f.plans[d.TeamID]) == account.Free {
			free++
		}

		if d.TeamID == teamID {
			team++
		}
	}

	return team, free, all, nil
}

func (f *fakeRepo) ReclaimDelivery(_ context.Context, key string, stale, now time.Time) (uint64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	d := f.deliveries[key]
	if d == nil || d.status != store.DeliveryFailed && (d.status != store.DeliveryPending || !d.at.Before(stale)) {
		return 0, false, nil
	}

	d.status, d.err, d.at = store.DeliveryPending, "", now

	return d.id, true, nil
}

func (f *fakeRepo) DeliveryStatus(_ context.Context, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if d := f.deliveries[key]; d != nil {
		return d.status, nil
	}

	return "", nil
}

type delivery struct {
	store.Delivery
	id     uint64
	status string
	err    string
	line   string
	at     time.Time
}

// removal is a row of removed_items.
type removal struct {
	store.Removed
	team uint64
	at   time.Time
}

func newRepo() *fakeRepo {
	return &fakeRepo{plans: map[uint64]string{}, deliveries: map[string]*delivery{}, texts: map[uint64]string{}, removed: map[uint64]removal{}}
}

func (f *fakeRepo) MatchingRules(_ context.Context, serviceID uint32, kind string, severity uint8) ([]store.RuleMatch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.RuleMatch

	for _, r := range f.rules {
		if r.ServiceID != serviceID || r.Kind != kind || !r.Enabled || r.MinSeverity > severity {
			continue
		}

		seen := map[uint32]bool{}

		for _, o := range f.rules {
			if o.TeamID == r.TeamID && o.ID <= r.ID {
				seen[o.ServiceID] = true
			}
		}

		out = append(out, store.RuleMatch{RuleID: r.ID, TeamID: r.TeamID, Plan: f.plans[r.TeamID], Position: len(seen), Channels: r.Channels, Guest: f.guests[r.TeamID], Agent: f.agents[r.TeamID]})
	}

	return out, nil
}

func (f *fakeRepo) EnabledChannels(_ context.Context, teamID uint64) ([]store.AlertChannel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.AlertChannel

	for _, c := range f.channels {
		if c.TeamID == teamID && c.Enabled {
			out = append(out, c)
		}
	}

	return out, nil
}

func (f *fakeRepo) SealedChannels(_ context.Context, teamID uint64) ([]store.AlertChannel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.AlertChannel

	for _, c := range f.channels {
		if c.TeamID == teamID {
			out = append(out, c)
		}
	}

	return out, nil
}

func (f *fakeRepo) PauseAlertRules(_ context.Context, teamID uint64, ids []uint64, paused bool, limit int) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	on := map[uint32]bool{}
	adding := 0

	for _, r := range f.rules {
		if r.TeamID == teamID && r.Enabled {
			on[r.ServiceID] = true
		}
	}

	for _, r := range f.rules {
		if r.TeamID == teamID && slices.Contains(ids, r.ID) && !on[r.ServiceID] {
			adding++
		}
	}

	if !paused && limit >= 0 && adding > 0 && len(on)+adding > limit {
		return &store.AlertLimitError{Covered: len(on), Adding: adding}
	}

	for i, r := range f.rules {
		if r.TeamID == teamID && slices.Contains(ids, r.ID) {
			f.rules[i].Enabled = !paused
		}
	}

	if paused {
		f.unsend(func(d *delivery) bool { return d.TeamID == teamID && slices.Contains(ids, d.RuleID) })
	}

	return nil
}

func (f *fakeRepo) PauseAlertChannel(_ context.Context, teamID, id uint64, paused bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for i, c := range f.channels {
		if c.TeamID == teamID && c.ID == id {
			f.channels[i].Enabled = !paused
		}
	}

	if paused {
		f.unsend(func(d *delivery) bool { return d.TeamID == teamID && d.ChannelID == id })
	}

	return nil
}

// unsend marks what a pause keeps from going out, and frees its key.
func (f *fakeRepo) unsend(of func(*delivery) bool) {
	var gone []*delivery

	for key, d := range f.deliveries {
		if of(d) && (d.status == store.DeliveryPending || d.status == store.DeliveryDigest) {
			delete(f.deliveries, key)
			gone = append(gone, d)
		}
	}

	for _, d := range gone {
		d.status, d.DedupeKey = store.DeliveryPaused, "unsent:"+strconv.FormatUint(d.id, 10)
		f.deliveries[d.DedupeKey] = d
	}
}

func (f *fakeRepo) TeamMatchingRules(ctx context.Context, teamID uint64, serviceID uint32, kind string, severity uint8) ([]store.RuleMatch, error) {
	all, err := f.MatchingRules(ctx, serviceID, kind, severity)

	var out []store.RuleMatch

	for _, m := range all {
		if m.TeamID == teamID {
			out = append(out, m)
		}
	}

	return out, err
}

func (f *fakeRepo) ChannelsOfTeams(ctx context.Context, teamIDs []uint64) (map[uint64][]store.AlertChannel, error) {
	f.mu.Lock()
	f.batches++
	f.mu.Unlock()

	out := map[uint64][]store.AlertChannel{}

	for _, id := range teamIDs {
		list, _ := f.EnabledChannels(ctx, id)
		if len(list) > 0 {
			out[id] = list
		}
	}

	return out, nil
}

func (f *fakeRepo) LastSaid(_ context.Context, teamID, channelID, incidentID, before uint64, abandoned time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var last *delivery

	for _, d := range f.deliveries {
		if d.status == store.DeliveryPaused || d.status == store.DeliveryPending && d.at.Before(abandoned) || before != 0 && d.id >= before {
			continue
		}

		if d.TeamID == teamID && d.ChannelID == channelID && d.IncidentID == incidentID && (last == nil || d.id > last.id) {
			last = d
		}
	}

	if last == nil {
		return "", nil
	}

	return last.Subject, nil
}

func (f *fakeRepo) LastSaidAll(ctx context.Context, incidentID uint64, to []store.TeamChannel, abandoned time.Time) (map[uint64]string, error) {
	out := map[uint64]string{}

	for _, c := range to {
		if s, _ := f.LastSaid(ctx, c.Team, c.Channel, incidentID, 0, abandoned); s != "" {
			out[c.Channel] = s
		}
	}

	return out, ctx.Err()
}

func (f *fakeRepo) Unsent(_ context.Context, from, before time.Time) ([]store.Unsent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	type line struct{ team, channel, incident uint64 }

	last := map[line]*delivery{}

	for _, d := range f.deliveries {
		k := line{d.TeamID, d.ChannelID, d.IncidentID}
		if d.Event != "drift" && (last[k] == nil || d.id > last[k].id) {
			last[k] = d
		}
	}

	var out []store.Unsent

	for _, d := range last {
		if d.status == store.DeliveryPending && !d.at.Before(from) && d.at.Before(before) {
			out = append(out, store.Unsent{ID: d.id, RuleID: d.RuleID, ChannelID: d.ChannelID, IncidentID: d.IncidentID,
				Event: d.Event, Key: d.DedupeKey, Subject: d.Subject})
		}
	}

	slices.SortFunc(out, func(a, b store.Unsent) int { return cmp.Compare(a.ID, b.ID) })

	return out, nil
}

func (f *fakeRepo) FreeSuperseded(_ context.Context, key string, stale time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	d := f.deliveries[key]
	if d == nil {
		return false, nil
	}

	for _, n := range f.deliveries {
		if n.id > d.id && n.TeamID == d.TeamID && n.ChannelID == d.ChannelID && n.IncidentID == d.IncidentID &&
			!slices.Contains([]string{store.DeliveryFailed, store.DeliveryCapped, store.DeliveryLeft, store.DeliveryPaused}, n.status) &&
			(n.status != store.DeliveryPending || !n.at.Before(stale)) {
			delete(f.deliveries, key)
			d.DedupeKey = key + "/" + strconv.FormatUint(d.id, 10)
			f.deliveries[d.DedupeKey] = d

			return true, nil
		}
	}

	return false, nil
}

func (f *fakeRepo) RetakeDelivery(_ context.Context, key string, stale, now time.Time) (uint64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	d := f.deliveries[key]
	if d == nil || d.status != store.DeliveryPending || !d.at.Before(stale) {
		return 0, false, nil
	}

	d.at = now

	return d.id, true, nil
}

func (f *fakeRepo) PausedDelivery(_ context.Context, id uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, d := range f.deliveries {
		if d.id == id {
			return d.status == store.DeliveryPaused, nil
		}
	}

	return false, nil
}

// NotDue takes the fake's rules and channels for older than any change.
func (f *fakeRepo) NotDue(_ context.Context, incidentID uint64, since time.Time) (rules, channels []uint64, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, d := range f.deliveries {
		if d.IncidentID == incidentID && !d.at.Before(since) {
			channels = append(channels, d.ChannelID)
		}
	}

	return f.newRules, channels, nil
}

func (f *fakeRepo) Retake(_ context.Context, id uint64, key, newKey, event, subject string, stale, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	d := f.deliveries[key]
	if d == nil || d.id != id || d.status != store.DeliveryPending || !d.at.Before(stale) {
		return false, nil
	}

	if _, dup := f.deliveries[newKey]; dup && newKey != key {
		return false, nil
	}

	delete(f.deliveries, key)
	d.DedupeKey, d.Event, d.Subject, d.at = newKey, event, subject, now
	f.deliveries[newKey] = d

	return true, nil
}

func (f *fakeRepo) ToldOfIncident(_ context.Context, teamID, incidentID uint64, abandoned time.Time) ([]uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	last := map[uint64]*delivery{}

	for _, d := range f.deliveries {
		if d.TeamID != teamID || d.IncidentID != incidentID || slices.Contains([]string{store.DeliveryFailed, store.DeliveryCapped, store.DeliveryLeft, store.DeliveryPaused}, d.status) ||
			d.status == store.DeliveryPending && d.at.Before(abandoned) {
			continue
		}

		if l := last[d.ChannelID]; l == nil || d.id > l.id {
			last[d.ChannelID] = d
		}
	}

	var out []uint64

	for id, d := range last {
		if d.Event != string(incident.Resolved) {
			out = append(out, id)
		}
	}

	return out, nil
}

func (f *fakeRepo) InsertDelivery(_ context.Context, d store.Delivery, now time.Time) (uint64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if _, dup := f.deliveries[d.DedupeKey]; dup {
		return 0, false, nil
	}

	f.next++
	f.deliveries[d.DedupeKey] = &delivery{Delivery: d, id: f.next, status: store.DeliveryPending, at: now}

	return f.next, true, nil
}

func (f *fakeRepo) FinishDelivery(_ context.Context, id uint64, st, errText string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, d := range f.deliveries {
		if d.id == id {
			d.status, d.err = st, errText
		}
	}

	return nil
}

func (f *fakeRepo) HoldForDigest(_ context.Context, id uint64, line string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, d := range f.deliveries {
		if d.id == id {
			d.status, d.line, d.err = store.DeliveryDigest, line, ""
		}
	}

	return nil
}

func (f *fakeRepo) DigestDue(_ context.Context, _ time.Time) ([]store.DigestItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.DigestItem

	for _, d := range f.deliveries {
		if d.status != store.DeliveryDigest {
			continue
		}

		for _, c := range f.channels {
			if c.ID == d.ChannelID && c.Kind == account.ChannelEmail {
				out = append(out, store.DigestItem{ID: d.id, TeamID: d.TeamID, ChannelID: c.ID, Plan: f.plans[d.TeamID], To: c.Target, Left: c.Left, Line: d.line})
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].ChannelID != out[j].ChannelID {
			return out[i].ChannelID < out[j].ChannelID
		}

		return out[i].ID < out[j].ID
	})

	return out, nil
}

func (f *fakeRepo) FinishDigest(_ context.Context, ids []uint64, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, d := range f.deliveries {
		if slices.Contains(ids, d.id) {
			d.status = store.DeliveryDigested
		}
	}

	return nil
}

func (f *fakeRepo) ListEmailsSince(context.Context, time.Time) (int, error) { return 0, nil }

// WeeklyEmailsSince: these tests send no weekly email.
func (f *fakeRepo) WeeklyEmailsSince(context.Context, time.Time) (int, error) { return 0, nil }

// ProIsFree answers from the teams of freePros, and counts how often it is
// asked.
func (f *fakeRepo) ProIsFree(_ context.Context, teamID uint64, _ []string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.asked++

	return f.freePros[teamID], f.freeErr
}

func (f *fakeRepo) HumanEmailsSince(context.Context, time.Time) (int, error) {
	return f.appointmentsToday, nil
}

// emailsToday is what AlertEmailsSince answers: emails sent before the
// dispatcher started counting.
func (f *fakeRepo) AlertEmailsSince(context.Context, time.Time) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.emailsToday, nil
}

func (f *fakeRepo) AlertRules(_ context.Context, teamID uint64) ([]store.AlertRule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.AlertRule

	for _, r := range f.rules {
		if r.TeamID == teamID {
			out = append(out, r)
		}
	}

	return out, nil
}

func (f *fakeRepo) CountAlertServices(_ context.Context, teamID uint64, except uint32) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	seen := map[uint32]bool{}

	for _, r := range f.rules {
		if r.TeamID == teamID && r.ServiceID != except {
			seen[r.ServiceID] = true
		}
	}

	return len(seen), nil
}

func (f *fakeRepo) CreateAlertRule(_ context.Context, r store.AlertRule, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, o := range f.rules {
		if o.TeamID == r.TeamID && o.ServiceID == r.ServiceID && o.Kind == r.Kind {
			return false, nil
		}
	}

	f.next++
	r.ID, r.Enabled = f.next, true
	f.rules = append(f.rules, r)

	return true, nil
}

// CreateAlertRules mirrors the store's: one kind, counted and added at once.
func (f *fakeRepo) CreateAlertRules(_ context.Context, rules []store.AlertRule, limit int, _ time.Time) ([]store.AlertRule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	covered, have := map[uint32]bool{}, map[uint32]bool{}

	for _, r := range f.rules {
		if r.TeamID == rules[0].TeamID {
			covered[r.ServiceID] = true
			have[r.ServiceID] = have[r.ServiceID] || r.Kind == rules[0].Kind
		}
	}

	var (
		add    []store.AlertRule
		adding int
	)

	for _, r := range rules {
		if !covered[r.ServiceID] {
			adding++
		}

		if !have[r.ServiceID] {
			add = append(add, r)
		}
	}

	if limit >= 0 && len(covered)+adding > limit {
		return nil, &store.AlertLimitError{Covered: len(covered), Adding: adding}
	}

	for i := range add {
		f.next++
		add[i].ID, add[i].Enabled = f.next, true
		f.rules = append(f.rules, add[i])
	}

	return add, nil
}

func (f *fakeRepo) DeleteAlertRules(_ context.Context, teamID uint64, ids []uint64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := len(f.rules)
	f.rules = slices.DeleteFunc(f.rules, func(r store.AlertRule) bool { return r.TeamID == teamID && slices.Contains(ids, r.ID) })

	return n - len(f.rules), nil
}

func (f *fakeRepo) SetAlertRulesSeverity(_ context.Context, teamID uint64, ids []uint64, sev uint8) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := 0

	for i, r := range f.rules {
		if r.TeamID == teamID && slices.Contains(ids, r.ID) {
			f.rules[i].MinSeverity = sev
			n++
		}
	}

	return n, nil
}

func (f *fakeRepo) SetAlertRule(_ context.Context, teamID, id uint64, sev uint8, channels []uint64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for i, r := range f.rules {
		if r.TeamID == teamID && r.ID == id {
			f.rules[i].MinSeverity, f.rules[i].Channels = sev, channels

			return true, nil
		}
	}

	return false, nil
}

func (f *fakeRepo) RemoveAlertRules(_ context.Context, teamID uint64, ids []uint64, now time.Time) (int, uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var gone []store.AlertRule

	f.rules = slices.DeleteFunc(f.rules, func(r store.AlertRule) bool {
		if r.TeamID != teamID || !slices.Contains(ids, r.ID) {
			return false
		}

		gone = append(gone, r)

		return true
	})

	if len(gone) == 0 {
		return 0, 0, nil
	}

	f.next++
	f.removed[f.next] = removal{store.Removed{ID: f.next, Rules: gone}, teamID, now}

	return len(gone), f.next, nil
}

func (f *fakeRepo) RemovedItem(_ context.Context, teamID, id uint64, since time.Time) (store.Removed, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	r, ok := f.removed[id]
	if !ok || r.team != teamID || r.at.Before(since) {
		return store.Removed{}, false, nil
	}

	return r.Removed, true, nil
}

func (f *fakeRepo) RestoreAlertRules(ctx context.Context, teamID, id uint64, since time.Time, limit int) ([]store.AlertRule, bool, error) {
	r, ok, _ := f.RemovedItem(ctx, teamID, id, since)
	if !ok || len(r.Rules) == 0 {
		return nil, false, nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	covered, added := map[uint32]bool{}, map[uint32]bool{}

	var back []store.AlertRule

	for _, h := range f.rules {
		if h.TeamID == teamID {
			covered[h.ServiceID] = true
		}
	}

	for _, b := range r.Rules {
		if slices.ContainsFunc(f.rules, func(h store.AlertRule) bool {
			return h.TeamID == teamID && h.ServiceID == b.ServiceID && h.Kind == b.Kind
		}) {
			continue
		}

		if !covered[b.ServiceID] {
			added[b.ServiceID] = true
		}

		back = append(back, b)
	}

	if limit >= 0 && len(added) > 0 && len(covered)+len(added) > limit {
		return nil, false, &store.AlertLimitError{Covered: len(covered), Adding: len(added)}
	}

	f.rules = append(f.rules, back...)
	delete(f.removed, id)

	return back, true, nil
}

func (f *fakeRepo) RestoreAlertChannel(ctx context.Context, teamID, id uint64, since time.Time) (bool, error) {
	r, ok, _ := f.RemovedItem(ctx, teamID, id, since)
	if !ok || r.Channel == nil {
		return false, nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.channels = append(f.channels, *r.Channel)
	delete(f.removed, id)

	return true, nil
}

// SentAlerts is the store's own to test: here it only says what it was asked.
func (f *fakeRepo) SentAlerts(_ context.Context, teamID uint64, _ store.SentFilter, _ uint64, limit int) ([]store.SentAlert, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.SentAlert

	for _, d := range f.deliveries {
		if d.TeamID == teamID && len(out) < limit {
			out = append(out, store.SentAlert{ID: d.id, Subject: d.Subject, Status: d.status})
		}
	}

	return out, false, nil
}

func (f *fakeRepo) SaveMessage(_ context.Context, _, deliveryID uint64, body string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if _, there := f.texts[deliveryID]; !there {
		f.texts[deliveryID] = body
	}

	return nil
}

func (f *fakeRepo) TakeFailed(_ context.Context, teamID, id uint64) (store.Failed, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, d := range f.deliveries {
		body, kept := f.texts[id]
		if d.id != id || d.TeamID != teamID || !kept || (d.status != store.DeliveryFailed && d.status != store.DeliveryCapped) {
			continue
		}

		out := store.Failed{Event: d.Event, IncidentID: d.IncidentID, Key: d.DedupeKey, ChannelID: d.ChannelID, Plan: f.plans[teamID], Body: body, Status: d.status, Error: d.err, CreatedAt: d.at}
		d.status = store.DeliveryPending

		return out, true, nil
	}

	return store.Failed{}, false, nil
}

func (f *fakeRepo) DropMessage(_ context.Context, deliveryID uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	delete(f.texts, deliveryID)

	return nil
}

func (f *fakeRepo) SweepAlerts(_ context.Context, undo, retry time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.swept = [2]time.Time{undo, retry}

	return nil
}

func (f *fakeRepo) kept() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.texts)
}

func (f *fakeRepo) AlertChannels(_ context.Context, teamID uint64) ([]store.AlertChannel, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []store.AlertChannel

	for _, c := range f.channels {
		if c.TeamID == teamID {
			c.HasSecret, c.SecretEnc = len(c.SecretEnc) > 0, nil
			out = append(out, c)
		}
	}

	return out, nil
}

func (f *fakeRepo) CreateAlertChannel(_ context.Context, c store.AlertChannel, _ time.Time) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.next++
	c.ID, c.Enabled = f.next, true
	f.channels = append(f.channels, c)

	return c.ID, nil
}

func (f *fakeRepo) RenameAlertChannel(_ context.Context, teamID, id uint64, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for i, c := range f.channels {
		if c.ID == id && c.TeamID == teamID {
			f.channels[i].Name = name

			return true, nil
		}
	}

	return false, nil
}

func (f *fakeRepo) RemoveAlertChannel(_ context.Context, teamID, id uint64, now time.Time) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for i, c := range f.channels {
		if c.ID == id && c.TeamID == teamID {
			f.channels = slices.Delete(f.channels, i, i+1)
			f.next++
			f.removed[f.next] = removal{store.Removed{ID: f.next, Channel: &c}, teamID, now}

			return f.next, nil
		}
	}

	return 0, nil
}

func (f *fakeRepo) outcomes() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := map[string]int{}
	for _, d := range f.deliveries {
		out[d.status]++
	}

	return out
}

type fakeMailer struct {
	mu   sync.Mutex
	sent []account.Message
	fail error
}

func (m *fakeMailer) Send(_ context.Context, msg account.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.fail != nil {
		return m.fail
	}

	m.sent = append(m.sent, msg)

	return nil
}

func (m *fakeMailer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return len(m.sent)
}

// receiver is a webhook or Slack endpoint that records what it was sent.
type receiver struct {
	*httptest.Server

	mu     sync.Mutex
	bodies [][]byte
	heads  []http.Header
	status int
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()

	r := &receiver{status: http.StatusOK}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)

		r.mu.Lock()
		r.bodies, r.heads = append(r.bodies, body), append(r.heads, req.Header.Clone())
		code := r.status
		r.mu.Unlock()

		w.WriteHeader(code)
	}))
	t.Cleanup(r.Close)

	return r
}

func (r *receiver) hits() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.bodies)
}

type rig struct {
	repo   *fakeRepo
	mail   *fakeMailer
	cipher *account.Cipher
	d      *Dispatcher
}

func newRig(t *testing.T) *rig {
	t.Helper()

	c, err := account.NewCipher(keyHex)
	if err != nil {
		t.Fatal(err)
	}

	r := &rig{repo: newRepo(), mail: &fakeMailer{}, cipher: c}
	// The default client refuses loopback, which is where the test
	// receivers live; the tests that are about the guard use the default.
	r.d = NewDispatcher(r.repo, c, r.mail, Options{
		BaseURL: "https://health.example/", Now: func() time.Time { return t0 }, HTTP: &http.Client{Timeout: 2 * time.Second},
		Backoff: time.Millisecond,
	})

	return r
}

func (r *rig) team(id uint64, plan string, services ...uint32) {
	r.repo.plans[id] = plan

	for _, s := range services {
		_, _ = r.repo.CreateAlertRule(context.Background(), store.AlertRule{
			TeamID: id, ServiceID: s, Kind: store.RuleStatus, MinSeverity: uint8(status.Degraded),
		}, t0)
	}
}

func (r *rig) channel(t *testing.T, team uint64, kind, target, secret string) uint64 {
	t.Helper()

	c := store.AlertChannel{TeamID: team, Kind: kind, Target: target}

	if kind != account.ChannelEmail {
		raw, _ := json.Marshal(endpoint{URL: target, Secret: secret})

		sealed, err := r.cipher.Seal(raw)
		if err != nil {
			t.Fatal(err)
		}

		c.SecretEnc, c.Target = sealed, "masked"
	}

	id, _ := r.repo.CreateAlertChannel(context.Background(), c, t0)

	return id
}

func event(kind incident.EventKind, sev status.Status) incident.Event {
	inc := incident.Incident{
		ID: 9007199254740993, ServiceID: 7, Service: "openai", ServiceName: "OpenAI", Severity: sev, Current: sev,
		StartedAt: t0.Add(-20 * time.Minute), Summary: "Elevated error rates on chat completions.",
		Detail: incident.Detail{Models: []string{"gpt-x", "gpt-y"}},
	}

	if kind == incident.Resolved {
		inc.ResolvedAt, inc.Current = t0, status.Operational
		inc.OfficialStartedAt = inc.StartedAt.Add(12 * time.Minute)
	}

	return incident.Event{Kind: kind, At: t0, Incident: inc}
}

func TestDedupeKey(t *testing.T) {
	// SHA-256("1|2|3|opened"), computed with shasum rather than by this code.
	if got := DedupeKey(1, 2, 3, "opened"); got != "efb61b08bf21f6f81aa204027d5ad52dec76b5c201002efaee4decba0d809fee" {
		t.Fatalf("DedupeKey = %q", got)
	}

	base := DedupeKey(1, 2, 3, "opened")

	for name, other := range map[string]string{
		"rule":      DedupeKey(9, 2, 3, "opened"),
		"channel":   DedupeKey(1, 9, 3, "opened"),
		"incident":  DedupeKey(1, 2, 9, "opened"),
		"event":     DedupeKey(1, 2, 3, "resolved"),
		"severity":  DedupeKey(1, 2, 3, "opened", "4"),
		"shifted":   DedupeKey(12, 3, 4, "opened"),
		"shifted 2": DedupeKey(1, 23, 4, "opened"),
	} {
		if other == base {
			t.Errorf("changing the %s does not change the key", name)
		}
	}

	if DedupeKey(1, 2, 3, "opened") != base {
		t.Error("the key is not deterministic")
	}

	// The separator keeps (1, 23) and (12, 3) apart.
	if DedupeKey(1, 23, 4, "x") == DedupeKey(12, 3, 4, "x") {
		t.Error("adjacent IDs collide")
	}
}

func TestIncidentIsSentOncePerChannel(t *testing.T) {
	r := newRig(t)
	hook := newReceiver(t)

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "webhook-signing-secret")

	ctx := context.Background()
	ev := event(incident.Opened, status.Major)

	r.d.HandleIncident(ctx, ev)

	if r.mail.count() != 1 || hook.hits() != 1 {
		t.Fatalf("first event: %d emails, %d webhooks; want 1 and 1", r.mail.count(), hook.hits())
	}

	// The same event again, as after a restart or from a second instance.
	for i := 0; i < 3; i++ {
		r.d.HandleIncident(ctx, ev)
	}

	if r.mail.count() != 1 || hook.hits() != 1 {
		t.Fatalf("after replays: %d emails, %d webhooks; a duplicate was sent", r.mail.count(), hook.hits())
	}

	if got := r.repo.outcomes(); got[store.DeliverySent] != 2 || len(got) != 1 {
		t.Fatalf("deliveries = %v, want 2 sent", got)
	}

	// A different moment of the same incident is a new alert.
	r.d.HandleIncident(ctx, event(incident.Resolved, status.Major))

	if r.mail.count() != 2 || hook.hits() != 2 {
		t.Fatalf("resolved: %d emails, %d webhooks; want 2 and 2", r.mail.count(), hook.hits())
	}
}

func TestSeverityChangeIsDedupedPerSeverity(t *testing.T) {
	r := newRig(t)
	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	ctx := context.Background()

	partial := event(incident.Updated, status.Partial)
	major := event(incident.Updated, status.Major)

	r.d.HandleIncident(ctx, partial)
	r.d.HandleIncident(ctx, partial)
	r.d.HandleIncident(ctx, major)
	r.d.HandleIncident(ctx, major)

	if r.mail.count() != 2 {
		t.Fatalf("%d emails for two severities each seen twice, want 2", r.mail.count())
	}
}

func TestMinSeverityFilters(t *testing.T) {
	r := newRig(t)
	r.repo.plans[1] = "pro"
	_, _ = r.repo.CreateAlertRule(context.Background(), store.AlertRule{
		TeamID: 1, ServiceID: 7, Kind: store.RuleStatus, MinSeverity: uint8(status.Major),
	}, t0)
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Degraded))
	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Partial))

	if r.mail.count() != 0 {
		t.Fatalf("a Major-only rule fired for a lesser incident (%d emails)", r.mail.count())
	}

	r.d.HandleIncident(context.Background(), event(incident.Updated, status.Major))

	if r.mail.count() != 1 {
		t.Fatalf("a Major-only rule did not fire at Major (%d emails)", r.mail.count())
	}

	// Another service's incident is nobody's business here.
	other := event(incident.Opened, status.Major)
	other.Incident.ServiceID, other.Incident.ID = 8, 55

	r.d.HandleIncident(context.Background(), other)

	if r.mail.count() != 1 {
		t.Fatal("a rule fired for another service")
	}
}

// What a plan includes is decided by account's entitlements at send time:
// rules beyond a free plan's allowance go quiet, a free team's Slack and
// webhook alerts go out at once, and its email alerts wait for the daily
// digest.
func TestEntitlementsDecideWhatIsSent(t *testing.T) {
	r := newRig(t)
	hook, slack := newReceiver(t), newReceiver(t)

	// Team 1 is Free with an email, a Slack and a webhook channel.
	r.team(1, "free", 7)
	r.channel(t, 1, account.ChannelEmail, "free@example.com", "")
	r.channel(t, 1, account.ChannelSlack, slack.URL, "")
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "0123456789abcdef")

	// Team 2 is Free with four services; service 7 is the fourth.
	r.team(2, "free", 1, 2, 3, 7)
	r.channel(t, 2, account.ChannelEmail, "fourth@example.com", "")

	// Team 3 is Free with service 7 as the third: still inside the allowance.
	r.team(3, "free", 1, 2, 7)
	r.channel(t, 3, account.ChannelEmail, "third@example.com", "")

	// Team 4 is Pro with many services and every channel kind.
	r.team(4, "pro", 1, 2, 3, 4, 5, 7)
	r.channel(t, 4, account.ChannelEmail, "pro@example.com", "")
	r.channel(t, 4, account.ChannelSlack, slack.URL, "")
	r.channel(t, 4, account.ChannelWebhook, hook.URL, "0123456789abcdef")

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if r.mail.count() != 1 || r.mail.sent[0].To != "pro@example.com" {
		t.Fatalf("%d emails sent at once; want the Pro team's only", r.mail.count())
	}

	if slack.hits() != 2 || hook.hits() != 2 {
		t.Fatalf("slack %d, webhook %d; want 2 each (team 1 and the Pro team)", slack.hits(), hook.hits())
	}

	if got := r.repo.outcomes(); got[store.DeliveryDigest] != 2 {
		t.Fatalf("deliveries = %v; want free@ and third@ kept for the digest", got)
	}

	if n, err := r.d.SendDigests(context.Background()); err != nil || n != 2 {
		t.Fatalf("SendDigests = %d, %v; want 2", n, err)
	}

	to := map[string]bool{}
	for _, m := range r.mail.sent[1:] {
		to[m.To] = true
	}

	if !to["free@example.com"] || !to["third@example.com"] || len(to) != 2 {
		t.Fatalf("digests went to %v; want free@ and third@", to)
	}
}

func TestWebhookIsSigned(t *testing.T) {
	r := newRig(t)
	hook := newReceiver(t)

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "webhook-signing-secret")

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if hook.hits() != 1 {
		t.Fatalf("%d webhook calls", hook.hits())
	}

	body, head := hook.bodies[0], hook.heads[0]
	ts, sig := head.Get("X-OpenSI-Timestamp"), head.Get("X-OpenSI-Signature")

	if ts != "1791115200" {
		t.Fatalf("timestamp header = %q, want the send time in unix seconds", ts)
	}

	// What a receiver does: recompute over "<timestamp>.<raw body>".
	if want := Sign("webhook-signing-secret", ts, body); sig != want || !strings.HasPrefix(sig, "sha256=") {
		t.Fatalf("signature = %q, want %q", sig, want)
	}

	if sig == Sign("another-secret", ts, body) || sig == Sign("webhook-signing-secret", "1791115201", body) ||
		sig == Sign("webhook-signing-secret", ts, append(body, ' ')) {
		t.Fatal("the signature does not depend on the secret, the timestamp and the body")
	}

	var p Payload
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}

	if p.Event != "incident.opened" || p.Incident == nil || p.Incident.Service != "openai" ||
		p.Incident.Severity != "major-outage" || p.Incident.URL != "https://health.example/incidents/9007199254740993" {
		t.Fatalf("payload = %s", body)
	}

	// The ID is beyond 2^53; as a JSON number a JavaScript receiver would
	// silently round it.
	if p.Incident.ID != "9007199254740993" || !strings.Contains(string(body), `"id":"9007199254740993"`) {
		t.Fatalf("incident ID is not a string: %s", body)
	}

	if head.Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type = %q", head.Get("Content-Type"))
	}
}

// Pinned against a value computed outside this code (openssl dgst -sha256
// -hmac), so the scheme cannot drift while staying self-consistent.
func TestSignKnownVector(t *testing.T) {
	got := Sign("webhook-signing-secret", "1800000000", []byte(`{"event":"incident.opened"}`))
	if got != "sha256=53200eefeb3ef9b3e48a4a1fe316b6591573341603504a95cb0101fd569e8247" {
		t.Fatalf("Sign = %s", got)
	}
}

func TestSlackMessage(t *testing.T) {
	r := newRig(t)
	slack := newReceiver(t)

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelSlack, slack.URL, "")

	ev := event(incident.Opened, status.Major)
	ev.Incident.Summary = "Errors on <chat> & embeddings"

	r.d.HandleIncident(context.Background(), ev)

	var msg struct {
		Text string `json:"text"`
	}

	if slack.hits() != 1 || json.Unmarshal(slack.bodies[0], &msg) != nil {
		t.Fatalf("slack calls: %d", slack.hits())
	}

	if !strings.Contains(msg.Text, "*OpenAI: Major outage*") || !strings.Contains(msg.Text, "&lt;chat&gt; &amp; embeddings") {
		t.Fatalf("slack text = %q", msg.Text)
	}

	if slack.heads[0].Get("X-OpenSI-Signature") != "" {
		t.Error("a Slack message carries our signature header")
	}
}

func TestFailedDeliveryIsRecorded(t *testing.T) {
	r := newRig(t)
	hook := newReceiver(t)
	hook.status = http.StatusInternalServerError

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelWebhook, hook.URL+"/secret-path-token", "0123456789abcdef")

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	// A 5xx is tried twice, then recorded.
	if hook.hits() != attempts {
		t.Fatalf("%d attempts, want %d", hook.hits(), attempts)
	}

	var d *delivery
	for _, v := range r.repo.deliveries {
		d = v
	}

	if d.status != store.DeliveryFailed || !strings.Contains(d.err, "500") {
		t.Fatalf("delivery = %s %q", d.status, d.err)
	}

	// The claim is spent: the event replayed does not hammer the endpoint.
	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if hook.hits() != attempts {
		t.Fatal("a failed delivery was retried on replay")
	}

	// A 4xx is not worth a second attempt.
	hook.status = http.StatusGone

	r.d.HandleIncident(context.Background(), event(incident.Resolved, status.Major))

	if hook.hits() != attempts+1 {
		t.Fatalf("a 410 was retried (%d calls)", hook.hits())
	}
}

// The stored error must not contain the channel URL: for Slack and webhooks
// the URL is the credential.
func TestFailureTextHidesTheURL(t *testing.T) {
	r := newRig(t)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	dead := "http://" + ln.Addr().String() + "/services/T0/B0/SECRETTOKEN"
	_ = ln.Close()

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelSlack, dead, "")

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	for _, d := range r.repo.deliveries {
		if d.status != store.DeliveryFailed || d.err == "" {
			t.Fatalf("delivery = %s %q", d.status, d.err)
		}

		if strings.Contains(d.err, "SECRETTOKEN") || strings.Contains(d.err, "/services/") {
			t.Fatalf("the stored error leaks the URL: %q", d.err)
		}
	}
}

func TestEmailFailureIsRecorded(t *testing.T) {
	r := newRig(t)
	r.mail.fail = errors.New("resend: status 503")

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if got := r.repo.outcomes(); got[store.DeliveryFailed] != 1 {
		t.Fatalf("deliveries = %v", got)
	}
}

// The dispatcher's default client is the guarded one: a channel URL that
// points at our own network is refused at dial time, whatever was checked
// when it was saved.
func TestDefaultClientRefusesPrivateTargets(t *testing.T) {
	c, _ := account.NewCipher(keyHex)
	repo, hook := newRepo(), newReceiver(t)

	d := NewDispatcher(repo, c, &fakeMailer{}, Options{Now: func() time.Time { return t0 }, Backoff: time.Millisecond})
	r := &rig{repo: repo, cipher: c, d: d}

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "0123456789abcdef")

	d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if hook.hits() != 0 {
		t.Fatal("the default client connected to a loopback address")
	}

	for _, dl := range repo.deliveries {
		if dl.status != store.DeliveryFailed || !strings.Contains(dl.err, "public internet") {
			t.Fatalf("delivery = %s %q", dl.status, dl.err)
		}
	}

	if d.o.HTTP.Timeout != 10*time.Second {
		t.Errorf("outbound timeout = %v, want 10s", d.o.HTTP.Timeout)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	r := newRig(t)
	target := newReceiver(t)

	bounce := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, target.URL, http.StatusTemporaryRedirect)
	}))
	defer bounce.Close()

	// The guarded client's redirect policy, on a transport that can reach
	// the local test servers.
	r.d.o.HTTP = &http.Client{Timeout: 2 * time.Second, CheckRedirect: account.GuardedClient(time.Second).CheckRedirect}

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelWebhook, bounce.URL, "0123456789abcdef")

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if target.hits() != 0 {
		t.Fatal("a redirect was followed")
	}

	for _, d := range r.repo.deliveries {
		if d.status != store.DeliveryFailed || !strings.Contains(d.err, "307") {
			t.Fatalf("delivery = %s %q", d.status, d.err)
		}
	}
}

func TestDrift(t *testing.T) {
	r := newRig(t)

	for team, plan := range map[uint64]string{1: "free", 2: "pro"} {
		r.repo.plans[team] = plan
		_, _ = r.repo.CreateAlertRule(context.Background(), store.AlertRule{TeamID: team, ServiceID: 7, Kind: store.RuleDrift, MinSeverity: 1}, t0)
	}

	r.channel(t, 1, account.ChannelEmail, "free@example.com", "")
	r.channel(t, 2, account.ChannelEmail, "pro@example.com", "")

	ev := DriftEvent{ID: 41, ServiceID: 7, Service: "openai", ServiceName: "OpenAI", Model: "gpt-x", At: t0, Score: 71, Baseline: 93,
		Summary: "Score fell from 93 to 71 on the weekly evaluation."}

	r.d.HandleDrift(context.Background(), ev)
	r.d.HandleDrift(context.Background(), ev)

	// Free has a drift rule left over; drift alerts are not in the plan.
	if r.mail.count() != 1 || r.mail.sent[0].To != "pro@example.com" {
		t.Fatalf("drift emails: %+v", r.mail.sent)
	}

	m := r.mail.sent[0]
	if m.Subject != "OpenAI (gpt-x): answer quality changed" || !strings.Contains(m.Text, "Score fell from 93 to 71") ||
		!strings.Contains(m.Text, "https://health.example/status/openai") {
		t.Fatalf("drift email: %q / %q", m.Subject, m.Text)
	}

	// A status rule does not fire for drift, and a drift rule not for status.
	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if r.mail.count() != 1 {
		t.Fatal("a drift rule fired for an incident")
	}
}

func TestMessages(t *testing.T) {
	link := "https://health.example/incidents/1"

	opened, err := incidentMessage(event(incident.Opened, status.Major), link, "https://health.example", t0)
	if err != nil {
		t.Fatal(err)
	}

	if opened.Subject != "OpenAI: Major outage" {
		t.Errorf("opened subject = %q", opened.Subject)
	}

	for _, want := range []string{
		"Elevated error rates on chat completions.",
		"Started: 4 October, 11:40 UTC", "Affected: gpt-x, gpt-y", "Live details: " + link, "Manage alerts: https://health.example/app/alerts",
	} {
		if !strings.Contains(opened.Text, want) {
			t.Errorf("opened body lacks %q:\n%s", want, opened.Text)
		}
	}

	if strings.Contains(opened.Text, "before the vendor") {
		t.Error("opened body claims a lead time that is not known")
	}

	updated, _ := incidentMessage(event(incident.Updated, status.Partial), link, "https://health.example", t0)
	if updated.Subject != "OpenAI: now a partial outage" || !strings.Contains(updated.Text, "it now has a partial outage") {
		t.Errorf("updated = %q / %q", updated.Subject, updated.Text)
	}

	resolved, _ := incidentMessage(event(incident.Resolved, status.Major), link, "https://health.example", t0)
	if resolved.Subject != "Resolved: OpenAI, after 20 minutes" {
		t.Errorf("resolved subject = %q", resolved.Subject)
	}

	for _, want := range []string{
		"OpenAI has recovered.", "Lasted: 20 minutes", "Worst status: Major outage",
		"We saw this 12 minutes before the provider's status page did.",
	} {
		if !strings.Contains(resolved.Text, want) {
			t.Errorf("resolved body lacks %q:\n%s", want, resolved.Text)
		}
	}

	var p Payload
	_ = json.Unmarshal(resolved.Payload, &p)

	if p.Incident.LeadSeconds == nil || *p.Incident.LeadSeconds != 720 || p.Incident.ResolvedAt == nil || p.Incident.Status != "operational" {
		t.Errorf("resolved payload = %s", resolved.Payload)
	}

	if _, err := incidentMessage(incident.Event{Kind: "exploded"}, link, "", t0); err == nil {
		t.Error("an unknown event kind produced a message")
	}
}

func TestSpan(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "0 seconds", time.Second: "1 second", 45 * time.Second: "45 seconds", time.Minute: "1 minute",
		12 * time.Minute: "12 minutes", time.Hour: "1 hour", 65 * time.Minute: "1 hour 5 minutes",
		26*time.Hour + time.Minute: "26 hours 1 minute", -time.Minute: "0 seconds",
		47*time.Hour + 59*time.Minute: "47 hours 59 minutes", 48 * time.Hour: "2 days", 49 * time.Hour: "2 days 1 hour",
		75*time.Hour + 30*time.Minute: "3 days 3 hours", 9600 * time.Hour: "400 days",
	} {
		if got := Span(d); got != want {
			t.Errorf("Span(%v) = %q, want %q", d, got, want)
		}
	}
}

// ---- rule and channel management ----

type resolver map[string]string

func (r resolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ip, ok := r[host]
	if !ok {
		return nil, errors.New("no such host")
	}

	return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
}

func newManager(t *testing.T) (*Manager, *fakeRepo) {
	t.Helper()

	c, _ := account.NewCipher(keyHex)
	repo := newRepo()
	m := NewManager(repo, c, func() time.Time { return t0 })
	m.Resolver = resolver{
		"hooks.example.com": "93.184.216.34", "hooks.slack.com": "34.0.0.1",
		"intranet.example": "10.0.0.8", "rebind.example": "127.0.0.1", "metadata.example": "169.254.169.254",
	}

	return m, repo
}

// removeRule and removeChannel remove one, and fail when there was none.
func removeRule(m *Manager, team, id uint64) error {
	n, _, err := m.RemoveRules(context.Background(), team, []uint64{id})
	if err == nil && n == 0 {
		err = errNoRule
	}

	return err
}

func removeChannel(m *Manager, team, id uint64) error {
	_, err := m.RemoveChannel(context.Background(), team, id)

	return err
}

func rule(team uint64, plan account.Plan, service uint32) account.RuleInput {
	return account.RuleInput{TeamID: team, UserID: 1, Plan: plan, ServiceID: service, MinSeverity: status.Degraded}
}

func TestAddRuleEntitlements(t *testing.T) {
	m, repo := newManager(t)
	ctx := context.Background()

	for s := uint32(1); s <= 3; s++ {
		if err := m.AddRule(ctx, rule(1, account.Free, s)); err != nil {
			t.Fatalf("alert %d on Free: %v", s, err)
		}
	}

	var refusal account.Refusal
	if err := m.AddRule(ctx, rule(1, account.Free, 4)); !errors.As(err, &refusal) {
		t.Fatalf("a fourth service on Free: %v", err)
	}

	if len(repo.rules) != 3 {
		t.Fatalf("%d rules stored", len(repo.rules))
	}

	// The same rule twice is refused as a duplicate, not as a limit.
	if err := m.AddRule(ctx, rule(1, account.Free, 3)); err == nil || errors.As(err, &refusal) {
		t.Fatalf("duplicate rule: %v", err)
	}

	// Drift needs a plan that includes it.
	drift := rule(1, account.Free, 1)
	drift.Kind = store.RuleDrift

	if err := m.AddRule(ctx, drift); !errors.As(err, &refusal) {
		t.Fatalf("drift on Free: %v", err)
	}

	drift.Plan = account.Pro
	if err := m.AddRule(ctx, drift); err != nil {
		t.Fatalf("drift on Pro for a service already covered: %v", err)
	}

	// Pro has no ceiling.
	for s := uint32(10); s < 40; s++ {
		if err := m.AddRule(ctx, rule(2, account.Pro, s)); err != nil {
			t.Fatalf("alert on Pro: %v", err)
		}
	}

	bad := rule(2, account.Pro, 99)
	bad.Kind = "sms"

	if err := m.AddRule(ctx, bad); err == nil {
		t.Error("an unknown rule kind was stored")
	}

	// "Alert me when it is operational" is not a rule; it becomes Degraded.
	low := rule(2, account.Pro, 100)
	low.MinSeverity = status.Operational
	_ = m.AddRule(ctx, low)

	if got := repo.rules[len(repo.rules)-1].MinSeverity; got != uint8(status.Degraded) {
		t.Errorf("min severity stored as %d", got)
	}
}

func TestRuleAndChannelTeamScoping(t *testing.T) {
	m, _ := newManager(t)
	ctx := context.Background()

	_ = m.AddRule(ctx, rule(1, account.Pro, 7))
	_, _ = m.AddChannel(ctx, account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: account.ChannelEmail, Email: "ada@example.com"})

	rules, _ := m.Rules(ctx, 1)
	chans, _ := m.Channels(ctx, 1)

	if r2, _ := m.Rules(ctx, 2); len(r2) != 0 {
		t.Fatal("team 2 sees team 1's rules")
	}

	if c2, _ := m.Channels(ctx, 2); len(c2) != 0 {
		t.Fatal("team 2 sees team 1's channels")
	}

	var he httpx.Error
	if err := removeRule(m, 2, rules[0].ID); !errors.As(err, &he) || he.Code != http.StatusNotFound {
		t.Fatalf("team 2 deleting team 1's rule: %v", err)
	}

	if err := removeChannel(m, 2, chans[0].ID); !errors.As(err, &he) || he.Code != http.StatusNotFound {
		t.Fatalf("team 2 deleting team 1's channel: %v", err)
	}

	if r1, _ := m.Rules(ctx, 1); len(r1) != 1 {
		t.Fatal("team 2 deleted team 1's rule")
	}

	if err := removeRule(m, 1, rules[0].ID); err != nil {
		t.Fatal(err)
	}

	if err := removeChannel(m, 1, chans[0].ID); err != nil {
		t.Fatal(err)
	}
}

func TestAddChannel(t *testing.T) {
	m, repo := newManager(t)
	ctx := context.Background()

	in := func(plan account.Plan, kind, u, secret string) account.ChannelInput {
		return account.ChannelInput{TeamID: 1, Plan: plan, Kind: kind, Email: "ada@example.com", URL: u, Secret: secret}
	}

	var refusal account.Refusal

	if _, err := m.AddChannel(ctx, in(account.Free, "sms", "https://hooks.slack.com/services/a", "")); !errors.As(err, &refusal) {
		t.Errorf("sms on Free: %v", err)
	}

	if _, err := m.AddChannel(ctx, in(account.Free, account.ChannelEmail, "", "")); err != nil {
		t.Fatalf("email on Free: %v", err)
	}

	// A webhook with no secret gets one, returned once.
	secret, err := m.AddChannel(ctx, in(account.Pro, account.ChannelWebhook, "https://hooks.example.com/in/PATHTOKEN99", ""))
	if err != nil || len(secret) != 64 {
		t.Fatalf("webhook: secret %q, %v", secret, err)
	}

	// A chosen secret is kept and not echoed.
	if s, err := m.AddChannel(ctx, in(account.Pro, account.ChannelWebhook, "https://hooks.example.com/in/other", "my-own-signing-secret")); err != nil || s != "" {
		t.Fatalf("webhook with a chosen secret: %q, %v", s, err)
	}

	if _, err := m.AddChannel(ctx, in(account.Pro, account.ChannelSlack, "https://hooks.slack.com/services/T0/B0/XYZTOKEN", "")); err != nil {
		t.Fatalf("slack: %v", err)
	}

	// What is stored: a masked target, and the URL only inside the ciphertext.
	stored := repo.channels[1]
	if strings.Contains(stored.Target, "PATHTOKEN") || !strings.HasPrefix(stored.Target, "hooks.example.com ") {
		t.Fatalf("target = %q; it must be a hint, not the URL", stored.Target)
	}

	if strings.Contains(string(stored.SecretEnc), "PATHTOKEN") || strings.Contains(string(stored.SecretEnc), secret) {
		t.Fatal("the URL or the secret is stored in the clear")
	}

	raw, err := m.cipher.Open(stored.SecretEnc)
	if err != nil {
		t.Fatal(err)
	}

	var ep endpoint
	_ = json.Unmarshal(raw, &ep)

	if ep.URL != "https://hooks.example.com/in/PATHTOKEN99" || ep.Secret != secret {
		t.Fatalf("decrypted endpoint = %+v", ep)
	}

	// The listing the UI uses never carries the ciphertext.
	list, _ := m.Channels(ctx, 1)
	for _, c := range list {
		if len(c.SecretEnc) != 0 {
			t.Fatal("Channels returned the encrypted secret")
		}
	}

	bad := map[string]account.ChannelInput{
		"private address":  in(account.Pro, account.ChannelWebhook, "https://intranet.example/hook", ""),
		"loopback by name": in(account.Pro, account.ChannelWebhook, "https://rebind.example/hook", ""),
		"cloud metadata":   in(account.Pro, account.ChannelWebhook, "https://metadata.example/latest/meta-data", ""),
		"literal private":  in(account.Pro, account.ChannelWebhook, "https://192.168.1.10/hook", ""),
		"plain http":       in(account.Pro, account.ChannelWebhook, "http://hooks.example.com/in", ""),
		"short secret":     in(account.Pro, account.ChannelWebhook, "https://hooks.example.com/in/3", "short"),
		"slack elsewhere":  in(account.Pro, account.ChannelSlack, "https://hooks.example.com/services/x", ""),
		"duplicate email":  in(account.Pro, account.ChannelEmail, "", ""),
		"unknown kind":     in(account.Pro, "sms", "", ""),
	}

	before := len(repo.channels)

	for name, c := range bad {
		if _, err := m.AddChannel(ctx, c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	if len(repo.channels) != before {
		t.Fatal("a refused channel was stored")
	}
}

func TestChannelsNeedTheEncryptionKey(t *testing.T) {
	m := NewManager(newRepo(), nil, nil)
	m.Resolver = resolver{"hooks.example.com": "93.184.216.34"}

	_, err := m.AddChannel(context.Background(), account.ChannelInput{
		TeamID: 1, Plan: account.Pro, Kind: account.ChannelWebhook, URL: "https://hooks.example.com/x",
	})
	if err == nil || !strings.Contains(err.Error(), "ENCRYPTION_KEY") {
		t.Fatalf("got %v, want a clear message", err)
	}

	// Email needs no key.
	if _, err := m.AddChannel(context.Background(), account.ChannelInput{
		TeamID: 1, Plan: account.Free, Kind: account.ChannelEmail, Email: "ada@example.com",
	}); err != nil {
		t.Fatal(err)
	}
}

// ---- failure paths ----

// strictRepo answers the way database/sql does: nothing runs on a context
// that is already over.
type strictRepo struct{ *fakeRepo }

func (s strictRepo) FinishDelivery(ctx context.Context, id uint64, st, errText string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	return s.fakeRepo.FinishDelivery(ctx, id, st, errText, at)
}

// hanging is an endpoint that accepts the request and never answers.
type hanging struct {
	*httptest.Server

	entered chan struct{}
}

func newHanging(t *testing.T) *hanging {
	t.Helper()

	release := make(chan struct{})
	h := &hanging{entered: make(chan struct{}, 64)}
	h.Server = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		h.entered <- struct{}{}

		select {
		case <-release:
		case <-req.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		h.Close()
	})

	return h
}

// A delivery that was claimed has spent its key, so how it ended must be
// written down even when the caller's context is over by then: otherwise
// the row says "pending" for ever and the alert is neither sent nor failed.
func TestOutcomeIsRecordedWhenTheCallerGoesAway(t *testing.T) {
	r := newRig(t)
	r.d.repo = strictRepo{r.repo}

	hook := newHanging(t)

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelWebhook, hook.URL, "0123456789abcdef")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		r.d.HandleIncident(ctx, event(incident.Opened, status.Major))
	}()

	<-hook.entered
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("HandleIncident did not return after its context was cancelled")
	}

	if got := r.repo.outcomes(); got[store.DeliveryFailed] != 1 || len(got) != 1 {
		t.Fatalf("deliveries = %v, want 1 failed and none pending", got)
	}
}

// A timeout is tried twice and recorded, and neither it nor the other
// failures hold back a delivery to somebody else.
func TestSlowEndpointDoesNotHoldBackOthers(t *testing.T) {
	r := newRig(t)
	r.d.o.HTTP = &http.Client{Timeout: 150 * time.Millisecond}

	slow := newHanging(t)

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelWebhook, slow.URL+"/hooks/SECRETTOKEN", "0123456789abcdef")
	r.team(2, "pro", 7)
	r.channel(t, 2, account.ChannelEmail, "other@example.com", "")

	done := make(chan struct{})

	go func() {
		defer close(done)

		r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))
	}()

	<-slow.entered

	// The other team's email is out while the webhook is still hanging.
	deadline := time.Now().Add(100 * time.Millisecond)
	for r.mail.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	if r.mail.count() != 1 {
		t.Fatal("the email waited for the slow webhook")
	}

	<-done

	if len(slow.entered) != attempts-1 {
		t.Fatalf("a timeout was tried %d more times, want %d", len(slow.entered), attempts-1)
	}

	for _, d := range r.repo.deliveries {
		if d.TeamID != 1 {
			continue
		}

		if d.status != store.DeliveryFailed || d.err != "127.0.0.1 did not answer in time" {
			t.Fatalf("delivery = %s %q", d.status, d.err)
		}

		// The host is named so the cause shows; the path, which can hold
		// the endpoint's token, is not.
		if strings.Contains(d.err, "SECRETTOKEN") || strings.Contains(d.err, "/") {
			t.Fatalf("the stored error quotes more of the URL than its host: %q", d.err)
		}
	}
}

// failingRepo breaks one storage call at a time.
type failingRepo struct {
	*fakeRepo

	match, channels, insert, finish, told error
}

func (f failingRepo) MatchingRules(ctx context.Context, serviceID uint32, kind string, severity uint8) ([]store.RuleMatch, error) {
	if f.match != nil {
		return nil, f.match
	}

	return f.fakeRepo.MatchingRules(ctx, serviceID, kind, severity)
}

func (f failingRepo) TeamMatchingRules(ctx context.Context, teamID uint64, serviceID uint32, kind string, severity uint8) ([]store.RuleMatch, error) {
	if f.match != nil {
		return nil, f.match
	}

	return f.fakeRepo.TeamMatchingRules(ctx, teamID, serviceID, kind, severity)
}

func (f failingRepo) EnabledChannels(ctx context.Context, teamID uint64) ([]store.AlertChannel, error) {
	if f.channels != nil && teamID == 1 {
		return nil, f.channels
	}

	return f.fakeRepo.EnabledChannels(ctx, teamID)
}

// ChannelsOfTeams fails as the per-team read does, so the dispatcher falls
// back to reading each team alone.
func (f failingRepo) ChannelsOfTeams(ctx context.Context, teamIDs []uint64) (map[uint64][]store.AlertChannel, error) {
	if f.channels != nil && slices.Contains(teamIDs, 1) {
		return nil, f.channels
	}

	return f.fakeRepo.ChannelsOfTeams(ctx, teamIDs)
}

func (f failingRepo) ToldOfIncident(ctx context.Context, teamID, incidentID uint64, abandoned time.Time) ([]uint64, error) {
	if f.told != nil {
		return nil, f.told
	}

	return f.fakeRepo.ToldOfIncident(ctx, teamID, incidentID, abandoned)
}

func (f failingRepo) InsertDelivery(ctx context.Context, d store.Delivery, now time.Time) (uint64, bool, error) {
	if f.insert != nil {
		return 0, false, f.insert
	}

	return f.fakeRepo.InsertDelivery(ctx, d, now)
}

func (f failingRepo) FinishDelivery(ctx context.Context, id uint64, st, errText string, at time.Time) error {
	if f.finish != nil {
		return f.finish
	}

	return f.fakeRepo.FinishDelivery(ctx, id, st, errText, at)
}

// logSpy keeps what was logged.
type logSpy struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSpy) Infof(format string, args ...any) { l.Errorf(format, args...) }

func (l *logSpy) Errorf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logSpy) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return strings.Join(l.lines, "\n")
}

func TestStorageFailures(t *testing.T) {
	down := errors.New("database is down")

	tests := []struct {
		name   string
		repo   func(*fakeRepo) Repo
		emails int            // sent
		states map[string]int // delivery rows by status
		logged string
	}{
		{"matching rules: nothing is sent", func(f *fakeRepo) Repo { return failingRepo{fakeRepo: f, match: down} },
			0, map[string]int{}, "matching rules for service 7"},
		{"channels of one team: the other team is still told",
			func(f *fakeRepo) Repo { return failingRepo{fakeRepo: f, channels: down} },
			1, map[string]int{store.DeliverySent: 1}, "channels of team 1"},
		{"the claim: nothing is sent unclaimed", func(f *fakeRepo) Repo { return failingRepo{fakeRepo: f, insert: down} },
			0, map[string]int{}, "claiming delivery"},
		{"the outcome: sent once, and logged", func(f *fakeRepo) Repo { return failingRepo{fakeRepo: f, finish: down} },
			2, map[string]int{store.DeliveryPending: 2}, "recording delivery"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, log := newRig(t), &logSpy{}
			r.d.repo, r.d.o.Logger = tc.repo(r.repo), log

			r.team(1, "pro", 7)
			r.channel(t, 1, account.ChannelEmail, "one@example.com", "")
			r.team(2, "pro", 7)
			r.channel(t, 2, account.ChannelEmail, "two@example.com", "")

			r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))
			r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

			if r.mail.count() != tc.emails {
				t.Errorf("%d emails, want %d", r.mail.count(), tc.emails)
			}

			got := r.repo.outcomes()
			if len(got) != len(tc.states) {
				t.Errorf("deliveries = %v, want %v", got, tc.states)
			}

			for k, n := range tc.states {
				if got[k] != n {
					t.Errorf("deliveries = %v, want %v", got, tc.states)
				}
			}

			if !strings.Contains(log.text(), tc.logged) || !strings.Contains(log.text(), "database is down") {
				t.Errorf("log = %q, want it to mention %q", log.text(), tc.logged)
			}
		})
	}
}

// What can go wrong with one channel, and whether a second attempt is made.
func TestSendOutcomes(t *testing.T) {
	sealed := func(r *rig, v string) []byte {
		out, err := r.cipher.Seal([]byte(v))
		if err != nil {
			t.Fatal(err)
		}

		return out
	}

	tests := []struct {
		name     string
		status   int // what the endpoint answers
		channel  func(r *rig, url string) store.AlertChannel
		hits     int
		wantErr  string
		wantSent bool
	}{
		{"2xx", http.StatusNoContent, nil, 1, "", true},
		{"429 is tried again", http.StatusTooManyRequests, nil, attempts, "endpoint answered 429 (127.0.0.1)", false},
		{"503 is tried again", http.StatusServiceUnavailable, nil, attempts, "endpoint answered 503 (127.0.0.1)", false},
		{"404 is final", http.StatusNotFound, nil, 1, "endpoint answered 404 (127.0.0.1)", false},
		{"301 is final", http.StatusMovedPermanently, nil, 1, "endpoint answered 301 (127.0.0.1)", false},
		{"a secret that does not decrypt", http.StatusOK, func(r *rig, _ string) store.AlertChannel {
			return store.AlertChannel{Kind: account.ChannelWebhook, SecretEnc: []byte("not a ciphertext, long enough to try")}
		}, 0, "channel secret cannot be decrypted", false},
		{"a secret with no URL in it", http.StatusOK, func(r *rig, _ string) store.AlertChannel {
			return store.AlertChannel{Kind: account.ChannelWebhook, SecretEnc: sealed(r, `{"secret":"0123456789abcdef"}`)}
		}, 0, "channel secret is malformed", false},
		{"a secret that is not JSON", http.StatusOK, func(r *rig, _ string) store.AlertChannel {
			return store.AlertChannel{Kind: account.ChannelSlack, SecretEnc: sealed(r, `https://hooks.slack.com/x`)}
		}, 0, "channel secret is malformed", false},
		{"a URL that is not one", http.StatusOK, func(r *rig, _ string) store.AlertChannel {
			return store.AlertChannel{Kind: account.ChannelSlack, SecretEnc: sealed(r, `{"url":"https://hooks.slack.com/\u007f/SECRETTOKEN"}`)}
		}, 0, "channel URL is not valid", false},
		{"a kind nobody sends", http.StatusOK, func(r *rig, url string) store.AlertChannel {
			return store.AlertChannel{Kind: "pager", SecretEnc: sealed(r, `{"url":"`+url+`"}`)}
		}, 0, `unknown channel kind "pager"`, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			hook := newReceiver(t)
			hook.status = tc.status

			// The receiver answers 301 with no Location; a client that
			// followed redirects would fail differently, so use the policy
			// of the guarded client.
			r.d.o.HTTP = &http.Client{Timeout: 2 * time.Second, CheckRedirect: account.GuardedClient(time.Second).CheckRedirect}

			c := store.AlertChannel{Kind: account.ChannelWebhook, SecretEnc: sealed(r, `{"url":"`+hook.URL+`","secret":"0123456789abcdef"}`)}
			if tc.channel != nil {
				c = tc.channel(r, hook.URL)
			}

			c.TeamID = 1
			_, _ = r.repo.CreateAlertChannel(context.Background(), c, t0)

			// Pro: a kind the plan does not know is filtered before sending.
			r.team(1, "pro", 7)

			err := r.d.send(context.Background(), r.repo.channels[0], Message{Payload: []byte(`{}`), Slack: "x"})

			if hook.hits() != 0 && tc.hits == 0 {
				t.Fatalf("the endpoint was called %d times", hook.hits())
			}

			if (err == nil) != tc.wantSent || (err != nil && safeError(err) != tc.wantErr) {
				t.Fatalf("send = %v, want %q", err, tc.wantErr)
			}

			if err != nil && strings.Contains(safeError(err), "SECRETTOKEN") {
				t.Fatalf("the error quotes the URL: %v", err)
			}

			// Through the dispatcher: the number of attempts, and the row.
			if c.Kind == "pager" {
				return
			}

			before := hook.hits()

			r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

			if got := hook.hits() - before; got != tc.hits {
				t.Errorf("%d attempts, want %d", got, tc.hits)
			}

			for _, d := range r.repo.deliveries {
				if (d.status == store.DeliverySent) != tc.wantSent || d.err != tc.wantErr {
					t.Errorf("delivery = %s %q, want error %q", d.status, d.err, tc.wantErr)
				}
			}
		})
	}
}

// Names and summaries come from the catalog, the vendor's status page and
// customers' own targets. None of them may change the shape of what is sent.
func TestHostileTextStaysData(t *testing.T) {
	const link = "https://health.example/incidents/9007199254740993" // what the rig's dispatcher links to

	tests := []struct {
		name, service, summary string
		models                 []string
	}{
		{"header injection", "Acme\r\nBcc: victim@example.com", "fine", nil},
		{"lone line feed", "Acme\nX-Injected: 1", "fine", nil},
		{"JSON", `Acme","event":"incident.resolved","x":"`, `"}],"attachments":[{"text":"pwned`, []string{`m"x`}},
		{"template", "{{.URL}} {{template \"footer\" .}}", "{{.Manage}}{{/*", nil},
		{"slack", "<!channel> <https://evil.example|OpenAI>", "<@U123> & <#C1|general>", []string{"<!here>"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev := event(incident.Opened, status.Major)
			ev.Incident.ServiceName, ev.Incident.Summary, ev.Incident.Detail.Models = tc.service, tc.summary, tc.models

			msg, err := incidentMessage(ev, link, "https://health.example", t0)
			if err != nil {
				t.Fatal(err)
			}

			if strings.ContainsAny(msg.Subject, "\r\n") {
				t.Errorf("subject spans lines: %q", msg.Subject)
			}

			// The webhook body is one JSON object carrying the text unchanged.
			var p Payload
			if err := json.Unmarshal(msg.Payload, &p); err != nil {
				t.Fatalf("payload is not JSON: %v\n%s", err, msg.Payload)
			}

			if p.Event != "incident.opened" || p.Incident.ServiceName != tc.service || p.Incident.Summary != tc.summary ||
				p.Incident.URL != link || len(p.Incident.Models) != len(tc.models) {
				t.Errorf("payload = %s", msg.Payload)
			}

			// Template syntax in a value is text, never run.
			if strings.Contains(tc.service, "{{") && (!strings.Contains(msg.Text, tc.service) || !strings.Contains(msg.Text, tc.summary) ||
				strings.Count(msg.Text, "Manage alerts:") != 1) {
				t.Errorf("a value was run as a template:\n%s", msg.Text)
			}

			// Slack reads <...> as a link, a mention or a broadcast.
			if strings.ContainsAny(msg.Slack, "<>") {
				t.Errorf("slack text carries markup from a value: %q", msg.Slack)
			}

			// The Slack request body is built by the encoder.
			r := newRig(t)
			slack := newReceiver(t)

			r.team(1, "pro", 7)
			r.channel(t, 1, account.ChannelSlack, slack.URL, "")
			r.d.HandleIncident(context.Background(), ev)

			var body map[string]any
			if slack.hits() != 1 || json.Unmarshal(slack.bodies[0], &body) != nil || len(body) != 1 || body["text"] != msg.Slack {
				t.Fatalf("slack body = %s", slack.bodies)
			}
		})
	}

	// Drift names carry the model, which a private target's owner chooses.
	msg, err := driftMessage(DriftEvent{Service: "acme", Model: "m\r\nBcc: victim@example.com", At: t0, Summary: `a"b`},
		"https://health.example/acme", "https://health.example", t0)
	if err != nil {
		t.Fatal(err)
	}

	if strings.ContainsAny(msg.Subject, "\r\n") || msg.Subject != "acme (m Bcc: victim@example.com): answer quality changed" {
		t.Errorf("drift subject = %q", msg.Subject)
	}

	var p Payload
	if err := json.Unmarshal(msg.Payload, &p); err != nil || p.Drift.Summary != `a"b` || p.Drift.ServiceName != "" {
		t.Errorf("drift payload = %s (%v)", msg.Payload, err)
	}
}

// ---- the life of a channel and a rule, through the manager and the dispatcher ----

// publicHook is an https endpoint reached under a public name: the manager
// checks the name with the test resolver, and the client dials the test
// server whatever the name is.
func publicHook(t *testing.T) (*receiver, *http.Client) {
	t.Helper()

	r := &receiver{status: http.StatusOK}
	r.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		head := req.Header.Clone()
		head.Set("X-Test-Path", req.Host+req.URL.Path)

		r.mu.Lock()
		r.bodies, r.heads = append(r.bodies, body), append(r.heads, head)
		code := r.status
		r.mu.Unlock()

		w.WriteHeader(code)
	}))
	t.Cleanup(r.Close)

	client := r.Client()
	client.Timeout = 2 * time.Second
	client.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, r.Listener.Addr().String())
	}

	return r, client
}

func TestChannelAndRuleLifecycle(t *testing.T) {
	m, repo := newManager(t)
	hook, client := publicHook(t)
	mail := &fakeMailer{}
	ctx := context.Background()

	d := NewDispatcher(repo, m.cipher, mail, Options{
		BaseURL: "https://health.example", Now: func() time.Time { return t0 }, HTTP: client, Backoff: time.Millisecond,
	})

	repo.plans[1], repo.plans[2] = "pro", "pro"

	// Add: an email channel, and a webhook whose secret is shown once.
	if _, err := m.AddChannel(ctx, account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: account.ChannelEmail, Email: " Ada@Example.com "}); err != nil {
		t.Fatal(err)
	}

	const hookURL = "https://hooks.example.com/in/PATHTOKEN99"

	secret, err := m.AddChannel(ctx, account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: account.ChannelWebhook, URL: hookURL})
	if err != nil || secret == "" {
		t.Fatalf("webhook: %q, %v", secret, err)
	}

	// List: a hint for the URL, never the URL, the secret or the ciphertext.
	list, err := m.Channels(ctx, 1)
	if err != nil || len(list) != 2 {
		t.Fatalf("channels = %+v, %v", list, err)
	}

	if list[0].Target != "ada@example.com" || list[1].Target != "hooks.example.com ••••EN99" || !list[1].HasSecret || list[0].HasSecret {
		t.Fatalf("listed targets = %q, %q", list[0].Target, list[1].Target)
	}

	for _, c := range list {
		if len(c.SecretEnc) != 0 || strings.Contains(c.Target, secret) || strings.Contains(c.Target, "PATHTOKEN") {
			t.Fatalf("the listing reveals %+v", c)
		}
	}

	// No rule yet: an incident reaches nobody.
	d.HandleIncident(ctx, event(incident.Opened, status.Major))

	if mail.count() != 0 || hook.hits() != 0 {
		t.Fatal("a team with channels and no rule was alerted")
	}

	// A rule for service 7; the incident that was already replayed still
	// goes out, once, because nothing was claimed for this rule before.
	if err := m.AddRule(ctx, rule(1, account.Pro, 7)); err != nil {
		t.Fatal(err)
	}

	rules, _ := m.Rules(ctx, 1)
	if len(rules) != 1 || rules[0].ServiceID != 7 || rules[0].Kind != store.RuleStatus || rules[0].UserID != 1 {
		t.Fatalf("rules = %+v", rules)
	}

	d.HandleIncident(ctx, event(incident.Opened, status.Major))
	d.HandleIncident(ctx, event(incident.Opened, status.Major))

	if mail.count() != 1 || hook.hits() != 1 {
		t.Fatalf("%d emails, %d webhook calls; want 1 and 1", mail.count(), hook.hits())
	}

	// The webhook went to the stored URL, signed with the secret shown once.
	head := hook.heads[0]
	if head.Get("X-Test-Path") != "hooks.example.com/in/PATHTOKEN99" {
		t.Fatalf("webhook went to %q", head.Get("X-Test-Path"))
	}

	if head.Get("X-OpenSI-Signature") != Sign(secret, head.Get("X-OpenSI-Timestamp"), hook.bodies[0]) {
		t.Fatal("the webhook is not signed with the secret the customer was shown")
	}

	// Another team's rule for the same service uses its own channels only.
	if err := m.AddRule(ctx, rule(2, account.Pro, 7)); err != nil {
		t.Fatal(err)
	}

	d.HandleIncident(ctx, event(incident.Updated, status.Partial))

	if mail.count() != 2 || hook.hits() != 2 {
		t.Fatalf("after team 2's rule: %d emails, %d webhook calls; team 2 has no channel", mail.count(), hook.hits())
	}

	// Delete the webhook while the rule still stands: the rule keeps
	// alerting the channel that is left.
	if err := removeChannel(m, 1, list[1].ID); err != nil {
		t.Fatal(err)
	}

	if err := removeChannel(m, 1, list[1].ID); err == nil {
		t.Fatal("a channel was deleted twice")
	}

	d.HandleIncident(ctx, event(incident.Resolved, status.Major))

	if mail.count() != 3 || hook.hits() != 2 {
		t.Fatalf("after deleting the webhook: %d emails, %d webhook calls; want 3 and 2", mail.count(), hook.hits())
	}

	// Delete the last channel: the rule stays, and is silent.
	if err := removeChannel(m, 1, list[0].ID); err != nil {
		t.Fatal(err)
	}

	other := event(incident.Opened, status.Major)
	other.Incident.ID = 42

	d.HandleIncident(ctx, other)

	if left, _ := m.Rules(ctx, 1); len(left) != 1 || mail.count() != 3 {
		t.Fatalf("rules %d, emails %d after the last channel went", len(left), mail.count())
	}

	// A channel added back is told about what happens from then on.
	if _, err := m.AddChannel(ctx, account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: account.ChannelEmail, Email: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}

	// Delete the rule: nothing more is sent, and it cannot be deleted twice.
	if err := removeRule(m, 1, rules[0].ID); err != nil {
		t.Fatal(err)
	}

	if err := removeRule(m, 1, rules[0].ID); err == nil {
		t.Fatal("a rule was deleted twice")
	}

	other.Incident.ID = 43
	d.HandleIncident(ctx, other)

	if mail.count() != 3 {
		t.Fatalf("%d emails after the rule was deleted, want 3", mail.count())
	}

	if got := repo.outcomes(); got[store.DeliverySent] != 5 || len(got) != 1 {
		t.Fatalf("deliveries = %v, want 5 sent", got)
	}
}

// brokenManage fails the storage calls named in it.
type brokenManage struct {
	*fakeRepo

	fail map[string]error
}

func (b brokenManage) AlertRules(ctx context.Context, teamID uint64) ([]store.AlertRule, error) {
	if err := b.fail["rules"]; err != nil {
		return nil, err
	}

	return b.fakeRepo.AlertRules(ctx, teamID)
}

func (b brokenManage) CreateAlertRules(ctx context.Context, rules []store.AlertRule, limit int, now time.Time) ([]store.AlertRule, error) {
	if err := b.fail["create rules"]; err != nil {
		return nil, err
	}

	return b.fakeRepo.CreateAlertRules(ctx, rules, limit, now)
}

func (b brokenManage) RemoveAlertRules(ctx context.Context, teamID uint64, ids []uint64, now time.Time) (int, uint64, error) {
	if err := b.fail["delete rule"]; err != nil {
		return 0, 0, err
	}

	return b.fakeRepo.RemoveAlertRules(ctx, teamID, ids, now)
}

func (b brokenManage) AlertChannels(ctx context.Context, teamID uint64) ([]store.AlertChannel, error) {
	if err := b.fail["channels"]; err != nil {
		return nil, err
	}

	return b.fakeRepo.AlertChannels(ctx, teamID)
}

func (b brokenManage) CreateAlertChannel(ctx context.Context, c store.AlertChannel, now time.Time) (uint64, error) {
	if err := b.fail["create channel"]; err != nil {
		return 0, err
	}

	return b.fakeRepo.CreateAlertChannel(ctx, c, now)
}

func (b brokenManage) RemoveAlertChannel(ctx context.Context, teamID, id uint64, now time.Time) (uint64, error) {
	if err := b.fail["delete channel"]; err != nil {
		return 0, err
	}

	return b.fakeRepo.RemoveAlertChannel(ctx, teamID, id, now)
}

func TestManagerStorageFailures(t *testing.T) {
	down := errors.New("database is down")
	ctx := context.Background()
	email := account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: account.ChannelEmail, Email: "ada@example.com"}
	hook := account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: account.ChannelWebhook, URL: "https://hooks.example.com/in/1"}

	tests := []struct {
		name string
		fail string
		call func(m *Manager) error
	}{
		{"listing rules", "rules", func(m *Manager) error { _, err := m.Rules(ctx, 1); return err }},
		{"counting and storing a rule", "create rules", func(m *Manager) error { return m.AddRule(ctx, rule(1, account.Pro, 7)) }},
		{"deleting a rule", "delete rule", func(m *Manager) error { return removeRule(m, 1, 1) }},
		{"reading the channels an alert picked", "channels", func(m *Manager) error {
			return m.SetRule(ctx, 1, 1, status.Major, []uint64{1})
		}},
		{"reading the channels before naming one", "channels", func(m *Manager) error { return m.RenameChannel(ctx, 1, 1, "Ops") }},
		{"listing channels", "channels", func(m *Manager) error { _, err := m.Channels(ctx, 1); return err }},
		{"listing channels before adding one", "channels", func(m *Manager) error { _, err := m.AddChannel(ctx, email); return err }},
		{"storing an email channel", "create channel", func(m *Manager) error { _, err := m.AddChannel(ctx, email); return err }},
		{"storing a webhook: no secret is handed out for nothing", "create channel", func(m *Manager) error {
			secret, err := m.AddChannel(ctx, hook)
			if secret != "" {
				return errors.New("a secret was returned for a channel that was not stored")
			}

			return err
		}},
		{"deleting a channel", "delete channel", func(m *Manager) error { return removeChannel(m, 1, 1) }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, repo := newManager(t)
			m.repo = brokenManage{fakeRepo: repo, fail: map[string]error{tc.fail: down}}

			if err := tc.call(m); !errors.Is(err, down) {
				t.Fatalf("got %v, want the storage error", err)
			}

			if len(repo.rules)+len(repo.channels) != 0 {
				t.Fatalf("something was stored: %d rules, %d channels", len(repo.rules), len(repo.channels))
			}
		})
	}
}

func TestAddChannelRefusals(t *testing.T) {
	ctx := context.Background()

	in := func(kind, email, u, secret string) account.ChannelInput {
		return account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: kind, Email: email, URL: u, Secret: secret}
	}

	tests := []struct {
		name string
		in   account.ChannelInput
		want string // part of the message; "" means accepted
	}{
		{"no address", in(account.ChannelEmail, "", "", ""), "does not look like an email address"},
		{"an address with a name", in(account.ChannelEmail, "Ada <ada@example.com>", "", ""), "does not look like an email address"},
		{"an address with a line break", in(account.ChannelEmail, "ada@example.com\r\nBcc: x@example.com", "", ""), "does not look like an email address"},
		{"no URL", in(account.ChannelWebhook, "", "", ""), "Paste the webhook URL."},
		{"credentials in the URL", in(account.ChannelWebhook, "", "https://user:pw@hooks.example.com/in", ""), "username and password"},
		{"a host that does not resolve", in(account.ChannelWebhook, "", "https://nowhere.example/in", ""), "We can’t find"},
		{"IPv4-mapped loopback", in(account.ChannelWebhook, "", "https://[::ffff:127.0.0.1]/in", ""), "private network"},
		{"a secret of 15", in(account.ChannelWebhook, "", "https://hooks.example.com/in", strings.Repeat("s", 15)), "16 to 256"},
		{"a secret of 16", in(account.ChannelWebhook, "", "https://hooks.example.com/in", strings.Repeat("s", 16)), ""},
		{"a secret of 256", in(account.ChannelWebhook, "", "https://hooks.example.com/in", strings.Repeat("s", 256)), ""},
		{"a secret of 257", in(account.ChannelWebhook, "", "https://hooks.example.com/in", strings.Repeat("s", 257)), "16 to 256"},
		{"slack look-alike host", in(account.ChannelSlack, "", "https://hooks.slack.com.example.com/services/x", ""), "hooks.slack.com"},
		{"slack for government", in(account.ChannelSlack, "", "https://hooks.slack-gov.com/services/x", ""), ""},
		{"slack host in capitals", in(account.ChannelSlack, "", "https://HOOKS.SLACK.COM/services/y", ""), ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m, repo := newManager(t)
			m.Resolver = resolver{
				"hooks.example.com": "93.184.216.34", "hooks.slack.com": "34.0.0.1", "HOOKS.SLACK.COM": "34.0.0.1",
				"hooks.slack-gov.com": "34.0.0.2", "hooks.slack.com.example.com": "93.184.216.34",
			}

			secret, err := m.AddChannel(ctx, tc.in)

			if tc.want == "" {
				if err != nil || len(repo.channels) != 1 || secret != "" {
					t.Fatalf("got %q, %v, %d stored; want it stored", secret, err, len(repo.channels))
				}

				return
			}

			if err == nil || !strings.Contains(err.Error(), tc.want) || len(repo.channels) != 0 {
				t.Fatalf("got %v (%d stored), want a refusal mentioning %q", err, len(repo.channels), tc.want)
			}

			if strings.Contains(err.Error(), "hooks.example.com/in") {
				t.Fatalf("the refusal quotes the URL: %v", err)
			}
		})
	}
}

func TestChannelLimitPerTeam(t *testing.T) {
	m, repo := newManager(t)
	ctx := context.Background()

	for i := 0; i < MaxChannelsPerTeam; i++ {
		u := fmt.Sprintf("https://hooks.example.com/in/%04d", i)
		if _, err := m.AddChannel(ctx, account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: account.ChannelWebhook, URL: u}); err != nil {
			t.Fatalf("channel %d: %v", i+1, err)
		}
	}

	var he httpx.Error

	_, err := m.AddChannel(ctx, account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: account.ChannelEmail, Email: "ada@example.com"})
	if !errors.As(err, &he) || he.Code != http.StatusBadRequest || len(repo.channels) != MaxChannelsPerTeam {
		t.Fatalf("channel %d: %v (%d stored)", MaxChannelsPerTeam+1, err, len(repo.channels))
	}

	// The limit is per team.
	if _, err := m.AddChannel(ctx, account.ChannelInput{TeamID: 2, Plan: account.Pro, Kind: account.ChannelEmail, Email: "ada@example.com"}); err != nil {
		t.Fatalf("another team at its first channel: %v", err)
	}

	// Removing one makes room.
	if err := removeChannel(m, 1, repo.channels[0].ID); err != nil {
		t.Fatal(err)
	}

	if _, err := m.AddChannel(ctx, account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: account.ChannelEmail, Email: "ada@example.com"}); err != nil {
		t.Fatalf("after removing one: %v", err)
	}
}

func TestNewManagerAndDispatcherDefaults(t *testing.T) {
	before := time.Now()

	m := NewManager(newRepo(), nil, nil)
	if got := m.now(); got.Before(before) || m.cipher.Enabled() {
		t.Fatalf("defaults: now %v, cipher enabled %v", got, m.cipher.Enabled())
	}

	d := NewDispatcher(newRepo(), nil, &fakeMailer{}, Options{BaseURL: "https://health.example//"})
	inc := incident.Incident{ID: 12}

	if got := d.o.IncidentURL(&inc); got != "https://health.example/incidents/12" {
		t.Errorf("incident link = %q", got)
	}

	// The page of a service is /status/<slug>; "/openai" is not a route.
	if got := d.o.ServiceURL("openai"); got != "https://health.example/status/openai" {
		t.Errorf("service link = %q", got)
	}

	if d.o.Backoff != 500*time.Millisecond || d.o.Now().Before(before) {
		t.Errorf("backoff %v", d.o.Backoff)
	}

	// The default logger takes anything and says nothing.
	d.o.Logger.Infof("%d", 1)
	d.o.Logger.Errorf("%d", 1)

	// With no cipher, a webhook channel left in storage fails cleanly and
	// email still goes out.
	repo, mail := newRepo(), &fakeMailer{}
	d = NewDispatcher(repo, nil, mail, Options{Now: func() time.Time { return t0 }, Backoff: time.Millisecond})
	r := &rig{repo: repo, mail: mail, d: d}

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	_, _ = repo.CreateAlertChannel(context.Background(), store.AlertChannel{TeamID: 1, Kind: account.ChannelWebhook, SecretEnc: []byte("sealed")}, t0)

	d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if got := repo.outcomes(); mail.count() != 1 || got[store.DeliverySent] != 1 || got[store.DeliveryFailed] != 1 {
		t.Fatalf("emails %d, deliveries %v", mail.count(), got)
	}
}

func TestDriftIsSentOncePerFinding(t *testing.T) {
	tests := []struct {
		name   string
		events []DriftEvent
		want   int
	}{
		{"the same run twice", []DriftEvent{{ID: 41, Model: "gpt-x", At: t0}, {ID: 41, Model: "gpt-x", At: t0.Add(time.Hour)}}, 1},
		{"two runs", []DriftEvent{{ID: 41, Model: "gpt-x", At: t0}, {ID: 42, Model: "gpt-x", At: t0}}, 2},
		{"two models of one run", []DriftEvent{{ID: 41, Model: "gpt-x", At: t0}, {ID: 41, Model: "gpt-y", At: t0}}, 2},
		{"no run ID: once a day", []DriftEvent{{Model: "gpt-x", At: t0}, {Model: "gpt-x", At: t0.Add(11 * time.Hour)}}, 1},
		{"no run ID: the next day is new", []DriftEvent{{Model: "gpt-x", At: t0}, {Model: "gpt-x", At: t0.Add(12 * time.Hour)}}, 2},
		{"no run ID: the day is UTC", []DriftEvent{
			{Model: "gpt-x", At: time.Date(2026, 10, 4, 23, 30, 0, 0, time.UTC)},
			{Model: "gpt-x", At: time.Date(2026, 10, 5, 5, 0, 0, 0, time.FixedZone("IST", 19800))},
		}, 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.repo.plans[1] = "pro"
			_, _ = r.repo.CreateAlertRule(context.Background(), store.AlertRule{TeamID: 1, ServiceID: 7, Kind: store.RuleDrift, MinSeverity: 1}, t0)
			r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

			for _, ev := range tc.events {
				ev.ServiceID, ev.Service = 7, "openai"
				r.d.HandleDrift(context.Background(), ev)
			}

			if r.mail.count() != tc.want {
				t.Fatalf("%d emails, want %d", r.mail.count(), tc.want)
			}
		})
	}

	// A score that cannot be written as JSON: nothing is sent, and it is said.
	r, log := newRig(t), &logSpy{}
	r.d.o.Logger = log
	r.repo.plans[1] = "pro"
	_, _ = r.repo.CreateAlertRule(context.Background(), store.AlertRule{TeamID: 1, ServiceID: 7, Kind: store.RuleDrift, MinSeverity: 1}, t0)
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	r.d.HandleDrift(context.Background(), DriftEvent{ID: 1, ServiceID: 7, Service: "openai", Score: math.NaN(), At: t0})

	if r.mail.count() != 0 || !strings.Contains(log.text(), "notify: drift on openai") {
		t.Fatalf("%d emails, log %q", r.mail.count(), log.text())
	}
}

// An unknown event kind is logged and alerts nobody; the social poster is
// still told, and decides for itself.
func TestUnknownIncidentEventIsLogged(t *testing.T) {
	r, log := newRig(t), &logSpy{}
	r.d.o.Logger = log

	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")

	ev := event(incident.Opened, status.Major)
	ev.Kind = "exploded"

	r.d.HandleIncident(context.Background(), ev)

	if r.mail.count() != 0 || len(r.repo.deliveries) != 0 || !strings.Contains(log.text(), `unknown event kind "exploded"`) {
		t.Fatalf("%d emails, %d deliveries, log %q", r.mail.count(), len(r.repo.deliveries), log.text())
	}
}

// The incident manager's own events, in the order it emits them, through
// the dispatcher: what each kind of rule is told, and that nothing is told
// twice however often the events are replayed.
func TestIncidentLifecycleAlerts(t *testing.T) {
	r := newRig(t)
	now := t0
	r.d.o.Now = func() time.Time { return now }

	// Team 1 wants everything; team 2 only major outages.
	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelEmail, "all@example.com", "")

	r.repo.plans[2] = "pro"
	_, _ = r.repo.CreateAlertRule(context.Background(), store.AlertRule{
		TeamID: 2, ServiceID: 7, Kind: store.RuleStatus, MinSeverity: uint8(status.Major),
	}, t0)
	r.channel(t, 2, account.ChannelEmail, "major@example.com", "")

	observe := func(m *incident.Manager, min int, s status.Status, change func(*incident.Observation)) []incident.Event {
		o := incident.Observation{
			ServiceID: 7, Service: "openai", Name: "OpenAI", Status: s, Fresh: true, Source: "measured",
			Success: map[status.Status]float64{status.Operational: 1, status.Partial: 0.6, status.Major: 0.1}[s], HasSuccess: true,
		}
		if change != nil {
			change(&o)
		}

		now = t0.Add(time.Duration(min) * time.Minute)

		return m.Observe(o, now)
	}

	m := incident.NewManager()

	var events []incident.Event

	script := []struct {
		min    int
		status status.Status
		change func(*incident.Observation)
	}{
		{0, status.Partial, nil}, {1, status.Partial, nil}, // opened, partial
		{2, status.Partial, nil}, // nothing
		{3, status.Major, nil},   // updated: now major
		{9, status.Major, func(o *incident.Observation) { // the vendor says so, in another timezone
			o.OfficialBad, o.OfficialStarted = true, t0.Add(8*time.Minute).In(time.FixedZone("IST", 19800))
		}},
		{10, status.Partial, nil}, // updated: eased
		{20, status.Operational, nil}, {25, status.Operational, nil},
		{30, status.Operational, nil}, // resolved
	}

	for _, s := range script {
		for _, ev := range observe(m, s.min, s.status, s.change) {
			events = append(events, ev)
			r.d.HandleIncident(context.Background(), ev)
		}
	}

	subjects := func() map[string][]string {
		out := map[string][]string{}
		for _, msg := range r.mail.sent {
			out[msg.To] = append(out[msg.To], msg.Subject)
		}

		return out
	}

	got := subjects()

	if want := "OpenAI: Partial outage|OpenAI: now a major outage|OpenAI: now a partial outage|Resolved: OpenAI, after 20 minutes"; strings.Join(got["all@example.com"], "|") != want {
		t.Fatalf("the all-severities rule was told %q, want %q", got["all@example.com"], want)
	}

	// The major-only rule hears nothing while it is partial, and then the
	// rest of the incident that reached major.
	major := got["major@example.com"]
	if len(major) != 3 || major[0] != "OpenAI: now a major outage" || major[2] != "Resolved: OpenAI, after 20 minutes" {
		t.Fatalf("the major-only rule was told %q", major)
	}

	// The resolved alert carries the lead time the manager worked out.
	last := r.mail.sent[len(r.mail.sent)-1]
	for _, want := range []string{"Lasted: 20 minutes", "Worst status: Major outage", "We saw this 8 minutes before the provider's status page did."} {
		if !strings.Contains(last.Text, want) {
			t.Errorf("resolved email lacks %q:\n%s", want, last.Text)
		}
	}

	var p Payload

	msg, _ := incidentMessage(events[len(events)-1], "l", "b", now)
	if json.Unmarshal(msg.Payload, &p) != nil || p.Incident.LeadSeconds == nil || *p.Incident.LeadSeconds != 480 ||
		p.Incident.Severity != "major-outage" || p.Incident.Status != "operational" || !p.Incident.StartedAt.Equal(t0) {
		t.Fatalf("resolved payload = %s", msg.Payload)
	}

	// Every event again, as after a crash and a replay: nobody hears twice.
	sent := r.mail.count()

	for _, ev := range events {
		r.d.HandleIncident(context.Background(), ev)
	}

	if r.mail.count() != sent {
		t.Fatalf("a replay sent %d more emails", r.mail.count()-sent)
	}

	// It fails again a minute later: a new incident, and a new alert.
	observe(m, 31, status.Major, nil)

	again := observe(m, 32, status.Major, nil)
	if len(again) != 1 || again[0].Incident.ID == events[0].Incident.ID {
		t.Fatalf("the relapse: %+v", again)
	}

	r.d.HandleIncident(context.Background(), again[0])

	if got := subjects(); len(got["all@example.com"]) != 5 || len(got["major@example.com"]) != 4 {
		t.Fatalf("after the relapse: %v", got)
	}
}

// A duplicate is the same URL, not the same display hint: two endpoints on
// one host whose URLs end alike are different channels.
func TestWebhooksThatLookAlikeAreNotDuplicates(t *testing.T) {
	m, repo := newManager(t)
	ctx := context.Background()

	add := func(u string) error {
		_, err := m.AddChannel(ctx, account.ChannelInput{TeamID: 1, Plan: account.Pro, Kind: account.ChannelWebhook, URL: u})

		return err
	}

	if err := add("https://hooks.example.com/teams/prod/webhook"); err != nil {
		t.Fatal(err)
	}

	if err := add("https://hooks.example.com/teams/staging/webhook"); err != nil {
		t.Fatalf("a second endpoint on the same host: %v", err)
	}

	if err := add("https://hooks.example.com/teams/prod/webhook"); err == nil {
		t.Fatal("the same URL was added twice")
	}

	list, err := repo.AlertChannels(ctx, 1)
	if err != nil || len(list) != 2 {
		t.Fatalf("channels = %d, %v; want 2", len(list), err)
	}
}

// An alert is a sentence for every status, and a lead of seconds is not
// offered as one.
func TestAlertTextIsASentenceForEveryStatus(t *testing.T) {
	link := "https://health.example/incidents/1"

	for st, want := range map[status.Status][2]string{
		status.Degraded: {"OpenAI is degraded.", "it is now degraded."},
		status.Partial:  {"OpenAI has a partial outage.", "it now has a partial outage."},
		status.Major:    {"OpenAI has a major outage.", "it now has a major outage."},
	} {
		opened, err := incidentMessage(event(incident.Opened, st), link, "https://health.example", t0)
		if err != nil {
			t.Fatal(err)
		}

		if !strings.HasPrefix(opened.Text, want[0]) {
			t.Errorf("opened, %s: %q", st.Slug(), strings.SplitN(opened.Text, "\n", 2)[0])
		}

		updated, _ := incidentMessage(event(incident.Updated, st), link, "https://health.example", t0)
		if !strings.Contains(updated.Text, "The incident on OpenAI changed: "+want[1]) {
			t.Errorf("updated, %s: %q", st.Slug(), strings.SplitN(updated.Text, "\n", 2)[0])
		}
	}

	ev := event(incident.Resolved, status.Major)
	ev.Incident.OfficialStartedAt = ev.Incident.StartedAt.Add(400 * time.Millisecond)

	resolved, _ := incidentMessage(ev, link, "https://health.example", t0)
	if strings.Contains(resolved.Text, "We saw this") || strings.Contains(resolved.Text, "0 seconds") {
		t.Errorf("a lead under a second is claimed:\n%s", resolved.Text)
	}

	ev.Incident.OfficialStartedAt = ev.Incident.StartedAt.Add(time.Minute)

	resolved, _ = incidentMessage(ev, link, "https://health.example", t0)
	if !strings.Contains(resolved.Text, "We saw this 1 minute before") {
		t.Errorf("a lead of a minute is not stated:\n%s", resolved.Text)
	}
}

// A free team's daily digest carries one line about Pro, before its
// footer; a paid team's instant email, and every Slack message, carry none.
// With no line set, nothing is added.
func TestFreeDigestCarriesOneLineAboutPro(t *testing.T) {
	line := UpgradeLine("https://health.example/", "$9")

	for _, s := range wording.Slips(line) {
		t.Errorf("the upgrade line says %q", s)
	}

	if !strings.HasSuffix(line, " a month: https://health.example/pricing") || !strings.Contains(line, "$9") {
		t.Fatalf("upgrade line = %q", line)
	}

	for _, upgrade := range []string{line, ""} {
		r := newRig(t)
		r.d.o.Upgrade = func() string { return upgrade }
		slack := newReceiver(t)

		r.team(1, "free", 7)
		r.channel(t, 1, account.ChannelEmail, "free@example.com", "")
		r.team(2, "pro", 7)
		r.channel(t, 2, account.ChannelEmail, "pro@example.com", "")
		r.channel(t, 2, account.ChannelSlack, slack.URL, "")

		r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

		if _, err := r.d.SendDigests(context.Background()); err != nil {
			t.Fatal(err)
		}

		if r.mail.count() != 2 || slack.hits() != 1 {
			t.Fatalf("%d emails and %d Slack messages, want 2 and 1", r.mail.count(), slack.hits())
		}

		for _, m := range r.mail.sent {
			n := strings.Count(m.Text, "OpenSI Pro")
			if want := map[bool]int{true: 1}[m.To == "free@example.com" && upgrade != ""]; n != want {
				t.Errorf("email to %s mentions Pro %d times, want %d:\n%s", m.To, n, want, m.Text)
			}

			if n > 0 && !strings.Contains(m.Text, "\n\n"+line+"\n\nOn your plan, email alerts come once a day.") {
				t.Errorf("the line is not on its own before the footer:\n%s", m.Text)
			}
		}

		if strings.Contains(string(slack.bodies[0]), "OpenSI Pro") {
			t.Error("a Slack message carries the upgrade line")
		}
	}
}

// One event reads the channels of every team that watches the service in one
// query, however many teams there are.
func TestFanOutReadsChannelsOnce(t *testing.T) {
	r := newRig(t)
	hook := newReceiver(t)

	for team := uint64(1); team <= 6; team++ {
		r.team(team, "pro", 7)
		r.channel(t, team, account.ChannelWebhook, hook.URL, "webhook-signing-secret")
	}

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if hook.hits() != 6 || r.repo.batches != 1 {
		t.Fatalf("%d posts from %d channel reads; want 6 from 1", hook.hits(), r.repo.batches)
	}
}

// A batch past the plan's allowance is refused whole, with the room left.
func TestI56ABatchPastThePlanIsRefusedWhole(t *testing.T) {
	ctx := context.Background()
	m := NewManager(&fakeRepo{plans: map[uint64]string{}, deliveries: map[string]*delivery{}, texts: map[uint64]string{}, removed: map[uint64]removal{}}, nil, nil)

	batch := func(services ...uint32) []account.RuleInput {
		var in []account.RuleInput
		for _, s := range services {
			in = append(in, rule(1, account.Free, s))
		}

		return in
	}

	if added, err := m.AddRules(ctx, batch(1, 2)); err != nil || len(added) != 2 {
		t.Fatalf("%v, %v", added, err)
	}

	var refusal account.Refusal
	if _, err := m.AddRules(ctx, batch(2, 3, 4)); !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "You can add 1 more service.") {
		t.Fatalf("%v", err)
	}

	if rs, _ := m.Rules(ctx, 1); len(rs) != 2 {
		t.Fatalf("%d rules", len(rs))
	}

	// A service that has its alert is left as it is.
	if added, err := m.AddRules(ctx, batch(1, 3)); err != nil || len(added) != 1 || added[0].ServiceID != 3 {
		t.Fatalf("%v, %v", added, err)
	}
}
