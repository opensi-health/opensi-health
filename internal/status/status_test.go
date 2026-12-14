package status

import "testing"

func TestEveryStatusHasALabelAndASlugThatRoundTrips(t *testing.T) {
	tests := []struct {
		s     Status
		label string
		slug  string
		bad   bool
	}{
		{NoData, "No data", "no-data", false},
		{Operational, "Operational", "operational", false},
		{Degraded, "Degraded", "degraded", true},
		{Partial, "Partial outage", "partial-outage", true},
		{Major, "Major outage", "major-outage", true},
	}

	for _, tc := range tests {
		if got := tc.s.Label(); got != tc.label {
			t.Errorf("%d: Label() = %q, want %q", tc.s, got, tc.label)
		}

		if got := tc.s.Slug(); got != tc.slug {
			t.Errorf("%d: Slug() = %q, want %q", tc.s, got, tc.slug)
		}

		if got := tc.s.String(); got != tc.slug {
			t.Errorf("%d: String() = %q, want %q", tc.s, got, tc.slug)
		}

		if got := tc.s.Bad(); got != tc.bad {
			t.Errorf("%s: Bad() = %v, want %v", tc.slug, got, tc.bad)
		}

		if got := Parse(tc.slug); got != tc.s {
			t.Errorf("Parse(%q) = %d, want %d", tc.slug, got, tc.s)
		}
	}
}

// A value that is not one of the five (a row written by a newer build, a
// corrupted column) must read as "no data", never panic on the label table.
func TestAnUnknownStatusReadsAsNoData(t *testing.T) {
	for _, s := range []Status{5, 200, 255} {
		if s.Label() != "No data" || s.Slug() != "no-data" {
			t.Errorf("%d: %q / %q, want the no-data label and slug", s, s.Label(), s.Slug())
		}
	}

	for _, in := range []string{"", "Operational", "major_outage", "down", " operational"} {
		if got := Parse(in); got != NoData {
			t.Errorf("Parse(%q) = %s, want no-data", in, got)
		}
	}
}

func TestWorstPicksTheMoreSevere(t *testing.T) {
	all := []Status{NoData, Operational, Degraded, Partial, Major}

	for i, a := range all {
		for j, b := range all {
			want := a
			if j > i {
				want = b
			}

			if got := Worst(a, b); got != want {
				t.Errorf("Worst(%s, %s) = %s, want %s", a, b, got, want)
			}
		}
	}
}
