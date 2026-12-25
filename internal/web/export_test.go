package web

import (
	"testing"

	"gofr.dev/pkg/gofr"
)

// For the tests of package web_test, which compare the pages with the other
// ways an incident is read.

// VendorSite is vendorSite.
func VendorSite(t *testing.T) *Web { return vendorSite(t) }

// IncidentBody is incidentBody.
func IncidentBody(t *testing.T, w *Web, id int) string { return incidentBody(t, w, id) }

// Get calls a handler of the site and gives its body.
func Get(t *testing.T, h gofr.Handler, path, header map[string]string, body ...[]byte) string {
	t.Helper()

	r := in{path: path, header: header}
	if len(body) > 0 {
		r.method, r.body = "POST", body[0]
	}

	o := do(t, h, r)
	if o.code != 200 {
		t.Fatalf("%v: %d %s", path, o.code, o.body)
	}

	return o.body
}

// Feed and ReportFile are the handlers of the incident feed and of a month's
// file.
func (w *Web) Feed() gofr.Handler       { return w.rss }
func (w *Web) ReportFile() gofr.Handler { return w.reportCSV }
