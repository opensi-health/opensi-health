// Command finder looks for the status pages of companies the catalog does
// not have, and checks the ones it does have. It changes nothing by itself:
// it writes what it found for a person to merge.
//
//	go run ./cmd/finder -names data/finder/names.csv -state state.json -out out
package main

import (
	"context"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/finder"
	"github.com/opensi-health/opensi-health/internal/probe"
	_ "github.com/opensi-health/opensi-health/internal/probe/kinds/all" // the site's own readers
	"github.com/opensi-health/opensi-health/internal/probe/kinds/official"
)

func main() {
	var (
		names   = flag.String("names", "data/finder/names.csv", "companies to look up: name,domain,category,ai_test,whole")
		no      = flag.String("declined", "data/finder/declined.csv", "companies not to look up: name,why")
		state   = flag.String("state", "", "what earlier runs saw; read, then written")
		out     = flag.String("out", "finder-out", "folder for the results")
		router  = flag.Bool("openrouter", true, "add the companies on OpenRouter's public provider list")
		watched = flag.Bool("watched", true, "also look for dead sources in the catalog")
		workers = flag.Int("workers", 8, "companies looked up at once")
	)

	flag.Parse()

	if err := run(*names, *no, *state, *out, *router, *watched, *workers); err != nil {
		log.Fatal(err)
	}
}

func run(namesPath, declinedPath, statePath, out string, router, watched bool, workers int) error {
	list, err := readNames(namesPath)
	if err != nil {
		return err
	}

	no, err := readDeclined(declinedPath)
	if err != nil {
		return err
	}

	cat, files, err := embedded()
	if err != nil {
		return err
	}

	var kept []byte
	if statePath != "" {
		if kept, err = os.ReadFile(statePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}

	st, err := finder.ParseState(kept)
	if err != nil {
		return err
	}

	client := probe.NewClient(nil)
	reader := official.New(probe.Deps{Client: client, Getenv: os.Getenv, Now: time.Now})

	if router {
		more, err := openRouter(client)
		if err != nil {
			log.Print(err) // the list of ours is looked up all the same
		}

		list = finder.Merge(list, more)
	}

	// After every source of names, so that none brings a declined one back.
	list = without(list, no)

	f := &finder.Finder{Client: client, Reader: reader, Now: time.Now}
	now := time.Now().UTC()

	results := make([]finder.Result, len(list))
	each(len(list), workers, func(i int) {
		if cat.Resolve(finder.Slug(list[i].Name)) != nil {
			return
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		results[i] = f.Look(ctx, list[i])
	})

	if watched {
		var (
			mu  sync.Mutex
			off []*catalog.Monitor
		)

		for _, m := range cat.Monitors {
			if m.Mode == catalog.ModeOfficial {
				off = append(off, m)
			}
		}

		each(len(off), workers, func(i int) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()

			got := reader.Probe(ctx, off[i])

			mu.Lock()
			defer mu.Unlock()

			st.NoteWatched(off[i].Service, got, now)
		})
	}

	rep := finder.Sort(cat, st, results, now)
	rep.Check(files, probe.Kinds())

	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}

	left, err := leave(rep, files)
	if err != nil {
		return err
	}

	for name, body := range left {
		if err := os.WriteFile(filepath.Join(out, name), body, 0o644); err != nil {
			return err
		}
	}

	if statePath != "" {
		if err := os.WriteFile(statePath, st.Bytes(), 0o644); err != nil {
			return err
		}
	}

	fmt.Print(rep.Summary())

	return nil
}

func readDeclined(path string) (map[string]bool, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()

	return parseDeclined(fh)
}

// parseDeclined reads the companies a person has turned down, by slug.
func parseDeclined(r io.Reader) (map[string]bool, error) {
	cr := csv.NewReader(r)
	cr.Comment = '#'

	rows, err := cr.ReadAll()
	if err != nil {
		return nil, err
	}

	if len(rows) == 0 || strings.Join(rows[0], ",") != "name,why" {
		return nil, errors.New("the declined list opens with name,why")
	}

	no := map[string]bool{}

	for _, row := range rows[1:] {
		slug := finder.Slug(row[0])
		if slug == "" {
			return nil, fmt.Errorf("the declined list: %q is no name", row[0])
		}

		no[slug] = true
	}

	return no, nil
}

func without(list []finder.Name, no map[string]bool) []finder.Name {
	return slices.DeleteFunc(list, func(n finder.Name) bool { return no[finder.Slug(n.Name)] })
}

// leave is what a run writes: the report's files, and the catalog's file of
// found services with the new ones added, loaded once more as a whole.
func leave(rep *finder.Report, files map[string][]byte) (map[string][]byte, error) {
	merged := rep.Catalog(files[finder.FoundFile])

	all := maps.Clone(files)
	all[finder.FoundFile] = merged

	if _, err := catalog.Parse(all, probe.Kinds()); err != nil {
		return nil, fmt.Errorf("%s with the new entries does not load: %w", finder.FoundFile, err)
	}

	out := rep.Files()
	out[filepath.Base(finder.FoundFile)] = merged

	return out, nil
}

func openRouter(c *probe.Client) ([]finder.Name, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, finder.OpenRouterURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("User-Agent", finder.UserAgent)

	resp, release, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer release()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}

	return finder.OpenRouter(body)
}

func each(n, workers int, do func(int)) {
	var wg sync.WaitGroup

	sem := make(chan struct{}, max(workers, 1))

	for i := range n {
		wg.Add(1)

		sem <- struct{}{}

		go func() {
			defer func() { <-sem; wg.Done() }()

			do(i)
		}()
	}

	wg.Wait()
}

func embedded() (*catalog.Catalog, map[string][]byte, error) {
	paths, err := fs.Glob(opensi.ConfigFS, "catalog/*.yaml")
	if err != nil {
		return nil, nil, err
	}

	files := map[string][]byte{}

	for _, p := range paths {
		if files[p], err = fs.ReadFile(opensi.ConfigFS, p); err != nil {
			return nil, nil, err
		}
	}

	c, err := catalog.Parse(files, probe.Kinds())

	return c, files, err
}

func readNames(path string) ([]finder.Name, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()

	return parseNames(fh)
}

// parseNames reads the list and refuses one that repeats a company or
// carries a category, a test or a mark it does not know.
func parseNames(r io.Reader) ([]finder.Name, error) {
	cr := csv.NewReader(r)
	cr.Comment = '#'

	rows, err := cr.ReadAll()
	if err != nil {
		return nil, err
	}

	if len(rows) == 0 || strings.Join(rows[0], ",") != "name,domain,category,ai_test,whole" {
		return nil, errors.New("the list opens with name,domain,category,ai_test,whole")
	}

	ok := map[string]bool{"": true}
	for _, c := range catalog.Categories {
		ok[string(c)] = true
	}

	var (
		out  []finder.Name
		errs []error
	)

	seen := map[string]bool{}

	for _, row := range rows[1:] {
		n := finder.Name{Name: strings.TrimSpace(row[0]), Domain: strings.ToLower(strings.TrimSpace(row[1])), Category: catalog.Category(row[2]), Test: row[3], Whole: row[4] == "yes"}

		switch slug := finder.Slug(n.Name); {
		case slug == "" || n.Domain == "":
			errs = append(errs, fmt.Errorf("%q: a name and a domain are needed", n.Name))
		case seen[slug]:
			errs = append(errs, fmt.Errorf("%q is listed twice", n.Name))
		case !ok[row[2]]:
			errs = append(errs, fmt.Errorf("%q: unknown category %q", n.Name, row[2]))
		case n.Test != "" && n.Test != "A" && n.Test != "B" && n.Test != "C":
			errs = append(errs, fmt.Errorf("%q: the AI test is A, B, C or empty, not %q", n.Name, n.Test))
		case row[4] != "" && row[4] != "yes":
			errs = append(errs, fmt.Errorf("%q: whole is yes or empty, not %q", n.Name, row[4]))
		default:
			seen[slug] = true

			out = append(out, n)
		}
	}

	sort.SliceStable(out, func(i, j int) bool { return finder.Slug(out[i].Name) < finder.Slug(out[j].Name) })

	return out, errors.Join(errs...)
}
