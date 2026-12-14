package incident

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/wording"
)

// The site's wording rule for what an incident says of itself, measured and
// from the official page only: its title, its summary and every line of its
// timeline, from the first bad window to the recovery.
func TestNoIncidentTextSaysAIOrSI(t *testing.T) {
	n := 0

	read := func(what, text string) {
		t.Helper()

		if strings.TrimSpace(text) == "" {
			t.Errorf("%s: nothing to read", what)
		}

		for _, s := range wording.Slips(text) {
			t.Errorf("%s: %q", what, s)
		}

		n++
	}

	for name, see := range map[string]func(status.Status) Observation{
		"measured": func(s status.Status) Observation { return obs(s, true) },
		"official": official,
	} {
		for _, worst := range []status.Status{status.Degraded, status.Partial, status.Major} {
			m := NewManager()

			var last Incident

			for i, s := range []status.Status{worst, worst, worst, status.Major, worst, status.Operational, status.Operational, status.Operational, status.Operational} {
				o := see(s)
				o.OfficialBad, o.Reports, o.Baseline = o.OfficialBad || i > 2 && s.Bad(), 40*i, 2

				for _, ev := range m.Observe(o, at(i*2)) {
					last = ev.Incident
					what := name + " " + worst.Label() + " " + string(ev.Kind)

					read(what+" title", Title(&last))
					read(what+" summary", Summarise(&last, at(i*2)))
					read(what+" stored summary", last.Summary)
				}
			}

			if len(last.Detail.Timeline) < 2 {
				t.Fatalf("%s %s: a timeline of %d lines", name, worst.Label(), len(last.Detail.Timeline))
			}

			for _, e := range last.Detail.Timeline {
				read(name+" "+worst.Label()+" timeline", e.Text)
			}
		}
	}

	for _, code := range []string{"bom", "iad", "fra", "sin", "nope", ""} {
		if name := RegionName(code); name != "" {
			read("region "+code, name)
		}
	}

	if n < 40 {
		t.Fatalf("only %d texts were read", n)
	}
}
