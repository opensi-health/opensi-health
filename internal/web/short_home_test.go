package web

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

// Every open incident is on the home page: in the list of problems, or under
// it when its provider shows no problem now, or no status at all. The page
// never says "None" beside one.
func TestTheHomePageNamesEveryOpenIncident(t *testing.T) {
	w, _ := site(t)
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	name := func(id uint64, service uint32, slug, title string) *incident.Incident {
		inc := &incident.Incident{ID: id, ServiceID: service, Service: slug, ServiceName: strings.ToUpper(slug[:1]) + slug[1:], Severity: status.Partial, StartedAt: now.Add(-40 * time.Minute)}
		inc.Detail.Source, inc.Detail.OfficialTitle = incident.SourceOfficial, title

		return inc
	}

	for _, st := range []status.Status{status.Operational, status.NoData, status.Major} {
		inc := name(41, 1, "alpha", "Chat is failing")
		s := &engine.Snapshot{Services: []*engine.Service{numbered(1, "alpha", st), numbered(2, "beta", status.Operational)}, Incidents: []*incident.Incident{inc}}
		s.Services[0].Open = inc

		body := renderBoard(t, w, boardFor(s, now, func(uint32) engine.InterestCount { return engine.InterestCount{} }))
		if n := strings.Count(body, `href="/incidents/41"`); n != 1 {
			t.Errorf("alpha is %s: its open incident is linked %d times, want once\n%s", st.Label(), n, body)
		}

		mustHave(t, st.Label(), body, "Chat is failing", "40 min", "Times are as the provider posted them, unless a row says otherwise.")
		mustLack(t, st.Label(), body, "None right now")
	}

	// A recovering one is on the line under the list, and there only.
	inc := name(42, 1, "alpha", "Chat is failing")
	inc.Detail.RecoveringSince = now.Add(-5 * time.Minute)
	s := &engine.Snapshot{Services: []*engine.Service{numbered(1, "alpha", status.Operational)}, Incidents: []*incident.Incident{inc}}

	b := boardFor(s, now, func(uint32) engine.InterestCount { return engine.InterestCount{} })
	if inc.Recovering() && (len(b.Still) != 0 || len(b.Earlier) != 1) {
		t.Errorf("recovering: %d rows and %d names, want 0 and 1", len(b.Still), len(b.Earlier))
	}
}

// Each open incident is linked once, whatever else is open: a second one of a
// provider that is down, one of another product, two that recover together,
// and one while no status could be read.
func TestNoOpenIncidentIsLeftOutOfTheBoard(t *testing.T) {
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

	for name, tc := range map[string]struct {
		st     status.Status
		own    []*incident.Incident
		others []*incident.Incident
		has    []string
	}{
		"two open, provider down":         {status.Major, []*incident.Incident{open(41, false, false), open(42, false, false)}, nil, []string{"Other open incidents"}},
		"a recovering one, provider down": {status.Major, []*incident.Incident{open(41, false, false), open(42, true, false)}, nil, []string{">Recovering<"}},
		"another product":                 {status.Operational, nil, []*incident.Incident{open(41, false, true)}, []string{"No provider’s status shows a problem right now."}},
		"two recovering":                  {status.Operational, []*incident.Incident{open(41, true, false), open(42, true, false)}, nil, []string{"Recovering, or ended"}},
		"one recovering, one not":         {status.Operational, []*incident.Incident{open(41, true, false), open(42, false, false)}, nil, []string{">Recovering<", ">Incident open<"}},
		"nothing read, one open":          {status.NoData, []*incident.Incident{open(41, false, false)}, nil, []string{"We have no status to show right now."}},
		"nothing read, one recovering":    {status.NoData, []*incident.Incident{open(41, true, false)}, nil, []string{">Recovering<"}},
	} {
		v := numbered(1, "alpha", tc.st)
		if len(tc.own) > 0 {
			v.Open, v.AlsoOpen = tc.own[0], tc.own[1:]
		}

		s := &engine.Snapshot{Services: []*engine.Service{v}, Incidents: tc.own, Others: tc.others}

		b := boardFor(s, now, func(uint32) engine.InterestCount { return engine.InterestCount{} })
		if !b.Shown() {
			t.Errorf("%s: the board is not shown", name)
		}

		body := renderBoard(t, w, b)
		mustHave(t, name, body, tc.has...)
		mustLack(t, name, body, "None right now")

		for _, inc := range append(append([]*incident.Incident(nil), tc.own...), tc.others...) {
			if n := strings.Count(body, fmt.Sprintf(`href="/incidents/%d"`, inc.ID)); n != 1 {
				t.Errorf("%s: incident %d is linked %d times, want once", name, inc.ID, n)
			}
		}
	}

	// More than fit are counted, with a link to the list that has them all.
	v := numbered(1, "alpha", status.Operational)
	s := &engine.Snapshot{Services: []*engine.Service{v}}

	for i := range stillMax + 2 {
		s.Incidents = append(s.Incidents, open(uint64(50+i), false, false))
	}

	body := renderBoard(t, w, boardFor(s, now, func(uint32) engine.InterestCount { return engine.InterestCount{} }))
	mustHave(t, "many open", body, `<a id="still-more" href="/incidents" class="go">2 more open →</a>`)
}

// A row about an incident of a shared page says that the product is not
// known (I26).
func TestAProblemRowSaysTheProductIsNotKnown(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	inc := &incident.Incident{ID: 5, ServiceID: 1, Service: "alpha", ServiceName: "Alpha", StartedAt: now.Add(-time.Hour)}
	inc.Detail.ByPage = true

	v := numbered(1, "alpha", status.Major)
	v.Open = inc

	if got := downRowOf(tile{V: v}, now).Note; !strings.Contains(got, byPageNote) {
		t.Errorf("the row says %q, want %q in it", got, byPageNote)
	}
}

// The line of what ended names five, and says how many more there are.
func TestTheLineOfEndedIncidentsSaysHowManyMore(t *testing.T) {
	w, _ := site(t)
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	s := &engine.Snapshot{}

	for i := range uint32(7) {
		slug := fmt.Sprintf("s%d", i)
		s.Services = append(s.Services, numbered(i+1, slug, status.Operational))
		s.Incidents = append(s.Incidents, &incident.Incident{ID: uint64(i + 1), ServiceID: i + 1, Service: slug, StartedAt: now.Add(-3 * time.Hour), ResolvedAt: now.Add(-time.Hour)})
	}

	line := boardPart(renderBoard(t, w, boardFor(s, now, func(uint32) engine.InterestCount { return engine.InterestCount{} })), "earlier")
	mustHave(t, "the line", line, "and 2 more →")

	if n := strings.Count(line, `href="/incidents/`); n != earlierMax {
		t.Errorf("%d names, want %d", n, earlierMax)
	}
}

// Where every model is called through a gateway there is no ranking: the
// cards of what we measure still have their page, and the footer its link.
func TestTheCardsHaveAPageWithoutARanking(t *testing.T) {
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
	w, _ := site(t)
	body := do(t, w.static_("methodology"), in{}).body

	now, plan := strings.Index(body, "<p>Right now: "), strings.Index(body, "<h3>Planned</h3>")
	if now < 0 || plan >= 0 && now > plan {
		t.Errorf("the cadence is at %d, the plan at %d", now, plan)
	}
}
