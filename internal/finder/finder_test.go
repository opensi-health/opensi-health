package finder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/official"
)

// The documents below have the shape of each host's real one, cut down, with
// made-up companies. They are not copies of anybody's page.

const (
	statuspageDoc = `{"page":{"id":"k1","name":"%s","url":"https://status.%s","time_zone":"Etc/UTC"},"components":[{"name":"API","status":"operational"}],"incidents":[],"scheduled_maintenances":[],"status":{"indicator":"%s","description":"x"}}`
	incidentDoc   = `{"page":{"id":"01J","name":"%s","url":"https://status.%s/"},"components":[{"name":"API","status":"operational"}],"status":{"indicator":"none","description":"All Systems Operational"}}`
	instatusDoc   = `{"page":{"name":"%s","url":"https://status.%s","status":"UP"}}`
	betterDoc     = `{"data":{"attributes":{"company_name":"%s","company_url":"https://%s","aggregate_state":"operational"}},"included":[]}`
	feedDoc       = `<?xml version="1.0"?><rss version="2.0"><channel><title>%s Status - Incident History</title><item><title>API errors</title><description>&lt;strong&gt;Resolved&lt;/strong&gt; - This incident has been resolved.</description><pubDate>%s</pubDate><link>https://status.example/1</link></item></channel></rss>`

	aiHome = `<html><head><title>%s: AI voice agents</title><meta name="description" content="Build voice agents with one API. Text to speech and LLMs included."></head><body>%s</body></html>`
)

var now = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// web answers by "host/path". A value that opens with "->" redirects. What
// is not there is a 404; a host that is nowhere does not resolve.
type web map[string]string

func (w web) RoundTrip(r *http.Request) (*http.Response, error) {
	known := false
	for k := range w {
		known = known || strings.HasPrefix(k, r.URL.Host+"/")
	}

	if !known {
		return nil, errors.New("no such host")
	}

	resp := &http.Response{StatusCode: 200, Header: http.Header{}, Request: r}
	body, ok := w[r.URL.Host+"/"+strings.TrimPrefix(r.URL.Path, "/")]

	switch {
	case !ok:
		resp.StatusCode = 404
	case strings.HasPrefix(body, "->"):
		resp.StatusCode = 302
		resp.Header.Set("Location", body[2:])

		body = ""
	}

	resp.Body = io.NopCloser(strings.NewReader(body))

	return resp, nil
}

func look(w web, n Name, opt ...func(*Finder)) Result {
	c := probe.NewClient(w)
	clock := func() time.Time { return now }
	f := &Finder{Client: c, Reader: official.New(probe.Deps{Client: c, Getenv: os.Getenv, Now: clock}), Now: clock}

	for _, o := range opt {
		o(f)
	}

	return f.Look(context.Background(), n)
}

func acme() Name { return Name{Name: "Acme AI", Domain: "acme.ai"} }

func finderClock() time.Time { return now }

func day(d int) string { return now.AddDate(0, 0, d).Format(time.RFC1123Z) }

func TestEveryFormatIsFoundAndRead(t *testing.T) {
	for name, c := range map[string]struct{ path, body, format string }{
		"statuspage":  {"/api/v2/summary.json", fmt.Sprintf(statuspageDoc, "Acme", "acme.ai", "none"), "statuspage"},
		"incident.io": {"/api/v2/summary.json", fmt.Sprintf(incidentDoc, "Acme AI", "acme.ai"), "incidentio"},
		"instatus":    {"/summary.json", fmt.Sprintf(instatusDoc, "Acme", "acme.ai"), "instatus"},
		"betterstack": {"/index.json", fmt.Sprintf(betterDoc, "Acme", "acme.ai"), "betterstack"},
		"feed":        {"/history.rss", fmt.Sprintf(feedDoc, "Acme", day(-9)), "rss"},
	} {
		r := look(web{
			"acme.ai/": fmt.Sprintf(aiHome, "Acme", ""), "status.acme.ai/": "<title>Status</title>",
			"status.acme.ai" + c.path: c.body,
		}, acme())

		if !r.OK() || r.Format != c.format || r.URL != "https://status.acme.ai"+c.path || r.State != probe.OfficialOperational {
			t.Errorf("%s: %+v", name, r)
		}

		if r.Test != "A" || r.Category != catalog.CatMedia || r.Slug != "acme-ai" {
			t.Errorf("%s: test %q, category %q, slug %q", name, r.Test, r.Category, r.Slug)
		}

		if _, err := catalog.Parse(map[string][]byte{"x": []byte(YAML(r))}, map[string]bool{"official": true}); err != nil {
			t.Errorf("%s: the catalog refuses the entry: %v\n%s", name, err, YAML(r))
		}
	}
}

// A page elsewhere is the company's only when its own site leads there.
func TestAPageElsewhereNeedsTheCompanysOwnLink(t *testing.T) {
	page := web{"acme.ai/": fmt.Sprintf(aiHome, "Acme", ""), "acmestatus.com/": "x",
		"acmestatus.com/api/v2/summary.json": fmt.Sprintf(statuspageDoc, "Acme", "acme.ai", "none")}

	if r := look(page, acme()); r.Missing == "" {
		t.Errorf("a page nobody links to was taken: %+v", r)
	}

	page["acme.ai/"] = fmt.Sprintf(aiHome, "Acme", `<a class="f" href="https://acmestatus.com/"><span>Status</span></a>`)
	if r := look(page, acme()); !r.OK() || r.Page != "https://acmestatus.com" {
		t.Errorf("the page its home page links to was not taken: %+v", r)
	}

	delete(page, "acme.ai/")

	page["status.acme.ai/"] = "->https://acmestatus.com/"
	if r := look(page, Name{Name: "Acme AI", Domain: "acme.ai", Category: "app", Test: "A"}); !r.OK() || r.Page != "https://acmestatus.com" {
		t.Errorf("the page its status address leads to was not taken: %+v", r)
	}
}

func TestWhatIsNotSettledGoesToAPerson(t *testing.T) {
	home := fmt.Sprintf(aiHome, "Acme", "")

	for name, c := range map[string]struct {
		w    web
		want string
	}{
		"the page names another company": {web{"acme.ai/": home, "status.acme.ai/": "x", "status.acme.ai/api/v2/summary.json": fmt.Sprintf(statuspageDoc, "Bigcorp Forge", "bigcorp.com", "none")}, "calls itself"},
		"one mention of AI":              {web{"acme.ai/": "<title>Acme: invoices with AI</title>", "status.acme.ai/": "x", "status.acme.ai/summary.json": fmt.Sprintf(instatusDoc, "Acme", "acme.ai")}, "not clear that it is AI"},
		"its own site is shut":           {web{"status.acme.ai/": "x", "status.acme.ai/summary.json": fmt.Sprintf(instatusDoc, "Acme", "acme.ai")}, "did not open"},
		"a feed nobody writes any more":  {web{"acme.ai/": home, "status.acme.ai/": "x", "status.acme.ai/history.rss": fmt.Sprintf(feedDoc, "Acme", day(-400))}, "over a year old"},
		"a feed with only a plan":        {web{"acme.ai/": home, "status.acme.ai/": "x", "status.acme.ai/history.rss": fmt.Sprintf(feedDoc, "Acme", day(20))}, "no dated entry"},
		"a feed with nothing in it":      {web{"acme.ai/": home, "status.acme.ai/": "x", "status.acme.ai/history.rss": `<rss><channel><title>Acme Status</title></channel></rss>`}, "no dated entry"},
	} {
		if r := look(c.w, acme()); r.OK() || !strings.Contains(r.Review, c.want) {
			t.Errorf("%s: review %q, missing %q; want %q", name, r.Review, r.Missing, c.want)
		}
	}
}

func TestNoDataIsSaidAndNeverFilledIn(t *testing.T) {
	home := fmt.Sprintf(aiHome, "Acme", "")

	for name, w := range map[string]web{
		"no status host":        {"acme.ai/": home},
		"a page of words only":  {"acme.ai/": home, "status.acme.ai/": "All good"},
		"a page for every path": {"acme.ai/": home, "status.acme.ai/": "x", "status.acme.ai/api/v2/summary.json": "<html>ok</html>", "status.acme.ai/summary.json": "<html>ok</html>", "status.acme.ai/index.json": "{}", "status.acme.ai/history.rss": "<html></html>"},
		"a sign-in elsewhere":   {"acme.ai/": home, "status.acme.ai/": "x", "status.acme.ai/summary.json": "->https://login.example.com/", "login.example.com/": fmt.Sprintf(instatusDoc, "Acme", "acme.ai")},
	} {
		if r := look(w, acme()); r.Missing == "" || r.URL != "" || r.State != "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestRobotsIsKeptUnlessTheOwnerDecides(t *testing.T) {
	w := web{"acme.ai/": fmt.Sprintf(aiHome, "Acme", ""), "status.acme.ai/": "x",
		"status.acme.ai/robots.txt":          "User-agent: *\nDisallow: /api/\n",
		"status.acme.ai/api/v2/summary.json": fmt.Sprintf(statuspageDoc, "Acme", "acme.ai", "none"),
		"status.acme.ai/history.rss":         fmt.Sprintf(feedDoc, "Acme", day(-2))}

	if r := look(w, acme()); r.Format != "rss" {
		t.Errorf("robots.txt says no to /api/ and it was read: %+v", r)
	}

	if r := look(w, acme(), func(f *Finder) { f.StatusAPI = true }); r.Format != "statuspage" {
		t.Errorf("the owner allowed the status API and it was not read: %+v", r)
	}
}

func TestRobotsRules(t *testing.T) {
	const r = "User-agent: Googlebot\nDisallow: /\n\nUser-agent: a\nUser-agent: *\nDisallow: /api/ # no\nAllow: /api/v2/open\nDisallow: /*.json$\n"

	for path, want := range map[string]bool{"/": true, "/api/v2/summary.json": false, "/api/v2/open": true, "/x.json": false, "/x.json?a": true, "/history.rss": true} {
		if got := RobotsAllow(r, path); got != want {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}

func TestPrivateAddressesAreNeverOpened(t *testing.T) {
	for _, d := range []string{"localhost", "10.0.0.1", "db.internal", "a.local", "x.com:8080", "[::1]", "user@x.com", ""} {
		if r := look(web{d + "/": "x"}, Name{Name: "Acme", Domain: d}); r.Missing == "" || r.URL != "" {
			t.Errorf("%q was looked up: %+v", d, r)
		}
	}
}

func TestTwoRunsTwelveHoursApart(t *testing.T) {
	good := Result{Slug: "acme", URL: "https://status.acme.ai/x", State: probe.OfficialOperational}
	bad := good
	bad.State = probe.OfficialDegraded
	moved := good
	moved.URL = "https://status.acme.ai/y"
	gone := Result{Slug: "acme", Missing: "no status page that we can read"}

	at := func(h int) time.Time { return now.Add(time.Duration(h) * time.Hour) }

	for name, c := range map[string]struct {
		runs       []Result
		hours      []int
		ok, person bool
	}{
		"once":                  {[]Result{good}, []int{0}, false, false},
		"twice in an hour":      {[]Result{good, good}, []int{0, 1}, false, false},
		"twice, a day apart":    {[]Result{good, good}, []int{0, 24}, true, false},
		"the address moved":     {[]Result{good, moved}, []int{0, 24}, false, false},
		"gone on the last look": {[]Result{good, good, gone}, []int{0, 24, 48}, false, true},
		"never all right":       {[]Result{bad, bad, bad}, []int{0, 24, 48}, false, true},
		"all right once":        {[]Result{good, bad}, []int{0, 24}, true, false},
	} {
		st, _ := ParseState(nil)
		for i, r := range c.runs {
			st.Note(r, at(c.hours[i]))
		}

		// What is kept has to survive being written down.
		st, err := ParseState(st.Bytes())
		if err != nil {
			t.Fatal(err)
		}

		if ok, why, person := st.Ready("acme"); ok != c.ok || person != c.person {
			t.Errorf("%s: ready %v, person %v (%s)", name, ok, person, why)
		}
	}
}

func TestASourceThatFailsThreeRunsIsReported(t *testing.T) {
	st, _ := ParseState(nil)
	up := probe.Result{Class: probe.OK, Official: &probe.OfficialState{State: probe.OfficialMajor}}
	down := probe.Result{Class: probe.Network}

	for i, r := range []probe.Result{up, down, down} {
		st.NoteWatched("acme", r, now.AddDate(0, 0, 7*i))
		st.NoteWatched("fine", up, now.AddDate(0, 0, 7*i))
	}

	if d := st.Dead(); len(d) != 0 {
		t.Errorf("two failures are enough: %v", d)
	}

	st.NoteWatched("acme", down, now.AddDate(0, 0, 21))

	if d := st.Dead(); len(d) != 1 || d[0] != "acme" {
		t.Errorf("dead = %v, want acme: a page that says there is an outage is not dead", d)
	}
}

func TestTheReportKeepsDoubtOutOfTheCatalog(t *testing.T) {
	files := map[string][]byte{"c.yaml": []byte(`- {slug: old, name: Old, category: app, aliases: [older], official: {format: rss, url: "https://status.old.ai/history.rss"}}`)}
	kinds := map[string]bool{"official": true}

	c, err := catalog.Parse(files, kinds)
	if err != nil {
		t.Fatal(err)
	}

	mk := func(name, host string) Result {
		return Result{Name: Name{Name: name}, Slug: Slug(name), Category: "app", Test: "A", Format: "rss", URL: "https://" + host + "/history.rss", Page: "https://" + host, State: "operational"}
	}

	evil := mk("Evil \"x\"\n- slug: y", "status.evil.ai")
	in := []Result{mk("New", "status.new.ai"), mk("Older", "status.older.ai"), mk("Copy", "status.old.ai"), mk("Twin One", "status.twin.ai"), mk("Twin Two", "status.twin.ai"), evil,
		{Name: Name{Name: "None"}, Slug: "none", Missing: "no status page that we can read"}}

	st, _ := ParseState(nil)
	Sort(c, st, in, now)

	rep := Sort(c, st, in, now.Add(24*time.Hour))
	rep.Check(files, kinds)

	var ready []string
	for _, r := range rep.Ready {
		ready = append(ready, r.Slug)
	}

	if got := strings.Join(ready, " "); got != "new evil-x-slug-y" {
		t.Errorf("ready = %q", got)
	}

	if len(rep.Person) != 3 || len(rep.Missing) != 1 || rep.Looked != 6 {
		t.Errorf("person %d, missing %d, looked %d", len(rep.Person), len(rep.Missing), rep.Looked)
	}

	// A name is data: it cannot add a line of its own to the file.
	files["found.yaml"] = rep.Files()["found.yaml"]
	if got, err := catalog.Parse(files, kinds); err != nil || len(got.Services) != 3 || got.Service("y") != nil {
		t.Errorf("the found file: %v", err)
	}
}
