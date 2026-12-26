// The prober reads texts with this package, so its test stands outside it.
package vendor_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/official"
	"github.com/opensi-health/opensi-health/internal/vendor"
)

// I120 in docs/INVARIANTS.md: a record goes by the id that the status reading
// gives the same incident, so our incidents find theirs by it. Each list is
// read as the prober reads it while its incidents are news, and every id the
// prober gives is asked for.
func TestI120ARecordGoesByTheIDOfTheStatusReading(t *testing.T) {
	for _, c := range []struct {
		file, format, part, page, now string
	}{
		{"openrouter.xml", "rss", "", "status.openrouter.ai", "2026-12-22 19:00"},
		{"xai.xml", "rss", "#component=Grok%20Build", "status.x.ai", "2026-12-21 08:30"},
		{"xai.xml", "rss", "#component=Grok%20API", "status.x.ai", "2026-12-21 08:30"},
		{"xai.xml", "rss", "#component=Grok", "status.x.ai", "2026-12-26 03:00"},
		{"hf.xml", "rss", "", "status.huggingface.co", "2026-11-13 09:00"},
		{"deepseek.xml", "rss", "", "status.deepseek.com", "2026-12-16 09:00"},
		{"neon.xml", "rss", "", "neonstatus.com", "2026-11-14 09:00"},
		{"gcloud.json", "gcloud", "", "status.cloud.google.com", "2026-03-05 00:00"},
		{"modal.json", "betterstack", "", "status.modal.com", "2026-12-09 11:00"},
		{"aws.json", "awshealth", "", "health.aws.amazon.com", "2026-12-22 19:00"},
	} {
		body, err := os.ReadFile("testdata/" + c.file)
		if err != nil {
			t.Fatal(err)
		}

		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))

		now, err := time.Parse("2006-01-02 15:04", c.now)
		if err != nil {
			t.Fatal(err)
		}

		p := official.New(probe.Deps{
			Client: probe.NewClient(srv.Client().Transport), Now: func() time.Time { return now }, Getenv: func(string) string { return "" },
		})

		r := p.Probe(context.Background(), &catalog.Monitor{ID: 1, Kind: "official", Mode: catalog.ModeOfficial, Format: c.format, Target: srv.URL + "/list" + c.part})
		srv.Close()

		if r.Official == nil {
			t.Fatalf("%s: the prober read nothing: %+v", c.file, r)
		}

		list, err := vendor.Parse(c.format, body, c.page, "https://"+c.page, now)
		if err != nil {
			t.Fatal(err)
		}

		var held []*vendor.Incident
		for i := range list {
			held = append(held, &list[i])
		}

		ids := map[string]string{}
		for _, n := range append(probe.UnpackNotices(r.Official.Notices), probe.UnpackNotices(r.Official.LongNotices)...) {
			ids[n.ID] = n.Title
		}

		for _, e := range probe.UnpackEnded(r.Official.Ended) {
			ids[e.ID] = e.Title
		}

		if len(ids) == 0 {
			t.Errorf("%s: the prober names no incident at %s", c.file, c.now)
		}

		for id, title := range ids {
			// The end of a planned maintenance ends no incident of ours.
			if slices.ContainsFunc(held, func(i *vendor.Incident) bool { return i.Maintenance && i.Is(id) }) {
				continue
			}

			if got := vendor.Find(held, vendor.Query{ID: id, Now: now}); got == nil || !strings.Contains(title, strings.TrimSuffix(got.Title, ".")) && !strings.HasPrefix(got.Title, title[:min(20, len(title))]) {
				t.Errorf("%s: %q (%s) has the record %+v", c.file, id, title, got)
			}
		}
	}

	// A page of its own summary: an id of the page's, or the incident's address.
	body, err := os.ReadFile("testdata/fal_history.xml")
	if err != nil {
		t.Fatal(err)
	}

	list, err := vendor.Parse("instatus", body, "status.fal.ai", "https://status.fal.ai", time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}

	var fal vendor.Incident

	for _, i := range list {
		if i.VendorID == "cmp2c3m6x02l3m7mf5n63nufc" {
			fal = i
		}
	}

	for _, id := range []string{"cmp2c3m6x02l3m7mf5n63nufc", "https://status.fal.ai/incident/cmp2c3m6x02l3m7mf5n63nufc", "https://status.fal.ai/cmp2c3m6x02l3m7mf5n63nufc"} {
		if !fal.Is(id) {
			t.Errorf("the record does not go by %s", id)
		}
	}
}
