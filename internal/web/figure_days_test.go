package web

import (
	"io/fs"
	"strings"
	"testing"
	"time"

	opensi "github.com/opensi-health/opensi-health"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// I33: the span a long-run figure states counts the days that have a figure
// of ours, not the days the strip colours. An incident read from the
// provider's page gives a day a colour and no figure: 2 days of calls after
// 68 days of the provider's incidents are "2 days", not "70 days".
func TestI33AFiguresSpanCountsOnlyTheDaysWithAFigure(t *testing.T) {
	t.Parallel()

	today := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	days := make([]engine.Day, engine.DaySlots)

	for i := range days {
		days[i] = engine.Day{Date: today.AddDate(0, 0, i-len(days)+1), Status: status.NoData}
	}

	days[20].Status = status.Major // an incident from the official page, no figure

	for _, i := range []int{len(days) - 2, len(days) - 1} {
		days[i].Status, days[i].Measured, days[i].Uptime = status.Operational, true, 1
	}

	if got := FigureDays(days); got != 2 {
		t.Errorf("FigureDays = %d, want 2", got)
	}

	if got := len(KnownDays(days)); got != len(days)-20 {
		t.Fatalf("the strip shows %d days, want %d", got, len(days)-20)
	}

	if got := FigureDays(nil); got != 0 {
		t.Errorf("FigureDays(nil) = %d", got)
	}

	// Every page that states a long-run span reads it from FigureDays.
	err := fs.WalkDir(opensi.WebFS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".html") {
			return err
		}

		b, err := fs.ReadFile(opensi.WebFS, path)
		if err != nil {
			return err
		}

		if strings.Contains(string(b), "daySpan (len (knownDays") {
			t.Errorf("%s states a span from the days the strip colours", path)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
