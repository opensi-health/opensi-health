package finder

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
)

// Row is a company that is not ready, and why.
type Row struct {
	R   Result
	Why string
}

// Report is one run, sorted by what is to be done.
type Report struct {
	At      time.Time
	Ready   []Result // for the catalog
	Wait    []Row    // settled once; the next run decides
	Person  []Row    // a person has to look
	Missing []Row    // no status data; the website check could cover it
	Dead    []string // sources of the catalog that stopped answering
	Looked  int
}

// Sort notes the results of a run and says what each is ready for.
func Sort(c *catalog.Catalog, st *State, results []Result, now time.Time) *Report {
	rep := &Report{At: now}

	// Two names that lead to one page are one service, or a product of
	// another: which, is for a person.
	pages := map[string]int{}

	for _, r := range results {
		if h := siteOf(r.URL); h != "" {
			pages[h]++
		}
	}

	looked := map[string]bool{}

	for _, r := range results {
		if r.Slug == "" || Known(c, r) != "" {
			continue
		}

		rep.Looked++
		looked[r.Slug] = true

		if r.Review == "" && r.URL != "" {
			if s := SharedWith(c, r); s != "" {
				r.Review = "the catalog already reads this page, for " + s
			} else if pages[siteOf(r.URL)] > 1 {
				r.Review = "another company on the list leads to the same page"
			}
		}

		st.Note(r, now)

		if r.Missing != "" {
			rep.Missing = append(rep.Missing, Row{r, r.Missing})

			continue
		}

		ok, why, person := st.Ready(r.Slug)

		switch {
		case ok:
			rep.Ready = append(rep.Ready, r)
		case person:
			rep.Person = append(rep.Person, Row{r, why})
		default:
			rep.Wait = append(rep.Wait, Row{r, why})
		}
	}

	// The catalog lists what it reads in the order of its files, model
	// makers and AI products first: A before B before C.
	sort.SliceStable(rep.Ready, func(i, j int) bool { return rep.Ready[i].Test < rep.Ready[j].Test })

	st.Forget(looked)
	st.Prune(c)

	rep.Dead = st.Dead()

	return rep
}

// FoundFile is the catalog file that the finder's entries are kept in.
const FoundFile = "catalog/zz_found.yaml"

const foundHead = "# Found by cmd/finder: each page answered on two runs, names the company and is its own.\n"

// Catalog is FoundFile with this run's ready entries after those it already
// has. An entry that was merged is in the catalog, so a later run does not
// find it again: writing only what a run found would take it out.
func (r *Report) Catalog(kept []byte) []byte {
	var y strings.Builder

	if len(bytes.TrimSpace(kept)) == 0 {
		y.WriteString(foundHead)
	} else {
		y.WriteString(strings.TrimRight(string(kept), "\n") + "\n")
	}

	for _, x := range r.Ready {
		y.WriteString("\n" + YAML(x))
	}

	return []byte(y.String())
}

// Files are what a run leaves for a person.
func (r *Report) Files() map[string][]byte {
	return map[string][]byte{
		"found.yaml":  r.Catalog(nil),
		"person.csv":  table(append(append([]Row{}, r.Person...), r.Wait...)),
		"missing.csv": table(r.Missing),
		"report.md":   []byte(r.Summary()),
	}
}

func table(rows []Row) []byte {
	var b bytes.Buffer

	w := csv.NewWriter(&b)
	_ = w.Write([]string{"name", "domain", "category", "ai_test", "format", "url", "state", "why"})

	for _, x := range rows {
		rec := []string{x.R.Name.Name, x.R.Name.Domain, string(x.R.Category), x.R.Test, x.R.Format, x.R.URL, x.R.State, x.Why}
		for i := range rec {
			// A spreadsheet runs a cell that opens with one of these.
			if strings.HasPrefix(rec[i], "=") || strings.HasPrefix(rec[i], "+") || strings.HasPrefix(rec[i], "-") || strings.HasPrefix(rec[i], "@") {
				rec[i] = "'" + rec[i]
			}
		}

		_ = w.Write(rec)
	}

	w.Flush()

	return b.Bytes()
}

// Summary is the run in a few lines.
func (r *Report) Summary() string {
	var b strings.Builder

	fmt.Fprintf(&b, "Finder run %s\n\n", r.At.Format("2006-01-02 15:04 UTC"))
	fmt.Fprintf(&b, "- Looked up: %d\n- Ready for the catalog: %d\n- Answered once, waiting for a second run: %d\n- For a person: %d\n- No readable status data: %d\n",
		r.Looked, len(r.Ready), len(r.Wait), len(r.Person), len(r.Missing))

	if len(r.Ready) > 0 {
		b.WriteString("\nBefore merging, a person compares each service's reading with its public status page: " +
			"a feed is read by its newest entry, which may hide an open one.\n")
		b.WriteString("\nThe ready services are offered in a pull request from a finder/found- branch; while one is open, no other is made. " +
			"Before merging: give each a badge line in README.md and update the counts in internal/probe/kinds/all/all_test.go and smoke/terms_test.go. " +
			"To turn one down for good, add it to data/finder/declined.csv: closing the pull request alone does not.\n\n")
	}

	if len(r.Dead) > 0 {
		fmt.Fprintf(&b, "- Sources we read that failed %d runs in a row: %s\n", DeadRuns, strings.Join(r.Dead, ", "))
	}

	b.WriteString("\nThe lists for a person, person.csv and missing.csv, are in data/finder/ on the finder/results branch.\n")

	return b.String()
}

// Bytes is the state as it is kept.
func (s *State) Bytes() []byte {
	b, _ := json.MarshalIndent(s, "", " ")

	return append(b, '\n')
}
