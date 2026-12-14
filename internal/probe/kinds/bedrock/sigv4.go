package bedrock

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// creds are AWS credentials taken from the environment.
type creds struct {
	id, secret, token string
}

const (
	sigAlgorithm = "AWS4-HMAC-SHA256"
	amzDate      = "20060102T150405Z"
)

// sign adds AWS Signature Version 4 headers to req. It is written out here,
// rather than pulled from the AWS SDK, so that the module keeps two direct
// dependencies. Host, content-type and every x-amz-* header are signed.
func sign(req *http.Request, body []byte, c creds, region, service string, at time.Time) {
	at = at.UTC()
	stamp := at.Format(amzDate)
	day := stamp[:8]

	req.Header.Set("X-Amz-Date", stamp)

	if c.token != "" {
		req.Header.Set("X-Amz-Security-Token", c.token)
	}

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}

	headers := map[string]string{"host": host}

	for name, vals := range req.Header {
		lower := strings.ToLower(name)
		if lower == "content-type" || strings.HasPrefix(lower, "x-amz-") {
			headers[lower] = strings.Join(vals, ",")
		}
	}

	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}

	sort.Strings(names)

	var canonHeaders strings.Builder

	for _, name := range names {
		canonHeaders.WriteString(name + ":" + strings.Join(strings.Fields(headers[name]), " ") + "\n")
	}

	signed := strings.Join(names, ";")

	canonical := strings.Join([]string{
		req.Method,
		canonicalPath(req.URL),
		canonicalQuery(req.URL.Query()),
		canonHeaders.String(),
		signed,
		hexSHA256(body),
	}, "\n")

	scope := day + "/" + region + "/" + service + "/aws4_request"
	toSign := strings.Join([]string{sigAlgorithm, stamp, scope, hexSHA256([]byte(canonical))}, "\n")

	key := hmacSHA256([]byte("AWS4"+c.secret), day)
	key = hmacSHA256(key, region)
	key = hmacSHA256(key, service)
	key = hmacSHA256(key, "aws4_request")

	req.Header.Set("Authorization", sigAlgorithm+" Credential="+c.id+"/"+scope+
		", SignedHeaders="+signed+", Signature="+hex.EncodeToString(hmacSHA256(key, toSign)))
}

// canonicalPath encodes each segment of the path as it is sent on the wire.
// Every service except S3 encodes twice, so a model ID sent as "v1%3A0"
// is signed as "v1%253A0".
func canonicalPath(u *url.URL) string {
	path := u.EscapedPath()
	if path == "" {
		return "/"
	}

	segments := strings.Split(path, "/")
	for i, s := range segments {
		segments[i] = uriEncode(s)
	}

	return strings.Join(segments, "/")
}

func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	var parts []string

	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)

		for _, v := range vals {
			parts = append(parts, uriEncode(k)+"="+uriEncode(v))
		}
	}

	return strings.Join(parts, "&")
}

// uriEncode is RFC 3986 percent-encoding as AWS defines it: everything but
// the unreserved characters is encoded, with upper-case hex.
func uriEncode(s string) string {
	const upperHex = "0123456789ABCDEF"

	var sb strings.Builder

	for i := 0; i < len(s); i++ {
		c := s[i]

		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			sb.WriteByte(c)
		default:
			sb.WriteByte('%')
			sb.WriteByte(upperHex[c>>4])
			sb.WriteByte(upperHex[c&15])
		}
	}

	return sb.String()
}

func hexSHA256(b []byte) string {
	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	_, _ = h.Write([]byte(data))

	return h.Sum(nil)
}
