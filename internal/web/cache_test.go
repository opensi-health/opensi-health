package web

import (
	"io/fs"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"gofr.dev/pkg/gofr"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/httpx"
)

// In an outage many people open one page in the same moment.
func TestManyVisitorsAtOnceShareOneRendering(t *testing.T) {
	w, _ := site(t)

	var built atomic.Int32

	begun, open := make(chan struct{}), make(chan struct{})
	page := func(fail bool) gofr.Handler {
		return func(ctx *gofr.Context) (any, error) {
			return w.public(ctx, "a page", func() (string, *Page, error) {
				if built.Add(1) == 1 {
					close(begun)
				}

				<-open

				if fail {
					return "", nil, httpx.NotFound("no such page")
				}

				p := w.page("A page", "", "/a")
				p.D = map[string]any{"Code": 404, "Message": "", "Path": "/"}

				return "error", p, nil
			})
		}
	}

	come := func(h gofr.Handler, want int) {
		t.Helper()

		var all sync.WaitGroup

		for range 20 {
			all.Go(func() {
				if got := do(t, h, in{}); got.code != want || got.body == "" {
					t.Errorf("a visitor got %d and %d bytes, want %d", got.code, len(got.body), want)
				}
			})
		}

		<-begun
		time.Sleep(50 * time.Millisecond) // the others arrive while it is made
		close(open)
		all.Wait()

		if len(w.making) != 0 {
			t.Errorf("%d pages are still being made", len(w.making))
		}
	}

	come(page(false), 200)

	if n := built.Load(); n != 1 {
		t.Errorf("20 visitors at once had the page made %d times", n)
	}

	// A page that cannot be made holds nobody back, and is not kept.
	w.cache = map[string]cached{}
	begun, open = make(chan struct{}), make(chan struct{})

	built.Store(0)
	come(page(true), 404)

	if len(w.cache) != 0 {
		t.Error("a page that could not be made was kept")
	}
}

// A crawler reads every page once. What it read does not stay in memory.
func TestPagesNobodyAsksForAreDropped(t *testing.T) {
	w, start := site(t)
	clock := start
	w.Now = func() time.Time { return clock }

	for _, slug := range []string{"openai", "anthropic", "cursor"} {
		do(t, w.status, in{path: map[string]string{"slug": slug}})
	}

	if len(w.cache) != 3 {
		t.Fatalf("the cache holds %d pages, want 3", len(w.cache))
	}

	clock = start.Add(keptFor)
	do(t, w.status, in{path: map[string]string{"slug": "openai"}})

	if len(w.cache) != 1 {
		t.Errorf("a minute later the cache holds %d pages, want the one asked for", len(w.cache))
	}
}

func TestAKeptPageIsTheSameWithAndWithoutGzip(t *testing.T) {
	w, _ := site(t)
	at := in{path: map[string]string{"slug": "openai"}}

	plain := do(t, w.status, at)

	at.header = map[string]string{"Accept-Encoding": "gzip"}
	packed := do(t, w.status, at)

	if plain.ex.ResponseHeader("Content-Encoding") != "" || packed.ex.ResponseHeader("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding %q without gzip and %q with it", plain.ex.ResponseHeader("Content-Encoding"), packed.ex.ResponseHeader("Content-Encoding"))
	}

	if b, err := httpx.Packed(packed.body).Plain(); err != nil || string(b) != plain.body {
		t.Errorf("the compressed page is not the plain one: %v", err)
	}

	if 3*len(packed.body) > len(plain.body) {
		t.Errorf("the kept page has %d bytes of %d", len(packed.body), len(plain.body))
	}
}

func TestAMonthIsWorkedOutOnceForASnapshot(t *testing.T) {
	w, now := site(t)
	r, s, month := NewReports(), w.Engine.Snapshot().Public(), now.Format("2006-01")

	first := r.Get(s, month, now)
	if first == nil {
		t.Fatal("no report of this month")
	}

	r.Months(s, now)

	if again := r.Get(s, month, now.Add(builtFor-time.Nanosecond)); again != first {
		t.Error("the same month of the same snapshot was worked out twice")
	}

	if later := r.Get(s, month, now.Add(builtFor)); later == first || !later.Generated.After(first.Generated) {
		t.Error("the report did not go on with the clock")
	}

	next := *s.Full()
	if other := r.Get(&next, month, now); other == first {
		t.Error("a new snapshot was answered with the old one's report")
	}

	for _, junk := range []string{"1999-01", "2999-12", "x"} {
		if r.Get(s, junk, now) != nil {
			t.Errorf("there is a report of %s", junk)
		}

		if _, kept := r.built[junk]; kept {
			t.Errorf("%s is kept", junk)
		}
	}
}

// All pages share one set of templates, in which a second template of one name
// would silently replace the first.
func TestATemplateNameIsUsedOnce(t *testing.T) {
	files := fstest.MapFS{}

	err := fs.WalkDir(opensi.WebFS, "web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		b, err := fs.ReadFile(opensi.WebFS, p)
		files[p] = &fstest.MapFile{Data: b}

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	w, _ := site(t)
	d := w.Deps
	d.Files = files

	if _, err := New(d); err != nil {
		t.Fatalf("the templates as they are: %v", err)
	}

	files["web/templates/about.html"].Data = append(files["web/templates/about.html"].Data, `{{define "pill"}}{{end}}`...)

	if _, err := New(d); err == nil || !strings.Contains(err.Error(), `"pill" is defined in`) {
		t.Errorf("a page that defines the shared \"pill\" again: %v", err)
	}
}

// The calendar of problem days shows no status, so it may be older than a page
// that does. That our monitoring runs late it still says at once.
func TestTheProblemDaysAreReusedForLonger(t *testing.T) {
	w, start := site(t)
	clock := start
	w.Now = func() time.Time { return clock }

	at := func(after time.Duration) string {
		clock = start.Add(after)

		return do(t, w.problemDays, in{}).ex.ResponseHeader("X-Cache")
	}

	if a, b := at(0), at(problemDaysTTL-time.Nanosecond); a != "miss" || b != "hit" {
		t.Errorf("at once %q and just before its time is up %q", a, b)
	}

	do(t, w.status, in{path: map[string]string{"slug": "openai"}}) // another page sweeps the cache

	if got := at(problemDaysTTL - time.Nanosecond); got != "hit" {
		t.Errorf("another page threw it out: %q", got)
	}

	if got := at(problemDaysTTL); got != "miss" {
		t.Errorf("after its time: %q", got)
	}
}
