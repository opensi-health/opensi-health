package sites

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/netguard/guardtest"
	"github.com/opensi-health/opensi-health/internal/probe"
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/all"
	"github.com/opensi-health/opensi-health/internal/sites/sitestest"
)

// realCatalog is the catalog this program is built with. swap gives another
// name to the website of a service: what stands there, and what will.
func realCatalog(t testing.TB, swap ...string) *catalog.Catalog {
	t.Helper()

	files := map[string][]byte{}

	names, err := fs.Glob(opensi.ConfigFS, "catalog/*.yaml")
	if err != nil || len(names) == 0 {
		t.Fatalf("no catalog: %v", err)
	}

	for _, n := range names {
		b, err := fs.ReadFile(opensi.ConfigFS, n)
		if err != nil {
			t.Fatal(err)
		}

		if len(swap) == 2 && strings.HasSuffix(n, catalog.FitsFile) {
			b = []byte(strings.ReplaceAll(string(b), swap[0], swap[1]))
		}

		files[n] = b
	}

	c, err := catalog.Parse(files, probe.Kinds())
	if err != nil {
		t.Fatal(err)
	}

	return c
}

const filterHost = "family.cloudflare-dns.com"

// rig is a Service in an internet of its own, with a clock that only moves
// when a test moves it.
type rig struct {
	*Service
	t    *testing.T
	net  *guardtest.Net
	repo *sitestest.Repo
	cat  *catalog.Catalog

	mu      sync.Mutex
	at      time.Time
	listed  map[string]bool // what the filter lists
	silent  bool            // the filter does not answer
	trusted bool
	events  []Event
	told    int // events before those told twice are dropped
	txt     map[string][]string
	logs    []string
}

func newRig(t *testing.T) *rig {
	t.Helper()

	r := &rig{
		t: t, net: guardtest.New(t), repo: sitestest.New(), at: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC), listed: map[string]bool{},
		trusted: true, txt: map[string][]string{}, cat: realCatalog(t),
	}

	r.net.Site(filterHost, func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()

		if r.silent {
			w.WriteHeader(http.StatusBadGateway)

			return
		}

		data := "93.184.216.34"
		if r.listed[q.URL.Query().Get("name")] {
			data = "0.0.0.0"
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"Status": 0, "Answer": []map[string]any{{"data": data}}})
	})

	r.restart()

	return r
}

// restart builds the service again from what is stored.
func (r *rig) restart() {
	r.t.Helper()

	r.Service = New(Options{
		Repo: r.repo, Catalog: func() *catalog.Catalog { return r.cat }, Asker: r.net.Client("opensi.health"), Own: []string{"opensi.health"},
		Secret: "a secret of this test",
		TXT: func(_ context.Context, name string) ([]string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()

			return r.txt[name], nil
		},
		Trusted: func(time.Time) bool { r.mu.Lock(); defer r.mu.Unlock(); return r.trusted },
		Alert:   r.alert,
		Now:     func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.at },
		Errorf: func(f string, a ...any) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.logs = append(r.logs, fmt.Sprintf(f, a...))
		},
	})

	if err := r.Load(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// alert keeps an event once, as internal/notify sends it: the outage, the kind
// and, of one that got worse, the state are what tell two apart.
func (r *rig) alert(ev Event) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.told++

	for _, e := range r.events {
		if e.OutageID == ev.OutageID && e.Kind == ev.Kind && e.Worse == ev.Worse && (!ev.Worse || e.State == ev.State) {
			return
		}
	}

	r.events = append(r.events, ev)
}

func (r *rig) pass(d time.Duration) { r.mu.Lock(); r.at = r.at.Add(d); r.mu.Unlock() }

// page is a home page with a title.
func page200(title string) http.HandlerFunc {
	return func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/" {
			http.NotFound(w, q)

			return
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title></head><body><h1>Welcome</h1></body></html>", title)
	}
}

var visitor = Visitor{Addr: "203.0.113.7"}

// submit sends a name and works the queue until the answer is there.
func (r *rig) submit(raw string, who ...Visitor) Result {
	r.t.Helper()

	v := visitor
	if len(who) > 0 {
		v = who[0]
	}

	got := r.Submit(context.Background(), raw, v)
	if got.Outcome != Checking {
		return got
	}

	r.drain()

	return r.Look(got.Host)
}

func (r *rig) drain() {
	for {
		select {
		case j := <-r.queue:
			r.work(context.Background(), j)
		default:
			return
		}
	}
}

// one is the tracked site at a host.
func (r *rig) one(host string) *site {
	r.t.Helper()

	r.Service.mu.Lock()
	defer r.Service.mu.Unlock()

	st := r.sites[host]
	if st == nil {
		r.t.Fatalf("%s is not tracked", host)
	}

	return st
}

// turn moves the clock to the site's next check and runs it.
func (r *rig) turn(host string) {
	r.t.Helper()

	st := r.one(host)

	r.mu.Lock()
	if st.due.After(r.at) {
		r.at = st.due
	}
	r.mu.Unlock()

	r.check(context.Background(), st)
}

func (r *rig) wants(got Result, want Outcome) {
	r.t.Helper()

	if got.Outcome != want {
		r.t.Fatalf("%s: outcome %d, want %d (%+v); log: %v", got.Host, got.Outcome, want, got, r.logs)
	}
}
