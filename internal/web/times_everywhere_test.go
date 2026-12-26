package web_test

import (
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/mcp"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/vendor"
	"github.com/opensi-health/opensi-health/internal/web"
)

// I122 in docs/INVARIANTS.md: the incident's page, the month's report and
// its file, the feed and MCP give one start, one end and one length for one
// incident. The data API is held to the same times in its own package.
func TestI122EveryReaderGivesTheSameTimes(t *testing.T) {
	t.Parallel()

	w := web.VendorSite(t)
	now := w.Now()
	svc := w.Config.Get().Catalog.Service("anthropic")
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return day.Add(time.Duration(h*60+m) * time.Minute) }

	cases := []struct {
		id                     uint64
		name                   string
		from, to               time.Time
		length, words, timesBy string
	}{
		{1, "a stated window", at(9, 40), at(10, 20), "40", "40 min", "provider"},
		{2, "the times of the list", at(12, 0), at(12, 40), "40", "40 min", "provider"},
		{3, "our own", at(14, 0), at(14, 40), "40", "40 min", "our reading"},
		{4, "an end we read", at(16, 0), at(16, 43), "43", "43 min", "start: provider; end: our reading"},
	}

	var (
		list    []incident.Incident
		records []vendor.Incident
	)

	add := func(id uint64, hour int, change func(*incident.Incident, *vendor.Incident)) {
		name := "times-" + strconv.FormatUint(id, 10)
		i := incident.Incident{ID: id, ServiceID: svc.ID, Service: svc.Slug, ServiceName: svc.Name, Severity: status.Partial,
			StartedAt: at(hour, 2), ResolvedAt: at(hour, 43), OfficialStartedAt: at(hour, 0),
			Detail: incident.Detail{Source: incident.SourceOfficial, OfficialTitle: "Errors " + name, VendorID: name, VendorStarted: at(hour, 0), MinSuccess: 1,
				DurationSource: incident.DurationRead}}
		r := vendor.Incident{Page: "status.claude.com", VendorID: name, Title: "Errors " + name, Parts: []string{"claude.ai"},
			PostedAt: at(hour, 0), ResolvedAt: at(hour, 40), FirstReadAt: now, ReadAt: now,
			Updates: []vendor.Update{{At: at(hour, 0), State: "investigating", Text: "We are looking."}, {At: at(hour, 40), State: "resolved", Text: "Over."}}}
		change(&i, &r)
		i.Summary = incident.Summarise(&i, now)
		list, records = append(list, i), append(records, r)
	}

	add(1, 10, func(_ *incident.Incident, r *vendor.Incident) {
		r.ImpactStart, r.ImpactEnd, r.ImpactFrom = at(9, 40), at(10, 20), vendor.FromPage
	})
	add(2, 12, func(*incident.Incident, *vendor.Incident) {})
	add(3, 14, func(i *incident.Incident, r *vendor.Incident) {
		i.Detail = incident.Detail{VendorID: r.VendorID, MinSuccess: 0.4, Series: []incident.Point{{At: at(14, 0), Success: 0.4}}}
		i.StartedAt, i.ResolvedAt = at(14, 0), at(14, 40)
	})
	add(4, 16, func(_ *incident.Incident, r *vendor.Incident) {
		r.ResolvedAt, r.Updates = time.Time{}, r.Updates[:1]
	})

	w.Vendor.Put(records)
	w.Engine.LoadIncidents(list)
	w.Engine.ApplyVendor(w.Vendor, now, nil)
	w.Engine.Build(now)

	rep := web.NewReports().Get(w.Engine.Snapshot().Public(), "2026-12", now)

	rows, err := csv.NewReader(strings.NewReader(web.Get(t, w.ReportFile(), map[string]string{"month": "2026-12"}, nil))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}

	var feed struct {
		Items []struct {
			Link        string `xml:"link"`
			Description string `xml:"description"`
		} `xml:"channel>item"`
	}

	if err := xml.Unmarshal([]byte(web.Get(t, w.Feed(), nil, nil)), &feed); err != nil {
		t.Fatal(err)
	}

	tools := mcp.New(mcp.Deps{Engine: w.Engine, Now: w.Now, BaseURL: w.BaseURL})
	answer := web.Get(t, tools.Post, nil, nil, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_incidents","arguments":{"service":"anthropic","limit":50}}}`))

	var told struct {
		Result struct {
			Structured struct {
				Incidents []mcp.IncidentOut `json:"incidents"`
			} `json:"structuredContent"`
		} `json:"result"`
	}

	if err := json.Unmarshal([]byte(answer), &told); err != nil {
		t.Fatal(err)
	}

	const stamp = "2 Jan 2006, 15:04 UTC"

	for _, c := range cases {
		page := web.IncidentBody(t, w, int(c.id))
		for _, want := range []string{c.from.Format(stamp), c.to.Format(stamp), ">" + c.words + "<"} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: the page lacks %q", c.name, want)
			}
		}

		found := false

		for _, it := range rep.List {
			if it.ID != c.id {
				continue
			}

			found = true

			if !it.Start.Equal(c.from) || !it.End.Equal(c.to) || it.Length != c.to.Sub(c.from) {
				t.Errorf("%s: the report has %v to %v, %v", c.name, it.Start, it.End, it.Length)
			}
		}

		if !found {
			t.Errorf("%s: not in the report", c.name)
		}

		found = false

		for _, row := range rows[1:] {
			if row[2] != c.from.Format(time.RFC3339) {
				continue
			}

			found = true

			if row[3] != c.to.Format(time.RFC3339) || row[4] != c.length || row[5] != c.timesBy {
				t.Errorf("%s: the file has %q", c.name, row[2:6])
			}
		}

		if !found {
			t.Errorf("%s: no line in the file starts at %v", c.name, c.from)
		}

		found = false

		for _, it := range told.Result.Structured.Incidents {
			if it.ID == c.id {
				found = true

				if !it.StartedAt.Equal(c.from) || it.ResolvedAt == nil || !it.ResolvedAt.Equal(c.to) || (c.id != 3 && !strings.Contains(it.Summary, c.words)) {
					t.Errorf("%s: MCP has %v to %v, %q", c.name, it.StartedAt, it.ResolvedAt, it.Summary)
				}
			}
		}

		if !found {
			t.Errorf("%s: not in MCP's answer", c.name)
		}

		// The feed says the length, and the start where it is not ours.
		for _, it := range feed.Items {
			if strings.HasSuffix(it.Link, "/incidents/"+strconv.FormatUint(c.id, 10)) && c.id != 3 && !strings.Contains(it.Description, c.words) {
				t.Errorf("%s: the feed says %q", c.name, it.Description)
			}
		}
	}
}
