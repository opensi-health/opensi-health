package account

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// home is where a sign-in lands when it carries nowhere to go.
const home = "/app"

// returnTo is the pages a sign-in may come back to: the app, the admin
// pages, and the public pages a visitor starts a sign-in from.
var returnTo = []string{home, "/admin", "/status", "/pricing", "/waitlist", consentPath, claimPath}

// SafeNext is next if it is one of the returnTo pages on this site, and ""
// otherwise. It is the only check between a query string and a redirect, so
// it accepts a path under those and nothing that could leave the site: no
// scheme, no host, no "//" or backslash, no control character.
func SafeNext(next string) string {
	if next == "" || len(next) > 512 || strings.ContainsAny(next, "\\\r\n\t") {
		return ""
	}

	known := next == "/human" || next == "/#ask" || next == "/down-or-me#ask"

	for _, p := range returnTo {
		if next == p || strings.HasPrefix(next, p+"/") || strings.HasPrefix(next, p+"?") {
			known = true

			break
		}
	}

	if !known {
		return ""
	}

	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || strings.Contains(u.Path, "//") {
		return ""
	}

	return next
}

// landing is where a sign-in sends the visitor: next if it is safe, home
// otherwise.
func landing(next string) string {
	if next = SafeNext(next); next != "" {
		return next
	}

	return home
}

// nextQuery is "?next=..." for the page a signed-out visitor asked for, so
// the sign-in can bring them back to it: "Choose Pro" on the pricing page
// leads to the checkout, not to the dashboard. Only a GET is carried; a form
// that was posted is not sent again.
func nextQuery(ex *httpx.Exchange) string {
	if ex.Method != http.MethodGet && ex.Method != "" {
		return ""
	}

	next := ex.Path
	if q := ex.Query.Encode(); q != "" {
		next += "?" + q
	}

	if next = SafeNext(next); next == "" || next == home {
		return ""
	}

	return "?next=" + url.QueryEscape(next)
}
