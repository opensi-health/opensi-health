package bedrock

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/catalog"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/probe/kinds/internal/kittest"
)

// The credentials and request of the AWS Signature Version 4 test suite.
const (
	suiteID     = "AKIDEXAMPLE"
	suiteSecret = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
)

var suiteTime = time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)

func TestSignAgainstAWSTestSuite(t *testing.T) {
	cases := []struct {
		name, method, url, want string
	}{
		{
			name: "get-vanilla", method: http.MethodGet, url: "https://example.amazonaws.com/",
			want: "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, " +
				"SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31",
		},
		{
			name: "get-vanilla-query-order-key-case", method: http.MethodGet,
			url: "https://example.amazonaws.com/?Param2=value2&Param1=value1",
			want: "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, " +
				"SignedHeaders=host;x-amz-date, Signature=b97d918cfa904a5beff61c982a1b6f458b799221646efd99d3219ec94cdf2500",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, tc.url, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}

			sign(req, nil, creds{id: suiteID, secret: suiteSecret}, "us-east-1", "service", suiteTime)

			if got := req.Header.Get("Authorization"); got != tc.want {
				t.Errorf("Authorization =\n %s\nwant\n %s", got, tc.want)
			}

			if got := req.Header.Get("X-Amz-Date"); got != "20150830T123600Z" {
				t.Errorf("X-Amz-Date = %s", got)
			}
		})
	}
}

func TestSignCoversTokenAndContentType(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://bedrock-runtime.us-east-1.amazonaws.com/model/a%3A0/converse-stream", http.NoBody)
	req.Header.Set("Content-Type", "application/json")

	sign(req, []byte(`{}`), creds{id: suiteID, secret: suiteSecret, token: "session-token"}, "us-east-1", service, suiteTime)

	auth := req.Header.Get("Authorization")
	if !strings.Contains(auth, "SignedHeaders=content-type;host;x-amz-date;x-amz-security-token,") {
		t.Errorf("Authorization = %s", auth)
	}

	if req.Header.Get("X-Amz-Security-Token") != "session-token" {
		t.Errorf("session token header missing")
	}

	if strings.Contains(auth, suiteSecret) {
		t.Errorf("secret leaked into the Authorization header")
	}
}

func TestCanonicalPathEncodesTwice(t *testing.T) {
	req, err := converseRequest(context.Background(), "https://bedrock-runtime.us-east-1.amazonaws.com", "amazon.nova-micro-v1:0", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}

	if got := req.URL.EscapedPath(); got != "/model/amazon.nova-micro-v1%3A0/converse-stream" {
		t.Errorf("wire path = %s", got)
	}

	if got := canonicalPath(req.URL); got != "/model/amazon.nova-micro-v1%253A0/converse-stream" {
		t.Errorf("canonical path = %s", got)
	}

	arn := "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.amazon.nova-micro-v1:0"

	req, err = converseRequest(context.Background(), "https://example.com/base/", arn, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}

	want := "/base/model/arn%3Aaws%3Abedrock%3Aus-east-1%3A123456789012%3Ainference-profile%2Fus.amazon.nova-micro-v1%3A0/converse-stream"
	if got := req.URL.EscapedPath(); got != want {
		t.Errorf("wire path = %s", got)
	}
}

// frame hand-builds one event stream message with string headers.
func frame(headers [][2]string, payload string) []byte {
	var hb bytes.Buffer

	for _, h := range headers {
		hb.WriteByte(byte(len(h[0])))
		hb.WriteString(h[0])
		hb.WriteByte(typeString)
		_ = binary.Write(&hb, binary.BigEndian, uint16(len(h[1])))
		hb.WriteString(h[1])
	}

	total := preludeLen + hb.Len() + len(payload) + crcLen

	var out bytes.Buffer

	_ = binary.Write(&out, binary.BigEndian, uint32(total))
	_ = binary.Write(&out, binary.BigEndian, uint32(hb.Len()))
	_ = binary.Write(&out, binary.BigEndian, crc32.ChecksumIEEE(out.Bytes()))
	out.Write(hb.Bytes())
	out.WriteString(payload)
	_ = binary.Write(&out, binary.BigEndian, crc32.ChecksumIEEE(out.Bytes()))

	return out.Bytes()
}

func event(kind, payload string) []byte {
	return frame([][2]string{{":event-type", kind}, {":content-type", "application/json"}, {":message-type", "event"}}, payload)
}

func TestReadMessage(t *testing.T) {
	// A frame written out byte by byte: one header "a" = "b", payload "{}".
	// Lengths: 12 prelude + 6 headers + 2 payload + 4 CRC = 24.
	raw := []byte{0, 0, 0, 24, 0, 0, 0, 6}
	raw = binary.BigEndian.AppendUint32(raw, crc32.ChecksumIEEE(raw))
	raw = append(raw, 1, 'a', typeString, 0, 1, 'b', '{', '}')
	raw = binary.BigEndian.AppendUint32(raw, crc32.ChecksumIEEE(raw))

	if !bytes.Equal(raw, frame([][2]string{{"a", "b"}}, "{}")) {
		t.Fatalf("test encoder disagrees with the hand-written frame")
	}

	stream := append(append([]byte{}, raw...), event("contentBlockDelta", `{"delta":{"text":"OK"}}`)...)
	rd := bytes.NewReader(stream)

	first, err := readMessage(rd)
	if err != nil || first.headers["a"] != "b" || string(first.payload) != "{}" {
		t.Fatalf("first = %+v, %v", first, err)
	}

	second, err := readMessage(rd)
	if err != nil || second.headers[":event-type"] != "contentBlockDelta" || deltaText(second.payload) != "OK" {
		t.Fatalf("second = %+v, %v", second, err)
	}

	if _, err := readMessage(rd); !errors.Is(err, io.EOF) {
		t.Fatalf("end of stream = %v, want io.EOF", err)
	}
}

func TestReadMessageRejectsDamage(t *testing.T) {
	good := event("contentBlockDelta", `{"delta":{"text":"OK"}}`)

	flip := func(i int) []byte {
		b := append([]byte{}, good...)
		b[i] ^= 0xff

		return b
	}

	cases := map[string][]byte{
		"prelude checksum":   flip(9),
		"length changed":     flip(3),
		"payload changed":    flip(len(good) - 6),
		"message checksum":   flip(len(good) - 1),
		"cut short":          good[:len(good)-3],
		"cut inside prelude": good[:5],
	}

	for name, b := range cases {
		if _, err := readMessage(bytes.NewReader(b)); !errors.Is(err, errFrame) {
			t.Errorf("%s: err = %v, want errFrame", name, err)
		}
	}

	// Non-string header types are skipped, not misread.
	var hb bytes.Buffer

	hb.Write([]byte{1, 'n', typeInt, 0, 0, 0, 7})
	hb.Write([]byte{1, 't', typeTrue})
	hb.Write([]byte{1, 's', typeString, 0, 2, 'o', 'k'})

	got, err := parseHeaders(hb.Bytes())
	if err != nil || len(got) != 1 || got["s"] != "ok" {
		t.Errorf("parseHeaders = %v, %v", got, err)
	}
}

func okStream() []byte {
	var b bytes.Buffer

	b.Write(event("messageStart", `{"role":"assistant"}`))
	b.Write(event("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"say OK"}}}`))
	b.Write(event("contentBlockDelta", `{"contentBlockIndex":1,"delta":{"text":"OK"}}`))
	b.Write(event("contentBlockStop", `{"contentBlockIndex":1}`))
	b.Write(event("messageStop", `{"stopReason":"end_turn"}`))
	b.Write(event("metadata", `{"usage":{"inputTokens":17,"outputTokens":9}}`))

	return b.Bytes()
}

func wrongStream() []byte {
	var b bytes.Buffer

	b.Write(event("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"say OK"}}}`))
	b.Write(event("contentBlockDelta", `{"contentBlockIndex":1,"delta":{"text":"Hello"}}`))
	b.Write(event("messageStop", `{"stopReason":"max_tokens"}`))

	return b.Bytes()
}

var testEnv = map[string]string{
	"AWS_ACCESS_KEY_ID":     suiteID,
	"AWS_SECRET_ACCESS_KEY": suiteSecret,
	"AWS_REGION":            "us-west-2",
}

func monitor(base, mode string) *catalog.Monitor {
	return &catalog.Monitor{Kind: Kind, Mode: mode, Target: "amazon.nova-micro-v1:0", BaseURL: base,
		KeyEnv: "AWS_ACCESS_KEY_ID", RegionEnv: "AWS_REGION"}
}

func TestProbe(t *testing.T) {
	kittest.Run(t, kittest.LLM{
		New: New, Monitor: monitor, Env: testEnv, KeyEnv: "AWS_ACCESS_KEY_ID",
		OK: okStream(), Wrong: wrongStream(), ContentType: "application/vnd.amazon.eventstream",
		Check: func(t *testing.T, r *http.Request) {
			auth := r.Header.Get("Authorization")
			if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential="+suiteID+"/") ||
				!strings.Contains(auth, "/us-west-2/bedrock/aws4_request") {
				t.Errorf("Authorization = %s", auth)
			}

			if strings.Contains(auth+r.URL.String(), suiteSecret) {
				t.Errorf("secret sent in the clear")
			}

			body, _ := io.ReadAll(r.Body)

			switch r.Method {
			case http.MethodGet:
				if r.URL.Path != "/foundation-models" {
					t.Errorf("liveness path = %s", r.URL.Path)
				}
			case http.MethodPost:
				if got := r.URL.EscapedPath(); got != "/model/amazon.nova-micro-v1%3A0/converse-stream" {
					t.Errorf("inference path = %s", got)
				}

				if !strings.Contains(string(body), probe.Prompt) || !strings.Contains(string(body), `"maxTokens":5`) {
					t.Errorf("body = %s", body)
				}
			}

			// Sign what the server received the way AWS would, and compare.
			at, err := time.Parse(amzDate, r.Header.Get("X-Amz-Date"))
			if err != nil {
				t.Fatalf("X-Amz-Date: %v", err)
			}

			again, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), http.NoBody)
			if ct := r.Header.Get("Content-Type"); ct != "" {
				again.Header.Set("Content-Type", ct)
			}

			if r.Method == http.MethodGet {
				body = nil
			}

			sign(again, body, creds{id: suiteID, secret: suiteSecret}, "us-west-2", service, at)

			if again.Header.Get("Authorization") != auth {
				t.Errorf("signature does not verify:\n got  %s\n want %s", auth, again.Header.Get("Authorization"))
			}
		},
	})
}

func TestMissingSecretMakesNoRequest(t *testing.T) {
	srv, hits := kittest.Server(t, func(http.ResponseWriter, *http.Request, <-chan struct{}) {})

	env := map[string]string{"AWS_ACCESS_KEY_ID": suiteID}

	got := New(kittest.Deps(env)).Probe(context.Background(), monitor(srv.URL, catalog.ModeInference))
	if got.Class != probe.AuthError || hits.Load() != 0 {
		t.Fatalf("got %+v with %d requests", got, hits.Load())
	}
}

func TestInStreamFailures(t *testing.T) {
	exception := func(kind string) []byte {
		return frame([][2]string{{":exception-type", kind}, {":message-type", "exception"}}, `{"message":"no"}`)
	}

	cases := []struct {
		name string
		body []byte
		want probe.ErrClass
	}{
		{"throttled mid-stream", exception("throttlingException"), probe.RateLimited},
		{"model stream error", exception("modelStreamErrorException"), probe.ServerError},
		{"validation", exception("validationException"), probe.BadResponse},
		{"garbage", []byte("this is not an event stream at all"), probe.BadResponse},
		{"truncated after the reply", append(okStream()[:len(event("messageStart", `{"role":"assistant"}`))+
			len(event("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"text":"say OK"}}}`))+
			len(event("contentBlockDelta", `{"contentBlockIndex":1,"delta":{"text":"OK"}}`))], 0, 0), probe.OK},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := kittest.Server(t, func(w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) {
				_, _ = w.Write(tc.body)
			})

			got := New(kittest.Deps(testEnv)).Probe(context.Background(), monitor(srv.URL, catalog.ModeInference))
			if got.Class != tc.want {
				t.Fatalf("class = %s, want %s", got.Class, tc.want)
			}
		})
	}
}

func TestRegionDefaults(t *testing.T) {
	p := &prober{d: kittest.Deps(map[string]string{"MY_REGION": "eu-west-1"})}

	if got := p.region(&catalog.Monitor{RegionEnv: "MY_REGION"}); got != "eu-west-1" {
		t.Errorf("region = %s", got)
	}

	if got := p.region(&catalog.Monitor{}); got != defaultRegion {
		t.Errorf("region = %s, want the default", got)
	}

	if got := endpoint(p.d, &catalog.Monitor{}, "bedrock-runtime", "eu-west-1"); got != "https://bedrock-runtime.eu-west-1.amazonaws.com" {
		t.Errorf("endpoint = %s", got)
	}
}
