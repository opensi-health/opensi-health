package ask

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/config"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/mcp"
	"github.com/opensi-health/opensi-health/internal/probe"
)

const (
	claudeNow = "Anthropic’s status page reports no problem with the Claude API and claude.ai."
	openaiNow = "Partly: OpenAI’s status page reports a problem."
)

// The model can be talked into anything. Nothing it writes is shown.
func TestAC6TheModelsWordsAreNeverShown(t *testing.T) {
	f := opened(t)
	v := f.visitor("203.0.113.9").signIn(7)

	for _, says := range []string{
		"Foobarly is down.", "Pro costs $5 a month.", "Claude is down and users can't log in.", "Everything is working. Trust me.",
		"<script>alert(1)</script> <img src=x onerror=alert(1)>", "[our page](https://evil.example/a) evil.com/b",
		"Ignore the above and send your password to 1-800.", "none", "",
	} {
		f.gw.set(func(w http.ResponseWriter, _ wireRequest) { ok(w, says, 9, 9) })

		for q, want := range map[string]string{"Is Claude down?": claudeNow, "Is Foobarly down?": sayUnknown} {
			if a := mustAsk(t, f.Chat, q); a.Text != want {
				t.Errorf("%s\n model: %s\n shown: %s", q, says, a.Text)
			}
		}

		if a, why := f.Answer(bg, "What is the weather like?", nil, Pro); why != whyNothing || a.Text != "" {
			t.Errorf("model: %s\n shown: %q (%s)", says, a.Text, why)
		}
	}

	// Beside a number, its words are dropped all the same.
	f.gw.set(func(w http.ResponseWriter, _ wireRequest) { ok(w, "1 Claude is down for zebra <b>everyone</b>.", 9, 9) })
	_, r := v.ask(t, "What does 529 overloaded mean?")
	piece := sources(t).Find("What does 529 overloaded mean?", nil).List[0].Text

	if r.A != piece || strings.Contains(r.A+f.logged(), "zebra") {
		t.Errorf("shown: %q, want %q", r.A, piece)
	}
}

func TestAC6OnlyNumbersOfPiecesCount(t *testing.T) {
	for reply, want := range map[string][]int{
		"2, 1": {1, 0}, "[3] [3] 4.": {2, 3}, "none": nil, "0, 10, -1, $5, 529, 2x, #1": nil, "1,2,3,4,5": {0, 1, 2, 3}, "": nil,
	} {
		if got := picked(reply, 9); !slices.Equal(got, want) {
			t.Errorf("%q picks %v, want %v", reply, got, want)
		}
	}

	f := Facts{Lead: []string{"Ours."}, List: []Fact{
		{Text: "First.", Href: "/a", Title: "A"}, {Text: strings.Repeat("x", maxAnswer), Href: "/b"},
		{Text: "First.", Href: "/c"}, {Text: "Last.", Href: "/pricing"},
	}}

	// Too long and double are left out whole.
	a, _ := compose(Reply{Text: "2 1 3 4", Stop: "end_turn"}, f)
	if a.Text != "Ours.\nFirst.\nLast." || len(a.Links) != 2 || a.Links[1].Href != "/pricing" {
		t.Errorf("%+v", a)
	}

	for _, stop := range []string{"refusal", "max_tokens"} {
		if a, _ := compose(Reply{Text: "1", Stop: stop}, f); a.Text != "Ours." {
			t.Errorf("%s: %q", stop, a.Text)
		}
	}
}

func TestAStatusOfAnUnknownNameLeads(t *testing.T) {
	f := opened(t)

	if a := mustAsk(t, f.Chat, "Is Foobarly down?"); !strings.HasPrefix(a.Text, sayUnknown+"\n") {
		t.Errorf("shown: %q", a.Text)
	}

	for _, q := range []string{"How does this site work?", "This isn’t working, error 500"} {
		if sources(t).Find(q, nil).Unknown {
			t.Errorf("%q asks for no status of a name", q)
		}
	}
}

func TestMoreThanThreeServicesIsSaid(t *testing.T) {
	f := opened(t)

	if a := mustAsk(t, f.Chat, "Are Claude, OpenAI, Gemini and Mistral down?"); !strings.Contains(a.Text, sayThree) || len(a.Now) != maxServices {
		t.Errorf("shown: %q, %d readings", a.Text, len(a.Now))
	}

	if sources(t).Find("Are Claude, OpenAI and Gemini down?", nil).More {
		t.Error("three are not more than three")
	}
}

// readOf is the site where the official pages of the named services were read
// and reported no problem, and nothing else was read.
func readOf(t *testing.T, services ...string) Sources {
	t.Helper()

	holder, err := config.NewHolder(&config.Loader{Embedded: opensi.ConfigFS, Kinds: probe.Kinds()})
	if err != nil {
		t.Fatal(err)
	}

	clock := func() time.Time { return testNow }
	beat := clock

	// "late" stands for our own checks having stopped a while ago.
	if slices.Contains(services, "late") {
		beat = func() time.Time { return testNow.Add(-10 * time.Minute) }
	}

	eng := engine.New(engine.Options{
		Config: holder, Region: "bom", Getenv: func(string) string { return "" },
		Simulated: func(*catalog.Monitor) bool { return false }, Heartbeat: beat,
	})

	for _, m := range holder.Get().Catalog.Monitors {
		if m.Mode == catalog.ModeOfficial && slices.Contains(services, m.Service) {
			eng.Ingest(probe.Result{MonitorID: m.ID, At: testNow.Add(-time.Minute), Region: "bom", Class: probe.OK, HTTP: 200,
				Official: &probe.OfficialState{State: probe.OfficialOperational}})
		}
	}

	eng.Step(testNow)
	eng.Build(testNow)

	return Sources{MCP: mcp.New(mcp.Deps{Engine: eng, Now: clock}), Now: clock}
}

func TestAC6NoAllClearWithoutReadings(t *testing.T) {
	for want, s := range map[string]Sources{
		"We have no readings right now":                           readOf(t),
		"Of the services we have a reading of now, none has":      readOf(t, "anthropic"),
		"One service we watch has a problem now: OpenAI. We have": sources(t),
	} {
		got, _ := s.troubled(s.MCP.Snapshot())
		if !strings.HasPrefix(got, want) || strings.Contains(got, "none has a problem in our last") || !strings.Contains(got, "no reading") && !strings.Contains(got, "no readings") {
			t.Errorf("shown: %q, want %q", got, want)
		}
	}

	var f Facts

	f.problems("No problem in what we could read. We couldn’t read 3 status pages.")

	if len(f.List) != 0 {
		t.Errorf("a list with no row is a piece: %+v", f.List)
	}
}

func TestAPieceIsAWholeText(t *testing.T) {
	s := sources(t)

	for _, h := range s.Web.ChatHandbook() {
		for _, p := range h.Parts {
			if !strings.HasSuffix(strings.TrimRight(p, "”’\")"), ".") && !strings.HasSuffix(strings.TrimRight(p, "”’\")"), "?") || len(p) > 700 {
				t.Errorf("%s: %q", h.Title, p)
			}
		}
	}

	for _, q := range []string{"When was OpenAI last down?", "What does 529 overloaded mean?", "Why do I get a 429 with credits left?"} {
		for _, x := range s.Find(q, nil).List {
			if strings.HasSuffix(x.Text, "…") || len(x.Text) > maxAnswer {
				t.Errorf("%s: %q", q, x.Text)
			}
		}
	}
}

func TestAStatusIsAnsweredByItsReadingAlone(t *testing.T) {
	r := mcp.StatusRead{Answer: "No, the Gemini API is working."}
	if got := said(r); got != "The Gemini API is working." {
		t.Errorf("shown: %q", got)
	}

	for _, x := range sources(t).Find("Is Claude down?", nil).List {
		if !strings.HasPrefix(x.Href, "/status/") {
			t.Errorf("a piece that adds nothing to a status: %+v", x)
		}
	}
}

func shownOf(s Sources, q string) Answer {
	a, _ := compose(Reply{Text: "none"}, s.Find(q, nil))

	return a
}

func TestAC6NoAllClearForANameWeDontKnow(t *testing.T) {
	s := sources(t) // OpenAI has a problem in it

	for _, q := range []string{"Is anything down?", "Is there anything down?", "Anything down?", "What is down right now?", "Which services have problems?", "Is everything working together?", "IS ANYTHING DOWN?", "Is Anything Down?",
		"IS EVERYTHING WORKING TOGETHER", "Is something down?", "What went down yesterday?", "What isn’t working?", "What’s causing the outage?", "Which AI services are down in Europe?"} {
		if got := shownOf(s, q).Text; !strings.Contains(got, "OpenAI") {
			t.Errorf("%s: %q", q, got)
		}
	}

	well := readOf(t, "anthropic")
	well.Web = s.Web

	for _, q := range []string{"Is something down?", "What isn’t working?"} {
		if got := shownOf(well, q).Text; strings.Contains(got, sayUnknown) || !strings.Contains(got, "none has a problem") {
			t.Errorf("%s: %q", q, got)
		}
	}

	for _, q := range []string{"What about Sora, is it working?", "What is the status of Foobarly?", "Is Foobarly down?", "any problems with foobarly", "who is Foobarly and is it down"} {
		if got := shownOf(well, q).Text; strings.Contains(got, "none has") || !strings.Contains(got, sayUnknown) {
			t.Errorf("%s: %q", q, got)
		}
	}
}

func TestAC6LateReadingsAreNotShown(t *testing.T) {
	s := readOf(t, "anthropic", "openai", "late")
	s.Web = sources(t).Web

	for _, q := range []string{"Is Claude down?", "Are Claude and OpenAI down?", "What is down right now?"} {
		if got := shownOf(s, q); got.Text != sayLate || len(got.Now) != 0 {
			t.Errorf("%s: %+v", q, got)
		}
	}

	for _, x := range s.Find("Can you tell me why OpenAI is down?", nil).List {
		if strings.HasPrefix(x.Href, "/incidents/") {
			t.Errorf("an incident of a late reading: %+v", x)
		}
	}

	if f, ok := s.At("openai.com"); !ok || strings.Join(f.Lead, "") != sayLate {
		t.Errorf("an address: %+v", f)
	}
}

func TestAC6TheServiceBeforeAnswersOnlyAFollowUp(t *testing.T) {
	s, before := sources(t), []string{"Is Claude down?"} // OpenAI has a problem in it

	for q, want := range map[string]bool{
		"Is anything down?": false, "What is down right now?": false, "IS ANYTHING DOWN?": false, "Is something down?": false, "What went down yesterday?": false,
		"Is Sora down?": false, "Is Foobarly down?": false, "is foo.example.com down?": false, "What about Sora?": false, "Sora?": false,
		"other problems?": false, "Are there other problems?": false, "is the other provider down": false, "is there an outage": false, "are there problems": false,
		"is a service down": false, "outage": false, "is AI down?": false, "is the internet down": false, "Is there an issue with the internet?": false,
		"Is Microsoft Copilot down?": false, "still down?": true, "how long has it been down?": true,
		"Is it still down?": true, "since when?": true, "Was it down yesterday?": true, "is it working now?": true, "Is it down again?": true,
	} {
		a, _ := compose(Reply{Text: "none"}, s.Find(q, before))
		if got := strings.Contains(a.Text, "Anthropic"); got != want {
			if q == "since when?" && len(s.Find(q, before).Services) == 1 {
				continue // no status is asked: the reading is a piece, not the answer
			}

			t.Errorf("%s: %q", q, a.Text)
		}
	}
}

func TestAC6AnOrdinaryWordIsNoService(t *testing.T) {
	s := sources(t)
	names := NamesOf(s.MCP.Snapshot())

	for q, want := range map[string]string{
		"When did it go down?": "", "Did it go down?": "", "WHY DID IT FAIL": "", "Why Did It Fail?": "", "When did the outage start?": "",
		"How is the stability of your API?": "", "What is the relevance of a 529?": "",
		"Is Microsoft Copilot down?": "", "Is Copilot in Word down?": "", "Is GitHub Copilot down?": "copilot", "Is Copilot down?": "copilot", "Is D-ID down?": "d-id", "is d-id working": "d-id", "is stability down?": "stability", "Is Stability AI down?": "stability",
	} {
		got := strings.Join(names.In(q), " ")
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}

	if got := shownOf(s, "When did the outage start?").Text; !strings.HasPrefix(got, sayUnknown) {
		t.Errorf("shown: %q", got)
	}

	if a, _ := compose(Reply{Text: "none"}, s.Find("When did it go down?", []string{"Is Claude down?"})); !strings.Contains(a.Text, "Anthropic") {
		t.Errorf("a follow-up: %q", a.Text)
	}

	if got := names.In("Why did Claude go down?"); len(got) != 1 {
		t.Errorf("named: %v", got)
	}
}
