package account

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/httpx"
)

// No per-address limit of this package remembers an address for longer than
// the privacy page is told.
func TestNoLimitOutlivesWhatThePrivacyPageSays(t *testing.T) {
	k := Kept()
	now := func() time.Time { return time.Unix(0, 0) }

	auth := NewAuth(nil, nil, "https://health.example", "", "", now, nil)
	news := NewNewsletter(nil, nil, "https://health.example", "", now)

	c := newConnector(Deps{})
	for i, l := range []*httpx.Limiter{c.perVisitor, c.perSite, c.perAddress, c.perAsker, c.perHost, c.perInstance, c.sent, c.codes, c.tries, c.used, c.manage} {
		if l.Window() > k.LongestLimit || l.Window() > connectWindow {
			t.Errorf("limiter %d of the alert pages remembers for %s, longer than the %s the privacy page states", i, l.Window(), k.LongestLimit)
		}
	}

	for name, w := range map[string]time.Duration{
		"sign-in links per address": auth.ipLimit.Window(), "sign-in links per email": auth.emailLimit.Window(),
		"sign-in links of a day": auth.networkDay.Window(), "one address's links of a day": auth.pairLimit.Window(),
		"newsletter sign-ups": news.limit.Window(), "newsletter sign-ups of a day": news.siteDay.Window(), "refused actions in the audit log": auditFloodWindow,
	} {
		if w > k.LongestLimit {
			t.Errorf("%s are remembered for %s, longer than the %s the privacy page states", name, w, k.LongestLimit)
		}
	}

	if news.limit.Window() != newsletterLimitWindow {
		t.Errorf("newsletterLimitWindow is %s; the limiter uses %s", newsletterLimitWindow, news.limit.Window())
	}

	if k.SessionCookie != SessionCookie || k.SessionTTL != SessionTTL || k.OAuthCookie != oauthCookie || k.OAuthTTL != oauthTTL || k.LinkTTL != MagicLinkTTL {
		t.Errorf("Kept() = %+v", k)
	}
}

// Every notice the dashboard can show is a plain sentence: no word the
// product does not use, no duration printed by Go, no stray spacing.
func TestNoticesReadCleanly(t *testing.T) {
	if len(notices) < 5 {
		t.Fatalf("only %d notices", len(notices))
	}

	goDuration := regexp.MustCompile(`\b\d+(h|m)\d+(m|s)\b`)

	for key, text := range notices {
		switch {
		case text == "":
			t.Errorf("%s is empty", key)
		case strings.Contains(strings.ToLower(text), "calm"):
			t.Errorf("%s says “calm”: %q", key, text)
		case goDuration.MatchString(text):
			t.Errorf("%s shows a Go duration: %q", key, text)
		case strings.Contains(text, "  ") || strings.Contains(text, " .") || strings.Contains(text, " ,"):
			t.Errorf("%s has stray spacing: %q", key, text)
		case !strings.HasSuffix(text, ".") && !strings.HasSuffix(text, "?") && !strings.HasSuffix(text, "!"):
			t.Errorf("%s is not a sentence: %q", key, text)
		case strings.Contains(text, "{{") || strings.Contains(text, "%!"):
			t.Errorf("%s shows an unrendered value: %q", key, text)
		}
	}
}
