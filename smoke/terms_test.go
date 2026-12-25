package smoke

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The wording rule of the site, as a browser shows it. What a visitor reads
// names the subject "Super Intelligence": two words, both capitalised, in
// full. It never says "AI", "artificial intelligence" or "SI", and never
// spells the term another way. A provider's own name stays as its owner
// spells it. (The words people search by are in the description tags, which
// a browser does not show; internal/web/terms_test.go holds those.)

const term = "Super Intelligence"

var (
	slipRes = []*regexp.Regexp{
		regexp.MustCompile(`\bAI\b`), regexp.MustCompile(`\bSI\b`), regexp.MustCompile(`(?i)artificial[\s-]+intelligence`),
	}
	anySpelling = regexp.MustCompile(`(?i)super[\s-]*intelligen[a-z]*`)

	// Names of others that carry "AI" as a word of their own; the names the
	// status API lists are added to these.
	// The few texts of ours that say it, word for word (wording.Allowed).
	allowedTexts = []string{
		"See which AI services are down", "We watch the AI services your app depends on, and your app too.", "Each building is an AI service",
		// The line under the headline where only the services are watched.
		"We watch the AI services your app depends on.",
		"AI services down? ChatGPT, Claude, Cursor", "Use your AI", "Which AI do you use?", "Another AI app", "See if an AI service you use has a problem.",
		"Connect your AI",
	}

	thirdPartyNames = []string{
		"Azure OpenAI", "Vercel AI Gateway", "Cloudflare AI Gateway", "Together AI", "Mistral AI", "Fireworks AI", "Google AI Studio", "Workers AI",
	}
)

// unbroken reads a non-breaking space as a space: the two words of the term are
// tied together where a line must not break between them.
func unbroken(s string) string { return strings.ReplaceAll(s, " ", " ") }

// providerNames is every name the status API gives a service, with the fixed
// list above, longest first.
func providerNames(t *testing.T) []string {
	t.Helper()

	var st struct {
		Data struct {
			Services []struct {
				Name string `json:"name"`
			} `json:"services"`
		} `json:"data"`
	}

	if err := json.Unmarshal([]byte(get(t, "/api/v1/status").Body), &st); err != nil || len(st.Data.Services) < 2 {
		fatalf(t, "/api/v1/status did not list the services: %v", err)
	}

	names := append([]string(nil), thirdPartyNames...)
	for _, s := range st.Data.Services {
		if s.Name != "" {
			names = append(names, s.Name)
		}
	}

	sort.SliceStable(names, func(i, j int) bool { return len(names[i]) > len(names[j]) })

	return names
}

// slips is every place a text breaks the wording rule, with the words around it.
func slips(text string, names []string) []string {
	text = unbroken(text)

	// Whole texts first: a name taken out of one would leave the rest.
	for _, n := range append(append([]string(nil), allowedTexts...), names...) {
		text = strings.ReplaceAll(text, n, " ")
	}

	var out []string

	for _, re := range append(append([]*regexp.Regexp(nil), slipRes...), anySpelling) {
		for _, loc := range re.FindAllStringIndex(text, -1) {
			if re == anySpelling && text[loc[0]:loc[1]] == term {
				continue
			}

			from, to := max(loc[0]-40, 0), min(loc[1]+40, len(text))
			out = append(out, strings.Join(strings.Fields(strings.ToValidUTF8(text[from:to], "")), " "))
		}
	}

	return out
}

// readable is what a person can come to read on the loaded page beyond its
// text: the tab title and every alt, aria-label, title and placeholder.
const readable = `(function(){
	var out = [document.title];
	document.querySelectorAll("[alt],[aria-label],[title],[placeholder]").forEach(function(e){
		["alt","aria-label","title","placeholder"].forEach(function(a){ if (e.getAttribute(a)) out.push(e.getAttribute(a)); });
	});
	document.querySelectorAll("svg title").forEach(function(e){ out.push(e.textContent); });
	return out.join("\n");
})()`

// splitPairs lists the headings, buttons, links, labels and table headers
// where a line break falls between "Super" and "Intelligence".
const splitPairs = `(function(){
	var bad = [];
	document.querySelectorAll("h1,h2,h3,a,button,th,label,summary,nav span").forEach(function(el){
		if (!el.getClientRects().length) return;
		var w = document.createTreeWalker(el, NodeFilter.SHOW_TEXT), n;
		while ((n = w.nextNode())) {
			var i = n.data.indexOf("Super Intelligence");
			if (i < 0) continue;
			var a = document.createRange(), b = document.createRange();
			a.setStart(n, i); a.setEnd(n, i + 5);
			b.setStart(n, i + 6); b.setEnd(n, i + 18);
			var ra = a.getBoundingClientRect(), rb = b.getBoundingClientRect();
			if (ra.height && rb.height && Math.abs(ra.top - rb.top) > 2) bad.push(el.tagName.toLowerCase() + ": " + el.textContent.trim().slice(0, 70));
		}
	});
	return [...new Set(bad)].join(" | ");
})()`

// wordingSweep loads each page at 1280 and at 390 and reads it the way a
// visitor does. It returns how many pages named the term.
func wordingSweep(t *testing.T, p *tab, vp string, paths []string, names []string) int {
	t.Helper()

	named := 0

	for _, path := range paths {
		where := path + " at " + vp

		p.see(where, p.goTo(path), 200, "")

		body := p.str(`document.body.innerText`)
		if strings.TrimSpace(body) == "" {
			failf(t, "%s: nothing to read", where)
		}

		if strings.Contains(unbroken(body), term) {
			named++
		}

		for _, s := range slips(body, names) {
			failf(t, "%s: the page says %q", where, s)
		}

		for _, s := range slips(p.str(readable), names) {
			failf(t, "%s: a title or a label says %q", where, s)
		}

		if split := p.str(splitPairs); split != "" {
			failf(t, "%s: a line breaks between Super and Intelligence in: %s", where, split)
		}

		if over := p.overflow(); over > 0 {
			failf(t, "%s: the page scrolls sideways by %vpx", where, over)
		}
	}

	return named
}

// TestHomeHeroIntroducesTheTerm: the first screen is the owner's headline
// and line, word for word, at desktop and at phone width. Only those words
// say "AI"; the footer says what OpenSI stands for; the tab title names
// OpenSI.
func TestHomeHeroIntroducesTheTerm(t *testing.T) {
	need(t)

	for name, opts := range map[string][]tabOption{"1280px": nil, "390px": {phone()}} {
		p := open(t, opts...)
		where := "/ hero at " + name

		p.see(where, p.goTo("/"), 200, "See which AI services are down")

		says, tells := "We watch the AI services your app depends on.", " We tell you when one breaks."
		if sitesOn {
			says, tells = "We watch the AI services your app depends on, and your app too.", " We tell you when either breaks."
		}

		for sel, want := range map[string]string{
			// The owner's words. A phone has room for the first sentence of
			// the line; the next heading says the second.
			"section.first h1": "See which AI services are down",
			"section.first .what": map[string]string{
				"1280px": says + tells,
				"390px":  says,
			}[name],
		} {
			if got := unbroken(p.text(sel)); got != want {
				failf(t, "%s: %s reads %q, want %q", where, sel, got, want)
			}
		}

		hero := p.text("section.first h1") + "\n" + p.text("section.first .what")

		if foot := unbroken(p.text("footer")); !strings.Contains(foot, "OpenSI stands for Open Super Intelligence.") {
			failf(t, "%s: the footer does not say what OpenSI stands for: %q", where, firstLine(foot))
		}

		for _, s := range slips(hero, nil) {
			failf(t, "%s: the hero says %q", where, s)
		}

		title := p.str(`document.title`)
		// The title says the term once. A headline too long for that (60
		// characters with the shortest tail that says it, 28 long) ends with
		// the short product name, and then the hero is where the term is said.
		searched, short := strings.CutSuffix(title, " · OpenSI Health")
		tooLong := short && strings.Count(title, term) == 0 && len([]rune(searched))+28 > 60

		if (strings.Count(title, term) != 1 && !tooLong) || !strings.Contains(title, "OpenSI") {
			failf(t, "%s: the title needs Super Intelligence once (or the short name, when the term does not fit) and OpenSI: %q", where, title)
		}

		for _, s := range slips(title, nil) {
			failf(t, "%s: the title says %q", where, s)
		}

		// The headline takes at most three lines at 1280 and at 390.
		lines := p.num(`(function(){ var h = document.querySelector("section.first h1"); return Math.round(h.getBoundingClientRect().height / parseFloat(getComputedStyle(h).lineHeight)); })()`)
		if limit := map[string]float64{"1280px": 3, "390px": 3}[name]; lines > limit {
			failf(t, "%s: the headline takes %v lines, want at most %v", where, lines, limit)
		}

		if split := p.str(splitPairs); split != "" {
			failf(t, "%s: a line breaks between Super and Intelligence in: %s", where, split)
		}

		if over := p.overflow(); over > 0 {
			failf(t, "%s: the page scrolls sideways by %vpx", where, over)
		}

		p.shot(where)
		p.clean(where)
	}
}

// TestNoPageShowsAIOrSIInTheBrowser reads the pages a visitor meets, at 1280
// and at 390, signed out and on the dashboard: the home page, the directory,
// a status page, an is-it-down page, a comparison, pricing, about,
// methodology, the API docs, one page of each generated family, the lists,
// a report, an incident, the 404 page and the dashboard.
func TestNoPageShowsAIOrSIInTheBrowser(t *testing.T) {
	need(t)

	if comingSoon {
		t.Skip("TestComingSoon reads the coming-soon pages")
	}

	s := discover(t)
	f := discoverFamilies(t, s)
	names := providerNames(t)

	paths := []string{
		"/", "/tools", "/tools/" + s.category, "/status/" + s.slug, "/status/" + s.slug + "/" + s.model, "/is-" + s.slug + "-down",
		"/compare/" + s.slug + "-vs-" + s.other, "/pricing", "/about", "/methodology", "/how-uptime-is-counted", "/docs/api", "/privacy", "/terms",
		f.outages, f.latency, f.uptime, f.alternatives, "/fastest-llm-api", "/drift", "/incidents", "/incidents/" + s.incident,
		"/reports/" + s.month, "/signin",
	}

	for vp, opts := range map[string][]tabOption{"1280": nil, "390": {phone()}} {
		p := open(t, opts...)

		if named := wordingSweep(t, p, vp, paths, names); named < 15 {
			failf(t, "at %s only %d of %d pages name %s at all", vp, named, len(paths), term)
		}

		// The 404 page, which answers 404 and is a page all the same.
		p.clean("wording sweep at " + vp)
		p.goTo("/status/no-such-service")

		for _, sl := range slips(p.body()+"\n"+p.str(readable), names) {
			failf(t, "the 404 page at %s says %q", vp, sl)
		}

		if !strings.Contains(unbroken(p.body()), "All Super Intelligence services") {
			failf(t, "the 404 page at %s does not offer \"All Super Intelligence services\"", vp)
		}

		// The dashboard, signed in.
		p.signIn(email("wording-" + vp))
		wordingSweep(t, p, vp, []string{"/app", "/", "/pricing"}, names)
		p.shot("the dashboard at " + vp + ", read for the wording rule")
		p.clean("wording sweep at "+vp+", after the 404 page", "HTTP 404")
	}
}
