package myservices_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/netguard"
)

// P5: the first check before a sign-in is a check like any other: the same
// addresses, a small share of each site, a number for all visitors together,
// and nothing of it is kept.
func TestP5TheFirstLookIsACheckLikeAnyOther(t *testing.T) {
	g := newRig(t)

	seen, err := g.m.Look(t.Context(), "MyApp.dev")
	if err != nil || !seen.Checked || seen.Address != "https://myapp.dev" || seen.Verdict != netguard.OK || seen.Code != 200 || seen.MS != 100 {
		t.Fatalf("a site that answers: %+v, %v", seen, err)
	}

	g.web.set(netguard.Answer{Code: 502, Took: time.Second})

	if seen, err = g.m.Look(t.Context(), "myapp.dev"); err != nil || seen.Verdict != netguard.Failed || seen.Code != 502 {
		t.Errorf("a site that fails: %+v, %v", seen, err)
	}

	asked := g.web.count()

	for _, bad := range []string{
		"", "http://myapp.dev", "https://127.0.0.1", "https://10.0.0.1/", "https://[::1]/", "localhost", "https://169.254.169.254/latest", "https://metadata.google.internal",
		"https://myapp.dev:8080", "https://me:pw@myapp.dev", "https://myapp.dev/?key=1", "https://opensi.health/", "https://nowhere.dev/",
	} {
		if _, err := g.m.Look(t.Context(), bad); err == nil {
			t.Errorf("%q was taken", bad)
		} else if strings.Contains(err.Error(), "dial") {
			t.Errorf("%q: %v", bad, err)
		}
	}

	g.repo.Set(func() { g.repo.Outs = append(g.repo.Outs, "leave-us.dev") })

	if _, err := g.m.Look(t.Context(), "www.leave-us.dev"); !errors.Is(err, myservices.ErrOwnerRefused) {
		t.Errorf("an owner who said no: %v", err)
	}

	if n := g.web.count(); n != asked {
		t.Errorf("%d of the refused addresses were opened", n-asked)
	}

	// One site gets a few a minute from all visitors together.
	g.now = g.now.Add(2 * time.Minute)
	asked = g.web.count()

	for i := range 20 {
		if _, err := g.m.Look(t.Context(), fmt.Sprintf("h%d.victim.com", i)); err != nil {
			t.Fatal(err)
		}
	}

	if n := g.web.count() - asked; n != myservices.LooksPerDomain {
		t.Errorf("%d looks at one site in a minute, want %d", n, myservices.LooksPerDomain)
	}

	// And however many look, the checks of the team that watches it go on.
	watcher := newRig(t)
	watcher.add(1, "free", "one", 5*time.Minute)
	watcher.tick()

	watcher.web.asked = nil

	for range 30 {
		for range 10 {
			if _, err := watcher.m.Look(t.Context(), "one.example.com"); err != nil {
				t.Fatal(err)
			}
		}

		watcher.pass(time.Minute)
	}

	own := 0

	for _, a := range watcher.web.asked {
		if strings.HasSuffix(a, "/health") {
			own++
		}
	}

	if own != 6 {
		t.Errorf("%d checks of the team's own in half an hour of looks, want 6", own)
	}

	// All visitors together have a number too, and the teams' checks keep
	// going beside them.
	g.now = g.now.Add(2 * time.Minute)
	asked = g.web.count()

	for i := range 2 * myservices.LooksPerMinute {
		if seen, err = g.m.Look(t.Context(), fmt.Sprintf("site%d.dev", i)); err != nil {
			t.Fatal(err)
		}
	}

	if n := g.web.count() - asked; n != myservices.LooksPerMinute || seen.Checked {
		t.Errorf("%d looks in a minute, want %d; the last says checked=%v", n, myservices.LooksPerMinute, seen.Checked)
	}

	if len(g.repo.Rows) != 0 || len(g.alerts) != 0 {
		t.Errorf("a look left %d services and %d alerts behind", len(g.repo.Rows), len(g.alerts))
	}

	for _, l := range g.log.lines {
		if strings.Contains(l, "myapp") || strings.Contains(l, "victim") {
			t.Errorf("a log line names what was looked at: %q", l)
		}
	}
}

// Our own website is refused with the reason and with what to do instead,
// wherever it is typed, and is not opened.
func TestOurOwnWebsiteIsRefusedWithAReason(t *testing.T) {
	g := newRig(t)

	_, look := g.m.Look(t.Context(), "https://opensi.health")
	_, add := g.m.Add(t.Context(), 1, "pro", myservices.Input{Name: "OpenSI Health", Address: "https://opensi.health"})

	for name, err := range map[string]error{"Look": look, "Add": add} {
		if !errors.Is(err, myservices.ErrOurs) || !strings.Contains(err.Error(), "while it is down, our alerts may not go out") || !strings.Contains(err.Error(), "another website or API") {
			t.Errorf("%s: %v", name, err)
		}
	}

	if n := g.web.count(); n != 0 {
		t.Errorf("our own website was opened %d times", n)
	}
}
