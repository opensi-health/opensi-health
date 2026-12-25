package web

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Every open incident that no status shows a problem from is counted once: a
// second one of a provider that is down, one of another product, one that
// recovers, and one of a service whose status could not be read. With no
// provider down the line of now says how many, and links to them: it never
// says that there is no problem and leaves an open incident out.
func TestNoOpenIncidentIsLeftOutOfTheCount(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

	open := func(id uint64, recovering, other bool) *incident.Incident {
		inc := &incident.Incident{ID: id, ServiceID: 1, Service: "alpha", ServiceName: "Alpha", Severity: status.Partial, StartedAt: now.Add(-40 * time.Minute)}
		inc.Detail.Source, inc.Detail.OfficialTitle = incident.SourceOfficial, fmt.Sprintf("Problem %d", id)

		if recovering {
			inc.Detail.RecoveringSince = now.Add(-5 * time.Minute)
		}

		if other {
			inc.Detail.Other = "Alpha"
		}

		return inc
	}

	type incs = []*incident.Incident

	for name, tc := range map[string]struct {
		st          status.Status
		own, others incs
		want        int
	}{
		"one open, provider down":         {status.Major, incs{open(41, false, false)}, nil, 0},
		"two open, provider down":         {status.Major, incs{open(41, false, false), open(42, false, false)}, nil, 1},
		"a recovering one, provider down": {status.Major, incs{open(41, false, false), open(42, true, false)}, nil, 1},
		"one open, status fine":           {status.Operational, incs{open(41, false, false)}, nil, 1},
		"another product":                 {status.Operational, nil, incs{open(41, false, true)}, 1},
		"one recovering":                  {status.Operational, incs{open(41, true, false)}, nil, 1},
		"two recovering":                  {status.Operational, incs{open(41, true, false), open(42, true, false)}, nil, 2},
		"one recovering, one not":         {status.Operational, incs{open(41, true, false), open(42, false, false)}, nil, 2},
		"nothing read, one open":          {status.NoData, incs{open(41, false, false)}, nil, 1},
		"nothing read, one recovering":    {status.NoData, incs{open(41, true, false)}, nil, 1},
	} {
		v := numbered(1, "alpha", tc.st)
		if len(tc.own) > 0 {
			v.Open, v.AlsoOpen = tc.own[0], tc.own[1:]
		}

		s := &engine.Snapshot{Services: []*engine.Service{v, numbered(2, "beta", status.Operational)}, Incidents: tc.own, Others: tc.others, Totals: engine.Totals{Monitored: 2}}

		b := boardFor(s, now, func(uint32) engine.InterestCount { return engine.InterestCount{} })
		if b.StillAll != tc.want {
			t.Errorf("%s: %d further open incidents, want %d", name, b.StillAll, tc.want)
		}

		l := nowOf(s, w.hero(s, now), b, now)

		if tc.st.Bad() {
			if len(l.Named) != 1 || l.Named[0].URL != "/incidents/41" {
				t.Errorf("%s: the line names %+v, want the provider with its incident", name, l.Named)
			}

			continue
		}

		// Where each of them is just ending, the line says that.
		want := Count(tc.want, "open incident", "open incidents")
		if !slices.ContainsFunc(append(tc.own, tc.others...), func(inc *incident.Incident) bool { return !inc.Recovering() }) {
			want = Count(tc.want, "incident just ending", "incidents just ending")
		}

		if l.Rest != want || l.RestURL != "/incidents" {
			t.Errorf("%s: beside the line stands %q (%s), want %q", name, l.Rest, l.RestURL, want)
		}
	}
}

// Where every model is called through a gateway there is no ranking: the
// cards of what we measure still have their page, and the footer its link.
func TestTheCardsHaveAPageWithoutARanking(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{real: true})
	for _, s := range []*engine.Snapshot{w.Engine.Snapshot(), w.Engine.Snapshot().Public()} {
		s.Fastest = nil
	}

	uncached(w)

	res := do(t, w.fastest, in{})
	if res.code != 200 {
		t.Fatalf("HTTP %d", res.code)
	}

	mustHave(t, "the page", res.body, `id="measured"`, "There is no ranking right now", `name="robots" content="noindex`)
	mustLack(t, "the page", res.body, "Ranking from", "Fastest LLM API right now</h1>")
	mustHave(t, "the footer", do(t, w.home, in{}).body, `<a href="/fastest-llm-api">Measured now</a>`)
}

// What runs now is not said under "Planned".
func TestTheMethodologySaysTheCadenceBeforeThePlan(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	body := do(t, w.static_("methodology"), in{}).body

	now, plan := strings.Index(body, "<p>Right now: "), strings.Index(body, "<h3>Planned</h3>")
	if now < 0 || plan >= 0 && now > plan {
		t.Errorf("the cadence is at %d, the plan at %d", now, plan)
	}
}
