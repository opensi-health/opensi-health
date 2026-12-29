package sites

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/netguard"
	"github.com/opensi-health/opensi-health/internal/store"
)

func TestHostsThatReadAsAKnownName(t *testing.T) {
	c := realCatalog(t)
	l := newLooks(c)

	for host, want := range map[string]bool{
		"openai-credits.com": true, "getopenai.io": true, "0penai.net": true, "opemai.com": true, "chat-gpt-free.com": true,
		"claude.tools": true, "claude-recipes.com": true, "grok-login.com": true, "cursor-shop.com": true, "gpt-app.com": true,
		"stripe-billing.app": true, "оpenai.com": true, "mistrai.net": true,
		"mistralwind.com": true, "mistr.al": true, "chatg.pt": true, "open.ai": true, "openaiverify.com": true, "chatgptassistant.com": true, "openɑi.com": true, "ɡroq.com": true, "ϲhatgpt.com": true,
		"groq-login-page.com": true, "grok-sign-in.com": true, "groq-console.com": true, "groq-refund.com": true, "aws-console.com": true,
		"usps-redelivery.com": true, "login.groq.evil.com": true, "groqlogin.com": true, "groq-log-in.com": true, "groq-人工.com": true,
		"groqtoken.com": true, "groqclaim.com": true, "openai-claim.com": true, "groq-acclaim.com": false, "claimbot.ai": false,
		"groq-dinners.com": false, "groq-design.com": false, "人工智能.com": false, "groq-recipes.com": false, "bücher-ki.de": false, "tulipshop.com": false,
	} {
		if got := hostTakenFor(c, l, host); got != want {
			t.Errorf("hostTakenFor(%s) = %v", host, got)
		}
	}
}

// What is read of a home page's names is bounded in time.
func TestS9NamesAreReadInBoundedTime(t *testing.T) {
	r := newRig(t)
	long := strings.Repeat("ab ", 400)

	for name, names := range map[string][]string{
		"a long name": {long}, "many names": slices.Repeat([]string{"Paper"}, namesMost+1), "a long word": {strings.Repeat("a", 100_000)},
	} {
		from := time.Now()

		if !r.takenFor(seen{host: "groq-planes.com", a: netguard.Answer{Reason: netguard.Answered}, head: head{Names: names}}) {
			t.Errorf("%s settles by itself", name)
		}

		// Read through, the long one takes minutes.
		if took := time.Since(from); took > 2*time.Second {
			t.Errorf("%s took %v", name, took)
		}
	}

	for _, name := range []string{long, strings.Repeat("a", 100_000)} {
		from := time.Now()

		if _, ok := NameLikeKnown(realCatalog(t), name, "acme.com"); !ok {
			t.Error("a name too long to read passes")
		}

		if took := time.Since(from); took > 2*time.Second {
			t.Errorf("took %v", took)
		}
	}
}

// A name held for its owner gets its page once they have shown that it is
// theirs. Some still wait for a person.
func TestS9AProofSettlesAHeldName(t *testing.T) {
	r := newRig(t)
	r.net.Site("groq-planes.com", page200("Paper planes, by AI"))
	r.wants(r.submit("groq-planes.com", other), Held)
	r.wants(r.owner("groq-planes.com", "Paper planes", uses2, visitor), Started)

	st := r.one("groq-planes.com")
	if !st.owned() || st.Name != "Paper planes" || !st.ReviewedAt.IsZero() || len(r.repo.Reviews) != 0 {
		t.Errorf("%+v, and on the list: %v", st.Site, r.repo.Reviews)
	}

	// Nothing links to it, and nobody lists it, before a person has looked.
	if p, _, _ := r.Page(bg, "groq-planes.com"); p.Reviewed || p.Indexable {
		t.Errorf("%+v", p)
	}

	for host, h := range map[string]http.HandlerFunc{
		"openai-credits.com": page200("Credits"),
		"groq-recipes.com":   page200("ChatGPT Plus"),
		"groq-cuisine.com":   app200(`<meta property="og:site_name" content="OpenAI">`),
		"groq-cards.com":     app200(`</head><body><form><input type="password"></form>`),
		"groq-waves.com": func(w http.ResponseWriter, q *http.Request) {
			http.Redirect(w, q, "https://elsewhere.net/", http.StatusFound)
		},
		"groq-balloons.com": func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<title> </title><h1></h1>") },
	} {
		r.net.Site(host, h)
		r.wants(r.submit(host, other), Held)
		r.pass(time.Hour)

		got := r.owner(host, "", uses2, Visitor{Addr: host})
		if got.Outcome != Held || got.Why != waitOwner || !got.Until.IsZero() || r.has(host) {
			t.Errorf("%s: %+v", host, got)
		}

		// It waits for a person, however long that takes.
		r.pass(30 * 24 * time.Hour)
		r.tidy(bg, r.now())

		if o := r.Overview(); len(o.Open) != 1 || o.Open[0].Host != host || len(o.Self) != 0 {
			t.Errorf("%s: %+v", host, o)
		}

		r.Remove(bg, host)
		r.wants(r.Look(host), SaidNo)
	}
}

// The safety filter says nothing: the owner sends it again later.
func TestAnOwnersNameWhileTheFilterIsSilent(t *testing.T) {
	r := newRig(t)
	r.net.Site("groq-planes.com", page200("Paper planes, by AI"))
	r.silent = true

	if got := r.owner("groq-planes.com", "", uses2, visitor); got.Outcome != Held || got.Why != waitLater || r.has("groq-planes.com") {
		t.Fatalf("%+v", got)
	}

	r.silent = false
	r.wants(r.owner("groq-planes.com", "", uses2, visitor), Started)
}

// reported puts a page up and has one or more people report it.
func (r *rig) reported(host, why string, n int) {
	r.t.Helper()

	for i := range n {
		if ok, _ := r.Report(bg, host, why, Visitor{Addr: fmt.Sprintf("203.0.113.%d", i+1)}); !ok {
			r.t.Fatal("not taken")
		}
	}

	r.tidy(bg, r.now())
	r.drain()
}

func TestAReportIsLookedAtAgainFirst(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	open := func(want int) {
		t.Helper()

		if o := r.Overview(); len(o.Open) != want || !r.has("acmebot.ai") {
			t.Fatalf("%d wait, want %d; page %v", len(o.Open), want, r.has("acmebot.ai"))
		}
	}

	// It says that it is an AI app.
	r.reported("acmebot.ai", "off_topic", 1)
	open(0)

	// It does not say so any more, or many say that it is none.
	r.net.Site("acmebot.ai", page200("Tulips"))
	r.reported("acmebot.ai", "off_topic", 1)
	open(1)
	r.Keep(bg, "acmebot.ai", "")
	open(0)

	// A person has looked, and that is still so.
	r.reported("acmebot.ai", "off_topic", 5)
	open(0)

	// The rest waits for a person, and the page stays.
	for _, why := range []string{"wrong", "name", "harmful"} {
		r.reported("acmebot.ai", why, 4)
		open(1)
		r.pass(100 * 24 * time.Hour)
		r.Opened("acmebot.ai")
		r.tidy(bg, r.now())
		open(1)
		r.Keep(bg, "acmebot.ai", "")
	}

	// The safety filter lists it now: that takes it down, and not the report.
	r.listed["acmebot.ai"] = true
	r.reported("acmebot.ai", "harmful", 1)

	if r.has("acmebot.ai") || len(r.Overview().Open) != 0 {
		t.Error("a page the filter lists is still there")
	}
}

func TestReportsCanAskAPerson(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	r.reported("acmebot.ai", "off_topic", manySay)

	if n := len(r.Overview().Open); n != 1 {
		t.Errorf("%d wait for a person", n)
	}
}

func TestWhatNeedsAPersonIsCounted(t *testing.T) {
	r := newRig(t)
	for _, h := range []string{"acmebot.ai", "bobbot.ai"} {
		r.net.Site(h, page200("AI"))
		r.wants(r.submit(h), Started)
	}

	r.net.Site("openai-credits.com", page200("Credits"))
	r.wants(r.submit("groq-recipes.com", other), Held)
	r.wants(r.owner("openai-credits.com", "", uses2, other), Held)
	r.reported("acmebot.ai", "harmful", 1)
	r.reported("bobbot.ai", "wrong", 2)

	if n := r.Needs(); n.Total() != 0 {
		t.Errorf("a person is told before we have looked again: %+v", n)
	}

	at := r.now()
	r.pass(lookFirst)

	if n := r.Needs(); n.Harmful != 1 || n.Other != 1 || n.Names != 1 || !n.Newest.Equal(at.Add(lookFirst)) {
		t.Errorf("%+v", n)
	}
}

// Whoever sent a held name in finds it again, and reads how it ended.
func TestWhoSentAHeldNameFindsIt(t *testing.T) {
	r := newRig(t)

	got := r.Submit(bg, "groq-planes.com", visitor)
	mark := r.AddedMark(got)

	if mark == "" || r.AddedMark(r.Submit(bg, "groq-planes.com", other)) != "" {
		t.Fatal("the mark is not for the one who sent it first")
	}

	if w := r.Waits([]string{mark}); len(w) != 1 || w[0].Host != "groq-planes.com" || w[0].Over || w[0].Until.IsZero() {
		t.Errorf("%+v", w)
	}

	r.pass(HeldDays * 24 * time.Hour)
	r.tidy(bg, r.now())

	if w := r.Waits([]string{mark, "bad"}); len(w) != 1 || !w[0].Over {
		t.Errorf("%+v", w)
	}

	if y := r.Yours([]string{mark}); len(y) != 0 {
		t.Errorf("it is said to have a page: %v", y)
	}
}

// Whoever says that a page is off topic does not close what others said of it.
func TestAGraverReportStays(t *testing.T) {
	for _, why := range []string{"name", "wrong", "harmful"} {
		r := newRig(t)
		r.net.Site("acmebot.ai", page200("Acme AI"))
		r.wants(r.submit("acmebot.ai"), Started)
		r.reported("acmebot.ai", why, 1)
		r.reported("acmebot.ai", "off_topic", 2)

		if o := r.Overview(); len(o.Open) != 1 || o.Open[0].Said != why {
			t.Errorf("after %s: %+v", why, o.Open)
		}
	}
}

// A report on a page that is gone stays on the list, and nobody is told of it.
func TestAGoneReportNeedsNobodyToday(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	mark := r.add("acmebot.ai", visitor)
	r.reported("acmebot.ai", "harmful", 1)
	r.pass(time.Hour)

	if n := r.Needs(); n.Harmful != 1 {
		t.Fatalf("%+v", n)
	}

	if !r.TakeDown(bg, []string{mark}, "acmebot.ai") {
		t.Fatal("not taken down")
	}

	if n := r.Needs(); n.Total() != 0 || len(r.Overview().Open) != 1 {
		t.Errorf("%+v", n)
	}
}

// Who sent a held name in does not get to take down the page of its owner, or
// one a person gave it, however soon it comes.
func TestAHeldNamesMarkTakesNothingDown(t *testing.T) {
	r := newRig(t)
	r.net.Site("gpt.acmeworks.com", func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, "https://acmeworks.com/", http.StatusFound)
	})
	r.net.Site("acmeworks.com", page200("Works with AI"))
	r.net.Site("groq-planes.com", page200("AI"))

	marks := []string{r.AddedMark(r.Submit(bg, "gpt.acmeworks.com", other)), r.AddedMark(r.Submit(bg, "groq-planes.com", other))}
	r.wants(r.owner("gpt.acmeworks.com", "", uses2, visitor), Started)
	r.Keep(bg, "groq-planes.com", "")
	r.drain()

	if m := r.Passed(marks, "gpt.acmeworks.com", "acmeworks.com"); m != "" {
		t.Error("the mark goes on to the owner's page")
	}

	for _, h := range []string{"acmeworks.com", "groq-planes.com"} {
		if !r.has(h) || r.TakeDown(bg, marks, h) || !r.has(h) {
			t.Errorf("%s: gone, or never there", h)
		}
	}
}

// The filter answers in the end: nothing of the wait is left, whatever comes
// of the name.
func TestAWaitForTheFilterEnds(t *testing.T) {
	r := newRig(t)
	r.net.Site("tulipshop.com", page200("Tulips"))
	r.silent = true
	r.wants(r.submit("tulipshop.com"), Held)
	r.pass(2 * time.Hour)
	r.tidy(bg, r.now())
	r.drain()

	if got := r.Look("tulipshop.com"); got.Outcome != Held || got.Until.IsZero() {
		t.Errorf("%+v", got)
	}

	r.pass(HeldDays * 24 * time.Hour)
	r.tidy(bg, r.now())
	r.wants(r.Look("tulipshop.com"), Lapsed)

	r.silent = false
	r.wants(r.submit("tulipshop.com"), DoesntFit)
	r.pass(time.Hour)
	r.wants(r.Look("tulipshop.com"), NoResult)
}

// A held name's days are counted from the later of the two times kept, and it
// does not lapse where nobody can show that a website is theirs.
func TestS9WhenAHeldNameLapses(t *testing.T) {
	r := newRig(t)
	r.wants(r.submit("groq-planes.com", other), Held)

	row := r.repo.Reviews["groq-planes.com|"+store.ReviewHeld]
	r.pass(2 * HeldDays * 24 * time.Hour)
	row.HeldFrom = r.now()
	r.repo.Reviews["groq-planes.com|"+store.ReviewHeld] = row
	r.restart()
	r.tidy(bg, r.now())
	r.wants(r.Look("groq-planes.com"), Held)

	r.pass(HeldDays * 24 * time.Hour)
	r.o.Secret = ""
	r.tidy(bg, r.now())

	if got := r.Look("groq-planes.com"); got.Outcome != Held || !got.Until.IsZero() {
		t.Errorf("without a way to show it: %+v", got)
	}

	// What has changed since it was read stays open.
	row.Said = waitOwner
	r.repo.Reviews["groq-planes.com|"+store.ReviewHeld] = row
	r.lapse(bg, store.SiteReview{Host: "groq-planes.com", Why: store.ReviewHeld, Said: waitName})

	if got := r.repo.Reviews["groq-planes.com|"+store.ReviewHeld]; !got.ClosedAt.IsZero() {
		t.Errorf("closed: %+v", got)
	}
}

// Where reading a whole home page does not settle it, a person says.
func TestAnUnsettledHomePageWaitsForAPerson(t *testing.T) {
	r := newRig(t)
	r.net.Site("tulipshop.com", app200(`</head><body><h2>AI takes over</h2><a href="/a">The new GPT is here</a><article><p>A story about AI.</p></article>`))
	r.wants(r.submit("tulipshop.com"), DoesntFit)
	r.wants(r.Again(bg, "tulipshop.com", "is", visitor), Checking)
	r.drain()

	waits := func() {
		t.Helper()

		if got := r.Look("tulipshop.com"); got.Outcome != Held || got.Why != waitUnsure || !got.Until.IsZero() || r.has("tulipshop.com") {
			t.Fatalf("%+v", got)
		}
	}
	waits()

	// For days, and after a restart.
	r.pass((UnsureDays - 1) * 24 * time.Hour)
	r.tidy(bg, r.now())
	r.drain()
	r.restart()
	waits()

	if o, n := r.Overview(), r.Needs(); len(o.Open) != 1 || n.Unsure != 1 || n.Total() != 1 {
		t.Fatalf("%+v, %+v", o.Open, n)
	}

	r.Keep(bg, "tulipshop.com", "")
	r.drain()

	if !r.has("tulipshop.com") {
		t.Error("a yes gives no page")
	}
}

// A person is asked about only so many websites, a few of one domain, and
// names keep their places. One that nobody gets to lapses, and can be sent
// again.
func TestWhatAPersonIsAskedAboutIsBounded(t *testing.T) {
	r := newRig(t)
	unsettled := app200(`</head><body><h2>AI takes over</h2><a href="/a">The new GPT is here</a><article><p>A story about AI.</p></article>`)
	send := func(host string, who int) Result {
		t.Helper()

		from := Visitor{Addr: fmt.Sprintf("203.0.113.%d", who)}
		r.net.Site(host, unsettled)
		r.submit(host, from)
		r.wants(r.Again(bg, host, "is", from), Checking)
		r.drain()

		return r.Look(host)
	}

	for i := range DomainHosts {
		r.wants(send(fmt.Sprintf("n%d.tulipshop.com", i), i), Held)
	}

	r.wants(send("more.tulipshop.com", 9), FullAsked)

	now := r.now()
	for i := range MaxUnsure - DomainHosts {
		r.review(bg, fmt.Sprintf("shop%d.com", i), store.ReviewFit, waitUnsure, now)
	}

	r.wants(send("another.net", 10), FullAsked)

	// A name that waits for its owner still has a place.
	r.wants(r.submit("groq-planes.com", other), Held)

	r.pass(UnsureDays*24*time.Hour - time.Hour)
	r.tidy(bg, r.now())
	r.wants(r.Look("n0.tulipshop.com"), Held)

	r.pass(2 * time.Hour)
	r.tidy(bg, r.now())
	r.drain()

	got := r.Look("n0.tulipshop.com")
	r.wants(got, Lapsed)

	if got.Why != waitUnsure {
		t.Fatalf("%+v", got)
	}

	// Sent again, it is read again, and can be asked about again.
	r.wants(r.submit("n0.tulipshop.com"), DoesntFit)
	r.wants(r.Again(bg, "n0.tulipshop.com", "is", visitor), Checking)
	r.drain()
	r.wants(r.Look("n0.tulipshop.com"), Held)
}

// Whoever sent in a name whose home page is under another keeps the way there.
func TestASenderIsLedToTheNameTheAnswerStandsUnder(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmeworks.com", func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, "https://groq-planes.acmeworks.com/", http.StatusFound)
	})
	r.net.Site("groq-planes.acmeworks.com", page200("AI planes"))

	mark := r.AddedMark(r.Submit(bg, "acmeworks.com", visitor))
	r.drain()

	moved := r.Moved([]string{mark}, "acmeworks.com", "groq-planes.acmeworks.com")
	if len(moved) != 2 || r.Moved([]string{"bad"}, "acmeworks.com", "groq-planes.acmeworks.com") != nil {
		t.Fatalf("%q", moved)
	}

	r.pass(time.Hour)

	if to := r.MovedTo(moved, "acmeworks.com"); to != "groq-planes.acmeworks.com" {
		t.Errorf("led to %q", to)
	}

	if w := r.Waits(moved); len(w) != 1 || w[0].Host != "groq-planes.acmeworks.com" {
		t.Errorf("%+v", w)
	}

	if r.MovedTo(moved, "other.com") != "" {
		t.Error("led on from another name")
	}
}

// More hosts, each with its answer.
func TestS9MoreHosts(t *testing.T) {
	c := realCatalog(t)
	l := newLooks(c)

	var words []string
	for _, w := range []string{"password", "reset", "unlock", "token", "presale", "tokensale", "tracking", "track", "activate", "update", "official", "gift", "id-check"} {
		words = append(words, "groq-"+w+"-page.com")
	}

	for _, host := range append(words, "shop-٥.com") {
		if !hostTakenFor(c, l, host) {
			t.Errorf("%s passes", host)
		}
	}

	if hostTakenFor(c, l, "groq-sale.com") {
		t.Error("groq-sale.com waits")
	}
}

// Titles of several lengths, each with its answer.
func TestS9Titles(t *testing.T) {
	r := newRig(t)
	long := "Fold paper planes that fly further than any you have folded before with our patient guide"
	holds := func(names ...string) bool {
		return r.takenFor(seen{host: "groq-planes.com", a: netguard.Answer{Reason: netguard.Answered}, head: head{Names: names}})
	}

	if holds(long, long+" "+long) {
		t.Error("a long title waits")
	}

	for _, name := range []string{long + " OpenAI", "OpenAI " + long, "a b c d e f g h i j k Hugging Face l m n o p q r s t"} {
		if !holds(name) {
			t.Errorf("%q passes", name)
		}
	}
}

// What another copy of the program wrote while this one started is taken in
// some minutes later.
func TestTheReviewListIsReadAgain(t *testing.T) {
	r := newRig(t)

	if err := r.repo.AskSiteReview(bg, "groq-planes.com", store.ReviewHeld, waitName, r.now()); err != nil {
		t.Fatal(err)
	}

	r.tidy(bg, r.now())
	r.wants(r.Look("groq-planes.com"), NoResult)
	r.pass(rereadAfter)
	r.tidy(bg, r.now())
	r.wants(r.Look("groq-planes.com"), Held)

	if err := r.repo.AskSiteReview(bg, "groq-cards.com", store.ReviewHeld, waitName, r.now()); err != nil {
		t.Fatal(err)
	}

	// And once more, with what its owner has shown meanwhile.
	if err := r.repo.AskSiteReview(bg, "groq-planes.com", store.ReviewHeld, waitOwner, r.now()); err != nil {
		t.Fatal(err)
	}

	r.pass(catchUpFor - rereadAfter)
	r.tidy(bg, r.now())
	r.wants(r.Look("groq-cards.com"), Held)

	if got := r.Look("groq-planes.com"); got.Why != waitOwner {
		t.Errorf("%+v", got)
	}

	if err := r.repo.AskSiteReview(bg, "groq-maps.com", store.ReviewHeld, waitName, r.now()); err != nil {
		t.Fatal(err)
	}

	r.pass(time.Hour)
	r.tidy(bg, r.now())
	r.wants(r.Look("groq-maps.com"), NoResult)
}

// More names, each with its answer.
func TestS9MoreNames(t *testing.T) {
	c := realCatalog(t)
	l := newLooks(c)

	for _, host := range []string{"suno-soundtrack.com", "gpt-tokenizer.com", "apple-gifted-kids.com", "meta-race-track.com", "gpt-presets.com", "aws-updates-digest.com"} {
		if hostTakenFor(c, l, host) {
			t.Errorf("%s waits", host)
		}
	}

	for _, host := range []string{"apple-gift.com", "applegift.com", "apple-gift-card.com", "gpt-token.com", "gpt-free-tokens.com", "meta-track.com",
		"track-meta.com", "apple-reset.com", "aws-update.com"} {
		if !hostTakenFor(c, l, host) {
			t.Errorf("%s passes", host)
		}
	}
}

// A claim that is read again takes no question to a person with it, also one
// that another copy has asked meanwhile.
func TestAReReadKeepsWhatAPersonIsAsked(t *testing.T) {
	r := newRig(t)
	r.review(bg, "tulipshop.com", store.ReviewFit, offTopic, r.now())

	if err := r.repo.AskSiteReview(bg, "tulipshop.com", store.ReviewFit, waitUnsure, r.now()); err != nil {
		t.Fatal(err)
	}

	r.tidy(bg, r.now())

	rows, err := r.repo.SiteReviews(bg)
	if err != nil || !slices.ContainsFunc(rows, func(v store.SiteReview) bool { return v.Host == "tulipshop.com" && v.Said == waitUnsure }) {
		t.Errorf("%+v, %v", rows, err)
	}
}

// A large page is answered soon.
func TestS9ALargePageIsReadSoon(t *testing.T) {
	r := newRig(t)
	long := strings.Repeat("plane ", titleWords)
	names := slices.Repeat([]string{long}, namesMost)
	began := time.Now()

	if !r.takenFor(seen{host: "groq-planes.com", a: netguard.Answer{Reason: netguard.Answered}, head: head{Names: names}}) {
		t.Error("it passes")
	}

	if took := time.Since(began); took > 500*time.Millisecond {
		t.Errorf("took %v", took)
	}
}
