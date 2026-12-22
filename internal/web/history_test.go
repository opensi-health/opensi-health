package web

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/status"
)

var (
	historyCard = regexp.MustCompile(`(?s)<section id="(uptime|status-by-day)"[^>]*>.*?</section>`)
	historyBar  = regexp.MustCompile(`<span data-tip="([^"]*)" class="tip [^"]*\bbar-([a-z-]+)"></span>`)
)

// historyIn is the history card of a status page: its heading, and each bar as
// "status|tooltip". It is fatal when the page has no card, or two.
func historyIn(t *testing.T, path, body string) (card, heading string, bars []string) {
	t.Helper()

	cards := historyCard.FindAllString(body, -1)
	if len(cards) != 1 {
		t.Fatalf("%s has %d history cards, want 1", path, len(cards))
	}

	card = cards[0]
	heading = strings.TrimSpace(meta(card, `(?s)<h2 class="h2">(.*?)</h2>`))

	for _, m := range historyBar.FindAllStringSubmatch(card, -1) {
		bars = append(bars, m[2]+"|"+meta(m[0], `data-tip="([^"]*)"`))
	}

	if len(bars) == 0 {
		t.Fatalf("%s: the history card has no bar", path)
	}

	return card, heading, bars
}

// officialOnly reports whether a service is known through its official
// status page alone: nothing of ours behind its status, no day of data.
func officialOnly(v *engine.Service) bool {
	return v.Status != status.NoData && v.Source == engine.SourceOfficial && measuredHow(v) == howNone && len(KnownDays(v.Days)) == 0
}

// The bars of a provider we do not measure are made from its incidents: a
// day is as bad as the worst incident that touched it, and a day without one
// is operational. The tooltip says what the bar stands on.
func TestStatusDaysAreTheWorstIncidentOfEachDay(t *testing.T) {
	now := time.Date(2026, 10, 7, 9, 30, 0, 0, time.UTC)
	day := func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }

	v := svc("openai", "OpenAI", "", catalog.CatLLM, status.Degraded)
	v.Def.ID = 2

	incs := []*incident.Incident{
		// Open since 08:00 today: it counts through today.
		{ID: 5, ServiceID: 2, Severity: status.Degraded, StartedAt: day(7).Add(8 * time.Hour)},
		// Two on the 6th: the day is as bad as the worse one, and the time is the sum.
		{ID: 4, ServiceID: 2, Severity: status.Major, StartedAt: day(6).Add(20 * time.Hour), ResolvedAt: day(6).Add(20*time.Hour + 10*time.Minute)},
		{ID: 3, ServiceID: 2, Severity: status.Degraded, StartedAt: day(6).Add(3 * time.Hour), ResolvedAt: day(6).Add(3*time.Hour + 19*time.Minute)},
		// From 23:00 on the 2nd to 01:30 on the 4th: three days, the 3rd whole.
		{ID: 2, ServiceID: 2, Severity: status.Partial, StartedAt: day(2).Add(23 * time.Hour), ResolvedAt: day(4).Add(90 * time.Minute)},
		// Another provider's incident is not this one's.
		{ID: 1, ServiceID: 9, Severity: status.Major, StartedAt: day(5).Add(time.Hour), ResolvedAt: day(5).Add(2 * time.Hour)},
	}

	var got []string
	for _, d := range statusDays(v, incs, day(1).Add(14*time.Hour), now) {
		got = append(got, d.Date.Format("2006-01-02")+"|"+d.Status.Slug()+"|"+d.Tip)
	}

	want := []string{
		"2026-10-01|operational|1 Oct: no incident reported by the official status page",
		"2026-10-02|partial-outage|2 Oct: partial outage for 1 h, from the official status page",
		"2026-10-03|partial-outage|3 Oct: partial outage all day, from the official status page",
		"2026-10-04|partial-outage|4 Oct: partial outage for 1 h 30 min, from the official status page",
		"2026-10-05|operational|5 Oct: no incident reported by the official status page",
		"2026-10-06|major-outage|6 Oct: major outage for 29 min, from the official status page",
		"2026-10-07|degraded|7 Oct: degraded for 1 h 30 min, from the official status page",
	}

	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("bars:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// With nothing held before today there is one bar: today's.
	if one := statusDays(v, nil, time.Time{}, now); len(one) != 1 || !one[0].Date.Equal(day(7)) || one[0].Status != status.Operational {
		t.Errorf("with no first day: %+v, want one operational bar for today", one)
	}

	// The strip is never longer than the history the site keeps.
	long := statusDays(v, nil, now.AddDate(-1, 0, 0), now)
	if len(long) != engine.DaySlots || !long[len(long)-1].Date.Equal(day(7)) {
		t.Errorf("a year of watching gives %d bars, want %d ending today", len(long), engine.DaySlots)
	}

	// A status of ours whose first day of data has not arrived yet: the bar
	// does not put our word in the provider's mouth.
	ours := svc("groq", "Groq", "", catalog.CatLLM, status.Operational)
	ours.Source, ours.Measured = engine.SourceMeasured, status.Operational

	if one := statusDays(ours, nil, now, now); len(one) != 1 || one[0].Tip != "7 Oct: no incident recorded by our checks" {
		t.Errorf("a measured service with no day of data yet: %+v", one)
	}

	// A bar of a provider we do not measure carries a status, not a number.
	if _, has := reflect.TypeOf(dayBar{}).FieldByName("Uptime"); has {
		t.Errorf("a status bar has an uptime field")
	}
}

// Every status page of a service with a status has the history card, in the
// same place, with the same legend. Its heading says what the bars are: a
// status for each day, whether the days are ours or the provider's page's.
func TestEveryStatusPageHasTheHistoryCard(t *testing.T) {
	w, now := seoSiteFrom(t, fixture{unmeasured: []string{"openai"}})
	s := w.Engine.Snapshot().Public()

	seen := map[string]int{}

	for _, v := range s.Services {
		if !present(v) || v.Status == status.NoData {
			continue
		}

		path := "/status/" + v.Def.Slug
		body := page(t, w, path)
		card, heading, bars := historyIn(t, path, body)

		what, kind := "Status by day", "ours"

		n := len(KnownDays(v.Days))

		if officialOnly(v) {
			kind = "official"
			n = int(now.Truncate(24*time.Hour).Sub(watchedSince(s).Truncate(24*time.Hour))/(24*time.Hour)) + 1
		}

		seen[kind]++

		if want := what + " · " + DaySpan(n); heading != want || len(bars) != n {
			t.Errorf("%s: the card is headed %q with %d bars, want %q with %d", path, heading, len(bars), want, n)
		}

		for _, label := range []string{">Operational<", ">Degraded<", ">Partial outage<", ">Major outage<"} {
			if strings.Count(card, label) != 1 {
				t.Errorf("%s: the card's legend lacks %s", path, label)
			}
		}

		// The same place on every page: under the in-page nav, which links
		// to it, and above the list of outages.
		nav, at, outages := strings.Index(body, `<nav aria-label="On this page"`), strings.Index(body, card), strings.Index(body, `id="outages"`)
		if nav < 0 || nav > at || at > outages {
			t.Errorf("%s: the card is at %d, the nav at %d and the outages at %d", path, at, nav, outages)
		}

		id := meta(card, `<section id="([^"]*)"`)
		if !strings.Contains(meta(body, `(?s)<nav aria-label="On this page"[^>]*>(.*?)</nav>`), `<a href="#`+id+`" class="chip">`+what+`</a>`) {
			t.Errorf("%s: the in-page nav has no %q link to #%s", path, what, id)
		}

		if strings.Contains(card, `title="`) || !strings.Contains(card, `aria-label="`+what+`, day by day, over `+DaySpan(n)+`"`) {
			t.Errorf("%s: the strip is not labelled %q, or has a title attribute", path, what+", day by day")
		}
	}

	for _, kind := range []string{"ours", "official"} {
		if seen[kind] == 0 {
			t.Fatalf("the fixture has no %q page: %v", kind, seen)
		}
	}
}

// A provider known through its official status page only has a bar for each
// day since we started watching, coloured by its incidents. The card states
// no uptime, and nothing is written into the engine's own days.
func TestAnOfficialOnlyProviderShowsItsStatusByDay(t *testing.T) {
	w, now := seoSiteFrom(t, fixture{unmeasured: []string{"openai"}})
	s := w.Engine.Snapshot().Public()

	v := s.Service("openai")
	if !present(v) || !officialOnly(v) {
		t.Fatalf("the fixture's OpenAI is not known through its official page alone: %+v", v)
	}

	since := watchedSince(s)
	n := int(now.Truncate(24*time.Hour).Sub(since.Truncate(24*time.Hour))/(24*time.Hour)) + 1

	if n < 30 || !sinceFor(s, v).Equal(since) {
		t.Fatalf("watched since %s (%d days), the service since %s: the test needs a history, one first day", since, n, sinceFor(s, v))
	}

	body := page(t, w, "/status/openai")
	card, heading, bars := historyIn(t, "/status/openai", body)

	if heading != fmt.Sprintf("Status by day · %d days", n) {
		t.Errorf("the card is headed %q", heading)
	}

	// The three incidents of the fixture, each on its day; every other day
	// is operational and says that the provider's page reported nothing.
	want := map[string]string{
		"19 Aug": "partial-outage|19 Aug: partial outage for 45 min, from the official status page",
		"12 Sep": "major-outage|12 Sep: major outage for 1 h 35 min, from the official status page",
		"27 Sep": "degraded|27 Sep: degraded for 20 min, from the official status page",
	}

	for i, bar := range bars {
		day := since.Truncate(24*time.Hour).AddDate(0, 0, i).Format("2 Jan")

		expect := "operational|" + day + ": no incident reported by the official status page"
		if w, ok := want[day]; ok {
			expect = w

			delete(want, day)
		}

		if bar != expect {
			t.Errorf("bar %d is %q, want %q", i, bar, expect)
		}
	}

	if len(want) != 0 {
		t.Errorf("no bar for %v", want)
	}

	// A status, never a number: no percentage on the card, no uptime tile.
	text := visible(card)
	if strings.Contains(text, "%") || strings.Contains(text, "Uptime") || strings.Contains(card, "Uptime by month") {
		t.Errorf("the card of a provider we do not measure speaks of uptime: %s", strings.Join(strings.Fields(text), " "))
	}

	if regexp.MustCompile(`Uptime · \d`).MatchString(visible(body)) {
		t.Errorf("/status/openai shows an uptime figure for a provider we do not measure")
	}

	if after := w.Engine.Snapshot().Public().Service("openai"); len(KnownDays(after.Days)) != 0 || after.Has90d || after.HasUptime {
		t.Errorf("the engine holds days or an uptime for a provider we do not measure: %+v", after.Trend)
	}

	// The page of a named alias is the provider's page: the same card.
	alias, _, _ := historyIn(t, "/status/chatgpt", page(t, w, "/status/chatgpt"))
	if alias != card {
		t.Errorf("/status/chatgpt does not show the card of /status/openai")
	}
}

// The outage history agrees with the status page: a provider we know through
// its official page gets a page of its own once it was watched for long
// enough, as a measured one does, and a span that is the time we watched.
func TestOutagesPageOfAnOfficialOnlyProvider(t *testing.T) {
	w, now := seoSiteFrom(t, fixture{unmeasured: []string{"openai"}})
	s := w.Engine.Snapshot().Public()

	var quiet *engine.Service

	for _, v := range s.Services {
		if officialOnly(v) && len(v.Recent) == 0 && v.Def.Slug != "openai" {
			quiet = v
		}
	}

	if quiet == nil {
		t.Fatal("the fixture has no provider known through its official page with no incident")
	}

	n := len(statusDays(quiet, s.Incidents, sinceFor(s, quiet), now))
	if n < outageMinDays {
		t.Fatalf("the fixture watched for %d days: too few for the page", n)
	}

	text := strings.Join(strings.Fields(visible(page(t, w, "/outages/"+quiet.Def.Slug))), " ")

	for _, want := range []string{
		fmt.Sprintf("No incident in the %d days we have watched the official status page of %s.", n, quiet.Def.Name),
		"Days watched without an incident " + fmt.Sprint(n),
	} {
		if !strings.Contains(text, want) {
			t.Errorf("/outages/%s does not say %q: %.400s", quiet.Def.Slug, want, text)
		}
	}

	for _, never := range []string{"we have data for", "Days of data", "%"} {
		if strings.Contains(text, never) {
			t.Errorf("/outages/%s says %q of a provider we do not measure", quiet.Def.Slug, never)
		}
	}

	if !hrefs(page(t, w, "/status/"+quiet.Def.Slug))["/outages/"+quiet.Def.Slug] {
		t.Errorf("/status/%s does not link to its outage history", quiet.Def.Slug)
	}

	// With incidents, the span is the days we watched and not a fixed 90.
	text = strings.Join(strings.Fields(visible(page(t, w, "/outages/openai"))), " ")
	if want := fmt.Sprintf("Recorded in the last %d days 3 incidents", n); !strings.Contains(text, want) {
		t.Errorf("/outages/openai does not say %q: %.300s", want, text)
	}

	// Watched for a day: nothing honest to say yet, as for a measured one.
	young, _ := siteFrom(t, fixture{unmeasured: []string{"openai"}})
	if v := young.Engine.Snapshot().Public().Service(quiet.Def.Slug); !officialOnly(v) {
		t.Fatalf("%s is not known through its official page in the plain fixture", quiet.Def.Slug)
	}

	gone(t, young, "/outages/"+quiet.Def.Slug)
}
