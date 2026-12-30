// Package ask is the chat for visitors: a question about a service, an error
// message or this site, answered by a small model from what the site itself
// has read.
//
// Three things hold it in. The model gets the readings and the site's own
// words, found here before it is asked, and what it says of a status is held
// against them again before anybody reads it (check.go). Money: no call starts
// unless the most it can cost still fits the day's budget, which one statement
// in the database holds (store.HoldChat). And nobody can flood it: one question
// without an account, some twenty a day with one, few at once.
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
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/httpx"
	"github.com/opensi-health/opensi-health/internal/store"
)

// The limits. The pages that name one read it from here.
const (
	// PerDay is how many questions a signed-in person has on a UTC day.
	PerDay = 20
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
)

// How long the chat stays away after the gateway said no.
const (
	lookSoon  = time.Minute      // one question may have been the cause
	lookFirst = 2 * time.Minute  // doubled each time, up to lookLast
	lookLast  = 30 * time.Minute // and at once for the key, the credit or the budget
)

// Repo is where the money and the counts are. *store.Store implements it.
type Repo interface {
	HoldChat(ctx context.Context, h store.ChatHold, budget, freeBudget int64) (bool, error)
	SettleChat(ctx context.Context, h store.ChatHold, cost int64, answered bool) error
	ChatSpent(ctx context.Context, day time.Time) (spent, free int64, err error)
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

	gate         *gateway
	budget, free int64
	secret       []byte

	slots         chan struct{}
	network, site *httpx.Limiter

	mu      sync.Mutex
	busy    map[string]bool // who has a question under way
	proven  bool            // the gateway answered since it last said no
	look    time.Time       // when to ask it again
	misses  int
	last    string // what it said last, for Admin
	lastAt  time.Time
	spent   int64
	spentF  int64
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

	g, err := newGateway(o.Settings.URL, o.Settings.Key, o.Settings.Model, o.Settings.Client)
	if err != nil {
		return nil, err
	}

	secret := o.Secret
	if secret == "" {
		secret = httpx.Token(32)
	}

	c := &Chat{
		Options: o, gate: g, budget: int64(math.Round(o.Settings.DailyUSD * nano)), secret: []byte("chat|" + secret),
		slots: make(chan struct{}, atOnce), busy: map[string]bool{}, refused: map[string]int{},
		network: httpx.NewLimiter(freePerNetwork, 24*time.Hour), site: httpx.NewLimiter(freePerSite, 24*time.Hour),
	}
	c.free = int64(float64(c.budget) * FreeShare)
	c.network.SetClock(o.Now)
	c.site.SetClock(o.Now)

	return c, nil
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
func (c *Chat) typical() int64 { return c.cost(maxPrompt, maxTokens) }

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

// roomLeft: c.mu held. A new day has its whole budget.
func (c *Chat) roomLeft(now time.Time) bool {
	return c.day != dayOf(now) && c.budget >= c.typical() || c.day == dayOf(now) && c.spent+c.typical() <= c.budget
}

func (c *Chat) freeRoom(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.day != dayOf(now) || c.spentF+c.typical() <= c.free
}

// Tick runs once a minute: it reads what the day has cost, writes down what
// was refused and, where the gateway has not answered yet or said no, asks it
// again once it is time.
func (c *Chat) Tick(ctx context.Context) {
	c.flush(ctx)

	now := c.Now()

	spent, free, err := c.Repo.ChatSpent(ctx, now)
	if err != nil {
		c.Logf("the chat: what today cost could not be read: %v", err)

		return
	}

	c.mu.Lock()
	c.day, c.spent, c.spentF = dayOf(now), spent, free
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
type errNoRoom struct{ free bool }

func (errNoRoom) Error() string { return "the day's budget is used up" }

// pay makes one call inside the budget: it holds the most the call can cost,
// makes it, and puts its real cost in place of that.
func (c *Chat) pay(ctx context.Context, h store.ChatHold, system string, turns []Turn, most int) (Reply, *refusal, error) {
	h.Day, h.Amount = c.Now(), c.most(system, turns, most)

	ok, err := c.Repo.HoldChat(ctx, h, c.budget, c.free)
	if err != nil {
		return Reply{}, nil, err
	}

	if !ok {
		// Another instance may have spent it: read it again before saying so.
		if spent, free, err := c.Repo.ChatSpent(ctx, h.Day); err == nil {
			c.mu.Lock()
			c.day, c.spent, c.spentF = dayOf(h.Day), spent, free
			c.mu.Unlock()
		}

		return Reply{}, nil, errNoRoom{free: h.Free}
	}

	// The visitor may leave: the call is paid for all the same, and its cost is
	// written down.
	ctx = context.WithoutCancel(ctx)

	r, ref := c.gate.call(ctx, system, turns, most)
	cost := c.charge(h, r, ref)

	c.mu.Lock()
	if d := dayOf(h.Day); d >= c.day {
		if d > c.day {
			c.day, c.spent, c.spentF = d, 0, 0
		}

		c.spent += cost
		if h.Free {
			c.spentF += cost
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

// charge is what a call cost. One with no count of tokens, or answered by a
// model we did not ask for, counts as the most it can have cost.
func (c *Chat) charge(h store.ChatHold, r Reply, ref *refusal) int64 {
	switch {
	case ref != nil && !ref.Charged:
		return 0
	case ref != nil, !r.HasTokens:
		return h.Amount
	case r.Model != "" && !strings.Contains(r.Model, bareModel(c.gate.model)):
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
	c.mu.Unlock()

	if !was {
		c.Logf("the chat is open: the gateway answers")
	}
}

// miss: it said no, or nothing. The chat goes away until a look says otherwise.
func (c *Chat) miss(r *refusal) {
	now := c.Now()

	c.mu.Lock()

	wait := lookLast

	switch {
	case r.Ours && c.misses == 0:
		wait = lookSoon
	case !r.Hard:
		wait = min(lookFirst<<min(c.misses, 10), lookLast)
	}

	if r.After > wait {
		wait = r.After
	}

	same := c.last == r.Say
	c.misses++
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
