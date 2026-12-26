package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/container"
	"gofr.dev/pkg/gofr/http/response"
	"gofr.dev/pkg/gofr/logging"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// An operator reads off which two settings give their own address, before
// anything is set. The page loads nothing that could record it, and no other
// admin page shows an address.
func TestAnOperatorReadsOffTheirAddress(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{})
	w.PostHogKey, w.PostHogHost, w.PostHogAssets = "phc_test", "https://ph.example.test", "https://pa.example.test"
	who := Viewer{SignedIn: true, Email: "a@example.com", Admin: true, CSRF: "tok"}
	w.Viewer = func(*gofr.Context) Viewer { return who }

	page := func(path string, o httpx.Options) (body, cache string) {
		q := httptest.NewRequest("GET", path, nil)
		q.RemoteAddr = "10.0.0.1:55"
		q.Header.Set("X-Forwarded-For", "198.51.100.7, 10.0.0.2")

		rec := httptest.NewRecorder()

		httpx.Middleware(o)(http.HandlerFunc(func(rw http.ResponseWriter, q *http.Request) {
			res, err := w.admin(&gofr.Context{Context: q.Context(), Request: request{}, Container: &container.Container{Logger: logging.NewMockLogger(logging.FATAL)}})
			if err != nil && who.Admin {
				t.Fatal(err)
			}

			if f, ok := res.(response.File); ok {
				body = string(f.Content)
			}

			rw.WriteHeader(200)
		})).ServeHTTP(rec, q)

		return body, rec.Header().Get("Cache-Control")
	}

	const inUse = `<span class="pill pill-ok">`

	row := func(address, header, hops, now string) string {
		set := "With neither set"
		if header != "" {
			set = `<span class="mono">CLIENT_IP_HEADER=` + header + `</span> <span class="mono">CLIENT_IP_HOPS=` + hops + `</span>`
		}

		return `<b class="mono">` + address + `</b><p>` + set + `</p></div>` + now
	}

	unset, cache := page("/admin/config", httpx.Options{})
	mustHave(t, "nothing set", unset, row("10.0.0.1", "", "", inUse),
		row("10.0.0.2", "X-Forwarded-For", "1", "</div>"), row("198.51.100.7", "X-Forwarded-For", "2", "</div>"))

	if !strings.Contains(cache, "no-store") {
		t.Errorf("the page may be kept: %q", cache)
	}

	if strings.Contains(unset, "phc_test") || strings.Contains(unset, "may not fit") {
		t.Error("the page loads analytics, or says that nothing set is wrong")
	}

	set, _ := page("/admin/config", httpx.Options{IPHeader: "X-Forwarded-For", IPHops: 2})
	mustHave(t, "set right", set, row("10.0.0.1", "", "", "</div>"), row("198.51.100.7", "X-Forwarded-For", "2", inUse))

	high, _ := page("/admin/config", httpx.Options{IPHeader: "X-Forwarded-For", IPHops: 5})
	mustHave(t, "set too high", high, "The setting may not fit: the list is shorter than that. Your address is read as 10.0.0.2.")

	other, _ := page("/admin", httpx.Options{})
	if strings.Contains(other, "198.51.100.7") || !strings.Contains(other, "phc_test") {
		t.Error("/admin shows an address, or this test proves nothing about analytics")
	}

	who.Admin = false
	if body, _ := page("/admin/config", httpx.Options{}); strings.Contains(body, "198.51.100.7") || strings.Contains(body, "CLIENT_IP") {
		t.Error("someone who is no operator sees the table")
	}
}

// A page that is not there is the site's own page also for a caller that does
// not say which path it was.
func TestTheErrorPageNeedsNoPath(t *testing.T) {
	t.Parallel()

	w, _ := siteFrom(t, fixture{})
	w.Viewer = func(*gofr.Context) Viewer { return Viewer{SignedIn: true, Email: "a@example.com", CSRF: "tok"} }

	for _, d := range []map[string]any{{"Code": 404, "Message": "There is nothing here."}, {"Code": 404, "Message": "There is nothing here.", "Path": "/admin/audit"}} {
		p := w.page("404", "", "/")
		p.D = d

		body, err := w.html("error", p)
		if err != nil {
			t.Fatalf("%v: %v", d, err)
		}

		mustHave(t, "the 404 page", string(body), "That page isn’t here", "There is nothing here.")
	}
}
