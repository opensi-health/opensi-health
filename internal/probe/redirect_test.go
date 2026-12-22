package probe

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestARedirectStaysOnItsHost(t *testing.T) {
	reached := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached++ }))
	defer other.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) })
	mux.HandleFunc("/near-then-away", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/away", http.StatusFound) })
	mux.HandleFunc("/near", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ok", http.StatusFound) })
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/loop", http.StatusFound) })
	mux.HandleFunc("/ok", func(http.ResponseWriter, *http.Request) {})

	first := httptest.NewServer(mux)
	defer first.Close()

	get := func(path string) (int, error) {
		req, err := http.NewRequest(http.MethodGet, first.URL+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		resp, done, err := NewClient(nil).Do(req)
		if err != nil {
			return 0, err
		}
		defer done()

		return resp.StatusCode, nil
	}

	for path, want := range map[string]int{"/away": 302, "/near-then-away": 302, "/near": 200} {
		if got, err := get(path); err != nil || got != want {
			t.Errorf("%s = %d, %v; want %d", path, got, err, want)
		}
	}

	if reached != 0 {
		t.Errorf("the other host was asked %d times", reached)
	}

	if _, err := get("/loop"); err == nil || !strings.Contains(err.Error(), "10 redirects") {
		t.Errorf("a loop ends in an error, got %v", err)
	}
}

func TestARedirectNeverLeavesHTTPS(t *testing.T) {
	c := NewClient(roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" {
			t.Errorf("asked %s", r.URL)
		}

		return &http.Response{StatusCode: 301, Header: http.Header{"Location": {"http://a.example/x"}}, Body: http.NoBody, Request: r}, nil
	}))

	req, _ := http.NewRequest(http.MethodGet, "https://a.example/x", http.NoBody)

	resp, done, err := c.Do(req)
	if err != nil || resp.StatusCode != 301 {
		t.Fatalf("got %v, %v", resp, err)
	}

	done()
}
