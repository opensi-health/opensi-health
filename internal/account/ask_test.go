package account

import (
	stdhtml "html"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"gofr.dev/pkg/gofr"
)

// Every removal in the dashboard asks first, on the server. Asking changes
// nothing, needs the token as the removal does, and its form goes on to it.
func TestI54EveryRemovalAsksFirst(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	r.plan(s.TeamID, Pro)

	// In this order, every time: the alert takes the fake's first number, so
	// 1 below names it and no channel.
	for _, add := range []struct {
		path string
		h    gofr.Handler
		form url.Values
	}{
		{"/app/keys", r.h.KeyAdd, url.Values{"name": {"CI pipeline"}}},
		{"/app/alerts", r.h.AlertAdd, url.Values{"service": {"openai"}}},
		{"/app/channels", r.h.ChannelAdd, url.Values{"kind": {ChannelWebhook}, "url": {"https://hooks.example.com/a"}}},
	} {
		if _, err := r.post(add.h, cookie, add.path, add.form, ""); err != nil {
			t.Fatalf("%s: %v", add.path, err)
		}
	}

	keys, rules := len(r.repo.keys), len(r.alerts.rules)
	rows := len(r.audit.all())

	for _, tc := range []struct {
		path, id, title, button string
		h                       gofr.Handler
	}{
		{"/app/alerts/1/delete", "1", "Remove your alert for ", "Remove alert", r.h.asks(r.h.askAlert(), r.h.AlertDelete)},
		{"/app/channels/1/delete", "1", "Remove this channel?", "Remove channel", r.h.asks(r.h.askChannel(), r.h.ChannelDelete)},
		{"/app/keys/1/revoke", "1", "Revoke th", "Revoke", r.h.asks(r.h.askKey(), r.h.KeyRevoke)},
		{"/app/probes/1/delete", "1", "Remove this check?", "Remove", r.h.asks(r.h.askProbe(), r.h.ProbeDelete)},
		{"/app/team/remove", "", "Remove this member from the team?", "Remove", r.h.asks(r.h.askMember(), r.h.TeamRemove)},
		{"/app/team/leave", "", "Leave “", "Leave", r.h.asks(askLeave, r.h.TeamLeave)},
	} {
		out, err := r.post(tc.h, cookie, tc.path, url.Values{"ask": {"1"}, "user": {"42"}}, tc.id)
		if err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}

		_, dialog, ok := strings.Cut(stdhtml.UnescapeString(html(t, out)), `id="ask"`)
		dialog, _, _ = strings.Cut(dialog, "</form>")

		for _, want := range []string{`action="` + tc.path + `"`, tc.title, ">" + tc.button + "</button>", `name="user" value="42"`, `name="csrf"`} {
			if !ok || !strings.Contains(dialog, want) {
				t.Errorf("%s: the question lacks %q", tc.path, want)
			}
		}

		if strings.Contains(dialog, `name="ask"`) {
			t.Errorf("%s: the answer would be asked again", tc.path)
		}

		if out, _ := r.post(tc.h, cookie, tc.path, url.Values{"ask": {"1"}, "csrf": {"wrong"}}, tc.id); out != nil && strings.Contains(html(t, out), `id="ask"`) {
			t.Errorf("%s: asked without the token", tc.path)
		}
	}

	if len(r.repo.keys) != keys || len(r.alerts.rules) != rules {
		t.Error("asking removed something")
	}

	for _, row := range r.audit.all()[rows:] {
		if row.Action != ActCSRFRefused {
			t.Errorf("asking wrote the audit row %s", row.Action)
		}
	}

	// No remove button of the tables skips the question.
	src, err := os.ReadFile("../../web/templates/app_dashboard.html")
	if err != nil {
		t.Fatal(err)
	}

	forms := regexp.MustCompile(`<form method="post" action="[^>]*/(?:delete|revoke|leave|remove)(?:\{\{[^}]*\}\})?"[^>]*>(.{0,45})`).FindAllStringSubmatch(string(src), -1)
	if len(forms) != 6 {
		t.Errorf("%d remove forms, want 6", len(forms))
	}

	for _, f := range forms {
		if !strings.HasPrefix(f[1], `<input type="hidden" name="ask" value="1"`) {
			t.Errorf("a remove form does not ask: %s", f[0])
		}
	}
}

// Revoked keys are never deleted, so the page shows the newest ten and says
// how many more there are; an active key is always shown, and first.
func TestTheKeysPageShowsTenRevokedKeys(t *testing.T) {
	r := newAuditRig(t, 365)
	cookie, s := r.signIn("ada@example.com")
	r.plan(s.TeamID, Pro)

	if _, err := r.post(r.h.KeyAdd, cookie, "/app/keys", url.Values{"name": {"still-active"}}, ""); err != nil {
		t.Fatal(err)
	}

	for range 13 {
		if _, err := r.post(r.h.KeyAdd, cookie, "/app/keys", url.Values{"name": {"old"}}, ""); err != nil {
			t.Fatal(err)
		}
	}

	for _, k := range r.repo.keys {
		if k.Name == "old" {
			k.RevokedAt = r.clk.now()
		}
	}

	out, err := r.getAt(r.h.Dashboard, cookie, "/app/keys", nil)
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	if n := strings.Count(page, ">Revoked</span>"); n != revokedShown || !strings.Contains(page, "3 older revoked keys are not shown.") {
		t.Errorf("%d revoked keys shown, want %d and a line about the other 3", n, revokedShown)
	}

	if at := strings.Index(page, "still-active"); at < 0 || at > strings.Index(page, ">Revoked</span>") {
		t.Error("the active key is not shown first")
	}
}

// The question names a channel as the team does.
func TestRemovingAChannelNamesIt(t *testing.T) {
	r := newAlertsRig(t)

	out, err := r.post(r.h.asks(r.h.askChannel(), r.h.ChannelDelete), r.cookie, "/app/channels/12/delete", url.Values{"ask": {"1"}}, "12")
	if err != nil {
		t.Fatal(err)
	}

	contains(t, html(t, out), "Stop sending alerts to Payments?")
}
