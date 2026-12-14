package account

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// home is where a sign-in lands when it carries nowhere to go.
const home = "/app"

// SafeNext is next if it is a page of the signed-in app on this site, and
// "" otherwise. It is the only check between a query string and a redirect,
// so it accepts a path under /app and nothing that could leave the site:
// no scheme, no host, no "//" or backslash, no control character.
func SafeNext(next string) string {
	if next == "" || len(next) > 512 || strings.ContainsAny(next, "\\\r\n\t") {
		return ""
	}

	if next != home && !strings.HasPrefix(next, home+"/") && !strings.HasPrefix(next, home+"?") {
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
