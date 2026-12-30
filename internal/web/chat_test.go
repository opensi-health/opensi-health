package web

import (
	"strings"
	"testing"
)

// AC3, AC4: the box of the chat is on home and in Error help while the chat can
// answer, and on no other page. Without it home is as it was.
func TestAC4TheBoxComesAndGoesWithTheChat(t *testing.T) {
	w, _ := site(t)

	before := do(t, w.home, in{}).body
	if strings.Contains(before, `id="ask"`) || strings.Contains(before, "ask.js") || !strings.Contains(before, `hx-get="/"`) {
		t.Fatal("home speaks of a chat that is switched off")
	}

	open := true
	w.Chat = func() bool { return open }
	w.cache = map[string]cached{}

	home := do(t, w.home, in{}).body
	for _, want := range []string{`id="ask"`, "ask.js", "ask.css", `hx-get="/?ask=1"`, `href="/signin?next=%2f%23ask"`, "Anthropic through ZopDev", "ph-no-capture"} {
		if !strings.Contains(home, want) {
			t.Errorf("home with the chat has no %s", want)
		}
	}

	if slot, _, _ := strings.Cut(before[strings.Index(before, `class="home-ask"`):], "</div>"); !strings.HasSuffix(slot, ">") {
		t.Errorf("without the chat its place on home is not empty: %s", slot)
	}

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
