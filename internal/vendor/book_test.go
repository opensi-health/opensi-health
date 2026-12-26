package vendor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

const claude = "status.claude.com"

func claudeBook(t *testing.T) *Book {
	t.Helper()

	b := &Book{}
	for _, i := range load(t, "claude_incidents.json", "statuspage", claude, "https://status.claude.com") {
		b.Put([]Incident{i})
	}

	return b
}

func TestI120OneIncidentIsOneRecordHoweverOftenItIsRead(t *testing.T) {
	b := claudeBook(t)
	held := len(b.On(claude))

	i := *b.Get(claude + "/2bh29nlrjdcv")
	i.ReadAt = i.ReadAt.Add(time.Hour)

	if changed := b.Put([]Incident{i}); len(changed) != 0 || len(b.On(claude)) != held {
		t.Errorf("the same reading again changed %d records, %d held of %d", len(changed), len(b.On(claude)), held)
	}

	// The vendor corrects a text: the record follows, and stays one.
	i.Updates = append([]Update(nil), i.Updates...)
	i.Updates[0].Text = "Corrected."

	if changed := b.Put([]Incident{i}); len(changed) != 1 || b.Get(i.Key()).Updates[0].Text != "Corrected." || len(b.On(claude)) != held {
		t.Errorf("a corrected text was not taken")
	}

	// A day later the time of the last reading is stored again.
	i.ReadAt = i.ReadAt.Add(25 * time.Hour)

	if changed := b.Put([]Incident{i}); len(changed) != 1 || !changed[0].FirstReadAt.Equal(readAt) {
		t.Errorf("after a day %d records are stored", len(changed))
	}
}

// A feed that gives only the newest state loses nothing we have read.
func TestAFeedOfTheNewestStateKeepsTheFirstPost(t *testing.T) {
	read := func(status, date string) []Incident {
		list, err := Parse("rss", []byte(`<rss><channel><item><title>API down</title><link>https://s.example/incidents/7</link>`+
			`<description>&lt;p&gt;&lt;strong&gt;Status:&lt;/strong&gt; `+status+`&lt;/p&gt;&lt;p&gt;Words of `+status+`.&lt;/p&gt;</description>`+
			`<pubDate>`+date+`</pubDate></item></channel></rss>`), "s.example", "https://s.example", readAt)
		if err != nil {
			t.Fatal(err)
		}

		return list
	}

	b := &Book{}
	b.Put(read("Investigating", "Tue, 15 Dec 2026 10:00:00 +0000"))
	b.Put(read("Resolved", "Tue, 15 Dec 2026 11:00:00 +0000"))

	i := b.Get("s.example/https://s.example/incidents/7")
	if len(i.Updates) != 2 || !i.PostedAt.Equal(ts(t, "2026-12-15 10:00")) || !i.ResolvedAt.Equal(ts(t, "2026-12-15 11:00")) {
		t.Errorf("%d updates, posted %v, resolved %v", len(i.Updates), i.PostedAt, i.ResolvedAt)
	}

	// Read for the first time when it was over: the first post is not known.
	b = &Book{}
	b.Put(read("Resolved", "Tue, 15 Dec 2026 11:00:00 +0000"))
	b.Put(read("Resolved", "Tue, 15 Dec 2026 11:00:00 +0000"))

	if i := b.Get("s.example/https://s.example/incidents/7"); !i.PostedAt.IsZero() || len(i.Updates) != 1 {
		t.Errorf("posted %v from a closing post", i.PostedAt)
	}
}

func TestFindingTheRecordOfAnIncident(t *testing.T) {
	list := claudeBook(t).On(claude)
	now := ts(t, "2026-12-22 19:00")

	for name, c := range map[string]struct {
		q    Query
		want string
	}{
		"title and start":      {Query{Title: "Elevated errors for Claude Mythos 5.2 and Claude Fable 5.2", Started: ts(t, "2026-12-18 15:27"), From: ts(t, "2026-12-18 15:29")}, "2bh29nlrjdcv"},
		"title and time":       {Query{Title: "Elevated errors for Claude Mythos 5.2 and Claude Fable 5.2", From: ts(t, "2026-12-18 15:30")}, "2bh29nlrjdcv"},
		"a title used often":   {Query{Title: "Elevated errors for multiple models", From: ts(t, "2026-12-07 07:32")}, "ghh37vs48662"},
		"renamed":              {Query{Title: "Errors", Started: ts(t, "2026-12-18 15:27"), From: ts(t, "2026-12-18 15:29")}, "2bh29nlrjdcv"},
		"parts before":         {Query{Title: "claude.ai: Degraded performance for Claude Fable 5.2", From: ts(t, "2026-11-27 10:35")}, "0x1yvzkfmmxj"},
		"title, another day":   {Query{Title: "Elevated errors for multiple models", From: ts(t, "2026-12-14 07:32")}, ""},
		"no title, wrong time": {Query{Started: ts(t, "2026-12-18 12:27"), From: ts(t, "2026-12-18 12:29")}, ""},
	} {
		c.q.Now = now
		got := ""

		if r := Find(list, c.q); r != nil {
			got = r.VendorID
		}

		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}

	// Two records that began together and neither is named: none is taken.
	a, b := *list[0], *list[0]
	b.VendorID, b.Title = "other", "Other"

	if r := Find([]*Incident{&a, &b}, Query{Started: a.PostedAt, From: a.PostedAt.Add(time.Minute), Now: now}); r != nil {
		t.Errorf("took %s of two that fit alike", r.VendorID)
	}
}

func service(o catalog.OfficialSpec) *catalog.Service {
	return &catalog.Service{Name: "S", Official: &o}
}

func TestI123AServiceIsNamedOnlyWhereTheVendorNamesIt(t *testing.T) {
	sum := "https://status.claude.com/api/v2/summary.json"

	for name, c := range map[string]struct {
		parts, ids []string
		o          catalog.OfficialSpec
		want       Touch
	}{
		"its own page":          {nil, nil, catalog.OfficialSpec{Format: "statuspage", URL: sum}, Named},
		"its owner's page":      {[]string{"claude.ai"}, nil, catalog.OfficialSpec{Format: "statuspage", URL: sum, Owner: "Anthropic"}, Unsaid},
		"its part":              {[]string{"claude.ai", "Claude Code"}, nil, catalog.OfficialSpec{Format: "statuspage", URL: sum + "#component=Claude%20Code"}, Named},
		"another part":          {[]string{"claude.ai"}, nil, catalog.OfficialSpec{Format: "statuspage", URL: sum + "#component=Claude%20Code"}, Apart},
		"no part named":         {nil, nil, catalog.OfficialSpec{Format: "statuspage", URL: sum + "#component=Claude%20Code"}, Unsaid},
		"on the list":           {[]string{"claude.ai"}, nil, catalog.OfficialSpec{Format: "statuspage", URL: sum, Components: []string{"claude.ai"}}, Named},
		"off the list":          {[]string{"Claude Cowork"}, nil, catalog.OfficialSpec{Format: "statuspage", URL: sum, Components: []string{"claude.ai"}}, Apart},
		"a list and no part":    {nil, nil, catalog.OfficialSpec{Format: "statuspage", URL: sum, Components: []string{"claude.ai"}}, Unsaid},
		"only what is left out": {[]string{"v0"}, nil, catalog.OfficialSpec{Format: "statuspage", URL: sum, ExcludeComponents: []string{"v0"}}, Apart},
		"more than what is out": {[]string{"v0", "Builds"}, nil, catalog.OfficialSpec{Format: "statuspage", URL: sum, ExcludeComponents: []string{"v0"}}, Named},
		"a product of a feed":   {[]string{"Grok Build: Desktop"}, nil, catalog.OfficialSpec{Format: "rss", URL: "https://status.x.ai/feed.xml#component=Grok%20Build"}, Named},
		"another product":       {[]string{"Grok Bot"}, nil, catalog.OfficialSpec{Format: "rss", URL: "https://status.x.ai/feed.xml#component=Grok%20Build"}, Apart},
		"the app of a feed":     {[]string{"Grok: iOS", "Grok: grok.com"}, nil, catalog.OfficialSpec{Format: "rss", URL: "https://status.x.ai/feed.xml#component=Grok"}, Named},
		"not the app but a bot": {[]string{"Grok Bot", "Grok API: Chat", "Grok Build: iOS"}, nil, catalog.OfficialSpec{Format: "rss", URL: "https://status.x.ai/feed.xml#component=Grok"}, Apart},
		"a product by its id":   {[]string{"Gemini"}, []string{"npd"}, catalog.OfficialSpec{Format: "gworkspace", URL: "https://www.google.com/i.json#component=npd"}, Named},
		"a product by its name": {[]string{"npd"}, []string{"x"}, catalog.OfficialSpec{Format: "gworkspace", URL: "https://www.google.com/i.json#component=npd"}, Apart},
	} {
		if got := Touches(&Incident{Parts: c.parts, PartIDs: c.ids}, service(c.o)); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestWhereAListIsRead(t *testing.T) {
	for _, c := range []struct{ format, url, page, list, base string }{
		{"statuspage", "https://status.claude.com/api/v2/summary.json#component=Claude%20Code", "https://status.claude.com", "https://status.claude.com/api/v2/incidents.json", "https://status.claude.com"},
		{"statuspage", "https://www.cloudflarestatus.com/api/v2/summary.json", "https://www.cloudflarestatus.com/services?search=replicate", "https://www.cloudflarestatus.com/api/v2/incidents.json", "https://www.cloudflarestatus.com"},
		{"instatus", "https://status.fal.ai/summary.json", "https://status.fal.ai", "https://status.fal.ai/history.rss", "https://status.fal.ai"},
		{"rss", "https://status.x.ai/feed.xml#component=Grok%20API", "https://status.x.ai", "https://status.x.ai/feed.xml", "https://status.x.ai"},
		{"gworkspace", "https://www.google.com/appsstatus/dashboard/incidents.json#component=x", "https://www.google.com/appsstatus/dashboard/", "https://www.google.com/appsstatus/dashboard/incidents.json", "https://www.google.com/appsstatus/dashboard/"},
		{"incidentio", "https://global.example/gcp-us/api/v1/summary", "https://status.example", "", ""},
		{"rhealth", "https://rhealth.dev/api/v1/public/status/x", "https://x.dev/status", "", ""},
	} {
		src, ok := SourceOf(service(catalog.OfficialSpec{Format: c.format, URL: c.url, Page: c.page}))
		if ok != (c.list != "") || src.List != c.list || src.Base != c.base {
			t.Errorf("%s: %+v (%v)", c.url, src, ok)
		}
	}
}

type fakeStore struct {
	fail  bool
	saved []Incident
}

func (f *fakeStore) SaveVendorIncidents(_ context.Context, list []Incident) error {
	if f.fail {
		return errors.New("down")
	}

	f.saved = append(f.saved, list...)

	return nil
}

func TestAFailedWriteIsTriedAgain(t *testing.T) {
	st := &fakeStore{fail: true}
	k := &Keeper{Book: &Book{}, Store: st}
	i := Incident{Page: "p", VendorID: "1", Title: "T", Origin: OriginImport}

	if k.Keep(context.Background(), []Incident{i}) == nil {
		t.Fatal("a failed write was not reported")
	}

	st.fail = false

	if err := k.Keep(context.Background(), nil); err != nil || len(st.saved) != 1 || k.Book.Get("p/1") == nil {
		t.Errorf("err %v, %d saved", err, len(st.saved))
	}
}

// Services that share a page cost it one request, a quiet page is asked
// every half hour and a busy one every two minutes, and a page that fails
// changes nothing.
func TestTheReaderAsksASharedPageOnce(t *testing.T) {
	var hits atomic.Int32

	body := `{"page":{"url":"https://status.example"},"incidents":[{"id":"a","name":"Errors","status":"investigating","incident_updates":[{"status":"investigating","body":"Looking.","created_at":"2026-12-22T18:00:00Z"}]}]}`

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)

		if !strings.HasSuffix(r.URL.Path, "/api/v2/incidents.json") {
			t.Errorf("asked for %s", r.URL.Path)
		}

		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	mk := func(id uint32, frag, owner string) *catalog.Service {
		s := service(catalog.OfficialSpec{Format: "statuspage", URL: srv.URL + "/api/v2/summary.json" + frag, Page: srv.URL, Owner: owner})
		s.ID = id

		return s
	}

	c := &catalog.Catalog{Services: []*catalog.Service{mk(1, "#component=Code", "Acme"), mk(2, "", "")}}
	now, busy := readAt, false
	book := &Book{}
	r := &Reader{
		Client: probe.NewClient(srv.Client().Transport), Keeper: &Keeper{Book: book}, Now: func() time.Time { return now },
		Catalog: func() *catalog.Catalog { return c }, Busy: func(uint32) bool { return busy },
	}

	step := func(d time.Duration, want int32) {
		t.Helper()

		now = now.Add(d)
		r.Run(context.Background())

		if got := hits.Load(); got != want {
			t.Errorf("after %v more: %d requests, want %d", d, got, want)
		}
	}

	step(0, 1)
	step(time.Minute, 1)
	step(29*time.Minute, 2)

	busy = true

	step(2*time.Minute, 3)

	page := strings.TrimPrefix(srv.URL, "https://")
	if len(book.On(page)) != 1 {
		t.Fatalf("%d records under %s", len(book.On(page)), page)
	}

	body = `<html>Bad gateway`

	step(2*time.Minute, 4)

	if len(book.On(page)) != 1 {
		t.Error("a page that failed took a record away")
	}
}

// The time of the newest reading is held at once, though it is stored once a
// day; an older reading that comes late does not take it back.
func TestTheTimeOfTheNewestReadingIsHeld(t *testing.T) {
	b := &Book{}
	i := Incident{Page: "p", VendorID: "1", Title: "T", PostedAt: readAt, FirstReadAt: readAt, ReadAt: readAt}
	b.Put([]Incident{i})

	stored := 0

	for n := 1; n <= 50; n++ {
		i.ReadAt = readAt.Add(time.Duration(n) * time.Hour)
		stored += len(b.Put([]Incident{i}))

		if got := b.On("p")[0]; !got.ReadAt.Equal(i.ReadAt) || b.Get("p/1") != got || !got.FirstReadAt.Equal(readAt) {
			t.Fatalf("after %d hours the last reading is %v", n, got.ReadAt)
		}
	}

	if stored != 2 {
		t.Errorf("stored %d times in 50 hours, want 2", stored)
	}

	i.ReadAt = readAt
	b.Put([]Incident{i})

	if got := b.Get("p/1").ReadAt; !got.Equal(readAt.Add(50 * time.Hour)) {
		t.Errorf("an older reading put the time back to %v", got)
	}
}

// A record leaves the memory when the vendor closed it 120 days ago, and is
// not taken in or stored again when its page still lists it.
func TestAnOldRecordIsLetGo(t *testing.T) {
	b := &Book{}
	rec := func(id string, closed, read time.Time) Incident {
		return Incident{Page: "p", VendorID: id, Title: id, PostedAt: readAt.Add(-300 * 24 * time.Hour), ResolvedAt: closed, Origin: OriginRead, FirstReadAt: read, ReadAt: read}
	}

	open, old, fresh := rec("open", time.Time{}, readAt), rec("old", readAt.Add(-119*24*time.Hour), readAt), rec("fresh", readAt.Add(-time.Hour), readAt)
	if n := len(b.Put([]Incident{open, old, fresh})); n != 3 || len(b.On("p")) != 3 {
		t.Fatalf("%d stored, %d held", n, len(b.On("p")))
	}

	// Two days later, by a reading of another page.
	b.Put([]Incident{{Page: "q", VendorID: "x", Title: "x", FirstReadAt: readAt, ReadAt: readAt.Add(48 * time.Hour)}})

	if b.Get("p/old") != nil || len(b.On("p")) != 2 || b.Get("p/open") == nil {
		t.Errorf("%d records held, the old one among them: %v", len(b.On("p")), b.Get("p/old") != nil)
	}

	old.ReadAt = readAt.Add(48 * time.Hour)
	if n := len(b.Put([]Incident{old})); n != 0 || b.Get("p/old") != nil {
		t.Errorf("the old one was taken in again, %d stored", n)
	}

	// The history of a page put in by hand is stored however old it is.
	old.Origin = OriginImport
	if n := len(b.Put([]Incident{old})); n != 1 || b.Get("p/old") != nil {
		t.Errorf("an import stored %d records", n)
	}
}

// pickyStore refuses the records it is told to.
type pickyStore struct {
	down  bool
	bad   string
	saved map[string]int
}

func (p *pickyStore) SaveVendorIncidents(_ context.Context, list []Incident) error {
	if p.down || slices.ContainsFunc(list, func(i Incident) bool { return i.VendorID == p.bad }) {
		return errors.New("refused")
	}

	for _, i := range list {
		p.saved[i.VendorID]++
	}

	return nil
}

func TestARecordThatCannotBeStoredKeepsNoOtherBack(t *testing.T) {
	st := &pickyStore{down: true, bad: "2", saved: map[string]int{}}

	var logged []string

	k := &Keeper{Book: &Book{}, Store: st, Logf: func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }}
	list := []Incident{{Page: "p", VendorID: "1", Title: "T"}, {Page: "p", VendorID: "2", Title: "T"}, {Page: "p", VendorID: "3", Title: "T"}}

	// The database is away: all are kept, and none is called bad.
	if k.Keep(context.Background(), list) == nil || len(k.unsent) != 3 || len(logged) != 0 {
		t.Fatalf("%d kept, logged %q", len(k.unsent), logged)
	}

	st.down = false

	if err := k.Keep(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	if st.saved["1"] != 1 || st.saved["3"] != 1 || len(k.unsent) != 0 || k.Book.Get("p/2") == nil {
		t.Errorf("saved %v, %d kept", st.saved, len(k.unsent))
	}

	if len(logged) != 1 || !strings.Contains(logged[0], "p/2") {
		t.Errorf("logged %q", logged)
	}
}

// Many lists take turns over the half hour, after a start as later, while one
// with an incident is read at once and every two minutes.
func TestTheListsTakeTurns(t *testing.T) {
	const lists, busy = 89, 40

	c := &catalog.Catalog{}

	for n := range lists {
		s := service(catalog.OfficialSpec{Format: "statuspage", URL: fmt.Sprintf("https://status%d.example/api/v2/summary.json", n)})
		s.ID = uint32(n)
		c.Services = append(c.Services, s)
	}

	var order [2][]string

	for start := range 2 {
		now := readAt
		r := &Reader{Now: func() time.Time { return now }, Catalog: func() *catalog.Catalog { return c }, Busy: func(id uint32) bool { return id == busy }}
		read := map[string][]int{}

		for minute := range 121 {
			due := r.due()
			r.running = false

			if minute == 0 && (len(due) == 0 || due[0].Page != fmt.Sprintf("status%d.example", busy)) {
				t.Fatalf("the list with an incident is not the first read: %v", due)
			}

			if len(due) > 4 {
				t.Errorf("minute %d: %d lists at once", minute, len(due))
			}

			for _, src := range due {
				read[src.Page] = append(read[src.Page], minute)
				order[start] = append(order[start], src.Page)
			}

			now = now.Add(time.Minute)
		}

		for page, at := range read {
			every := 30
			if page == fmt.Sprintf("status%d.example", busy) {
				every = 2
			}

			for n := range at {
				if at[n] != at[0]+n*every || at[0] >= 30 {
					t.Errorf("%s is read at the minutes %v", page, at)

					break
				}
			}
		}

		if len(read) != lists {
			t.Errorf("%d of %d lists were read", len(read), lists)
		}
	}

	if !slices.Equal(order[0], order[1]) {
		t.Error("another start reads the lists in another order")
	}
}

// Two lists are read at once and no more, one that is too large is an error,
// and what was over long ago is left out.
func TestAReadingIsSmall(t *testing.T) {
	var (
		mu      sync.Mutex
		at, max int
	)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		at++
		if at > max {
			max = at
		}
		mu.Unlock()

		time.Sleep(20 * time.Millisecond)

		mu.Lock()
		at--
		mu.Unlock()

		body := `{"page":{},"incidents":[{"id":"new","name":"N","status":"resolved","resolved_at":"2026-12-20T10:00:00Z"},{"id":"old","name":"O","status":"resolved","resolved_at":"2026-07-01T10:00:00Z"}]}`
		if strings.HasPrefix(r.URL.Path, "/5/") {
			body += strings.Repeat(" ", listLimit)
		}

		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	c := &catalog.Catalog{}

	for n := range 6 {
		s := service(catalog.OfficialSpec{Format: "statuspage", URL: fmt.Sprintf("%s/%d/api/v2/summary.json", srv.URL, n)})
		s.ID = uint32(n)
		c.Services = append(c.Services, s)
	}

	var logged []string

	book := &Book{}
	r := &Reader{
		Client: probe.NewClient(srv.Client().Transport), Keeper: &Keeper{Book: book}, Now: func() time.Time { return readAt },
		Catalog: func() *catalog.Catalog { return c }, Busy: func(uint32) bool { return true },
		Logf: func(f string, a ...any) { mu.Lock(); defer mu.Unlock(); logged = append(logged, fmt.Sprintf(f, a...)) },
	}
	r.Run(context.Background())

	if max != 2 {
		t.Errorf("%d lists were read at once, want 2", max)
	}

	if len(logged) != 1 || !strings.Contains(logged[0], "larger than 4 MB") {
		t.Errorf("logged %q", logged)
	}

	page := strings.TrimPrefix(srv.URL, "https://")
	if book.Get(page+"/new") == nil || book.Get(page+"/old") != nil {
		t.Errorf("%d records held", len(book.On(page)))
	}
}
