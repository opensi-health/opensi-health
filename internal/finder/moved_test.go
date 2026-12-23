package finder

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// asked keeps the requests a look made.
type asked struct {
	web  web
	urls []string
	sent []http.Header
}

func (a *asked) RoundTrip(r *http.Request) (*http.Response, error) {
	a.urls = append(a.urls, r.URL.String())
	a.sent = append(a.sent, r.Header.Clone())

	return a.web.RoundTrip(r)
}

func finderOn(rt http.RoundTripper) *Finder { return &Finder{Client: probe.NewClient(rt)} }

func TestAHomePageThatMovedIsReadWhereItIs(t *testing.T) {
	a := &asked{web: web{
		"acme.ai/":           "->https://www.acme.ai/en/",
		"www.acme.ai/en/":    fmt.Sprintf(aiHome, "Acme", `<a href="//acmestatus.com/">Status</a><a href="/status">Status</a>`),
		"acmestatus.com/":    "x",
		"www.acme.ai/status": "x",
	}}
	f := finderOn(a)

	page, at, err := f.home(context.Background(), "acme.ai")
	if err != nil || at != "https://www.acme.ai/en/" || !strings.Contains(page, "voice agents") {
		t.Fatalf("at %q, %v", at, err)
	}

	if got := f.candidates(context.Background(), "acme.ai", page, at); len(got) != 1 || got[0].base != "https://acmestatus.com" {
		t.Errorf("candidates: %+v", got)
	}

	for i, h := range a.sent {
		for k := range h {
			if k != "User-Agent" && k != "Referer" {
				t.Errorf("%s carried %s", a.urls[i], k)
			}
		}

		if h.Get("User-Agent") != UserAgent {
			t.Errorf("%s said %q", a.urls[i], h.Get("User-Agent"))
		}
	}
}

// The rules that count are those of the host that serves the page.
func TestRobotsIsReadWhereThePageIsServed(t *testing.T) {
	a := &asked{web: web{
		"acme.ai/":               "->https://www.acme.ai/",
		"www.acme.ai/":           "home",
		"www.acme.ai/robots.txt": "User-agent: *\nDisallow: /\n",
	}}
	f := finderOn(a)

	if _, _, err := f.home(context.Background(), "acme.ai"); err == nil {
		t.Error("a page its host keeps programs out of was read")
	}

	if slices.Contains(a.urls, "https://www.acme.ai/") {
		t.Errorf("it was asked for: %v", a.urls)
	}

	// Where it ends is known all the same.
	if to := f.lands(context.Background(), "https://acme.ai/"); to != "https://www.acme.ai/" {
		t.Errorf("lands = %q", to)
	}
}

func TestARobotsFileThatMovedIsFollowed(t *testing.T) {
	f := finderOn(web{
		"status.acme.ai/robots.txt": "->https://rules.acme.ai/robots.txt",
		"rules.acme.ai/robots.txt":  "User-agent: *\nDisallow: /api/\n",
	})

	if f.allowed(context.Background(), "https://status.acme.ai", "/api/v2/summary.json") || !f.allowed(context.Background(), "https://status.acme.ai", "/history.rss") {
		t.Error("the rules at the moved address were not read")
	}
}

func TestWhereAMoveIsNotFollowed(t *testing.T) {
	chain := func(n int) web {
		w := web{}
		for i := range n {
			w[fmt.Sprintf("h%d.acme.ai/", i)] = fmt.Sprintf("->https://h%d.acme.ai/", i+1)
		}

		w[fmt.Sprintf("h%d.acme.ai/", n)] = "here"

		return w
	}

	if got := finderOn(chain(maxHops)).lands(context.Background(), "https://h0.acme.ai/"); got != fmt.Sprintf("https://h%d.acme.ai/", maxHops) {
		t.Errorf("%d moves: %q", maxHops, got)
	}

	if got := finderOn(chain(maxHops+1)).lands(context.Background(), "https://h0.acme.ai/"); got != "" {
		t.Errorf("%d moves were followed to %q", maxHops+1, got)
	}

	for _, to := range []string{"http://www.acme.ai/", "https://10.0.0.1/", "https://db.internal/", "https://localhost/", "https://www.acme.ai:8443/"} {
		a := &asked{web: web{"status.acme.ai/": "->" + to, "www.acme.ai/": "x", "10.0.0.1/": "x", "db.internal/": "x", "localhost/": "x", "www.acme.ai:8443/": "x"}}

		if got := finderOn(a).lands(context.Background(), "https://status.acme.ai/"); got != "" {
			t.Errorf("%s was followed to %q", to, got)
		}

		for _, u := range a.urls {
			if !strings.HasPrefix(u, "https://status.acme.ai/") {
				t.Errorf("%s: asked %s", to, u)
			}
		}
	}
}

// A plan for later says nothing about whether a feed is in use.
func TestAFeedIsAsOldAsItsNewestEntryThatHasBegun(t *testing.T) {
	feed := func(days ...int) []byte {
		items := ""
		for _, d := range days {
			items += "<item><title>x</title><pubDate>" + day(d) + "</pubDate></item>"
		}

		return []byte("<rss><channel><title>Acme Status</title>" + items + "</channel></rss>")
	}

	f := &Finder{Now: finderClock}

	for name, c := range map[string]struct {
		days []int
		want string
	}{
		"a plan and a recent entry": {[]int{20, -9}, ""},
		"a plan and an old entry":   {[]int{20, -400}, "over a year old"},
		"a plan alone":              {[]int{20}, "no dated entry"},
	} {
		got := f.doubt(acme(), "rss", "Acme Status", "", probe.OfficialOperational, feed(c.days...))
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A merged entry is not found again, so it has to stay in the file.
func TestTheFoundFileKeepsWhatItHad(t *testing.T) {
	kinds := map[string]bool{"official": true}
	mk := func(name string) Result {
		return Result{Name: Name{Name: name}, Slug: Slug(name), Category: "app", Format: "rss", URL: "https://status." + Slug(name) + ".ai/history.rss", Page: "https://status." + Slug(name) + ".ai"}
	}
	other := []byte(`- {slug: old, name: Old, category: app, official: {format: rss, url: "https://status.old.ai/history.rss"}}`)

	// A file with only a comment loads with the rest of the catalog.
	onlyComment := (&Report{}).Catalog(nil)
	if _, err := catalog.Parse(map[string][]byte{"c.yaml": other, FoundFile: onlyComment}, kinds); err != nil {
		t.Fatalf("a file of comment only: %v\n%s", err, onlyComment)
	}

	kept := (&Report{Ready: []Result{mk("First")}}).Catalog(onlyComment)
	kept = (&Report{Ready: []Result{mk("Second")}}).Catalog(kept)
	kept = (&Report{}).Catalog(kept)

	c, err := catalog.Parse(map[string][]byte{FoundFile: kept}, kinds)
	if err != nil || len(c.Services) != 2 || c.Service("first") == nil || c.Service("second") == nil {
		t.Fatalf("%v\n%s", err, kept)
	}

	if n := strings.Count(string(kept), "# Found by"); n != 1 {
		t.Errorf("%d headings:\n%s", n, kept)
	}
}
