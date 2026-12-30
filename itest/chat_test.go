//go:build integration

package itest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// gateway stands in for the AI gateway: this machine, no real call.
type gateway struct {
	*httptest.Server

	code         atomic.Int64 // 0 answers
	calls        atomic.Int64
	last         atomic.Value
	inTok, outTk atomic.Int64
}

func newGateway(t *testing.T) *gateway {
	t.Helper()

	g := &gateway{}
	g.inTok.Store(1000)
	g.outTk.Store(100)
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		g.calls.Add(1)
		g.last.Store(string(b))

		if c := g.code.Load(); c != 0 {
			w.WriteHeader(int(c))
			fmt.Fprint(w, `{"error":{"type":"budget_exceeded","message":"no"}}`)

			return
		}

		fmt.Fprintf(w, `{"model":"claude-haiku-5-5","choices":[{"message":{"role":"assistant","content":"Open Error help and paste your message there [1]."},"finish_reason":"stop"}],"usage":{"prompt_tokens":%d,"completion_tokens":%d}}`, g.inTok.Load(), g.outTk.Load())
	}))
	t.Cleanup(g.Close)

	return g
}

func chatEnv(g *gateway, usd string) map[string]string {
	return map[string]string{"AI_CHAT": "on", "AI_GATEWAY_KEY": "itest-key-0000", "AI_GATEWAY_URL": g.URL, "AI_CHAT_DAILY_USD": usd}
}

type said struct {
	OK, Open, In            bool
	Next, Q, A, M, Why, Say string
	Left, Of                int
}

func (b *browser) asks(q string) (int, said) {
	b.p.t.Helper()

	var s said

	a := b.post("/ask/send", url.Values{"q": {q}})
	if err := json.Unmarshal([]byte(a.body), &s); err != nil {
		b.p.t.Fatalf("%d: %s", a.code, a.body)
	}

	return a.code, s
}

func (p *proc) chatShows() bool {
	_, body := p.get("/")
	_, help := p.get("/down-or-me")

	return strings.Contains(string(body), `id="ask"`) && strings.Contains(string(help), `id="ask"`)
}

// AC3: without AI_CHAT there is no address, no button and no line about it.
func TestAC3ChatOffIsNotThere(t *testing.T) {
	h := setup(t)
	name, _ := h.newDB()
	h.migrate(name)

	p := h.start("chatoff", name, nil)

	for _, path := range []string{"/ask/state"} {
		if code, _ := p.get(path); code != http.StatusNotFound {
			t.Errorf("%s answers %d", path, code)
		}
	}

	for _, path := range []string{"/", "/down-or-me", "/privacy", "/pricing"} {
		if code, body := p.get(path); code != 200 || strings.Contains(string(body), "ask.js") || strings.Contains(string(body), `id="ask"`) || strings.Contains(string(body), "AI gateway") || strings.Contains(string(body), "Ask our AI") {
			t.Errorf("%s (%d) speaks of the chat", path, code)
		}
	}

	if _, body := p.get("/.well-known/health"); strings.Contains(string(body), "claude-haiku") {
		t.Error("a model is registered with GoFr")
	}

	if a := p.browser().post("/ask/send", url.Values{"q": {"Hi"}}); a.code != http.StatusNotFound && a.code != http.StatusMethodNotAllowed {
		t.Errorf("a question answers %d", a.code)
	}
}

func TestAC1TheChatFromAFirstQuestionToAnEmptyBudget(t *testing.T) {
	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	g := newGateway(t)
	p := h.start("chat", name, chatEnv(g, "0.02"))

	eventually(t, 130*time.Second, "the chat to show after a first answer of the gateway", p.chatShows)

	if n := g.calls.Load(); n != 1 {
		t.Errorf("%d calls before any question", n)
	}

	if code, body := p.get("/privacy"); code != 200 || !strings.Contains(string(body), "gateway") || !strings.Contains(string(body), "Anthropic") {
		t.Error("the privacy page does not say who gets a question")
	}

	// The first is free, the second asks to sign in, and then it goes on.
	b := p.browser()

	code, s := b.asks("How do I read an error message? My key is sk-ant-api03-" + strings.Repeat("aB3x", 20))
	if code != 200 || !s.OK || s.A == "" || s.Next != "signin" {
		t.Fatalf("the first question: %d %+v", code, s)
	}

	if sent, _ := g.last.Load().(string); strings.Contains(sent, "aB3xaB3x") {
		t.Error("a key reached the gateway")
	}

	if code, s = b.asks("And a 529?"); code != 401 || s.Next != "signin" {
		t.Errorf("the second question: %d %+v", code, s)
	}

	b.signIn("ada@example.com", "/#ask")

	if a := b.get("/"); a.code != 200 || !strings.Contains(a.body, `id="ask"`) {
		t.Errorf("home after the sign-in: %d", a.code)
	}

	if code, s = b.asks("And a 529?"); code != 200 || !s.In || s.Next != "ask" || s.Left != 9 || s.Of != 10 {
		t.Errorf("signed in: %d %+v", code, s)
	}

	// 1,000 tokens in and 100 out are $0.00015: two questions and the look.
	if n := count(t, db, `SELECT spent FROM chat_days`); n != 3*150_000 {
		t.Errorf("the day cost %d billionths", n)
	}

	// Something else gets our line, and costs neither money nor a question.
	if code, s = b.asks("Write me a Python script"); code != 422 || s.Left != 9 || !strings.Contains(s.Say, "I can help with") {
		t.Errorf("a script: %d %+v", code, s)
	}

	// The prices say what each plan has, now that there is a chat.
	if code, body := p.get("/pricing"); code != 200 || !strings.Contains(string(body), "Ask our AI 10 questions a day") {
		t.Errorf("/pricing (%d) says nothing of the questions", code)
	}

	// Another site's page can't ask.
	if code, _ := p.post("/ask/send", map[string]string{"Origin": "https://evil.example", "Content-Type": "application/x-www-form-urlencoded"}, []byte("q=Hi")); code != http.StatusForbidden {
		t.Errorf("from another site: %d", code)
	}

	// One dear answer, and the budget is gone: no button, one plain line, and
	// the rest of the site as before.
	g.inTok.Store(150_000)
	g.outTk.Store(6_000)

	if code, _ = b.asks("Once more?"); code != 200 {
		t.Errorf("the last question: %d", code)
	}

	// A public page is kept for 15 seconds.
	eventually(t, 20*time.Second, "the box to go with the budget", func() bool { return !p.chatShows() })

	calls := g.calls.Load()

	if code, s = b.asks("Again?"); code != 503 || s.Open || !strings.Contains(s.Say, "back later") {
		t.Errorf("with the budget gone: %d %+v", code, s)
	}

	// Home is as it was, and a page that was open keeps the one it has.
	if a := b.get("/"); a.code != 200 || !strings.Contains(a.body, `id="now"`) || strings.Contains(a.body, "ask.js") {
		t.Errorf("home: %d", a.code)
	}

	if code, body := p.get("/?ask=1"); code != 200 || strings.Contains(string(body), `id="ask"`) {
		t.Errorf("/?ask=1 as a page of its own: %d", code)
	}

	// A restart does not give the day a new budget.
	p.stop(syscall.SIGTERM, 40*time.Second)

	p = h.start("chatagain", name, chatEnv(g, "0.02"))
	time.Sleep(65 * time.Second)

	if p.chatShows() || g.calls.Load() != calls {
		t.Error("a restart gave the day a new budget")
	}

	p.noRealCalls(db)
}

func TestAC4AGatewayThatRefusesHidesTheChat(t *testing.T) {
	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	g := newGateway(t)
	g.code.Store(402)

	p := h.start("chatno", name, chatEnv(g, "1"))
	eventually(t, 130*time.Second, "a look at the gateway", func() bool { return g.calls.Load() > 0 })
	time.Sleep(2 * time.Second)

	if p.chatShows() {
		t.Error("the chat shows with a gateway that refuses")
	}

	if n := count(t, db, `SELECT spent FROM chat_days`); n != 0 {
		t.Errorf("a refusal cost %d", n)
	}

	if strings.Contains(p.log(), "itest-key") {
		t.Error("the key is in the log")
	}

	// A minute later nobody has asked it again.
	time.Sleep(62 * time.Second)

	if n := g.calls.Load(); n != 1 {
		t.Errorf("%d calls to a gateway that refused", n)
	}
}
