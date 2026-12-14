package analytics

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type event struct {
	Event      string         `json:"event"`
	DistinctID string         `json:"distinct_id"`
	Properties map[string]any `json:"properties"`
}

// collector stands in for PostHog's ingestion host. Nothing leaves the machine.
type collector struct {
	*httptest.Server

	mu     sync.Mutex
	key    string
	events []event
}

func newCollector(t *testing.T) *collector {
	t.Helper()

	c := &collector{}

	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body io.Reader = r.Body

		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Errorf("bad gzip body: %v", err)

				return
			}

			body = gz
		}

		var batch struct {
			APIKey string  `json:"api_key"`
			Batch  []event `json:"batch"`
		}

		raw, _ := io.ReadAll(body)
		if err := json.Unmarshal(raw, &batch); err != nil {
			t.Errorf("%s %s: not a batch: %.200s", r.Method, r.URL.Path, raw)

			return
		}

		c.mu.Lock()
		c.key = batch.APIKey
		c.events = append(c.events, batch.Batch...)
		c.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":1}`))
	}))

	t.Cleanup(c.Close)

	return c
}

func TestCaptureSendsWhatThePrivacyPageSays(t *testing.T) {
	c := newCollector(t)

	tr, err := New("phc_test", c.URL)
	if err != nil {
		t.Fatal(err)
	}

	if !tr.Enabled() || tr.Key != "phc_test" || tr.Host != c.URL {
		t.Fatalf("tracker = %+v", tr)
	}

	tr.Capture("user_7", "alert_rule_created", map[string]any{"service": "openai", "plan": "pro"})
	tr.Capture("", "problem_reported", map[string]any{"service": "cursor"})
	tr.Capture("", "service_suggested", nil)
	tr.Close() // flushes

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.key != "phc_test" || len(c.events) != 3 {
		t.Fatalf("the collector got %d events with key %q", len(c.events), c.key)
	}

	by := map[string]event{}
	for _, e := range c.events {
		by[e.Event] = e
	}

	// A signed-in event carries the opaque ID it was given and its properties.
	signed := by["alert_rule_created"]
	if signed.DistinctID != "user_7" || signed.Properties["service"] != "openai" || signed.Properties["plan"] != "pro" {
		t.Errorf("signed-in event = %+v", signed)
	}

	if _, personless := signed.Properties["$process_person_profile"]; personless {
		t.Errorf("a signed-in event was sent personless")
	}

	// An anonymous one gets a throwaway ID and no person profile, so nothing
	// ties two of them together.
	a, b := by["problem_reported"], by["service_suggested"]

	for _, e := range []event{a, b} {
		if !strings.HasPrefix(e.DistinctID, "anon_") || len(e.DistinctID) != len("anon_")+24 || e.Properties["$process_person_profile"] != false {
			t.Errorf("anonymous event = %+v", e)
		}
	}

	if a.DistinctID == b.DistinctID {
		t.Error("two anonymous events share an identity")
	}

	if a.Properties["service"] != "cursor" {
		t.Errorf("properties = %v", a.Properties)
	}

	// Our server's address says nothing about the visitor.
	for _, e := range c.events {
		if e.Properties["$geoip_disable"] != true {
			t.Errorf("%s was sent without $geoip_disable", e.Event)
		}
	}
}

func TestNewDefaultsToTheUSCloudAndRefusesABadHost(t *testing.T) {
	// Built, never used: no event is queued, so nothing is sent.
	tr, err := New("phc_test", "")
	if err != nil || tr.Host != "https://us.i.posthog.com" || tr.AssetHost() != "https://us-assets.i.posthog.com" {
		t.Fatalf("default host = %q (%v)", tr.Host, err)
	}

	tr.Close()

	// A host the client refuses gives a tracker that does nothing, not nil:
	// the caller logs the error and carries on.
	bad, err := New("phc_test", "://not a url")
	if err == nil {
		t.Skip("the PostHog client accepts any endpoint string")
	}

	if bad == nil || bad.Enabled() || bad.Key != "" {
		t.Fatalf("tracker after a refused host = %+v", bad)
	}

	bad.Capture("user_1", "x", nil)
	bad.Close()
}

func TestAssetHostEdges(t *testing.T) {
	for host, want := range map[string]string{
		"":                           "",
		".i.posthog.com":             ".i.posthog.com", // nothing in front of the suffix to rename
		"https://x.i.posthog.com":    "https://x-assets.i.posthog.com",
		"https://i.posthog.com":      "https://i.posthog.com",
		"https://us.i.posthog.com/":  "https://us.i.posthog.com/",
		"https://us.i.posthog.co":    "https://us.i.posthog.co",
		"http://localhost:8010":      "http://localhost:8010",
		"https://eu.i.posthog.com.x": "https://eu.i.posthog.com.x",
	} {
		if got := (&Tracker{Host: host}).AssetHost(); got != want {
			t.Errorf("AssetHost(%q) = %q, want %q", host, got, want)
		}
	}
}
