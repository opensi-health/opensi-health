package proof

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type records map[string][]string

func (r records) LookupTXT(_ context.Context, name string) ([]string, error) {
	if v, ok := r[name]; ok {
		return v, nil
	}

	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

type brokenDNS struct{}

func (brokenDNS) LookupTXT(context.Context, string) ([]string, error) {
	return nil, errors.New("timeout")
}

type page struct {
	code int
	body string
}

// sites answers by address, without a network.
type sites map[string]page

func (s sites) RoundTrip(r *http.Request) (*http.Response, error) {
	p, ok := s[r.URL.String()]
	if !ok {
		return nil, errors.New("no such host")
	}

	return &http.Response{StatusCode: p.code, Body: io.NopCloser(strings.NewReader(p.body)), Header: http.Header{"Location": {"https://elsewhere.example/"}}, Request: r}, nil
}

func client(s sites) *http.Client {
	return &http.Client{Transport: s, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func TestTheValueIsFoundInEitherPlace(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"

	value := Value(token)
	file := File("acmebot.ai")

	for name, c := range map[string]struct {
		dns  TXTResolver
		web  sites
		want Way
	}{
		"record":                     {records{"_opensi.acmebot.ai": {"other", value}}, sites{}, DNS},
		"record with spaces":         {records{"_opensi.acmebot.ai": {" " + value + " "}}, sites{}, DNS},
		"file":                       {records{}, sites{file: {200, value}}, Site},
		"file with other lines":      {records{}, sites{file: {200, "# ours\r\n" + value + "\r\n"}}, Site},
		"file at www":                {records{}, sites{File("www.acmebot.ai"): {200, value}}, Site},
		"both":                       {records{"_opensi.acmebot.ai": {value}}, sites{file: {200, value}}, DNS},
		"dns is down, file is there": {brokenDNS{}, sites{file: {200, value}}, Site},

		"nothing":                 {records{}, sites{}, None},
		"another token":           {records{"_opensi.acmebot.ai": {Value("ffffffffffffffffffffffffffffffff")}}, sites{file: {200, Value("f")}}, None},
		"record at the domain":    {records{"acmebot.ai": {value}}, sites{}, None},
		"token without its name":  {records{"_opensi.acmebot.ai": {token}}, sites{file: {200, token}}, None},
		"value inside a sentence": {records{"_opensi.acmebot.ai": {"x" + value}}, sites{file: {200, "try " + value + " today"}}, None},
		"a page that repeats it":  {records{}, sites{file: {404, value}}, None},
		"redirect":                {records{}, sites{file: {302, value}, "https://elsewhere.example/": {200, value}}, None},
		"beyond the limit":        {records{}, sites{file: {200, strings.Repeat("x\n", fileMax) + value}}, None},
	} {
		r, err := New(client(c.web), c.dns).Look(context.Background(), "acmebot.ai", token)
		if err != nil || r.Found != c.want {
			t.Errorf("%s: %+v, %v; want %q", name, r, err, c.want)
		}

		if r.Found == None && (r.Record == "" || r.File == "") {
			t.Errorf("%s: the owner is not told what we saw: %+v", name, r)
		}
	}
}

// Under an ending that hands out names, "www." is a website of its own.
func TestTheFileAtWWWCountsOnlyForTheSameWebsite(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"

	for domain, want := range map[string]Way{"acmebot.ai": Site, "app.acmebot.ai": Site, "acme.vercel.app": Site, "surge.sh": None, "modal.run": None} {
		web := sites{File("www." + domain): {200, Value(token)}}

		if r, err := New(client(web), records{}).Look(context.Background(), domain, token); err != nil || r.Found != want {
			t.Errorf("%s: %+v, %v; want %q", domain, r, err, want)
		}
	}
}

func TestWhatWeSawIsSaid(t *testing.T) {
	file := File("acmebot.ai")

	for name, c := range map[string]struct {
		dns    TXTResolver
		web    sites
		record string
		file   string
	}{
		"nothing":  {records{}, sites{file: {404, ""}}, "no such record", "no file"},
		"other":    {records{"_opensi.acmebot.ai": {"x"}}, sites{file: {200, "x"}}, "another value", "without the value"},
		"broken":   {brokenDNS{}, sites{file: {500, ""}}, "couldn’t read the record", "error (500)"},
		"redirect": {records{}, sites{file: {301, ""}}, "", "leads to another one"},
		"silent":   {records{}, sites{}, "", "didn’t answer"},
	} {
		r, err := New(client(c.web), c.dns).Look(context.Background(), "acmebot.ai", "t")
		if err != nil || !strings.Contains(r.Record, c.record) || !strings.Contains(r.File, c.file) {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
	}
}

func TestLooksWaitForASlot(t *testing.T) {
	c := New(client(sites{}), records{})
	for range atOnce {
		c.slots <- struct{}{}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := c.Look(ctx, "acmebot.ai", "t"); !errors.Is(err, ErrBusy) {
		t.Errorf("err = %v", err)
	}
}

func TestTokensAreNotRepeated(t *testing.T) {
	seen := map[string]bool{}

	for range 1000 {
		v, err := NewToken()
		if err != nil || len(v) != 32 || seen[v] {
			t.Fatalf("%q, %v", v, err)
		}

		seen[v] = true
	}
}

// A look is one read: its connection is closed when it is over, not kept for
// a next one that may never come.
func TestALookKeepsNoConnection(t *testing.T) {
	var mu sync.Mutex

	open := map[net.Conn]bool{}
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
		mu.Lock()
		defer mu.Unlock()

		if s == http.StateClosed {
			delete(open, c)
		} else {
			open[c] = true
		}
	}

	srv.StartTLS()
	defer srv.Close()

	web := srv.Client()
	web.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}

	// The test server's certificate is for example.com.
	if got, err := New(web, records{}).Look(context.Background(), "example.com", "0123456789abcdef0123456789abcdef"); err != nil || got.File != "There is no file at that address yet." {
		t.Fatalf("%+v, %v", got, err)
	}

	for range 100 {
		mu.Lock()
		n := len(open)
		mu.Unlock()

		if n == 0 {
			return
		}

		time.Sleep(20 * time.Millisecond)
	}

	t.Error("the connection is still open 2 s after the look")
}
