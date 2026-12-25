package sites

import (
	"fmt"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// shop is the n-th website of a test, one that fits or one that does not.
func (r *rig) shop(n int, fits bool) string {
	h := fmt.Sprintf("shop%d-example.com", n)

	if fits {
		r.net.Site(h, page200("Shop AI"))
	} else {
		r.net.Site(h, page200("Tulips"))
	}

	return h
}

func TestAVisitorHasFiveADayAndTenSignedIn(t *testing.T) {
	r := newRig(t)
	in := Visitor{Addr: visitor.Addr, SignedIn: true}
	n := 0
	next := func() string { n++; return r.shop(n, true) }

	for range VisitorDay {
		r.wants(r.submit(next()), Started)
	}

	r.wants(r.submit(next()), LimitDay)

	// Signing in adds to the same day: it does not start another.
	for range SignedInDay - VisitorDay {
		r.wants(r.submit(next(), in), Started)
	}

	r.wants(r.submit(next(), in), LimitDay)
	r.wants(r.submit(next()), LimitDay)

	// Nobody else is held up, and tomorrow is another day.
	r.wants(r.submit(next(), other), Started)
	r.pass(12 * time.Hour)
	r.wants(r.submit(next()), Started)
}

// One household, or one server, has a whole IPv6 network: that is one visitor.
func TestManyAddressesOfOneNetworkAreOneVisitor(t *testing.T) {
	r := newRig(t)

	for i := range VisitorDay {
		r.wants(r.submit(r.shop(i, true), Visitor{Addr: fmt.Sprintf("2001:db8:1:2:%x::%x", i+1, i+7)}), Started)
	}

	r.wants(r.submit(r.shop(10, true), Visitor{Addr: "2001:db8:1:2:ffff:ffff:ffff:ffff"}), LimitDay)
	r.wants(r.submit(r.shop(10, true), Visitor{Addr: "2001:db8:1:3::1"}), Started)

	for a, want := range map[string]string{
		"203.0.113.7": "203.0.113.7", "::ffff:203.0.113.7": "203.0.113.7", "2001:db8:1:2:3::4": "2001:db8:1:2::/64",
		"fe80::1%eth0": "fe80::/64", "no address": "no address", "": "",
	} {
		if got := VisitorAddr(a); got != want {
			t.Errorf("%q: %q, want %q", a, got, want)
		}
	}
}

// What a visitor asks for and does not get counts towards the hour too.
func TestAVisitorHasTwentyAsksAnHour(t *testing.T) {
	r := newRig(t)

	for i := range VisitorHour {
		r.wants(r.submit(r.shop(i, false)), DoesntFit)
	}

	before := len(r.net.Asked())
	r.wants(r.submit(r.shop(100, true)), LimitHour)

	if got, limited := r.Again(bg, "shop1-example.com", "is", visitor); !limited || got.Outcome != LimitHour {
		t.Errorf("a question is not counted: %+v", got)
	}

	if got := r.OwnerAdds(bg, "shop100-example.com", "", uses2, visitor); got.Outcome != LimitHour {
		t.Errorf("an owner is not counted: %+v", got)
	}

	if len(r.net.Asked()) != before {
		t.Error("a website was asked past the limit")
	}

	r.wants(r.submit(r.shop(100, true), other), Started)
	r.pass(time.Hour)
	r.wants(r.submit(r.shop(101, true)), Started)
}

// Adding and taking down again gives no place of the day back, with one name
// or with many.
func TestTakingDownGivesNoPlaceBack(t *testing.T) {
	for name, host := range map[string]func(r *rig, i int) string{
		"one name":   func(r *rig, _ int) string { return r.shop(0, true) },
		"many names": func(r *rig, i int) string { return r.shop(i, true) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)

			for i := range VisitorDay {
				h := host(r, i)

				if !r.TakeDown(bg, []string{r.add(h, visitor)}, h) {
					t.Fatalf("%d: not taken down", i)
				}

				r.pass(5 * time.Second)
			}

			if len(r.repo.Sites) != 0 {
				t.Fatalf("%d sites are left", len(r.repo.Sites))
			}

			r.wants(r.submit(host(r, VisitorDay)), LimitDay)

			if len(r.repo.Sites) != 0 {
				t.Error("one more was started")
			}
		})
	}
}

// A name that is held takes a place of the day too.
func TestAHeldNameTakesAPlaceOfTheDay(t *testing.T) {
	r := newRig(t)

	for i := range VisitorDay {
		r.wants(r.submit(fmt.Sprintf("chatgpt-shop%d.com", i)), Held)
	}

	r.wants(r.submit("chatgpt-shop99.com"), LimitDay)
	r.wants(r.submit(r.shop(1, true)), LimitDay)
}

func TestWhenEveryPlaceIsTaken(t *testing.T) {
	r := newRig(t)
	r.o.Max = 2

	r.wants(r.submit(r.shop(1, true)), Started)
	mine := r.add(r.shop(2, true), visitor)

	r.wants(r.submit(r.shop(3, true), other), FullSite)
	r.wants(r.submit(r.shop(3, true), Visitor{Addr: "198.51.100.78", SignedIn: true}), FullSite)

	if o := r.Overview(); o.Used != 100 || o.Max != 2 {
		t.Errorf("the review list says %d%% of %d", o.Used, o.Max)
	}

	// What a person found to fit has a place of its own, and a page that goes
	// makes room.
	r.wants(r.work(bg, job{host: r.shop(4, true), system: true, reviewed: true}), Started)
	r.o.Max = 3
	r.wants(r.submit(r.shop(3, true), other), FullSite)
	r.TakeDown(bg, []string{mine}, "shop2-example.com")
	r.wants(r.submit(r.shop(3, true), other), Started)

	if got := New(Options{Repo: r.repo}).o.Max; got != MaxSites {
		t.Errorf("unset, %d sites are kept", got)
	}
}

// Places are looked at again when a site starts: what filled up while a name
// waited counts.
func TestPlacesAreCountedWhenASiteStarts(t *testing.T) {
	r := newRig(t)
	r.o.Max = 1

	for i := range 3 {
		r.wants(r.Submit(bg, r.shop(i, true), Visitor{Addr: fmt.Sprintf("198.51.100.%d", i)}), Checking)
	}

	r.drain()

	if len(r.repo.Sites) != 1 {
		t.Errorf("%d sites started in one place", len(r.repo.Sites))
	}

	r = newRig(t)
	for i := range VisitorDay - 1 {
		r.wants(r.submit(r.shop(i, true)), Started)
	}

	for i := range VisitorQueue {
		r.wants(r.Submit(bg, r.shop(10+i, true), visitor), Checking)
	}

	r.drain()

	if len(r.repo.Sites) != VisitorDay {
		t.Errorf("one visitor started %d at once", len(r.repo.Sites))
	}
}

// One visitor has a few places in the queue at a time, and the network around
// them a few times as many.
func TestAVisitorHasAShareOfTheQueue(t *testing.T) {
	r := newRig(t)
	n := 0
	next := func() string { n++; return r.shop(n, true) }

	for range VisitorQueue {
		r.wants(r.Submit(bg, next(), visitor), Checking)
	}

	r.wants(r.Submit(bg, next(), visitor), LimitHour)
	r.wants(r.Submit(bg, next(), other), Checking)

	// One that is looked at now counts until its answer is there.
	j := <-r.queue
	r.wants(r.Submit(bg, next(), visitor), LimitHour)
	r.work(bg, j)
	r.wants(r.Submit(bg, next(), visitor), Checking)

	r.drain()

	if len(r.waiting) != 0 {
		t.Errorf("%d visitors still have a place", len(r.waiting))
	}

	r = newRig(t)

	for i := range VisitorQueue * NetworkShare {
		r.wants(r.Submit(bg, next(), Visitor{Addr: fmt.Sprintf("2001:db8:1:%x::1", i)}), Checking)
	}

	r.wants(r.Submit(bg, next(), Visitor{Addr: "2001:db8:1:ffff::1"}), LimitHour)
	r.wants(r.Submit(bg, next(), Visitor{Addr: "2001:db8:2::1"}), Checking)
}

// The networks of one IPv6 network of 48 bits share a limit of their own.
func TestAWideNetworkHasALimitOfItsOwn(t *testing.T) {
	addr := func(site, n int) string { return fmt.Sprintf("2001:db8:%x:%x::1", site, n) }

	var y tally

	for i := range VisitorDay * NetworkShare {
		if !y.take(Visitor{Addr: addr(1, i)}, t0) {
			t.Fatalf("place %d of the day was refused", i+1)
		}
	}

	if y.room(Visitor{Addr: addr(1, 99)}, t0) || y.take(Visitor{Addr: addr(1, 99)}, t0) {
		t.Error("the network has no limit for the day")
	}

	if !y.room(Visitor{Addr: addr(1, 99), SignedIn: true}, t0) || !y.room(Visitor{Addr: addr(2, 1)}, t0) || !y.room(visitor, t0) {
		t.Error("somebody else is held up")
	}

	// One visitor past their own limit takes nothing from the others.
	for range 10 * VisitorHour {
		y.try(addr(1, 1), t0)
	}

	for i := range VisitorHour * (NetworkShare - 1) {
		if !y.try(addr(1, 2+i), t0) {
			t.Fatalf("ask %d was refused", i+1)
		}
	}

	if y.try(addr(1, 0xffff), t0) {
		t.Error("the network has no limit for the hour")
	}

	if !y.try(addr(2, 1), t0) || !y.try(visitor.Addr, t0) {
		t.Error("another network was refused")
	}

	for a, want := range map[string]string{"203.0.113.7": "", "::ffff:203.0.113.7": "", "2001:db8:1:2:3::4": "2001:db8:1::/48", "no address": "", "": ""} {
		if got := networkAddr(a); got != want {
			t.Errorf("%q: %q, want %q", a, got, want)
		}
	}
}

// The last places of the day and of the hour are for owners.
func TestOwnersHaveTheLastPlaces(t *testing.T) {
	fill := func(r *rig, n int, at time.Time) {
		for i := range n {
			h := fmt.Sprintf("n%d.ai", i)
			r.sites[h] = &site{Site: store.Site{ID: uint32(1000 + i), Host: h, CreatedAt: at}}
		}
	}

	in := Visitor{Addr: "203.0.113.9", SignedIn: true}

	r := newRig(t)
	fill(r, SiteDay-SiteOwners, r.now().Add(-2*time.Hour))
	r.wants(r.submit(r.shop(1, true), in), FullDay)
	r.wants(r.submit(r.shop(1, true)), FullDay)

	for i := range SiteOwners {
		r.wants(r.owner(r.shop(10+i, false), "", uses2, Visitor{Addr: fmt.Sprintf("198.51.100.%d", i)}), Started)
	}

	r.pass(2 * time.Hour)
	r.wants(r.owner(r.shop(30, false), "", uses2, other), FullDay)

	r = newRig(t)
	fill(r, SiteHour, r.now())
	r.wants(r.submit(r.shop(1, true), in), FullHour)
	r.wants(r.owner(r.shop(1, false), "", uses2, other), Started)
}

// What one visitor is told about their own day is not another's answer.
func TestALimitIsTheVisitorsOwn(t *testing.T) {
	r := newRig(t)

	for i := range VisitorDay - 1 {
		r.wants(r.submit(r.shop(i, true)), Started)
	}

	r.wants(r.Submit(bg, r.shop(10, true), visitor), Checking)
	r.wants(r.Submit(bg, r.shop(11, true), visitor), Checking)
	r.drain()
	r.wants(r.Look("shop11-example.com"), LimitDay)
	r.wants(r.submit("shop11-example.com", other), Started)
}

// Asking for a look takes a place of the day, as a name that is held does.
func TestAskingForALookTakesAPlace(t *testing.T) {
	r := newRig(t)

	for i := range VisitorDay + 1 {
		r.wants(r.submit(r.shop(i, false)), DoesntFit)
	}

	for i := range VisitorDay {
		if got, limited := r.Again(bg, fmt.Sprintf("shop%d-example.com", i), "is", visitor); limited || got.Outcome != Held {
			t.Fatalf("%d: %+v", i, got)
		}
	}

	last := fmt.Sprintf("shop%d-example.com", VisitorDay)
	if got, limited := r.Again(bg, last, "is", visitor); !limited || got.Outcome != LimitDay {
		t.Errorf("one more was taken: %+v", got)
	}

	r.wants(r.submit(r.shop(50, true)), LimitDay)

	if len(r.repo.Reviews) != VisitorDay {
		t.Errorf("%d are on the list", len(r.repo.Reviews))
	}

	if got, limited := r.Again(bg, last, "is", other); limited || got.Outcome != Held {
		t.Errorf("another visitor is held up: %+v", got)
	}
}

// Under an ending that hands out names to anyone, each name is a site of its
// own, and all of them together have a share.
func TestASharedEndingHasItsShare(t *testing.T) {
	const ending = "vercel.app"

	r := newRig(t)

	for i := range DomainHosts + 1 {
		h := fmt.Sprintf("shop%d.%s", i, ending)
		r.net.Site(h, page200("AI"))
		r.wants(r.submit(h, Visitor{Addr: fmt.Sprintf("198.51.100.%d", i)}), Started)
	}

	fill := func(opened time.Time) {
		for i := range SuffixHosts {
			h := fmt.Sprintf("n%d.%s", i, ending)
			r.sites[h] = &site{Site: store.Site{ID: uint32(1000 + i), Host: h, CreatedAt: r.now().Add(-90 * 24 * time.Hour), OpenedOn: opened}}
		}
	}

	r.net.Site("more."+ending, page200("AI"))
	fill(r.now().Truncate(24 * time.Hour))
	r.wants(r.submit("more."+ending, other), FullDomain)

	// Another ending has room, and so has this one for an owner.
	r.net.Site("more.netlify.app", page200("AI"))
	r.wants(r.submit("more.netlify.app", other), Started)
	r.net.Site("mine."+ending, page200("AI"))
	r.wants(r.owner("mine."+ending, "", uses2, other), Started)

	// Pages that nobody opens keep nobody out.
	fill(r.now().Add(-20 * 24 * time.Hour))
	r.pass(resultFor + time.Minute)
	r.wants(r.submit("more."+ending, other), Started)
}

// Under a domain of its own, names have a share, and one its owner confirmed
// counts for good.
func TestAConfirmedNameKeepsItsPlaceUnderItsDomain(t *testing.T) {
	r := newRig(t)

	for i := range DomainHosts {
		h := fmt.Sprintf("s%d.acmebot.ai", i)
		r.net.Site(h, page200("AI"))
		r.wants(r.submit(h), Started)
	}

	r.Confirm(bg, "s0.acmebot.ai")
	r.net.Site("more.acmebot.ai", page200("AI"))
	r.wants(r.submit("more.acmebot.ai", other), FullDomain)

	r.pass(9 * 24 * time.Hour)
	r.wants(r.submit("more.acmebot.ai", other), Started)

	in := 0

	for _, st := range r.sites {
		if r.used(st, r.now()) {
			in++
		}
	}

	if in != 2 {
		t.Errorf("%d are counted, want the confirmed one and the new one", in)
	}
}
