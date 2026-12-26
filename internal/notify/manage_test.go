package notify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

func emailChannel(team uint64, to, name string) account.ChannelInput {
	return account.ChannelInput{TeamID: team, Plan: account.Pro, Kind: account.ChannelEmail, Email: to, Name: name}
}

func webhookChannel(team uint64, path, name string) account.ChannelInput {
	return account.ChannelInput{TeamID: team, Plan: account.Pro, Kind: account.ChannelWebhook, URL: "https://hooks.example.com/" + path, Name: name}
}

// add adds channels and returns their IDs.
func add(t *testing.T, m *Manager, in ...account.ChannelInput) []uint64 {
	t.Helper()

	var ids []uint64

	for _, c := range in {
		if _, err := m.AddChannel(context.Background(), c); err != nil {
			t.Fatal(err)
		}

		list, _ := m.Channels(context.Background(), c.TeamID)
		ids = append(ids, list[len(list)-1].ID)
	}

	return ids
}

func wantRefused(t *testing.T, what string, err error, code int, words string) {
	t.Helper()

	var he httpx.Error
	if !errors.As(err, &he) || he.Code != code || !strings.Contains(err.Error(), words) {
		t.Errorf("%s: %v, want %d and %q", what, err, code, words)
	}
}

// An alert goes to every channel, or to those chosen for it; a chosen one
// that is gone leads nowhere, and never to the others.
func TestAnAlertGoesToTheChannelsChosenForIt(t *testing.T) {
	tests := []struct {
		name   string
		chosen func(a, b uint64) []uint64
		a, b   int
	}{
		{"every channel", func(_, _ uint64) []uint64 { return nil }, 1, 1},
		{"one", func(a, _ uint64) []uint64 { return []uint64{a} }, 1, 0},
		{"both", func(a, b uint64) []uint64 { return []uint64{b, a} }, 1, 1},
		{"one that is gone", func(_, _ uint64) []uint64 { return []uint64{9999} }, 0, 0},
		{"one that is gone and one that is there", func(_, b uint64) []uint64 { return []uint64{9999, b} }, 0, 1},
		{"none", func(_, _ uint64) []uint64 { return []uint64{} }, 0, 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			one, two := newReceiver(t), newReceiver(t)

			r.team(1, "pro", 7)
			a := r.channel(t, 1, account.ChannelWebhook, one.URL, "s3cret-s3cret-s3cret")
			b := r.channel(t, 1, account.ChannelSlack, two.URL, "")
			r.repo.rules[0].Channels = tc.chosen(a, b)

			r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

			if one.hits() != tc.a || two.hits() != tc.b {
				t.Fatalf("webhook %d, Slack %d; want %d and %d", one.hits(), two.hits(), tc.a, tc.b)
			}

			// Another incident, already open, is told to the same ones.
			other := openIncident(status.Major)
			other.ID++
			r.d.HandleOngoing(context.Background(), 1, other)

			if one.hits() != 2*tc.a || two.hits() != 2*tc.b {
				t.Fatalf("already open: webhook %d, Slack %d", one.hits(), two.hits())
			}
		})
	}
}

// Two alerts of one service with channels of their own each go to theirs.
func TestEachAlertHasItsOwnChannels(t *testing.T) {
	r := newRig(t)
	one, two := newReceiver(t), newReceiver(t)
	ctx := context.Background()

	r.team(1, "pro", 7)
	r.team(2, "pro", 7)
	a := r.channel(t, 1, account.ChannelWebhook, one.URL, "s3cret-s3cret-s3cret")
	r.channel(t, 2, account.ChannelWebhook, two.URL, "s3cret-s3cret-s3cret")

	// Another team's channel in the list is never sent to.
	r.repo.rules[1].Channels = []uint64{a}

	r.d.HandleIncident(ctx, event(incident.Opened, status.Major))

	if one.hits() != 1 || two.hits() != 0 {
		t.Fatalf("team 1's %d, team 2's %d", one.hits(), two.hits())
	}
}

// What the history shows is stored with the delivery.
func TestADeliveryKeepsWhatTheHistoryShows(t *testing.T) {
	r := newRig(t)
	hook := newReceiver(t)

	r.team(1, "pro", 7)
	id := r.channel(t, 1, account.ChannelWebhook, hook.URL, "s3cret-s3cret-s3cret")
	r.repo.channels[0].Name = "Payments"

	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	d := r.repo.lastOf(id)
	if d.ServiceID != 7 || !strings.Contains(d.Subject, "OpenAI") || d.Channel != "Payments" {
		t.Fatalf("incident: %+v", d.Delivery)
	}

	// A team's own check is about no service of ours.
	r.d.HandlePrivate(context.Background(), checkAlert(true))

	if d := r.repo.lastOf(id); d.ServiceID != 0 || !strings.Contains(d.Subject, "is failing") || d.Channel != "Payments" {
		t.Fatalf("check: %+v", d.Delivery)
	}

	r.repo.channels[0].Name = ""

	if err := r.d.SendTest(context.Background(), 1, id, account.Pro); err != nil {
		t.Fatal(err)
	}

	if d := r.repo.lastOf(id); d.Subject != testSubject || d.Channel != account.ChannelLabel(account.ChannelWebhook, "masked") {
		t.Fatalf("test: %+v", d.Delivery)
	}
}

func TestSetRule(t *testing.T) {
	m, repo := newManager(t)
	ctx := context.Background()

	ids := add(t, m, emailChannel(1, "ada@example.com", ""), webhookChannel(1, "a", ""))
	theirs := add(t, m, emailChannel(2, "bob@example.com", ""))

	in := rule(1, account.Pro, 7)
	in.Channels = []uint64{ids[1]}

	if err := m.AddRule(ctx, in); err != nil {
		t.Fatal(err)
	}

	id := repo.rules[0].ID
	if !slices.Equal(repo.rules[0].Channels, []uint64{ids[1]}) {
		t.Fatalf("added with %v", repo.rules[0].Channels)
	}

	// One named twice is stored once, in the channels' order.
	if err := m.SetRule(ctx, 1, id, status.Major, []uint64{ids[1], ids[0], ids[1]}); err != nil {
		t.Fatal(err)
	}

	if r := repo.rules[0]; r.MinSeverity != uint8(status.Major) || !slices.Equal(r.Channels, ids) {
		t.Fatalf("set to %+v", r)
	}

	// Refused, and nothing changes: a severity that is no problem, no
	// channel, one that is not there, another team's, and another team's
	// alert.
	wantRefused(t, "operational", m.SetRule(ctx, 1, id, status.Operational, nil), http.StatusBadRequest, "Choose what to be alerted about")
	wantRefused(t, "beyond the last", m.SetRule(ctx, 1, id, status.Major+1, nil), http.StatusBadRequest, "Choose what to be alerted about")
	wantRefused(t, "none", m.SetRule(ctx, 1, id, status.Partial, []uint64{}), http.StatusBadRequest, "at least one channel")
	wantRefused(t, "gone", m.SetRule(ctx, 1, id, status.Partial, []uint64{ids[0], 9999}), http.StatusBadRequest, "no longer there")
	wantRefused(t, "another team's channel", m.SetRule(ctx, 1, id, status.Partial, theirs), http.StatusBadRequest, "no longer there")
	wantRefused(t, "another team's alert", m.SetRule(ctx, 2, id, status.Partial, nil), http.StatusNotFound, "That alert is not here any more")

	if r := repo.rules[0]; r.MinSeverity != uint8(status.Major) || !slices.Equal(r.Channels, ids) {
		t.Fatalf("a refused change was stored: %+v", r)
	}

	// Back to every channel.
	if err := m.SetRule(ctx, 1, id, status.Degraded, nil); err != nil || repo.rules[0].Channels != nil {
		t.Fatalf("every channel: %v, %+v", err, repo.rules[0])
	}

	// A refused pick adds no alert either.
	in = rule(1, account.Pro, 8)
	in.Channels = []uint64{}
	wantRefused(t, "adding with none", m.AddRule(ctx, in), http.StatusBadRequest, "at least one channel")

	if len(repo.rules) != 1 {
		t.Fatalf("%d alerts", len(repo.rules))
	}
}

func TestChannelNames(t *testing.T) {
	m, repo := newManager(t)
	ctx := context.Background()

	ids := add(t, m, emailChannel(1, "ada@example.com", "  Pay\nments "), webhookChannel(1, "a", ""), webhookChannel(1, "b", ""))
	add(t, m, emailChannel(2, "bob@example.com", "Payments")) // another team's names are its own

	if got := repo.channels[0].Name; got != "Pay ments" {
		t.Fatalf("stored as %q", got)
	}

	_, err := m.AddChannel(ctx, webhookChannel(1, "c", "PAY MENTS"))
	wantRefused(t, "a second of that name", err, http.StatusBadRequest, "already have a channel with that name")

	_, err = m.AddChannel(ctx, webhookChannel(1, "c", strings.Repeat("é", 41)))
	wantRefused(t, "41 characters", err, http.StatusBadRequest, "too long")

	if len(repo.channels) != 4 {
		t.Fatalf("%d channels: a refused one was stored", len(repo.channels))
	}

	long := strings.Repeat("é", 40)
	if err := m.RenameChannel(ctx, 1, ids[1], long); err != nil || repo.channels[1].Name != long {
		t.Fatalf("40 characters: %v, %q", err, repo.channels[1].Name)
	}

	wantRefused(t, "renamed too long", m.RenameChannel(ctx, 1, ids[1], long+"x"), http.StatusBadRequest, "too long")
	wantRefused(t, "renamed as another", m.RenameChannel(ctx, 1, ids[1], "pay ments"), http.StatusBadRequest, "already have")
	wantRefused(t, "another team's", m.RenameChannel(ctx, 2, ids[1], "Mine"), http.StatusNotFound, "That channel is not here any more")

	// Its own name again, in other letters, is no clash.
	if err := m.RenameChannel(ctx, 1, ids[0], "Pay Ments"); err != nil {
		t.Fatal(err)
	}

	// Two without a name are no clash either.
	if err := m.RenameChannel(ctx, 1, ids[1], " "); err != nil || repo.channels[1].Name != "" {
		t.Fatalf("clearing: %v, %q", err, repo.channels[1].Name)
	}
}

func TestUndoPutsAlertsBack(t *testing.T) {
	m, repo := newManager(t)
	ctx := context.Background()

	ids := add(t, m, emailChannel(1, "ada@example.com", ""))

	for s := uint32(1); s <= 3; s++ {
		in := rule(1, account.Free, s)
		if s == 2 {
			in.Channels, in.MinSeverity = ids, status.Major
		}

		if err := m.AddRule(ctx, in); err != nil {
			t.Fatal(err)
		}
	}

	before := slices.Clone(repo.rules)

	n, undo, err := m.RemoveRules(ctx, 1, []uint64{before[1].ID, before[2].ID, 9999})
	if n != 2 || undo == 0 || err != nil || len(repo.rules) != 1 {
		t.Fatalf("RemoveRules = %d, %d, %v", n, undo, err)
	}

	if n, none, err := m.RemoveRules(ctx, 2, []uint64{before[0].ID}); n != 0 || none != 0 || err != nil || len(repo.rules) != 1 {
		t.Fatalf("another team removed it: %d, %d, %v", n, none, err)
	}

	// Another team neither sees it nor takes it back.
	if ok, err := m.CanUndo(ctx, 2, undo); ok || err != nil {
		t.Fatalf("another team can undo: %v, %v", ok, err)
	}

	_, err = m.Undo(ctx, 2, account.Pro, undo)
	wantRefused(t, "another team's", err, http.StatusNotFound, "can no longer be undone")

	if ok, err := m.CanUndo(ctx, 1, undo); !ok || err != nil {
		t.Fatalf("CanUndo = %v, %v", ok, err)
	}

	// Another service was added in the freed room: two more do not fit.
	if err := m.AddRule(ctx, rule(1, account.Free, 9)); err != nil {
		t.Fatal(err)
	}

	var over account.Refusal
	if _, err := m.Undo(ctx, 1, account.Free, undo); !errors.As(err, &over) || len(repo.rules) != 2 {
		t.Fatalf("past the plan: %v, %d alerts", err, len(repo.rules))
	}

	// It was refused, not used up.
	_, _, _ = m.RemoveRules(ctx, 1, []uint64{repo.rules[1].ID})

	r, err := m.Undo(ctx, 1, account.Free, undo)
	if err != nil || len(r.Rules) != 2 || r.Channel != nil {
		t.Fatalf("Undo = %+v, %v", r, err)
	}

	if got := repo.rules[1]; got.ID != before[1].ID || got.MinSeverity != uint8(status.Major) || !slices.Equal(got.Channels, ids) {
		t.Fatalf("back as %+v, was %+v", got, before[1])
	}

	_, err = m.Undo(ctx, 1, account.Free, undo)
	wantRefused(t, "a second time", err, http.StatusNotFound, "can no longer be undone")
}

func TestUndoIsForTenMinutes(t *testing.T) {
	m, repo := newManager(t)
	ctx := context.Background()
	now := t0
	m.now = func() time.Time { return now }

	_ = m.AddRule(ctx, rule(1, account.Pro, 7))
	_, undo, _ := m.RemoveRules(ctx, 1, []uint64{repo.rules[0].ID})

	now = t0.Add(account.UndoFor + time.Millisecond)

	if ok, _ := m.CanUndo(ctx, 1, undo); ok {
		t.Error("offered after ten minutes")
	}

	_, err := m.Undo(ctx, 1, account.Pro, undo)
	wantRefused(t, "late", err, http.StatusNotFound, "can no longer be undone")

	now = t0.Add(account.UndoFor)

	if _, err := m.Undo(ctx, 1, account.Pro, undo); err != nil || len(repo.rules) != 1 {
		t.Fatalf("at ten minutes: %v", err)
	}
}

func TestUndoPutsAChannelBack(t *testing.T) {
	m, repo := newManager(t)
	ctx := context.Background()

	ids := add(t, m, webhookChannel(1, "a", "Payments"), emailChannel(1, "ada@example.com", ""))

	remove := func(id uint64) uint64 {
		t.Helper()

		undo, err := m.RemoveChannel(ctx, 1, id)
		if err != nil || undo == 0 {
			t.Fatalf("RemoveChannel = %d, %v", undo, err)
		}

		return undo
	}

	if _, err := m.RemoveChannel(ctx, 2, ids[0]); !errors.Is(err, errNoChannel) {
		t.Fatalf("another team's: %v", err)
	}

	sealed := slices.Clone(repo.channels[0].SecretEnc)
	undo := remove(ids[0])

	r, err := m.Undo(ctx, 1, account.Pro, undo)
	if err != nil || r.Channel == nil || len(r.Rules) != 0 {
		t.Fatalf("Undo = %+v, %v", r, err)
	}

	if c := repo.channels[1]; c.ID != ids[0] || c.Name != "Payments" || !slices.Equal(c.SecretEnc, sealed) {
		t.Fatalf("back as %+v", c)
	}

	_, err = m.Undo(ctx, 1, account.Pro, undo)
	wantRefused(t, "a second time", err, http.StatusNotFound, "can no longer be undone")

	// The same endpoint, address or name added in between refuses it, and
	// taking that away lets it back in.
	for _, tc := range []struct {
		what  string
		id    uint64
		again account.ChannelInput
		words string
	}{
		{"the same URL", ids[0], webhookChannel(1, "a", ""), "already have that channel"},
		{"the same address", ids[1], emailChannel(1, "ada@example.com", ""), "already have that channel"},
		{"the same name", ids[0], webhookChannel(1, "z", "payments"), "already have a channel with that name"},
	} {
		undo := remove(tc.id)
		second := add(t, m, tc.again)[0]

		_, err := m.Undo(ctx, 1, account.Pro, undo)
		wantRefused(t, tc.what, err, http.StatusBadRequest, tc.words)

		remove(second)

		if _, err := m.Undo(ctx, 1, account.Pro, undo); err != nil {
			t.Fatalf("%s, after it went: %v", tc.what, err)
		}
	}

	// Full.
	undo = remove(ids[0])

	for i := len(repo.channels); i < MaxChannelsPerTeam; i++ {
		add(t, m, webhookChannel(1, fmt.Sprint("n", i), ""))
	}

	_, err = m.Undo(ctx, 1, account.Pro, undo)
	wantRefused(t, "full", err, http.StatusBadRequest, "maximum number of channels")
}

func TestSentIsTheStoresAnswer(t *testing.T) {
	m, repo := newManager(t)
	ctx := context.Background()

	_, _, _ = repo.InsertDelivery(ctx, store.Delivery{TeamID: 1, Subject: "one", DedupeKey: "a"}, t0)
	_, _, _ = repo.InsertDelivery(ctx, store.Delivery{TeamID: 2, Subject: "two", DedupeKey: "b"}, t0)

	if list, more, err := m.Sent(ctx, 1, store.SentFilter{}, 0, 25); err != nil || more || len(list) != 1 || list[0].Subject != "one" {
		t.Fatalf("Sent = %+v, %v, %v", list, more, err)
	}
}

// An add with no address asks for one rather than refusing what it was not
// given.
func TestAChannelWithNoURLAsksForIt(t *testing.T) {
	m, _ := newManager(t)

	c := webhookChannel(1, "a", "")
	c.URL = "  "

	_, err := m.AddChannel(context.Background(), c)
	wantRefused(t, "no address", err, http.StatusBadRequest, "Paste the webhook URL.")
}
