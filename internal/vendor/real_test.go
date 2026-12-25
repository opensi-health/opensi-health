package vendor

import (
	"os"
	"slices"
	"testing"
	"time"
)

var readAt = time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)

func ts(t *testing.T, s string) time.Time {
	t.Helper()

	if s == "" {
		return time.Time{}
	}

	at, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		t.Fatal(err)
	}

	return at
}

func load(t *testing.T, file, format, page, base string) map[string]Incident {
	t.Helper()

	b, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}

	list, err := Parse(format, b, page, base, readAt)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}

	out := map[string]Incident{}

	for _, i := range list {
		if i.Page != page || i.Origin != OriginRead || !i.ReadAt.Equal(readAt) || !i.FirstReadAt.Equal(readAt) {
			t.Errorf("%s: %s has page %q, origin %q, read %v", file, i.VendorID, i.Page, i.Origin, i.ReadAt)
		}

		if _, twice := out[i.VendorID]; twice {
			t.Errorf("%s: %s is two records", file, i.VendorID)
		}

		out[i.VendorID] = i
	}

	return out
}

// What each vendor's own page says of the incident was read on the page and
// compared by hand; the table is what the page says.
func TestI121RealIncidentsAreReadAsTheVendorTellsThem(t *testing.T) {
	type want struct {
		id, title, url   string
		posted, resolved string // to the minute, UTC
		from, to         string // people affected, as stated
		impact           string
		updates          int
		states           []string
		parts            []string
	}

	for _, c := range []struct {
		file, format, page, base string
		want                     []want
	}{
		{"claude_incidents.json", "statuspage", "status.claude.com", "https://status.claude.com", []want{
			{id: "2bh29nlrjdcv", title: "Elevated errors for Claude Mythos 5.2 and Claude Fable 5.2",
				url:    "https://status.claude.com/incidents/2bh29nlrjdcv",
				posted: "2026-12-18 15:27", resolved: "2026-12-18 15:59", from: "2026-12-18 15:08", to: "2026-12-18 15:27", impact: FromText,
				updates: 3, states: []string{"identified", "monitoring", "resolved"},
				parts: []string{"claude.ai", "Claude API (api.anthropic.com)", "Claude Code", "Claude Cowork"}},
			{id: "km1ylh66ddcx", title: "Some users unable to sign in with Apple on the Claude iOS app",
				url:    "https://status.claude.com/incidents/km1ylh66ddcx",
				posted: "2026-12-19 17:55", resolved: "2026-12-21 16:37", from: "2026-12-18 15:17", to: "2026-12-21 15:50", impact: FromText,
				updates: 5, parts: []string{"claude.ai"}},
			{id: "ny2cxjf1b0hr", posted: "2026-12-11 00:49", resolved: "2026-12-11 01:17", from: "2026-12-11 00:26", to: "2026-12-11 00:48", impact: FromText, updates: 3},
			{id: "9hy5kp9hjyd2", posted: "2026-12-09 01:17", resolved: "2026-12-09 02:12", from: "2026-12-09 00:18", to: "2026-12-09 01:57", impact: FromText, updates: 2},
			{id: "ghh37vs48662", posted: "2026-12-07 07:30", resolved: "2026-12-07 08:21", from: "2026-12-07 07:16", to: "2026-12-07 08:09", impact: FromText, updates: 3},
			// "The add-in began disappearing at ..., and this stopped at ...".
			{id: "3vbyqgnswwxq", posted: "2026-11-24 00:10", resolved: "2026-11-30 20:45", from: "2026-11-19 11:00", to: "2026-11-26 07:00", impact: FromText, updates: 5},
			// Posted once, when it was over.
			{id: "yl30wkjblcm6", posted: "2026-11-25 05:32", resolved: "2026-11-25 05:32", from: "2026-11-25 04:52", to: "2026-11-25 05:16", impact: FromText, updates: 1},
		}},
		{"openai_incidents.json", "incidentio", "status.openai.com", "https://status.openai.com", []want{
			{id: "01MA3JF2R6SXKN7GE5E1319J6Q", title: "Elevated errors with ChatGPT Work conversations",
				url:    "https://status.openai.com/incidents/01MA3JF2R6SXKN7GE5E1319J6Q",
				posted: "2026-12-18 03:17", resolved: "2026-12-18 03:28", from: "2026-12-18 02:02", to: "2026-12-18 03:01", impact: FromText, updates: 2},
			// Closed, opened again, closed: its resolved_at is the first close.
			{id: "01MA4ZBEKATQ731FN6HPE08YQ9", posted: "2026-12-18 16:21", resolved: "2026-12-18 20:38", updates: 4,
				states: []string{"investigating", "resolved", "investigating", "resolved"}},
			// Written up later and dated back by the vendor.
			{id: "01M9VARJQ2DT0ARA9MM5PCSP4H", posted: "2026-12-14 21:35", resolved: "2026-12-14 22:09", updates: 2},
		}},
		{"openrouter.xml", "rss", "status.openrouter.ai", "https://status.openrouter.ai", []want{
			{id: "https://status.openrouter.ai/552ca7ee-a6df-4940-ad08-3ba5c7f6affc", title: "Elevated errors on Google Gemini models",
				url:    "https://status.openrouter.ai/552ca7ee-a6df-4940-ad08-3ba5c7f6affc",
				posted: "2026-12-15 15:07", resolved: "2026-12-15 15:57", from: "2026-12-15 14:21", to: "2026-12-15 15:44", impact: FromText,
				updates: 2, states: []string{"investigating", "resolved"}},
			// "From around 04:00 UTC" is not plain.
			{id: "https://status.openrouter.ai/cc9f64ef-c37c-4739-826e-fe90dbcb7eb0", posted: "2026-12-14 05:51", resolved: "2026-12-14 06:59", updates: 2},
			// "Between approximately 11:50 and 17:11 UTC" is not either.
			{id: "https://status.openrouter.ai/73ea3746-4103-4f7d-a3f3-23b04178bfaa", posted: "2026-09-23 17:11", resolved: "2026-09-23 17:38", updates: 4},
			{id: "https://status.openrouter.ai/56272883-64dc-4c08-9f29-0476cf3bfdf3", posted: "2026-12-22 16:44", updates: 1},
			{id: "https://status.openrouter.ai/maintenances/95b5c91a-a677-44c0-a058-7b16be814585", posted: "2026-12-15 04:04", resolved: "2026-12-20 22:00", updates: 3},
		}},
		{"xai.xml", "rss", "status.x.ai", "https://status.x.ai", []want{
			// One incident the feed files three times, once for each product.
			{id: "ps_50d85c976539a3d4", title: "Degraded performance on Grok 4.7 Coding",
				posted: "2026-12-21 06:42", resolved: "2026-12-21 08:25", updates: 3,
				parts: []string{"Grok API: Chat", "Grok Build: Cloud Agents", "Grok Build: Desktop"}},
		}},
		{"fal_history.xml", "instatus", "status.fal.ai", "https://status.fal.ai", []want{
			{id: "cmp2c3m6x02l3m7mf5n63nufc", posted: "2026-05-12 07:53", resolved: "2026-05-12 09:09", updates: 4,
				states: []string{"investigating", "resolved", "investigating", "resolved"}},
		}},
		{"hf.xml", "rss", "status.huggingface.co", "https://status.huggingface.co", []want{
			{id: "https://status.huggingface.co/incident/1073772", posted: "2026-09-24 18:00", resolved: "2026-09-25 09:57", from: "2026-09-24 18:00", to: "2026-09-25 09:10", impact: FromText, updates: 2},
			{id: "https://status.huggingface.co/incident/965809", title: "Hub unavailable", posted: "2026-07-16 08:30", resolved: "2026-07-16 10:07", updates: 3},
			// The start alone is stated.
			{id: "https://status.huggingface.co/incident/1124142", posted: "2026-11-13 06:30", resolved: "2026-11-13 08:46", from: "2026-11-13 06:30", impact: FromText, updates: 2},
		}},
		{"deepseek.xml", "rss", "status.deepseek.com", "https://status.deepseek.com", []want{
			// The feed gives the newest state only: the first post is not known.
			{id: "https://status.deepseek.com/incidents/7388215969500", resolved: "2026-12-15 11:10", updates: 1, parts: []string{"DeepSeek V4 Pro API服务(API Service)"}},
		}},
		{"neon.xml", "rss", "neonstatus.com", "https://neonstatus.com", []want{
			{id: "https://status.io/pages/incident/6878fc85709daa75be6c7e3c/6ae90e4678316b05ca79a54d", posted: "2026-11-02 22:27", resolved: "2026-11-02 22:27",
				from: "2026-11-02 21:45", to: "2026-11-02 22:11", impact: FromText, updates: 1},
			{id: "https://status.io/pages/incident/6878fc85709daa75be6c7e3c/6af74f733019f02471204937", posted: "2026-11-13 17:57", resolved: "2026-11-13 22:57",
				from: "2026-11-13 17:20", impact: FromText, updates: 4},
		}},
		{"gcloud.json", "gcloud", "status.cloud.google.com", "https://status.cloud.google.com/", []want{
			{id: "41E5S3mkTGDfkZuJZH5k", title: "Vertex AI Gemini API customers experienced increased error rates when accessing the global endpoint.",
				url:    "https://status.cloud.google.com/incidents/41E5S3mkTGDfkZuJZH5k",
				posted: "2026-02-27 16:12", resolved: "2026-03-04 23:23", from: "2026-02-27 12:37", to: "2026-02-27 14:35", impact: FromPage, updates: 3,
				parts: []string{"Agent Assist", "Dialogflow CX", "Gemini on Agent Platform", "Google Cloud Support"}},
		}},
		{"gworkspace.json", "gworkspace", "www.google.com", "https://www.google.com/appsstatus/dashboard/", []want{
			{id: "BoKRw5LNb3Vb2NadUJRU", url: "https://www.google.com/appsstatus/dashboard/incidents/BoKRw5LNb3Vb2NadUJRU",
				posted: "2026-09-25 16:29", resolved: "2026-09-25 16:52", from: "2026-09-25 15:47", to: "2026-09-25 16:40", impact: FromPage, updates: 2},
		}},
		{"modal.json", "betterstack", "status.modal.com", "https://status.modal.com", []want{
			{id: "1150460", title: "Image pulls from Dockerhub rate limited", url: "https://status.modal.com/incident/1150460",
				posted: "2026-12-09 10:34", resolved: "2026-12-09 10:53", updates: 2, parts: []string{"Deployment"}},
			{id: "1129564", posted: "2026-11-18 23:35", resolved: "2026-11-19 01:39", updates: 3},
			{id: "1157986", url: "https://status.modal.com/maintenance/1157986", posted: "2026-12-17 21:00", resolved: "2026-12-17 21:15", updates: 2},
		}},
		{"aws.json", "awshealth", "health.aws.amazon.com", "https://health.aws.amazon.com/health/status", []want{
			{id: "arn:aws:health:me-south-1::event/MULTIPLE_SERVICES/AWS_MULTIPLE_SERVICES_OPERATIONAL_ISSUE/AWS_MULTIPLE_SERVICES_OPERATIONAL_ISSUE_E6426_01AD72B4E1E",
				title: "Multiple services in Bahrain: Increased Error Rates", posted: "2026-03-02 05:56", updates: 14},
		}},
	} {
		got := load(t, c.file, c.format, c.page, c.base)

		for _, w := range c.want {
			i, ok := got[w.id]
			if !ok {
				t.Errorf("%s: no record %s", c.file, w.id)

				continue
			}

			if w.title != "" && i.Title != w.title {
				t.Errorf("%s: title %q, want %q", w.id, i.Title, w.title)
			}

			if w.url != "" && i.URL != w.url {
				t.Errorf("%s: URL %q, want %q", w.id, i.URL, w.url)
			}

			for _, x := range []struct {
				what string
				got  time.Time
				want string
			}{
				{"posted", i.PostedAt, w.posted}, {"resolved", i.ResolvedAt, w.resolved},
				{"impact start", i.ImpactStart, w.from}, {"impact end", i.ImpactEnd, w.to},
			} {
				if !x.got.Truncate(time.Minute).Equal(ts(t, x.want)) {
					t.Errorf("%s: %s %v, want %q", w.id, x.what, x.got, x.want)
				}
			}

			if i.ImpactFrom != w.impact {
				t.Errorf("%s: impact from %q, want %q", w.id, i.ImpactFrom, w.impact)
			}

			if len(i.Updates) != w.updates {
				t.Errorf("%s: %d updates, want %d", w.id, len(i.Updates), w.updates)
			}

			if !slices.IsSortedFunc(i.Updates, func(a, b Update) int { return a.At.Compare(b.At) }) {
				t.Errorf("%s: updates are not oldest first", w.id)
			}

			for n, s := range w.states {
				if n < len(i.Updates) && i.Updates[n].State != s {
					t.Errorf("%s: update %d is %q, want %q", w.id, n, i.Updates[n].State, s)
				}
			}

			if w.parts != nil && !slices.Equal(i.Parts, w.parts) {
				t.Errorf("%s: parts %q, want %q", w.id, i.Parts, w.parts)
			}
		}
	}
}

func TestI121TheVendorsWordsAreKept(t *testing.T) {
	c := load(t, "claude_incidents.json", "statuspage", "status.claude.com", "https://status.claude.com")["2bh29nlrjdcv"]

	const last = "The issue affecting Claude Fable 5.2 and Claude Mythos 5.2 has been resolved. Impact occurred from 07:08 PT / 15:08 UTC to 07:27 PT / 15:27 UTC."
	if got := c.Updates[2].Text; got != last {
		t.Errorf("last update %q", got)
	}

	if c.ImpactText != "Impact occurred from 07:08 PT / 15:08 UTC to 07:27 PT / 15:27 UTC." {
		t.Errorf("the sentence that states the times is %q", c.ImpactText)
	}

	o := load(t, "openrouter.xml", "rss", "status.openrouter.ai", "https://status.openrouter.ai")["https://status.openrouter.ai/dc3a3b58-894f-4208-8d6e-95a4730c9c35"]
	if o.Title != "Errors on some requests routed to DeepSeek's own API" {
		t.Errorf("title %q", o.Title)
	}

	if m := load(t, "openrouter.xml", "rss", "status.openrouter.ai", "https://status.openrouter.ai")["https://status.openrouter.ai/maintenances/95b5c91a-a677-44c0-a058-7b16be814585"]; !m.Maintenance {
		t.Error("a planned maintenance reads as an incident")
	}
}

func TestABrokenListIsAnError(t *testing.T) {
	for format, body := range map[string]string{
		"statuspage": `{"page":{}}`, "incidentio": `<html>`, "rss": `{"a":1}`, "gcloud": `{}`, "gworkspace": `null`,
		"awshealth": `{`, "betterstack": `{"included":[]}`, "rhealth": `{}`,
	} {
		if list, err := Parse(format, []byte(body), "x", "https://x", readAt); err == nil {
			t.Errorf("%s: %q read as %d incidents", format, body, len(list))
		}
	}
}
