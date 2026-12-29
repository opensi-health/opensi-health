package account

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// question is what the dashboard asks before one thing is removed. Every
// remove button of the tables posts ask=1 and is answered with this; the
// form in it posts to the same address without ask, and that one removes.
type question struct {
	Title, Body, Button string
	// Action is the address the answer goes to, Cancel the page behind it.
	Action, Cancel string
	// User is the member the form of the team page names.
	User string
	// Team is the account a question is about, where the answer has to name it.
	Team string
}

// asker words the question for a request. An empty name is one it could not
// read: the removal itself then says what is wrong.
type asker func(ctx *gofr.Context, s *Session) question

// asks puts a question in front of a removal.
func (h *Handlers) asks(word asker, remove gofr.Handler) gofr.Handler {
	return func(ctx *gofr.Context) (any, error) {
		ex := httpx.From(ctx)
		if ex.Form.Get("ask") != "1" {
			return remove(ctx)
		}

		s, out, err := h.posted(ctx)
		if s == nil {
			return out, err
		}

		q := word(ctx, s)
		q.Action, q.Cancel, q.User = ex.Path, h.sectionOf(ex.Path).Path, ex.Form.Get("user")

		// The alerts page keeps its search, filters and page.
		if e := alertQueryOf(ex.Query).encode(); e != "" && h.sectionOf(ex.Path).Key == "alerts" {
			q.Action, q.Cancel = q.Action+"?"+e, q.Cancel+"?"+e
		}

		q.Cancel += strings.TrimRight(tabQuery(ex.Path), "?&")

		return h.dashboard(ctx, s, map[string]any{"Ask": q}, nil)
	}
}

// named is a question about the thing with the ID in the address.
func named(what, body, button string, name func(ctx *gofr.Context, s *Session, id uint64) string) asker {
	return func(ctx *gofr.Context, s *Session) question {
		q := question{Title: button + " this " + what + "?", Body: body, Button: button}

		if id, err := pathID(ctx); err == nil {
			if n := name(ctx, s, id); n != "" {
				q.Title = button + " the " + what + " “" + n + "”?"
			}
		}

		return q
	}
}

func (h *Handlers) askAlert() asker {
	return func(ctx *gofr.Context, s *Session) question {
		q := question{Title: "Remove this alert?", Body: "We stop telling you about its problems. You can undo this for 10 minutes.", Button: "Remove alert"}

		if id, err := pathID(ctx); err == nil {
			if !h.fitsBack(ctx, s, []uint64{id}) {
				q.Body = "We stop telling you about its problems. It can’t be put back: " + Name(s.Plan) + " covers alerts for " +
					quantity(LimitsFor(s.Plan).MaxAlertServices, "service", "services") + "."
			}

			if n := h.alertName(ctx, s, id); n != "" {
				q.Title = "Remove your alert for " + alertOf(n) + "?"
			}
		}

		return q
	}
}

// fitsBack reports whether the plan would take these alerts again once they
// are removed, which is what an undo asks. Where the alerts can't be read,
// the undo itself says.
func (h *Handlers) fitsBack(ctx context.Context, s *Session, ids []uint64) bool {
	limit := LimitsFor(s.Plan).MaxAlertServices
	if h.d.Alerts == nil || limit == Unlimited {
		return true
	}

	rules, err := h.d.Alerts.Rules(ctx, s.TeamID)
	if err != nil {
		return true
	}

	kept, gone := map[uint32]bool{}, map[uint32]bool{}

	for _, r := range rules {
		if !slices.Contains(ids, r.ID) {
			kept[r.ServiceID] = true
		}
	}

	for _, r := range rules {
		if slices.Contains(ids, r.ID) && !kept[r.ServiceID] {
			gone[r.ServiceID] = true
		}
	}

	return len(gone) == 0 || len(kept)+len(gone) <= limit
}

// askedChannel is a channel by the name the team gave it, or by where it goes.
func (h *Handlers) askedChannel(ctx context.Context, s *Session, id uint64) string {
	if h.d.Alerts == nil {
		return ""
	}

	chans, _ := h.d.Alerts.Channels(ctx, s.TeamID)
	for _, c := range chans {
		if c.ID == id {
			if c.Name != "" {
				return c.Name
			}

			if c.Kind == ChannelEmail && c.Target != "" {
				return c.Target
			}

			return channelOf(channelHint(c))
		}
	}

	return ""
}

func (h *Handlers) askChannel() asker {
	return func(ctx *gofr.Context, s *Session) question {
		q := question{Title: "Remove this channel?", Body: "You can undo this for 10 minutes.", Button: "Remove channel"}

		if id, err := pathID(ctx); err == nil {
			if n := h.askedChannel(ctx, s, id); n != "" {
				q.Title = "Stop sending alerts to " + n + "?"
			}
		}

		// An alert that goes only there would go nowhere, which its owner
		// should hear before and not after.
		if id, err := pathID(ctx); err == nil {
			switch n := h.onlyTo(ctx, s, id); n {
			case 0:
			case 1:
				q.Body += " 1 alert goes only there: it will be sent nowhere until you choose another channel for it."
			default:
				q.Body += " " + strconv.Itoa(n) + " alerts go only there: they will be sent nowhere until you choose another channel for them."
			}
		}

		return q
	}
}

// onlyTo is how many of the team's alerts go to the channel and to no other.
func (h *Handlers) onlyTo(ctx *gofr.Context, s *Session, id uint64) int {
	if h.d.Alerts == nil {
		return 0
	}

	rules, _ := h.d.Alerts.Rules(ctx, s.TeamID)
	chans, _ := h.d.Alerts.Channels(ctx, s.TeamID)
	n := 0

	for _, r := range rules {
		if !slices.Contains(r.Channels, id) {
			continue
		}

		if !slices.ContainsFunc(reached(chans), func(c store.AlertChannel) bool { return c.ID != id && slices.Contains(r.Channels, c.ID) }) {
			n++
		}
	}

	return n
}

func (h *Handlers) askKey() asker {
	return named("API key", "Whatever uses it stops working at once. A revoked key cannot be brought back.", "Revoke",
		func(ctx *gofr.Context, s *Session, id uint64) string { return h.keyName(ctx, s, id) })
}

func (h *Handlers) askProbe() asker {
	return named("check", "Its results and its alerts stop.", "Remove",
		func(ctx *gofr.Context, s *Session, id uint64) string { return h.probeName(ctx, s, id) })
}

// askMember names the member by their address, so that the owner reads who
// is about to lose access.
func (h *Handlers) askMember() asker {
	return func(ctx *gofr.Context, s *Session) question {
		q := question{Title: "Remove this member from the team?", Body: "They lose access to the team’s alerts, checks and keys at once, and its alert email to them stops.", Button: "Remove"}

		id, err := strconv.ParseUint(httpx.From(ctx).Form.Get("user"), 10, 64)
		if err != nil {
			return q
		}

		// Only the team's own members are read, so no other address is named.
		members, err := h.d.Store.Members(ctx, s.TeamID)
		if err != nil {
			return q
		}

		for _, m := range members {
			if m.UserID == id {
				q.Title = "Remove " + m.Email + " from the team?"
			}
		}

		return q
	}
}

func askLeave(_ *gofr.Context, s *Session) question {
	return question{Title: "Leave “" + s.TeamName + "”?", Body: "You lose access to its alerts, checks and keys at once, and its alert email to you stops. The owner can invite you again.", Button: "Leave"}
}
