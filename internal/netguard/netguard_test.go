package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type fakeResolver map[string][]string

func (f fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	ips, ok := f[host]
	if !ok {
		return nil, errors.New("no such host")
	}

	var out []net.IPAddr
	for _, ip := range ips {
		out = append(out, net.IPAddr{IP: net.ParseIP(ip)})
	}

	return out, nil
}

func TestPublicIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.8.8.8", "::1", "10.0.0.1", "172.16.5.4", "172.31.255.255", "192.168.1.1",
		"169.254.169.254", // cloud metadata
		"fe80::1", "fc00::1", "fd12:3456::1", "0.0.0.0", "::", "100.64.0.1", "224.0.0.1", "ff02::1",
		"255.255.255.255", "198.18.0.1", "192.0.0.8",
		"::ffff:127.0.0.1", "::ffff:10.1.2.3", // IPv4-mapped
		"64:ff9b::7f00:1", // NAT64 of 127.0.0.1
	}

	for _, s := range blocked {
		if PublicIP(net.ParseIP(s)) {
			t.Errorf("%s is treated as public", s)
		}
	}

	for _, s := range []string{"1.1.1.1", "8.8.8.8", "172.32.0.1", "100.128.0.1", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		if !PublicIP(net.ParseIP(s)) {
			t.Errorf("%s is treated as private", s)
		}
	}

	if PublicIP(nil) {
		t.Error("a nil address is treated as public")
	}
}

func TestCheckPublicURL(t *testing.T) {
	r := fakeResolver{
		"hooks.example.com": {"93.184.216.34"},
		"internal.example":  {"10.0.0.7"},
		"mixed.example":     {"93.184.216.34", "127.0.0.1"}, // one private answer is enough to refuse
		"metadata.example":  {"169.254.169.254"},
	}

	ok := []string{"https://hooks.example.com/x", "https://hooks.example.com:8443/x?y=1", "https://1.1.1.1/hook"}
	for _, u := range ok {
		if _, err := CheckPublicURL(context.Background(), u, r); err != nil {
			t.Errorf("%s refused: %v", u, err)
		}
	}

	bad := []string{
		"http://hooks.example.com/x",        // not https
		"https://internal.example/x",        // resolves private
		"https://mixed.example/x",           //
		"https://metadata.example/latest",   //
		"https://127.0.0.1/x",               // literal loopback
		"https://[::1]/x",                   //
		"https://10.1.2.3:8080/x",           //
		"https://169.254.169.254/latest",    //
		"https://user:pw@hooks.example.com", // credentials in the URL
		"https://nowhere.example/x",         // does not resolve
		"ftp://hooks.example.com/x", "file:///etc/passwd", "hooks.example.com", "", "https://",
	}

	for _, u := range bad {
		if _, err := CheckPublicURL(context.Background(), u, r); err == nil {
			t.Errorf("%s was accepted", u)
		}
	}
}

func TestGuardDial(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:443": false, "10.0.0.1:80": false, "[::1]:443": false, "169.254.169.254:80": false,
		"8.8.8.8:443": true, "[2606:4700:4700::1111]:443": true, "garbage": false,
	} {
		if err := guardDial("tcp", addr, nil); (err == nil) != ok {
			t.Errorf("guardDial(%s) = %v, want ok=%v", addr, err, ok)
		}
	}
}

// The dial-time check is what stops a hostname that passed the save-time
// check and now resolves inside our network: the client must refuse to
// connect to a real local listener.
func TestGuardedClientRefusesLoopback(t *testing.T) {
	hit := false

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()

	_, err := GuardedClient(2 * time.Second).Get(srv.URL)
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("got %v, want ErrBlockedAddress", err)
	}

	if hit {
		t.Fatal("the request reached the local server")
	}
}

func TestGuardedClientFollowsNoRedirect(t *testing.T) {
	c := GuardedClient(time.Second)
	if err := c.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want ErrUseLastResponse", err)
	}

	if c.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("the guarded transport uses a proxy, which would hide the target from the dial check")
	}
}

// Ways of writing an inside address that are not its plain dotted form. The
// resolver stands in for a libc that reads the numeric shorthands as
// addresses; a name it does not know does not resolve at all.
func TestCheckPublicURLAlternateForms(t *testing.T) {
	r := fakeResolver{
		"2130706433": {"127.0.0.1"}, "017700000001": {"127.0.0.1"}, "0x7f000001": {"127.0.0.1"}, "127.1": {"127.0.0.1"},
		"0x7f.0.0.1": {"127.0.0.1"}, "localhost": {"127.0.0.1"}, "localhost.": {"127.0.0.1"},
		"v6only.example": {"::1"}, "linklocal.example": {"fe80::1"}, "nat64.example": {"64:ff9b::a00:1"},
		"cgnat.example": {"100.64.1.1"}, "zero.example": {"0.0.0.0"}, "empty.example": {},
	}

	for _, u := range []string{
		"https://2130706433/", "https://017700000001/", "https://0x7f000001/", "https://127.1/", "https://0x7f.0.0.1/",
		"https://localhost/", "https://localhost./", "https://LOCALHOST/",
		"https://[::ffff:127.0.0.1]/", "https://[::ffff:7f00:1]/", "https://[0:0:0:0:0:0:0:1]/", "https://[::]/",
		"https://[fe80::1%25eth0]/", "https://[fd00::1]:8443/", "https://[64:ff9b::7f00:1]/",
		"https://v6only.example/", "https://linklocal.example/", "https://nat64.example/", "https://cgnat.example/",
		"https://zero.example/", "https://empty.example/", "https://0.0.0.0/", "https://255.255.255.255/",
		"https://api.example.com@127.0.0.1/", "https://127.0.0.1#@api.example.com/", "https://127.0.0.1:443\\@api.example.com/",
		"HTTP://1.1.1.1/", "https:///path", "https://:443/", "//1.1.1.1/x", " https://1.1.1.1/",
	} {
		if got, err := CheckPublicURL(context.Background(), u, r); err == nil {
			t.Errorf("%s was accepted as host %q", u, got.Hostname())
		}
	}

	// The dial-time check sees only the address, whatever the name was.
	for _, addr := range []string{"[::ffff:127.0.0.1]:443", "[fe80::1%eth0]:443", "[64:ff9b::a9fe:a9fe]:80", "0.0.0.0:80", "100.64.0.1:443", "localhost:443", ":443", ""} {
		if err := guardDial("tcp", addr, nil); err == nil {
			t.Errorf("guardDial(%q) allowed the connection", addr)
		}
	}
}

// Addresses that carry an IPv4 address inside an IPv6 one reach whatever the
// embedded address names once a tunnel or translator route exists, so they
// are never public whatever they embed.
func TestPublicIPRefusesTransitionAddresses(t *testing.T) {
	for _, s := range []string{
		"::127.0.0.1", "::10.0.0.1", // IPv4-compatible, deprecated
		"2002:7f00:1::1", "2002:a00:1::1", // 6to4 of 127.0.0.1 and 10.0.0.1
		"2001:0:4136:e378:8000:63bf:3fff:fdd2", // Teredo
		"64:ff9b:1::a00:1",                     // local-use NAT64 of 10.0.0.1
		"192.88.99.1",                          // 6to4 relay anycast
	} {
		if PublicIP(net.ParseIP(s)) {
			t.Errorf("%s is treated as public", s)
		}
	}

	// The neighbours of those ranges stay public.
	for _, s := range []string{"2001:4860:4860::8888", "2003::1", "192.88.98.1", "2a00:1450:4001::1"} {
		if !PublicIP(net.ParseIP(s)) {
			t.Errorf("%s is treated as private", s)
		}
	}
}
