package sites

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// A name that waited for the filter is not let past a limit by waiting.
func TestNamesThatWaitedKeepToTheLimits(t *testing.T) {
	r := newRig(t)
	r.silent = true

	held := 0

	for i := range 12 {
		h := fmt.Sprintf("bot%d.acmebot.ai", i)
		r.net.Site(h, page200("Acme AI"))

		if r.submit(h).Outcome == Held {
			held++
		}
	}

	if held != VisitorDay {
		t.Errorf("one visitor put %d names on the list, want %d", held, VisitorDay)
	}

	for i := range 40 {
		h := fmt.Sprintf("bot%d-shop.ai", i)
		r.net.Site(h, page200("AI"))
		r.submit(h, Visitor{Addr: fmt.Sprintf("198.51.100.%d", i)})
	}

	r.mu.Lock()
	r.silent = false
	r.mu.Unlock()

	inDomain := func() (n, all int) {
		for h := range r.repo.Sites {
			if strings.HasSuffix(r.repo.Sites[h].Host, ".acmebot.ai") {
				n++
			}
		}

		return n, len(r.repo.Sites)
	}

	r.pass(20 * time.Minute)

	for range 50 {
		r.tidy(bg, r.now())
		r.drain()
		r.pass(time.Minute)
	}

	if n, all := inDomain(); n > DomainHosts || all > SiteHour || all == 0 {
		t.Errorf("%d under one domain and %d in all started within an hour", n, all)
	}

	// The others have their turn later, in the order of their waiting.
	for range 5 * 24 {
		r.pass(time.Hour)
		r.tidy(bg, r.now())
		r.drain()
	}

	if _, all := inDomain(); all < 40 {
		t.Errorf("only %d of the names that waited got their page", all)
	}
}

func TestTheReviewListHasAnEnd(t *testing.T) {
	r := newRig(t)

	for i := range MaxOpen {
		r.review(bg, fmt.Sprintf("n%d.example.com", i), store.ReviewHeld, "name", r.now())
	}

	r.wants(r.submit("chatgtp.com"), FullSite)
}

// The writes of a change can be cut off by a stop, in any place.
func TestARestartInTheMiddleOfAnOutage(t *testing.T) {
	begin := func(t *testing.T) *rig {
		r := newRig(t)
		r.net.Site("acmebot.ai", page200("Acme AI"))
		r.wants(r.submit("acmebot.ai"), Started)
		r.net.Name("acmebot.ai")

		for range 3 {
			r.turn("acmebot.ai")
		}

		if len(r.events) != 1 {
			t.Fatalf("events %+v", r.events)
		}

		return r
	}

	open := func(r *rig) (n int) {
		for _, o := range r.repo.Outages {
			if o.EndedAt.IsZero() {
				n++
			}
		}

		return n
	}

	t.Run("the outage is written, the state is not, and nobody was told", func(t *testing.T) {
		r := begin(t)
		v := r.repo.Sites[1]
		v.State = uint8(Answering)
		r.repo.Sites[1] = v
		r.events = nil

		r.restart()

		if len(r.events) != 1 || r.events[0].Kind != SiteDown || r.events[0].OutageID != 1 {
			t.Fatalf("after the start: %+v", r.events)
		}

		for range 4 {
			r.turn("acmebot.ai")
		}

		if len(r.repo.Outages) != 1 || len(r.events) != 1 {
			t.Errorf("one time of trouble became %d, told %+v", len(r.repo.Outages), r.events)
		}

		r.net.Site("acmebot.ai", page200("Acme AI"))
		r.turn("acmebot.ai")
		r.turn("acmebot.ai")

		if open(r) != 0 || len(r.events) != 2 || r.events[1].Kind != SiteUp {
			t.Errorf("%d open, %+v", open(r), r.events)
		}
	})

	t.Run("long after, nobody is told again", func(t *testing.T) {
		r := begin(t)
		r.events = nil
		r.pass(time.Hour)
		r.restart()

		if len(r.events) != 0 {
			t.Errorf("%+v", r.events)
		}
	})

	t.Run("the end is written and was not told", func(t *testing.T) {
		r := begin(t)
		r.net.Site("acmebot.ai", page200("Acme AI"))
		r.turn("acmebot.ai")
		r.turn("acmebot.ai")
		r.events = r.events[:1]
		r.restart()

		if len(r.events) != 2 || r.events[1].Kind != SiteUp {
			t.Errorf("%+v", r.events)
		}
	})

	t.Run("the state says trouble and there is no outage", func(t *testing.T) {
		r := begin(t)
		delete(r.repo.Outages, 1)
		r.restart()

		if st := r.one("acmebot.ai"); st.h.State != Unknown {
			t.Errorf("state %v", st.h.State)
		}
	})

	t.Run("the database fails for a while", func(t *testing.T) {
		r := newRig(t)
		r.net.Site("acmebot.ai", page200("Acme AI"))
		r.wants(r.submit("acmebot.ai"), Started)
		r.net.Name("acmebot.ai")

		r.repo.Fail = errors.New("gone")
		for range 4 {
			r.turn("acmebot.ai")
		}

		r.repo.Fail = nil
		r.turn("acmebot.ai")

		if len(r.events) != 1 || r.events[0].Kind != SiteDown || open(r) != 1 {
			t.Fatalf("the beginning is lost: %+v", r.events)
		}

		r.net.Site("acmebot.ai", page200("Acme AI"))
		r.repo.Fail = errors.New("gone")
		r.turn("acmebot.ai")
		r.turn("acmebot.ai")

		r.repo.Fail = nil
		r.Flush(bg)

		if open(r) != 0 || len(r.events) != 2 {
			t.Errorf("the end is lost: %d open, %+v", open(r), r.events)
		}
	})
}

// The worst of a time of trouble outlives a restart: who asked only for major
// ones, and was told of it, is told that it is over.
func TestTheWorstOfAnOutageIsKept(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme: AI for shops"))
	says := r.statusDoc("status.acmebot.ai")
	r.wants(r.submit("acmebot.ai"), StartedPage)

	says("minor", "degraded_performance")
	r.turn("acmebot.ai")

	began := r.events[0].Since

	says("critical", "major_outage")
	r.turn("acmebot.ai")

	if ev := r.events[len(r.events)-1]; !ev.Worse || !ev.Since.Equal(began) {
		t.Errorf("it got worse, and the trouble is said to begin at %v, not %v", ev.Since, began)
	}

	says("minor", "degraded_performance")
	r.turn("acmebot.ai")
	r.Flush(bg)
	r.restart()

	says("none", "operational")
	r.turn("acmebot.ai")

	if ev := r.events[len(r.events)-1]; ev.Kind != SiteUp || ev.Worst != PageMajor || !ev.Since.Equal(began) {
		t.Errorf("%+v", ev)
	}
}

func TestAnOwnersStatusPageDuringAnOutage(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	r.net.Site("acmebot.ai", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })

	for range 3 {
		r.turn("acmebot.ai")
	}

	says := r.statusDoc("status.acmebot.ai")
	says("major", "partial_outage")

	if _, ok := r.OwnerStatusPage(bg, "acmebot.ai", "status.acmebot.ai"); !ok {
		t.Fatal("not read")
	}

	if n := len(r.events); n != 2 || r.events[1].Kind != SiteUnclear || !r.events[1].Switched || r.events[1].OutageID != r.events[0].OutageID {
		t.Fatalf("who was told of the failure is not told how it ended: %+v", r.events)
	}

	says("minor", "degraded_performance")
	r.turn("acmebot.ai")

	if len(r.events) != 2 {
		t.Errorf("an improvement is told as worse: %+v", r.events[2])
	}
}

// An owner's no holds for a name that waits in the queue.
func TestAnOwnersNoReachesTheQueue(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.silent = true
	r.wants(r.submit("acmebot.ai"), Held)

	r.OwnerStops(bg, "acmebot.ai")
	r.silent = false

	before := len(r.net.Asked())
	r.wants(r.work(bg, job{host: "acmebot.ai", system: true, reviewed: true}), OwnerNo)

	if len(r.net.Asked()) != before || len(r.repo.Sites) != 0 {
		t.Error("the website was asked, or started, after its owner said no")
	}
}

func TestANoToANameHoldsUnderAYesAboveIt(t *testing.T) {
	r := newRig(t)
	r.fits["zorbhost.com"] = true
	r.net.Site("bad.zorbhost.com", page200("Anything"))
	r.wants(r.submit("bad.zorbhost.com"), Started)
	r.Report(bg, "bad.zorbhost.com", "harmful", visitor)
	r.Remove(bg, "bad.zorbhost.com")
	r.wants(r.submit("bad.zorbhost.com"), SaidNo)

	// And one that looks like a known name waits, whatever it is under.
	r.wants(r.submit("chatgpt.zorbhost.com"), Held)
}

func TestAnAllowanceUnderANoSaysSo(t *testing.T) {
	r := newRig(t)
	r.OwnerStops(bg, "acmebot.ai")
	r.OwnerStops(bg, "app.acmebot.ai")

	if r.OwnerAllows(bg, "app.acmebot.ai") {
		t.Error("it is said to be free while the name above it says no")
	}

	if !r.OwnerAllows(bg, "acmebot.ai") {
		t.Error("it is not free")
	}

	r.repo.Fail = errors.New("gone")
	if r.OwnerStops(bg, "acmebot.ai") {
		t.Error("a no that is not saved is said to be")
	}
}

// What the page says of itself is what is done.
func TestThePageTellsItsRealPace(t *testing.T) {
	r := newRig(t)
	r.net.Site("acmebot.ai", page200("Acme AI"))
	r.wants(r.submit("acmebot.ai"), Started)
	r.net.Site("acmebot.ai", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	r.turn("acmebot.ai")

	if p, _, _ := r.Page(bg, "acmebot.ai"); p.Every != BusyEvery {
		t.Errorf("after one failure: %v", p.Every)
	}

	for r.one("acmebot.ai").h.State != NotAnswering || r.now().Sub(r.one("acmebot.ai").h.Since) < time.Hour {
		r.turn("acmebot.ai")
	}

	if p, _, _ := r.Page(bg, "acmebot.ai"); p.Every != 15*time.Minute || r.one("acmebot.ai").due.Sub(r.now()) != p.Every {
		t.Errorf("after an hour: %v", p.Every)
	}

	r.repo.Fail = errors.New("gone")
	r.pass(10 * time.Minute)

	if p, _, _ := r.Page(bg, "acmebot.ai"); !p.Watched.IsZero() {
		t.Error("the times of trouble could not be read, and the page says there were none")
	}
}

func TestTheFirstAnswerAfterAStartCounts(t *testing.T) {
	h := health{State: Unknown}
	if h.see(NoReading, time.Now(), true); h.State != TurnedAway {
		t.Errorf("own check: %v", h.State)
	}

	h = health{State: Unknown}
	if h.hear(PageUnread, time.Now(), true); h.State != PageUnread {
		t.Errorf("status page: %v", h.State)
	}
}

// The day's places are used up for everybody: signing in does not help, and
// nor does an hour.
func TestAFullDayIsSaidToBeOne(t *testing.T) {
	r := newRig(t)

	for i := range SiteDay {
		h := fmt.Sprintf("n%d.ai", i)
		r.sites[h] = &site{Site: store.Site{ID: uint32(100 + i), Host: h, CreatedAt: r.now()}}
	}

	r.wants(r.submit("acmebot.ai", Visitor{Addr: "203.0.113.9", SignedIn: true}), FullDay)
}

// MySQL quotes a value it refuses, and that can be a host.
func TestAnErrorOfTheDatabaseNamesNoSite(t *testing.T) {
	r := newRig(t)
	r.o.Errorf("sites: a new site could not be saved: %v", errors.New("Error 1062: Duplicate entry 'acmebot.ai' for key 'uq_sites'"))

	if got := strings.Join(r.logs, " "); strings.Contains(got, "acmebot") || !strings.Contains(got, "Duplicate entry") {
		t.Errorf("logged %q", got)
	}
}

// Only a few owners' proofs are read at one time, whoever asks.
func TestOnlyAFewProofsAreReadAtOnce(t *testing.T) {
	r := newRig(t)
	for range maxProofs {
		r.proofs <- struct{}{}
	}

	ctx, cancel := context.WithTimeout(bg, 20*time.Millisecond)
	defer cancel()

	before := len(r.net.Asked())
	if r.OwnedBy(ctx, "acmebot.ai", strings.Repeat("a", 32)) || len(r.net.Asked()) != before {
		t.Error("one more was read")
	}
}

// One visitor has one proof read at a time, and one network a few, so that a
// place stays free for others.
func TestOneVisitorReadsOneProofAtATime(t *testing.T) {
	r := newRig(t)

	done, ok := r.startProof("203.0.113.9")
	if !ok {
		t.Fatal("no place for the first")
	}

	before := len(r.net.Asked())
	if owned, busy := r.Prove(bg, "acmebot.ai", strings.Repeat("a", 32), "203.0.113.9"); owned || !busy || len(r.net.Asked()) != before {
		t.Errorf("a second proof of one visitor: owned %v, busy %v", owned, busy)
	}

	if _, busy := r.Prove(bg, "acmebot.ai", strings.Repeat("a", 32), "203.0.113.10"); busy {
		t.Error("another visitor was held up")
	}

	done()

	if _, busy := r.Prove(bg, "acmebot.ai", strings.Repeat("a", 32), "203.0.113.9"); busy {
		t.Error("the place was not given back")
	}

	for i := range NetworkShare {
		if _, ok := r.startProof(fmt.Sprintf("2001:db8:1:%x::1", i)); !ok {
			t.Fatal("no place within the network's share", i)
		}
	}

	if _, ok := r.startProof("2001:db8:1:ff::1"); ok || NetworkShare >= maxProofs {
		t.Error("one network can hold every place")
	}
}
