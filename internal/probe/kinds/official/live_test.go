package official

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"regexp"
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
// It is how a new catalog entry is checked before it is added.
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

	var wg sync.WaitGroup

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

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			s := c.ServiceByID(m.ServiceID)
			r := p.Probe(ctx, m)

			if r.Class != probe.OK || r.Official == nil {
				t.Errorf("%s: %s did not parse: class %v, HTTP %d", s.Slug, m.Target, r.Class, r.HTTP)

				return
			}

			if missing := missingComponents(ctx, client, m); len(missing) > 0 {
				t.Errorf("%s: %s has no component %q", s.Slug, m.Target, missing)

				return
			}

			t.Logf("%-22s %-11s %-10s %q %q", s.Slug, m.Format, r.Official.State, r.Official.Description, r.Official.IncidentTitle)
		}(m)
	}

	wg.Wait()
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
