package account

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/status"
)

func manyIncidents(earlier int, names ...string) DigestFacts {
	f := DigestFacts{From: monday.AddDate(0, 0, -7), To: monday}

	for i, n := range names {
		f.Incidents = append(f.Incidents, DigestIncident{
			Service: n, Severity: "Major outage", Level: status.Major, InWeek: time.Duration(len(names)-i) * time.Hour,
			Started: monday.Add(-time.Duration(i+1) * time.Hour), Lasted: "1 h", Earlier: i < earlier,
		})
	}

	return f
}

func weekSubject(f DigestFacts) string {
	s, _ := DigestText(f, "https://health.example")

	return s
}

// A busy week counts those that began earlier apart, as a quiet one does.
func TestABusyWeeksSubjectCountsOnlyWhatStartedInIt(t *testing.T) {
	names := []string{"A", "B", "C", "D", "E"}

	for earlier, want := range map[int]string{
		0: "5 incidents in 7 days, worst at A",
		2: "3 incidents in 7 days, and 2 that began earlier, worst at A",
		5: "5 incidents that began earlier, worst at A",
	} {
		if got := weekSubject(manyIncidents(earlier, names...)); got != want {
			t.Errorf("subject %q, want %q", got, want)
		}
	}
}

func TestAnExactTieNamesNoWorst(t *testing.T) {
	f := manyIncidents(0, "A", "B", "C", "D")
	f.Incidents[1].InWeek = f.Incidents[0].InWeek

	if got := weekSubject(f); got != "4 incidents in 7 days" {
		t.Errorf("subject %q", got)
	}

	// Both of the one service: it is still the one that had it worst.
	f.Incidents[1].Service = "A"

	if got := weekSubject(f); got != "4 incidents in 7 days, worst at A" {
		t.Errorf("subject %q", got)
	}
}

func TestJoinedNamesInASubjectStayApart(t *testing.T) {
	f := manyIncidents(0, "Cursor", "Mistral")
	f.Incidents[0].Also = []string{"Windsurf", "Devin"}

	if got := weekSubject(f); !strings.HasSuffix(got, ": Cursor, Devin and Windsurf; Mistral") {
		t.Errorf("subject %q", got)
	}
}
