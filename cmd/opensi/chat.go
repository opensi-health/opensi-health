package main

import (
	"context"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/ask"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/mcp"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/web"
)

// chatDays is how many days of the chat Admin shows.
const chatDays = 7

// chat is the visitor chat (AI_CHAT). Off, it is nil and nothing of it is there:
// no address, no job, no button. problem says why, where it is switched on and
// can't start all the same.
type chat struct {
	*ask.Chat
	problem string
	model   string
	st      *store.Store
	now     func() time.Time
}

// newChat builds it from the settings. signin is whether people can sign in
// here: without that nobody could ask a second question, and there is no chat.
func newChat(get func(string) string, cost *config.Cost, signin bool, st *store.Store, secret string, now func() time.Time, logf func(string, ...any)) *chat {
	s, problem := ask.Read(get)
	if !s.On {
		return nil
	}

	c := &chat{problem: problem, model: s.Model, st: st, now: now}

	price, ok := ask.PriceOf(cost, s.Model)

	switch {
	case c.problem != "":
	case !ok:
		c.problem = "cost.yaml has no price for the model in " + ask.EnvModel
	case !signin:
		c.problem = "nobody can sign in on this instance"
	default:
		made, err := ask.New(ask.Options{Settings: s, Repo: st, Price: price, Secret: secret, Now: now, Logf: logf})
		if err != nil {
			c.problem = err.Error()

			break
		}

		c.Chat = made
	}

	if c.problem != "" {
		logf("AI_CHAT is on and the chat stays off: %s", c.problem)
	}

	return c
}

// on reports whether there is a chat at all.
func (c *chat) on() bool { return c != nil && c.Chat != nil }

// register gives it its facts, its addresses and its minute.
func (c *chat) register(app *gofr.App, h *ask.Handler, facts ask.Sources, booted func(gofr.CronFunc) gofr.CronFunc) {
	c.Facts, c.At = facts.Find, facts.At
	h.Chat = c.Chat
	h.Register(app)

	// GoFr's own AI client, with GoFr's counts, times and traces of each call.
	app.AddLLM(c.Model(), gofr.WithName(ask.LLMName))

	app.AddCronJob("* * * * *", "chat", booted(func(ctx *gofr.Context) {
		c.Use(ctx.LLM(ask.LLMName))
		c.Tick(ctx)
	}))
}

// view is what Admin shows.
func (c *chat) view(ctx context.Context) (web.ChatAdmin, error) {
	out := web.ChatAdmin{Model: c.model}

	if c.Chat == nil {
		out.State, out.Why = "Off", "AI_CHAT is on, but "+c.problem+"."

		return out, nil
	}

	v := c.View()
	out.Budget = v.DailyUSD

	const clock = "2 Jan 15:04 UTC"

	switch {
	case v.Open:
		out.State, out.Good = "Answering", true
	case v.Spent:
		out.State, out.Why = "Away: today’s budget is used up", "It is back after midnight UTC."
	case v.Away != "":
		out.State, out.Why = "Away: the gateway said no", "It said “"+v.Away+"” on "+v.At.UTC().Format(clock)+". We ask it again from "+v.Look.UTC().Format(clock)+" on. No page shows the chat until it answers."
	default:
		out.State, out.Why = "Not answering yet", "The gateway is asked within a minute of a start. No page shows the chat before it answers."
	}

	days, refused, err := c.st.ChatDays(ctx, c.now().AddDate(0, 0, 1-chatDays))
	if err != nil {
		return out, err
	}

	row := func(d store.ChatDay) {
		a := web.ChatAdminDay{Day: d.Day, Asked: d.Asked, Free: d.FreeAsked, Answered: d.Answered, USD: float64(d.Spent) / 1e9, FreeUSD: float64(d.FreeSpent) / 1e9}

		for _, w := range ask.Whys {
			if n := refused[d.Day][w.Key]; n > 0 {
				a.Refused = append(a.Refused, web.ChatRefused{Name: w.Name, N: n})
			}
		}

		out.Days = append(out.Days, a)
	}

	for _, d := range days {
		row(d)
	}

	return out, nil
}

// facts is where the chat reads.
func chatFacts(server *mcp.Server, site *web.Web, baseURL string, now func() time.Time) ask.Sources {
	return ask.Sources{MCP: server, Web: site, Base: baseURL, Now: now, Watch: site.PrivateChecks != nil}
}
