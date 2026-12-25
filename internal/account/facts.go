package account

import "time"

// KeptFacts is what this package sets in a visitor's browser and how long its
// per-address limits remember an address. The privacy page states these; it
// reads them from here so that the sentence and the code cannot drift apart.
type KeptFacts struct {
	SessionCookie string
	SessionTTL    time.Duration
	OAuthCookie   string
	OAuthTTL      time.Duration
	LinkTTL       time.Duration
	// HalfCookie is the browser's half of a sign-in code; WatchCookie holds
	// the address typed on /watch until its owner has signed in.
	HalfCookie  string
	WatchCookie string
	WatchTTL    time.Duration
	// AppTTL is how long an app that is not used stays connected.
	AppTTL time.Duration
	// ConnectCookie waits while a channel is picked on Slack's or Discord's
	// own page.
	ConnectCookie string
	ConnectTTL    time.Duration
	// LongestLimit is the longest window of the limiters this package keys
	// by address: sign-in links (MagicLinkTTL), refused actions in the audit
	// log (auditFloodWindow), newsletter sign-ups (newsletterLimitWindow),
	// setting up and changing alerts (connectWindow), and the emails a
	// visitor may ask for in a day (mailWindow).
	LongestLimit time.Duration
}

// newsletterLimitWindow is the window of the newsletter's per-address limit,
// as NewNewsletter builds it. A test holds the two together.
const newsletterLimitWindow = time.Hour

// mailWindow is the window of the limits on emails a visitor can ask for.
const mailWindow = 24 * time.Hour

// Kept returns those facts.
func Kept() KeptFacts {
	longest := MagicLinkTTL
	for _, w := range []time.Duration{auditFloodWindow, newsletterLimitWindow, connectWindow, mailWindow} {
		if w > longest {
			longest = w
		}
	}

	return KeptFacts{
		SessionCookie: SessionCookie, SessionTTL: SessionTTL, OAuthCookie: oauthCookie, OAuthTTL: oauthTTL,
		ConnectCookie: stateCookie, ConnectTTL: stateTTL, LinkTTL: MagicLinkTTL, LongestLimit: longest,
		HalfCookie: halfCookie, WatchCookie: watchCookie, WatchTTL: watchTTL, AppTTL: refreshLife,
	}
}
