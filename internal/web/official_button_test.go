package web

import (
	"html/template"
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// The button to the official page says only that. Where the link has to say
// whose page it is or what it leaves out, it is a line of text instead.
func TestTheOfficialPageButtonHoldsNoSentence(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	button := regexp.MustCompile(`class="btn[^"]*">[^<]*status page`)

	for _, slug := range []string{"cursor", "xai", "gemini-api"} {
		body := do(t, w.status, in{path: map[string]string{"slug": slug}}).body
		v := w.Engine.Snapshot().Service(slug)

		if button.MatchString(body) {
			t.Errorf("/status/%s has a sentence in a button", slug)
		}

		if v.Def.OfficialScope() != "" {
			mustHave(t, slug, visible(body), "Its status page: "+v.Def.OfficialScope()+".")
		}
	}

}

// The source of a status takes no line of its own: whatever the page says of
// a service, the words that name its status page lead there, once above the
// figures.
func TestEveryStatusLeadsToItsSource(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	linked := 0

	for _, v := range w.Engine.Snapshot().Services {
		if !present(v) || noSource(v) || v.Def.OfficialPage() == "" {
			continue
		}

		body := do(t, w.status, in{path: map[string]string{"slug": v.Def.Slug}}).body
		top, _, _ := strings.Cut(body, `class="wrap svc-notes"`)
		link := regexp.MustCompile(`<a href="` + regexp.QuoteMeta(template.HTMLEscapeString(v.Def.OfficialPage())) + `" rel="noopener nofollow">([^<]*status page)</a>`)

		if got := link.FindAllStringSubmatch(top, -1); len(got) != 1 {
			t.Errorf("/status/%s links its official page %d times above the figures, want once: %q", v.Def.Slug, len(got), visible(top))
		}

		linked++
	}

	if linked < 4 {
		t.Fatalf("only %d services had an official page to look at", linked)
	}
}

// Every state of a service names the page, or gets the words added.
func TestTheSourceIsLinkedInEveryState(t *testing.T) {
	t.Parallel()

	v := &engine.Service{Def: &catalog.Service{Name: "Acme", Slug: "acme", Official: &catalog.OfficialSpec{URL: "https://status.acme.test/a?b=1&c=2"}}}

	const href = `<a href="https://status.acme.test/a?b=1&amp;c=2" rel="noopener nofollow">`

	for _, c := range []struct{ lines, want []string }{
		{[]string{"The official Acme status page reports a problem. Our own checks are answered normally.", "", "from the official status page"},
			[]string{"The " + href + "official Acme status page</a> reports a problem. Our own checks are answered normally.", "", "from the official status page"}},
		{[]string{"", "We couldn’t read Acme’s status page. Try later.", "its page gives no status"},
			[]string{"", "We couldn’t read " + href + "Acme’s status page</a>. Try later.", "its page gives no status"}},
		{[]string{"", "", "AI <service>", "from the official status page"},
			[]string{"", "", "AI &lt;service&gt;", "from the " + href + "official status page</a>"}},
		{[]string{"", "", "measured with real calls"},
			[]string{"", "", "measured with real calls <i>· </i>" + href + "official status page</a>"}},
	} {
		for i, got := range sourced(v, c.lines) {
			if string(got) != c.want[i] {
				t.Errorf("line %d of %q:\n got %s\nwant %s", i, c.lines, got, c.want[i])
			}
		}
	}

	v.Def.Official = nil
	if got := sourced(v, []string{"measured with real calls"}); got[0] != "measured with real calls" {
		t.Errorf("a service with no status page got %s", got[0])
	}
}

// A page that gave no status is said to have given none: its link must not
// stand among the sources of the answer.
func TestAPageThatWasNotReadIsNoSource(t *testing.T) {
	t.Parallel()

	v := &engine.Service{Def: &catalog.Service{Name: "Acme", Slug: "acme", Official: &catalog.OfficialSpec{URL: "https://status.acme.test"}}, HasO: true, HasM: true, Official: status.NoData, Measured: status.Operational}

	lines := sourced(v, []string{pageSentence(v), "", "measured with real calls"})
	if want := `We couldn’t read <a href="https://status.acme.test" rel="noopener nofollow">Acme’s status page</a>.`; string(lines[0]) != want {
		t.Errorf("got %s\nwant %s", lines[0], want)
	}

	if string(lines[2]) != "measured with real calls" {
		t.Errorf("the sources name the page that was not read: %s", lines[2])
	}
}
