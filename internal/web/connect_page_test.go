package web

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/account"
	rule "github.com/opensi-health/opensi-health/internal/wording"
)

type connectPick struct {
	Slug, Name, Terms string
	Picked            bool
}

func connectData(step string) map[string]any {
	return map[string]any{
		"Step": step, "Title": "Set up alerts", "Free": 3, "Token": "t0k3n", "Secret": "s3cret", "Link": "https://x/alerts/manage?token=t0k3n", "New": true,
		"First": []connectPick{{"openai", "OpenAI API", "openai", true}}, "Rest": []connectPick{{"exa", "Exa", "exa", false}},
		"Services": []account.ServiceRef{{Slug: "openai", Name: "OpenAI"}}, "Names": []string{"OpenAI API"}, "To": "slack", "Back": "/alerts?service=openai",
		"Places": []struct{ Kind, Mark, Name, Does string }{{"slack", "Sl", "Slack", "Paste it."}}, "Slack": true, "Discord": true,
		"Guest": account.GuestView{Kind: "slack", Place: "#alerts"}, "Kind": "Slack", "Host": "x.example", "Pending": "sealed", "Minutes": 15, "Serious": false,
	}
}

// The later steps show a secret or carry the link's token in the address, and
// so does the page that Slack and Discord send people back to: none of them
// loads a script that would send it on. The first step does, like any page.
func TestI143TheSetupPagesWithASecretLoadNoAnalytics(t *testing.T) {
	t.Parallel()

	off, _ := site(t)
	w := withPostHog(t, off, phIngestUS, phAssetsUS)
	w.AhrefsKey, w.GoogleTagID = "abcdefgh12345678", "G-ABCDE12345"

	analytics := regexp.MustCompile(`data-posthog|pulse\.js|ahrefs|googletagmanager|gtag\.js|consent\.js|id="consent"`)

	for _, tc := range []struct {
		step, path string
		loads      bool
	}{
		{"setup", "/alerts", true}, {"setup", "/connect/slack/callback", false}, {"paste", "/alerts/connect", false}, {"code", "/alerts/code", false},
		{"manage", "/alerts/manage", false}, {"manage", "/alerts/code", false}, {"ask", "/alerts/manage", false}, {"stopped", "/alerts/manage", false}, {"nolink", "/alerts/manage", false},
	} {
		page := do(t, func(ctx *gofr.Context) (any, error) { return w.Page(ctx, "app_connect", connectData(tc.step)) }, in{url: tc.path}).body

		if analytics.MatchString(page) != tc.loads {
			t.Errorf("%s at %s: analytics loaded %v, want %v", tc.step, tc.path, !tc.loads, tc.loads)
		}

		mustHave(t, tc.step, page, `<meta name="robots" content="noindex">`, "<h1>")

		if n := strings.Count(page, "<h1"); n != 1 {
			t.Errorf("%s: %d headings", tc.step, n)
		}

		text := regexp.MustCompile(`(?s)<(script|style).*?</(script|style)>|<[^>]*>`).ReplaceAllString(mainOf(t, page), " ")
		if slips := rule.Slips(text); len(slips) != 0 {
			t.Errorf("%s: %v", tc.step, slips)
		}
	}
}

// The privacy page says what is kept of somebody with no account, where that
// is possible, and names the cookie only where it can be set.
func TestI143ThePrivacyPageSaysWhatIsKeptWithoutAnAccount(t *testing.T) {
	t.Parallel()

	w, _ := site(t)

	page := func(caps Capabilities) string { return squeeze(with(t, w, caps, w.static_("privacy"), nil)) }

	w.Visitor.ConnectCookie, w.Visitor.ConnectMinutes = "opensi_connect", 10
	mustHave(t, "both", page(testCaps), "Alerts without an account:", "opensi_connect", "for up to 10 minutes", "only a hash", "for 90 days we delete all of it", "five times in a row over at least a day", "setting up and changing alerts")

	w.Visitor.ConnectCookie = ""
	body := page(testCaps)
	mustHave(t, "no app", body, "Alerts without an account:")
	mustLack(t, "no app", body, "opensi_connect", "Slack’s or Discord’s own page")

	mustLack(t, "nothing stored", page(account.Deps{ResendAPIKey: "re_1", SessionSecret: "s"}.Capabilities()), "Alerts without an account:")

	if src, err := os.ReadFile("../../web/templates/privacy.html"); err != nil || !strings.Contains(string(src), "Disconnect, behind that link, deletes all of it") {
		t.Errorf("the page does not say how to delete it: %v", err)
	}
}
