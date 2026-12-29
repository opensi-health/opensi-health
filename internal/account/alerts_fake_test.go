package account

import (
	"context"
	"slices"
	"strings"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The rest of fakeAlerts: what notify.Manager does to edit, remove, take
// back and list, without its checks, which its own tests cover.

func (f *fakeAlerts) SetRule(_ context.Context, teamID, id uint64, sev status.Status, channels []uint64) error {
	if channels != nil && len(channels) == 0 {
		return httpx.BadRequest("Pick at least one channel, or send the alert to every channel.")
	}

	for i, r := range f.rules {
		if r.ID == id && r.TeamID == teamID {
			f.rules[i].MinSeverity, f.rules[i].Channels = uint8(sev), channels

			return nil
		}
	}

	return httpx.NotFound("That alert is not here any more.")
}

func (f *fakeAlerts) RenameChannel(_ context.Context, teamID, id uint64, name string) error {
	for i, c := range f.channels {
		if c.TeamID == teamID && c.ID != id && name != "" && c.Name == name {
			return httpx.BadRequest("You already have a channel with that name.")
		}

		if c.ID == id && c.TeamID == teamID {
			f.channels[i].Name = name

			return nil
		}
	}

	return httpx.NotFound("That channel is not here any more.")
}

func (f *fakeAlerts) PauseRules(_ context.Context, teamID uint64, _ Plan, ids []uint64, paused bool) error {
	for _, r := range f.rules {
		if r.TeamID == teamID && slices.Contains(ids, r.ID) {
			f.paused = switched(f.paused, r.ID, paused)
		}
	}

	return nil
}

func (f *fakeAlerts) PauseChannel(_ context.Context, teamID, id uint64, paused bool) error {
	for _, c := range f.channels {
		if c.TeamID == teamID && c.ID == id {
			f.pausedChannels = switched(f.pausedChannels, id, paused)
		}
	}

	return nil
}

func switched(m map[uint64]bool, id uint64, paused bool) map[uint64]bool {
	if m == nil {
		m = map[uint64]bool{}
	}

	if delete(m, id); paused {
		m[id] = true
	}

	return m
}

func (f *fakeAlerts) ChannelAt(_ context.Context, teamID uint64, kind, rawURL string) (store.AlertChannel, bool, error) {
	for _, c := range f.channels {
		if c.TeamID == teamID && c.Kind == kind && strings.HasSuffix(c.Target, Mask(rawURL)) {
			c.Enabled = !f.pausedChannels[c.ID]

			return c, true, nil
		}
	}

	return store.AlertChannel{}, false, nil
}

func (f *fakeAlerts) keep(r store.Removed) uint64 {
	if f.removed == nil {
		f.removed = map[uint64]store.Removed{}
	}

	f.next++
	f.removed[f.next] = r

	return f.next
}

func (f *fakeAlerts) RemoveRules(_ context.Context, teamID uint64, ids []uint64) (int, uint64, error) {
	var gone store.Removed

	f.rules = slices.DeleteFunc(f.rules, func(r store.AlertRule) bool {
		if r.TeamID != teamID || !slices.Contains(ids, r.ID) {
			return false
		}

		gone.Rules = append(gone.Rules, r)

		return true
	})

	if len(gone.Rules) == 0 {
		return 0, 0, nil
	}

	return len(gone.Rules), f.keep(gone), nil
}

func (f *fakeAlerts) RemoveChannel(_ context.Context, teamID, id uint64) (uint64, error) {
	for i, c := range f.channels {
		if c.ID == id && c.TeamID == teamID {
			f.channels = slices.Delete(f.channels, i, i+1)

			return f.keep(store.Removed{Channel: &c}), nil
		}
	}

	return 0, httpx.NotFound("That channel is not here any more.")
}

// removedBy is whose removal it was.
func removedBy(r store.Removed) uint64 {
	if r.Channel != nil {
		return r.Channel.TeamID
	}

	return r.Rules[0].TeamID
}

func (f *fakeAlerts) CanUndo(_ context.Context, teamID, undo uint64) (bool, error) {
	r, ok := f.removed[undo]

	return ok && removedBy(r) == teamID, nil
}

func (f *fakeAlerts) Undo(_ context.Context, teamID uint64, _ Plan, undo uint64) (store.Removed, error) {
	r, ok := f.removed[undo]
	if !ok || removedBy(r) != teamID {
		return store.Removed{}, httpx.NotFound("That can no longer be undone.")
	}

	delete(f.removed, undo)

	if r.Channel != nil {
		f.channels = append(f.channels, *r.Channel)
	}

	f.rules = append(f.rules, r.Rules...)

	return r, nil
}

func (f *fakeAlerts) Sent(_ context.Context, _ uint64, q store.SentFilter, before uint64, limit int) ([]store.SentAlert, bool, error) {
	var out []store.SentAlert

	for _, a := range f.sent {
		if (before == 0 || a.ID < before) && (!q.Failed || a.Status == store.DeliveryFailed) && (q.Channel == 0 || a.ChannelID == q.Channel) {
			out = append(out, a)
		}
	}

	if len(out) > limit {
		return out[:limit], true, nil
	}

	return out, false, nil
}
