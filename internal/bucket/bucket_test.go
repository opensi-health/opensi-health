package bucket

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Amazon's own example of a signed GET, from "Authenticating Requests: Using
// the Authorization Header". The key in it is their documented example.
func TestTheSignatureIsAmazonsExample(t *testing.T) {
	b := &Bucket{Name: "examplebucket", Region: "us-east-1", keyID: "AKIAIOSFODNN7EXAMPLE",
		secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", now: func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) }}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Range", "bytes=0-9")
	b.sign(req, nil)

	const want = "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request," +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date," +
		"Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got := req.Header.Get("Authorization"); got != want {
		t.Errorf("signed\n%s\nwant\n%s", got, want)
	}
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func full() map[string]string {
	return map[string]string{EnvName: "a-bucket", EnvRegion: "us-east-1", EnvKeyID: "KEYID", EnvSecret: "hush"}
}

func TestSettings(t *testing.T) {
	if New(env(nil)) != nil {
		t.Error("a bucket without any setting")
	}

	b := New(env(full()))
	if b == nil || !b.Ready() {
		t.Fatalf("not ready: %+v", b)
	}

	if got, want := b.address("x/y.txt"), "https://a-bucket.s3.us-east-1.amazonaws.com/x/y.txt"; got != want {
		t.Errorf("address %s, want %s", got, want)
	}

	m := full()
	m[EnvName] = "a.bucket"

	if got, want := New(env(m)).address("x"), "https://s3.us-east-1.amazonaws.com/a.bucket/x"; got != want {
		t.Errorf("address %s, want %s", got, want)
	}

	delete(m, EnvSecret)

	m[EnvRegion] = "evil.example/"
	if b = New(env(m)); b.Ready() || strings.Join(b.Missing, " ") != EnvSecret || strings.Join(b.Wrong, " ") != EnvRegion {
		t.Errorf("missing %v, wrong %v", b.Missing, b.Wrong)
	}

	if err := b.Put(t.Context(), "x", nil); err == nil {
		t.Error("a call was made without every setting")
	}
}

// fake is an S3 with one bucket in memory. deny answers a method with a code.
type fake struct {
	sync.Mutex
	files map[string]string
	deny  map[string]string
	calls []string
	twist bool
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()

	f.calls = append(f.calls, r.Method)

	if code := f.deny[r.Method]; code != "" {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<?xml version="1.0"?><Error><Code>`+code+`</Code><Message>KEYID is not known</Message></Error>`)

		return
	}

	switch r.Method {
	case http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		f.files[r.URL.Path] = string(b)
	case http.MethodGet:
		s := f.files[r.URL.Path]
		if f.twist {
			s = "other"
		}

		_, _ = io.WriteString(w, s)
	case http.MethodDelete:
		delete(f.files, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}
}

func check(t *testing.T, f *fake) *Result {
	t.Helper()

	f.files = map[string]string{"/mine.txt": "stays"}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)

	b := New(env(full()))
	b.base = s.URL

	r := b.Check(t.Context())
	if f.files["/mine.txt"] != "stays" {
		t.Error("the check touched another file")
	}

	return r
}

func TestCheck(t *testing.T) {
	for name, c := range map[string]struct {
		fake  *fake
		calls string
		ok    bool
		left  bool
		says  string
	}{
		"all works":         {&fake{}, "PUT GET DELETE", true, false, ""},
		"no write":          {&fake{deny: map[string]string{"PUT": "AccessDenied"}}, "PUT", false, false, "no permission"},
		"unknown key":       {&fake{deny: map[string]string{"PUT": "InvalidAccessKeyId"}}, "PUT", false, false, "does not know S3_ACCESS_KEY_ID"},
		"no read":           {&fake{deny: map[string]string{"GET": "AccessDenied"}}, "PUT GET DELETE", false, false, "no permission"},
		"other words back":  {&fake{twist: true}, "PUT GET DELETE", false, false, "not what was written"},
		"no delete":         {&fake{deny: map[string]string{"DELETE": "AccessDenied"}}, "PUT GET DELETE", false, true, "no permission"},
		"a code we refuse":  {&fake{deny: map[string]string{"PUT": "<b>KEYID</b>"}}, "PUT", false, false, "HTTP 403"},
		"an unknown answer": {&fake{deny: map[string]string{"PUT": "SlowDown"}}, "PUT", false, false, "HTTP 403, SlowDown"},
	} {
		t.Run(name, func(t *testing.T) {
			r := check(t, c.fake)

			var said strings.Builder
			for _, s := range r.Steps {
				said.WriteString(s.Err + " ")
			}

			if r.OK() != c.ok || r.Left != c.left || strings.Join(c.fake.calls, " ") != c.calls || !strings.Contains(said.String(), c.says) {
				t.Errorf("ok %v, left %v, calls %v, said %q", r.OK(), r.Left, c.fake.calls, said.String())
			}

			if strings.Contains(said.String(), "KEYID") || strings.Contains(said.String(), "hush") {
				t.Errorf("a key is in %q", said.String())
			}

			if !c.left && len(c.fake.files) != 1 {
				t.Errorf("files left: %v", c.fake.files)
			}
		})
	}
}

// Without an answer to the write the file may be there: it is deleted.
func TestNoAnswerStillDeletes(t *testing.T) {
	b := New(env(full()))
	b.base = "http://127.0.0.1:1"

	r := b.Check(context.Background())
	if r.OK() || !r.Left || len(r.Steps) != 2 {
		t.Errorf("%+v", r)
	}
}

// A fault of S3's own on the write doesn't say that nothing was written.
func TestAFaultOnTheWriteStillDeletes(t *testing.T) {
	var calls []string

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method)

		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		w.WriteHeader(http.StatusNoContent)
	}))
	defer s.Close()

	b := New(env(full()))
	b.base = s.URL

	if r := b.Check(t.Context()); r.OK() || r.Left || strings.Join(calls, " ") != "PUT DELETE" {
		t.Errorf("%+v after %v", r, calls)
	}
}
