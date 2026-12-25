package web

import (
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

var internalLink = regexp.MustCompile(`href="(/(?:status|compare|is-)[^"#?]*)`)

// A link to a page that answers 404 is worse than no link. Every status,
// comparison and "is it down" link of every status and "is it down" page is
// followed: a service that waits for its first result has no page, so
// nothing may point at it. groq is such a service here: it has a status
// page of its own and nothing has been read. mistral and gemini-api have no
// status page and no answer: they have a "coming soon" page, which answers.
func TestStatusPagesLinkOnlyToPagesThatAnswer(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{silent: []string{"mistral", "gemini-api", "groq"}})
	all, s := w.Engine.Snapshot(), w.Engine.Snapshot().Public()

	if len(all.Services) == len(s.Services) {
		t.Fatalf("every service of the fixture has data: the test proves nothing")
	}

	seen := map[string]bool{}

	for _, v := range s.Services {
		for _, from := range []string{"/status/" + v.Def.Slug, "/is-" + v.Def.Slug + "-down"} {
			h, params := route(w, from)
			page := do(t, h, in{path: params})

			if page.code != 200 {
				t.Fatalf("%s answers %d", from, page.code)
			}

			for _, m := range internalLink.FindAllStringSubmatch(page.body, -1) {
				if seen[m[1]] {
					continue
				}

				seen[m[1]] = true

				h, params := route(w, m[1])
				if res := do(t, h, in{path: params}); res.code != 200 {
					t.Errorf("%s links to %s, which answers %d", from, m[1], res.code)
				}
			}
		}
	}

	if len(seen) < len(s.Services) {
		t.Fatalf("only %d links were followed", len(seen))
	}
}

var ongoingFor = regexp.MustCompile(`ongoing for ([^.<]+)\.`)

// An open incident has one age. The sentence that says "ongoing for" is
// written when the incident last changed, so it is worked out again when the
// page is drawn: the banner, the incident page, its description and the feed
// all say the duration the "Duration so far" tile says.
func TestAnOpenIncidentSaysOneDurationEverywhere(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{episode: 35 * time.Minute})

	inc := w.Engine.Snapshot().Public().Service("anthropic").Open
	if inc == nil {
		t.Fatalf("the fixture has no open incident for anthropic: the test proves nothing")
	}

	want := incident.Human(inc.Duration(now))
	if stored := ongoingFor.FindStringSubmatch(inc.Summary); stored == nil || stored[1] == want {
		t.Fatalf("the stored summary %q is not stale (the incident is %s old): the test proves nothing", inc.Summary, want)
	}

	feed := do(t, w.rss, in{})
	pages := map[string]string{
		"/incidents/" + jsonNumber(inc.ID): do(t, w.incident, in{path: map[string]string{"id": jsonNumber(inc.ID)}}).body,
		"/rss/incidents.xml":               feed.body,
		"/incidents, said a minute on":     "",
	}

	// A minute later the same pages say a minute more.
	later := now.Add(time.Minute)
	w.Now = func() time.Time { return later }

	w.mu.Lock()
	w.cache = map[string]cached{}
	w.mu.Unlock()

	pages["/incidents, said a minute on"] = do(t, w.incident, in{path: map[string]string{"id": jsonNumber(inc.ID)}}).body

	// The service's own page says it beside the incident's name.
	mustHave(t, "/status/anthropic", do(t, w.status, in{path: map[string]string{"slug": "anthropic"}}).body, "<span>For "+incident.Human(inc.Duration(later))+"</span>")

	for name, body := range pages {
		want := want
		if strings.HasSuffix(name, "a minute on") {
			want = incident.Human(inc.Duration(later))
		}

		said := ongoingFor.FindAllStringSubmatch(body, -1)
		if len(said) == 0 {
			t.Errorf("%s does not say how long the incident has been going", name)
		}

		for _, m := range said {
			if m[1] != want {
				t.Errorf("%s says “ongoing for %s”; the incident is %s old", name, m[1], want)
			}
		}
	}

	if page := pages["/incidents/"+jsonNumber(inc.ID)]; !strings.Contains(page, `Duration so far</dt><dd>`+want+`<`) {
		t.Errorf("the incident page's duration tile does not say %s", want)
	}
}

// A share image is read in a feed, far from the page. A service we know only
// through its official status page has a status and a source: the image
// names the source. "No fresh signal" is for a service with no signal now,
// and "No status source yet" for one that nothing could give a status.
func TestShareImageSaysWhereAStatusComesFrom(t *testing.T) {
	t.Parallel()

	// groq has a status page of its own and no reading: no signal for now.
	// mistral has no status page and no answer: no source.
	w, _ := siteFrom(t, fixture{silent: []string{"mistral", "groq"}})
	all := w.Engine.Snapshot()

	official, bare, sourceless := 0, 0, 0

	for _, v := range all.Services {
		_, line, _, _, err := w.shareText(all, v.Def.Slug)
		if err != nil {
			t.Fatalf("%s: %v", v.Def.Slug, err)
		}

		switch {
		case v.HasUptime:
		case v.Source == engine.SourceOfficial:
			official++

			if line != "From the official status page" {
				t.Errorf("%s is known through its official page; its image says %q", v.Def.Slug, line)
			}
		case v.Status == status.NoData:
			bare++

			want := "No fresh signal"
			if v.Sourceless() {
				sourceless++
				want = "No status source yet"
			}

			if line != want {
				t.Errorf("%s has no signal; its image says %q, want %q", v.Def.Slug, line, want)
			}
		default:
			if line == "No fresh signal" || line != SourceNote(v) {
				t.Errorf("%s is %s (%s); its image says %q", v.Def.Slug, v.Status.Label(), SourceNote(v), line)
			}
		}
	}

	if official == 0 || bare == sourceless || sourceless == 0 {
		t.Fatalf("the fixture has %d official-only services, %d without a signal and %d of those without a source: the test proves nothing", official, bare, sourceless)
	}
}

var (
	codeBlock = regexp.MustCompile(`<div class="(?:code|snip)">(?:<code>)?([^<]*)</(?:div|code)>`)
	copyText  = regexp.MustCompile(`data-copy="([^"]*)" data-event="badge_snippet_copied"`)
)

// The badge snippet a visitor reads is the one the button copies: the image,
// wrapped in a link back to the status page, as /docs/api says.
func TestBadgeSnippetShownIsTheSnippetCopied(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	s := w.Engine.Snapshot().Public()

	check := func(page, body, alt, slug string) {
		t.Helper()

		shown, copied := codeBlock.FindStringSubmatch(body), copyText.FindStringSubmatch(body)
		if shown == nil || copied == nil {
			t.Fatalf("%s: no badge snippet", page)
		}

		want := "[![" + alt + "](https://opensi.health/badge/" + slug + ".svg)](https://opensi.health/status/" + slug + account.BadgeMark + ")"

		if got := html.UnescapeString(shown[1]); got != want {
			t.Errorf("%s shows %q, want %q", page, got, want)
		}

		if got := html.UnescapeString(copied[1]); got != want {
			t.Errorf("%s copies %q, want %q", page, got, want)
		}
	}

	shown, soon := 0, 0

	for _, v := range s.Services {
		body := do(t, w.status, in{path: map[string]string{"slug": v.Def.Slug}}).body

		// The page of a provider that is coming soon shows no status, and
		// so offers no badge of one.
		if noSource(v) {
			soon++

			if codeBlock.MatchString(body) || copyText.MatchString(body) {
				t.Errorf("/status/%s offers a badge snippet for a provider with no status", v.Def.Slug)
			}

			continue
		}

		shown++

		check("/status/"+v.Def.Slug, body, v.Def.Name+" status", v.Def.Slug)
	}

	if shown < 10 || soon == 0 {
		t.Fatalf("%d pages with a snippet and %d coming soon were checked: the test proves nothing", shown, soon)
	}

	docs := do(t, w.static_("docs_api"), in{}).body
	if m := regexp.MustCompile(`/badge/([a-z0-9-]+)\.svg`).FindStringSubmatch(docs); m != nil {
		check("/docs/api", docs, w.Engine.Snapshot().Public().Service(m[1]).Def.Name+" status", m[1])
	} else {
		t.Fatalf("the API page has no badge snippet")
	}
}

// The search box finds a provider by name. It does not find a model, so it
// does not offer to.
func TestSearchBoxPromisesOnlyWhatItFinds(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	if res := do(t, w.tools, in{query: map[string]string{"q": "gpt-4o"}}); res.location != "" {
		t.Skipf("a model name now finds %s: the box may say so again", res.location)
	}

	home := do(t, w.home, in{}).body
	mustHave(t, "/", home, `<label class="sr" for="provider-search">Find a service</label>`, `placeholder="Find a service"`)

	for _, path := range []string{"/", "/tools", "/status/openai", "/is-chatgpt-down"} {
		h, params := route(w, path)
		mustLack(t, path, do(t, h, in{path: params}).body, "provider or model")
	}
}

// The footer names the weekly email by what it is.
func TestFooterNamesTheWeeklyEmail(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	foot := footOf(t, do(t, w.home, in{}).body)

	mustHave(t, "footer", foot, `<a href="/weekly">Weekly email</a>`)
	mustLack(t, "footer", foot, "Newsletter")
}

// The form says "Do not put a key in this form": no choice in it offers one.
func TestContributeFormDoesNotAskForAKey(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	body := do(t, w.contribute, in{}).body
	form := body[strings.Index(body, `<form method="post" action="/contribute/send"`):]

	mustHave(t, "/contribute", body, "Do not put a key in this form.")
	mustHave(t, "/contribute form", form, `value="tokens" required checked> give API credits</label>`)
	mustLack(t, "/contribute form", form[:strings.Index(form, "</fieldset>")], "key")
}

// The methodology is a public page: it says how often each check runs and
// nothing about how the instance is configured, and it explains "Sample
// data" only on a site that shows some.
func TestMethodologyIsWrittenForAVisitor(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	b := w.Config.Get()
	p := b.Cost.Active()

	render := func(sample bool) string {
		pg := w.page("t", "d", "/methodology")
		s := *pg.S
		s.Sample = sample
		pg.S = &s
		pg.D = map[string]any{"Profile": p, "ProfileName": b.Cost.Cost.Profile, "Heading": "h", "Lead": "l", "F": w.facts(b, pg.S), "Calls": 1}

		body, err := w.html("methodology", pg)
		if err != nil {
			t.Fatal(err)
		}

		return squeeze(string(body))
	}

	for _, sample := range []bool{true, false} {
		text := render(sample)

		mustHave(t, "/methodology", text, "We check API reachability "+Every(p.Liveness.D())+", a small model "+Every(p.Inference.D()))
		mustLack(t, "/methodology", text, "This instance", " profile", "local or demo", ">"+b.Cost.Cost.Profile+"<")

		if said := strings.Contains(text, "Data marked “Sample data” is generated"); said != sample {
			t.Errorf("sample data shown: %v; the page explains it: %v", sample, said)
		}
	}

	// The page a visitor gets is the same template with the site's own data.
	live := squeeze(do(t, w.static_("methodology"), in{}).body)
	if !w.Engine.Snapshot().Public().Sample || !strings.Contains(live, "Data marked “Sample data” is generated") {
		t.Errorf("the fixture shows sample data and /methodology does not explain it")
	}
}

// A site that calls no provider's API yet must not read as if its model
// probes run: the methodology says so above the schedule, and drops the
// sentence once one provider is called.
func TestMethodologySaysWhenNoModelCallsRunYet(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	b := w.Config.Get()
	p := b.Cost.Active()
	note := "No model calls run today."

	render := func(calls int) string {
		pg := w.page("t", "d", "/methodology")
		pg.D = map[string]any{"Profile": p, "ProfileName": b.Cost.Cost.Profile, "Heading": "h", "Lead": "l", "F": w.facts(b, pg.S), "Calls": calls, "Reached": true}

		body, err := w.html("methodology", pg)
		if err != nil {
			t.Fatal(err)
		}

		return squeeze(string(body))
	}

	none := render(0)
	small := "a small model is called " + Every(p.Inference.D())
	mustHave(t, "/methodology with no calls", none, note, "Planned", small, "we check "+Every(p.Liveness.D())+" that its API server answers")
	mustLack(t, "/methodology with no calls", none, "We check API reachability")

	// The model schedule is a plan, under its own heading, after the note.
	if strings.Index(none, note) > strings.Index(none, "Planned") || strings.Index(none, "Planned") > strings.Index(none, small) {
		t.Errorf("the model schedule is not under the heading Planned, after the note")
	}

	mustLack(t, "/methodology with calls", render(1), note, "Planned")
}
