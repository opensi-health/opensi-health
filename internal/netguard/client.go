package netguard

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// UserAgent is how our checks of websites introduce themselves.
const UserAgent = "opensi-health/1.0 (+https://opensi.health/bot)"

// The bounds of one check.
const (
	// CheckTimeout covers everything: the name lookup, every connection,
	// every redirect and the reading.
	CheckTimeout = 10 * time.Second
	// MaxHeader is how many bytes of response headers are read.
	MaxHeader = 64 << 10
	// MaxBody is the most a check may ask to read of an answer.
	MaxBody = 256 << 10
	// MaxFollow is the most redirects a check may follow.
	MaxFollow = 3

	maxAddrs = 4 // addresses of one name tried in turn
	minDial  = 2 * time.Second
)

// Reason says why a check got no usable answer. Its value is what is stored;
// it never holds anything of the address.
type Reason string

// The reasons.
const (
	Answered     Reason = ""
	NoName       Reason = "no_name"
	LookupFailed Reason = "lookup_failed"
	NoConnection Reason = "no_connection"
	BadCert      Reason = "bad_certificate"
	TooSlow      Reason = "too_slow"
	BigHeaders   Reason = "big_headers"
	BadAnswer    Reason = "bad_answer"
	Compressed   Reason = "compressed"
	NotAllowed   Reason = "not_allowed" // the address breaks the rules above
	Stopped      Reason = "stopped"     // we stopped, not the site
)

// Text is the reason in words a person can be shown.
func (r Reason) Text() string {
	switch r {
	case Answered:
		return "It answered."
	case NoName:
		return "We found no public website at this name."
	case LookupFailed:
		return "Its name could not be looked up."
	case NoConnection:
		return "It didn't accept a connection."
	case BadCert:
		return "We couldn't verify its security certificate."
	case TooSlow:
		return "It didn't answer within 10 seconds."
	case BigHeaders, BadAnswer:
		return "Its answer could not be read."
	case Compressed:
		return "It sent a compressed answer that we didn't ask for."
	case NotAllowed:
		return "That address can't be checked."
	}

	return "The check did not finish."
}

// Answer is what one check saw.
type Answer struct {
	// Reason is empty when the site answered, with whatever status.
	Reason Reason
	// Code is the HTTP status of the last answer, or 0.
	Code int
	// Took is the time from the start to the headers of the last answer.
	Took time.Duration
	// Body is what was read, at most the bytes asked for; Cut says that
	// there was more.
	Body []byte
	Cut  bool
	// Host is the host of the last answer: another than the one asked only
	// after a redirect inside the same registered domain.
	Host string
	// Challenged says that the answer was a page that tells people from
	// programs, not the site's own.
	Challenged bool
	// Type is the answer's media type.
	Type string
	// Next is where a redirect leads that was not followed: https and a public
	// name, or empty. It holds what the site wrote, a query too.
	Next string
	// At is the address of the last answer, where a redirect was followed.
	At string
}

// Verdict is what an answer says about whether a website responds.
type Verdict uint8

// The verdicts. NoReading says nothing either way.
const (
	NoReading Verdict = iota
	OK
	Failed
)

// Verdict judges an answer: any 2xx or 3xx is an answer; a refusal of our
// checker (another 4xx, or a challenge page) is no reading.
func (a Answer) Verdict() Verdict {
	switch {
	case a.Reason == Stopped, a.Reason == NotAllowed:
		return NoReading
	case a.Reason != Answered:
		return Failed
	case a.Challenged:
		return NoReading
	case a.Code >= 200 && a.Code < 400:
		return OK
	case a.Code >= 500, a.Code == http.StatusNotFound, a.Code == http.StatusGone:
		return Failed
	}

	return NoReading
}

// Options builds a Client.
type Options struct {
	// Own are the hosts of this site, never asked.
	Own []string
	// Resolver looks names up; nil is the system's.
	Resolver Resolver
	// Timeout replaces CheckTimeout in tests.
	Timeout time.Duration
	// Connect replaces the last step of a dial in tests. The address it is
	// given has passed the guard; the default checks it again at the socket.
	Connect func(ctx context.Context, to netip.AddrPort) (net.Conn, error)
	// RootCAs replaces the system's certificates in tests.
	RootCAs *x509.CertPool
}

// Client asks websites and endpoints that somebody else typed. It speaks
// https on port 443 only, refuses a non-public address on every connection,
// sends no cookie, credential or referrer, asks for no compression, and
// closes the connection after each check.
type Client struct {
	o  Options
	rt http.RoundTripper
}

// Ask is one check.
type Ask struct {
	// Body is how much of a 2xx answer to read, at most MaxBody. 0 reads
	// none of it.
	Body int
	// Follow is how many redirects to follow, at most MaxFollow, each only
	// inside the registered domain of the address asked. Any other redirect
	// is the answer.
	Follow int
	// Accept replaces the Accept header.
	Accept string
}

// NewClient builds the client.
func NewClient(o Options) *Client {
	if o.Resolver == nil {
		o.Resolver = net.DefaultResolver
	}

	if o.Timeout <= 0 || o.Timeout > CheckTimeout {
		o.Timeout = CheckTimeout
	}

	if o.Connect == nil {
		d := &net.Dialer{Control: guardHTTPS, KeepAlive: -1}
		o.Connect = func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", to.String())
		}
	}

	c := &Client{o: o}
	c.rt = &http.Transport{
		// No proxy: the guard would see the proxy's address, not the site's.
		DialContext:     c.dial,
		TLSClientConfig: tlsConfig(o.RootCAs),
		// A site that takes the connection and then says nothing: the check
		// gives up by itself, but only this closes the socket.
		TLSHandshakeTimeout:    o.Timeout,
		TLSNextProto:           map[string]func(string, *tls.Conn) http.RoundTripper{}, // HTTP/1.1 only
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: MaxHeader,
	}

	return c
}

// tlsConfig is the TLS of a check. The certificates are verified in full, by
// chains.verify; InsecureSkipVerify only keeps crypto/tls from doing it a
// second time. The key exchange is X25519, or P-256 or P-384 where a site has
// nothing else: the hybrid ones that Go offers first cost more than the rest
// of a check, some servers fail on them, and an answer to anybody has nothing
// in it to protect from tomorrow's computers.
func tlsConfig(roots *x509.CertPool) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
		CurvePreferences:   []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384},
		InsecureSkipVerify: true, //nolint:gosec // verified below
		VerifyConnection:   newChains(roots).verify,
	}
}

// guardHTTPS runs on the address the socket is about to connect to.
func guardHTTPS(network, address string, c syscall.RawConn) error {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}

	if port != "443" {
		return ErrPort
	}

	return guardDial(network, address, c)
}

// lookup returns the addresses of a public name. One non-public address among
// them refuses the name.
func (c *Client) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	found, err := c.o.Resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}

	var v4, v6 []netip.Addr

	for _, a := range found {
		if !PublicIP(a.IP) {
			return nil, ErrBlockedAddress
		}

		ip, _ := netip.AddrFromSlice(a.IP)
		if ip = ip.Unmap(); ip.Is4() {
			v4 = append(v4, ip)
		} else {
			v6 = append(v6, ip)
		}
	}

	all := append(v4, v6...)
	if len(all) == 0 {
		return nil, &net.DNSError{Err: "no address", IsNotFound: true}
	}

	return all[:min(len(all), maxAddrs)], nil
}

// dial looks the name up itself, so that what was checked is what is dialled.
func (c *Client) dial(ctx context.Context, _, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}

	if port != "443" {
		return nil, ErrPort
	}

	addrs, err := c.lookup(ctx, host)
	if err != nil {
		return nil, err
	}

	var last error

	for i, a := range addrs {
		// A dead first address must leave time for the next.
		share := c.o.Timeout
		if end, ok := ctx.Deadline(); ok {
			share = time.Until(end) / time.Duration(len(addrs)-i)
		}

		dctx, cancel := context.WithTimeout(ctx, max(share, minDial))
		conn, err := c.o.Connect(dctx, netip.AddrPortFrom(a, 443))

		cancel()

		if err == nil {
			return conn, nil
		}

		last = err

		if ctx.Err() != nil {
			break
		}
	}

	return nil, last
}

// Resolve reports whether an address that passed Host or Address is on the
// public internet now. It asks the DNS and connects to nothing.
func (c *Client) Resolve(ctx context.Context, address string) Reason {
	parent := ctx

	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()

	u, err := split(address)
	if err != nil {
		return NotAllowed
	}

	host, err := checkHost(u, c.o.Own)
	if err != nil {
		return NotAllowed
	}

	if _, err := c.lookup(ctx, host); err != nil {
		return reasonOf(parent, err)
	}

	return Answered
}

// Get asks one address once. It returns no error: every outcome is an Answer,
// and none of its fields but Host, Body, Next and At holds anything of the address.
// A query is allowed here, for our own lookups and rows stored earlier.
func (c *Client) Get(ctx context.Context, address string, ask Ask) Answer {
	parent := ctx

	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()

	start := time.Now()

	u, err := split(address)
	if err != nil || u.Scheme != "https" {
		return Answer{Reason: NotAllowed}
	}

	host, err := checkHost(u, c.o.Own)
	if err != nil {
		return Answer{Reason: NotAllowed}
	}

	home, _ := Domain(host)
	at := ""

	for follow := min(ask.Follow, MaxFollow); ; follow-- {
		u.Host, u.Fragment, u.RawFragment = host, "", ""

		resp, err := c.send(ctx, u, ask.Accept)
		if err != nil {
			return Answer{Reason: reasonOf(parent, err), Host: host}
		}

		a := Answer{
			Code: resp.StatusCode, Took: time.Since(start), Host: host,
			At: at, Challenged: resp.Header.Get("Cf-Mitigated") != "", Type: resp.Header.Get("Content-Type"),
		}

		if next, nextHost, ok := c.next(u, resp); ok {
			if d, _ := Domain(nextHost); follow > 0 && d == home {
				_ = resp.Body.Close()
				u, host, at = next, nextHost, next.String()

				continue
			}

			next.Host = nextHost
			a.Next = next.String()
		}

		return read(parent, resp, a, ask.Body)
	}
}

// send makes one request, with nothing in it but the address and who we are.
func (c *Client) send(ctx context.Context, u *url.URL, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}

	if accept == "" {
		accept = "text/html,application/json;q=0.9,*/*;q=0.8"
	}

	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", accept)

	return c.rt.RoundTrip(req)
}

// next is where a redirect leads, if that can be asked at all: https on port
// 443 and a public name. Get follows it only inside the registered domain that
// was asked first.
func (c *Client) next(from *url.URL, resp *http.Response) (*url.URL, string, bool) {
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return nil, "", false
	}

	to, err := from.Parse(resp.Header.Get("Location"))
	if err != nil || resp.Header.Get("Location") == "" || to.Scheme != "https" {
		return nil, "", false
	}

	host, err := checkHost(to, c.o.Own)
	if err != nil {
		return nil, "", false
	}

	return to, host, true
}

// read finishes an answer: the part of the body asked for, or none of it.
// Closing drops the connection without reading the rest.
func read(ctx context.Context, resp *http.Response, a Answer, limit int) Answer {
	defer func() { _ = resp.Body.Close() }()

	limit = min(limit, MaxBody)
	if limit <= 0 || a.Code < 200 || a.Code > 299 {
		return a
	}

	if e := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding"))); e != "" && e != "identity" {
		a.Reason = Compressed

		return a
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		a.Reason = reasonOf(ctx, err)

		return a
	}

	if len(body) > limit {
		body, a.Cut = body[:limit], true
	}

	a.Body = body

	return a
}

// reasonOf maps an error to a reason. ctx is the caller's own context: when
// that ended, we stopped and the site did nothing wrong.
func reasonOf(ctx context.Context, err error) Reason {
	var (
		dns     *net.DNSError
		ne      net.Error
		unknown x509.UnknownAuthorityError
		invalid x509.CertificateInvalidError
		host    x509.HostnameError
		verify  *tls.CertificateVerificationError
	)

	switch {
	case ctx.Err() != nil:
		return Stopped
	case errors.Is(err, ErrBlockedAddress):
		// Said in the words of a name that does not exist: which of our
		// addresses a name leads to is nobody's business.
		return NoName
	case errors.Is(err, ErrPort):
		return NotAllowed
	case errors.As(err, &dns) && dns.IsNotFound:
		return NoName
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return TooSlow
	case errors.As(err, &dns):
		return LookupFailed
	case errors.As(err, &verify), errors.As(err, &unknown), errors.As(err, &invalid), errors.As(err, &host):
		return BadCert
	case strings.Contains(err.Error(), "headers exceeded"):
		return BigHeaders
	case strings.Contains(err.Error(), "malformed"), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return BadAnswer
	}

	return NoConnection
}
