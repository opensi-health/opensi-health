package ask

import (
	"net/http"
	"strings"
	"testing"
)

func TestAC2ProHasAHundredADay(t *testing.T) {
	f := opened(t)
	v := f.visitor("203.0.113.9").signIn(7).plan("pro")

	for i := range DefaultPro {
		if code, r := v.ask(t, "Is Claude down?"); code != 200 || r.Left != DefaultPro-1-i || r.Of != DefaultPro {
			t.Fatalf("question %d: %d %+v", i, code, r)
		}
	}

	if code, r := v.ask(t, "Is Claude down?"); code != 429 || r.Why != whyDay || r.Pro != nil || !strings.Contains(r.Say, "100 questions") {
		t.Errorf("one more: %d %+v", code, r)
	}
}

// The day's number goes with the plan somebody is on now, and what was asked
// before counts.
func TestAC2ThePlanChangesDuringTheDay(t *testing.T) {
	f := opened(t)
	v := f.visitor("203.0.113.9").signIn(7)

	for range DefaultFree {
		v.ask(t, "Is Claude down?")
	}

	code, r := v.ask(t, "Is Claude down?")
	if code != 429 || r.Pro == nil || r.Pro.Href != "/pricing" || !strings.Contains(r.Pro.Text, "100 a day") {
		t.Fatalf("a Free account that had all: %d %+v", code, r)
	}

	if _, r = v.call(t, v.h.state, nil); r.Pro == nil || r.Of != DefaultFree || r.Left != 0 || r.Say == "" {
		t.Errorf("as the page opens: %+v", r)
	}

	v.plan("pro")

	if _, r = v.call(t, v.h.state, nil); r.Next != "ask" || r.Left != DefaultPro-DefaultFree {
		t.Errorf("on Pro now: %+v", r)
	}

	if code, r = v.ask(t, "Is Claude down?"); code != 200 || r.Left != DefaultPro-DefaultFree-1 {
		t.Errorf("a question on Pro: %d %+v", code, r)
	}

	v.plan("free")

	if code, r = v.ask(t, "Is Claude down?"); code != 429 || r.Left != 0 {
		t.Errorf("back on Free: %d %+v", code, r)
	}

	// Where Pro is not on sale nothing points there.
	v.h.ProPage = ""
	if _, r = v.ask(t, "Is Claude down?"); r.Pro != nil {
		t.Errorf("a link to a plan that is not sold: %+v", r.Pro)
	}
}

func TestAC2ASettingChangesANumber(t *testing.T) {
	f := opened(t)
	f.Settings.Guest, f.Settings.Free = 2, 3

	v := f.visitor("203.0.113.9")
	if _, r := v.ask(t, "Is Claude down?"); r.Next != "ask" || r.Left != 1 || r.Of != 0 {
		t.Errorf("the first of two: %+v", r)
	}

	if code, r := v.ask(t, "And OpenAI?"); code != 200 || r.Next != "signin" {
		t.Errorf("the second of two: %d %+v", code, r)
	}

	if code, _ := v.ask(t, "And Gemini?"); code != 401 {
		t.Errorf("a third: %d", code)
	}

	if _, r := v.signIn(7).ask(t, "And Gemini?"); r.Of != 3 || r.Left != 2 {
		t.Errorf("signed in: %+v", r)
	}
}

// Without an account and Free stop together at 80% of the day; the rest is
// for Pro.
func TestAC1TheLastFifthOfTheBudgetIsForPro(t *testing.T) {
	f := opened(t)
	free, pro, guest := f.visitor("203.0.113.9").signIn(7), f.visitor("203.0.113.9").signIn(8).plan("pro"), f.visitor("198.51.100.4")

	d := f.db.day(f.now())
	d.Spent = int64(float64(f.budget.Day) * SharedShare)
	d.SharedSpent = d.Spent
	f.Tick(bg)

	if !f.Open() {
		t.Fatal("the chat went away for Pro too")
	}

	calls := len(f.gw.requests())

	code, r := free.ask(t, "Is Claude down?")
	if code != 429 || r.Why != whyShared || !r.Open || r.Pro == nil || !strings.Contains(r.Say, "midnight UTC") {
		t.Errorf("Free past 80%%: %d %+v", code, r)
	}

	if n, _ := f.db.ChatTurns(bg, 7, f.now()); n != 0 {
		t.Errorf("a question that was turned down used up %d", n)
	}

	if code, r = guest.ask(t, "Is Claude down?"); code != 401 && code != 429 || len(guest.set) != 0 {
		t.Errorf("without an account past 80%%: %d %+v", code, r)
	}

	if len(f.gw.requests()) != calls {
		t.Error("one of them cost a call")
	}

	if code, r = pro.ask(t, "Is Claude down?"); code != 200 {
		t.Errorf("Pro past 80%%: %d %+v", code, r)
	}

	// All of the shared part stays under its line, whatever is asked.
	d.Spent, d.SharedSpent = 0, 0
	f.budget.Shared = 3 * f.typical()

	for i := range 40 {
		f.visitor("203.0.113.9").signIn(100+i).ask(t, "Is Claude down?")
	}

	if spent, _ := f.db.ChatSpent(bg, f.now()); spent.Shared > f.budget.Shared {
		t.Errorf("Free and no account spent %d of %d", spent.Shared, f.budget.Shared)
	}
}

// One call that got lost is no gateway that is away.
func TestAC4OneLostCallDoesNotHideTheChat(t *testing.T) {
	f := opened(t)
	lose := func(w http.ResponseWriter, _ wireRequest) {
		c, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			c.Close()
		}
	}
	f.gw.set(lose)

	v := f.visitor("203.0.113.9").signIn(7)

	if code, r := v.ask(t, "Is Claude down?"); code != 503 || r.Why != whyFailed || !r.Open || r.Left != DefaultFree {
		t.Errorf("the first: %d %+v", code, r)
	}

	if !f.Open() {
		t.Fatal("one lost call hid the chat")
	}

	if v.ask(t, "Is Claude down?"); f.Open() {
		t.Error("two in a row did not")
	}

	// It is paid for as if it had answered: the gateway may have.
	if f.db.day(f.now()).Spent == 0 {
		t.Error("a lost call was counted as free")
	}

}

// GoFr's health page asks nobody, and a gateway that is away doesn't make the
// site look unwell.
func TestTheHealthPageCostsNothing(t *testing.T) {
	f := opened(t)
	m := f.Model()
	calls := len(f.gw.requests()) + f.gw.others()

	if h := m.HealthCheck(bg); h.Status != "UP" || h.Details["chat"] != "answers" {
		t.Errorf("while it answers: %+v", h)
	}

	f.gw.set(deny(401, `{}`))
	f.visitor("203.0.113.9").ask(t, "Is Claude down?")
	calls++

	if h := m.HealthCheck(bg); h.Status != "UP" || h.Details["chat"] != "away" {
		t.Errorf("while it is away: %+v", h)
	}

	if n := len(f.gw.requests()) + f.gw.others(); n != calls {
		t.Errorf("%d calls for the health page", n-calls)
	}
}
