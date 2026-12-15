// Package analytics sends product events to PostHog. It is off unless
// POSTHOG_KEY is set: with no key, Capture does nothing and no request is
// made, so a self-hosted instance sends nothing to anyone by default.
package analytics

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/posthog/posthog-go"
)

// Tracker captures events. The zero value and a nil *Tracker are both no-ops.
type Tracker struct {
	client posthog.Client
	Key    string // the public project key, also used by the browser snippet
	Host   string
	// Site is the host of the site that sends the events ("opensi.health").
	// Every event carries it as $host, as a browser event does, so that one
	// filter separates the public site from a developer's machine.
	Site string
}

// New builds a tracker. An empty key gives a tracker that does nothing.
func New(key, host string) (*Tracker, error) {
	if key == "" {
		return &Tracker{}, nil
	}

	// A trailing slash is the same host; AssetHost reads the end of the name.
	host = strings.TrimRight(strings.TrimSpace(host), "/")
	if host == "" {
		host = "https://us.i.posthog.com"
	}

	c, err := posthog.NewWithConfig(key, posthog.Config{Endpoint: host})
	if err != nil {
		return &Tracker{}, err
	}

	return &Tracker{client: c, Key: key, Host: host}, nil
}

// Enabled reports whether events are being sent.
func (t *Tracker) Enabled() bool { return t != nil && t.client != nil }

// Capture queues one event. Only an account's id ("user_<n>") makes a person
// profile. distinctID "" sends an event nothing ties to a visitor. A
// browser's own anonymous id (see BrowserID) ties the event to the page views
// of the same visit and still makes no profile.
func (t *Tracker) Capture(distinctID, event string, props map[string]any) {
	if !t.Enabled() {
		return
	}

	p := posthog.NewProperties()
	for k, v := range props {
		p.Set(k, v)
	}

	if distinctID == "" {
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		distinctID = "anon_" + hex.EncodeToString(b)
	}

	if !strings.HasPrefix(distinctID, accountID) {
		p.Set("$process_person_profile", false)
	}

	if _, set := props["$host"]; !set && t.Site != "" {
		p.Set("$host", t.Site)
	}

	// The server's address says nothing about the visitor.
	p.Set("$geoip_disable", true)

	_ = t.client.Enqueue(posthog.Capture{DistinctId: distinctID, Event: event, Properties: p})
}

// accountID starts the id of a signed-in visitor.
const accountID = "user_"

// browserID is what the browser library generates for a visitor it does not
// know: a UUID, or an older random id of the same alphabet.
var browserID = regexp.MustCompile(`^[A-Za-z0-9-]{16,128}$`)

// BrowserID reads the anonymous id the PostHog browser library keeps in its
// cookie on our domain (ph_<key>_posthog), so that a server event can be
// joined to the page views of the same visit.
//
// The cookie is the visitor's to edit. Only an id of the library's own shape
// is taken: never an account's id, which would let a visitor write events
// into someone's history, and nothing that could be markup or an address.
func BrowserID(key string, cookie func(name string) string) string {
	if key == "" || cookie == nil {
		return ""
	}

	raw := cookie("ph_" + key + "_posthog")
	if raw == "" {
		return ""
	}

	if plain, err := url.QueryUnescape(raw); err == nil {
		raw = plain
	}

	var kept struct {
		ID string `json:"distinct_id"`
	}

	if json.Unmarshal([]byte(raw), &kept) != nil || !browserID.MatchString(kept.ID) {
		return ""
	}

	return kept.ID
}

// automated matches the User-Agent of a browser driven by a program: the
// headless browsers our release walks and tests use, and the explicit marker
// "opensi-walk" for a walk that runs a browser with a window.
var automated = regexp.MustCompile(`(?i)headlesschrome|headless|playwright|puppeteer|phantomjs|lighthouse|chromedp|selenium|webdriver|opensi-walk`)

// Automated reports whether a request comes from a browser driven by a
// program rather than a person. Its events are not sent: a release walk that
// signs in or fills a form would otherwise count as a visitor who did.
func Automated(userAgent string) bool { return automated.MatchString(userAgent) }

// Close flushes queued events.
func (t *Tracker) Close() {
	if t.Enabled() {
		_ = t.client.Close()
	}
}

// AssetHost is where the browser library is served from: the ingestion host
// with "-assets" in its name (us.i.posthog.com → us-assets.i.posthog.com).
func (t *Tracker) AssetHost() string {
	const suffix = ".i.posthog.com"

	if n := len(t.Host) - len(suffix); n > 0 && t.Host[n:] == suffix {
		return t.Host[:n] + "-assets" + suffix
	}

	return t.Host
}

var (
	hostName = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
	hostPort = regexp.MustCompile(`^[0-9]{1,5}$`)
	hostPath = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)*$`)
)

// Endpoint reads a configured PostHog address the way a page needs it: base
// is what the browser library is given (scheme, host and an optional path,
// no trailing slash), origin is what a Content-Security-Policy names (scheme
// and host only).
//
// Both values end up where a stray character is an injection, a response
// header and an HTML attribute, so anything that is not a plain http(s)
// address gives "", "": no credentials, query or fragment, and only letters,
// digits, dots and dashes in the host.
func Endpoint(raw string) (base, origin string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return "", ""
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", ""
	}

	name, port := strings.ToLower(u.Hostname()), u.Port()

	switch {
	case strings.Contains(name, ":"): // an IPv6 literal
		if net.ParseIP(name) == nil {
			return "", ""
		}

		name = "[" + name + "]"
	case !hostName.MatchString(name):
		return "", ""
	}

	if port == "" && strings.HasSuffix(u.Host, ":") || port != "" && !hostPort.MatchString(port) {
		return "", ""
	}

	path := strings.TrimRight(u.EscapedPath(), "/")
	if !hostPath.MatchString(path) || strings.Contains(path, "/..") || strings.Contains(path, "/./") || strings.HasSuffix(path, "/.") {
		return "", ""
	}

	origin = scheme + "://" + name
	if port != "" {
		origin += ":" + port
	}

	return origin + path, origin
}
