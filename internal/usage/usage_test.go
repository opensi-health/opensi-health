package usage

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

const chrome = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// kept is a Saver that adds up what it is given.
type kept struct {
	mu     sync.Mutex
	n      map[string]int64 // by measure, over all days
	days   map[string]bool  // days and people
	writes int
	err    error
}

func (k *kept) SaveUsage(_ context.Context, rows []Row, active []Active) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	if k.writes++; k.err != nil {
		return k.err
	}

	for _, r := range rows {
		k.n[r.What] += r.N
	}

	for _, a := range active {
		k.days[fmt.Sprintf("%s %d", a.Day.Format("01-02"), a.User)] = true
	}

	return nil
}

// rig is a site of which the answers are made up.
type rig struct {
	*Counter
	*testing.T
	now  time.Time
	kept *kept
	site http.Handler
	does func(*httpx.Exchange, context.Context) // what the next handler does
}

func newRig(t *testing.T) *rig {
	r := &rig{T: t, now: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC), kept: &kept{n: map[string]int64{}, days: map[string]bool{}}}
	r.Counter = New("https://opensi.health", func() time.Time { return r.now })
	r.site = httpx.Middleware(httpx.Options{})(r.Middleware(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if r.does != nil {
			r.does(httpx.From(q.Context()), q.Context())
			r.does = nil
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")

		switch to := q.Header.Get("To"); to {
		case "":
		case "404", "500", "429":
			httpx.From(q.Context()).SetStatus(map[string]int{"404": 404, "500": 500, "429": 429}[to])
		default:
			w.Header().Set("Location", to)
			w.WriteHeader(http.StatusSeeOther)

			return
		}

		_, _ = w.Write([]byte("ok"))
	})))

	return r
}

type who struct{ ip, agent string }

func (r *rig) ask(w who, method, path, to string) *httptest.ResponseRecorder {
	q := httptest.NewRequestWithContext(r.Context(), method, "https://opensi.health"+path, http.NoBody)
	q.RemoteAddr = w.ip + ":1234"
	q.Header.Set("User-Agent", w.agent)

	if to != "" {
		q.Header.Set("To", to)
	}

	rec := httptest.NewRecorder()
	r.site.ServeHTTP(rec, q)

	return rec
}

func (r *rig) here(w who, what string) int {
	q := httptest.NewRequestWithContext(r.Context(), http.MethodPost, "https://opensi.health"+HerePath, strings.NewReader(what))
	q.RemoteAddr = w.ip + ":1234"
	q.Header.Set("User-Agent", w.agent)
	q.Header.Set("Sec-Fetch-Site", "same-origin")

	rec := httptest.NewRecorder()
	r.site.ServeHTTP(rec, q)

	return rec.Code
}

// want compares everything that isn't nought.
func (r *rig) want(want map[string]int64) {
	r.Helper()

	if err := r.Flush(r.Context(), r.kept); err != nil {
		r.Fatal(err)
	}

	got := map[string]int64{}
	for k, n := range r.kept.n {
		if n != 0 {
			got[k] = n
		}
	}

	if !maps.Equal(got, want) {
		r.Errorf("counted %v\n    want %v", got, want)
	}
}

var ann, ben = who{"203.0.113.7", chrome}, who{"198.51.100.9", chrome}

func TestAVisitCountsOnceAndOnlyOfAPerson(t *testing.T) {
	r := newRig(t)

	r.ask(ann, "GET", "/", "")
	r.ask(ann, "GET", "/status/openai", "")
	r.want(map[string]int64{})

	for range 3 {
		if code := r.here(ann, ""); code != http.StatusNoContent {
			t.Fatalf("POST /here: %d", code)
		}
	}

	r.ask(ann, "GET", "/status/openai", "")
	r.ask(ann, "GET", "/is-claude-down", "")
	r.ask(ann, "GET", "/tools?q=claude", "")
	r.want(map[string]int64{"visit": 1, "service": 1, "list": 1, "search": 1, "alerts.1": 1, "alerts.2": 1})

	// Another day is another visit.
	r.now = r.now.Add(24 * time.Hour)
	r.ask(ann, "GET", "/", "")
	r.here(ann, "city")
	r.want(map[string]int64{"visit": 2, "service": 1, "list": 1, "search": 1, "city": 1, "alerts.1": 2, "alerts.2": 1})
}

func TestTheWayToAnAlert(t *testing.T) {
	r := newRig(t)
	r.here(ann, "")
	r.here(ben, "")

	r.ask(ann, "GET", "/status/openai", "")
	r.ask(ann, "GET", "/alerts", "")

	r.does = func(_ *httpx.Exchange, ctx context.Context) { r.Did(ctx, SignedIn) }
	r.ask(ann, "GET", "/auth/verify", "/app")
	r.ask(ann, "POST", "/app/alerts", "")        // refused: the form again
	r.ask(ann, "POST", "/app/alerts", "/signin") // the session ended
	r.want(map[string]int64{"visit": 2, "service": 1, "alerts.1": 2, "alerts.2": 1, "alerts.3": 1, "alerts.4": 1})

	r.ask(ann, "POST", "/app/alerts", "/app/alerts?msg=added")

	// A sign-in by who did not come for alerts is no step to them.
	r.does = func(_ *httpx.Exchange, ctx context.Context) { r.Did(ctx, SignedIn) }
	r.ask(ben, "GET", "/auth/verify", "/app")
	r.want(map[string]int64{"visit": 2, "service": 1, "alerts.1": 2, "alerts.2": 1, "alerts.3": 1, "alerts.4": 1, "alerts.5": 1})
}

// "Get started" leads to the same steps: its short address is the page of
// alerts, and its "Alert me" saves one.
func TestTheGuidesAlertsCount(t *testing.T) {
	r := newRig(t)
	r.here(ann, "")
	r.ask(ann, "GET", "/start", "")
	r.want(map[string]int64{"visit": 1, "alerts.1": 1, "alerts.2": 1, "alerts.3": 1})

	r.here(ben, "")
	r.ask(ben, "POST", "/app/start/services", "/app?msg=guide_services")
	r.want(map[string]int64{"visit": 2, "alerts.1": 2, "alerts.2": 2, "alerts.3": 2, "alerts.4": 2 - 1, "alerts.5": 1})
}

func TestTheOtherWays(t *testing.T) {
	r := newRig(t)
	r.here(ann, "")

	did := func(event string) {
		r.does = func(_ *httpx.Exchange, ctx context.Context) { r.Did(ctx, event) }
	}

	r.ask(ann, "GET", "/pricing", "")
	r.ask(ann, "GET", "/app/billing/checkout?plan=pro", "https://pay.example/x")
	r.ask(ann, "GET", "/add", "")
	r.ask(ann, "POST", "/add", "/add/wait")
	did(PageMade)
	r.ask(ann, "GET", "/add/result", "/site/a.example?said=new")
	r.ask(ann, "GET", "/ai", "")
	r.ask(ann, "GET", "/ai/claude", "")
	did(AppAsked)
	r.ask(ann, "GET", "/oauth/authorize", "")
	r.ask(ann, "GET", "/watch", "")
	did(Tried)
	r.ask(ann, "POST", "/watch", "/watch/seen")

	r.want(map[string]int64{"visit": 1, "alerts.1": 1, "pricing": 1, "pay.1": 1, "pay.2": 1, "add": 1, "add.1": 1, "add.2": 1, "add.3": 1,
		"ai": 1, "ai.1": 1, "ai.2": 1, "ai.3": 1, "try": 1, "own.1": 1, "own.2": 1})
}

func TestWhatNeverCounts(t *testing.T) {
	r := newRig(t)

	for _, agent := range []string{"", "curl/8.5", "Mozilla/5.0 (compatible; Googlebot/2.1)", strings.Replace(chrome, "Chrome/", "HeadlessChrome/", 1), "Mozilla/5.0 (compatible; Claude-User/1.0)"} {
		w := who{ann.ip, agent}
		r.ask(w, "GET", "/status/openai", "")
		r.here(w, "")
	}

	// Pages that failed, and those that say something about a person.
	r.here(ann, "")
	r.ask(ann, "GET", "/status/nope", "404")
	r.ask(ann, "GET", "/pricing", "500")
	r.ask(ann, "GET", "/human", "")
	r.ask(ann, "GET", "/admin/usage", "")
	r.want(map[string]int64{"visit": 1, "alerts.1": 1})

	// Another site can't say that somebody is here.
	q := httptest.NewRequest(http.MethodPost, "https://opensi.health"+HerePath, http.NoBody)
	q.RemoteAddr = "192.0.2.77:1"
	q.Header.Set("User-Agent", chrome)
	q.Header.Set("Sec-Fetch-Site", "cross-site")
	r.site.ServeHTTP(httptest.NewRecorder(), q)

	if rec := r.ask(ann, "GET", HerePath, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET %s: %d", HerePath, rec.Code)
	}

	r.want(map[string]int64{"visit": 1, "alerts.1": 1})
}

func TestProgramsCountByNetwork(t *testing.T) {
	r := newRig(t)

	for i := range 5 {
		r.ask(who{ann.ip, fmt.Sprintf("tool/%d", i)}, "GET", "/api/v1/status", "")
	}

	r.ask(ben, "GET", "/badge/openai", "")
	r.ask(ben, "GET", "/api/v1/status", "429")
	r.ask(who{ben.ip, "Googlebot/2.1"}, "GET", "/rss/openai", "")
	r.want(map[string]int64{"api": 1, "api.n": 5, "badge": 1, "badge.n": 1})
}

// What the operators' network asked as a program is taken back whole: the
// program and each answer it got.
func TestAnOperatorsAnswersAreTakenBack(t *testing.T) {
	r := newRig(t)

	for range 3 {
		r.ask(ann, "GET", "/api/v1/status", "")
	}

	r.ask(ben, "GET", "/api/v1/status", "")
	r.want(map[string]int64{"api": 2, "api.n": 4})

	r.does = func(_ *httpx.Exchange, ctx context.Context) { r.Person(ctx, 1, true, false) }
	r.ask(ann, "GET", "/app", "")
	r.want(map[string]int64{"api": 1, "api.n": 1})
}

func TestOperatorsAreTakenBack(t *testing.T) {
	r := newRig(t)
	phone := who{ann.ip, strings.Replace(chrome, "Macintosh", "iPhone", 1)}

	r.ask(ann, "GET", "/status/openai", "")
	r.here(ann, "")
	r.ask(phone, "GET", "/pricing", "")
	r.here(phone, "")
	r.here(ben, "")
	r.want(map[string]int64{"visit": 3, "service": 1, "pricing": 1, "pay.1": 1, "alerts.1": 3, "alerts.2": 1})

	r.does = func(_ *httpx.Exchange, ctx context.Context) { r.Person(ctx, 1, true, false) }
	r.ask(ann, "GET", "/app", "")
	r.want(map[string]int64{"visit": 1, "alerts.1": 1})

	// Nor does what they do after.
	r.ask(ann, "GET", "/speed", "")
	r.here(who{ann.ip, chrome + " Edg/1"}, "")
	r.want(map[string]int64{"visit": 1, "alerts.1": 1})

	if len(r.kept.days) != 0 {
		t.Errorf("an operator's days were kept: %v", r.kept.days)
	}

	// ?ours keeps out a browser nobody signed in with.
	r.ask(ben, "GET", "/?ours=1", "")
	r.here(ben, "")
	r.want(map[string]int64{})
}

func TestTheDaysAnAccountWasUsed(t *testing.T) {
	r := newRig(t)

	for range 3 {
		r.does = func(_ *httpx.Exchange, ctx context.Context) { r.Person(ctx, 7, false, false) }
		r.ask(ann, "GET", "/app", "")
	}

	// An app asks for its person, and not as a browser.
	r.does = func(_ *httpx.Exchange, ctx context.Context) { r.Person(ctx, 8, false, true) }
	r.ask(who{"192.0.2.1", "Claude-User"}, "POST", "/mcp", "")
	r.want(map[string]int64{})

	r.now = r.now.Add(24 * time.Hour)
	r.does = func(_ *httpx.Exchange, ctx context.Context) { r.Person(ctx, 7, false, false) }
	r.ask(ann, "GET", "/app", "")
	r.want(map[string]int64{})

	if want := map[string]bool{"12-30 7": true, "12-30 8": true, "12-31 7": true}; !maps.Equal(r.kept.days, want) {
		t.Errorf("days: %v, want %v", r.kept.days, want)
	}
}

func TestAWriteThatFailsIsMadeAgain(t *testing.T) {
	r := newRig(t)
	r.here(ann, "")

	r.kept.err = errors.New("away")
	if err := r.Flush(t.Context(), r.kept); err == nil {
		t.Fatal("the error is lost")
	}

	r.kept.err = nil
	r.here(ben, "")
	r.want(map[string]int64{"visit": 2, "alerts.1": 2})

	// The first write has a row for each measure, and a quiet minute none.
	if len(r.kept.n) != len(Keys()) {
		t.Errorf("%d measures began, want %d", len(r.kept.n), len(Keys()))
	}

	was := r.kept.writes
	r.want(map[string]int64{"visit": 2, "alerts.1": 2})

	if r.kept.writes != was {
		t.Error("a minute in which nothing happened was written")
	}
}

func TestWhatIsHeldHasAnEnd(t *testing.T) {
	r := newRig(t)

	for i := range maxHeld + 50 {
		r.ask(who{fmt.Sprintf("10.%d.%d.%d", i>>16, i>>8&255, i&255), chrome}, "GET", "/", "")
	}

	if n := len(r.held); n != maxHeld {
		t.Errorf("%d visitors held, want %d", n, maxHeld)
	}

	r.want(map[string]int64{"full": 50})

	// Who showed no sign of a person is forgotten.
	r.now = r.now.Add(idle + time.Minute)
	r.want(map[string]int64{"full": 50})

	if n := len(r.held); n != 0 {
		t.Errorf("%d are still held", n)
	}

	// One network with many names is so many visitors and no more.
	for i := range PerNetwork + 20 {
		r.here(who{ann.ip, fmt.Sprintf("%s v%d", chrome, i)}, "")
	}

	r.want(map[string]int64{"full": 50, "visit": PerNetwork, "alerts.1": PerNetwork})
}

// One address can't keep others from being counted, whatever it calls itself.
func TestNobodyTakesAllThePlaces(t *testing.T) {
	r := newRig(t)

	for i := range 3 * heldBySite {
		r.ask(who{ann.ip, fmt.Sprintf("%s v%d", chrome, i)}, "GET", "/", "")
		// A /48 is one customer's, with 65,536 networks in it.
		r.ask(who{fmt.Sprintf("2001:db8:1:%x::1", i), "reader"}, "GET", "/rss/incidents.xml", "")
	}

	if len(r.held) != heldBySite || len(r.asked) != heldBySite {
		t.Errorf("one address holds %d places, and one customer %d", len(r.held), len(r.asked))
	}

	r.here(ben, "")
	r.want(map[string]int64{"visit": 1, "alerts.1": 1, "feed": heldBySite, "feed.n": heldBySite})
}

func TestThePagesThatAreNeverCounted(t *testing.T) {
	r := newRig(t)

	is := func(_ *httpx.Exchange, ctx context.Context) { r.Person(ctx, 7, false, false) }

	r.does = is
	r.ask(ann, "GET", "/human", "")

	// A page that fetches itself again is nobody.
	r.does = func(ex *httpx.Exchange, ctx context.Context) {
		ex.Header.Set("HX-Request", "true")
		is(ex, ctx)
	}
	r.ask(ann, "GET", "/app", "")
	r.want(map[string]int64{})

	if len(r.kept.days) != 0 {
		t.Errorf("days: %v", r.kept.days)
	}
}

func TestTheKeyOfADayIsGoneWithIt(t *testing.T) {
	r := newRig(t)
	r.here(ann, "")

	id := func() (id uint64) {
		for id = range r.held {
		}

		return id
	}

	first, key := id(), r.key
	r.now = r.now.Add(24 * time.Hour)
	r.here(ann, "")

	if len(r.held) != 1 || id() == first || r.key == key {
		t.Error("the next day can be joined with this one")
	}
}

func TestOurs(t *testing.T) {
	admins := []string{"Jo.Doe@gmail.com", "ops@firm.dev"}

	for email, want := range map[string]bool{
		"jodoe@gmail.com": true, "jo.doe+test@googlemail.com": true, "ops+1@firm.dev": true, "a@example.com": true, "x@y.test": true, "hello@opensi.health": true,
		"o.ps@firm.dev": false, "someone@gmail.com": false, "a@notexample.com": false, "a@example.org.uk": false, "nobody": false, "": false,
	} {
		if got := Ours(email, admins, "opensi.health"); got != want {
			t.Errorf("Ours(%q) = %v", email, got)
		}
	}
}

// Every page of the site that is a feature leads to one, and each key is a
// name of its own.
func TestTheListsHold(t *testing.T) {
	seen := map[string]bool{}

	for _, k := range append(Keys(), fullKey) {
		if seen[k] || len(k) > 24-len(AnswersSuffix) {
			t.Errorf("measure %q", k)
		}

		seen[k] = true
	}

	for first, key := range firsts {
		if _, ok := place[key]; !ok {
			t.Errorf("/%s belongs to %q, which is no feature", first, key)
		}
	}

	if len(Features) > 64 || len(Ways) != wayCount {
		t.Errorf("%d features, %d ways", len(Features), len(Ways))
	}
}

func TestManyAtOnce(t *testing.T) {
	r := newRig(t)

	var wg sync.WaitGroup

	for i := range 8 {
		wg.Go(func() {
			w := who{fmt.Sprintf("192.0.2.%d", i), chrome}
			for range 200 {
				r.ask(w, "GET", "/status/openai", "")
				r.here(w, "")
				_ = r.Flush(t.Context(), r.kept)
			}
		})
	}

	wg.Wait()
	r.want(map[string]int64{"visit": 8, "service": 8, "alerts.1": 8, "alerts.2": 8})
}

func BenchmarkRequest(b *testing.B) {
	c := New("https://opensi.health", time.Now)
	h := c.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write(nil)
	}))
	q := httptest.NewRequest(http.MethodGet, "/status/openai", http.NoBody)
	q = q.WithContext(httpx.With(q.Context(), &httpx.Exchange{Method: "GET", Path: "/status/openai", IP: "192.0.2.1", Header: http.Header{"User-Agent": {chrome}}}))

	for b.Loop() {
		h.ServeHTTP(httptest.NewRecorder(), q)
	}
}
