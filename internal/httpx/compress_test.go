package httpx

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serveCompressed(t *testing.T, accept string, h http.HandlerFunc) *http.Response {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if accept != "" {
		req.Header.Set("Accept-Encoding", accept)
	}

	rec := httptest.NewRecorder()
	Compress()(h).ServeHTTP(rec, req)

	return rec.Result()
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()

	defer resp.Body.Close()

	if resp.Header.Get("Content-Encoding") != "gzip" {
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}

		return string(b)
	}

	zr, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatalf("the response says gzip but does not decode: %v", err)
	}

	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

func page(n int) string { return strings.Repeat("<p>status</p>", n) }

func TestAPageIsCompressedAndArrivesIntact(t *testing.T) {
	want := page(500)

	resp := serveCompressed(t, "gzip, deflate, br", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, want)
	})

	if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding %q, want gzip", got)
	}

	if got := resp.Header.Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Errorf("Vary %q must name Accept-Encoding, or a cache serves gzip to a client that cannot read it", got)
	}

	if got := readBody(t, resp); got != want {
		t.Errorf("body came back %d bytes, want %d", len(got), len(want))
	}
}

func TestAClientThatDidNotAskGetsPlainBytes(t *testing.T) {
	want := page(500)

	resp := serveCompressed(t, "", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, want)
	})

	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding %q on a request that did not ask for one", got)
	}

	if got := readBody(t, resp); got != want {
		t.Errorf("body %q, want %q", got, want)
	}
}

func TestGzipQZeroIsARefusal(t *testing.T) {
	resp := serveCompressed(t, "gzip;q=0", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, page(500))
	})

	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding %q, but the client said gzip;q=0", got)
	}
}

func TestWhatGzipWouldNotHelpIsLeftAlone(t *testing.T) {
	big := strings.Repeat("x", 4096)

	tests := []struct {
		name, contentType, body string
		encoded                 string
	}{
		{name: "a font", contentType: "font/woff2", body: big},
		{name: "an image", contentType: "image/png", body: big},
		{name: "a body already encoded", contentType: "text/html", body: big, encoded: "br"},
		{name: "a body under the threshold", contentType: "text/html", body: "<p>up</p>"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := serveCompressed(t, "gzip", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				if tc.encoded != "" {
					w.Header().Set("Content-Encoding", tc.encoded)
				}
				_, _ = io.WriteString(w, tc.body)
			})

			if got := resp.Header.Get("Content-Encoding"); got != tc.encoded {
				t.Fatalf("Content-Encoding %q, want %q", got, tc.encoded)
			}

			if got := readBody(t, resp); got != tc.body {
				t.Errorf("body changed: %d bytes, want %d", len(got), len(tc.body))
			}
		})
	}
}

func TestTheStatusAndHeadersSurviveCompression(t *testing.T) {
	resp := serveCompressed(t, "gzip", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=15")
		w.WriteHeader(http.StatusTeapot)
		_, _ = io.WriteString(w, `{"data":"`+strings.Repeat("a", 2000)+`"}`)
	})

	if resp.StatusCode != http.StatusTeapot {
		t.Errorf("status %d, want %d", resp.StatusCode, http.StatusTeapot)
	}

	if got := resp.Header.Get("Cache-Control"); got != "public, max-age=15" {
		t.Errorf("Cache-Control %q was lost", got)
	}

	if resp.Header.Get("Content-Length") != "" {
		t.Error("Content-Length still names the uncompressed length; it must be dropped")
	}

	if !strings.HasPrefix(readBody(t, resp), `{"data":"aaa`) {
		t.Error("the JSON body did not survive")
	}
}

// A 304 carries no body, so there is nothing to compress and the header
// would be a lie.
func TestABodilessAnswerIsNotEncoded(t *testing.T) {
	resp := serveCompressed(t, "gzip", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotModified)
	})

	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding %q on a 304", got)
	}
}

// Content-Range counts the bytes of the plain body. A part of a body that is
// then compressed is not those bytes, so a range answer goes out as it is.
func TestARangeAnswerIsNotEncoded(t *testing.T) {
	body := strings.Repeat("<p>status</p>", 400)

	resp := serveCompressed(t, "gzip", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(body)-1, len(body)*2))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte(body))
	})

	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding %q on a 206", got)
	}

	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != body {
		t.Fatalf("the part arrived changed: %d bytes, want %d (%v)", len(got), len(body), err)
	}
}
