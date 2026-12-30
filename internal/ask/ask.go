// Package ask is the chat for visitors: a question about a service, an error
// message or this site, answered by a small model from what the site itself
// has read.
//
// Three things hold it in. The model gets the readings and the site's own
// words, found here before it is asked, and what it says of a status is held
// against them again before anybody reads it (check.go). Money: no call starts
// unless the most it can cost still fits the day's budget, which one statement
// in the database holds (store.HoldChat). And nobody can flood it: one question
// without an account, a number a day with one (settings.go), few at once.
//
// Where it can't answer (switched off, no key, the day's budget used up, the
// gateway says no) no page shows it, and the rest of the site is as it was.
//
// What people ask is in no log, no table and no statistics of ours. The
// conversation is kept by the visitor's own browser, which sends the last few
// answers back with a mark that shows they are ours.
package ask

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"gofr.dev/pkg/gofr/ai"

	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The limits. The pages that name one read it from here.
const (
	// MaxQuestion is the longest question, in characters: room for an error
	// message with a few lines around it.
	MaxQuestion = 1000
	// maxPast is how many earlier questions go along with a new one.
	maxPast = 3
	// KeptFor is how long an earlier answer can be sent back, and the browser
	// keeps the conversation.
	KeptFor = 2 * time.Hour
	// CookieDays is how long a browser that had its free question is known.
	CookieDays = 30

	// freePerNetwork and freePerSite are the free questions of a network and of
	// a whole customer's range in a day: a cleared cookie gives no new one for
	// long, and people behind one address have a few.
	freePerNetwork = 3
	freePerSite    = 12

	// atOnce is how many calls run at a time, for everybody together.
	atOnce = 4

	// FreeShare is the part of a day's budget that questions without an
	// account can use, so that no flood of them shuts out who signed in.
	FreeShare = 0.40
	// SharedShare is the same for those and Free accounts together: the rest of
	// the day is for who pays.
	SharedShare = 0.80
)

// Who is asking, for the limits.
type Who int

const (
	Guest Who = iota // without an account
	Free
	Pro // on a paid plan, or its trial
)

// How long the chat stays away after the gateway said no.
const (
	lookSoon  = time.Minute      // one question may have been the cause
	lookFirst = 2 * time.Minute  // doubled each time, up to lookLast
	lookLast  = 30 * time.Minute // and at once for the key, the credit or the budget
)

// Repo is where the money and the counts are. *store.Store implements it.
type Repo interface {
	HoldChat(ctx context.Context, h store.ChatHold, b store.ChatBudget) (bool, error)
	SettleChat(ctx context.Context, h store.ChatHold, cost int64, answered bool) error
	ChatSpent(ctx context.Context, day time.Time) (store.ChatBudget, error)
	TakeChatTurn(ctx context.Context, user uint64, day time.Time, most int) (n int, ok bool, err error)
	GiveChatTurn(ctx context.Context, user uint64, day time.Time) error
	ChatTurns(ctx context.Context, user uint64, day time.Time) (int, error)
	AddChatRefusals(ctx context.Context, day time.Time, byWhy map[string]int) error
}

// Options is what a chat is built from.
type Options struct {
	Settings Settings
	Repo     Repo
	Facts    func(question string, before []string) Facts
	// At is the reading of the listed service that an address belongs to.
	At     func(host string) (Facts, bool)
	Price  config.Price // of the model, in dollars per million tokens
	Secret string
	Now    func() time.Time
	Logf   func(format string, args ...any)
}

// nano is a billionth of a dollar, the unit the budget is counted in.
const nano = 1e9

// Chat is the whole of it.
type Chat struct {
	Options

	model  *Model
	budget store.ChatBudget
	secret []byte

	slots         chan struct{}
	network, site *httpx.Limiter
	forgiven      *httpx.Limiter

	mu      sync.Mutex
	llm     ai.LLM          // the model as GoFr hands it out, nil until Use
	busy    map[string]bool // who has a question under way
	proven  bool            // the gateway answered since it last said no
	ever    bool            // it answered since the program started
	hard    bool            // its last no does not pass by itself
	look    time.Time       // when to ask it again
	misses  int
	lost    bool   // the last call got lost, and the one before did not
	last    string // what it said last, for Admin
	lastAt  time.Time
	spent   store.ChatBudget
	day     string
	refused map[string]int
	refDay  time.Time
}

// New builds the chat. It is not open until Tick has seen the gateway answer.
func New(o Options) (*Chat, error) {
	if o.Now == nil {
		o.Now = time.Now
	}

	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}

	m, err := newModel(o.Settings.URL, o.Settings.Key, o.Settings.Model)
	if err != nil {
		return nil, err
	}

	secret := o.Secret
	if secret == "" {
		secret = httpx.Token(32)
	}

	c := &Chat{
		Options: o, model: m, secret: []byte("chat|" + secret), forgiven: newForgiven(),
		slots: make(chan struct{}, atOnce), busy: map[string]bool{}, refused: map[string]int{},
		network: httpx.NewLimiter(max(freePerNetwork, o.Settings.Guest), 24*time.Hour), site: httpx.NewLimiter(max(freePerSite, o.Settings.Guest), 24*time.Hour),
	}
	day := math.Round(o.Settings.DailyUSD * nano)
	c.budget = store.ChatBudget{Day: int64(day), Free: int64(day * FreeShare), Shared: int64(day * SharedShare)}
	m.open = c.Open
	c.network.SetClock(o.Now)
	c.site.SetClock(o.Now)
	c.forgiven.SetClock(o.Now)

	return c, nil
}

// Model is what cmd/opensi registers with GoFr, under LLMName.
func (c *Chat) Model() *Model { return c.model }

// Use gives the chat the registered model as GoFr's context hands it out. The
// chat opens once Tick has seen that answer.
func (c *Chat) Use(l ai.LLM) {
	c.mu.Lock()
	c.llm = l
	c.mu.Unlock()
}

// PerDay is how many questions w has: on a UTC day with an account, and in all
// without one.
func (c *Chat) PerDay(w Who) int {
	switch w {
	case Pro:
		return c.Settings.Pro
	case Free:
		return c.Settings.Free
	}

	return c.Settings.Guest
}

func dayOf(t time.Time) string { return t.UTC().Format("2006-01-02") }

// cost is what tokens come to, never less than they do.
func (c *Chat) cost(in, out int) int64 {
	return int64(math.Ceil((float64(in)*c.Price.In + float64(out)*c.Price.Out) * nano / 1e6))
}

// most is the most a call can cost. A token is at least one byte of what was
// sent, so the length of the text is more than it can be billed for; the frame
// around the messages is allowed for beside it.
func (c *Chat) most(system string, turns []Turn, out int) int64 {
	n := len(system) + 600
	for _, t := range turns {
		n += len(t.Content) + 40
	}

	return c.cost(n, out)
}

// typical is what has to be left for the chat to be shown: the most that a
// question with a long answer can cost.
func (c *Chat) typical() int64 { return c.cost(maxPrompt+len(topicRule), maxTokens) }

// Open reports whether the chat can answer now. It reads memory only.
func (c *Chat) Open() bool {
	if c == nil {
		return false
	}

	now := c.Now()

	c.mu.Lock()
	defer c.mu.Unlock()

	return c.proven && c.roomLeft(now)
}

// Offered reports whether a page may speak of the chat as something there is,
// such as the prices: it answered, and is not away for good. A day whose budget
// is used up and a gateway that is busy change nothing of that.
func (c *Chat) Offered() bool {
	if c == nil {
		return false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	return c.ever && !c.hard
}

// roomLeft: c.mu held. A new day has its whole budget.
func (c *Chat) roomLeft(now time.Time) bool {
	return c.day != dayOf(now) && c.budget.Day >= c.typical() || c.day == dayOf(now) && c.spent.Day+c.typical() <= c.budget.Day
}

// roomFor is why w can't ask now although the chat is open, or "": the parts of
// the day's budget that are not for everybody.
func (c *Chat) roomFor(w Who, now time.Time) string {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch {
	case w == Pro || c.day != dayOf(now):
		return ""
	case c.spent.Shared+c.typical() > c.budget.Shared:
		return whyShared
	case w == Guest && c.spent.Free+c.typical() > c.budget.Free:
		return whyFree
	}

	return ""
}

// Tick runs once a minute: it reads what the day has cost, writes down what
// was refused and, where the gateway has not answered yet or said no, asks it
// again once it is time.
func (c *Chat) Tick(ctx context.Context) {
	c.flush(ctx)

	now := c.Now()

	spent, err := c.Repo.ChatSpent(ctx, now)
	if err != nil {
		c.Logf("the chat: what today cost could not be read: %v", err)

		return
	}

	c.mu.Lock()
	c.day, c.spent = dayOf(now), spent
	due := !c.proven && !now.Before(c.look) && c.roomLeft(now)
	c.mu.Unlock()

	if due {
		c.askWhether(ctx)
	}
}

// askWhether is a look at the gateway: a call of a few words. The chat is shown
// once it was answered, so nobody meets a chat that can't answer.
func (c *Chat) askWhether(ctx context.Context) {
	turns := []Turn{{"user", "Reply with the one word: ready"}}

	r, ref, err := c.pay(ctx, store.ChatHold{Look: true}, "", turns, lookTokens)
	if err != nil {
		c.Logf("the chat: %v", err)

		return
	}

	if ref == nil && r.Text == "" {
		c.miss(&refusal{Say: "200 with no text in the answer", Hard: true})
	}
}

// errNoRoom is a call that did not fit the budget.
var errNoRoom = errors.New("the day's budget is used up")

// pay makes one call inside the budget: it holds the most the call can cost,
// makes it, and puts its real cost in place of that.
func (c *Chat) pay(ctx context.Context, h store.ChatHold, system string, turns []Turn, most int) (Reply, *refusal, error) {
	h.Day, h.Amount = c.Now(), c.most(system, turns, most)

	ok, err := c.Repo.HoldChat(ctx, h, c.budget)
	if err != nil {
		return Reply{}, nil, err
	}

	if !ok {
		// Another instance may have spent it: read it again before saying so.
		if spent, err := c.Repo.ChatSpent(ctx, h.Day); err == nil {
			c.mu.Lock()
			c.day, c.spent = dayOf(h.Day), spent
			c.mu.Unlock()
		}

		return Reply{}, nil, errNoRoom
	}

	// The visitor may leave: the call is paid for all the same, and its cost is
	// written down.
	ctx = context.WithoutCancel(ctx)

	r, ref := c.ask(ctx, system, turns, most)
	cost := c.charge(h, r, ref)

	c.mu.Lock()
	if d := dayOf(h.Day); d >= c.day {
		if d > c.day {
			c.day, c.spent = d, store.ChatBudget{}
		}

		c.spent.Day += cost
		if h.Free {
			c.spent.Free += cost
		}

		if !h.Pro && !h.Look {
			c.spent.Shared += cost
		}
	}
	c.mu.Unlock()

	if ref != nil {
		c.miss(ref)
	} else {
		c.hit()
	}

	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Not settled, the whole hold stays spent: too much, never too little.
	if err := c.Repo.SettleChat(sctx, h, cost, ref == nil && r.Text != ""); err != nil {
		c.Logf("the chat: the cost of a call could not be written, and counts as the most it can be: %v", err)
	}

	return r, ref, nil
}

func (c *Chat) ask(ctx context.Context, system string, turns []Turn, most int) (Reply, *refusal) {
	c.mu.Lock()
	l := c.llm
	c.mu.Unlock()

	if l == nil {
		return Reply{}, &refusal{Say: "it is not set up", Hard: true}
	}

	return call(ctx, l, system, turns, most)
}

// charge is what a call cost. One with no count of tokens, or answered by a
// model we did not ask for, counts as the most it can have cost.
func (c *Chat) charge(h store.ChatHold, r Reply, ref *refusal) int64 {
	switch {
	case ref != nil && !ref.Charged:
		return 0
	case ref != nil, !r.HasTokens:
		return h.Amount
	case r.Model != "" && !strings.Contains(r.Model, bareModel(c.model.ModelName())):
		c.Logf("the chat: the gateway answered with another model than the one in AI_CHAT_MODEL: counted at the most the call can cost")

		return max(h.Amount, c.cost(r.In, r.Out))
	}

	return c.cost(r.In, r.Out)
}

// bareModel is a model's own name, without the provider some gateways put
// before it.
func bareModel(m string) string { return m[strings.LastIndexByte(m, '/')+1:] }

// hit: the gateway answered.
func (c *Chat) hit() {
	c.mu.Lock()
	was := c.proven
	c.proven, c.misses, c.last, c.lastAt = true, 0, "", c.Now()
	c.ever, c.hard, c.lost = true, false, false
	c.mu.Unlock()

	if !was {
		c.Logf("the chat is open: the gateway answers")
	}
}

// miss: it said no, or nothing. The chat goes away until a look says otherwise.
// One call that got lost is no reason yet: only who asked it goes without.
func (c *Chat) miss(r *refusal) {
	now := c.Now()

	c.mu.Lock()

	if r.Once && c.proven && !c.lost {
		c.lost = true
		c.mu.Unlock()
		c.Logf("the chat: one question got no answer: %s", r.Say)

		return
	}

	wait := lookLast

	switch {
	case r.Ours && c.misses == 0:
		wait = lookSoon
	case !r.Hard:
		wait = min(lookFirst<<min(c.misses, 10), lookLast)
	}

	same := c.last == r.Say
	c.misses++
	c.lost, c.hard = false, r.Hard
	c.proven, c.last, c.lastAt, c.look = false, r.Say, now, now.Add(wait)
	c.mu.Unlock()

	// Once for each kind, not at every look.
	if !same {
		c.Logf("the chat is away: the gateway said %s. It is asked again at %s", r.Say, now.Add(wait).UTC().Format("15:04 UTC"))
	}
}

// refuse counts a question that was turned down. It is written once a minute.
func (c *Chat) refuse(why string) {
	now := c.Now()

	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.refused) == 0 {
		c.refDay = now
	}

	c.refused[why]++
}

func (c *Chat) flush(ctx context.Context) {
	c.mu.Lock()
	rows, day := c.refused, c.refDay
	c.refused = map[string]int{}
	c.mu.Unlock()

	if len(rows) == 0 {
		return
	}

	if err := c.Repo.AddChatRefusals(ctx, day, rows); err != nil {
		c.Logf("the chat: the count of what was refused could not be written: %v", err)
	}
}

// begin takes a place for one question of who: one at a time for each, and few
// for all. why is "" when it has one.
func (c *Chat) begin(who string) (done func(), why string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.busy[who] {
		return nil, whyTwice
	}

	select {
	case c.slots <- struct{}{}:
	default:
		return nil, whyBusy
	}

	c.busy[who] = true

	return func() {
		c.mu.Lock()
		delete(c.busy, who)
		c.mu.Unlock()

		<-c.slots
	}, ""
}

// Past is one earlier question with its answer, as the browser sends it back.
type Past struct {
	Q    string `json:"q"`
	A    string `json:"a"`
	Mark string `json:"m"`
}

// mark shows that an answer is ours, so nobody can put words in the model's
// mouth. It holds for KeptFor.
func (c *Chat) mark(q, a string, at int64) string {
	m := hmac.New(sha256.New, c.secret)
	m.Write([]byte(strconv.FormatInt(at, 10) + "|" + strconv.Itoa(len(q)) + "|" + q + "|" + a))

	return strconv.FormatInt(at, 10) + "." + hex.EncodeToString(m.Sum(nil)[:16])
}

// ours are the last few that carry a mark of ours.
func (c *Chat) ours(past []Past) []Past {
	var out []Past

	for _, p := range past[max(0, len(past)-maxPast):] {
		at, err := strconv.ParseInt(strings.SplitN(p.Mark, ".", 2)[0], 10, 64)
		if err != nil || c.Now().Sub(time.Unix(at, 0)) > KeptFor || len(p.Q) > 4*MaxQuestion || !httpx.Equal(p.Mark, c.mark(p.Q, p.A, at)) {
			continue
		}

		out = append(out, p)
	}

	return out
}
