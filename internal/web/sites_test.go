package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/netguard/guardtest"
	"github.com/opensi-health/opensi-health/internal/sites"
	"github.com/opensi-health/opensi-health/internal/sites/sitestest"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// added is the site with apps people add, in an internet of its own and with
// a clock that only moves when a test moves it.
type added struct {
	*Web
	t      *testing.T
	net    *guardtest.Net
	repo   *sitestest.Repo
	routes routeList

	mu   sync.Mutex
	at   time.Time
	txt  map[string]string // the DNS records of owners
	head map[string]string // what an owner put in the head of a page
	file map[string]string // and in the file at the fixed address
}

func addingSite(t *testing.T) *added {
	t.Helper()

	w, at := site(t)
	r := &added{Web: w, t: t, net: guardtest.New(t), repo: sitestest.New(), at: at, txt: map[string]string{}, head: map[string]string{}, file: map[string]string{}}

	r.net.Site("family.cloudflare-dns.com", func(rw http.ResponseWriter, q *http.Request) {
		data := "93.184.216.34"

		switch q.URL.Query().Get("name") {
		case "harmbot.ai":
			data = "0.0.0.0"
		case "silentbot.ai":
			rw.WriteHeader(http.StatusBadGateway)

			return
		}

		_ = json.NewEncoder(rw).Encode(map[string]any{"Status": 0, "Answer": []map[string]any{{"data": data}}})
	})

	w.Now = r.now
	w.SitesPublic, w.ContactEmail, w.MakerName, w.SessionCookie = true, "hello@opensi.health", "The maker", "opensi_session"
	w.Caps = testCaps
	w.PostHogKey, w.AhrefsKey, w.GoogleTagID = "phc_test", "ahrefs-test", "G-TEST123"
	w.Sites = sites.New(sites.Options{
		Repo: r.repo, Catalog: func() *catalog.Catalog { return w.Config.Get().Catalog }, Asker: r.net.Client("opensi.health"),
		Own: []string{"opensi.health"}, Secret: "a secret of this test", Now: r.now,
		TXT: func(_ context.Context, name string) ([]string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()

			return []string{r.txt[name]}, nil
		},
	})

	r.load()

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() { w.Sites.Run(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done })

	w.registerSites(&r.routes)

	return r
}

func (r *added) load() {
	r.t.Helper()

	if err := r.Sites.Load(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *added) now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.at
}

func (r *added) pass(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.at = r.at.Add(d)
}

// put changes what an owner put somewhere.
func (r *added) put(where map[string]string, name, value string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	where[name] = value
}

// home serves a website with a title at a name.
func (r *added) home(host, title string) {
	r.net.Site(host, func(rw http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()

		switch q.URL.Path {
		case "/":
			fmt.Fprintf(rw, "<title>%s</title>%s</head><h1>hi</h1>", title, r.head[host])
		case "/.well-known/opensi-health.txt":
			if v := r.file[host]; v != "" {
				fmt.Fprintln(rw, v)

				return
			}

			http.NotFound(rw, q)
		default:
			http.NotFound(rw, q)
		}
	})
}

// routeList is the routes a call added.
type routeList []oneRoute

type oneRoute struct {
	name string // "GET /add"
	h    gofr.Handler
}

func (l *routeList) GET(pattern string, h gofr.Handler) {
	*l = append(*l, oneRoute{"GET " + pattern, h})
}
func (l *routeList) POST(pattern string, h gofr.Handler) {
	*l = append(*l, oneRoute{"POST " + pattern, h})
}

func (l routeList) names() []string {
	var out []string
	for _, v := range l {
		out = append(out, v.name)
	}

	return out
}

// find is the handler of an address, and the host in it.
func (l routeList) find(method, path string) (gofr.Handler, map[string]string) {
	at := strings.Split(path, "/")

next:
	for _, v := range l {
		m, pattern, _ := strings.Cut(v.name, " ")
		parts, params := strings.Split(pattern, "/"), map[string]string{}

		if m != method || len(parts) != len(at) {
			continue
		}

		for i, p := range parts {
			if p == "{host}" {
				params["host"] = at[i]
			} else if p != at[i] {
				continue next
			}
		}

		return v.h, params
	}

	return nil, nil
}

// guest is one visitor, with an address and cookies of its own.
type guest struct {
	*added
	ip  string
	jar map[string]*http.Cookie
}

func (r *added) guest(ip string) *guest {
	return &guest{added: r, ip: ip, jar: map[string]*http.Cookie{}}
}

func (b *guest) send(method, address string, form url.Values, header map[string]string) out {
	b.t.Helper()

	path, raw, _ := strings.Cut(address, "?")

	h, params := b.routes.find(method, path)
	if h == nil {
		b.t.Fatalf("no route for %s %s", method, path)
	}

	q := in{method: method, url: path, path: params, query: map[string]string{}, header: map[string]string{}, forms: form, ip: b.ip}

	values, _ := url.ParseQuery(raw)
	for k := range values {
		q.query[k] = values.Get(k)
	}

	var cookies []string

	for name, c := range b.jar {
		if strings.HasPrefix(path, c.Path) {
			cookies = append(cookies, name+"="+c.Value)
		}
	}

	q.header["Cookie"] = strings.Join(cookies, "; ")
	for k, v := range header {
		q.header[k] = v
	}

	got := do(b.t, h, q)
	if to := got.ex.ResponseHeader("Location"); to != "" {
		got.location = to
	}

	for _, c := range got.ex.ResponseCookies() {
		if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.MaxAge <= 0 {
			b.t.Errorf("the cookie %s: %+v", c.Name, c)
		}

		b.jar[c.Name] = c
	}

	return got
}

func (b *guest) get(address string) out {
	b.t.Helper()

	return b.send("GET", address, nil, nil)
}

func (b *guest) post(address string, form url.Values) out {
	b.t.Helper()

	return b.send("POST", address, form, nil)
}

// add sends the form of /add and follows it to the answer.
func (b *guest) add(raw string) out {
	b.t.Helper()

	return b.follow(b.post("/add", url.Values{"address": {raw}, "where": {"public"}}))
}

// follow goes where an answer leads, and waits there while a site is looked at.
func (b *guest) follow(got out) out {
	b.t.Helper()

	at := got.location

	for range 500 {
		if at == "" {
			return got
		}

		got = b.get(at)

		switch {
		case got.location != "":
			at = got.location
		case !strings.Contains(got.body, "<h1>Looking at "):
			got.location = at

			return got
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}

	b.t.Fatalf("%s is still being looked at", at)

	return got
}

var tags = regexp.MustCompile(`(?s)<script.*?</script>|<style.*?</style>|<[^>]*>`)

// seen is what a visitor reads on a page, on one line.
func seen(body string) string {
	if i := strings.Index(body, "<main"); i >= 0 {
		body = body[i:]
	}

	if i := strings.Index(body, "</main>"); i >= 0 {
		body = body[:i]
	}

	body = strings.ReplaceAll(html.UnescapeString(tags.ReplaceAllString(body, " ")), "\u00a0", " ")

	return strings.NewReplacer(" .", ".", " ,", ",").Replace(strings.Join(strings.Fields(body), " "))
}

func (r *added) says(o out, want ...string) {
	r.t.Helper()

	text := seen(o.body)
	for _, w := range want {
		if !strings.Contains(text, w) {
			r.t.Errorf("the page does not say %q; it says: %.900s", w, text)
		}
	}

	if l := leaks(o.body); l != "" {
		r.t.Errorf("the page shows %q", l)
	}

	// The names of websites and services are theirs.
	for _, s := range wording.Slips(text, append(thirdParty(r.Web), "Acme AI")...) {
		r.t.Errorf("the wording rule: %q", s)
	}

	r.quietPage(o)
}

func (r *added) lacks(o out, never ...string) {
	r.t.Helper()

	text := seen(o.body)
	for _, w := range never {
		if strings.Contains(text, w) {
			r.t.Errorf("the page says %q", w)
		}
	}
}

// quietPage holds what every page that names an added website keeps to.
func (r *added) quietPage(o out) {
	r.t.Helper()

	for _, never := range []string{"phc_test", "ahrefs", "googletagmanager", "G-TEST123"} {
		if strings.Contains(o.body, never) {
			r.t.Errorf("S11: an analytics script is on the page (%s)", never)
		}
	}

	if !unlisted(o) {
		r.t.Error("search engines may list the page")
	}

	if got := o.ex.ResponseHeader("Referrer-Policy"); got != "origin" {
		r.t.Errorf("Referrer-Policy %q", got)
	}

	if got := o.ex.ResponseHeader("Cache-Control"); !strings.Contains(got, "no-store") {
		r.t.Errorf("Cache-Control %q", got)
	}
}

func unlisted(o out) bool { return strings.Contains(o.body, `name="robots" content="noindex`) }

func (r *added) has(host string) bool {
	_, ok := r.Sites.Find(host)

	return ok
}

func action(name string) url.Values { return url.Values{"action": {name}} }

var siteOwnerLine = regexp.MustCompile(`opensi-verify=[0-9a-f]{64}`)

// prove takes a browser through the owner's page with the line in the head.
func (b *guest) prove(host string) out {
	b.t.Helper()

	line := siteOwnerLine.FindString(b.get("/site/" + host + "/owner").body)
	if line == "" {
		b.t.Fatal("the owner's page has no value")
	}

	b.put(b.head, host, `<meta name="opensi-verify" content="`+line+`">`)

	return b.follow(b.post("/site/"+host+"/owner", action("prove")))
}

// One question, and only where both answers can be given.
func TestTheFormOfAdd(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	b := r.guest("203.0.113.1")

	form := b.get("/add")
	r.says(form, "Add your app", "Yours, or one you use. We check whether it answers and give it a page of its own, with a badge. Free.",
		"The app’s address", "Add it", "Public pages are for AI apps and what they run on. We keep the name of the site, not who sent it.")
	r.lacks(form, "Who can see its page?", "Only me")

	if !strings.Contains(form.body, `<input type="hidden" name="where" value="public">`) || strings.Contains(form.body, `value="private"`) {
		t.Error("private services are offered while they are off")
	}

	r.SitesPrivate = true
	form = b.get("/add")
	r.says(form, "Who can see its page?", "Everyone A public page and a badge. No account needed.",
		"Only me Any website or API. We tell you when it stops answering. You sign in for that.")

	if strings.Count(form.body, `type="radio"`) != 2 || !strings.Contains(form.body, `name="where" value="public" checked`) {
		t.Error("the form does not ask one question with two answers, Everyone picked")
	}

	r.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Email: "a@example.com"} }
	r.lacks(b.send("GET", "/add", nil, map[string]string{"Cookie": r.SessionCookie + "=x"}), "You sign in for that.")

	// A name carried by the cookie is filled in, and only a name.
	if got := b.send("GET", "/add", nil, map[string]string{"Cookie": sites.DraftCookie + "=acmebot.ai"}); !strings.Contains(got.body, `value="acmebot.ai"`) {
		t.Error("the name is not filled in")
	}

	if got := b.send("GET", "/add", nil, map[string]string{"Cookie": sites.DraftCookie + `="><script>`}); strings.Contains(got.body, `"><script>`) {
		t.Error("the cookie is printed as it came")
	}
}

// "Only me" sends the same form on to the page that watches privately, and
// nothing public comes of it.
func TestOnlyMeLeadsToThePrivateServices(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.SitesPrivate = true
	r.home("acmebot.ai", "Acme AI")

	b := r.guest("203.0.113.1")

	got := b.post("/add", url.Values{"address": {"https://AcmeBot.ai/inner?x=1"}, "where": {"private"}})
	if to := got.ex.ResponseHeader("Location"); got.ex.Status() != http.StatusTemporaryRedirect || to != "/watch" {
		t.Errorf("led to %q (%d)", to, got.ex.Status())
	}

	if b.jar[addedCookie] != nil || r.Sites.Look("acmebot.ai").Outcome != sites.NoResult || len(r.net.Asked()) != 0 {
		t.Error("something public came of it")
	}

	// An older copy of the form, from before private services went off.
	r.SitesPrivate = false

	if got = b.post("/add", url.Values{"address": {"acmebot.ai"}, "where": {"private"}}); got.location != "/add" {
		t.Errorf("led to %q (%d)", got.location, got.code)
	}

	if r.Sites.Look("acmebot.ai").Outcome != sites.NoResult {
		t.Error("a site sent for one person alone was added in public")
	}
}

func TestCheckingThenReady(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	open := make(chan struct{})

	r.net.Site("acmebot.ai", func(rw http.ResponseWriter, _ *http.Request) {
		<-open
		fmt.Fprint(rw, "<title>Acme AI</title>")
	})

	b, c := r.guest("203.0.113.1"), r.guest("203.0.113.2")

	got := b.post("/add", url.Values{"address": {"https://AcmeBot.ai/pricing?x=1"}, "where": {"public"}})
	if got.location != "/add/acmebot.ai" {
		t.Fatalf("led to %q (%d)", got.location, got.code)
	}

	if k := b.jar[addedCookie]; k == nil || k.MaxAge != 30*24*3600 || k.Path != "/" || strings.Contains(k.Value, b.ip) {
		t.Errorf("the cookie: %+v", k)
	}

	wait := b.get(got.location)
	r.says(wait, "Looking at acmebot.ai", "This usually takes under a minute. Its page opens here by itself.")

	if wait.code != 200 || wait.ex.ResponseHeader("Refresh") != "2" {
		t.Errorf("code %d, Refresh %q", wait.code, wait.ex.ResponseHeader("Refresh"))
	}

	close(open)

	page := b.follow(got)
	if page.location != "/site/acmebot.ai?said=new" {
		t.Errorf("led to %q", page.location)
	}

	r.says(page, "The page is ready. You find it again under “Add your app” in this browser.", "You added this page", "Is the app yours?")

	// For anyone else it is a page that is there already.
	if got = c.get("/add/acmebot.ai"); got.location != "/site/acmebot.ai" {
		t.Errorf("led to %q", got.location)
	}

	if page = c.add("www.acmebot.ai"); page.location != "/site/acmebot.ai?said=already" {
		t.Errorf("led to %q", page.location)
	}

	r.says(page, "This app has a page already.", "Is it yours?")
	r.lacks(page, "You added this page", "Take the page down")
}

// Every answer about a site, in the words agreed for it.
func TestTheAnswersAboutASite(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("harmbot.ai", "AI")
	r.home("badcertbot.ai", "AI")
	r.net.BadCert("badcertbot.ai")
	r.net.Site("brokenbot.ai", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(502) })
	r.net.Site("closedbot.ai", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(403) })

	b := r.guest("203.0.113.1")

	for host, want := range map[string][]string{
		"nobody-here.ai":   {"We couldn’t reach nobody-here.ai", "We found no public website at this name.", "Nothing was saved. Check the spelling, or wait 10 minutes if it is right.", "Change the address"},
		"badcertbot.ai":    {"We couldn’t verify its security certificate."},
		"brokenbot.ai":     {"It answered with an error (502)."},
		"closedbot.ai":     {"closedbot.ai turns automated checks away", "It refused our checker (403), so we can’t tell whether it works for people. It has no page here.", "How to let our checker in"},
		"docs.pinecone.io": {"We already track docs.pinecone.io", "It is part of Pinecone", "Open its page"},
		"harmbot.ai":       {"We don’t give this site a page", "A safety filter lists it as harmful or adult. If that is wrong, write to hello@opensi.health."},
	} {
		got := b.add(host)
		r.says(got, append(want, "Add another app")...)

		if got.code != 200 || got.location != "/add/"+host || r.has(host) {
			t.Errorf("%s: %d at %q, has a page %v", host, got.code, got.location, r.has(host))
		}
	}

	refused := b.add(`127.0.0.1"><b>x`)
	r.says(refused, "Add your app", "We can’t use that address. Type the name of a public website, such as myapp.com.")

	// What was typed stays in its field, to put right, and is text there.
	if refused.code != http.StatusBadRequest || !strings.Contains(refused.body, `value="127.0.0.1&#34;&gt;&lt;b&gt;x"`) || strings.Contains(refused.body, "<b>x") {
		t.Errorf("code %d; the field does not hold what was typed", refused.code)
	}

	// One that could not be reached can be changed.
	if got := b.get("/add?site=nobody-here.ai"); !strings.Contains(got.body, `value="nobody-here.ai"`) {
		t.Error("the form does not hold the address to change")
	}

	if got := b.get("/add/127.0.0.1"); got.code != 404 || strings.Contains(got.body, "127.0.0.1") {
		t.Errorf("an address that is no website answers %d, or is on the page", got.code)
	}

	// One nobody sent in is not there yet: the form has its name.
	if got := b.get("/add/otherbot.ai"); got.code != 200 || !strings.Contains(got.body, `value="otherbot.ai"`) {
		t.Errorf("a name nobody sent in answers %d", got.code)
	}
}

// What a held app can still do: its owner shows that it is theirs, somebody
// asks a person to look, or it is watched privately.
func TestAHeldAppHasThreeWaysOn(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.SitesPrivate = true
	r.home("tulipshop.com", "Tulips")
	r.home("silentbot.ai", "AI")

	b := r.guest("203.0.113.1")
	got := b.add("tulipshop.com")
	r.says(got, "Is it an AI app?", "The title and description of tulipshop.com don’t say that it is one.",
		"It’s mine Add one line to your site and pick what it runs on. Its page goes live at once. Show me the line",
		"It’s someone else’s We can read all of its home page. That takes a minute. Read the whole page",
		"Only for you Watch it privately instead. Nobody else sees it. Watch it privately")

	for _, way := range []string{`href="/site/tulipshop.com/owner"`, `action="/add/tulipshop.com/again"`, `action="/watch" class="stack sm">`, `name="address" value="tulipshop.com"`} {
		if !strings.Contains(got.body, way) {
			t.Errorf("the page has no %s", way)
		}
	}

	r.SitesPrivate = false
	r.lacks(b.get("/add/tulipshop.com"), "Only for you")
	r.SitesPrivate = true

	if got = b.post("/add/tulipshop.com/again", url.Values{"said": {"<b>x"}}); got.code != http.StatusBadRequest || strings.Contains(got.body, "<b>x") {
		t.Errorf("code %d, or what was sent is on the page", got.code)
	}

	if got = b.post("/add/tulipshop.com/again", url.Values{"said": {"is"}}); got.location != "/add/tulipshop.com" {
		t.Errorf("led to %q (%d)", got.location, got.code)
	}

	for range 500 {
		if r.Sites.Look("tulipshop.com").Outcome != sites.Checking {
			break
		}

		time.Sleep(10 * time.Millisecond)
	}

	got = b.get("/add/tulipshop.com")
	r.says(got, "We found no AI app at tulipshop.com We read all of its home page, and it doesn’t say so. Its owner can still add it.", "It’s mine", "Watch it privately")
	r.lacks(got, "It’s someone else’s", "Read the whole page")

	if r.has("tulipshop.com") {
		t.Error("it has a page")
	}

	got = b.add("chatgtp.com")
	r.says(got, "We need the owner of chatgtp.com", "The name is close to one people know, or is written in another script. If its owner shows us by ",
		"If nobody does, it gets none.", "It’s mine", "Watch it privately")

	if !strings.Contains(got.body, `href="/site/chatgtp.com/owner"`) {
		t.Error("nothing leads to the proof")
	}

	r.says(b.add("silentbot.ai"), "silentbot.ai waits for our safety filter", "It hasn’t answered yet. We ask again by ourselves, until ")

	// Whoever sent it in finds it again, and nobody else does.
	r.says(b.get("/add"), "chatgtp.com has no page yet. We wait for its owner until ")
	r.lacks(r.guest("203.0.113.9").get("/add"), "chatgtp.com")
}

func TestTheLimitOfADay(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	b := r.guest("203.0.113.1")

	var last out

	for i := range 6 {
		h := fmt.Sprintf("bot%d-shop.ai", i)
		r.home(h, "AI")
		last = b.add(h)
	}

	r.says(last, "That’s the limit for now", "You can add 5 apps a day, or 10 when you sign in.", "Sign in")

	if last.code != http.StatusTooManyRequests || r.has("bot5-shop.ai") {
		t.Errorf("code %d", last.code)
	}

	// Another visitor has places of their own.
	if got := r.guest("203.0.113.2").add("bot5-shop.ai"); got.location != "/site/bot5-shop.ai?said=new" {
		t.Errorf("led to %q (%d)", got.location, got.code)
	}
}

func TestTheOtherLimitsHaveTheirWords(t *testing.T) {
	t.Parallel()

	r := addingSite(t)

	for o, want := range map[sites.Outcome]string{
		sites.LimitHour:    "That’s a lot of tries in an hour. Please wait a little.",
		sites.FullVisitors: "Today’s places for visitors are taken. Sign in to add it now, or try again tomorrow.",
		sites.FullHour:     "Please try again in an hour.",
		sites.FullSite:     "We aren’t adding public pages at the moment.",
		sites.SaidNo:       "We don’t give this name a page A person here looked at it and said no, or nobody could confirm it in time.",
		sites.FullDay:      "Today’s places are taken. Please try again tomorrow.",
		sites.FullAsked:    "We can’t take more websites to look at right now.",
		sites.FullDomain:   "This domain has as many pages as we give one. Sign in to add this one.",
	} {
		r.says(do(t, func(ctx *gofr.Context) (any, error) {
			return r.addPage(ctx, sites.Result{Outcome: o, Host: "acmebot.ai"}, 200)
		}, in{}), want)
	}

	// What leads to the page of a site needs no words.
	for o := sites.NoResult; o <= sites.FullAsked; o++ {
		if leads := o == sites.Started || o == sites.StartedPage || o == sites.Already; (addStates[o] == "") != leads {
			t.Errorf("outcome %d: its state is %q", o, addStates[o])
		}
	}
}

func TestThePageOfAnApp(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("acmebot.ai", "Zebrafish &lt;b&gt;AI&lt;/b&gt;")
	r.guest("203.0.113.1").add("acmebot.ai")

	c := r.guest("203.0.113.2")
	page := c.get("/site/acmebot.ai")
	r.says(page, "acmebot.ai", "Answering", "Its home page answers our check. That doesn’t show that everything in the app works.", "We look every 5 min.",
		"OpenSI Health runs this page, not acmebot.ai.", "Answered 1 of 1 check in the last 24 hours.", "No outage seen since", "Checked from one server in",
		"A problem on the way there can look like a problem with the site.", "OpenSI Health is not affiliated with acmebot.ai.", "Report this page", "Is it yours?")
	r.lacks(page, "What it runs on", "Your page is ready")

	// S12: no link to the site before a review, and nothing it wrote.
	if strings.Contains(page.body, `href="https://acmebot.ai`) || strings.Contains(page.body, "Zebrafish") {
		t.Error("S12: the page links to the site, or shows its title, before a review")
	}

	r.Sites.Keep(context.Background(), "acmebot.ai", "")

	if page = c.get("/site/acmebot.ai"); !strings.Contains(page.body, `<a href="https://acmebot.ai/" rel="nofollow ugc noopener">`) {
		t.Error("S12: after a review the link is missing, or not marked")
	}

	r.quietPage(page)

	for _, other := range []string{"www.acmebot.ai", "ACMEBOT.ai"} {
		if got := c.get("/site/" + other); got.location != "/site/acmebot.ai" || got.ex.Status() != http.StatusMovedPermanently {
			t.Errorf("%s leads to %q (%d)", other, got.location, got.ex.Status())
		}
	}

	if got := c.get("/site/docs.pinecone.io"); got.location != "/status/pinecone" {
		t.Errorf("a service of the catalog leads to %q", got.location)
	}

	for _, host := range []string{"nobody.ai", "127.0.0.1", "%00"} {
		got := c.get("/site/" + host)
		if got.code != 404 || strings.Contains(got.body, host) {
			t.Errorf("%s: %d, or its name is on the page", host, got.code)
		}

		r.quietPage(got)
	}

	if got := c.get("/site/acmebot.ai?said=<b>x"); strings.Contains(got.body, "<b>x") {
		t.Error("the address writes on the page")
	}
}

// ran are a site and its times of trouble as the database holds them.
func (r *added) ran(v store.Site, outages ...store.SiteOutage) {
	r.t.Helper()

	v.CheckHost, v.Fit = v.Host, "terms"
	if v.OpenedOn.IsZero() {
		v.OpenedOn = r.now()
	}

	r.repo.Mu.Lock()
	r.repo.Sites[v.ID] = v

	for _, o := range outages {
		o.ID, o.SiteID = uint64(len(r.repo.Outages)+1), v.ID
		r.repo.Outages[o.ID] = o
	}
	r.repo.Mu.Unlock()

	r.load()
}

// A website that does not answer is not said to respond.
func TestThePageOfAnAppThatDoesNotAnswer(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	now := r.now()
	r.ran(store.Site{ID: 9, Host: "slowbot.ai", Source: store.SiteOwn, State: uint8(sites.NotAnswering), Fails: 5, StateSince: now, CreatedAt: now.AddDate(0, 0, -5)},
		store.SiteOutage{StartedAt: now.Add(-time.Hour), Reason: "http_502"})

	page := r.guest("203.0.113.1").get("/site/slowbot.ai")
	r.says(page, "Answers with an error", "Our checks of its home page got an error. That doesn’t show what is wrong, or whether it is wrong for everyone. A block on our checker can look the same.",
		"It answered with an error (502). 1 h so far", "We say so after three failed checks in a row.")
	r.lacks(page, "answers our check")
}

// What was seen before the source of a page changed is told as what it was.
func TestAPageWhoseSourceChanged(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	day := func(n int) time.Time { return r.now().AddDate(0, 0, -n) }
	was := []store.SiteOutage{{StartedAt: day(9), EndedAt: day(8), Reason: "http_500"}, {StartedAt: day(9), EndedAt: day(8), Reason: "partial_outage"}}

	r.ran(store.Site{ID: 8, Host: "ownbot.ai", Source: store.SiteOwn, State: uint8(sites.Answering), StateSince: day(1), CreatedAt: day(20)}, was...)
	r.ran(store.Site{ID: 9, Host: "pagedbot.ai", Source: store.SiteOfficial, StatusURL: "https://status.pagedbot.ai/api/v2/summary.json", Format: "statuspage",
		State: uint8(sites.PageUnread), StateSince: day(1), CreatedAt: day(200)}, was...)

	b := r.guest("203.0.113.1")
	r.says(b.get("/site/ownbot.ai"), "It answered with an error (500).", "Its status page said: Partial outage")

	page := b.get("/site/pagedbot.ai")
	r.says(page, "Our own website check then: It answered with an error (500).", "Partial outage",
		"We could not read its status page at status.pagedbot.ai, so we can’t tell what it says.")
	r.lacks(page, "These are its own words")
}

func TestAStoppedAppCanStartAgain(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	now := r.now()
	r.ran(store.Site{ID: 9, Host: "quietbot.ai", Source: store.SiteOwn, State: uint8(sites.Answering), StateSince: now.AddDate(0, 0, -60),
		CreatedAt: now.AddDate(0, 0, -60), OpenedOn: now.AddDate(0, 0, -40), StoppedAt: now.AddDate(0, 0, -5)})

	b := r.guest("203.0.113.1")
	page := b.get("/site/quietbot.ai")
	r.says(page, "We stopped checking on", "because nobody opened this page.", "Start again")
	r.lacks(page, "Answering", "Copy for a website")

	if got := b.get("/site/quietbot.ai/badge.svg"); !strings.Contains(got.body, ">not checked<") || !strings.Contains(got.body, statusHex[status.NoData]) {
		t.Error("the badge of a stopped site speaks of a state")
	}

	r.says(b.follow(b.post("/site/quietbot.ai/start", nil)), "Checks have started again.")
}

// Every form refuses a post from another site's page, and changes nothing.
func TestTheFormsRefuseOtherSites(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.SitesPrivate = true
	r.home("acmebot.ai", "Acme AI")

	b := r.guest("203.0.113.1")
	b.add("acmebot.ai")

	forms := 0

	for _, v := range r.routes {
		path, ok := strings.CutPrefix(v.name, "POST ")
		if !ok || path == "/admin/sites" { // it has the token of its session
			continue
		}

		forms++

		for _, from := range []map[string]string{{"Sec-Fetch-Site": "cross-site"}, {"Origin": "https://other.example"}, {"Origin": "null"}} {
			got := b.send("POST", strings.ReplaceAll(path, "{host}", "acmebot.ai"),
				url.Values{"address": {"otherbot.ai"}, "why": {"harmful"}, "said": {"is"}, "action": {"prove"}}, from)
			if got.code != http.StatusForbidden || got.location != "" {
				t.Errorf("%s: a form of another site is taken (%d)", path, got.code)
			}
		}
	}

	if forms != 6 {
		t.Errorf("%d forms were tried, want 6", forms)
	}

	if !r.has("acmebot.ai") || r.Sites.Look("otherbot.ai").Outcome != sites.NoResult || len(r.repo.Reviews) != 0 {
		t.Error("a form of another site did something")
	}
}

func TestReportingAPage(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("acmebot.ai", "Acme AI")
	r.guest("203.0.113.1").add("acmebot.ai")

	b := r.guest("203.0.113.2")
	page := b.get("/site/acmebot.ai")
	r.says(page, "The website is harmful", "It is not an AI app", "It uses a name that isn’t theirs", "What this page says is wrong")

	reasons := regexp.MustCompile(`name="why" value="([a-z_]+)"`).FindAllStringSubmatch(page.body, -1)
	if len(reasons) != 4 {
		t.Fatalf("%d reasons on the page", len(reasons))
	}

	for _, m := range reasons {
		if got := b.post("/site/acmebot.ai/report", url.Values{"why": {m[1]}}); got.location != "/site/acmebot.ai?said=reported" {
			t.Errorf("%s led to %q (%d)", m[1], got.location, got.code)
		}
	}

	r.says(b.get("/site/acmebot.ai?said=reported"), "Thank you. We’ll look at it.")

	if o := r.Sites.Overview(); len(o.Open) != 1 || o.Open[0].Host != "acmebot.ai" || o.Open[0].N != 4 {
		t.Errorf("the operators' list: %+v", o.Open)
	}

	if got := b.post("/site/acmebot.ai/report", url.Values{"why": {"<b>x"}}); got.code != http.StatusBadRequest || strings.Contains(got.body, "<b>x") {
		t.Errorf("a reason that is none answers %d", got.code)
	}

	if got := b.post("/site/nobody.ai/report", url.Values{"why": {"wrong"}}); got.code != 404 || strings.Contains(got.body, "nobody.ai") {
		t.Errorf("a page that is not there answers %d", got.code)
	}
}

// "Tell me" carries the host in a cookie, never in the address.
func TestWatchingAPagePrivately(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("acmebot.ai", "Acme AI")

	b := r.guest("203.0.113.1")
	b.add("acmebot.ai")

	r.lacks(b.get("/site/acmebot.ai"), "Hear when it stops answering")

	r.SitesPrivate = true
	r.says(b.get("/site/acmebot.ai"), "Hear when it stops answering Watch it privately, and we tell you. You sign in for that. Tell me")

	if page := b.get("/site/acmebot.ai").body; !strings.Contains(page, `action="/watch"><input type="hidden" name="address" value="acmebot.ai">`) {
		t.Error("the button does not send the host to the page that watches")
	}
}

// The value works from each of the three places, and only in the browser and
// for the host it was made for.
func TestAnOwnerShowsThatASiteIsTheirs(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	visitors := 0

	for host, put := range map[string]func(value string){
		"dnsbot.ai":  func(v string) { r.put(r.txt, "_opensi.dnsbot.ai", v) },
		"filebot.ai": func(v string) { r.put(r.file, "filebot.ai", v) },
		"metabot.ai": func(v string) { r.put(r.head, "metabot.ai", `<meta name="opensi-verify" content="`+v+`">`) },
	} {
		r.home(host, "Acme AI")
		r.guest("203.0.113.1").add(host)

		visitors++

		b, own := r.guest(fmt.Sprint("203.0.113.1", visitors)), "/site/"+host+"/owner"
		page := b.get(own)
		r.says(page, "Is "+host+" yours?", "1. Add this line to the head of your home page", "_opensi."+host, "https://"+host+"/.well-known/opensi-health.txt",
			"2. Publish it, then come back", "The line belongs to this browser", "I’ve added it")

		c := b.jar[ownerCookie]
		if c == nil || c.MaxAge != 365*24*3600 || c.Path != "/site/" {
			t.Fatalf("the cookie: %+v", c)
		}

		value := r.Sites.OwnerValue(host, c.Value)
		if siteOwnerLine.FindString(page.body) != value || strings.Contains(page.body, c.Value) || b.get(own).ex.ResponseCookies() != nil {
			t.Error("the value of this browser is not on the page, or changes")
		}

		r.says(b.post(own, action("prove")), "We couldn’t find it yet.")

		for _, do := range []string{"say", "stop", "allow", "page"} {
			r.says(b.post(own, action(do)), "Please press “I’ve added it” once more, so that we can look again.")
		}

		// Somebody else's value there helps this browser nothing.
		put(r.Sites.OwnerValue(host, strings.Repeat("0", 32)))
		r.says(b.post(own, action("prove")), "We couldn’t find it yet.")

		put(value)

		got := b.post(own, action("prove"))
		if got.location != own {
			t.Fatalf("%s: led to %q: %.300s", host, got.location, seen(got.body))
		}

		mark := b.jar[provedCookie]
		if mark == nil || mark.MaxAge != 3600 || mark.Path != "/site/" {
			t.Fatalf("the cookie: %+v", mark)
		}

		r.says(b.get(own), "Your page for "+host, "What does it run on?", "Take it down and stop checking")
		r.says(b.get("/site/"+host), "You showed us that "+host+" is yours.")

		// Neither another browser nor another host is served by the mark.
		c2 := r.guest("203.0.113.3")
		c2.get(own)
		c2.jar[provedCookie] = mark
		r.says(c2.get(own), "Is "+host+" yours?")
		r.says(b.get("/site/otherbot.ai/owner"), "Is otherbot.ai yours?")
		r.says(b.post("/site/otherbot.ai/owner", action("stop")), "Please press “I’ve added it” once more")

		// It holds for an hour.
		r.pass(time.Hour)
		r.says(b.post(own, action("stop")), "Please press “I’ve added it” once more")

		if !r.has(host) {
			t.Error("it was removed without a proof of this hour")
		}
	}

	b := r.guest("203.0.113.4")
	for _, host := range []string{"127.0.0.1", "docs.pinecone.io", "opensi.health"} {
		if got := b.get("/site/" + host + "/owner"); got.code != 404 {
			t.Errorf("the owner's page of %s answers %d", host, got.code)
		}
	}

	var last out
	for range 21 {
		last = b.post("/site/metabot.ai/owner", action("prove"))
	}

	r.says(last, "That’s a lot of tries in an hour. Please wait a little.")
}

func TestAnOwnerSaysTheNameAndWhatItRunsOn(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("acmebot.ai", "Acme AI")
	r.guest("203.0.113.1").add("acmebot.ai")

	b, own := r.guest("203.0.113.2"), "/site/acmebot.ai/owner"
	form := b.prove("acmebot.ai")
	r.says(form, "Your page for acmebot.ai", "Name", "What does it run on?", "Up to 8.", "Save")

	if !strings.Contains(form.body, `data-most="8"`) || !strings.Contains(form.body, `maxlength="40"`) || strings.Contains(form.body, "checked>") {
		t.Error("the form does not hold the two bounds, or something is picked already")
	}

	picks := regexp.MustCompile(`name="uses" value="([a-z0-9-]+)"`).FindAllStringSubmatch(form.body, -1)
	if len(picks) != len(r.Config.Get().Catalog.Services) {
		t.Fatalf("%d services to pick", len(picks))
	}

	say := func(name string, uses ...string) out {
		return b.post(own, url.Values{"action": {"say"}, "name": {name}, "uses": uses})
	}

	for name, want := range map[string]string{
		"ChatGPT":               "That is close to the name of a service we track. Pick one that nobody can mix up with it.",
		`"><script>x</script>`:  "Use letters, numbers and spaces, and no other website’s address.",
		"otherbot.ai":           "Use letters, numbers and spaces, and no other website’s address.",
		strings.Repeat("a", 41): "Use 40 letters at most.",
	} {
		got := say(name, "openai")
		r.says(got, want)

		// What was typed and picked stays, as text.
		if !strings.Contains(got.body, `value="`+html.EscapeString(name)+`"`) && !strings.Contains(html.UnescapeString(got.body), `value="`+name+`"`) ||
			!strings.Contains(got.body, `value="openai" checked`) || strings.Contains(got.body, "<script>x") {
			t.Errorf("%q: what was typed or picked is lost, or not escaped", name)
		}
	}

	if got := say("Acme Bot", "openai", "nonsense", "supabase", "openai"); got.location != "/site/acmebot.ai?said=saved" {
		t.Fatalf("led to %q: %.300s", got.location, seen(got.body))
	}

	page := r.guest("203.0.113.3").get("/site/acmebot.ai?said=saved")
	r.says(page, "Saved.", "Acme Bot acmebot.ai", "What it runs on Its owner told us. Each status is the one we show for that service now.", "OpenAI", "Supabase",
		"Its owner has done this before.")

	runs := regexp.MustCompile(`<a class="row mini" href="/status/([a-z0-9-]+)">`)
	if got := runs.FindAllStringSubmatch(page.body, -1); len(got) != 2 || got[0][1] != "openai" || got[1][1] != "supabase" {
		t.Errorf("the services: %v", got)
	}

	if title := meta(page.body, `<title>([^<]*)</title>`); !strings.HasPrefix(title, "acmebot.ai: is it answering?") {
		t.Errorf("the title before a review is %q", title)
	}

	if form = b.get(own); strings.Count(form.body, " checked>") != 2 || !strings.Contains(form.body, `value="Acme Bot"`) {
		t.Error("the form does not hold what was saved")
	}

	// More than eight can only come from another form: the first eight count.
	var ten []string
	for _, m := range picks[:10] {
		ten = append(ten, m[1])
	}

	say("", ten...)

	page = b.get("/site/acmebot.ai")
	if got := runs.FindAllStringSubmatch(page.body, -1); len(got) != sites.MaxUses {
		t.Errorf("%d services on the page", len(got))
	}

	r.lacks(page, "Acme Bot")
}

// An app whose page does not say what it is: its owner's word settles it.
func TestAnOwnerAddsAnAppWeCouldNotTell(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("mealmate.app", "MealMate: plan your week")

	b, own := r.guest("203.0.113.1"), "/site/mealmate.app/owner"
	r.says(b.add("mealmate.app"), "Is it an AI app?")
	r.says(b.prove("mealmate.app"), "Add mealmate.app", "Up to 8. Pick at least one.", "Add my app", "Never check it")

	got := b.post(own, url.Values{"action": {"say"}, "name": {"MealMate"}})
	r.says(got, "Pick at least one service it runs on.")

	if !strings.Contains(got.body, `value="MealMate"`) || r.has("mealmate.app") {
		t.Error("the name is lost, or there is a page without a service")
	}

	page := b.follow(b.post(own, url.Values{"action": {"say"}, "name": {"MealMate"}, "uses": {"anthropic"}}))
	if page.location != "/site/mealmate.app" {
		t.Errorf("led to %q", page.location)
	}

	r.says(page, "You showed us that mealmate.app is yours.", "MealMate mealmate.app", "Answering", "What it runs on", "Anthropic")
}

func TestAnOwnersOwnStatusPage(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("acmebot.ai", "Acme AI")
	r.net.Site("health.acmebot.ai", func(rw http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(rw, `{"page":{"name":"P"},"status":{"indicator":"none"},"components":[],"incidents":[],"scheduled_maintenances":[]}`)
	})

	b, own := r.guest("203.0.113.1"), "/site/acmebot.ai/owner"
	b.add("acmebot.ai")
	b.prove("acmebot.ai")

	r.says(b.post(own, url.Values{"action": {"page"}, "page": {"acmebot.ai"}}), "We couldn’t read a status page there.")

	page := b.follow(b.post(own, url.Values{"action": {"page"}, "page": {"https://health.acmebot.ai/"}}))
	r.says(page, "Its status page reports: Operational", "We read health.acmebot.ai. The state is what that page reports; the wording is ours.", "Problems its status page reported")
	r.lacks(page, "in the last 24 hours", "Its home page answers")
}

func TestAnOwnerStopsTheChecks(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("acmebot.ai", "Acme AI")

	b, own := r.guest("203.0.113.1"), "/site/acmebot.ai/owner"
	b.add("acmebot.ai")
	b.prove("acmebot.ai")

	r.says(b.post(own, action("")), "Please choose what to do.")
	r.says(b.post(own, action("stop")), "Done. We don’t check acmebot.ai or anything under it, and its page is gone.", "Allow it again")

	if r.has("acmebot.ai") || r.repo.Nos["acmebot.ai"] != store.OptOutOwner || b.get("/site/acmebot.ai").code != 404 {
		t.Error("it is still there")
	}

	c := r.guest("203.0.113.2")
	r.says(c.add("www.acmebot.ai"), "We don’t check acmebot.ai", "Its owner asked us not to.", "Is it yours?")

	gone := c.get(own)
	r.says(gone, "acmebot.ai is not checked", "Nobody can add it until you allow it.", "I’ve added it")
	r.lacks(gone, "Allow it again")

	r.says(b.post(own, action("allow")), "Done. acmebot.ai can be checked again.")

	if got := c.add("acmebot.ai"); got.location != "/site/acmebot.ai?said=new" {
		t.Errorf("led to %q", got.location)
	}
}

// The browser that added a page can take it down, and no other.
func TestTakingAPageDown(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	b, c := r.guest("203.0.113.1"), r.guest("203.0.113.2")

	for _, h := range []string{"acmebot.ai", "otherbot.ai", "thirdbot.ai"} {
		r.home(h, "Acme AI")
		r.says(b.add(h), "You added this page From this browser you can take it down again until 3 Nov", "Take the page down")
	}

	refused := func(who *guest, host, why string) {
		t.Helper()

		if got := who.post("/site/"+host+"/remove", nil); got.location != "/site/"+host+"/owner" || !r.has(host) {
			t.Errorf("%s: led to %q, still there: %v", why, got.location, r.has(host))
		}

		r.lacks(who.get("/site/"+host), "You added this page")
	}

	refused(c, "acmebot.ai", "another browser")

	marks := strings.Split(b.jar[addedCookie].Value, "~")
	if len(marks) != 3 || !strings.HasPrefix(marks[2], "acmebot.ai|") {
		t.Fatalf("the marks: %v", marks)
	}

	c.jar[addedCookie] = &http.Cookie{Path: "/", Value: strings.Replace(marks[2], "acmebot.ai", "otherbot.ai", 1)}
	refused(c, "otherbot.ai", "a mark for another host")

	c.jar[addedCookie] = &http.Cookie{Path: "/", Value: marks[2][:len(marks[2])-1] + "~"}
	refused(c, "acmebot.ai", "a mark that is not ours")

	r.pass(time.Minute)

	got := b.follow(b.post("/site/acmebot.ai/remove", nil))
	r.says(got, "Done. The page is gone and we don’t check it any more.", "Add your app")

	if got.location != "/add?said=removed" || r.has("acmebot.ai") || b.get("/site/acmebot.ai").code != 404 {
		t.Errorf("led to %q, or the page is still there", got.location)
	}

	if got = b.post("/site/acmebot.ai/remove", nil); got.code != 404 {
		t.Errorf("a page that is gone answers %d", got.code)
	}

	// The mark was for that page, not for the next one at the same host.
	r.pass(time.Minute)
	c.jar = map[string]*http.Cookie{}
	c.add("acmebot.ai")
	refused(b, "acmebot.ai", "the mark of an earlier page")

	// Once its owner has shown up, the page is theirs.
	r.guest("203.0.113.3").prove("otherbot.ai")
	refused(b, "otherbot.ai", "after the owner")

	r.pass(30 * 24 * time.Hour)
	refused(b, "thirdbot.ai", "after 30 days")
}

func TestTheBadgeOfAnApp(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	now := r.now()
	old := now.AddDate(0, 0, -20)

	r.ran(store.Site{ID: 1, Host: "upbot.ai", Name: "Acme Bot", Source: store.SiteOwn, State: uint8(sites.Answering), StateSince: old, CreatedAt: old})
	r.ran(store.Site{ID: 2, Host: "downbot.ai", Source: store.SiteOwn, State: uint8(sites.NotAnswering), StateSince: now, CreatedAt: old},
		store.SiteOutage{StartedAt: now, Reason: "timeout"})
	r.ran(store.Site{ID: 3, Host: "newbot.ai", Source: store.SiteOwn, State: uint8(sites.Unknown), StateSince: now, CreatedAt: now})
	r.ran(store.Site{ID: 4, Host: "awaybot.ai", Source: store.SiteOwn, State: uint8(sites.TurnedAway), StateSince: now, CreatedAt: old})
	r.ran(store.Site{ID: 5, Host: "pagedbot.ai", Source: store.SiteOfficial, StatusURL: "https://status.pagedbot.ai/api/v2/summary.json", Format: "statuspage",
		State: uint8(sites.PageUnread), StateSince: now, CreatedAt: old})

	b := r.guest("203.0.113.1")

	for host, want := range map[string]struct {
		says   string
		colour status.Status
	}{
		"upbot.ai": {"answering", status.Operational}, "downbot.ai": {"not answering", status.Parse("major-outage")}, "newbot.ai": {"not checked yet", status.NoData},
		"awaybot.ai": {"no reading", status.NoData}, "pagedbot.ai": {"could not be read", status.NoData},
	} {
		got := b.get("/site/" + host + "/badge.svg")

		// The host is the label, also where the page has a name.
		for _, s := range []string{">" + host + "<", ">" + want.says + "<", `aria-label="` + host + ": " + want.says + `, as OpenSI Health sees it"`, `fill="` + statusHex[want.colour] + `"`} {
			if !strings.Contains(got.body, s) {
				t.Errorf("%s: the badge has no %s: %s", host, s, got.body)
			}
		}

		if got.code != 200 || strings.Contains(got.body, "Acme Bot") || got.ex.ResponseHeader("Cache-Control") != "public, max-age=120" {
			t.Errorf("%s: %d, Cache-Control %q, or the name is on it", host, got.code, got.ex.ResponseHeader("Cache-Control"))
		}

		if page := b.get("/site/" + host); !strings.Contains(page.body, `/badge.svg?is=`) || !strings.Contains(page.body, `" alt="`+host+": "+want.says+`"`) {
			t.Errorf("%s: the page does not show its badge", host)
		}
	}

	code := html.UnescapeString(b.get("/site/upbot.ai").body)
	for _, want := range []string{
		`<a href="https://opensi.health/site/upbot.ai"><img src="https://opensi.health/site/upbot.ai/badge.svg" alt="upbot.ai, checked by OpenSI Health" height="22"></a>`,
		`[![upbot.ai, checked by OpenSI Health](https://opensi.health/site/upbot.ai/badge.svg)](https://opensi.health/site/upbot.ai)`,
	} {
		if !strings.Contains(code, want) {
			t.Errorf("the page does not offer %s", want)
		}
	}

	for _, host := range []string{"nobody.ai", "docs.pinecone.io", "127.0.0.1"} {
		if got := b.get("/site/" + host + "/badge.svg"); got.code != 404 || strings.Contains(got.body, "<svg") {
			t.Errorf("the badge of %s answers %d", host, got.code)
		}
	}
}

// A page counts as in use when a browser refreshes it or its badge is shown,
// not when something reads it once.
func TestWhatCountsAsOpeningAPage(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	today := r.now().Truncate(24 * time.Hour)

	for i, host := range []string{"readbot.ai", "openbot.ai", "badgebot.ai"} {
		r.ran(store.Site{ID: uint32(i + 1), Host: host, Source: store.SiteOwn, State: uint8(sites.Answering), StateSince: today, CreatedAt: today,
			OpenedOn: today.AddDate(0, 0, -3)})
	}

	b := r.guest("203.0.113.1")
	b.get("/site/readbot.ai")
	b.send("GET", "/site/openbot.ai", nil, map[string]string{"HX-Request": "true"})
	b.get("/site/badgebot.ai/badge.svg")
	r.Sites.Flush(context.Background())

	r.repo.Mu.Lock()
	defer r.repo.Mu.Unlock()

	for id, want := range map[uint32]bool{1: false, 2: true, 3: true} {
		if got := r.repo.Sites[id].OpenedOn.Equal(today); got != want {
			t.Errorf("%s: opened today %v, want %v", r.repo.Sites[id].Host, got, want)
		}
	}
}

func TestTheReviewListIsForOperators(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("acmebot.ai", "Acme AI")

	b := r.guest("203.0.113.1")
	b.add("acmebot.ai")
	b.add("chatgtp.com")

	who := Viewer{}
	r.Viewer = func(*gofr.Context) Viewer { return who }

	if got := b.get("/admin/sites"); got.location != "/signin?next=%2Fadmin%2Fsites" || got.body != "" {
		t.Errorf("signed out it leads to %q", got.location)
	}

	who = Viewer{SignedIn: true, Email: "a@example.com", CSRF: "csrf-of-this-session"}
	if got := b.get("/admin/sites"); got.code != 404 || strings.Contains(got.body, "acmebot.ai") {
		t.Errorf("for a visitor it answers %d", got.code)
	}

	post := func(csrf, action, host string) out {
		return b.post("/admin/sites", url.Values{"csrf": {csrf}, "action": {action}, "host": {host}})
	}

	if got := post(who.CSRF, "remove", "acmebot.ai"); got.code != 404 || !r.has("acmebot.ai") {
		t.Errorf("a visitor's post answers %d", got.code)
	}

	who.Admin = true
	b.ip = "198.51.100.77"

	var logged []string

	r.SitesChanged = func(_ *gofr.Context, n int, what string) { logged = append(logged, fmt.Sprint(n, " ", what)) }

	list := b.get("/admin/sites")
	r.quietPage(list)

	for _, want := range []string{"chatgtp.com", "acmebot.ai", "The name is close to one we know, or is written in another script. It waits for its owner to show that it is theirs.", "Nothing waits for you", "Settles by itself", "Give it a page"} {
		if !strings.Contains(list.body, want) {
			t.Errorf("the list does not say %q", want)
		}
	}

	if l := leaks(list.body); l != "" || strings.Contains(list.body, "203.0.113.1<") {
		t.Errorf("the list shows %q, or who added a site", l)
	}

	if got := post("wrong", "remove", "acmebot.ai"); got.code != http.StatusForbidden || !r.has("acmebot.ai") {
		t.Errorf("without its token the form answers %d", got.code)
	}

	if got := post(who.CSRF, "nonsense", "acmebot.ai"); got.code != http.StatusBadRequest {
		t.Errorf("an action that is none answers %d", got.code)
	}

	if got := post(who.CSRF, "remove", "acmebot.ai"); got.location != "/admin/sites?done=1" {
		t.Errorf("led to %q (%d)", got.location, got.code)
	}

	if got := b.get("/site/acmebot.ai"); got.code != 404 {
		t.Errorf("the removed page answers %d", got.code)
	}

	// A row's own button names its site.
	b.post("/admin/sites", url.Values{"csrf": {who.CSRF}, "one": {"remove:chatgtp.com"}})

	// What was done is logged, and only what was done.
	post(who.CSRF, "remove", "nothing.example")
	post(who.CSRF, "keep", "chatgtp.com")

	if len(logged) < 2 || logged[0] != "1 removed" || logged[1] != "1 removed" {
		t.Errorf("logged %v", logged)
	}

	r.says(b.get("/add/chatgtp.com"), "We don’t give this name a page")
}

// With the switch off there is no page, no link and no word about any of it.
func TestWithoutTheSwitchNothingIsThere(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	r := addingSite(t)

	list := func(w *Web) []string {
		var l routeList
		w.registerSites(&l)

		return l.names()
	}

	if got := list(w); len(got) != 0 {
		t.Errorf("routes without the switch: %v", got)
	}

	for _, page := range []gofr.Handler{w.home, w.tools, w.static_("privacy"), w.static_("terms"), w.static_("methodology"), w.static_("docs_api")} {
		if body := do(t, page, in{}).body; strings.Contains(body, `"/add"`) || strings.Contains(body, "/sites/{host}") || strings.Contains(body, "opensi_draft") {
			t.Error("a page speaks of the apps people add")
		}
	}

	r.SitesPublic = false
	if got := list(r.Web); len(got) != 0 {
		t.Errorf("routes with the switch off: %v", got)
	}

	// Whoever runs a website that a team watches may read what asks it.
	r.SitesPrivate = true
	if got := list(r.Web); !slices.Equal(got, []string{"GET /bot"}) {
		t.Errorf("routes with only the private checks: %v", got)
	}

	body := do(t, r.bot, in{}).body
	if strings.Contains(body, "robots.txt") || strings.Contains(body, "/owner") {
		t.Error("/bot speaks of public pages while there are none")
	}

	mustHave(t, "/bot", body, "without an account. One domain gets at most 2 of those looks a minute.")

	who := Viewer{SignedIn: true, Email: "a@example.com", Admin: true, CSRF: "c"}
	r.Viewer = func(*gofr.Context) Viewer { return who }
	menu := func() bool {
		return strings.Contains(do(t, r.admin, in{url: "/admin/spend"}).body, `href="/admin/sites"`)
	}

	if menu() {
		t.Error("with the switch off the menu leads to /admin/sites")
	}

	r.SitesPublic = true
	if !menu() {
		t.Error("with the switch on the menu does not lead to /admin/sites")
	}
}

func TestWithTheSwitchTheSiteLeadsToAdd(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	b := r.guest("203.0.113.1")

	for _, old := range []string{"/track", "/suggest"} {
		if got := b.get(old); got.location != "/add" {
			t.Errorf("%s led to %q", old, got.location)
		}
	}

	if got := do(t, r.suggest, in{method: "POST", form: map[string]string{"name": "x"}}); got.location != "/add" {
		t.Errorf("the form of /suggest led to %q", got.location)
	}

	for name, h := range map[string]gofr.Handler{"home": r.Web.home, "tools": r.tools} {
		if body := do(t, h, in{}).body; !strings.Contains(body, `href="/add"`) || strings.Contains(body, `action="/suggest"`) || strings.Contains(body, `"/track"`) {
			t.Errorf("/%s does not lead to /add", name)
		}
	}

	// What the switch adds to the other pages keeps to the wording rule too.
	names := thirdParty(r.Web)

	for name, h := range map[string]gofr.Handler{"home": r.Web.home, "tools": r.tools, "bot": r.bot, "privacy": r.static_("privacy"),
		"methodology": r.static_("methodology"), "docs_api": r.static_("docs_api")} {
		for _, s := range wording.Slips(shown(t, name, do(t, h, in{}).body), names...) {
			t.Errorf("/%s: %q", name, s)
		}
	}

	for page, want := range map[string]string{
		"privacy": "opensi_draft opensi_added opensi_owner opensi_proved", "methodology": "id=\"websites\"", "docs_api": "GET /sites/{host}",
	} {
		body := do(t, r.static_(page), in{}).body
		if page != "privacy" {
			if !strings.Contains(body, want) {
				t.Errorf("/%s does not say %q", page, want)
			}

			continue
		}

		// Every cookie of these pages is on the privacy page.
		for _, c := range strings.Fields(want) {
			if !strings.Contains(body, "<code>"+c+"</code>") {
				t.Errorf("/privacy does not name %s", c)
			}
		}
	}

	bot := do(t, r.bot, in{})
	for _, want := range []string{"opensi-health/1.0 (+https://opensi.health/bot)", "User-agent: opensi-health", "Disallow: /"} {
		if !strings.Contains(html.UnescapeString(bot.body), want) {
			t.Errorf("/bot does not say %q", want)
		}
	}
}

// Search engines may list a page only after a review and two weeks with
// something to show; nothing else on the site names a website people added.
func TestOnlyReviewedSitePagesAreIndexed(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("acmebot.ai", "Acme AI")

	b := r.guest("203.0.113.1")
	b.add("acmebot.ai")

	if !unlisted(b.get("/site/acmebot.ai")) {
		t.Error("a new page may be listed")
	}

	r.Sites.Keep(context.Background(), "acmebot.ai", "Acme")

	if !unlisted(b.get("/site/acmebot.ai")) {
		t.Error("a page of today may be listed")
	}

	old, outage := r.now().AddDate(0, 0, -20), store.SiteOutage{StartedAt: r.now().AddDate(0, 0, -9), EndedAt: r.now().AddDate(0, 0, -8), Reason: "timeout"}
	v := store.Site{ID: 90, Host: "oldbot.ai", Name: "Oldbot", Source: store.SiteOwn, State: uint8(sites.Answering), StateSince: old, CreatedAt: old}
	r.ran(v, outage)

	if !unlisted(b.get("/site/oldbot.ai")) {
		t.Error("a page nobody reviewed may be listed")
	}

	v.ID, v.Host, v.ReviewedAt = 91, "readbot.ai", old
	r.ran(v, outage)

	if got := b.get("/site/readbot.ai"); unlisted(got) || meta(got.body, `<title>([^<]*)</title>`) != "Is Oldbot answering? Website check" {
		t.Error("a reviewed page of two weeks may not be listed")
	}

	for name, h := range map[string]gofr.Handler{"sitemap": r.sitemap, "llms.txt": r.llms, "home": r.Web.home, "tools": r.tools, "rss": r.rss, "incidents": r.incidents, "map": r.impactMap} {
		if body := do(t, h, in{}).body; strings.Contains(body, "acmebot") || strings.Contains(body, "readbot") {
			t.Errorf("%s names a website people added", name)
		}
	}
}

// Behind a plain address, as on a developer's machine, a cookie that asks for
// https would never come back.
func TestTheCookiesFollowTheAddressOfTheSite(t *testing.T) {
	t.Parallel()

	r := addingSite(t)

	for base, want := range map[string]bool{"https://opensi.health": true, "http://localhost:8000": false} {
		r.BaseURL = base

		got := do(t, r.siteOwner, in{url: "/site/acmebot.ai/owner", path: map[string]string{"host": "acmebot.ai"}}).ex.ResponseCookies()
		if len(got) != 1 || got[0].Secure != want || !got[0].HttpOnly {
			t.Errorf("%s: %+v", base, got)
		}
	}
}

// Whoever added a page finds it again: from the form, and by its address in
// the search.
func TestAPageIsFoundAgain(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("acmebot.ai", "Acme AI")
	b := r.guest("203.0.113.1")

	r.lacks(b.get("/add"), "Your pages")
	b.add("acmebot.ai")
	r.says(b.get("/add"), "You added: acmebot.ai")
	r.lacks(r.guest("203.0.113.2").get("/add"), "Your pages", "acmebot.ai")

	for q, want := range map[string]string{"acmebot.ai": "/site/acmebot.ai", "https://www.AcmeBot.ai/": "/site/acmebot.ai", "otherbot.ai": ""} {
		if got := do(t, r.tools, in{query: map[string]string{"q": q}}); got.location != want {
			t.Errorf("%q led to %q", q, got.location)
		}
	}

	b.post("/site/acmebot.ai/remove", nil)
	r.lacks(b.get("/add"), "Your pages")
}

// The services an app is usually built on stand first, and what an owner
// picked stands before them.
func TestTheUsualServicesStandFirst(t *testing.T) {
	t.Parallel()

	r := addingSite(t)

	for _, slug := range usualUses {
		if r.Config.Get().Catalog.Service(slug) == nil {
			t.Errorf("%s is not in the catalog", slug)
		}
	}

	first, rest := r.usePicks([]string{"groq"})
	if len(first) != firstUses || first[0].Slug != "groq" || !first[0].Picked || first[1].Slug != "openai" || first[1].Picked || len(rest) == 0 {
		t.Errorf("first: %+v", first)
	}
}

// A page that no check has reached yet claims nothing about the time before.
func TestAnAppNotCheckedYetSaysSo(t *testing.T) {
	t.Parallel()

	r := addingSite(t)

	if _, err := r.repo.CreateSite(context.Background(), store.Site{
		Host: "quietbot.ai", CheckHost: "quietbot.ai", Source: store.SiteOwn, CreatedAt: r.at, StateSince: r.at,
	}); err != nil {
		t.Fatal(err)
	}

	r.load()

	page := r.guest("203.0.113.2").get("/site/quietbot.ai")
	r.says(page, "quietbot.ai", "No check to report yet.")
	r.lacks(page, "No outage seen since")
}

// Each row of Admin's Sites is a form of its own, so Enter in a name presses
// that row's button and no other's. The boxes belong to the form under the
// list.
func TestEachRowOfAdminSitesIsItsOwnForm(t *testing.T) {
	t.Parallel()

	r := addingSite(t)

	hosts := []string{"one-bot.ai", "two-bot.ai", "three-bot.ai", "four-bot.ai", "five-bot.ai", "six-bot.ai"}
	for i, host := range hosts {
		r.home(host, "Acme AI")
		r.guest(fmt.Sprintf("203.0.113.%d", i+1)).add(host)
	}

	r.Viewer = func(*gofr.Context) Viewer {
		return Viewer{SignedIn: true, Email: "a@example.com", CSRF: "c", Admin: true}
	}

	b := r.guest("198.51.100.77")
	body := b.get("/admin/sites").body
	forms := regexp.MustCompile(`(?s)<form[^>]*>.*?</form>`).FindAllString(body, -1)

	rows := 0

	for _, f := range forms {
		if !strings.Contains(f, `name="name:`) {
			continue
		}

		rows++

		if strings.Count(f, `name="name:`) != 1 || strings.Count(f, `value="keep:`) != 1 ||
			strings.Index(f, `type="submit"`) > strings.Index(f, `value="keep:`) || !strings.Contains(f, `name="csrf" value="c"`) {
			t.Errorf("a row's form: %s", f)
		}
	}

	if rows != len(hosts) {
		t.Fatalf("%d forms with a name, want %d", rows, len(hosts))
	}

	if n := strings.Count(body, `form="bulk-new"`); n != len(hosts) || !strings.Contains(body, `id="bulk-new" method="post"`) {
		t.Errorf("%d boxes belong to the form under the list", n)
	}

	// What Enter in the third row's name sends.
	b.post("/admin/sites", url.Values{"csrf": {"c"}, "name:three-bot.ai": {"Third"}, "one": {"keep:three-bot.ai"}})

	for _, n := range r.Sites.Overview().New {
		if third := n.Host == "three-bot.ai"; third != (n.Name == "Third") || third != n.Reviewed {
			t.Errorf("%s: name %q, looked at %v", n.Host, n.Name, n.Reviewed)
		}
	}
}
