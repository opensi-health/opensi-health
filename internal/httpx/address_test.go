package httpx

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func forwarded(lines ...string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.1:55"

	for _, l := range lines {
		r.Header.Add("X-Forwarded-For", l)
	}

	return r
}

// Behind n proxies the visitor's address is the nth from the right, whatever
// the visitor put into the header before the first proxy saw it.
func TestAVisitorCannotChooseTheirAddress(t *testing.T) {
	const visitor = "198.51.100.7"

	proxies := []string{"10.0.0.2", "10.0.0.3", "10.0.0.4"}
	forged := [][]string{nil, {"192.0.2.66"}, {"192.0.2.66, 192.0.2.67"}, {"192.0.2.66", "192.0.2.67"}, {""}, {","}, {"nonsense, 192.0.2.66,"}, {strings.Repeat("192.0.2.66,", 200) + "192.0.2.66"}}

	for hops := range 4 {
		for _, by := range forged {
			// What n proxies make of it: each adds the address it was called from.
			added := append([]string{visitor}, proxies[:max(hops, 1)-1]...)

			for name, r := range map[string]*http.Request{
				"on lines of their own": forwarded(append(slices.Clone(by), added...)...),
				"on the last line":      forwarded(strings.Join(append(slices.Clone(by), added...), ", ")),
			} {
				if got, amiss := clientIP(r, "X-Forwarded-For", hops); got != visitor || amiss != "" {
					t.Errorf("hops %d, sent %.40q, %s: %q, %q", hops, by, name, got, amiss)
				}
			}
		}
	}
}

// With neither setting nothing a request carries changes its address, and
// CLIENT_IP_HOPS alone does nothing.
func TestWithNoHeaderSetTheAddressIsTheConnections(t *testing.T) {
	r := forwarded("192.0.2.66, 198.51.100.7")
	r.Header.Set("X-Real-Ip", "192.0.2.66")

	for _, hops := range []int{0, 1, 2, 9} {
		e, _ := serve(t, Options{IPHops: hops, Errorf: t.Errorf}, r, nil)
		if e.IP != "10.0.0.1" {
			t.Errorf("hops %d: %q", hops, e.IP)
		}
	}
}

// A place that does not fit the list is told once, without an address. No
// list at all, or a right place, says nothing.
func TestAPlaceThatDoesNotFitIsToldOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hops  int
		lines []string
		want  string
		amiss string
	}{
		{"no list", 3, nil, "10.0.0.1", ""},
		{"a blank list", 3, []string{"", " , "}, "10.0.0.1", ""},
		{"too short", 3, []string{"192.0.2.66, 198.51.100.7"}, "198.51.100.7", tooShort},
		{"no address", 1, []string{"198.51.100.7, unknown"}, "10.0.0.1", unreadable},
		{"an empty place", 1, []string{"198.51.100.7,"}, "10.0.0.1", unreadable},
		{"one of our own proxies", 0, []string{"198.51.100.7, 10.0.0.2"}, "10.0.0.2", inside},
		{"a provider's inner address", 1, []string{"198.51.100.7, 100.64.1.2"}, "100.64.1.2", inside},
		{"a visitor on our own network", 2, []string{"10.0.0.9, 10.0.0.2"}, "10.0.0.9", ""},
		{"the visitor, behind two", 2, []string{"198.51.100.7, 10.0.0.2"}, "198.51.100.7", ""},
		{"a port behind it", 1, []string{"198.51.100.7:4711"}, "198.51.100.7", ""},
		{"IPv6 with a port", 1, []string{"[2001:db8::7]:4711"}, "2001:db8::7", ""},
		{"IPv6 in brackets", 1, []string{"[2001:db8::7]"}, "2001:db8::7", ""},
		{"IPv6", 1, []string{"2001:DB8:0::7"}, "2001:db8::7", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var said []string

			h := Middleware(Options{IPHeader: "X-Forwarded-For", IPHops: tc.hops, Errorf: func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }})

			for range 3 {
				h(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					if e := From(r.Context()); e.IP != tc.want || e.AddressAmiss() != tc.amiss {
						t.Errorf("%q, amiss %q", e.IP, e.AddressAmiss())
					}
				})).ServeHTTP(httptest.NewRecorder(), forwarded(tc.lines...))
			}

			if tc.amiss == "" && len(said) == 0 {
				return
			}

			if len(said) != 1 || !strings.Contains(said[0], tc.amiss) || strings.Contains(said[0], "198.51") || strings.Contains(said[0], "10.0") || strings.Contains(said[0], "100.64") {
				t.Errorf("said %q", said)
			}
		})
	}
}

func TestWhichHeadersHoldAList(t *testing.T) {
	for h, want := range map[string]bool{"": false, "X-Forwarded-For": true, "x-original-forwarded-for": true, "cf-connecting-ip": false, "CF-Connecting-IP": false, "X-Real-IP": false, "True-Client-IP": false} {
		if HoldsList(h) != want {
			t.Errorf("HoldsList(%q) = %v", h, !want)
		}
	}
}

// The readings name, for each address the request carries, the settings that
// give it, and the one in use is what the rate limits see.
func TestAddressReadings(t *testing.T) {
	r := forwarded("198.51.100.7, 10.0.0.3", "10.0.0.2")
	r.Header.Set("X-Real-Ip", "10.0.0.9")

	const list = "|0|10.0.0.1 X-Forwarded-For|1|10.0.0.2 X-Forwarded-For|2|10.0.0.3 X-Forwarded-For|3|198.51.100.7 X-Real-Ip|0|10.0.0.9"

	for _, tc := range []struct {
		o   Options
		use string // "" when no row matches the settings
	}{
		{Options{}, "10.0.0.1"},
		{Options{IPHeader: "x-forwarded-for"}, "10.0.0.2"},
		{Options{IPHeader: "X-Forwarded-For", IPHops: 3}, "198.51.100.7"},
		{Options{IPHeader: "X-Forwarded-For", IPHops: 4}, ""},
		{Options{IPHeader: "X-Real-IP", IPHops: 2}, "10.0.0.9"},
		{Options{IPHeader: "CF-Connecting-IP"}, ""},
	} {
		e, _ := serve(t, tc.o, r, nil)

		var got []string

		use := ""

		for _, a := range e.AddressReadings() {
			got = append(got, fmt.Sprintf("%s|%d|%s", a.Header, a.Hops, a.IP))

			if a.InUse {
				use += a.IP
			}
		}

		if strings.Join(got, " ") != list || use != tc.use || (use != "" && use != e.IP) {
			t.Errorf("%+v: %q, in use %q, the limits see %q", tc.o, got, use, e.IP)
		}
	}

	e, _ := serve(t, Options{}, forwarded(strings.Repeat("192.0.2.1,", 5000)+"192.0.2.1"), nil)
	if n := len(e.AddressReadings()); n != 1+maxReadings {
		t.Errorf("a long list gives %d rows", n)
	}

	// The place in use is on the list however far left it is, and what is no
	// address is not shown as one.
	e, _ = serve(t, Options{IPHeader: "X-Forwarded-For", IPHops: 7}, forwarded("", "198.51.100.7,10.0.0.7,10.0.0.6,10.0.0.5,10.0.0.4,10.0.0.3,unknown"), nil)

	rows := e.AddressReadings()
	if last := rows[len(rows)-1]; len(rows) != 1+maxReadings+1 || last.Hops != 7 || last.IP != "198.51.100.7" || !last.InUse || rows[1].IP != "" {
		t.Errorf("rows %+v", rows)
	}

	if e := new(Exchange); e.AddressReadings() != nil || e.AddressAmiss() != "" {
		t.Error("an exchange with no request has readings")
	}
}
