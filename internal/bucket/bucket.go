// Package bucket writes, reads and deletes objects in one S3 bucket. It has
// what the storage check at /admin/storage needs and no more: requests signed
// with Signature Version 4 and the standard library.
package bucket

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The settings, as ZopCloud names them when a bucket is attached to a service.
const (
	EnvName   = "S3_BUCKET_NAME"
	EnvRegion = "S3_REGION"
	EnvKeyID  = "S3_ACCESS_KEY_ID"
	EnvSecret = "S3_SECRET_ACCESS_KEY" //nolint:gosec // the name of a setting, not a secret
)

const (
	callTime = 10 * time.Second
	maxRead  = 1 << 20
)

var (
	nameShape   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionShape = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)+$`)
	codeShape   = regexp.MustCompile(`^[A-Za-z]{1,60}$`)
)

// Bucket is one bucket and the key that opens it.
type Bucket struct {
	Name, Region string
	// Missing names the settings that are not set, and Wrong those whose
	// value cannot be right. With either, no call is made.
	Missing, Wrong []string

	keyID, secret string
	base          string // of tests; empty: Amazon's address of the bucket
	http          *http.Client
	now           func() time.Time
}

// New reads the settings. It returns nil when none of them is set.
func New(get func(string) string) *Bucket {
	b := &Bucket{Name: strings.TrimSpace(get(EnvName)), Region: strings.TrimSpace(get(EnvRegion)),
		keyID: strings.TrimSpace(get(EnvKeyID)), secret: strings.TrimSpace(get(EnvSecret)), now: time.Now,
		http: &http.Client{Timeout: callTime,
			// A redirect means another region. Its address is not signed for.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}

	all := []struct{ env, value string }{{EnvName, b.Name}, {EnvRegion, b.Region}, {EnvKeyID, b.keyID}, {EnvSecret, b.secret}}
	for _, s := range all {
		if s.value == "" {
			b.Missing = append(b.Missing, s.env)
		}
	}

	if len(b.Missing) == len(all) {
		return nil
	}

	if b.Name != "" && !nameShape.MatchString(b.Name) {
		b.Wrong = append(b.Wrong, EnvName)
	}

	if b.Region != "" && !regionShape.MatchString(b.Region) {
		b.Wrong = append(b.Wrong, EnvRegion)
	}

	return b
}

// Ready: every setting is there and can be right.
func (b *Bucket) Ready() bool { return len(b.Missing) == 0 && len(b.Wrong) == 0 }

// Error is an answer of S3 that is not a success. It holds S3's own short code
// and never its message, which can repeat the access key.
type Error struct {
	Status int
	Code   string
}

func (e *Error) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("HTTP %d", e.Status)
	}

	return fmt.Sprintf("HTTP %d, %s", e.Status, e.Code)
}

var errNotReady = errors.New("the storage settings are not complete")

// Put writes an object.
func (b *Bucket) Put(ctx context.Context, key string, body []byte) error {
	_, err := b.do(ctx, http.MethodPut, key, body)
	return err
}

// Get reads an object of at most 1 MB.
func (b *Bucket) Get(ctx context.Context, key string) ([]byte, error) {
	return b.do(ctx, http.MethodGet, key, nil)
}

// Delete deletes an object. S3 also says yes when there is none.
func (b *Bucket) Delete(ctx context.Context, key string) error {
	_, err := b.do(ctx, http.MethodDelete, key, nil)
	return err
}

func (b *Bucket) do(ctx context.Context, method, key string, body []byte) ([]byte, error) {
	if !b.Ready() {
		return nil, errNotReady
	}

	req, err := http.NewRequestWithContext(ctx, method, b.address(key), bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("the address of the bucket can't be right")
	}

	b.sign(req, body)

	resp, err := b.http.Do(req)
	if err != nil {
		return nil, plain(err)
	}
	defer resp.Body.Close()

	got, err := io.ReadAll(io.LimitReader(resp.Body, maxRead))
	if err != nil {
		return nil, plain(err)
	}

	if resp.StatusCode/100 != 2 {
		return nil, &Error{Status: resp.StatusCode, Code: codeOf(got)}
	}

	return got, nil
}

// plain takes the address out of an error of the HTTP client.
func plain(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return errors.New("no answer in time")
		}

		return ue.Err
	}

	return err
}

func codeOf(body []byte) string {
	var x struct {
		Code string `xml:"Code"`
	}

	if xml.Unmarshal(body, &x) != nil || !codeShape.MatchString(x.Code) {
		return ""
	}

	return x.Code
}

// address is where an object lives. A name with a dot has no certificate of
// its own, so it goes into the path.
func (b *Bucket) address(key string) string {
	host := "s3." + b.Region + ".amazonaws.com"
	if strings.HasPrefix(b.Region, "cn-") {
		host += ".cn"
	}

	switch {
	case b.base != "":
		return b.base + "/" + key
	case strings.Contains(b.Name, "."):
		return "https://" + host + "/" + b.Name + "/" + key
	}

	return "https://" + b.Name + "." + host + "/" + key
}

const (
	algorithm = "AWS4-HMAC-SHA256"
	stamp     = "20060102T150405Z"
)

// sign adds a Signature Version 4 of every header that the request has. The
// keys here are plain ASCII, so the path is signed as it is sent.
func (b *Bucket) sign(req *http.Request, body []byte) {
	at := b.now().UTC().Format(stamp)
	day := at[:8]
	digest := sum(body)

	req.Header.Set("X-Amz-Date", at)
	req.Header.Set("X-Amz-Content-Sha256", digest)

	headers := map[string]string{"host": req.URL.Host}
	for k := range req.Header {
		headers[strings.ToLower(k)] = strings.TrimSpace(req.Header.Get(k))
	}

	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}

	slices.Sort(names)

	var lines strings.Builder
	for _, k := range names {
		lines.WriteString(k + ":" + headers[k] + "\n")
	}

	signed := strings.Join(names, ";")
	asked := strings.Join([]string{req.Method, req.URL.EscapedPath(), req.URL.RawQuery, lines.String(), signed, digest}, "\n")
	scope := day + "/" + b.Region + "/s3/aws4_request"
	text := strings.Join([]string{algorithm, at, scope, sumOf(asked)}, "\n")

	key := []byte("AWS4" + b.secret)
	for _, part := range []string{day, b.Region, "s3", "aws4_request"} {
		key = mac(key, part)
	}

	req.Header.Set("Authorization", fmt.Sprintf("%s Credential=%s/%s,SignedHeaders=%s,Signature=%s",
		algorithm, b.keyID, scope, signed, hex.EncodeToString(mac(key, text))))
}

func mac(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))

	return h.Sum(nil)
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func sumOf(s string) string { return sum([]byte(s)) }
