package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// Where the chat is.
const (
	path      = "/ask"
	StatePath = "/ask/state"
	SendPath  = "/ask/send"

	// Cookie is set in a browser that had a question without an account. It
	// holds how many, and nothing else.
	Cookie = "opensi_asked"
)

// Why a question was turned down: the word in chat_refusals, and in the answer
// for the page's script.
const (
	whyAway    = "away"
	whySignIn  = "signin"
	whyFree    = "free_used"
	whyShared  = "shared_used"
	whyNetwork = "network"
	whyDay     = "day"
	whyBusy    = "busy"
	whyTwice   = "twice"
	whyLong    = "long"
	whyEmpty   = "empty"
	whyOrigin  = "other_site"
	whyFailed  = "no_answer"
	whyTopic   = "topic"
	whyNothing = "nothing"
)

// Whys are the reasons with their words for Admin, in its order.
var Whys = []struct{ Key, Name string }{
	{whySignIn, "Asked to sign in"}, {whyDay, "Had all of the day"}, {whyNetwork, "Too many from one network"}, {whyFree, "Share without an account used up"}, {whyShared, "Share of Free accounts used up"}, {whyTopic, "About something else"}, {whyNothing, "Nothing of ours answered"},
	{whyAway, "Chat was away"}, {whyFailed, "No answer came"}, {whyBusy, "Too many at once"}, {whyTwice, "One was still running"}, {whyLong, "Too long"}, {whyEmpty, "Empty"}, {whyOrigin, "From another site"},
}

// says is what the visitor reads.
var says = map[string]string{
	whyAway:    "The chat is away right now. It will be back later.",
	whySignIn:  "Sign in to keep asking. It’s free, and this conversation stays here.",
	whyFree:    "The questions without an account are used up for today.",
	whyShared:  "The free questions of today are used up. They start again at midnight UTC.",
	whyNetwork: "Your network had its free questions for today.",
	whyDay:     "You’ve used today’s %d questions. They start again at midnight UTC.",
	whyBusy:    "Many people are asking right now. Try again in a moment.",
	whyTwice:   "One question at a time. Try again in a moment.",
	whyLong:    "That’s too long. Keep it under " + strconv.Itoa(MaxQuestion) + " characters.",
	whyEmpty:   "Type a question first.",
	whyOrigin:  "This question didn’t come from our page.",
	whyFailed:  "No answer came this time. It didn’t count as a question.",
	whyTopic:   offTopic,
	whyNothing: sayNothing,
}

// Sessions finds who is signed in. *account.Handlers implements it.
type Sessions interface {
	Session(ctx *gofr.Context) (*account.Session, error)
}

// Handler is the chat's two addresses.
type Handler struct {
	Chat     *Chat
	Sessions Sessions
	// Watch: an address alone goes to the box that watches a website.
	Watch   bool
	BaseURL string
	// ProPage is where Pro is bought, "" where it is not on sale.
	ProPage string
}

// Register adds them.
func (h *Handler) Register(app *gofr.App) {
	app.GET(StatePath, h.state)
	app.POST(SendPath, h.send)
}

func (h *Handler) who(ctx *gofr.Context) *account.Session {
	if httpx.From(ctx).Cookie(account.SessionCookie) == "" {
		return nil
	}

	s, err := h.Sessions.Session(ctx)
	if err != nil {
		return nil
	}

	return s
}

// reply is every answer to the page's script.
type reply struct {
	OK bool `json:"ok"`
	// Open: the chat can answer now. In: somebody is signed in.
	Open bool `json:"open"`
	In   bool `json:"in"`
	// Next is what a further question needs: "ask", "signin" or "day".
	Next string `json:"next,omitempty"`
	// Left of Of is what an account still has on this day. Of is 0 without one.
	Left int `json:"left"`
	Of   int `json:"of,omitempty"`
	// Pro is what a Free account that has none left can do about it.
	Pro *Link `json:"pro,omitempty"`

	Q     string    `json:"q,omitempty"`
	A     string    `json:"a,omitempty"`
	Links []Link    `json:"links,omitempty"`
	Now   []Reading `json:"now,omitempty"`

	// Watch: what was typed is the address of a website that is not on our list.
	// The page hands it to its box for that.
	Watch bool `json:"watch,omitempty"`

	Why string `json:"why,omitempty"`
	Say string `json:"say,omitempty"`
}

func answer(ctx *gofr.Context, code int, r reply) (any, error) {
	ex := httpx.From(ctx)
	ex.SetHeader("Cache-Control", "no-store")
	ex.SetStatus(code)

	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}

	return httpx.Bytes("application/json; charset=utf-8", b), nil
}

// state says what the panel can offer as it opens.
func (h *Handler) state(ctx *gofr.Context) (any, error) {
	r := reply{OK: true, Open: h.Chat.Open()}
	if !r.Open {
		r.Say = says[whyAway]

		return answer(ctx, http.StatusOK, r)
	}

	h.next(ctx, h.who(ctx), had(httpx.From(ctx)), &r)

	return answer(ctx, http.StatusOK, r)
}

// whoIs is what somebody counts as.
func whoIs(s *account.Session) Who {
	switch {
	case s == nil:
		return Guest
	case account.ParsePlan(string(s.Plan)) == account.Free:
		return Free
	}

	return Pro
}

// had is how many questions this browser had without an account.
func had(ex *httpx.Exchange) int {
	v := ex.Cookie(Cookie)
	if v == "" {
		return 0
	}

	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return n
	}

	return 1
}

// next puts into r what a further question needs, and what is left.
func (h *Handler) next(ctx context.Context, s *account.Session, asked int, r *reply) {
	w := whoIs(s)
	r.In, r.Next = s != nil, "ask"

	if w == Guest {
		if r.Left = max(0, h.Chat.PerDay(w)-asked); r.Left == 0 {
			r.Next, r.Say = whySignIn, says[whySignIn]
		}

		return
	}

	n, err := h.Chat.Repo.ChatTurns(ctx, s.UserID, h.Chat.Now())
	if err != nil {
		return // nothing is said of a number we don't know
	}

	r.Of = h.Chat.PerDay(w)
	if r.Left = max(0, r.Of-n); r.Left == 0 {
		h.noneLeft(w, whyDay, r)
	}
}

// noneLeft says that a day's questions are used up, when they start again, and
// what has more.
func (h *Handler) noneLeft(w Who, why string, r *reply) {
	r.Next, r.Say = whyDay, says[why]
	if why == whyDay {
		r.Say = fmt.Sprintf(says[whyDay], h.Chat.PerDay(w))
	}

	if n := h.Chat.PerDay(Pro); w != Pro && h.ProPage != "" && n > h.Chat.PerDay(w) {
		r.Pro = &Link{Text: fmt.Sprintf("Pro has %d a day", n), Href: h.ProPage}
	}
}

var codes = map[string]int{
	whyAway: http.StatusServiceUnavailable, whyFailed: http.StatusServiceUnavailable, whyBusy: http.StatusServiceUnavailable,
	whyTopic: http.StatusUnprocessableEntity, whyNothing: http.StatusUnprocessableEntity, whyShared: http.StatusTooManyRequests,
	whySignIn: http.StatusUnauthorized, whyFree: http.StatusUnauthorized, whyNetwork: http.StatusUnauthorized,
	whyDay: http.StatusTooManyRequests, whyTwice: http.StatusTooManyRequests, whyOrigin: http.StatusForbidden,
	whyLong: http.StatusRequestEntityTooLarge, whyEmpty: http.StatusBadRequest,
}

func (h *Handler) turnDown(ctx *gofr.Context, s *account.Session, why string) (any, error) {
	h.Chat.refuse(why)

	r := reply{Open: why != whyAway && h.Chat.Open()}
	h.next(ctx, s, had(httpx.From(ctx)), &r)

	switch r.Why = why; why {
	case whySignIn, whyFree, whyNetwork:
		r.Next, r.Say = whySignIn, says[why]
	case whyDay, whyShared:
		h.noneLeft(whoIs(s), why, &r)
	default:
		r.Say = says[why]
	}

	return answer(ctx, codes[why], r)
}

// send answers one question.
func (h *Handler) send(ctx *gofr.Context) (any, error) {
	ex, c := httpx.From(ctx), h.Chat

	if !ex.SameOrigin(h.BaseURL) {
		return h.turnDown(ctx, nil, whyOrigin)
	}

	raw := ex.Form.Get("q")

	// An address alone costs nothing, so it works while the chat is away and
	// after the last question of the day.
	if host, ok := hostOf(raw); ok {
		if f, known := c.At(host); known {
			return h.status(ctx, raw, f)
		}

		if h.Watch {
			r := reply{OK: true, Open: c.Open(), Watch: true}
			h.next(ctx, h.who(ctx), had(ex), &r)
			r.Say = ""

			return answer(ctx, http.StatusOK, r)
		}

		return h.status(ctx, raw, Facts{Lead: []string{"We don’t watch " + host + ", so we have no reading of it."}})
	}

	if !c.Open() {
		return h.turnDown(ctx, nil, whyAway)
	}

	if utf8.RuneCountInString(raw) > MaxQuestion {
		return h.turnDown(ctx, nil, whyLong)
	}

	q := wash(raw)
	if strings.TrimSpace(strings.ReplaceAll(q, keyGone, "")) == "" {
		return h.turnDown(ctx, nil, whyEmpty)
	}

	s := h.who(ctx)
	if elsewhere(q) {
		return h.turnDown(ctx, s, whyTopic)
	}

	who := "net " + httpx.Network(ex.IP)

	if s != nil {
		who = "user " + strconv.FormatUint(s.UserID, 10)
	} else if had(ex) >= c.PerDay(Guest) {
		return h.turnDown(ctx, nil, whySignIn)
	}

	done, why := c.begin(who)
	if why != "" {
		return h.turnDown(ctx, s, why)
	}
	defer done()

	giveBack, why, err := h.take(ctx, s, ex.IP)
	if err != nil {
		ctx.Logger.Errorf("the chat: %v", err)

		return h.turnDown(ctx, s, whyFailed)
	}

	if why != "" {
		return h.turnDown(ctx, s, why)
	}

	var before []string
	if past := ex.Form.Get("past"); len(past) <= 24<<10 {
		_ = json.Unmarshal([]byte(past), &before)
	}

	a, why := c.Answer(ctx, q, before[max(0, len(before)-maxPast):], whoIs(s))
	if why != "" {
		// What got nothing of ours cost us a call: a few are forgiven.
		if why != whyTopic && why != whyNothing || c.forgiven.Allow(who) {
			giveBack()
		}

		return h.turnDown(ctx, s, why)
	}

	if s == nil {
		ex.SetCookie(&http.Cookie{
			Name: Cookie, Value: strconv.Itoa(had(ex) + 1), Path: path, HttpOnly: true, Secure: strings.HasPrefix(h.BaseURL, "https://"),
			SameSite: http.SameSiteLaxMode, MaxAge: CookieDays * 24 * 60 * 60,
		})
	}

	r := reply{OK: true, Open: c.Open(), Q: q, A: a.Text, Links: a.Links, Now: a.Now}
	h.next(ctx, s, had(ex)+1, &r)

	return answer(ctx, http.StatusOK, r)
}

// status answers an address of a listed service with our reading of it.
func (h *Handler) status(ctx *gofr.Context, typed string, f Facts) (any, error) {
	a, _ := compose(Reply{}, f)
	r := reply{OK: true, Open: h.Chat.Open(), Q: wash(typed), A: a.Text, Links: a.Links, Now: a.Now}
	h.next(ctx, h.who(ctx), had(httpx.From(ctx)), &r)
	r.Say = ""

	return answer(ctx, http.StatusOK, r)
}

// take uses up one of the questions somebody has. giveBack undoes it, for a
// question that got no answer.
func (h *Handler) take(ctx context.Context, s *account.Session, ip string) (giveBack func(), why string, err error) {
	c, w := h.Chat, whoIs(s)

	if why = c.roomFor(w, c.Now()); why != "" {
		return nil, why, nil
	}

	if s != nil {
		day := c.Now()

		_, ok, err := c.Repo.TakeChatTurn(ctx, s.UserID, day, c.PerDay(w))
		if err != nil {
			return nil, "", err
		}

		if !ok {
			return nil, whyDay, nil
		}

		return func() {
			if err := c.Repo.GiveChatTurn(context.WithoutCancel(ctx), s.UserID, day); err != nil {
				c.Logf("the chat: a question could not be given back: %v", err)
			}
		}, "", nil
	}

	network, site := httpx.Network(ip), httpx.Site(ip)

	if !c.network.Allow(network) {
		return nil, whyNetwork, nil
	}

	if !c.site.Allow(site) {
		c.network.Refund(network)

		return nil, whyNetwork, nil
	}

	return func() { c.network.Refund(network); c.site.Refund(site) }, "", nil
}

// Answer finds the pieces, asks the model which of them answer and puts those
// together. before are the earlier questions, which stay here. why is "" when
// there is an answer.
func (c *Chat) Answer(ctx context.Context, q string, before []string, w Who) (Answer, string) {
	f := c.Facts(q, before)

	r, ref, err := c.pay(ctx, store.ChatHold{Free: w == Guest, Pro: w == Pro}, rules+topicRule, prompt(f, q), maxTokens)

	switch {
	case errors.Is(err, errNoRoom):
		// A part of the day's budget can be used up while the rest is not.
		if why := c.roomFor(w, c.Now()); why != "" && c.Open() {
			return Answer{}, why
		}

		return Answer{}, whyAway
	case err != nil:
		c.Logf("the chat: %v", err)

		return Answer{}, whyFailed
	case ref != nil && c.Open():
		return Answer{}, whyFailed
	case ref != nil:
		return Answer{}, whyAway
	case isOffTopic(r.Text):
		return Answer{}, whyTopic
	}

	a, ok := compose(r, f)
	if !ok {
		return Answer{}, whyNothing
	}

	return a, ""
}

// View is the chat as Admin shows it.
type View struct {
	On      bool
	Problem string // why it is off although it is switched on
	Open    bool
	// Away is what the gateway said last, At when, and Look when it is asked again.
	Away     string
	At, Look time.Time
	Spent    bool // the day's budget is used up
	Model    string
	DailyUSD float64
}

// View is what is so now.
func (c *Chat) View() View {
	now := c.Now()

	c.mu.Lock()
	defer c.mu.Unlock()

	return View{On: true, Open: c.proven && c.roomLeft(now), Away: c.last, At: c.lastAt, Look: c.look, Spent: !c.roomLeft(now), Model: c.model.ModelName(), DailyUSD: float64(c.budget.Day) / nano}
}
