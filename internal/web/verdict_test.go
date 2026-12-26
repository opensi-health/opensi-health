package web

import (
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/engine"
	"github.com/opensi-health/opensi-health/internal/status"
)

// When a provider's own page and our own checks both have a reading, the page
// says in one sentence what each of them says: that they agree, or which one
// reports a problem. With one reading only there is nothing to compare.
func TestVerdictSaysWhatEachSourceSays(t *testing.T) {
	t.Parallel()

	O, D, M, N := status.Operational, status.Degraded, status.Major, status.NoData

	tests := []struct {
		name               string
		measured, official status.Status
		want               string
		agree              bool
		// reach: our only check is that the API server answers. It runs no
		// model, so it never agrees that the service works (I17).
		reach bool
	}{
		{"both fine", O, O, "The official Acme status page and our own checks agree: no problem.", true, false},
		{"both bad", D, M, "The official Acme status page and our own checks agree: there is a problem.", true, false},
		{"the page reports one, we do not see it", O, D, "The official Acme status page reports a problem. Our own checks are answered normally.", false, false},
		{"we see one, the page does not report it", M, O, "Our own checks find a problem. The official Acme status page reports none.", false, false},
		{"only the page", N, D, "", false, false},
		{"only our checks", D, N, "", false, false},
		{"neither", N, N, "", false, false},
		{"reach: both fine", O, O, "The official Acme status page reports no problem, and Acme’s API server answers our checks. " + reachNote, true, true},
		{"reach: both bad", M, M, "The official Acme status page reports a problem, and Acme’s API server does not answer our checks.", true, true},
		{"reach: the page reports one", O, M, "The official Acme status page reports a problem. Its API server still answers our checks, which run no model.", false, true},
		{"reach: the server does not answer", M, O, "Its API server does not answer our checks. The official Acme status page reports no problem.", false, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := &engine.Service{Def: &catalog.Service{Name: "Acme"}, Measured: tc.measured, Official: tc.official}
			if !tc.reach {
				v.Models = []*engine.Model{{}}
			}

			got := verdictOf(v)
			if got.Text != tc.want || got.Agree != tc.agree {
				t.Errorf("verdict = %q (agree %v), want %q (agree %v)", got.Text, got.Agree, tc.want, tc.agree)
			}

			if strings.Contains(strings.ToLower(got.Text), "calm") {
				t.Errorf("the sentence says a word the site does not use: %q", got.Text)
			}
		})
	}
}
