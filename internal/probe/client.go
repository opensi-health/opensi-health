package probe

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Client is the one HTTP client every prober shares. It keeps connections
// alive, never retries, and lets at most PerHost requests run against one
// host at a time. Plain net/http is used here (and only here) because time to
// first token has to be measured on the raw stream.
type Client struct {
	http *http.Client

	mu    sync.Mutex
	gates map[string]chan struct{}
	fresh time.Time // when all connections were last closed
}

// reconnect is how often every connection is opened anew, so that a page that
// has moved to another address is found there.
const reconnect = time.Hour

// NewClient builds the shared client. rt may be nil for the default transport.
func NewClient(rt http.RoundTripper) *Client {
	if rt == nil {
		rt = &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        400,
			MaxIdleConnsPerHost: PerHost,
			// Longer than the two minutes between two reads of a status page,
			// or each read would begin with a handshake, which costs more than
			// all else it does. Shorter than the five between two model calls,
			// whose first token is timed with the connection, as before.
			IdleConnTimeout: 3 * time.Minute,
			// A connection that died without a word is found out between two
			// reads, and not used for the next one.
			HTTP2: &http.HTTP2Config{SendPingTimeout: time.Minute, PingTimeout: 15 * time.Second},
			// And where a site has closed the connection, the next one is
			// resumed instead of proved from the start.
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, ClientSessionCache: tls.NewLRUClientSessionCache(400)},
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: ProbeTimeout,
		}
	}

	return &Client{
		// No client-level timeout: the context carries the 30 s budget.
		http:  &http.Client{Transport: rt, CheckRedirect: sameHost},
		gates: map[string]chan struct{}{},
		fresh: time.Now(),
	}
}

// renew closes the idle connections once an hour.
func (c *Client) renew(now time.Time) {
	c.mu.Lock()
	due := now.Sub(c.fresh) >= reconnect

	if due {
		c.fresh = now
	}
	c.mu.Unlock()

	if due {
		c.http.CloseIdleConnections()
	}
}

// sameHost follows a redirect only within the host first asked, and never from
// https to http. Any other redirect is the answer itself, read as its 3xx.
func sameHost(req *http.Request, via []*http.Request) error {
	first := via[0].URL
	if !strings.EqualFold(req.URL.Host, first.Host) || (first.Scheme == "https" && req.URL.Scheme != "https") {
		return http.ErrUseLastResponse
	}

	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}

	return nil
}

func (c *Client) gate(host string) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()

	g, ok := c.gates[host]
	if !ok {
		g = make(chan struct{}, PerHost)
		c.gates[host] = g
	}

	return g
}

// Do sends the request, holding one of the host's PerHost slots until release
// is called. release must always be called, after the body has been read.
func (c *Client) Do(req *http.Request) (resp *http.Response, release func(), err error) {
	c.renew(time.Now())

	g := c.gate(req.URL.Host)

	select {
	case g <- struct{}{}:
	case <-req.Context().Done():
		return nil, func() {}, req.Context().Err()
	}

	var once sync.Once

	// free is deliberately not the named result: the closure returned below
	// is assigned to release, and calling release from inside it would recurse.
	free := func() { once.Do(func() { <-g }) }

	resp, err = c.http.Do(req)
	if err != nil {
		free()

		return nil, func() {}, err
	}

	return resp, func() {
		// Drain a little so the connection can be reused, then close.
		_, _ = io.CopyN(io.Discard, resp.Body, 4<<10)
		_ = resp.Body.Close()

		free()
	}, nil
}

// ClassifyErr maps a transport error to a class.
func ClassifyErr(err error) ErrClass {
	if err == nil {
		return OK
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return Timeout
	}

	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return Timeout
	}

	var ue *url.Error
	if errors.As(err, &ue) && ue.Timeout() {
		return Timeout
	}

	return Network
}

// ClassifyStatus maps an HTTP status to a class. 2xx is OK.
//
// 401, 402 and 403 are one class: the key, or the account behind it, was
// refused. 402 Payment Required is how a provider or gateway says the account
// has no credit; like a rejected key it is a statement about us, and it says
// nothing about whether the service works.
func ClassifyStatus(code int) ErrClass {
	switch {
	case code >= 200 && code < 300:
		return OK
	case code == http.StatusTooManyRequests:
		return RateLimited
	case code == http.StatusUnauthorized, code == http.StatusPaymentRequired, code == http.StatusForbidden:
		return AuthError
	case code == http.StatusRequestTimeout, code == http.StatusGatewayTimeout:
		return Timeout
	case code >= 500:
		return ServerError
	}

	return BadResponse
}

// Redact hides a secret in a string that might be logged.
func Redact(s string, secrets ...string) string {
	for _, k := range secrets {
		if len(k) >= 4 {
			s = strings.ReplaceAll(s, k, "[redacted]")
		}
	}

	return s
}

// maxFrames bounds a reply whose provider ignores the output limit. The
// highest limit the catalog accepts is 512.
const maxFrames = 600

// Stream measures a server-sent-events reply. extract is given the payload of
// each "data:" line and returns the text content it carries ("" for frames
// without content). Reading stops at the first of: the stream ending, [DONE],
// maxFrames content frames, or the context deadline. What a call used is the
// last thing a provider sends, so the stream is read past the answer.
//
// ttft is the time from start to the first content frame; text is what the
// first MaxTokens content frames said.
func Stream(body io.Reader, start time.Time, now func() time.Time, extract func(data []byte) string) (ttft time.Duration, text string, err error) {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)

	var (
		sb     strings.Builder
		frames int
	)

	for sc.Scan() {
		line := sc.Bytes()
		if len(line) < 5 || string(line[:5]) != "data:" {
			continue
		}

		data := line[5:]
		for len(data) > 0 && data[0] == ' ' {
			data = data[1:]
		}

		if string(data) == "[DONE]" {
			break
		}

		piece := extract(data)
		if piece == "" {
			continue
		}

		if frames == 0 {
			ttft = now().Sub(start)
		}

		frames++

		if frames <= MaxTokens {
			sb.WriteString(piece)
		}

		if frames >= maxFrames {
			break
		}
	}

	return ttft, sb.String(), sc.Err()
}
