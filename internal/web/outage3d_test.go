package web

import (
	"bytes"
	"compress/gzip"
	"html/template"
	"maps"
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/engine"
)

var (
	row3dRe  = regexp.MustCompile(`(?s)<li data-link data-from="([^"]*)" data-to="([^"]*)" data-strength="[a-z-]*" data-claim="([a-z]+)"(?: data-can)?>(.*?)</details></li>`)
	node3dRe = regexp.MustCompile(`<li data-node="([^"]*)" data-floor="[0-3]" data-state="([a-z-]+)"([^>]*)>`)
	verRe    = regexp.MustCompile(`data-version="([0-9a-f]{12})"`)
	// A row of the page's own lists, which a visitor with no script reads.
	listedRe = regexp.MustCompile(`<li class="linkrow">\n<span class="line">`)
)

type link3D struct{ claim, html string }

// rows3D are the rows of the 3D section, by who uses whom.
func rows3D(t *testing.T, name, body string) map[[2]string]link3D {
	t.Helper()

	out := map[[2]string]link3D{}

	for _, m := range row3dRe.FindAllStringSubmatch(body, -1) {
		key := [2]string{m[1], m[2]}
		if _, twice := out[key]; twice {
			t.Errorf("%s: %v is listed twice", name, key)
		}

		out[key] = link3D{claim: m[3], html: m[4]}
	}

	return out
}

// outside3D is a page without its 3D section.
func outside3D(t *testing.T, name, body string) string {
	t.Helper()

	i, j := strings.Index(body, `<section class="o3d"`), strings.Index(body, `<p class="o3d-note" data-how`)
	if i < 0 || j < i {
		t.Fatalf("%s: no 3D section", name)
	}

	return body[:i] + body[j+strings.Index(body[j:], "</section>"):]
}

func mapPage(t *testing.T, w *Web) string {
	t.Helper()

	w.mu.Lock()
	w.cache = map[string]cached{}
	w.mu.Unlock()

	return do(t, w.impactMap, in{url: "/map"}).body
}

func gzipped(body string) int {
	var z bytes.Buffer

	g := gzip.NewWriter(&z)
	_, _ = g.Write([]byte(body))
	_ = g.Close()

	return z.Len()
}

// The page's lists hold every link the picture can draw, with or without a
// script, the part is shown wherever its link is, and no page is too big.
func TestI90AndI92TheListHoldsEveryLinkWithItsPart(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{silent: []string{"aws", "huggingface"}})
	reads(t, w, now, "aws", troubled("Errors", now))
	named(t, w, now, "huggingface", "This is due to an ongoing AWS outage.")

	all := w.Engine.Snapshot().Impact()
	linked := map[string]bool{}

	for _, u := range all {
		linked[u.Slug] = true

		for _, l := range u.Links {
			linked[l.Service] = true
		}
	}

	check := func(name, body string) {
		t.Helper()

		nodes := map[string]bool{}
		for _, n := range node3dRe.FindAllStringSubmatch(body, -1) {
			nodes[n[1]] = true
		}

		if len(nodes) != len(linked) {
			t.Errorf("%s: %d nodes for %d linked services", name, len(nodes), len(linked))
		}

		for key, row := range rows3D(t, name, body) {
			for _, u := range all {
				for _, l := range u.Links {
					if key == [2]string{l.Service, u.Slug} && l.Part != "" && !strings.Contains(row.html, template.HTMLEscapeString(l.Part)) {
						t.Errorf("%s: %v lacks the part %q", name, key, l.Part)
					}
				}
			}
		}

		rest := outside3D(t, name, body)
		for _, attr := range []string{"data-node", "data-link", "data-claim"} {
			if strings.Contains(rest, attr) {
				t.Errorf("%s: %s outside the 3D section", name, attr)
			}
		}

		mustHave(t, name, body, `/static/outage3d.js?v=`, `/static/outage3d.css?v=`, "<ul data-nodes hidden>")

		if n := gzipped(body); n > 40*1024 {
			t.Errorf("%s: %d bytes compressed, more than 40 KB", name, n)
		}

		t.Logf("%s: %d bytes, %d compressed", name, len(body), gzipped(body))
	}

	body := mapPage(t, w)
	check("/map", body)
	mustHave(t, "/map", body, "<ul data-links>\n", `<p class="o3d-note" data-how>`)

	for _, u := range all {
		body := affected(t, w, u.Slug).body
		check(u.Slug, body)
		mustHave(t, u.Slug, body, `data-start="`+u.Slug+`"`, "<ul data-links hidden>", `data-how hidden>`)

		// Without a script the provider's page lists its own links.
		want := len(u.Links)

		for _, up := range all {
			for _, l := range up.Links {
				if l.Service == u.Slug {
					want++
				}
			}
		}

		if got := len(listedRe.FindAllString(body, -1)); got != want {
			t.Errorf("%s: %d rows without a script, for %d links", u.Slug, got, want)
		}
	}

	mustLack(t, "a page with no picture", do(t, w.status, in{path: map[string]string{"slug": "aws"}}).body, "outage3d")
}

// I95: for every provider the rows that point at it are the engine's links,
// on the map and on the provider's own page.
func TestI95ThePictureHoldsTheEnginesLinks(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{silent: []string{"aws", "huggingface"}})
	named(t, w, now, "huggingface", "This is due to an ongoing AWS outage.")

	all := w.Engine.Snapshot().Impact()

	for _, u := range all {
		for name, body := range map[string]string{"/map": mapPage(t, w), u.Slug: affected(t, w, u.Slug).body} {
			want, got := map[string]bool{}, map[string]bool{}
			for _, l := range u.Links {
				want[l.Service] = true
			}

			for key := range rows3D(t, name, body) {
				if key[1] == u.Slug {
					got[key[0]] = true
				}
			}

			if !maps.Equal(got, want) {
				t.Errorf("%s: the rows for %s are %v, the engine's links %v", name, u.Slug, got, want)
			}
		}
	}
}

// I96: the script draws a red line for a row marked "named" and no other, and
// only the engine's named claim is marked so.
func TestI96OnlyANamedClaimIsMarkedNamed(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{silent: []string{"aws", "huggingface"}})

	for name, step := range map[string]func(){
		"a shared bad hour": func() {
			reads(t, w, now, "aws", troubled("Errors", now))
			reads(t, w, now, "huggingface", troubled("Errors", now))
		},
		"a named cause": func() { named(t, w, now, "huggingface", "This is due to an ongoing AWS outage.") },
	} {
		step()

		rows := rows3D(t, name, mapPage(t, w))
		n := 0

		for _, u := range w.Engine.Snapshot().Impact() {
			for _, l := range u.Links {
				row := rows[[2]string{l.Service, u.Slug}]
				if row.claim != claim3D[l.Claim] {
					t.Errorf("%s: %s uses %s is marked %q, the engine says %q", name, l.Service, u.Slug, row.claim, l.Claim)
				}

				if l.Claim != engine.ClaimNamed {
					continue
				}

				// Its proof is the service's own sentence, not the link's quote.
				n++

				// Said once: in the title of a link no file holds, else under it.
				says := "Says " + u.Name + " caused its trouble."
				if !l.Listed {
					says = "</b> says its trouble was caused by <b>" + u.Name
					mustLack(t, name, row.html, "Says "+u.Name+" caused its trouble.")
				}

				mustHave(t, name, row.html, says, `<q class="vendor-quote">`+l.Statement.Text+`</q>`, "status page, ", "Our incident page →")

				if l.Quote != "" && strings.Contains(row.html, template.HTMLEscapeString(l.Quote)) {
					t.Errorf("%s: a named row shows the link's quote", name)
				}
			}
		}

		if name == "a named cause" && n == 0 {
			t.Errorf("no link is named")
		}
	}
}

// I97: the section's version says whether the data changed, which is what the
// script goes by after a live refresh (smoke/map3d_test.go drives that).
func TestI97TheVersionFollowsTheData(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{silent: []string{"aws", "huggingface"}})
	quiet(t, w, now, "aws")

	version := func() string {
		body := mapPage(t, w)
		m := verRe.FindStringSubmatch(body)

		if m == nil {
			t.Fatal("no version")
		}

		if a := verRe.FindStringSubmatch(affected(t, w, "aws").body); a == nil || a[1] != m[1] {
			t.Errorf("/affected-by/aws has version %v, /map %s", a, m[1])
		}

		return m[1]
	}

	first := version()
	if again := version(); again != first {
		t.Errorf("the same data has versions %s and %s", first, again)
	}

	seen := map[string]bool{first: true}

	for name, step := range map[string]func(){
		"a state and an incident": func() { reads(t, w, now, "aws", troubled("Errors in one region", now)) },
		"a claim":                 func() { named(t, w, now, "huggingface", "This is due to an ongoing AWS outage.") },
	} {
		step()

		v := version()
		if seen[v] {
			t.Errorf("%s: the version did not change", name)
		}

		seen[v] = true
	}
}

func TestThe3DNodesCarryWhatSearchAndTheViewNeed(t *testing.T) {
	t.Parallel()

	w, now := siteFrom(t, fixture{silent: []string{"aws"}})
	addLink(w, "elevenlabs", "gemini-api")
	reads(t, w, now, "gemini-api", troubled("The app is slow", now))

	s := w.Engine.Snapshot().Public()
	nodes := map[string]Node3D{}

	for _, n := range outage3D(s, now).Nodes {
		nodes[n.Slug] = n
	}

	for slug, name := range map[string]string{"openai": "ChatGPT", "anthropic": "Claude", "xai": "Grok"} {
		n := nodes[slug]
		if !strings.Contains(n.Name+" "+n.Short+" "+n.Alias, name) {
			t.Errorf("%s is not found as %s: %+v", slug, name, n)
		}
	}

	if n, ok := nodes["gemini-api"]; !ok || n.Detail != "" || n.Name != "Gemini API" {
		t.Errorf("the Gemini API's node carries the app's: %+v", n)
	}

	if n := nodes["microsoft-365"]; n.URL != "" || n.State != "no-data" {
		t.Errorf("a supplier: %+v", n)
	}

	// With our own checks late nothing is said of any state.
	late := *s
	late.MonitoringDegraded = true

	for _, n := range outage3D(&late, now).Nodes {
		if n.State != "no-data" || n.Detail != "" {
			t.Errorf("monitoring degraded: %+v", n)
		}
	}
}
