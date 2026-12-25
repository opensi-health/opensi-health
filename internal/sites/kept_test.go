package sites

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// A no is for the owner's own domain: "www." speaks for the name without it
// only where the two are one website.
func TestANoCoversTheOwnersDomainAlone(t *testing.T) {
	r := newRig(t)

	for _, h := range []string{"www.ai", "www.surge.sh", "www.co.uk", "acmebot.ai"} {
		r.OwnerStops(bg, h)
	}

	// Written before "www." was taken off.
	r.nos["www.tulipbot.ai"] = store.OptOutOwner

	for host, want := range map[string]string{
		"otherbot.ai": "", "ai": "", "shop.surge.sh": "", "surge.sh": "", "shop.co.uk": "",
		"www.ai": "owner", "app.www.ai": "owner", "www.surge.sh": "owner", "acmebot.ai": "owner", "app.acmebot.ai": "owner",
		"tulipbot.ai": "owner", "app.tulipbot.ai": "owner",
	} {
		if got := r.said(host); got != want {
			t.Errorf("%s: %q, want %q", host, got, want)
		}
	}
}

// Under an ending that hands out names, "status." and "www." are websites of
// others.
func TestAnEndingHasNoWebsitesUnderItOfItsOwn(t *testing.T) {
	r := newRig(t)
	r.net.Site("surge.sh", page200("Surge AI"))
	r.net.Site("www.surge.sh", app200(meta(r.OwnerValue("surge.sh", hers))))
	r.statusDoc("status.surge.sh")
	r.wants(r.submit("surge.sh"), Started)

	if r.OwnedBy(bg, "surge.sh", hers) {
		t.Error("a line at www. was taken for one of its own")
	}

	for _, a := range r.net.Asked() {
		if strings.HasPrefix(a, "www.") || strings.HasPrefix(a, "status.") {
			t.Errorf("asked %s", a)
		}
	}
}

func TestWhichStatusPagesAnOwnerMayGive(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)

	for _, h := range []string{"status.nobot.ai", "status.harmbot.ai", "status.0penai-login.com", "acme.statuspage.io", "status.acmebot.ai"} {
		r.statusDoc(h)
	}

	give := func(at string) bool { _, ok := r.OwnerStatusPage(bg, "acmebot.ai", at); return ok }

	r.OwnerStops(bg, "nobot.ai")
	r.listed["status.harmbot.ai"] = true

	for _, at := range []string{"status.nobot.ai", "status.harmbot.ai", "status.0penai-login.com"} {
		if give(at) {
			t.Errorf("%s was taken", at)
		}
	}

	r.silent = true
	if give("acme.statuspage.io") {
		t.Error("taken while the filter does not answer")
	}

	r.silent = false

	// There is a number of them, and one that changes its page keeps its place.
	for i := range MaxOfficial {
		h := fmt.Sprintf("n%d.ai", i)
		r.sites[h] = &site{Site: store.Site{ID: uint32(1000 + i), Host: h, Source: store.SiteOfficial, CreatedAt: r.now()}}
	}

	if give("status.acmebot.ai") {
		t.Error("one more than there are places was taken")
	}

	delete(r.sites, "n0.ai")

	if !give("status.acmebot.ai") || !give("acme.statuspage.io") {
		t.Error("a place is free and the page was not taken")
	}

	if n := r.officials(); n != MaxOfficial {
		t.Errorf("%d are read", n)
	}
}

// Whoever runs the status page says no: it is not read again, and our own
// check takes its place.
func TestANoToAStatusPageEndsItsReading(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	says := r.statusDoc("acme.nobot.ai")

	if _, ok := r.OwnerStatusPage(bg, "acmebot.ai", "acme.nobot.ai"); !ok {
		t.Fatal("not taken")
	}

	says("major", "partial_outage")
	r.turn("acmebot.ai")
	r.OwnerStops(bg, "nobot.ai")

	before := len(r.net.Asked())
	r.turn("acmebot.ai")

	if asked := r.net.Asked()[before:]; len(asked) != 0 {
		t.Errorf("asked %v", asked)
	}

	r.turn("acmebot.ai")

	p, _, _ := r.Page(bg, "acmebot.ai")
	if p.Official || p.PageLost || p.StatusHost != "" || p.State != Answering {
		t.Errorf("%+v", p)
	}

	if last := r.events[len(r.events)-1]; last.Kind != SiteUnclear || last.OutageID != r.events[0].OutageID || r.repo.Outages[last.OutageID].EndedAt.IsZero() {
		t.Errorf("the trouble it reported did not end: %+v", r.events)
	}

	// A new page does not take it up either.
	r.net.Site("tulipbot.ai", page200("Tulip AI"))
	r.statusDoc("status.tulipbot.ai")
	r.OwnerStops(bg, "status.tulipbot.ai")
	r.wants(r.submit("tulipbot.ai"), Started)
}

// A name that nobody has looked at takes the review back.
func TestANewNameIsLookedAtAgain(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.statusDoc("status.acmebot.ai")
	r.wants(r.submit("acmebot.ai"), StartedPage)
	r.Confirm(bg, "acmebot.ai")
	r.Say(bg, "acmebot.ai", "Acme", nil)
	r.pass(15 * 24 * time.Hour)
	r.Keep(bg, "acmebot.ai", "")

	seen := func() (reviewed, listed bool) { p, _, _ := r.Page(bg, "acmebot.ai"); return p.Reviewed, p.Indexable }

	if a, b := seen(); !a || !b {
		t.Fatalf("reviewed %v, listed %v", a, b)
	}

	r.Say(bg, "acmebot.ai", " Acme ", uses2)

	if a, b := seen(); !a || !b {
		t.Error("the same name took the review back")
	}

	r.net.Site("newbot.ai", page200("New AI"))
	r.wants(r.submit("newbot.ai"), Started)
	r.Say(bg, "acmebot.ai", "Zorb", uses2)

	if a, b := seen(); a || b || !r.repo.Sites[r.one("acmebot.ai").ID].ReviewedAt.IsZero() {
		t.Errorf("after a new name: reviewed %v, listed %v", a, b)
	}

	if o := r.Overview(); len(o.New) != 2 || o.New[0].Host != "acmebot.ai" || o.New[0].Reviewed {
		t.Errorf("the review list: %+v", o.New)
	}
}

// A listed domain is known, and what stands in front of it is looked at.
func TestANameUnderAListedDomainIsLookedAt(t *testing.T) {
	r := newRig(t)

	for host, want := range map[string]bool{
		"stripe.com": false, "docs.stripe.com": false, "playground.suno.com": false, "acme.fly.io": false, "meta.ai": false, "www.meta.ai": false,
		"chatgpt.stripe.com": true, "openai-login.fly.io": true, "login.paypal.fly.io": true, "xn--pena-0sa.fly.io": true, "chat.gpt.fly.io": true,
	} {
		if got := r.suspect(host); got != want {
			t.Errorf("%s: %v, want %v", host, got, want)
		}
	}
}

// slow is a storage whose first save waits until it is let go.
type slow struct {
	Repo
	once    sync.Once
	at, let chan struct{}
}

func (s *slow) SaveSite(ctx context.Context, v store.Site) error {
	s.once.Do(func() { close(s.at); <-s.let })

	return s.Repo.SaveSite(ctx, v)
}

// Two saves of one site at once leave what was true last.
func TestTheLastSaveIsTheNewest(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)

	db := &slow{Repo: r.repo, at: make(chan struct{}), let: make(chan struct{})}
	r.o.Repo = db

	var wg sync.WaitGroup

	wg.Go(func() { r.Say(bg, "acmebot.ai", "First", nil) })
	<-db.at

	done := make(chan struct{})

	wg.Go(func() { r.Say(bg, "acmebot.ai", "Second", nil); close(done) })

	select {
	case <-done:
		t.Error("the second save went past the first")
	case <-time.After(50 * time.Millisecond):
	}

	close(db.let)
	wg.Wait()

	if got := r.repo.Sites[r.one("acmebot.ai").ID].Name; got != "Second" {
		t.Errorf("stored as %q", got)
	}
}

func TestAReportWaitsForAPerson(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	mine := []string{r.add("acmebot.ai", visitor)}
	r.Report(bg, "acmebot.ai", "harmful", other)

	open := func() []Entry { return r.Overview().Open }

	r.pass(20 * 24 * time.Hour)
	r.Opened("acmebot.ai")
	r.tidy(bg, r.now())

	if got := open(); len(got) != 1 || got[0].Said != "harmful" {
		t.Fatalf("after 20 days: %+v", got)
	}

	// The page goes and comes back: the report is still there.
	if !r.TakeDown(bg, mine, "acmebot.ai") {
		t.Fatal("not taken down")
	}

	r.tidy(bg, r.now())
	r.wants(r.submit("acmebot.ai"), Started)
	r.restart()

	if got := open(); len(got) != 1 || !got[0].Tracked {
		t.Fatalf("on the next page: %+v", got)
	}

	r.Keep(bg, "acmebot.ai", "")

	if got := open(); len(got) != 0 {
		t.Errorf("a person looked, and it is still open: %+v", got)
	}
}

// A yes to a report on a page that is gone starts nothing.
func TestAReportOnAPageThatIsGone(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	mine := []string{r.add("acmebot.ai", visitor)}
	r.Report(bg, "acmebot.ai", "wrong", other)
	r.TakeDown(bg, mine, "acmebot.ai")

	if !r.Keep(bg, "acmebot.ai", "") || len(r.queue) != 0 || len(r.repo.Fits) != 0 || len(r.Overview().Open) != 0 {
		t.Errorf("queued %d, fits %v, open %+v", len(r.queue), r.repo.Fits, r.Overview().Open)
	}

	// Its owner says no: there is nothing left to look at.
	mine = []string{r.add("acmebot.ai", visitor)}
	r.Report(bg, "acmebot.ai", "wrong", other)
	r.OwnerStops(bg, "acmebot.ai")
	r.tidy(bg, r.now())

	if got := r.Overview().Open; len(got) != 0 {
		t.Errorf("%+v", got)
	}

	_ = mine
}

// The list of reports has an end: one entry a page, and of pages that are gone
// the latest.
func TestTheReportsHaveAnEnd(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	r.Report(bg, "acmebot.ai", "harmful", other)
	r.Report(bg, "acmebot.ai", "wrong", visitor)

	// What one visitor says again is counted once.
	for range 5 {
		if ok, limited := r.Report(bg, "acmebot.ai", "wrong", visitor); !ok || limited {
			t.Fatal("not taken")
		}
	}

	for i := range MaxOpen + 20 {
		r.pass(time.Second)
		r.review(bg, fmt.Sprintf("gone%d.ai", i), store.ReviewReport, "wrong", r.now())
	}

	r.tidy(bg, r.now())

	got := r.Overview().Open
	if len(got) != MaxOpen+1 || len(r.repo.Reviews) != MaxOpen+1 {
		t.Fatalf("%d are open, %d stored", len(got), len(r.repo.Reviews))
	}

	if got[0].Host != "acmebot.ai" || got[0].Said != "harmful" || got[0].N != 2 {
		t.Errorf("first is %+v", got[0])
	}

	if slices.ContainsFunc(got, func(e Entry) bool { return e.Host == "gone0.ai" }) {
		t.Error("the oldest of the pages that are gone was kept")
	}

	// They take no place from the names that wait.
	r.wants(r.submit("chatgtp.com"), Held)
}

// A page that stopped is still swept: a no takes it down.
func TestAStoppedPageHearsANo(t *testing.T) {
	r := newRig(t)

	for _, h := range []string{"robotbot.ai", "harmbot.ai", "nobot.ai", "plainbot.ai"} {
		r.net.Site(h, page200("Acme AI"))
		r.wants(r.submit(h), Started)
	}

	r.pass(32 * 24 * time.Hour)
	r.tidy(bg, r.now())

	r.net.Site("robotbot.ai", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "User-agent: opensi-health\nDisallow: /\n")
	})
	r.mu.Lock()
	r.listed["harmbot.ai"] = true
	r.mu.Unlock()

	// A no that is only in memory, as after a page that could not be deleted.
	r.Service.mu.Lock()
	r.nos["nobot.ai"] = store.OptOutOwner
	r.Service.mu.Unlock()

	// Each site has its own minute of the day.
	for range 36 {
		r.pass(time.Hour)
		r.tidy(bg, r.now())
	}

	for range 200 {
		if !r.tracked("robotbot.ai") && !r.tracked("harmbot.ai") {
			break
		}

		time.Sleep(10 * time.Millisecond)
	}

	for h, want := range map[string]bool{"robotbot.ai": false, "harmbot.ai": false, "nobot.ai": false, "plainbot.ai": true} {
		if got := r.tracked(h); got != want {
			t.Errorf("%s: has a page %v, want %v", h, got, want)
		}
	}

	if p, _, _ := r.Page(bg, "plainbot.ai"); p.Stopped.IsZero() {
		t.Error("the sweep started it again")
	}
}

// An error is an answer: only a site that gives none is "Not answering".
func TestAnErrorAndNoAnswerHaveTheirOwnWords(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	r.net.Site("acmebot.ai", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })

	shows := func(what, label string, failed bool) {
		t.Helper()

		p, _, _ := r.Page(bg, "acmebot.ai")
		if p.State.Label() != label || p.LastFailed != failed {
			t.Errorf("%s: %q, last failed %v", what, p.State.Label(), p.LastFailed)
		}

		if label != "Answering" && (p.State.Slug() != "not_answering" || p.State.Colour() != "major-outage" || !p.State.Bad()) {
			t.Errorf("%s: %s, %s", what, p.State.Slug(), p.State.Colour())
		}
	}

	shows("at first", "Answering", false)

	for _, what := range []string{"one failure", "two failures"} {
		r.turn("acmebot.ai")
		shows(what, "Answering", true)
	}

	r.turn("acmebot.ai")
	shows("after three", "Answers with an error", false)

	r.Flush(bg)
	r.restart()
	shows("after a restart", "Answers with an error", false)

	if got := r.repo.Sites[1].State; got != uint8(NotAnswering) {
		t.Errorf("stored as %d", got)
	}

	if a, _ := r.API("acmebot.ai"); a.State != "not_answering" {
		t.Errorf("the data API says %q", a.State)
	}

	r.net.Name("acmebot.ai")
	r.turn("acmebot.ai")
	shows("with no answer", "Not answering", false)
}

// The line still stands on the site: pressing the button again is all it takes.
func TestAProofThatRanOutIsGivenAgain(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", app200(meta(r.OwnerValue("acmebot.ai", hers))))
	r.wants(r.owner("acmebot.ai", "Acme", uses2, visitor), Started)

	for range 3 {
		if !r.OwnedBy(bg, "acmebot.ai", hers) {
			t.Fatal("the line is not found")
		}

		r.Confirm(bg, "acmebot.ai")

		m := r.ProvedMark("acmebot.ai", hers)
		if !r.Proved(m, "acmebot.ai", hers) {
			t.Fatal("the proof does not count")
		}

		r.pass(ProvedFor + time.Minute)

		if r.Proved(m, "acmebot.ai", hers) {
			t.Fatal("it counts after its hour")
		}

		r.restart()
	}

	if p, _, _ := r.Page(bg, "acmebot.ai"); !p.Owned || p.Name != "Acme" || len(p.Uses) != 2 {
		t.Errorf("the page changed: %+v", p)
	}
}

func TestThePagesABrowserAdded(t *testing.T) {
	r := newRig(t)

	var marks []string

	for _, h := range []string{"onebot.ai", "twobot.ai", "threebot.ai", "gonebot.ai"} {
		r.net.Site(h, page200("Acme AI"))
		marks = append(marks, r.add(h, visitor))
		r.pass(time.Minute)
	}

	is := func(what string, marks []string, want ...string) {
		t.Helper()

		if got := r.Yours(marks); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}

	is("all", marks, "gonebot.ai", "threebot.ai", "twobot.ai", "onebot.ai")
	is("none", nil)
	is("what is no mark", []string{"", "junk", "onebot.ai|1|00", marks[0] + "0"})
	is("one twice", []string{marks[1], marks[0], marks[1]}, "twobot.ai", "onebot.ai")

	// Confirmed or reviewed, it is still theirs to find.
	r.Confirm(bg, "onebot.ai")
	r.Keep(bg, "twobot.ai", "")
	r.TakeDown(bg, marks, "gonebot.ai")
	is("after changes", marks, "threebot.ai", "twobot.ai", "onebot.ai")

	// The next page at the same host is somebody else's.
	r.pass(time.Minute)
	again := r.add("gonebot.ai", other)
	is("after another one", marks, "threebot.ai", "twobot.ai", "onebot.ai")
	is("theirs", []string{again}, "gonebot.ai")

	r.OwnerStops(bg, "threebot.ai")
	is("after a no", marks, "twobot.ai", "onebot.ai")

	r.pass(AddedFor)
	is("after its time", marks)

	r.o.Secret = ""
	is("without a secret", marks)
}

// A long text is refused before anything is made of it, by every way in.
func TestALongAddressIsRefused(t *testing.T) {
	r := newRig(t)
	long := strings.Repeat("ä", 1<<20) + ".ai"

	r.wants(r.Submit(bg, long, visitor), NotAddress)
	r.wants(r.Look(long), NotAddress)

	if _, ok := r.Find(long); ok || Draft(long) != "" {
		t.Error("it was read")
	}

	if _, ok := r.OwnerHost(long); ok {
		t.Error("it is an owner's host")
	}
}

// The database is away for a moment: what a person said is not lost in memory.
func TestAReportSurvivesAFailedWrite(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	r.repo.Fail = errors.New("gone")
	r.Report(bg, "acmebot.ai", "wrong", other)
	r.repo.Fail = nil

	if got := r.Overview().Open; len(got) != 1 {
		t.Errorf("%+v", got)
	}
}

// What another copy of the program wrote since this one read the database is
// taken in: a page that came, one that went, and an owner's no.
func TestWhatAnotherCopyWroteIsTakenIn(t *testing.T) {
	r := newRig(t)

	for _, h := range []string{"onebot.ai", "twobot.ai", "threebot.ai"} {
		r.net.Site(h, page200("Acme: AI for shops"))
	}

	r.submit("onebot.ai")
	r.submit("twobot.ai")
	r.pass(time.Minute)

	r.repo.Mu.Lock()
	r.repo.Sites[90] = store.Site{ID: 90, Host: "latebot.ai", CheckHost: "latebot.ai", Source: store.SiteOwn, Fit: FitTerms, State: uint8(Answering), StateSince: r.at, CreatedAt: r.at, OpenedOn: r.at}
	for id, v := range r.repo.Sites {
		if v.Host == "onebot.ai" {
			delete(r.repo.Sites, id)
		}
	}
	r.repo.Mu.Unlock()

	if err := r.repo.AddSiteNo(context.Background(), "threebot.ai", store.OptOutOwner, r.at); err != nil {
		t.Fatal(err)
	}

	r.catchUp(context.Background())

	for host, want := range map[string]bool{"latebot.ai": true, "twobot.ai": true, "onebot.ai": false} {
		if _, ok := r.Find(host); ok != want {
			t.Errorf("%s has a page: %v, want %v", host, ok, want)
		}
	}

	if !r.OwnerSaidNo("threebot.ai") {
		t.Error("the owner's no was not taken in")
	}
}
