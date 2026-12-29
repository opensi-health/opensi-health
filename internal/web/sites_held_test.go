package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/sites"
)

// Each way a held name waits or ends has its own words, and a way on.
func TestHowAHeldNameWaitsAndEnds(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	until := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)

	for _, c := range []struct {
		r    sites.Result
		says string
		has  string
	}{
		{sites.Result{Outcome: sites.Held, Why: "name", Until: until}, "If its owner shows us by 2 Jan 2027 that it is theirs, it can get a page.", `href="/site/acmebot.ai/owner"`},
		{sites.Result{Outcome: sites.Held, Why: "filter", Until: until}, "We ask again by ourselves, until 2 Jan 2027.", ""},
		{sites.Result{Outcome: sites.Held, Why: "later"}, "Please add acmebot.ai again in an hour Its owner showed us that it is theirs.", `href="/site/acmebot.ai/owner"`},
		{sites.Result{Outcome: sites.Held, Why: "owner"}, "A person looks at acmebot.ai first Its owner showed us that it is theirs.", ""},
		{sites.Result{Outcome: sites.Lapsed, Why: "name"}, "acmebot.ai got no page The name is close to one people know, or is written in another script, and nobody showed us in time that it is theirs. Its owner still can.", `href="/site/acmebot.ai/owner"`},
		{sites.Result{Outcome: sites.Lapsed, Why: "unsure"}, "acmebot.ai got no page Nobody here got to it in time. You can add it again.", `name="address" value="acmebot.ai"`},
		{sites.Result{Outcome: sites.Lapsed, Why: "filter"}, "acmebot.ai got no page Our safety filter never answered for it. You can add it again.", `name="address" value="acmebot.ai"`},
		{sites.Result{Outcome: sites.DoesntFit, Firm: true}, "We found no AI app at acmebot.ai A person here looked at it.", ""},
	} {
		c.r.Host = "acmebot.ai"
		got := do(t, func(ctx *gofr.Context) (any, error) { return r.addPage(ctx, c.r, 200) }, in{})
		r.says(got, c.says)

		if !strings.Contains(got.body, c.has) {
			t.Errorf("%s: no way on", c.says)
		}
	}
}

// The owner of a held name shows that it is theirs and has a page at once.
func TestTheOwnerOfAHeldNameGetsAPage(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.home("groq-recipes.com", "Dinner with AI")

	b := r.guest("203.0.113.1")
	r.says(b.add("groq-recipes.com"), "We need the owner of groq-recipes.com")

	b.get("/site/groq-recipes.com/owner")
	r.put(r.head, "groq-recipes.com", metaOf(b.get("/site/groq-recipes.com/owner").body))
	b.post("/site/groq-recipes.com/owner", url.Values{"action": {"prove"}})
	b.post("/site/groq-recipes.com/owner", url.Values{"action": {"say"}, "name": {"Dinner"}, "uses": {"openai"}})

	for range 500 {
		if r.has("groq-recipes.com") {
			break
		}

		time.Sleep(10 * time.Millisecond)
	}

	r.says(b.get("/site/groq-recipes.com"), "Dinner", "groq-recipes.com", "What it runs on")
	r.lacks(b.get("/add"), "We wait for its owner")
}

func metaOf(page string) string {
	_, rest, _ := strings.Cut(page, `id="owner-line">`)
	line, _, _ := strings.Cut(rest, "</pre>")

	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&#34;", `"`).Replace(line)
}

// Whoever sends in a name whose home page is under another is led to it, then
// and later.
func TestTheSenderFollowsTheNameTheHomePageIsUnder(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	r.net.Site("acmeworks.com", func(rw http.ResponseWriter, q *http.Request) {
		http.Redirect(rw, q, "https://groq-planes.acmeworks.com/", http.StatusFound)
	})
	r.home("groq-planes.acmeworks.com", "AI planes")

	b := r.guest("203.0.113.1")
	r.says(b.add("acmeworks.com"), "We need the owner of groq-planes.acmeworks.com")

	// Long after the answer is no longer kept.
	r.pass(time.Hour)

	if got := b.get("/add/acmeworks.com"); got.location != "/add/groq-planes.acmeworks.com" {
		t.Errorf("leads to %q", got.location)
	}

	r.says(b.get("/add"), "groq-planes.acmeworks.com has no page yet.")

	if got := r.guest("203.0.113.2").get("/add/acmeworks.com"); got.location != "" {
		t.Errorf("another browser is led to %q", got.location)
	}
}

// Two names that each lead to the other send a browser nowhere.
func TestABrowserIsNotSentBackAndForth(t *testing.T) {
	t.Parallel()

	r := addingSite(t)
	b := r.guest("203.0.113.1")

	sent := func(from, to string) []string {
		return r.Sites.Moved([]string{r.Sites.AddedMark(sites.Result{Outcome: sites.Checking, Host: from, Sent: true, At: r.now()})}, from, to)
	}

	both := append(sent("acmeworks.com", "acmeplanes.com"), sent("acmeplanes.com", "acmeworks.com")...)
	if len(both) != 4 {
		t.Fatalf("%q", both)
	}

	b.jar[addedCookie] = &http.Cookie{Path: "/", Value: strings.Join(both, "~")}

	for _, at := range []string{"/add/acmeworks.com", "/add/acmeplanes.com"} {
		if got := b.get(at); got.location != "" {
			t.Errorf("%s leads to %q", at, got.location)
		}
	}
}
