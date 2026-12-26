package web

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// Durations are worded by one func, never by Go's own "1m0s".
func TestSpan(t *testing.T) {
	t.Parallel()

	for d, want := range map[time.Duration]string{
		30 * time.Second: "30 s", time.Minute: "60 s", 119 * time.Second: "119 s",
		2 * time.Minute: "2 min", 5 * time.Minute: "5 min", 30 * time.Minute: "30 min", 90 * time.Minute: "90 min",
		2 * time.Hour: "2 h", 150 * time.Minute: "2 h 30 min", 24 * time.Hour: "24 h", 0: "0 s",
	} {
		if got := Span(d); got != want {
			t.Errorf("Span(%s) = %q, want %q", d, got, want)
		}

		// "every" is the same words with one in front.
		if got := Every(d); d < 2*time.Hour && got != "every "+want {
			t.Errorf("Every(%s) = %q, want %q", d, got, "every "+want)
		}
	}
}

// Counts are grouped in threes by one func.
func TestNum(t *testing.T) {
	t.Parallel()

	for n, want := range map[int]string{
		0: "0", 7: "7", 999: "999", 1000: "1,000", 10000: "10,000", 200000: "200,000", 1234567: "1,234,567", -1200: "-1,200",
	} {
		if got := Num(n); got != want {
			t.Errorf("Num(%d) = %q, want %q", n, got, want)
		}
	}

	if got := Num(int64(10_000)); got != "10,000" {
		t.Errorf("Num(int64) = %q", got)
	}

	if got := Num("unlimited"); got != "unlimited" {
		t.Errorf("Num of a word = %q", got)
	}
}

// An hour nobody reported in has no bar to point at, so it has no tip: a bar
// of no height cannot be hovered, and "0 reports" on it is never seen.
func TestAnHourWithoutReportsHasNoTip(t *testing.T) {
	t.Parallel()

	var hourly [24]int
	hourly[3], hourly[23] = 1, 4

	for i, b := range ReportBars(hourly) {
		switch {
		case hourly[i] == 0 && (b.Tip != "" || b.Height != 0):
			t.Errorf("hour %d has no reports and tip %q, height %d", i, b.Tip, b.Height)
		case hourly[i] == 1 && b.Tip != "1 report":
			t.Errorf("hour %d: tip %q", i, b.Tip)
		case hourly[i] == 4 && (b.Tip != "4 reports" || !b.Now):
			t.Errorf("hour %d: tip %q now=%v", i, b.Tip, b.Now)
		case hourly[i] > 0 && b.Height < 3:
			t.Errorf("hour %d: a bar %d%% high cannot be pointed at", i, b.Height)
		}
	}
}

// The badge sits in other people's READMEs. Its two visible words stay as
// they are (and so does its width); its name and hover title name the
// subject in full and say whose badge it is, so it is not read as the
// provider's own.
func TestTheBadgeNamesTheTermAndItsSource(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	svg := do(t, w.badge, in{path: map[string]string{"slug": "openai"}}).body
	st := strings.ToLower(w.Engine.Snapshot().Public().Service("openai").Status.Label())
	name := "openai Super Intelligence status: " + st + " · OpenSI Health"

	for _, want := range []string{`aria-label="` + name + `"`, "<title>" + name + "</title>", ">openai<", ">" + st + "<"} {
		if !strings.Contains(svg, want) {
			t.Errorf("the badge has no %s\n%s", want, svg)
		}
	}

	// The width is still the two visible words'.
	plain := string(Badge("openai", st, "#000"))
	if w1, w2 := meta(svg, `<svg[^>]* width="(\d+)"`), meta(plain, `<svg[^>]* width="(\d+)"`); w1 == "" || w1 != w2 {
		t.Errorf("the badge is %s wide, the two words alone %s", w1, w2)
	}

	if got := string(NamedBadge("a", "b", "#000", `x"<y`)); strings.Contains(got, `x"<y`) {
		t.Errorf("the name is not escaped: %s", got)
	}
}

// Structured data carries both terms too: every indexable page describes
// itself with the description its head carries, which has "AI" and "Super Intelligence".
func TestEveryIndexablePageDescribesItselfInStructuredData(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	n := 0

	for path, body := range pages(t, w, "") {
		if strings.Contains(body, `<meta name="robots" content="noindex">`) {
			continue
		}

		desc := meta(body, `<meta name="description" content="([^"]*)">`)
		if desc == "" {
			continue
		}

		doc, ok := ld(t, path, body)["WebPage"]
		if !ok {
			t.Errorf("%s has no WebPage in its structured data", path)

			continue
		}

		n++

		if doc["description"] != desc {
			t.Errorf("%s: WebPage says %q, the head says %q", path, doc["description"], desc)
		}

		if got, _ := doc["description"].(string); !wordAI.MatchString(got) || wording.Count(got) == 0 {
			t.Errorf("%s: the structured description needs AI and Super Intelligence: %q", path, got)
		}
	}

	if n < 50 {
		t.Fatalf("only %d pages were checked", n)
	}
}

// A short name that ends in "API" takes an article in a sentence: "No, the
// OpenAI API is working". The question in the heading keeps the words people
// type.
func TestAnAPINameTakesAnArticleInTheAnswer(t *testing.T) {
	t.Parallel()

	w, _ := site(t)
	n := 0

	for _, v := range w.Engine.Snapshot().Public().Services {
		if !strings.HasSuffix(v.Def.ShortName(), " API") {
			continue
		}

		n++

		c := *v
		for st, want := range map[string]string{
			"operational": "No, the " + c.Def.ShortName() + " is working", "degraded": "Partly: the " + c.Def.ShortName() + " is degraded",
			"partial-outage": "Partly: the " + c.Def.ShortName() + " has a partial outage", "major-outage": "Yes, the " + c.Def.ShortName() + " is down",
		} {
			// Our own word: enough calls of ours, each of which succeeded.
			c.Status, c.Measured = statusOf(st), statusOf(st)
			c.Source, c.HasUptime, c.Uptime24h = engine.SourceMeasured, true, 1
			c.HasM, c.Reach, c.MeasuredVia = true, false, "OpenRouter"

			if got := Answer(&c, false); got != want {
				t.Errorf("%s, %s: %q, want %q", c.Def.Slug, st, got, want)
			}
		}
	}

	if n == 0 {
		t.Fatal("no service in the catalog has a short name ending in API")
	}
}

// I27 in docs/INVARIANTS.md: a service whose status page we do not read yet
// is never said to have none. Gemini's and Mistral's coming-soon pages name
// the page we don't read.
func TestI27AnUnreadStatusPageIsNotCalledMissing(t *testing.T) {
	t.Parallel()

	for slug, want := range map[string]string{
		"gemini-api": "We don’t read Google’s Gemini status page yet, and we do not call Google Gemini.",
		"mistral":    "We don’t read Mistral’s status page yet, and we do not call Mistral AI.",
	} {
		name := map[string]string{"gemini-api": "Google Gemini", "mistral": "Mistral AI"}[slug]
		v := &engine.Service{Def: &catalog.Service{Slug: slug, Name: name}}

		if got := noSourceWhy(v); got != want {
			t.Errorf("%s: %q, want %q", slug, got, want)
		}
	}
}
