package official

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// TestLiveCatalogSources reads every official source in the shipped catalog,
// live, through this prober, and fails for one that does not parse or, on a
// shared page, names a component the page does not have. It makes network
// calls, so it runs only when OPENSI_LIVE_CATALOG is set:
//
//	OPENSI_LIVE_CATALOG=1 go test ./internal/probe/kinds/official -run Live -v
//
// It prints one line for each source, "ok" or "FAILED" and why, and a count at
// the end. A page that reports a problem, however bad, was read: it is ok.
//
// It is how a new catalog entry is checked before it is added, and what
// .github/workflows/catalog-live.yml runs on a change to the catalog.
func TestLiveCatalogSources(t *testing.T) {
	if os.Getenv("OPENSI_LIVE_CATALOG") == "" {
		t.Skip("set OPENSI_LIVE_CATALOG=1 to read every official source live")
	}

	names, err := fs.Glob(opensi.ConfigFS, "catalog/*.yaml")
	if err != nil || len(names) == 0 {
		t.Fatalf("no embedded catalog: %v %v", names, err)
	}

	files := map[string][]byte{}

	for _, n := range names {
		b, err := fs.ReadFile(opensi.ConfigFS, n)
		if err != nil {
			t.Fatal(err)
		}

		files[n] = b
	}

	// Only this kind is registered in this package's tests; the others are
	// named so that the catalog parses. Only official monitors are probed.
	kinds := map[string]bool{catalog.KindOfficial: true, catalog.KindHTTP: true}
	for _, b := range files {
		for _, m := range kindRE.FindAllSubmatch(b, -1) {
			kinds[string(m[1])] = true
		}
	}

	c, err := catalog.Parse(files, kinds)
	if err != nil {
		t.Fatal(err)
	}

	client := probe.NewClient(nil)
	p := New(probe.Deps{Client: client, Getenv: os.Getenv, Now: time.Now})

	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		lines  = map[string]string{}
		failed []string
	)

	sem := make(chan struct{}, 8)

	for _, m := range c.Monitors {
		if m.Mode != catalog.ModeOfficial {
			continue
		}

		wg.Add(1)

		go func(m *catalog.Monitor) {
			defer wg.Done()

			sem <- struct{}{}
			defer func() { <-sem }()

			said, why := readLive(p, client, m)
			if why != "" {
				// Once more: one dropped connection is not a broken source.
				time.Sleep(liveRetry)

				said, why = readLive(p, client, m)
			}

			slug := c.ServiceByID(m.ServiceID).Slug
			line := fmt.Sprintf("ok      %-22s %s", slug, said)

			mu.Lock()
			defer mu.Unlock()

			if why != "" {
				line = fmt.Sprintf("FAILED  %-22s %s %s: %s", slug, m.Format, m.Target, why)
				failed = append(failed, slug)
			}

			lines[slug+" "+m.Target] = line
		}(m)
	}

	wg.Wait()

	for _, k := range slices.Sorted(maps.Keys(lines)) {
		fmt.Println(lines[k])
	}

	slices.Sort(failed)
	fmt.Printf("%d official sources: %d ok, %d failed\n", len(lines), len(lines)-len(failed), len(failed))

	if len(failed) > 0 {
		t.Errorf("failed: %s", strings.Join(failed, " "))
	}
}

const liveRetry = 5 * time.Second

// readLive reads one source and says what it says, or why it could not be
// read. why is empty for a page that was read, whatever state it reports.
func readLive(p probe.Prober, client *probe.Client, m *catalog.Monitor) (said, why string) {
	ctx, cancel := context.WithTimeout(context.Background(), probe.ProbeTimeout)
	defer cancel()

	r := p.Probe(ctx, m)

	switch {
	case r.Class == probe.OK && r.Official != nil:
	case r.HTTP == 0:
		return "", fmt.Sprintf("no answer (%s)", r.Class)
	case r.HTTP >= 300 && r.HTTP < 400:
		return "", fmt.Sprintf("HTTP %d: a redirect to another host, which is not followed", r.HTTP)
	case r.HTTP >= 200 && r.HTTP < 300:
		why = fmt.Sprintf("HTTP %d, but the answer is not readable as %s (%s)", r.HTTP, m.Format, r.Class)
		if missing := missingComponents(ctx, client, m); len(missing) > 0 {
			why += fmt.Sprintf("; no component %q", missing)
		}

		return "", why
	default:
		return "", fmt.Sprintf("HTTP %d (%s)", r.HTTP, r.Class)
	}

	if missing := missingComponents(ctx, client, m); len(missing) > 0 {
		return "", fmt.Sprintf("the page has no component %q", missing)
	}

	return fmt.Sprintf("%-11s %-14s %q %q", m.Format, r.Official.State, r.Official.Description, r.Official.IncidentTitle), ""
}

type answers struct {
	status int
	body   string
}

func (a answers) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: a.status, Body: io.NopCloser(strings.NewReader(a.body)), Header: http.Header{}, Request: r}, nil
}

// The live test fails for a source that cannot be read, never for what a page
// that was read reports.
func TestALivePageThatReportsAnOutageIsRead(t *testing.T) {
	m := &catalog.Monitor{ID: 1, Format: "statuspage", Target: "https://status.example.com/api/v2/summary.json"}

	read := func(status int, body string) (string, string) {
		client := probe.NewClient(answers{status, body})

		return readLive(New(probe.Deps{Client: client, Getenv: os.Getenv, Now: time.Now}), client, m)
	}

	said, why := read(200, `{"status":{"indicator":"critical","description":"Major Service Outage"},"components":[{"name":"API","status":"major_outage"}]}`)
	if why != "" || !strings.Contains(said, probe.OfficialMajor) {
		t.Errorf("an outage: %q, failed for %q", said, why)
	}

	for status, body := range map[int]string{200: "<html>gone</html>", 404: "", 503: ""} {
		if _, why := read(status, body); why == "" {
			t.Errorf("HTTP %d %q passes", status, body)
		}
	}
}

var kindRE = regexp.MustCompile(`kind:\s*([a-z.]+)`)

// missingComponents lists the components a summary-format source narrows to
// that its page does not list. A feed has no component list to check.
func missingComponents(ctx context.Context, client *probe.Client, m *catalog.Monitor) []string {
	if m.Format != "statuspage" && m.Format != "incidentio" {
		return nil
	}

	target, one := splitComponent(m.Target)

	want := append([]string(nil), m.Components...)
	if one != "" {
		want = append(want, one)
	}

	if len(want) == 0 {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return want
	}

	resp, release, err := client.Do(req)
	if err != nil {
		return want
	}
	defer release()
	defer resp.Body.Close()

	var s struct {
		Components []struct {
			Name string `json:"name"`
		} `json:"components"`
	}

	if json.NewDecoder(resp.Body).Decode(&s) != nil {
		return want
	}

	has := map[string]bool{}
	for _, c := range s.Components {
		has[strings.ToLower(strings.TrimSpace(c.Name))] = true
	}

	var missing []string

	for _, w := range want {
		if !has[strings.ToLower(strings.TrimSpace(w))] {
			missing = append(missing, w)
		}
	}

	return missing
}
