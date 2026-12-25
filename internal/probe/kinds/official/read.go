package official

import (
	"time"

	"github.com/opensi-health/opensi-health/internal/probe"
)

// Read reads a status document of one of the catalog's formats as a whole
// page, for a site that is not in the catalog.
func Read(format string, body []byte, now time.Time) (probe.OfficialState, error) {
	return parse(format, body, "", now)
}
