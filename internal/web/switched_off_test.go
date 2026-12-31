package web

import (
	"fmt"
	"html"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/problemdays"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// ownOffers are the words that offer to watch something of the visitor's own,
// or lead to the sign-in that goes with it.
var ownOffers = regexp.MustCompile(`(?i)\bwatch(ed)? (my|your)\b|\bmy app\b|\byour own (app|website)\b|your app too|add a website|about your own|type yours` +
	`|mcp (login|auth) opensi|href="/watch["/?]`)

// Where watching your own website is off, no page offers or mentions it, in
// its text, its description or its structured data.
func TestNothingOffersWhatIsSwitchedOff(t *testing.T) {
	t.Parallel()

	w, _ := seoSite(t)
	w.PrivateChecks = nil

	paths := append(w.aiPaths(), "/", weeklyPath, "/guides/mcp", "/llms.txt")
	paths = append(paths, w.SitemapPaths(w.Engine.Snapshot().Public())...)

	// The line under the headline is about the services an app depends on.
	allowed := strings.NewReplacer("We watch the Super Intelligence (SI) services your app depends on.", "")

	for _, path := range paths {
		var body string

		if path == "/llms.txt" {
			body = do(t, w.llms, in{url: path}).body
		} else {
			h, params := route(w, path)
			if h == nil {
				t.Fatalf("no handler for %s", path)
			}

			body = do(t, h, in{url: path, path: params}).body
		}

		body = allowed.Replace(html.UnescapeString(body))
		if at := ownOffers.FindStringIndex(body); at != nil {
			t.Errorf("%s: %q", path, body[max(0, at[0]-80):min(len(body), at[1]+80)])
		}
	}
}

// The privacy page says "AI" nowhere of its own, in either state.
func TestThePrivacyPageKeepsTheWordingWithTheSwitchOn(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.PrivateChecks = func() float64 { return 0 }

	for _, said := range wording.Slips(visible(mainOf(t, with(t, w, capsPaid, w.static_("privacy"), nil)))) {
		t.Errorf("/privacy says %q", said)
	}
}

// The form of the weekly email is on its own page, and is said to be there.
func TestPrivacyNamesThePageOfTheWeeklyForm(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	page := with(t, w, capsMail, w.static_("privacy"), nil)

	mustHave(t, "/privacy", page, "With the form on the weekly email’s page (/weekly)")
	mustLack(t, "/privacy", page, "form on the home page")
}

// "The year" of the problem days is named, with the last day that was read.
func TestProblemDaysNameTheirYearAndLastDay(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	y, err := problemdays.Load()
	if err != nil {
		t.Fatal(err)
	}

	span := fmt.Sprintf("every day of %d up to %s", y.Year, y.Through.Format("2 January"))

	mustHave(t, "llms.txt", do(t, w.llms, in{url: "/llms.txt"}).body, span+" on which")

	desc := metaDesc.FindStringSubmatch(do(t, w.problemDays, in{url: problemDaysPath}).body)
	if desc == nil || !strings.HasPrefix(desc[1], "E"+span[1:]) {
		t.Errorf("the description of the problem days does not say %q: %q", span, desc)
	}
}

// The home page's heading counts every service we watch and its description
// those with a status: where one could not be read, the description says both.
func TestTheHomeCountsSayWhatTheyCount(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	p := w.page("", "", "/")

	s := *p.S
	unread := engine.Service{Def: s.Services[0].Def, HasO: true, Official: status.NoData, Status: status.NoData}
	s.Waiting, p.S = append(s.Waiting, &unread), &s

	with, all := len(boardOf(s.AI(), now, nil)), len(homeTiles(s.AI(), p.Now))
	if with == all {
		t.Fatal("every service has a status: the test proves nothing")
	}

	home := w.homeOf(p)
	if want := fmt.Sprintf("Live status of %d of the %d artificial intelligence (AI) services we watch", with, all); !strings.HasPrefix(home.Desc, want) {
		t.Errorf("the description is %q, want it to begin %q", home.Desc, want)
	}
}

// With no sign-in on our server, a line for a terminal ends once it has added
// us, and no step asks for a sign-in that would fail.
func TestNoLineAsksForASignInThatIsNotThere(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	for _, on := range []bool{false, true} {
		w.PrivateChecks = nil
		if on {
			w.PrivateChecks = func() float64 { return 0 }
		}

		for slug, login := range map[string]string{"claude-code": "claude mcp login opensi", "windsurf": "devin mcp login opensi", "opencode": "opencode mcp auth opensi"} {
			page := with(t, w, capsMail, w.aiPage, map[string]string{"app": slug})
			if strings.Contains(page, login) != on {
				t.Errorf("%s with the switch %v: the line holds %q: %v", slug, on, login, !on)
			}
		}

		perplexity := html.UnescapeString(with(t, w, capsMail, w.aiPage, map[string]string{"app": "perplexity"}))
		if strings.Contains(perplexity, "OAuth") != on || strings.Contains(perplexity, "sign in") != on {
			t.Errorf("Perplexity with the switch %v asks for the wrong way in", on)
		}
	}
}

// The home page says we tell you, and where, only while alerts can be sent,
// and names only the places an alert can go to.
func TestHomePromisesOnlyTheAlertsItCanSend(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	const card, chat = "Alerts where you work", "Email, Slack, Discord or Google Chat."

	for _, on := range []bool{false, true} {
		w.PrivateChecks = nil
		if on {
			w.PrivateChecks = func() float64 { return 0 }
		}

		mustLack(t, "home with nothing that sends", with(t, w, capsNone, w.home, nil), "We tell you", card, chat)
		mustLack(t, "home with Google alone", with(t, w, capsGoogle, w.home, nil), "We tell you", card, chat)
		mustHave(t, "home with mail", with(t, w, capsMail, w.home, nil), "We tell you", card, "<p>Email.</p>")
		mustHave(t, "home with mail and a key", with(t, w, capsPaid, w.home, nil), "We tell you", card, chat)
	}

	w.PrivateChecks = func() float64 { return 0 }
	mustLack(t, "home with no sign-in", with(t, w, capsNone, w.home, nil), "and your app too", "Watch your own app")
}

// With the switch off, the home page is whole without the box: no building for
// the visitor's app, a lead-in of its own before the apps, and the line that
// stands in their place stays out of sight until a press.
func TestTheHomePageWithoutTheBox(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	w.PrivateChecks = nil
	off := with(t, w, capsMail, w.home, nil)

	mustLack(t, "home", off, `id="watch"`, `id="watch-url"`, "Your app", "or use")
	mustHave(t, "home", off, `<p>Add to</p>`, `<p class="city-note">Each building is an SI service</p>`)

	css := do(t, w.asset, in{path: map[string]string{"path": "look.css"}}).body
	for _, class := range []string{".ai-after", ".ai-row"} {
		mustHave(t, "look.css", css, class+"[hidden]")
	}

	js := do(t, w.asset, in{path: map[string]string{"path": "city.js"}}).body
	mustHave(t, "city.js", js, `var mine = !stage && !document.getElementById('watch-url') ? null : {`)

	w.PrivateChecks = func() float64 { return 0 }
	on := with(t, w, capsMail, w.home, nil)
	mustHave(t, "home", on, `id="watch-url"`, `<p>or use</p>`, "Each building is an SI service. The one in front is yours.")
}

// A tab switched away stops the frames of the picture. The count of them
// starts again, so that the pause is not read as a slow device.
func TestTheCityStartsItsCountAgainAfterATabSwitch(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	js := do(t, w.asset, in{path: map[string]string{"path": "city.js"}}).body
	mustHave(t, "city.js", js, `document.addEventListener('visibilitychange', function () { from = 0;`)
}

// The text of a status page says of an empty list what the page says.
func TestTheTextOfAPageClaimsNoMoreThanThePage(t *testing.T) {
	t.Parallel()

	w, now := site(t)
	s := w.Engine.Snapshot().Public()

	v := *s.Service("openai")
	s.Incidents = nil

	v.Status, v.Open = status.Major, nil
	mustHave(t, "a problem not yet confirmed", w.incidentLines(s, &v, now), unconfirmedNote)
	mustLack(t, "a problem not yet confirmed", w.incidentLines(s, &v, now), "No incidents")

	blind := engine.Service{Def: v.Def, HasO: true, Official: status.NoData, Unmonitored: true, Measured: status.NoData, Status: status.NoData}
	mustHave(t, "a service we cannot tell of", w.incidentLines(s, &blind, now), BlindNote(&blind))
	mustLack(t, "a service we cannot tell of", w.incidentLines(s, &blind, now), "No incidents")
}

// The documents say that watching your own website is off by default no later
// than they first speak of it, and the release notes give what everybody gets
// first.
func TestTheDocumentsSayItIsOff(t *testing.T) {
	t.Parallel()

	read := func(name string) string {
		b, err := os.ReadFile("../../" + name)
		if err != nil {
			t.Fatal(err)
		}

		return string(b)
	}

	readme := read("README.md")
	if off, first := strings.Index(readme, "is off by default"), strings.Index(readme, "`stop_watching`"); off < 0 || off > first {
		t.Error("README.md names the tools for your own website before it says they are off by default")
	}

	if intro, _, _ := strings.Cut(read("docs/MCP.md"), "## Add it"); !strings.Contains(intro, "off by default") {
		t.Error("docs/MCP.md speaks of your own website without saying it is off by default")
	}

	_, notes, _ := strings.Cut(read("CHANGELOG.md"), "## v0.1.28 ")
	notes, _, _ = strings.Cut(notes, "\n## ")
	everybody, own, found := strings.Cut(notes, "### Watching your own website\n\n- ")

	if !found {
		t.Fatal("v0.1.28 has no part of its own for watching your own website")
	}

	for _, word := range []string{"stop_watching", "/watch`", "your own app"} {
		if strings.Contains(everybody, word) {
			t.Errorf("v0.1.28 says %q among what everybody gets", word)
		}
	}

	if first, _, _ := strings.Cut(own, "\n- "); !strings.Contains(first, "SITES_PRIVATE=on") {
		t.Errorf("the first note on your own website does not say it is off: %q", first)
	}
}

// A box that is not ticked is drawn as the other boxes are, in the dark too.
func TestAnUntickedBoxIsNotFilled(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile("../../web/static/look.css")
	if err != nil {
		t.Fatal(err)
	}

	mustHave(t, "look.css", string(b), `.check input[type="checkbox"]:not(:checked) { appearance: none;`)
}
