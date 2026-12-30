package ask

import (
	"context"
	"encoding/json"
	"errors"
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

	// Cookie is set in a browser that had its free question. It holds nothing
	// else.
	Cookie = "opensi_asked"
)

// Why a question was turned down: the word in chat_refusals, and in the answer
// for the page's script.
const (
	whyAway    = "away"
	whySignIn  = "signin"
	whyFree    = "free_used"
	whyNetwork = "network"
	whyDay     = "day"
	whyBusy    = "busy"
	whyTwice   = "twice"
	whyLong    = "long"
	whyEmpty   = "empty"
	whyOrigin  = "other_site"
	whyFailed  = "no_answer"
)

// Whys are the reasons with their words for Admin, in its order.
var Whys = []struct{ Key, Name string }{
	{whySignIn, "Asked to sign in"}, {whyDay, "Had " + strconv.Itoa(PerDay) + " that day"}, {whyNetwork, "Too many from one network"}, {whyFree, "Free share used up"},
	{whyAway, "Chat was away"}, {whyFailed, "No answer came"}, {whyBusy, "Too many at once"}, {whyTwice, "One was still running"}, {whyLong, "Too long"}, {whyEmpty, "Empty"}, {whyOrigin, "From another site"},
}

// says is what the visitor reads.
var says = map[string]string{
	whyAway:    "The chat is away right now. It will be back later.",
	whySignIn:  "Sign in to keep asking. It’s free, and this conversation stays here.",
	whyFree:    "The free questions of today are used up.",
	whyNetwork: "Your network had its free questions for today.",
	whyDay:     "Those were your " + strconv.Itoa(PerDay) + " questions for today. You can ask again after midnight UTC.",
	whyBusy:    "Many people are asking right now. Try again in a moment.",
	whyTwice:   "One question at a time. Try again in a moment.",
	whyLong:    "That’s too long. Keep it under " + strconv.Itoa(MaxQuestion) + " characters.",
	whyEmpty:   "Type a question first.",
	whyOrigin:  "This question didn’t come from our page.",
	whyFailed:  "No answer came this time. It didn’t count as a question.",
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
	Left int    `json:"left,omitempty"`

	Q     string    `json:"q,omitempty"`
	A     string    `json:"a,omitempty"`
	Mark  string    `json:"m,omitempty"`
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

	s := h.who(ctx)
	r.In = s != nil
	r.Next, r.Left = h.next(ctx, s, httpx.From(ctx).Cookie(Cookie) != "")

	if r.Next != "ask" {
		r.Say = says[r.Next]
	}

	return answer(ctx, http.StatusOK, r)
}

// next is what a further question needs.
func (h *Handler) next(ctx context.Context, s *account.Session, asked bool) (string, int) {
	if s == nil {
		if asked {
			return whySignIn, 0
		}

		return "ask", 1
	}

	n, err := h.Chat.Repo.ChatTurns(ctx, s.UserID, h.Chat.Now())
	if err != nil {
		return "ask", 0
	}

	if n >= PerDay {
		return whyDay, 0
	}

	return "ask", PerDay - n
}

var codes = map[string]int{
	whyAway: http.StatusServiceUnavailable, whyFailed: http.StatusServiceUnavailable, whyBusy: http.StatusServiceUnavailable,
	whySignIn: http.StatusUnauthorized, whyFree: http.StatusUnauthorized, whyNetwork: http.StatusUnauthorized,
	whyDay: http.StatusTooManyRequests, whyTwice: http.StatusTooManyRequests, whyOrigin: http.StatusForbidden,
	whyLong: http.StatusRequestEntityTooLarge, whyEmpty: http.StatusBadRequest,
}

func (h *Handler) turnDown(ctx *gofr.Context, s *account.Session, why string) (any, error) {
	h.Chat.refuse(why)

	next := "ask"
	if why == whySignIn || why == whyFree || why == whyNetwork {
		next = whySignIn
	} else if why == whyDay {
		next = whyDay
	}

	return answer(ctx, codes[why], reply{Open: why != whyAway && h.Chat.Open(), In: s != nil, Next: next, Why: why, Say: says[why]})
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
			return answer(ctx, http.StatusOK, reply{OK: true, Open: c.Open(), Watch: true})
		}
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
	who := "net " + httpx.Network(ex.IP)

	if s != nil {
		who = "user " + strconv.FormatUint(s.UserID, 10)
	} else if ex.Cookie(Cookie) != "" {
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

	var sent []Past
	if past := ex.Form.Get("past"); len(past) <= 24<<10 {
		_ = json.Unmarshal([]byte(past), &sent)
	}

	a, why := c.Answer(ctx, q, c.ours(sent), s == nil)
	if why != "" {
		giveBack()

		return h.turnDown(ctx, s, why)
	}

	if s == nil {
		ex.SetCookie(&http.Cookie{
			Name: Cookie, Value: "1", Path: path, HttpOnly: true, Secure: strings.HasPrefix(h.BaseURL, "https://"),
			SameSite: http.SameSiteLaxMode, MaxAge: CookieDays * 24 * 60 * 60,
		})
	}

	r := reply{OK: true, Open: c.Open(), In: s != nil, Q: q, A: a.Text, Links: a.Links, Now: a.Now, Mark: c.mark(q, a.Text, c.Now().Unix())}
	r.Next, r.Left = h.next(ctx, s, true)

	if r.Next != "ask" {
		r.Say = says[r.Next]
	}

	return answer(ctx, http.StatusOK, r)
}

// status answers an address of a listed service with our reading of it.
func (h *Handler) status(ctx *gofr.Context, typed string, f Facts) (any, error) {
	c, s := h.Chat, h.who(ctx)
	q := wash(typed)
	a := check(Reply{}, f)

	r := reply{OK: true, Open: c.Open(), In: s != nil, Q: q, A: a.Text, Links: a.Links, Now: a.Now, Mark: c.mark(q, a.Text, c.Now().Unix())}
	r.Next, r.Left = h.next(ctx, s, httpx.From(ctx).Cookie(Cookie) != "")

	return answer(ctx, http.StatusOK, r)
}

// take uses up one of the questions somebody has. giveBack undoes it, for a
// question that got no answer.
func (h *Handler) take(ctx context.Context, s *account.Session, ip string) (giveBack func(), why string, err error) {
	c := h.Chat

	if s != nil {
		day := c.Now()

		_, ok, err := c.Repo.TakeChatTurn(ctx, s.UserID, day, PerDay)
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

	if !c.freeRoom(c.Now()) {
		return nil, whyFree, nil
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

// Answer finds the facts, asks the model and checks what it says. why is ""
// when there is an answer.
func (c *Chat) Answer(ctx context.Context, q string, past []Past, free bool) (Answer, string) {
	before := make([]string, 0, len(past))
	for _, p := range past {
		before = append(before, p.Q)
	}

	f := c.Facts(q, before)

	r, ref, err := c.pay(ctx, store.ChatHold{Free: free}, rules, prompt(f, past, q, c.Now()), maxTokens)

	var full errNoRoom

	switch {
	case errors.As(err, &full):
		// The free part can be used up while the day's is not.
		if c.Open() && full.free {
			return Answer{}, whyFree
		}

		return Answer{}, whyAway
	case err != nil:
		c.Logf("the chat: %v", err)

		return Answer{}, whyFailed
	case ref != nil && c.Open():
		return Answer{}, whyFailed
	case ref != nil:
		return Answer{}, whyAway
	}

	return check(r, f), ""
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

	return View{On: true, Open: c.proven && c.roomLeft(now), Away: c.last, At: c.lastAt, Look: c.look, Spent: !c.roomLeft(now), Model: c.gate.model, DailyUSD: float64(c.budget) / nano}
}
