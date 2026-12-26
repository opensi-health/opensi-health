// Package netguard stands between this server and the addresses other people
// give it: webhooks, websites and endpoints. It decides which addresses may be
// asked at all, and refuses at the socket anything that is not on the public
// internet, whatever its name resolved to before.
//
// Client is for websites and endpoints that somebody typed: https on port 443
// only, 10 seconds in all, small answers, nothing of ours sent along.
// GuardedClient is the looser client for webhooks and model calls.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

// Customer-supplied URLs (webhooks, private probe endpoints) are fetched from
// our network, so they must never reach anything that is only reachable from
// inside it. The check runs twice: when the URL is saved, for a clear error,
// and when the socket is dialled, because DNS can answer differently later.

// ErrBlockedAddress is returned when a URL points inside our own network.
var ErrBlockedAddress = errors.New("address is not on the public internet")

var blockedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix

	for _, p := range []string{
		"0.0.0.0/8",        // "this" network
		"100.64.0.0/10",    // carrier-grade NAT
		"192.0.0.0/24",     // IETF protocol assignments
		"192.0.2.0/24",     // documentation
		"198.18.0.0/15",    // benchmarking
		"198.51.100.0/24",  // documentation
		"203.0.113.0/24",   // documentation
		"240.0.0.0/4",      // reserved, and broadcast
		"192.88.99.0/24",   // 6to4 relay anycast, deprecated
		"64:ff9b::/96",     // NAT64: can embed a private IPv4 address
		"64:ff9b:1::/48",   // local-use NAT64, the same risk
		"::/96",            // IPv4-compatible IPv6, deprecated: embeds an IPv4 address
		"2001::/32",        // Teredo: tunnels to an embedded IPv4 address
		"2002::/16",        // 6to4: embeds an IPv4 address
		"2001:db8::/32",    // documentation
		"3fff::/20",        // documentation
		"fec0::/10",        // site-local, deprecated
		"100::/64",         // discard only
		"5f00::/16",        // segment routing
		"168.63.129.16/32", // the address a cloud host answers its own machines on
	} {
		out = append(out, netip.MustParsePrefix(p))
	}

	return out
}()

// globalIPv6 is all of IPv6 that is given out for the public internet.
var globalIPv6 = netip.MustParsePrefix("2000::/3")

// PublicIP reports whether an address is on the public internet.
func PublicIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}

	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}

	addr = addr.Unmap()
	if addr.Is6() && !globalIPv6.Contains(addr) {
		return false
	}

	for _, p := range blockedPrefixes {
		if p.Contains(addr) {
			return false
		}
	}

	return true
}

// Resolver is the part of net.Resolver the save-time check uses.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// What can be wrong with an address somebody typed. Say puts each in words
// for the person who typed it.
var (
	errNotAnAddress = errors.New("not a valid URL")
	errNotHTTPS     = errors.New("the URL must start with https://")
	errHasUser      = errors.New("the URL must not contain a username or password")
)

type noHost string

func (h noHost) Error() string { return fmt.Sprintf("the host %q does not resolve", string(h)) }

// Say is a refusal of CheckPublicURL as a sentence that says what to do.
func Say(err error) string {
	var missing noHost

	switch {
	case errors.Is(err, errNotAnAddress):
		return "That is not a web address. It starts with https://."
	case errors.Is(err, errNotHTTPS):
		return "The address has to start with https://."
	case errors.Is(err, errHasUser):
		return "Take the username and password out of the address."
	case errors.Is(err, ErrBlockedAddress):
		return "We can’t reach that address: it is on a private network."
	case errors.As(err, &missing):
		return "We can’t find " + string(missing) + ". Check the spelling."
	default:
		return "We can’t use that address: " + err.Error() + "."
	}
}

// CheckPublicURL validates a customer-supplied URL at save time: https only,
// no credentials in the URL, and every address the host resolves to must be
// public. A nil resolver means the system resolver.
func CheckPublicURL(ctx context.Context, raw string, r Resolver) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, errNotAnAddress
	}

	if u.Scheme != "https" {
		return nil, errNotHTTPS
	}

	if u.User != nil {
		return nil, errHasUser
	}

	host := u.Hostname()

	if ip := net.ParseIP(host); ip != nil {
		if !PublicIP(ip) {
			return nil, ErrBlockedAddress
		}

		return u, nil
	}

	if r == nil {
		r = net.DefaultResolver
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	addrs, err := r.LookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, noHost(host)
	}

	for _, a := range addrs {
		if !PublicIP(a.IP) {
			return nil, ErrBlockedAddress
		}
	}

	return u, nil
}

// guardDial runs after DNS resolution, on the address the socket is about to
// connect to, so a name that resolved to a public address at save time and to
// 127.0.0.1 now is still refused.
func guardDial(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}

	if !PublicIP(net.ParseIP(host)) {
		return ErrBlockedAddress
	}

	return nil
}

// GuardedTransport is an HTTP transport that refuses to connect to a
// non-public address. It ignores proxy settings: through a proxy the dial
// check would see the proxy's address, not the target's.
func GuardedTransport() *http.Transport {
	return &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: guardDial}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          50,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
}

// GuardedClient is the HTTP client for customer-supplied URLs: the guarded
// transport, a total timeout, and no redirects at all. A redirect answer is
// handed back as the response, so a public URL cannot bounce us anywhere.
func GuardedClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport:     GuardedTransport(),
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
