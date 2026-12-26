package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// A service we track that nothing could be read of yet has no page to show.
// The answer is "try again" (503) and never "we don't track it" (404), which
// is untrue and takes the address out of search engines.
func TestAServiceNotReadYetIsNotSaidToBeUntracked(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{silent: []string{"replit"}})

	var slug string

	for _, v := range w.Engine.Snapshot().Services {
		if !present(v) {
			slug = v.Def.Slug

			break
		}
	}

	if slug == "" {
		t.Skip("every service of the fixture has a reading")
	}

	err := w.unknown(slug)
	he, ok := err.(httpx.Error) //nolint:errorlint // returned unwrapped

	if !ok || he.Code != http.StatusServiceUnavailable || strings.Contains(he.Message, "don’t track") {
		t.Errorf("%s: %v", slug, err)
	}

	if he, ok := w.unknown("no-such-service").(httpx.Error); !ok || he.Code != http.StatusNotFound { //nolint:errorlint // as above
		t.Errorf("a name we do not know must stay a 404")
	}
}
