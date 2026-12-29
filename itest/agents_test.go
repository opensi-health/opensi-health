//go:build integration

package itest

import (
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"
)

// An agent with nobody to sign in opens an account, sets an alert, and gives
// its person the link; the person signs in and takes the account over.
// Everything goes over HTTP to the binary, and nothing leaves this machine:
// no place takes an address here, so none is added.
func TestAnAgentAloneOpensAnAccount(t *testing.T) {
	h := setup(t)
	name, db := h.newDB()
	h.migrate(name)

	// Without the switch the tool is not there.
	p := h.start("closed", name, map[string]string{"SITES_PRIVATE": "on"})
	if _, _, body := p.tool("", "create_account", map[string]any{"name": "x"}); !strings.Contains(body, "unknown tool") {
		t.Errorf("switched off, create_account answers %s", body)
	}

	if page := p.browser().get("/terms"); strings.Contains(page.body, "software agents") {
		t.Error("switched off, the terms speak of it")
	}

	p.stop(syscall.SIGTERM, 25*time.Second)

	p = h.start("agents", name, map[string]string{"SITES_PRIVATE": "on", "AGENT_SIGNUP": "on"})

	// Every page that an agent reads first says so.
	for path, want := range map[string]string{"/llms.txt": "Call create_account", "/docs/api": `id="agents"`, "/terms": `id="agents"`, "/privacy": `id="agents"`, "/guides/mcp": "create_account"} {
		if page := p.browser().get(path); !strings.Contains(page.body, want) {
			t.Errorf("switched on, %s does not say %q", path, want)
		}
	}

	out := p.call("", "create_account", map[string]any{"name": "Nightly job"})
	if out.Failed {
		t.Fatal(out.Text)
	}

	key, link := out.Data["account_key"].(string), out.Data["claim_link"].(string)
	if !strings.HasPrefix(key, "opensi_agent_") || !strings.HasPrefix(link, p.base+"/claim?token=") {
		t.Fatalf("%q, %q", key, link)
	}

	// As a header, and as an argument.
	if out = p.call(key, "alert_me", map[string]any{"services": []string{"claude"}}); out.Failed || !strings.Contains(out.Text, "there is no working place") {
		t.Errorf("alert_me: %s", out.Text)
	}

	if out = p.call("", "my_alerts", map[string]any{"account_key": key}); out.Failed || !strings.Contains(out.Text, link) || !strings.Contains(out.Text, "to every channel") {
		t.Errorf("my_alerts: %s", out.Text)
	}

	if out = p.call(key, "watch", map[string]any{"address": "myapp.com"}); !out.Failed || !strings.Contains(out.Text, link) {
		t.Errorf("watch: %s", out.Text)
	}

	for _, bad := range []string{"https://127.0.0.1/x", "https://169.254.169.254/latest", "http://example.com/", "https://localhost/x", p.base} {
		if out = p.call(key, "add_alert_place", map[string]any{"address": bad}); !out.Failed {
			t.Errorf("took %s: %s", bad, out.Text)
		}
	}

	if n := count(t, db, `SELECT COUNT(*) FROM alert_channels`) + count(t, db, `SELECT COUNT(*) FROM private_targets`); n != 0 {
		t.Errorf("%d places or websites are stored", n)
	}

	// The key opens nothing but the tools.
	for _, path := range []string{"/app", "/app/alerts", "/app/services", "/api/v1/my/services"} {
		if code := p.ask(http.MethodGet, path, map[string]string{"Authorization": "Bearer " + key}); code == http.StatusOK {
			t.Errorf("the key opens %s", path)
		}
	}

	// Four more, and this address has used up its hour.
	for i := range 5 {
		out = p.call("", "create_account", map[string]any{"name": "Another"})
		if out.Failed != (i == 4) {
			t.Errorf("account %d: %s", i+2, out.Text)
		}
	}

	// The person: the link, the sign-in, the page, the button.
	bob := p.browser()
	bob.get(link).goes(t, "/claim")

	page := bob.get("/claim")
	if page.code != http.StatusOK || !strings.Contains(page.body, "Nightly job") || !strings.Contains(page.body, "Claude") || page.header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("the claim page answers %d", page.code)
	}

	bob.signIn("bob@example.com", "/claim")

	page = bob.get("/claim")
	form := url.Values{"csrf": {page.field(t, "csrf")}, "shown": {page.field(t, "shown")}, "agent": {"keep"}}
	bob.post("/claim", form).goes(t, "/app/alerts?msg=claimed")

	if page = bob.get("/app/alerts?msg=claimed"); !strings.Contains(page.body, "This account is yours now") || !strings.Contains(page.body, "Claude") {
		t.Errorf("the dashboard answers %d and lacks the alert", page.code)
	}

	if page = bob.get("/app/services"); !strings.Contains(page.body, "Nightly job") {
		t.Error("the agent is not among the connected apps")
	}

	if n := count(t, db, `SELECT COUNT(*) FROM teams t JOIN users u ON u.id = t.owner_id WHERE u.email = 'bob@example.com'`); n != 1 {
		t.Errorf("he owns %d accounts, want the one he took over", n)
	}

	// The agent goes on with its key, in his account.
	if out = p.call(key, "my_alerts", nil); out.Failed || strings.Contains(out.Text, "/claim") || !strings.Contains(out.Text, "to every channel") {
		t.Errorf("after: %s", out.Text)
	}

	if out = p.call(key, "my_services", nil); out.Failed {
		t.Errorf("after: %s", out.Text)
	}

	// The link is used up.
	eve := p.browser()
	eve.get(link).goes(t, "/claim")

	if page = eve.get("/claim"); page.code != http.StatusNotFound || !strings.Contains(page.body, "no longer works") {
		t.Errorf("a used link answers %d", page.code)
	}

	p.stop(syscall.SIGTERM, 25*time.Second)

	token := link[strings.Index(link, "token=")+len("token="):]
	log := p.log()

	for what, secret := range map[string]string{"the key": key, "the claim link": token} {
		if strings.Contains(log, secret) {
			t.Errorf("the log holds %s", what)
		}

		if n := count(t, db, `SELECT COUNT(*) FROM app_tokens WHERE hash = ?`, secret) + count(t, db, `SELECT COUNT(*) FROM agent_accounts WHERE claim_hash = ?`, secret); n != 0 {
			t.Errorf("%s is stored as it is", what)
		}
	}

	if strings.Contains(log, "agents.invalid") {
		t.Error("something was mailed to a placeholder, or the log names one")
	}
}
