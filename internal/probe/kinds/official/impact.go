package official

import (
	"strings"
	"time"

	"github.com/opensi-health/opensi-health/internal/vendor"
)

// impactSpan is the window of impact the provider stated for an incident.
// It is zero when the provider stated none we can believe.
type impactSpan struct{ from, to time.Time }

// impactWindow is the window of impact the updates of a closed incident
// state, read as the list of the vendor's incidents reads it (vendor.ImpactOf),
// so that one incident is never given two.
func impactWindow(updates []update, posted, resolved time.Time) (from, to time.Time, ok bool) {
	list := make([]vendor.Update, 0, len(updates))

	for _, u := range updates {
		list = append(list, vendor.Update{At: u.at(), State: strings.ToLower(u.Status), Text: strings.TrimSpace(plain(u.Body))})
	}

	s, _, ok := vendor.ImpactOf(list, posted, resolved)

	return s.Start, s.End, ok
}
