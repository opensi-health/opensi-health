package account

import (
	"context"
	"slices"
	"strconv"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// /admin/agents: the accounts that agents opened and nobody has taken over,
// and removing them. All at once go only those that nobody uses and that have
// no place to send anything to: one with a place was promised its time.

const (
	agentsPath     = "/admin/agents"
	pageAgents     = "app_agents_admin"
	agentsShown    = 100
	agentUnusedFor = 24 * time.Hour
)

type agentRow struct {
	ID                         uint64
	Agent, Opened, Used, Alert string
	Ends                       string
	Places                     int
}

// agentUnused reports whether an account has no place and has not been used
// for a day.
func agentUnused(a store.AgentAccount, now time.Time) bool {
	last := a.CreatedAt
	if a.UsedAt.After(last) {
		last = a.UsedAt
	}

	return a.Places == 0 && now.Sub(last) >= agentUnusedFor
}

// AdminAgents is GET /admin/agents. do=remove with id, or do=unused, asks
// first; opening a page changes nothing.
func (h *Handlers) AdminAgents(ctx *gofr.Context) (any, error) {
	s, out, err := h.signedIn(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) {
		return h.notHere(ctx)
	}

	q := httpx.From(ctx).Query
	data := map[string]any{"Do": q.Get("do")}

	switch n, err := strconv.Atoi(q.Get("done")); {
	case err != nil:
	case n < 1:
		data["Done"] = "Nothing was removed: it is gone already, a person took it over, or it was used in the meantime."
	default:
		data["Done"] = "Removed " + quantity(n, "account", "accounts") + "."
	}

	if data["Do"] == "remove" {
		id, _ := strconv.ParseUint(q.Get("id"), 10, 64)
		data["ID"] = id
	}

	return h.agentsPage(ctx, s, data, nil)
}

func (h *Handlers) agentsPage(ctx *gofr.Context, s *Session, data map[string]any, failure error) (any, error) {
	data["Title"], data["Path"], data["On"], data["Room"] = "Accounts opened by agents", agentsPath, h.AgentSignupOn(), MaxUnclaimed

	list, err := h.d.Store.UnclaimedAgentAccounts(ctx)
	if err != nil {
		return h.page(ctx, pageAgents, s, data, err)
	}

	// The newest first.
	slices.SortFunc(list, func(a, b store.AgentAccount) int { return b.CreatedAt.Compare(a.CreatedAt) })

	var (
		now    = h.d.Now()
		rows   []agentRow
		unused int
	)

	for _, a := range list {
		if agentUnused(a, now) {
			unused++
		}

		r := agentRow{ID: a.TeamID, Agent: a.Agent, Opened: s.Day(a.CreatedAt), Ends: s.Day(AgentEnds(a)), Places: a.Places}
		if !a.UsedAt.IsZero() {
			r.Used = ago(a.UsedAt, now)
		}

		if !a.DeliveredAt.IsZero() {
			r.Alert = ago(a.DeliveredAt, now)
		}

		if r.ID == data["ID"] {
			data["One"] = r
		}

		if len(rows) < agentsShown {
			rows = append(rows, r)
		}
	}

	_, recent, err := h.d.Store.CountAgentAccounts(ctx, now.Add(-signupWindow))
	if err != nil {
		return h.page(ctx, pageAgents, s, data, err)
	}

	data["Rows"], data["All"], data["Unused"], data["Recent"], data["MostADay"] = rows, len(list), unused, recent, SignupsInAll
	data["Asks"] = data["One"] != nil || data["Do"] == "unused" && unused > 0

	return h.page(ctx, pageAgents, s, data, failure)
}

// AdminAgentsPost is POST /admin/agents, the presses.
func (h *Handlers) AdminAgentsPost(ctx *gofr.Context) (any, error) {
	s, out, err := h.posted(ctx)
	if s == nil {
		return out, err
	}

	if !h.IsAdmin(s) {
		return h.notHere(ctx)
	}

	form := httpx.From(ctx).Form
	n := 0

	switch form.Get("do") {
	case "remove":
		id, _ := strconv.ParseUint(form.Get("id"), 10, 64)
		n, err = h.removeAgents(ctx, s, []uint64{id}, func(store.AgentAccount) bool { return true })
	case "unused":
		var list []store.AgentAccount

		if list, err = h.d.Store.UnclaimedAgentAccounts(ctx); err != nil {
			break
		}

		ids := make([]uint64, len(list))
		for i, a := range list {
			ids[i] = a.TeamID
		}

		now := h.d.Now()
		n, err = h.removeAgents(ctx, s, ids, func(a store.AgentAccount) bool { return agentUnused(a, now) })
	default:
		err = httpx.BadRequest("That is not something this page can do.")
	}

	if err != nil {
		return h.agentsPage(ctx, s, map[string]any{}, err)
	}

	return redirect(agentsPath + "?done=" + strconv.Itoa(n))
}

// removeAgents removes those of the accounts that may go. One that a person
// took over in the meantime stays.
func (h *Handlers) removeAgents(ctx context.Context, s *Session, ids []uint64, may func(store.AgentAccount) bool) (n int, err error) {
	// What went is in the log even where the rest did not.
	defer func() {
		if n > 0 {
			h.audit(context.WithoutCancel(ctx), s, ActAgentRemove, targetTeam, 0, strconv.Itoa(n), nil)
		}
	}()

	for _, id := range ids {
		gone, err := h.d.Store.DeleteUnclaimed(ctx, id, may)
		if err != nil {
			return n, err
		}

		if gone {
			n++
		}
	}

	return n, nil
}
