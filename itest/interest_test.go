//go:build integration

package itest

import (
	"io"
	"net/http"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// safari is the User-Agent of a person's browser.
const safari = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15"

// ask sends one request with the given headers and returns its status.
func (p *proc) ask(method, path string, header map[string]string) int {
	p.t.Helper()

	req, err := http.NewRequest(method, p.base+path, nil)
	if err != nil {
		p.t.Fatal(err)
	}

	for k, v := range header {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		p.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()

	_, _ = io.Copy(io.Discard, resp.Body)

	return resp.StatusCode
}

var boardTile = regexp.MustCompile(`data-service="([^"]*)"`)

// watched is the heading and the tiles of the second part of the home board.
func (p *proc) watched() (heading string, slugs []string) {
	p.t.Helper()

	code, body := p.get("/")
	if code != 200 {
		p.t.Fatalf("/ = %d", code)
	}

	page := string(body)

	at := strings.Index(page, `id="watched"`)
	if at < 0 {
		return "", nil
	}

	page = page[at:]
	if end := strings.Index(page, "</section>"); end > 0 {
		page = page[:end]
	}

	if m := regexp.MustCompile(`<h[23][^>]*>([^<]*)</h[23]>`).FindStringSubmatch(page); m != nil {
		heading = m[1]
	}

	for _, m := range boardTile.FindAllStringSubmatch(page, -1) {
		slugs = append(slugs, m[1])
	}

	return heading, slugs
}

// Page opens and searches are counted in memory, written with the minute's
// flush and with the flush on shutdown, and read back at boot: a restart does
// not reset the order of the home board. Crawlers, the page's own refresh and
// HEAD requests are not counted, a row older than the week is not read, and
// what boot read is not written a second time.
func TestPageCountsSurviveARestart(t *testing.T) {
	t.Parallel()

	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	first := h.start("first", name, nil)

	// After the first flush the cron jobs run, the flush on shutdown among
	// them, and the simulated services have a status.
	eventually(t, 150*time.Second, "the first flush", func() bool { return count(t, db, `SELECT COUNT(*) FROM probes`) > 0 })

	var shown []string

	eventually(t, 60*time.Second, "a board of twelve", func() bool {
		_, shown = first.watched()

		return len(shown) == 12
	})

	onBoard := map[string]bool{}
	for _, slug := range shown {
		onBoard[slug] = true
	}

	// Two providers with a page that the board does not show: one to open,
	// one to hold an old row.
	var hidden []string

	for slug, s := range first.status() {
		if !onBoard[slug] && s.Status == "operational" && first.ask("GET", "/status/"+slug, nil) == 200 {
			hidden = append(hidden, slug)
		}
	}

	if len(hidden) < 2 {
		t.Fatalf("%d operational providers are off the board (%v): the test needs two", len(hidden), hidden)
	}

	opened, old := hidden[0], hidden[1]
	id := func(slug string) int { return count(t, db, `SELECT id FROM services WHERE slug = ?`, slug) }
	sum := func(slug, col string) int {
		return count(t, db, `SELECT COALESCE(SUM(`+col+`), 0) FROM service_interest WHERE service_id = ?`, id(slug))
	}

	if n := count(t, db, `SELECT COUNT(*) FROM service_interest`); n != 0 {
		t.Fatalf("%d rows are counted before anyone opened a page: the test's own requests count", n)
	}

	person := map[string]string{"User-Agent": safari}

	for i := range 150 {
		path := "/status/" + opened
		if i%2 == 1 {
			path = "/is-" + opened + "-down"
		}

		if code := first.ask("GET", path, person); code != 200 {
			t.Fatalf("%s = %d", path, code)
		}
	}

	// None of these is a person opening a page.
	for range 20 {
		first.ask("GET", "/status/"+opened, nil) // Go's own client
		first.ask("GET", "/status/"+opened, map[string]string{"User-Agent": "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"})
		first.ask("GET", "/status/"+opened, map[string]string{"User-Agent": safari, "HX-Request": "true"})
		first.ask("HEAD", "/status/"+opened, person)
		first.ask("GET", "/tools?q="+opened, map[string]string{"User-Agent": "curl/8.7.1"})
	}

	// The minute's flush writes them.
	eventually(t, 150*time.Second, "the flush of the page counts", func() bool { return sum(opened, "opens") == 150 })

	// More opens and one search, then the stop: the flush on shutdown writes
	// what the minute's flush has not.
	for range 50 {
		first.ask("GET", "/status/"+opened, person)
	}

	if code := first.ask("GET", "/tools?q="+opened, person); code < 300 || code > 399 {
		t.Fatalf("a search for %s answers %d, want a redirect to its page", opened, code)
	}

	first.stop(syscall.SIGTERM, grace+5*time.Second)

	if opens, searches := sum(opened, "opens"), sum(opened, "searches"); opens != 200 || searches != 1 {
		t.Fatalf("after the stop MySQL holds %d opens and %d searches of %s, want 200 and 1", opens, searches, opened)
	}

	if n := count(t, db, `SELECT COUNT(*) FROM service_interest WHERE service_id <> ?`, id(opened)); n != 0 {
		t.Errorf("%d rows are counted for services nobody opened", n)
	}

	// A row from before the week: boot must not read it.
	if _, err := db.Exec(`INSERT INTO service_interest (day, service_id, opens, searches) VALUES (?, ?, 1000000, 1000000)`,
		time.Now().UTC().Add(-8*24*time.Hour).Format("2006-01-02"), id(old)); err != nil {
		t.Fatal(err)
	}

	restarted := time.Now()
	second := h.start("second", name, nil)

	var (
		heading string
		after   []string
	)

	eventually(t, 60*time.Second, "the board after the restart", func() bool {
		heading, after = second.watched()

		return len(after) == 12
	})

	// The old row holds a million opens: had boot read it, that provider
	// would rank above the one opened 200 times. It may still be on the
	// board for a reason of its own (a recent incident or report), so the
	// test is where it ranks, not whether it is there.
	found, oldAt, openedAt := false, -1, -1

	for i, slug := range after {
		found = found || slug == opened

		switch slug {
		case old:
			oldAt = i
		case opened:
			openedAt = i
		}
	}

	if oldAt >= 0 && (openedAt < 0 || oldAt < openedAt) {
		t.Errorf("%s ranks above %s on the strength of a row that is 8 days old: %v", old, opened, after)
	}

	if !found {
		t.Errorf("after the restart %s is not on the board: %v", opened, after)
	}

	if heading != "Most watched" {
		t.Errorf("after the restart the heading is %q, want “Most watched”", heading)
	}

	// What boot read is not written again.
	eventually(t, 150*time.Second, "a flush of the second process", func() bool {
		return count(t, db, `SELECT COUNT(*) FROM probes WHERE at > ?`, sqlTime(restarted)) > 0
	})

	second.stop(syscall.SIGTERM, grace+5*time.Second)

	if opens, searches := sum(opened, "opens"), sum(opened, "searches"); opens != 200 || searches != 1 {
		t.Errorf("after the second stop MySQL holds %d opens and %d searches of %s, want 200 and 1 still", opens, searches, opened)
	}
}
