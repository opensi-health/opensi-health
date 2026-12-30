package human

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }

func TestDirectory(t *testing.T) {
	raw := `self.__next_f.push([1,"{\"available_doctors\":[{\"doctor_id\":\"one\",\"name\":\"A\","])self.__next_f.push([1,"\"specialization\":\"Skin\"}]}"])`
	doctors, err := directory([]byte(raw))
	if err != nil || len(doctors) != 1 || doctors[0].Name != "A" {
		t.Fatal(doctors, err)
	}
	if _, err = directory([]byte("<html>blocked</html>")); err == nil {
		t.Fatal("empty feed was accepted")
	}
}

func TestScanBatchesPacesAndDiscardsPartialResults(t *testing.T) {
	now := time.Date(2026, 12, 29, 8, 0, 0, 0, ist)
	old := snapshot{Listed: now, Doctors: []doctor{{ID: "a"}, {ID: "b"}}}
	calls := 0
	var src source
	src.client = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Scheme != "https" || r.URL.Host != "gateway.superhealth.co.in" || r.URL.Query().Get("resource_ids") != "a,b" {
			t.Fatal("unexpected source", r.URL)
		}
		body := `{"count":2,"next":"http://example.invalid/","results":[{"resource_id":"b","slots":[{"slot_id":"late","date":"2027-01-02","start_time":"10:00:00","status":"AVAILABLE"}]}]}`
		if calls == 2 {
			body = `{"count":2,"next":null,"results":[{"resource_id":"a","slots":[{"slot_id":"early","date":"2027-01-02","start_time":"09:00:00","status":"AVAILABLE"}]}]}`
		}
		if calls == 3 {
			body = `{"count":2,"results":[]}`
		}
		src.last = src.last.Add(-spacing) // simulate elapsed network time
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	got, err := src.scan(t.Context(), now, old)
	if err != nil || len(got.Slots) != 2 || got.Slots[0].ID != "early" || calls != 2 {
		t.Fatal(got, err)
	}
	if bad, err := src.scan(t.Context(), now, old); err == nil || len(bad.Slots) != 0 {
		t.Fatal("partial results accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	src.last = time.Now()
	if _, err = src.get(ctx, slotsURL); !errors.Is(err, context.Canceled) || calls != 3 {
		t.Fatal("pacing ignored cancellation")
	}
}

func TestProviderBackpressure(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	if retryDelay(now, 429, "20") != time.Hour || retryDelay(now, 503, "7200") != 2*time.Hour || retryDelay(now, 403, "") != 24*time.Hour || retryDelay(now, 405, "60") != 24*time.Hour || retryDelay(now, 429, now.Add(3*time.Hour).Format(http.TimeFormat)) != 3*time.Hour {
		t.Fatal("cooldown too short")
	}
	if backoff(3, 0) < 16*time.Minute || backoff(0, 24*time.Hour) < 24*time.Hour {
		t.Fatal("breaker reset early")
	}
	calls := 0
	src := source{client: &http.Client{Transport: transport(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"7200"}}, Body: http.NoBody}, nil
	})}}
	_, err := src.scan(t.Context(), now, snapshot{})
	if err == nil || src.pause < 2*time.Hour || calls != 1 {
		t.Fatal("rate limit did not stop the scan")
	}
}
