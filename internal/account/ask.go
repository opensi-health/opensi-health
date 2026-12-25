package account

import (
	"strings"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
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
	return named("alert", "You will not be told about it any more.", "Remove",
		func(ctx *gofr.Context, s *Session, id uint64) string { return h.alertName(ctx, s, id) })
}

func (h *Handlers) askChannel() asker {
	return named("channel", "Alerts stop going there.", "Remove",
		func(ctx *gofr.Context, s *Session, id uint64) string { return h.channelName(ctx, s, id) })
}

func (h *Handlers) askKey() asker {
	return named("API key", "Whatever uses it stops working at once. A revoked key cannot be brought back.", "Revoke",
		func(ctx *gofr.Context, s *Session, id uint64) string { return h.keyName(ctx, s, id) })
}

func (h *Handlers) askProbe() asker {
	return named("check", "Its results and its alerts stop.", "Remove",
		func(ctx *gofr.Context, s *Session, id uint64) string { return h.probeName(ctx, s, id) })
}

func askMember(*gofr.Context, *Session) question {
	return question{Title: "Remove this member from the team?", Body: "They lose access to the team’s alerts, checks and keys at once.", Button: "Remove"}
}

func askLeave(_ *gofr.Context, s *Session) question {
	return question{Title: "Leave “" + s.TeamName + "”?", Body: "You lose access to its alerts, checks and keys at once. The owner can invite you again.", Button: "Leave"}
}
