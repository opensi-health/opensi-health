package ask

import (
	"context"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/store"
)

var bg = context.Background()

func mustAsk(t *testing.T, c *Chat, q string) Answer {
	t.Helper()

	a, why := c.Answer(bg, q, nil, false)
	if why != "" {
		t.Fatalf("%q was not answered: %s", q, why)
	}

	return a
}

func TestItOpensOnceTheGatewayAnswered(t *testing.T) {
	f := newFixture(t, 1)
	if f.Open() {
		t.Fatal("open before the gateway was asked")
	}

	f.Tick(bg)

	if !f.Open() {
		t.Fatal("not open after an answer")
	}

	if got := f.gw.auth[0]; got != "Bearer "+testKey+" /v1/messages 2023-06-01" {
		t.Errorf("the call was made as %q", got)
	}

	f.Tick(bg)

	if n := len(f.gw.requests()); n != 1 {
		t.Errorf("%d calls: a gateway that answers is not asked again", n)
	}
}

func TestOneCallAndNoTools(t *testing.T) {
	f := newFixture(t, 1)
	f.Tick(bg)
	mustAsk(t, f.Chat, "Is Claude down?")

	got := f.gw.requests()
	if len(got) != 2 {
		t.Fatalf("%d calls, want the look and one question", len(got))
	}

	in := got[1]
	if in.Model != "claude-haiku-5-5" || in.Output.Effort != "low" || in.MaxTokens != maxTokens || in.System != rules {
		t.Errorf("the request is %+v", in)
	}

	last := in.Messages[len(in.Messages)-1].Content
	if !strings.Contains(last, "Anthropic’s status page reports no problem") || !strings.Contains(last, "<question>Is Claude down?</question>") {
		t.Errorf("the facts are not in it:\n%s", last)
	}
}

// ---- money ----

func TestARealCostTakesThePlaceOfTheHold(t *testing.T) {
	f := newFixture(t, 1)
	f.Tick(bg)

	before, _, _ := f.db.ChatSpent(bg, f.now())
	mustAsk(t, f.Chat, "Is Claude down?")

	after, _, _ := f.db.ChatSpent(bg, f.now())
	// 900 tokens in and 60 out: $0.00012.
	if got := after - before; got != 120_000 {
		t.Errorf("a question cost %d billionths, want 120000", got)
	}
}

func TestACallThatCannotBeCountedCostsTheMost(t *testing.T) {
	for name, say := range map[string]func(http.ResponseWriter, wireRequest){
		"no usage":       deny(200, `{"type":"message","model":"claude-haiku-5-5","content":[{"type":"text","text":"Hello."}],"stop_reason":"end_turn"}`),
		"a dearer model": deny(200, `{"type":"message","model":"claude-opus-5-5","content":[{"type":"text","text":"Hello."}],"stop_reason":"end_turn","usage":{"input_tokens":9,"output_tokens":9}}`),
		"a 500":          deny(500, `oops`),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, 1)
			f.Tick(bg)
			f.gw.set(say)

			before, _, _ := f.db.ChatSpent(bg, f.now())
			_, _ = f.Answer(bg, "Is Claude down?", nil, false)

			after, _, _ := f.db.ChatSpent(bg, f.now())
			if got := after - before; got < 600_000 {
				t.Errorf("counted at %d billionths: that is less than the call can have cost", got)
			}
		})
	}
}

func TestAC1TheBudgetHoldsWithCallsSideBySide(t *testing.T) {
	f := newFixture(t, 1)
	f.Tick(bg)

	// Room for three calls at the most each can cost, and thirty come at once.
	turns := []Turn{{"user", strings.Repeat("a", 4000)}}
	one := f.most("", turns, 1000)
	f.budget = f.db.day(f.now()).Spent + 3*one + one/2
	f.gw.set(func(w http.ResponseWriter, _ wireRequest) {
		time.Sleep(20 * time.Millisecond)
		ok(w, "Yes.", 4600, 1000)
	})

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		full int
	)

	for range 30 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if _, _, err := f.pay(bg, store.ChatHold{}, "", turns, 1000); err != nil {
				mu.Lock()
				full++
				mu.Unlock()
			}
		}()
	}

	wg.Wait()

	if spent, _, _ := f.db.ChatSpent(bg, f.now()); spent > f.budget {
		t.Errorf("spent %d of a budget of %d", spent, f.budget)
	}

	if full != 27 {
		t.Errorf("%d calls were turned down, want 27", full)
	}
}

func TestASpentBudgetClosesItUntilTheNextDay(t *testing.T) {
	f := newFixture(t, .005)
	f.Tick(bg)

	if !f.Open() {
		t.Fatal("not open with a budget of half a cent")
	}

	f.gw.set(func(w http.ResponseWriter, _ wireRequest) { ok(w, "Hello.", 20000, 3000) })
	mustAsk(t, f.Chat, "Is Claude down?")

	if f.Open() {
		t.Fatal("open with less left than a question can cost")
	}

	calls := len(f.gw.requests())
	f.pass(10 * time.Minute)
	f.Tick(bg)

	if f.Open() || len(f.gw.requests()) != calls {
		t.Error("a spent budget is not looked past, and costs no call")
	}

	// A restart changes nothing of it: the day's cost is in the database.
	again := f.build(t, .005)
	again.Tick(bg)

	if again.Open() || len(f.gw.requests()) != calls {
		t.Error("a restart gave the day a new budget")
	}

	f.pass(16 * time.Hour)
	f.gw.set(nil)
	f.Tick(bg)

	if !f.Open() {
		t.Error("not open on the next day")
	}
}

func TestAC1FreeQuestionsLeaveRoomForWhoSignedIn(t *testing.T) {
	f := newFixture(t, .01)
	f.Tick(bg)
	f.gw.set(func(w http.ResponseWriter, _ wireRequest) { ok(w, "Hello.", 9000, 200) })

	n := 0
	for ; n < 50; n++ {
		if _, why := f.Answer(bg, "Is Claude down?", nil, true); why != "" {
			if why != whyFree {
				t.Fatalf("turned down as %q, want %q", why, whyFree)
			}

			break
		}
	}

	if _, free, _ := f.db.ChatSpent(bg, f.now()); free > f.free || n == 0 {
		t.Errorf("%d free questions cost %d of %d", n, free, f.free)
	}

	if !f.Open() {
		t.Fatal("free questions closed the chat")
	}

	mustAsk(t, f.Chat, "Is Claude down?")
}

func TestNoBudgetAndNoPriceIsNoChat(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	if s, _ := Read(get(map[string]string{EnvKey: "k"})); s.On {
		t.Error("on without AI_CHAT")
	}

	for name, m := range map[string]map[string]string{
		"no key":          {EnvOn: "on"},
		"a budget of 0":   {EnvOn: "on", EnvKey: "k", EnvDaily: "0"},
		"a budget of nan": {EnvOn: "on", EnvKey: "k", EnvDaily: "NaN"},
		"no number":       {EnvOn: "on", EnvKey: "k", EnvDaily: "one dollar"},
		"a key and more":  {EnvOn: "on", EnvKey: "k k"},
	} {
		if _, problem := Read(get(m)); problem == "" {
			t.Errorf("%s: no problem was seen", name)
		}
	}

	s, problem := Read(get(map[string]string{EnvOn: "on", EnvKey: "k"}))
	if problem != "" || s.DailyUSD != 1 || s.Model != DefaultModel {
		t.Errorf("as shipped: %+v %q", s, problem)
	}

	cost := &config.Cost{Prices: map[string]config.Price{"default": {In: 50, Out: 250}, DefaultModel: {In: .1, Out: .5}}}
	if _, ok := PriceOf(cost, "some-model"); ok {
		t.Error("a model with no price has one")
	}

	if p, ok := PriceOf(cost, "anthropic/"+DefaultModel); !ok || p.Out != .5 {
		t.Error("a name with its provider has no price")
	}
}

func TestTheKeyGoesOnlyOverHTTPS(t *testing.T) {
	for _, raw := range []string{"http://api.zop.dev/ai-gateway", "ftp://x", "https://user:pass@x", "x", "http://localhost.evil.example"} {
		if _, err := newGateway(raw, "k", "", nil); err == nil {
			t.Errorf("%s was taken", raw)
		}
	}

	g, err := newGateway("", "k", "", nil)
	if err != nil || g.url != "https://api.zop.dev/ai-gateway/v1/messages" {
		t.Errorf("the address is %v %v", g, err)
	}
}

func TestARedirectIsNotFollowed(t *testing.T) {
	other := newFakeGateway(t)
	f := newFixture(t, 1)
	f.gw.set(func(w http.ResponseWriter, _ wireRequest) { w.Header().Set("Location", other.URL); w.WriteHeader(307) })
	f.Tick(bg)

	if f.Open() || len(other.requests()) != 0 {
		t.Error("the key went where a redirect led")
	}
}

// ---- a gateway that says no ----

func TestAC4EveryRefusalHidesTheChat(t *testing.T) {
	secret := "what the visitor asked"

	for name, c := range map[string]struct {
		say  func(http.ResponseWriter, wireRequest)
		wait time.Duration // until it is asked again
		cost bool
	}{
		"key wrong":          {deny(401, `{"type":"error","error":{"type":"authentication_error","message":"`+secret+`"}}`), lookLast, false},
		"budget, 402":        {deny(402, `{"error":{"code":"budget_exceeded","message":"x"}}`), lookLast, false},
		"budget, 403":        {deny(403, `{"error":"budget_exceeded"}`), lookLast, false},
		"budget, 429":        {deny(429, `{"error":{"type":"rate_limit_error"}}`), lookFirst, false},
		"no credits, 400":    {deny(400, `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low"}}`), lookSoon, false},
		"no such address":    {deny(404, `<html>no</html>`), lookLast, false},
		"overloaded":         {deny(529, `{"type":"error","error":{"type":"overloaded_error"}}`), lookFirst, false},
		"down":               {deny(502, `bad gateway`), lookFirst, true},
		"no with a 200":      {deny(200, `{"type":"error","error":{"type":"billing_error"}}`), lookLast, false},
		"a page with a 200":  {deny(200, `<html>sign in</html>`), lookLast, true},
		"nothing with a 200": {deny(200, `{}`), lookLast, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, 1)
			f.Tick(bg)
			f.gw.set(c.say)

			before, _, _ := f.db.ChatSpent(bg, f.now())

			if a, why := f.Answer(bg, "Is Claude down?", nil, false); why != whyAway || a.Text != "" {
				t.Fatalf("the visitor got %q (%s)", a.Text, why)
			}

			after, _, _ := f.db.ChatSpent(bg, f.now())
			if (after > before) != c.cost {
				t.Errorf("it cost %d", after-before)
			}

			if f.Open() {
				t.Fatal("still open")
			}

			if strings.Contains(f.logged(), secret) || strings.Contains(f.logged(), testKey) || strings.Contains(f.View().Away, secret) {
				t.Errorf("words of the call were written down: %s", f.logged())
			}

			calls := len(f.gw.requests())
			f.pass(c.wait - time.Second)
			f.Tick(bg)

			if n := len(f.gw.requests()); n != calls {
				t.Error("asked again too soon")
			}

			f.pass(time.Second)
			f.Tick(bg)

			if n := len(f.gw.requests()); n != calls+1 || f.Open() {
				t.Errorf("%d more calls, open %v; want one look, and closed", n-calls, f.Open())
			}

			// It answers again: the chat is back by itself.
			f.gw.set(nil)
			f.pass(lookLast)
			f.Tick(bg)

			if !f.Open() {
				t.Error("it did not come back")
			}
		})
	}
}

func TestAC4AGatewayThatStaysAwayIsAskedLessAndLess(t *testing.T) {
	f := newFixture(t, 1)
	f.gw.set(deny(503, ``))

	for range 24 * 60 {
		f.Tick(bg)
		f.pass(time.Minute)
	}

	if n := len(f.gw.requests()); n > 55 {
		t.Errorf("%d looks in a day", n)
	}

	if n := strings.Count(f.logged(), "is away"); n != 1 {
		t.Errorf("the log says so %d times", n)
	}

}

func TestAGatewayOutOfReach(t *testing.T) {
	f := newFixture(t, 1)
	f.Tick(bg)
	f.gw.Close()

	before, _, _ := f.db.ChatSpent(bg, f.now())
	if _, why := f.Answer(bg, "Is Claude down?", nil, false); why != whyAway || f.Open() {
		t.Errorf("open %v, %s", f.Open(), why)
	}

	if after, _, _ := f.db.ChatSpent(bg, f.now()); after != before {
		t.Error("a call that was never made cost something")
	}
}

func TestADatabaseThatIsAwayMakesNoCall(t *testing.T) {
	f := newFixture(t, 1)
	f.Tick(bg)
	f.db.broken = true

	if _, why := f.Answer(bg, "Is Claude down?", nil, false); why != whyFailed || len(f.gw.requests()) != 1 {
		t.Errorf("%s, %d calls", why, len(f.gw.requests()))
	}
}

func TestTheCeilingIsAboveWhatAnyTextCosts(t *testing.T) {
	f := newFixture(t, 1)

	// The worst a text can do is one token a byte.
	in := prompt(sources(t).Find("Is OpenAI down and Claude and Gemini, and why?", nil), nil, strings.Repeat("ß", MaxQuestion), testNow)
	bytes := size(in) + len(rules)

	if most := f.most(rules, in, maxTokens); most < f.cost(bytes, maxTokens) || most > f.typical() {
		t.Errorf("held %d for %d bytes, room is asked for %d", most, bytes, f.typical())
	}

	if usd := float64(f.typical()) / nano; math.Abs(usd-.0024) > 1e-9 {
		t.Errorf("a question can cost $%v at the very most", usd)
	}
}
