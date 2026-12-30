package account

import "time"

// KeptFacts is what this package sets in a visitor's browser and how long its
// per-address limits remember an address. The privacy page states these; it
// reads them from here so that the sentence and the code cannot drift apart.
type KeptFacts struct {
	SessionCookie string
	SessionTTL    time.Duration
	OAuthCookie   string
	GitHubCookie  string
	// GitHubLinkCookie is set, for OAuthTTL, on the way to GitHub to link
	// it; GitHubWaitCookie, for LinkTTL, while a GitHub sign-in waits for an
	// email.
	GitHubLinkCookie, GitHubWaitCookie string
	OAuthTTL                           time.Duration
	LinkTTL                            time.Duration
	// HalfCookie is the browser's half of a sign-in code; WatchCookie holds
	// the address typed on /watch until its owner has signed in.
	HalfCookie  string
	WatchCookie string
	WatchTTL    time.Duration
	// KnownCookie marks a browser that was signed in here; ProvedCookie, for
	// ProvedTTL, a session that has just signed in by email or with Google.
	KnownCookie  string
	KnownTTL     time.Duration
	ProvedCookie string
	ProvedTTL    time.Duration
	// AppTTL is how long an app that is not used stays connected.
	AppTTL time.Duration
	// ConnectCookie waits while a channel is picked on Slack's or Discord's
	// own page.
	ConnectCookie string
	ConnectTTL    time.Duration
	// ClaimCookie waits while a person signs in to take over an account that
	// an agent opened.
	ClaimCookie string
	ClaimTTL    time.Duration
	// GuideCookie remembers, for GuideTTL, that the guide was closed or made small.
	GuideCookie string
	GuideTTL    time.Duration
	// LongestLimit is the longest window of the limiters this package keys
	// by address: sign-in links (MagicLinkTTL), passwords (pwWindow), refused actions in the audit
	// log (auditFloodWindow), newsletter sign-ups (newsletterLimitWindow),
	// setting up and changing alerts (connectWindow), the emails a
	// visitor may ask for in a day (mailWindow), and accounts that agents
	// open (signupWindow).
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
	for _, w := range []time.Duration{auditFloodWindow, newsletterLimitWindow, connectWindow, mailWindow, pwWindow, signupWindow} {
		if w > longest {
			longest = w
		}
	}

	return KeptFacts{
		SessionCookie: SessionCookie, SessionTTL: SessionTTL, OAuthCookie: oauthCookie, GitHubCookie: githubCookie, OAuthTTL: oauthTTL,
		GitHubLinkCookie: githubLinkCookie, GitHubWaitCookie: githubWaitCookie,
		ConnectCookie: stateCookie, ConnectTTL: stateTTL, ClaimCookie: claimCookie, ClaimTTL: claimTTL, LinkTTL: MagicLinkTTL, LongestLimit: longest,
		HalfCookie: halfCookie, WatchCookie: watchCookie, WatchTTL: watchTTL, AppTTL: refreshLife,
		KnownCookie: knownCookie, KnownTTL: knownTTL, ProvedCookie: provedCookie, ProvedTTL: provedTTL,
		GuideCookie: guideCookie, GuideTTL: guideTTL,
	}
}
