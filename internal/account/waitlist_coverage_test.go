package account

import (
	"context"
	"strings"
	"testing"
)

// watching knows two services: OpenAI, which has a status, and Midjourney,
// which we have no source of a status for.
func watching(d *Deps) {
	d.Services = func(slug string) (uint32, string, bool) {
		switch slug {
		case "openai":
			return 7, "OpenAI", true
		case "midjourney":
			return 9, "Midjourney", true
		}

		return 0, "", false
	}
	d.Unwatched = func(slug string) bool { return slug == "midjourney" }
}

// "Tell me when Midjourney is watched" is a list for coverage, not for the
// alerts feature: the address is taken while alerts are coming soon and when
// they are live, on the alerts list, with the service. The answer promises
// what will be sent, and no alert for a service with no status.
func TestWaitlistTakesAnAddressForAServiceWeDoNotWatch(t *testing.T) {
	for name, change := range map[string]func(*Deps){
		"alerts coming soon": func(d *Deps) { nothing(d); watching(d) },
		"alerts live":        watching,
	} {
		t.Run(name, func(t *testing.T) {
			r := newLaunchRig(t, change)

			if live := r.h.Waitlist.caps.Live(FeatureAlerts); live != (name == "alerts live") {
				t.Fatalf("fixture: alerts live %v", live)
			}

			out, _, err := r.joinAbout("ada@example.com", "midjourney", true)
			if err != nil {
				t.Fatalf("join: %v", err)
			}

			body := bodyOf(out)
			if !strings.Contains(body, "You are on the list for Midjourney. We will send one email when we watch it, and nothing else.") {
				t.Errorf("the answer is %q", body)
			}

			for _, never := range []string{"alerts", "badge", "goes down"} {
				if strings.Contains(body, never) {
					t.Errorf("the answer says %q of a service we do not watch: %q", never, body)
				}
			}

			rows := r.repo.waitlist()
			if len(rows) != 1 || rows[0].Service != "midjourney" || rows[0].Feature != FeatureAlerts || rows[0].Email != "ada@example.com" {
				t.Fatalf("rows = %+v; want one on the alerts list about midjourney", rows)
			}

			// The plain form is answered with the same thanks, as a page.
			out, _, err = r.joinAbout("bo@example.com", "midjourney", false)
			if err != nil || bodyOf(out) != "redirect /waitlist?joined=alerts&service=midjourney" {
				t.Errorf("the plain form: %v, %v", bodyOf(out), err)
			}
		})
	}

	// A service we watch keeps the rule: with alerts live there is nothing
	// to wait for, and nothing is stored.
	r := newLaunchRig(t, watching)

	if out, _, err := r.joinAbout("cy@example.com", "openai", false); err != nil || len(r.repo.waitlist()) != 0 || !strings.HasPrefix(bodyOf(out), "redirect ") {
		t.Errorf("a join about a watched service with alerts live: %v, %v, %d rows", bodyOf(out), err, len(r.repo.waitlist()))
	}
}

// Alerts go live: the notice goes to the rows that can use them. A row about
// a service we do not watch waits, and gets its one mail once we watch it.
func TestNoticeWaitsForAServiceWeDoNotWatch(t *testing.T) {
	r := newNoticeRig(mailOn)
	watched := false

	service := func() *Waitlist {
		w := r.service()
		w.services = func(slug string) (uint32, string, bool) {
			return 1, slug, slug == "midjourney" || slug == "openai"
		}
		w.unwatched = func(slug string) bool { return slug == "midjourney" && !watched }

		return w
	}

	for email, about := range map[string]string{"ada@example.com": "midjourney", "bo@example.com": "openai", "cy@example.com": ""} {
		if err := r.repo.InsertWaitlist(context.Background(), email, FeatureAlerts, "/status/{id}", about, true, r.clk.now()); err != nil {
			t.Fatal(err)
		}
	}

	sent, err := service().Notify(context.Background(), nil)
	if err != nil || sent != 2 || r.claimed() != 0 {
		t.Fatalf("first run: sent %d (%v), %d claimed; want the two rows that can use alerts", sent, err, r.claimed())
	}

	for _, row := range r.repo.waitlist() {
		if got := !row.NotifiedAt.IsZero(); got != (row.Service != "midjourney") {
			t.Errorf("the row about %q was notified: %v", row.Service, got)
		}
	}

	// Still not watched: still nothing, however often the job runs.
	for range 3 {
		if sent, _ := service().Notify(context.Background(), nil); sent != 0 {
			t.Fatalf("a run mailed the row of a service we do not watch")
		}
	}

	watched = true

	if sent, _ := service().Notify(context.Background(), nil); sent != 1 || r.notified() != 3 {
		t.Errorf("after the service is watched: sent %d, %d notified; want its one mail", sent, r.notified())
	}
}
