package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/account"
)

// AC3, AC4, AC8: the box of the chat is on home and in Error help while the chat can
// answer, and on no other page. Without it home is as it was.
func TestAC4TheBoxComesAndGoesWithTheChat(t *testing.T) {
	w, _ := site(t)

	before := do(t, w.home, in{}).body
	if strings.Contains(before, `id="ask"`) || strings.Contains(before, "ask.js") || !strings.Contains(before, `hx-get="/"`) {
		t.Fatal("home speaks of a chat that is switched off")
	}

	// Nor is a line left where one of its parts would stand.
	if strings.Contains(before, "</section>\n\n\n</div>") {
		t.Error("home without the chat has an empty line of it")
	}

	open := true
	w.Chat = func() bool { return open }
	w.cache = map[string]cached{}

	home := do(t, w.home, in{}).body
	for _, want := range []string{`id="ask"`, "ask.js", "ask.css", `hx-get="/?ask=1"`, `href="/signin?next=%2f%23ask"`, "ph-no-capture"} {
		if !strings.Contains(home, want) {
			t.Errorf("home with the chat has no %s", want)
		}
	}

	if slot, _, _ := strings.Cut(before[strings.Index(before, `class="home-ask"`):], "</div>"); !strings.HasSuffix(slot, ">") {
		t.Errorf("without the chat its place on home is not empty: %s", slot)
	}

	// One box: the one for an address is there for the script and out of sight,
	// and the AI apps have a place of their own further down.
	first := section(home, `class="first"`)
	for _, n := range []string{`<textarea id="ask-q"`, `class="ask-try"`, `class="fine" id="ask-fine"`} {
		if strings.Count(first, n) != 1 {
			t.Errorf("the first screen has %s %d times", n, strings.Count(first, n))
		}
	}

	apps := section(home, `id="home-ai"`)
	if strings.Contains(first, "data-app") || strings.Count(home, "data-app=") != 6 || strings.Count(apps, "data-app=") != 6 {
		t.Error("the AI apps are not all on the page once, below the first screen")
	}

	// Each does what its entry in the window does where home has no chat.
	for _, a := range strings.Split(section(before, `class="ch-apps"`), "<a ")[1:7] {
		link, _, _ := strings.Cut(a, `" target=`)
		link, _, _ = strings.Cut(link, `" data-desk`)

		if link, _, _ = strings.Cut(link, `">`); !strings.Contains(apps, link) {
			t.Errorf("the section has no %s", link)
		}
	}

	mustHave(t, "the apps", apps, `<a href="/ai" class="go">`)

	if strings.Contains(home, `data-step="pick"`) || !strings.Contains(home, `data-step="do"`) {
		t.Error("the window is not there for a line to paste alone")
	}

	for _, said := range []string{"An AI picks the answer.", "go to Anthropic", `href="/privacy#chat"`} {
		if !strings.Contains(first, said) {
			t.Errorf("before the first question nobody reads %q", said)
		}
	}

	if strings.Contains(first, `id="watch"`) {
		t.Error("a site that watches no website of a visitor offers it")
	}

	w.PrivateChecks = func() float64 { return 0 }
	own := with(t, w, capsMail, w.home, nil)
	mustHave(t, "home", own, `class="watch by-ask"`, `id="watch-url"`, "yourapp.com", `id="home-ai"`)

	if strings.Count(own, "data-app=") != 6 || strings.Contains(own, "or use") {
		t.Error("the AI apps are on the page twice")
	}

	w.PrivateChecks = nil

	if help := do(t, w.downOrMe, in{url: "/down-or-me"}).body; !strings.Contains(help, `id="ask"`) || !strings.Contains(help, "ask.js") {
		t.Error("Error help has no box")
	}

	if other := do(t, w.incidents, in{url: "/incidents"}).body; strings.Contains(other, `id="ask"`) || strings.Contains(other, "ask.js") {
		t.Error("the box is on the page of incidents")
	}

	// The chat goes away: a new page has no box, and a page that is open keeps
	// what it has, whichever that is.
	open = false
	w.cache = map[string]cached{}

	if after := do(t, w.home, in{query: map[string]string{"ask": "1"}}).body; strings.Contains(after, `id="ask"`) || strings.Contains(after, "ask.js") || !strings.Contains(after, `hx-get="/?ask=0"`) {
		t.Error("home still has the box")
	}

	if live := do(t, w.home, in{query: map[string]string{"ask": "1"}, header: map[string]string{"HX-Request": "true"}}).body; !strings.Contains(live, `id="ask"`) {
		t.Error("an open page lost its box, and what was being read in it")
	}

	open = true

	if live := do(t, w.home, in{query: map[string]string{"ask": "0"}, header: map[string]string{"HX-Request": "true"}}).body; strings.Contains(live, `id="ask"`) {
		t.Error("an open page got a box that no script of it knows")
	}
}

// AC2: the prices name the questions of a day only while there is a chat.
func TestAC2ThePricesNameTheQuestionsWhileThereIsAChat(t *testing.T) {
	w, _ := site(t)
	w.Plans = append(w.Plans, Plan{Name: "Pro", Price: "$9", CTA: "Start", Href: "/signin", Features: []string{"Alerts for every service"}})
	pricing := func() string { w.cache = map[string]cached{}; return do(t, w.static_("pricing"), in{}).body }

	before := pricing()
	if strings.Contains(before, "Ask our AI") {
		t.Fatal("the prices speak of a chat that is switched off")
	}

	offered := false
	w.ChatRules = &ChatRules{Free: 10, Pro: 100, Offered: func() bool { return offered }}

	if pricing() != before {
		t.Error("the prices changed for a chat that never answered")
	}

	offered = true
	on := pricing()

	for _, want := range []string{"Ask our AI 10 questions a day", "Ask our AI 100 questions a day"} {
		if !strings.Contains(on, want) {
			t.Errorf("no %q", want)
		}
	}

	// The plans themselves are as before.
	if offered = false; pricing() != before {
		t.Error("the lines stayed")
	}
}

// A home that was open as the chat was switched on has neither the script nor
// the styles of the box, and asks for itself without a word of it.
func TestAHomeFromBeforeTheChatGetsNoBox(t *testing.T) {
	w, _ := site(t)
	w.Chat = func() bool { return true }

	if body := do(t, w.home, in{header: map[string]string{"HX-Request": "true"}}).body; strings.Contains(body, `id="ask"`) {
		t.Error("it got a box that nothing works")
	}

	if body := do(t, w.home, in{query: map[string]string{"ask": "1"}, header: map[string]string{"HX-Request": "true"}}).body; !strings.Contains(body, `id="ask"`) {
		t.Error("one with the box lost it")
	}
}

// Without a chat, Error help has no word of it and reads as it did.
func TestAC3ErrorHelpIsAsItWasWithoutAChat(t *testing.T) {
	w, _ := site(t)
	help := do(t, w.downOrMe, in{url: "/down-or-me"}).body

	for _, want := range []string{"</b> The message is read in your browser.", "</section>\n\n<section class=\"stack lg\">\n<h2>How sure is this?"} {
		if !strings.Contains(help, want) {
			t.Errorf("Error help has changed: no %q", want)
		}
	}
}

// A piece says whose page it is from, names what Pro costs, and says that
// webhooks can't be added only where they can't.
func TestThePiecesAreTrueOfThisServer(t *testing.T) {
	w, _ := site(t)
	w.Plans = append(w.Plans, Plan{Name: "Pro", Price: "$9", YearPrice: "$79"})

	all := func(d account.Deps) string {
		w.Caps = d.Capabilities()

		var b strings.Builder
		for _, f := range w.ChatHandbook() {
			b.WriteString(strings.Join(f.Parts, "\n") + "\n")
		}

		return b.String()
	}

	const none = "Slack and webhook alerts, Use email: This site does not store webhook addresses"

	if got := all(account.Deps{ResendAPIKey: "re_1", SessionSecret: "s"}); !strings.Contains(got, none) || !strings.Contains(got, "Pro is $9 a month or $79 a year") {
		t.Errorf("without a key to keep them:\n%s", got)
	}

	if got := all(account.Deps{ResendAPIKey: "re_1", SessionSecret: "s", Cipher: testVault()}); strings.Contains(got, "does not store webhook") {
		t.Errorf("where they are stored:\n%s", got)
	}
}
