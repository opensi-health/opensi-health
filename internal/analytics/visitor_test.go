package analytics

import (
	"net/url"
	"strings"
	"testing"
)

// A server event names the site it came from, so that a filter on the host
// separates the public site from a developer's machine.
func TestServerEventsNameTheirSite(t *testing.T) {
	c := newCollector(t)

	tr, err := New("phc_test", c.URL)
	if err != nil {
		t.Fatal(err)
	}

	tr.Site = "opensi.health"

	tr.Capture("user_7", "alert_rule_created", nil)
	tr.Capture("", "problem_reported", map[string]any{"service": "cursor"})
	tr.Capture("0199f3a2-7c1e-7d4b-9a10-5e2b8c6d4f01", "waitlist_joined", map[string]any{"feature": "alerts"})
	tr.Close()

	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.events) != 3 {
		t.Fatalf("the collector got %d events, want 3", len(c.events))
	}

	for _, e := range c.events {
		if e.Properties["$host"] != "opensi.health" {
			t.Errorf("%s: $host = %v, want the site", e.Event, e.Properties["$host"])
		}

		_, personless := e.Properties["$process_person_profile"]

		switch e.Event {
		case "alert_rule_created":
			if e.DistinctID != "user_7" || personless {
				t.Errorf("signed-in event = %+v", e)
			}
		case "problem_reported":
			if !strings.HasPrefix(e.DistinctID, "anon_") || !personless {
				t.Errorf("anonymous event = %+v", e)
			}
		case "waitlist_joined":
			// The browser's own anonymous id: it joins the event to the page
			// views of the same visit, and it makes no person profile.
			if e.DistinctID != "0199f3a2-7c1e-7d4b-9a10-5e2b8c6d4f01" || e.Properties["$process_person_profile"] != false {
				t.Errorf("visitor event = %+v", e)
			}
		}
	}
}

func TestBrowserIDReadsOnlyAnAnonymousID(t *testing.T) {
	const key = "phc_test"

	jar := func(value string) func(string) string {
		return func(name string) string {
			if name == "ph_"+key+"_posthog" {
				return value
			}

			return ""
		}
	}

	enc := func(json string) string { return url.QueryEscape(json) }

	for name, tc := range map[string]struct{ cookie, want string }{
		"the library's cookie":    {enc(`{"distinct_id":"0199f3a2-7c1e-7d4b-9a10-5e2b8c6d4f01","$sesid":[1,"s",2]}`), "0199f3a2-7c1e-7d4b-9a10-5e2b8c6d4f01"},
		"not encoded":             {`{"distinct_id":"0199f3a2-7c1e-7d4b-9a10-5e2b8c6d4f01"}`, "0199f3a2-7c1e-7d4b-9a10-5e2b8c6d4f01"},
		"no cookie":               {"", ""},
		"not JSON":                {enc(`distinct_id=abc`), ""},
		"an account's id, forged": {enc(`{"distinct_id":"user_7"}`), ""},
		"our own anonymous shape": {enc(`{"distinct_id":"anon_0123456789abcdef"}`), ""},
		"too short":               {enc(`{"distinct_id":"abc"}`), ""},
		"too long":                {enc(`{"distinct_id":"` + strings.Repeat("a", 129) + `"}`), ""},
		"markup":                  {enc(`{"distinct_id":"<script>alert(1)</script>"}`), ""},
		"an email address":        {enc(`{"distinct_id":"ann@example.com"}`), ""},
		"not a string":            {enc(`{"distinct_id":12345678901}`), ""},
	} {
		if got := BrowserID(key, jar(tc.cookie)); got != tc.want {
			t.Errorf("%s: BrowserID = %q, want %q", name, got, tc.want)
		}
	}

	if got := BrowserID("", jar(enc(`{"distinct_id":"0199f3a2-7c1e-7d4b-9a10-5e2b8c6d4f01"}`))); got != "" {
		t.Errorf("with analytics off BrowserID = %q, want nothing", got)
	}
}
