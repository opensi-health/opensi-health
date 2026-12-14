package indexnow

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidKeyIs8To128HexCharacters(t *testing.T) {
	for key, want := range map[string]bool{
		"": false, "abc": false, "0123abcd": true, "0123ABCDef": true, "not-a-hex-key-1": false,
		strings.Repeat("a", 128): true, strings.Repeat("a", 129): false, "0123abcd/../x": false,
	} {
		if Valid(key) != want {
			t.Errorf("Valid(%q) = %v, want %v", key, !want, want)
		}
	}
}

// One POST carries the host, the key, where the key is served, and every
// address in full. 200 and 202 are a submission that was taken.
func TestSubmitSendsTheSiteItsKeyAndEveryAddress(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"

	for _, status := range []int{http.StatusOK, http.StatusAccepted} {
		var got body

		var method, ctype string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method, ctype = r.Method, r.Header.Get("Content-Type")
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &got)

			w.WriteHeader(status)
		}))

		c := &Client{Key: key, BaseURL: "https://opensi.health", Endpoint: srv.URL}

		n, err := c.Submit(context.Background(), []string{"/", "/status/openai"})
		srv.Close()

		if err != nil || n != 2 {
			t.Fatalf("status %d: sent %d, err %v", status, n, err)
		}

		if method != http.MethodPost || !strings.HasPrefix(ctype, "application/json") {
			t.Errorf("request was %s %q", method, ctype)
		}

		if got.Host != "opensi.health" || got.Key != key || got.KeyLocation != "https://opensi.health/"+key+".txt" {
			t.Errorf("body names host %q, key %q, key location %q", got.Host, got.Key, got.KeyLocation)
		}

		if len(got.URLList) != 2 || got.URLList[0] != "https://opensi.health/" || got.URLList[1] != "https://opensi.health/status/openai" {
			t.Errorf("addresses sent: %v", got.URLList)
		}
	}
}

// With no key, a key that is not one, or a site that is not https, nothing
// is sent: a development copy never reports to a search engine.
func TestNothingIsSentWithoutAKeyOrOffHTTPS(t *testing.T) {
	calls := 0

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer srv.Close()

	for _, c := range []*Client{
		{Key: "", BaseURL: "https://opensi.health", Endpoint: srv.URL},
		{Key: "short", BaseURL: "https://opensi.health", Endpoint: srv.URL},
		{Key: "0123456789abcdef", BaseURL: "http://localhost:8765", Endpoint: srv.URL},
	} {
		if n, err := c.Submit(context.Background(), []string{"/"}); n != 0 || err != nil || c.On() {
			t.Errorf("%+v: sent %d, err %v, on %v", c, n, err, c.On())
		}
	}

	if calls != 0 {
		t.Errorf("%d requests were made", calls)
	}
}

func TestARefusalIsAnErrorThatNamesTheStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer srv.Close()

	c := &Client{Key: "0123456789abcdef", BaseURL: "https://opensi.health", Endpoint: srv.URL}
	if n, err := c.Submit(context.Background(), []string{"/"}); n != 0 || err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("sent %d, err %v; want an error that names 403", n, err)
	}
}
