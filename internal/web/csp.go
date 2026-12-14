package web

import (
	"regexp"
	"strings"

	"github.com/opensi-health/opensi-health/internal/analytics"
)

// browserAnalytics settles, once, whether pages load PostHog and from where.
//
// The two configured addresses are reduced to what a page may carry (see
// analytics.Endpoint). If either is not a plain http(s) address the browser
// side is switched off, tag and policy together: a page must never ask for
// something its own policy refuses, and a configured value must never be
// able to write a directive of its own into the policy.
func (w *Web) browserAnalytics() {
	if w.PostHogKey == "" {
		return
	}

	host, ingest := analytics.Endpoint(w.PostHogHost)
	assets, library := analytics.Endpoint(w.PostHogAssets)

	if ingest == "" || library == "" {
		w.Logf("browser analytics is off: POSTHOG_HOST %q is not a plain http(s) address", w.PostHogHost)
		w.PostHogKey, w.PostHogHost, w.PostHogAssets = "", "", ""

		return
	}

	// Through our own proxy the browser needs no other origin: the tag names
	// our path and the policy names nobody.
	if w.PostHogProxy != "" {
		w.postHogUI = analytics.UIHost(host)
		w.PostHogHost, w.PostHogAssets = w.PostHogProxy, w.PostHogProxy

		return
	}

	w.PostHogHost, w.PostHogAssets = host, assets
	w.cspIngest, w.cspAssets = ingest, library
}

// replayWorker lets session replay start its worker from a blob: or data:
// address, as PostHog documents. It is worker-src only: script-src, which
// worker-src would otherwise fall back to, still refuses both.
const replayWorker = "worker-src 'self' blob: data:"

// ahrefsOrigin serves the Ahrefs Web Analytics script and receives its
// events: the script posts to /api/event on the origin it was loaded from
// (read in analytics.js on 2026-10-08; it sets no cookie and uses no browser
// storage). RE-CHECK when Ahrefs changes the script.
const ahrefsOrigin = "https://analytics.ahrefs.com"

// What Google Analytics 4 needs, as Google's Content Security Policy guide
// for the Google tag lists it (script-src and connect-src; this policy sets
// no img-src, so images are not restricted). RE-CHECK against
// https://developers.google.com/tag-platform/security/guides/csp when the
// tag changes: the page was not readable by a program on 2026-10-08, so the
// list is checked in a browser on the live site instead.
const (
	googleTagScript  = "https://*.googletagmanager.com"
	googleTagConnect = "https://*.google-analytics.com https://*.analytics.google.com https://*.googletagmanager.com"
)

var googleTagRE = regexp.MustCompile(`^G-[A-Z0-9]{4,20}$`)

// googleTagID is the Google Analytics 4 tag ID pages load, or "" when
// GOOGLE_TAG_ID is not set or is not such an ID.
func (w *Web) googleTagID() string {
	if googleTagRE.MatchString(w.GoogleTagID) {
		return w.GoogleTagID
	}

	return ""
}

// setsCookies reports whether a library that can set a cookie is on: PostHog
// or Google Analytics. Pages then carry the cookie choice, and neither sets a
// cookie before the visitor accepts. The Ahrefs script sets none.
func (w *Web) setsCookies() bool {
	return w.PostHogKey != "" || w.googleTagID() != ""
}

var ahrefsKeyRE = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

// ahrefsKey is the site key the Ahrefs script is loaded with, or "" when
// AHREFS_KEY is not set or is not a key: such a value is never put in a page.
func (w *Web) ahrefsKey() string {
	if ahrefsKeyRE.MatchString(w.AhrefsKey) {
		return w.AhrefsKey
	}

	return ""
}

// CSP is the Content-Security-Policy of a response.
//
// Scripts come from files only: our own (/static/) and, when PostHog is on,
// the one origin its library is served from. No page has an inline script,
// an inline handler or a javascript: link, so nothing is allowed by hash or
// nonce and 'unsafe-inline' is never needed; what a page needs to tell a
// script travels in data attributes (see the analytics tag in layout.html).
//
// Nothing may frame a page except the embed widget, which exists to be
// framed; forms post to us only; plugins and <base> are off. Styles and
// images are not restricted: the pages use inline style attributes.
// Connections are restricted when PostHog is on, to us (HTMX) and the one
// origin events are sent to.
//
// RE-CHECK when the PostHog browser library or the project's PostHog
// features change (unverified against vendor documentation, the repository
// cites none; see docs/DECISIONS.md "Analytics"):
//   - the library is fetched from <assets>/static/array.js and loads its
//     further scripts (remote config, lazy-loaded features) from that same
//     origin, without eval;
//   - events, flags and remote config are requested from the ingestion origin
//     only. A feature that connects to the assets origin needs it added to
//     connect-src;
//   - session replay starts a worker from a blob: URL: see replayWorker.
//
// With PostHogProxy set the library and every request go through this site
// (analytics.Proxy), so the policy names no PostHog origin at all.
func (w *Web) CSP(embed bool) string {
	parts := []string{"base-uri 'self'", "object-src 'none'", "form-action 'self'"}

	// What the visit-statistics scripts add: where each is loaded from and
	// where it reports to. The Ahrefs script uses one origin for both.
	var script, connect string
	if w.ahrefsKey() != "" {
		script, connect = " "+ahrefsOrigin, " "+ahrefsOrigin
	}

	if w.googleTagID() != "" {
		script, connect = script+" "+googleTagScript, connect+" "+googleTagConnect
	}

	switch {
	case w.PostHogKey == "" && script == "":
		parts = append(parts, "script-src 'self'")
	case w.PostHogKey == "":
		parts = append(parts, "script-src 'self'"+script, "connect-src 'self'"+connect)
	case w.cspAssets == "":
		parts = append(parts, "script-src 'self'"+script, "connect-src 'self'"+connect, replayWorker)
	default:
		parts = append(parts, "script-src 'self' "+w.cspAssets+script, "connect-src 'self' "+w.cspIngest+connect, replayWorker)
	}

	if embed {
		parts = append(parts, "frame-ancestors *")
	} else {
		parts = append(parts, "frame-ancestors 'none'")
	}

	return strings.Join(parts, "; ")
}
