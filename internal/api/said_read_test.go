package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/engine"
)

// uptime_90d comes with the number of days it covers, and is left out with no
// figure; the OpenAPI document says both.
func TestI107TheAPISaysHowManyDaysAFigureCovers(t *testing.T) {
	f := newFixture(t)
	s := f.Engine.Snapshot().Public()
	v := *s.Services[0]

	today := time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC)
	v.Days = []engine.Day{{Date: today.AddDate(0, 0, -1)}, {Date: today, Measured: true, Checks: 200}}
	v.Has90d, v.Uptime90d = true, 1

	read := func() string {
		b, err := json.Marshal(f.serviceJSON(&v, false))
		if err != nil {
			t.Fatal(err)
		}

		return string(b)
	}

	if got := read(); !strings.Contains(got, `"uptime_90d_days":1`) {
		t.Errorf("no days beside the figure: %s", got)
	}

	v.Has90d = false
	if got := read(); strings.Contains(got, "uptime_90d") {
		t.Errorf("a figure from too few checks: %s", got)
	}
}
