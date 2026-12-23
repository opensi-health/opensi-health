package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
)

// causeAfter is the cause that stands once the updates are read by the
// incident manager's rule, or "-". seed is the company that an earlier update
// named, or "none".
func causeAfter(c *catalog.Catalog, seed, text string) string {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	var updates []probe.Said
	if seed != "none" {
		updates = append(updates, probe.Said{At: at.Add(time.Minute), Text: "We are seeing errors due to an ongoing " + c.NameOf(seed) + " outage."})
	}

	for i, u := range strings.Split(text, " || ") {
		updates = append(updates, probe.Said{At: at.Add(time.Duration(i+2) * time.Minute), Text: u})
	}

	cause, named, denied := "-", time.Time{}, map[string]time.Time{}

	for _, r := range (&Engine{}).remarks(c, c.Service("notion"), "Elevated errors", at, probe.Words{Updates: updates}) {
		kind, upstream := r.Kind, r.Upstream

		if kind == incident.RemarkTakenBack {
			if cause == "-" || !r.At.After(named) {
				continue
			}

			kind, upstream = incident.RemarkDenial, cause
		}

		switch kind {
		case incident.RemarkDenial:
			denied[upstream] = r.At
			if cause == upstream {
				cause = "-"
			}
		case incident.RemarkCause:
			if d, ok := denied[upstream]; ok && !d.Before(r.At) {
				continue
			}

			if cause == "-" || cause != upstream && r.At.After(named) {
				cause, named = upstream, r.At
			}
		}
	}

	return cause
}

// loadRows is the catalog as shipped.
func loadRows(t *testing.T) *catalog.Catalog {
	t.Helper()

	files := map[string][]byte{}

	paths, err := filepath.Glob("../../catalog/*.yaml")
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range paths {
		if files[filepath.Base(p)], err = os.ReadFile(p); err != nil {
			t.Fatal(err)
		}
	}

	c, err := catalog.Parse(files, map[string]bool{"official": true, "http": true, "tcp": true, "cdn": true, "gateway": true, "hosting": true, "llm.anthropic": true, "llm.bedrock": true, "llm.gemini": true, "llm.openai": true, "model-provider": true, "other": true, "sign-in": true})
	if err != nil {
		t.Fatal(err)
	}

	return c
}

// Each row of testdata/takeback.tsv is updates as a status page may write
// them, the cause that should stand after them, and the cause that v0.1.11
// gave. No row may be read right there and wrong here.
func TestI72NoSentenceIsReadWorseThanBefore(t *testing.T) {
	c := loadRows(t)

	data, err := os.ReadFile("testdata/takeback.tsv")
	if err != nil {
		t.Fatal(err)
	}

	rows := 0

	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}

		f := strings.Split(line, "\t") // seed, expected, v0.1.11, updates
		if len(f) != 4 {
			t.Fatalf("row %q", line)
		}

		rows++

		if got := causeAfter(c, f[0], f[3]); got != f[1] && f[2] == f[1] {
			t.Errorf("%q: cause %q, want %q as before", f[3], got, f[1])
		}
	}

	if rows < 700 {
		t.Errorf("%d rows", rows)
	}
}
