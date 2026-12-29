package sites

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

var bg = context.Background()

const summary = `{"page":{"name":"Acme","url":"https://status.acmebot.ai"},"status":{"indicator":"%s","description":"x"},
	"components":[{"id":"1","name":"App","status":"%s"}],"incidents":[],"scheduled_maintenances":[]}`

// statusDoc serves a Statuspage document that says what is set.
func (r *rig) statusDoc(host string) (says func(indicator, component string)) {
	ind, comp := "none", "operational"

	r.net.Site(host, func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()

		if q.URL.Path != "/api/v2/summary.json" || ind == "" {
			http.NotFound(w, q)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, summary, ind, comp)
	})

	return func(i, c string) { r.mu.Lock(); ind, comp = i, c; r.mu.Unlock() }
}

func TestAWebsiteThatFitsIsTracked(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme: AI for shops"))

	got := r.submit("https://www.AcmeBot.ai/pricing?utm=1#top")
	r.wants(got, Started)

	if got.Site != "acmebot.ai" {
		t.Errorf("its page is under %q", got.Site)
	}

	st := r.one("acmebot.ai")
	if st.Fit != FitTerms || st.Terms != "AI" || st.Source != store.SiteOwn {
		t.Errorf("stored as %+v", st.Site)
	}

	// Only the host is kept: nothing of the path or the query.
	if s := fmt.Sprintf("%+v", r.repo.Sites); strings.Contains(s, "pricing") || strings.Contains(s, "utm") {
		t.Errorf("more than the host was stored: %s", s)
	}

	r.pass(11 * time.Minute)
	r.wants(r.Submit(bg, "acmebot.ai", visitor), Already)
	r.wants(r.Look("acmebot.ai"), Already)

	p, _, ok := r.Page(bg, "acmebot.ai")
	if !ok || p.State != Answering || p.Checks != 1 || p.Answered != 1 || p.Every != BusyEvery || len(p.Days) != 1 {
		t.Errorf("page: %v %+v", ok, p)
	}
}

func TestAStatusPageIsReadInPlaceOfTheWebsite(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme: AI for shops"))
	says := r.statusDoc("status.acmebot.ai")

	got := r.submit("acmebot.ai")
	r.wants(got, StartedPage)

	if got.StatusHost != "status.acmebot.ai" {
		t.Errorf("status host %q", got.StatusHost)
	}

	r.turn("acmebot.ai")

	p, _, _ := r.Page(bg, "acmebot.ai")
	if !p.Official || p.State != PageOperational || p.Every != PageEvery || p.Checks != 0 || len(p.Days) != 0 || p.Median != "" {
		t.Errorf("a page read from a status page gives a figure of ours: %+v", p)
	}

	says("major", "partial_outage")
	r.turn("acmebot.ai")
	says("critical", "major_outage")
	r.turn("acmebot.ai")
	says("none", "operational")
	r.turn("acmebot.ai")

	var kinds []string
	for _, e := range r.events {
		kinds = append(kinds, fmt.Sprintf("%s %s %v", e.Kind, e.State.Slug(), e.Worse))
	}

	if fmt.Sprint(kinds) != "[site.down partial_outage false site.down major_outage true site.up operational false]" {
		t.Errorf("events: %v", kinds)
	}

	if last := r.events[len(r.events)-1]; last.Worst != PageMajor || last.Since.IsZero() || last.OutageID != r.events[0].OutageID {
		t.Errorf("the last event: %+v", last)
	}
}

// A page nobody can read for a week gives way to our own check.
func TestALostStatusPageGivesWayToOurCheck(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme: AI for shops"))
	says := r.statusDoc("status.acmebot.ai")
	r.wants(r.submit("acmebot.ai"), StartedPage)

	says("", "")

	for range 3 {
		r.turn("acmebot.ai")
	}

	r.Opened("acmebot.ai")
	r.pass(8 * 24 * time.Hour)
	r.Opened("acmebot.ai")
	r.tidy(bg, r.now())
	r.turn("acmebot.ai")

	p, _, _ := r.Page(bg, "acmebot.ai")
	if p.Official || !p.PageLost || p.State != Answering || p.StatusHost != "status.acmebot.ai" {
		t.Errorf("%+v", p)
	}
}

// The status page of a company does not speak for a product under it.
func TestAStatusPageSpeaksOnlyForItsOwnDomain(t *testing.T) {
	r := newRig(t)
	r.net.Site("chat.acmebot.ai", page200("Acme: AI for shops"))
	r.statusDoc("status.acmebot.ai")
	r.wants(r.submit("chat.acmebot.ai"), Started)
}

func TestWhatDoesNotFitGetsNoPageAndCanBeAskedAbout(t *testing.T) {
	r := newRig(t)
	r.net.Site("tulipshop.com", page200("Tulips and daffodils"))
	r.wants(r.submit("tulipshop.com"), DoesntFit)

	if len(r.repo.Sites) != 0 || len(r.repo.Reviews) != 0 {
		t.Errorf("something was stored: %v %v", r.repo.Sites, r.repo.Reviews)
	}

	// Its whole home page doesn't say so either, and that is the end of it.
	r.wants(r.Again(bg, "tulipshop.com", "is", visitor), Checking)
	r.drain()

	if got := r.Look("tulipshop.com"); got.Outcome != DoesntFit || !got.Whole {
		t.Errorf("%+v", got)
	}

	r.wants(r.Again(bg, "tulipshop.com", "is", visitor), DoesntFit)

	if len(r.repo.Reviews) != 0 {
		t.Errorf("a person is asked: %v", r.repo.Reviews)
	}

	// The rest of the page says it: it gets one, with what was found.
	r.net.Site("tulipshop.com", app200(`</head><body><script>var a = "AI"</script><h2>An AI plans your garden</h2><p>Ask our AI gardener.</p><p>Built on large language models.</p>`))
	r.pass(resultFor + time.Minute)
	r.wants(r.submit("tulipshop.com"), DoesntFit)
	r.wants(r.Again(bg, "tulipshop.com", "is", visitor), Checking)
	r.drain()

	if st := r.one("tulipshop.com"); st.Fit != FitTerms || !strings.Contains(st.Terms, "AI") {
		t.Errorf("%+v", st.Site)
	}

	// A person says no: removed, and then it reads as "doesn't fit".
	if !r.Remove(bg, "tulipshop.com") {
		t.Fatal("not removed")
	}

	r.wants(r.submit("tulipshop.com"), DoesntFit)
	r.restart()
	r.wants(r.submit("tulipshop.com"), DoesntFit)

	if len(r.repo.Sites) != 0 || r.repo.Fits["tulipshop.com"] {
		t.Error("it is still there")
	}

	// Only what was found not to fit can be asked about, and only so.
	r.wants(r.Again(bg, "never-asked.com", "is", visitor), NoResult)
	r.wants(r.Again(bg, "tulipshop.com", "is", visitor), DoesntFit)
	r.wants(r.Again(bg, "tulipshop.com", "<script>", visitor), NotAddress)
}

// Nobody shows in 7 days that a held name is theirs: it lapses, whoever sent
// it can read so, and its owner can still add it.
func TestAHeldNameLapses(t *testing.T) {
	r := newRig(t)
	r.net.Site("groq-planes.com", page200("Paper planes, by AI"))
	r.wants(r.submit("groq-planes.com"), Held)

	began := r.now()
	if got := r.Look("groq-planes.com"); !got.Until.Equal(began.Add(HeldDays * 24 * time.Hour)) {
		t.Errorf("it lapses at %v", got.Until)
	}

	// Asking for it again does not keep it waiting longer.
	r.pass(6 * 24 * time.Hour)
	r.wants(r.submit("groq-planes.com", other), Held)
	r.tidy(bg, r.now())
	r.wants(r.Look("groq-planes.com"), Held)

	r.pass(25 * time.Hour)
	r.tidy(bg, r.now())
	r.restart()
	r.wants(r.Look("groq-planes.com"), Lapsed)
	r.wants(r.submit("groq-planes.com", other), Lapsed)

	if o := r.Overview(); len(o.Open)+len(o.Self) != 0 {
		t.Errorf("it is still on the list: %+v", o)
	}

	r.wants(r.owner("groq-planes.com", "", uses2, visitor), Started)

	// One nobody comes back for is forgotten in the end.
	r.wants(r.submit("groq-recipes.com"), Held)
	r.pass(HeldDays * 24 * time.Hour)
	r.tidy(bg, r.now())
	r.wants(r.Look("groq-recipes.com"), Lapsed)
	r.pass(lapsedFor)
	r.tidy(bg, r.now())
	r.wants(r.Look("groq-recipes.com"), NoResult)
}

// A question that was put before a person by the version before is answered by
// reading the whole home page.
func TestAnOldQuestionIsAnsweredByItself(t *testing.T) {
	r := newRig(t)
	r.net.Site("tulipshop.com", page200("Tulips"))
	_ = r.repo.AskSiteReview(bg, "tulipshop.com", store.ReviewFit, "is", r.now())
	r.restart()
	r.wants(r.Look("tulipshop.com"), Checking)
	r.tidy(bg, r.now())
	r.drain()

	if got := r.Look("tulipshop.com"); got.Outcome != DoesntFit || !got.Whole || len(r.repo.Reviews) != 0 {
		t.Errorf("%+v, and on the list: %v", got, r.repo.Reviews)
	}
}

func TestTheCatalogsOwnWebsitesAreAlreadyTracked(t *testing.T) {
	r := newRig(t)

	got := r.submit("docs.pinecone.io")
	r.wants(got, AlreadyCatalog)

	if got.Service != "pinecone" || got.Name == "" {
		t.Errorf("%+v", got)
	}

	if _, moved, ok := r.Page(bg, "www.pinecone.io"); !ok || moved != "pinecone" {
		t.Errorf("its page does not lead to the service: %q %v", moved, ok)
	}

	if len(r.net.Asked()) != 0 {
		t.Errorf("a website of the catalog was asked: %v", r.net.Asked())
	}
}

func TestWhyAWebsiteIsNotReached(t *testing.T) {
	r := newRig(t)
	r.net.Site("badcertbot.ai", page200("AI"))
	r.net.BadCert("badcertbot.ai")
	r.net.Site("brokenbot.ai", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	r.net.Site("closedbot.ai", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })

	r.wants(r.submit("nobody-here.ai"), NotReached)

	got := r.submit("badcertbot.ai")
	r.wants(got, NotReached)

	if got.Reason != netguard.BadCert {
		t.Errorf("reason %v", got.Reason)
	}

	got = r.submit("brokenbot.ai")
	r.wants(got, NotReached)

	if got.Code != 500 || got.Reason != netguard.Answered {
		t.Errorf("%+v", got)
	}

	got = r.submit("closedbot.ai")
	r.wants(got, TurnsAway)

	if got.Code != 403 || len(r.repo.Sites) != 0 {
		t.Errorf("%+v; sites %v", got, r.repo.Sites)
	}
}

// S1: what is no public website is refused, and nothing is asked.
func TestS1NothingButAPublicNameIsTaken(t *testing.T) {
	r := newRig(t)

	for _, raw := range []string{
		"", "0x7f.1", "127.1", "127.0.0.1", "[::1]", "db.consul", "redis.default.svc", "a@b.ai", "x.ai:8443", "localhost",
		"metadata.google.internal", "ftp://acmebot.ai", "javascript:alert(1)", "opensi.health", "www.opensi.health", "a b.ai", "http://169.254.169.254/",
	} {
		r.wants(r.submit(raw), NotAddress)
	}

	if len(r.net.Asked()) != 0 || len(r.net.Dials()) != 0 {
		t.Errorf("asked %v, dialled %v", r.net.Asked(), r.net.Dials())
	}

	// "www." is a name of its own where nothing registered would be left.
	for raw, want := range map[string]string{"www.ai": "www.ai", "WWW.AcmeBot.AI.": "acmebot.ai"} {
		if got := r.Submit(bg, raw, visitor); got.Outcome != Checking || got.Host != want {
			t.Errorf("%s: %+v", raw, got)
		}
	}
}

// S3: a public name with an inner address reads as a name that does not
// exist.
func TestS3AnInnerAddressReadsAsNoWebsite(t *testing.T) {
	r := newRig(t)
	r.net.Name("innerbot.ai", "169.254.169.254")

	got := r.submit("innerbot.ai")
	r.wants(got, NotReached)

	if got.Reason != netguard.NoName {
		t.Errorf("the visitor learns why: %v", got.Reason)
	}

	for _, d := range r.net.Dials() {
		if !d.Addr().IsGlobalUnicast() || d.Addr().IsLinkLocalUnicast() || d.Addr().IsPrivate() {
			t.Errorf("dialled %s", d)
		}
	}
}

// S4: at a submission a redirect is followed inside the domain; one that
// leaves it is the answer, and the scheduled check follows none.
func TestS4RedirectsStayInTheDomain(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, "https://app.acmebot.ai/home", http.StatusMovedPermanently)
	})
	r.net.Site("app.acmebot.ai", func(w http.ResponseWriter, q *http.Request) {
		fmt.Fprint(w, "<title>Acme AI</title>")
	})
	r.net.Site("leavesbot.ai", func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, "https://accounts.google.com/", http.StatusFound)
	})
	r.net.Site("accounts.google.com", page200("AI AI AI"))

	got := r.submit("acmebot.ai")
	r.wants(got, Started)

	if got.Site != "app.acmebot.ai" {
		t.Errorf("tracked under %q", got.Site)
	}

	got = r.submit("leavesbot.ai")
	r.wants(got, DoesntFit)

	if !got.Leaves {
		t.Error("it does not say that the page only leads elsewhere")
	}

	for _, a := range r.net.Asked() {
		if strings.HasPrefix(a, "accounts.google.com") {
			t.Error("a redirect to another domain was followed")
		}
	}

	before := len(r.net.Asked())
	r.turn("app.acmebot.ai")

	if asked := r.net.Asked()[before:]; len(asked) != 1 || asked[0] != "app.acmebot.ai/" {
		t.Errorf("a scheduled check asked %v", asked)
	}
}

// S7: one domain cannot fill the list with names under it, and its own site
// still gets in.
func TestS7ADomainHasItsShare(t *testing.T) {
	r := newRig(t)

	for i := range 6 {
		host := fmt.Sprintf("s%d.acmebot.ai", i)
		r.net.Site(host, page200("Acme AI"))

		want := Started
		if i >= DomainHosts {
			want = FullDomain
		}

		r.wants(r.submit(host, Visitor{Addr: fmt.Sprintf("203.0.113.%d", i)}), want)
	}

	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	r.wants(r.submit("s5.acmebot.ai", Visitor{Addr: "198.51.100.1", SignedIn: true}), FullDomain)
}

// S8: the safety filter is asked first, and again every day.
func TestS8TheFilterDecides(t *testing.T) {
	r := newRig(t)
	r.net.Site("harmbot.ai", page200("Harm AI"))
	r.net.Site("laterbot.ai", page200("Later AI"))
	r.net.Site("quietbot.ai", page200("Quiet AI"))

	r.listed["harmbot.ai"] = true
	r.wants(r.submit("harmbot.ai"), Refused)

	for _, a := range r.net.Asked() {
		if strings.HasPrefix(a, "harmbot.ai") {
			t.Error("a site the filter lists was opened")
		}
	}

	r.wants(r.submit("laterbot.ai"), Started)
	r.mu.Lock()
	r.listed["laterbot.ai"] = true
	r.mu.Unlock()

	r.pass(48 * time.Hour)
	r.sweep(bg, []*site{r.one("laterbot.ai")})

	if _, _, ok := r.Page(bg, "laterbot.ai"); ok {
		t.Error("a page the filter lists is still there")
	}

	// No answer: held, and let through once the filter answers.
	r.mu.Lock()
	r.silent = true
	r.mu.Unlock()
	r.wants(r.submit("quietbot.ai"), Held)

	r.pass(2 * time.Hour)
	r.tidy(bg, r.now())
	r.drain()
	r.wants(r.Look("quietbot.ai"), Held)

	r.mu.Lock()
	r.silent = false
	r.mu.Unlock()
	r.pass(2 * time.Hour)
	r.tidy(bg, r.now())
	r.drain()
	r.one("quietbot.ai")

	if len(r.repo.Reviews) != 0 {
		t.Errorf("the review list still holds it: %v", r.repo.Reviews)
	}
}

// S9: a name that looks like a known one is not opened and gets no page
// before a person has seen it.
func TestS9ALookAlikeWaitsForAPerson(t *testing.T) {
	r := newRig(t)
	r.net.Site("chatgtp.com", page200("ChatGTP: AI chat"))
	r.wants(r.submit("chatgtp.com"), Held)

	if len(r.net.Asked()) != 0 {
		t.Errorf("asked %v", r.net.Asked())
	}

	if _, _, ok := r.Page(bg, "chatgtp.com"); ok {
		t.Error("it has a page")
	}

	// One that is reached by a redirect passes the same look.
	r.net.Site("acmebot.ai", func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, "https://chatgpt.acmebot.ai/", http.StatusFound)
	})
	r.net.Site("chatgpt.acmebot.ai", page200("AI"))
	r.wants(r.submit("acmebot.ai"), Held)

	if len(r.repo.Sites) != 0 {
		t.Errorf("sites %v", r.repo.Sites)
	}
}

// S10: an owner's no covers the host and what is under it, at once and after
// a restart; a robots.txt that names us does within a day.
func TestS10AnOwnersNoIsKept(t *testing.T) {
	r := newRig(t)
	for _, h := range []string{"acmebot.ai", "app.acmebot.ai", "robotbot.ai"} {
		r.net.Site(h, page200("Acme AI"))
		r.wants(r.submit(h), Started)
	}

	r.OwnerStops(bg, "acmebot.ai")

	for _, h := range []string{"acmebot.ai", "app.acmebot.ai"} {
		if _, _, ok := r.Page(bg, h); ok {
			t.Errorf("%s still has a page", h)
		}

		r.wants(r.submit(h), OwnerNo)
	}

	r.restart()
	r.wants(r.submit("new.acmebot.ai"), OwnerNo)

	r.OwnerAllows(bg, "acmebot.ai")
	r.wants(r.submit("acmebot.ai"), Started)

	r.net.Site("robotbot.ai", func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/robots.txt" {
			fmt.Fprint(w, "User-agent: opensi-health\nDisallow: /\n")

			return
		}

		fmt.Fprint(w, "<title>AI</title>")
	})
	r.pass(26 * time.Hour)
	r.sweep(bg, []*site{r.one("robotbot.ai")})

	if _, _, ok := r.Page(bg, "robotbot.ai"); ok {
		t.Error("robots.txt says no and the page is there")
	}

	r.pass(time.Hour)
	r.wants(r.submit("robotbot.ai"), OwnerNo)

	// The rule is gone: the site can be tracked again.
	r.net.Site("robotbot.ai", page200("Acme AI"))
	r.pass(time.Hour)
	r.wants(r.submit("robotbot.ai"), Started)
}

// A check never runs after a no, also one said while the check was due.
func TestS10TheNoIsReadBeforeEveryCheck(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)

	st := r.one("acmebot.ai")

	r.Service.mu.Lock()
	r.nos["acmebot.ai"] = store.OptOutOwner
	r.Service.mu.Unlock()

	before := len(r.net.Asked())
	r.check(bg, st)

	if len(r.net.Asked()) != before {
		t.Error("it was asked after the no")
	}
}

func TestAnOwnerProvesItWithARecordOrAFile(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))

	const mine, other = "0123456789abcdef0123456789abcdef", "ffffffffffffffffffffffffffffffff"
	value := r.OwnerValue("acmebot.ai", mine)

	if value == "" || value == r.OwnerValue("acmebot.ai", other) || value == r.OwnerValue("app.acmebot.ai", mine) {
		t.Fatal("the value does not belong to one host and one browser")
	}

	if r.OwnedBy(bg, "acmebot.ai", mine) || r.OwnedBy(bg, "acmebot.ai", "") {
		t.Error("nothing is in place and it was proved")
	}

	r.txt["_opensi.acmebot.ai"] = []string{"v=spf1 -all", value}

	if !r.OwnedBy(bg, "acmebot.ai", mine) {
		t.Error("the record was not found")
	}

	if r.OwnedBy(bg, "acmebot.ai", other) {
		t.Error("a record left in place helps somebody else")
	}

	delete(r.txt, "_opensi.acmebot.ai")

	body := value + "\n"
	redirect := false

	r.net.Site("acmebot.ai", func(w http.ResponseWriter, q *http.Request) {
		switch {
		case q.URL.Path != "/.well-known/opensi-health.txt":
			http.NotFound(w, q)
		case redirect:
			http.Redirect(w, q, "https://acmebot.ai/.well-known/opensi-health.txt?x", http.StatusFound)
		default:
			fmt.Fprint(w, body)
		}
	})

	if !r.OwnedBy(bg, "acmebot.ai", mine) {
		t.Error("the file was not found")
	}

	body = "<p>" + value + "</p>"
	if r.OwnedBy(bg, "acmebot.ai", mine) {
		t.Error("a page that only holds the value was taken")
	}

	body, redirect = value, true
	if r.OwnedBy(bg, "acmebot.ai", mine) {
		t.Error("a redirect was followed")
	}

	r.o.Secret = ""
	if r.CanProve() || r.OwnedBy(bg, "acmebot.ai", mine) {
		t.Error("without a secret anybody proves it")
	}
}

func TestLimitsOfAVisitorAndOfTheDay(t *testing.T) {
	r := newRig(t)

	n := 0
	host := func() string {
		n++
		h := fmt.Sprintf("bot%d-shop.ai", n)
		r.net.Site(h, page200("Acme AI"))

		return h
	}

	for range VisitorDay {
		r.wants(r.submit(host()), Started)
	}

	r.wants(r.submit(host()), LimitDay)
	r.wants(r.submit(host(), Visitor{Addr: visitor.Addr, SignedIn: true}), Started)

	// SiteHour in an hour for the whole site.
	for i := n - 1; len(r.repo.Sites) < SiteHour; i++ {
		r.wants(r.submit(host(), Visitor{Addr: fmt.Sprintf("198.51.100.%d", i)}), Started)
	}

	r.wants(r.submit(host(), Visitor{Addr: "192.0.2.1"}), FullHour)

	// A restart gives nothing back.
	r.restart()
	r.wants(r.submit(host(), Visitor{Addr: "192.0.2.1"}), FullHour)

	r.pass(61 * time.Minute)

	for i := 0; len(r.repo.Sites) < 2*SiteHour; i++ {
		r.wants(r.submit(host(), Visitor{Addr: fmt.Sprintf("192.0.2.%d", i+10)}), Started)
	}

	r.pass(61 * time.Minute)

	for i := 0; len(r.repo.Sites) < SiteVisitors; i++ {
		r.wants(r.submit(host(), Visitor{Addr: fmt.Sprintf("192.0.2.%d", i+100)}), Started)
	}

	// The rest of the day is kept for people who sign in.
	r.pass(61 * time.Minute)
	r.wants(r.submit(host(), Visitor{Addr: "192.0.2.200"}), FullVisitors)
	r.wants(r.submit(host(), Visitor{Addr: "192.0.2.200", SignedIn: true}), Started)

	for i := 0; len(r.repo.Sites) < SiteDay-SiteOwners; i++ {
		r.wants(r.submit(host(), Visitor{Addr: fmt.Sprintf("192.0.2.%d", i+201), SignedIn: true}), Started)
	}

	r.pass(61 * time.Minute)
	r.wants(r.submit(host(), Visitor{Addr: "192.0.2.9", SignedIn: true}), FullDay)
	r.restart()
	r.wants(r.submit(host(), Visitor{Addr: "192.0.2.9", SignedIn: true}), FullDay)

	r.pass(24 * time.Hour)
	r.wants(r.submit(host()), Started)
}

// An answer is kept for ten minutes: the site is not asked again for it.
func TestAnAnswerIsKeptForTenMinutes(t *testing.T) {
	r := newRig(t)
	r.net.Site("tulipshop.com", page200("Tulips"))
	r.wants(r.submit("tulipshop.com"), DoesntFit)

	before := len(r.net.Asked())
	r.pass(9 * time.Minute)
	r.wants(r.submit("tulipshop.com", Visitor{Addr: "198.51.100.9"}), DoesntFit)

	if len(r.net.Asked()) != before {
		t.Error("it was asked again within ten minutes")
	}

	r.pass(2 * time.Minute)
	r.wants(r.Look("tulipshop.com"), NoResult)
}

// A site that stops answering, end to end: the page, the outage and the
// events.
func TestASiteThatStopsAnswering(t *testing.T) {
	r := newRig(t)
	down := false

	r.net.Site("acmebot.ai", func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()

		if down {
			w.WriteHeader(http.StatusBadGateway)

			return
		}

		fmt.Fprint(w, "<title>Acme AI</title>")
	})
	r.wants(r.submit("acmebot.ai"), Started)

	set := func(v bool) { r.mu.Lock(); down = v; r.mu.Unlock() }

	set(true)
	r.turn("acmebot.ai")
	r.turn("acmebot.ai")

	if len(r.events) != 0 {
		t.Fatalf("told after two failures: %+v", r.events)
	}

	r.turn("acmebot.ai")

	if len(r.events) != 1 || r.events[0].Kind != SiteDown || r.events[0].Reason != "http_502" || r.events[0].OutageID == 0 {
		t.Fatalf("events %+v", r.events)
	}

	// A restart in the middle does not tell it again.
	r.Flush(bg)
	r.restart()
	r.turn("acmebot.ai")

	if len(r.events) != 1 {
		t.Errorf("told again after a restart: %+v", r.events)
	}

	p, _, _ := r.Page(bg, "acmebot.ai")
	if p.State != AnswersError || len(p.Outages) != 1 || !p.Outages[0].End.IsZero() || p.Answered != 1 || p.Checks != 5 || p.Days[0].Slug != "major-outage" {
		t.Errorf("page %+v", p)
	}

	set(false)
	r.turn("acmebot.ai")
	r.turn("acmebot.ai")

	if len(r.events) != 2 || r.events[1].Kind != SiteUp || r.events[1].OutageID != r.events[0].OutageID || !r.events[1].Since.Equal(r.events[0].Since) {
		t.Errorf("events %+v", r.events)
	}
}

// Our own trouble changes nothing, and is not held against the site.
func TestOurOwnTroubleIsNotTheSites(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	r.net.Name("acmebot.ai")

	r.mu.Lock()
	r.trusted = false
	r.mu.Unlock()

	for range 6 {
		r.turn("acmebot.ai")
	}

	p, _, _ := r.Page(bg, "acmebot.ai")
	if p.State != Answering || p.Checks != 1 || len(r.events) != 0 {
		t.Errorf("%+v %v", p, r.events)
	}
}

// A page nobody opens stops after 30 days and goes after 30 more; opened, it
// starts again. One its owner confirmed is not stopped for that.
func TestAPageNobodyOpensStopsAndGoes(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.net.Site("ownedbot.ai", page200("Owned AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	r.wants(r.submit("ownedbot.ai"), Started)
	r.Confirm(bg, "ownedbot.ai")

	r.pass(9 * 24 * time.Hour)
	r.tidy(bg, r.now())

	if p, _, _ := r.Page(bg, "acmebot.ai"); p.Every != HourEvery {
		t.Errorf("unopened for 9 days it is checked every %s", p.Every)
	}

	if p, _, _ := r.Page(bg, "ownedbot.ai"); p.Every != BusyEvery {
		t.Errorf("confirmed by its owner it is checked every %s", p.Every)
	}

	r.pass(23 * 24 * time.Hour)
	r.tidy(bg, r.now())

	p, _, _ := r.Page(bg, "acmebot.ai")
	if p.Stopped.IsZero() || p.Failing || !p.Gone.Equal(p.Stopped.Add(30*24*time.Hour)) {
		t.Fatalf("not stopped: %+v", p)
	}

	if len(r.dueNow(r.now().Add(time.Hour))) != 1 {
		t.Error("a stopped site is still checked")
	}

	if ok, _ := r.StartAgain("acmebot.ai", visitor); !ok {
		t.Fatal("it does not start again")
	}

	r.turn("acmebot.ai")

	if p, _, _ = r.Page(bg, "acmebot.ai"); !p.Stopped.IsZero() || p.State != Answering {
		t.Errorf("%+v", p)
	}

	r.pass(32 * 24 * time.Hour)
	r.tidy(bg, r.now())
	r.pass(31 * 24 * time.Hour)
	r.tidy(bg, r.now())

	if _, _, ok := r.Page(bg, "acmebot.ai"); ok {
		t.Error("the page is still there")
	}

	r.one("ownedbot.ai")
}

// Reports order the review list and take nothing down.
func TestReportsTakeNothingDown(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)

	for i := range 50 {
		if ok, _ := r.Report(bg, "acmebot.ai", "harmful", Visitor{Addr: fmt.Sprintf("198.51.100.%d", i)}); !ok {
			t.Fatal("a report was refused")
		}
	}

	if _, _, ok := r.Page(bg, "acmebot.ai"); !ok {
		t.Error("reports took the page down")
	}

	o := r.Overview()
	if len(o.Open) != 1 || o.Open[0].N != 50 || o.Open[0].Said != "harmful" {
		t.Errorf("the review list: %+v", o.Open)
	}

	if ok, _ := r.Report(bg, "acmebot.ai", "<b>", visitor); ok {
		t.Error("any words were taken")
	}

	if ok, _ := r.Report(bg, "nobody.ai", "harmful", visitor); ok {
		t.Error("a site we do not track was reported")
	}

	_, limited := false, false
	for range VisitorHour + 1 {
		_, limited = r.Report(bg, "acmebot.ai", "wrong", visitor)
	}

	if !limited {
		t.Error("one visitor reports for ever")
	}
}

// A site the catalog takes in leads to the service, and nothing is kept of it.
func TestASiteMovesIntoTheCatalog(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	id := r.one("acmebot.ai").ID

	r.cat = realCatalog(t, "pinecone.io", "acmebot.ai")

	if err := r.Reload(bg); err != nil {
		t.Fatal(err)
	}

	if _, moved, ok := r.Page(bg, "acmebot.ai"); !ok || moved != "pinecone" {
		t.Errorf("moved to %q", moved)
	}

	if _, kept := r.repo.Sites[id]; kept || len(r.sites) != 0 {
		t.Error("the website is kept beside the service")
	}

	r.wants(r.submit("acmebot.ai"), AlreadyCatalog)
}

// Which pages search engines may list: reviewed, named, two weeks old, and
// with something to say.
func TestWhichPagesMayBeListed(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.statusDoc("status.acmebot.ai")
	r.net.Site("plainbot.ai", page200("Plain AI"))
	r.wants(r.submit("acmebot.ai"), StartedPage)
	r.wants(r.submit("plainbot.ai"), Started)

	listed := func(h string) bool { p, _, _ := r.Page(bg, h); return p.Indexable }

	r.pass(15 * 24 * time.Hour)

	if listed("acmebot.ai") {
		t.Error("listed before a review")
	}

	r.Keep(bg, "acmebot.ai", "")

	if listed("acmebot.ai") {
		t.Error("listed without a name")
	}

	r.Keep(bg, "acmebot.ai", "Acme")
	r.Keep(bg, "plainbot.ai", "Plain")

	if !listed("acmebot.ai") {
		t.Error("reviewed, named, two weeks old and with a status page, it is not listed")
	}

	if listed("plainbot.ai") {
		t.Error("a site that has only ever answered is listed")
	}
}

// S11: no log line of the package holds the name of a site.
func TestS11NoLogLineNamesASite(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)

	r.repo.Mu.Lock()
	r.repo.Fail = fmt.Errorf("the database is away")
	r.repo.Mu.Unlock()

	r.net.Name("acmebot.ai")

	for range 4 {
		r.turn("acmebot.ai")
	}

	r.Flush(bg)
	r.Report(bg, "acmebot.ai", "wrong", visitor)
	r.OwnerStops(bg, "acmebot.ai")
	r.submit("chatgtp.com")

	if len(r.logs) == 0 {
		t.Fatal("nothing was logged: the test says nothing")
	}

	for _, l := range r.logs {
		if strings.Contains(l, "acmebot") || strings.Contains(l, "chatgtp") {
			t.Errorf("a log line names a site: %s", l)
		}
	}
}

// The days are kept through a restart, and the page counts them once.
func TestTheCountsSurviveARestart(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)

	for range 20 {
		r.turn("acmebot.ai")
	}

	r.Flush(bg)
	r.restart()

	p, _, _ := r.Page(bg, "acmebot.ai")
	if p.Checks != 21 || p.Answered != 21 || p.Median == "" {
		t.Errorf("%d of %d, %q", p.Answered, p.Checks, p.Median)
	}

	// Over midnight the last 24 hours hold both days.
	for range 200 {
		r.turn("acmebot.ai")
	}

	if p, _, _ = r.Page(bg, "acmebot.ai"); p.Checks != 221 || len(p.Days) != 2 {
		t.Errorf("%d checks in %d days", p.Checks, len(p.Days))
	}

	for range 100 {
		r.turn("acmebot.ai")
	}

	if p, _, _ = r.Page(bg, "acmebot.ai"); p.Checks > 24*12+12 || p.Checks < 23*12 {
		t.Errorf("%d checks in the last 24 hours", p.Checks)
	}

	if a, ok := r.API("acmebot.ai"); !ok || a.Checks != p.Checks || a.State != "answering" || a.Source != "website" {
		t.Errorf("the data API says %+v", a)
	}
}

// Run ends with its context, and answers submissions while it runs.
func TestRunAnswersAndEnds(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))

	ctx, stop := context.WithCancel(bg)
	done := make(chan struct{})

	go func() { r.Run(ctx); close(done) }()

	r.wants(r.Submit(bg, "acmebot.ai", visitor), Checking)

	for range 200 {
		if r.Look("acmebot.ai").Outcome != Checking {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	r.wants(r.Look("acmebot.ai"), Started)
	stop()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("it does not end")
	}
}

// Trying names stores nothing.
func TestTryingNamesStoresNothing(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.net.Site("closedbot.ai", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })

	if !r.Try(bg, "acmebot.ai, closedbot.ai\nnobody-here.ai\n127.0.0.1") {
		t.Fatal("not started")
	}

	for range 200 {
		if !r.Overview().Trial.Running {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	var said []string
	for _, row := range r.Overview().Trial.Rows {
		said = append(said, row.Said)
	}

	if want := "Answers|Turns our checker away|We found no public website at this name.|Not a public website"; strings.Join(said, "|") != want {
		t.Errorf("%q", said)
	}

	if len(r.repo.Sites)+len(r.repo.Reviews)+len(r.repo.Nos) != 0 {
		t.Error("something was stored")
	}
}
