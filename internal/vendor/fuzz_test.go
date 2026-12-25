package vendor

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Whatever a page answers, reading it gives a list or an error.
func FuzzParse(f *testing.F) {
	files, err := filepath.Glob("testdata/*.*")
	if err != nil {
		f.Fatal(err)
	}

	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}

		if len(body) < 8000 {
			for n := range fuzzFormats {
				f.Add(byte(n), body)
			}
		}
	}

	f.Fuzz(func(_ *testing.T, n byte, body []byte) {
		_, _ = Parse(fuzzFormats[int(n)%len(fuzzFormats)], body, "s.example", "https://s.example", time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC))
	})
}

var fuzzFormats = []string{"statuspage", "incidentio", "rss", "instatus", "gworkspace", "gcloud", "awshealth", "betterstack"}

func FuzzImpact(f *testing.F) {
	for _, s := range []string{
		"Impact occurred from 4:18pm to 5:57pm PT on December 8 (00:18 to 01:57 UTC on December 9).",
		"The add-in began disappearing at 3:00am PT / 11:00 UTC on November 19, and this stopped at 11:00pm PT on November 25 / 07:00 UTC on November 26.",
		"Since 14:21 UTC, many requests are failing.",
	} {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, s string) {
		posted := time.Date(2026, 12, 9, 1, 17, 0, 0, time.UTC)
		resolved := posted.Add(time.Hour)

		if got, ok := Impact(s, posted, resolved); ok && (!got.End.After(got.Start) || got.End.After(resolved.Add(resolvedSlack)) || got.Start.After(posted.Add(postedSlack))) {
			t.Errorf("%q: %v to %v", s, got.Start, got.End)
		}

		_, _ = ImpactSince(s, posted, resolved)
	})
}
