package account

import (
	"context"
	"encoding/json"
	stdhtml "html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// An email to an address confirmed for alerts carries a link that stops them
// without signing in: opening it changes nothing, pressing the button does.
func TestAnAlertAddressStopsWithoutSigningIn(t *testing.T) {
	r := newAuditRig(t, 365)
	r.h.Profiles.secret = "a-secret"
	cookie, s := r.signIn("ada@example.com")

	if _, err := r.post(r.h.AlertEmailAsk, cookie, "/app/settings/alert-email", url.Values{"email": {"ops@example.org"}}, ""); err != nil {
		t.Fatal(err)
	}

	if _, err := r.confirmAlert(r.alertToken()); err != nil {
		t.Fatal(err)
	}

	send := func(to string) Message {
		if err := r.h.AlertMailer().Send(r.ctx, Message{To: to, Text: "An alert.\n", HTML: "<html><body><p>An alert.</p></body></html>"}); err != nil {
			t.Fatal(err)
		}

		return r.mail.last()
	}

	if m := send("ada@example.com"); m.Unsubscribe != "" || strings.Contains(m.Text, alertStopPath) {
		t.Errorf("an email to the sign-in address carries a stop link: %q", m.Text)
	}

	m := send("ops@example.org")

	link, err := url.Parse(m.Unsubscribe)
	if err != nil || link.Path != alertStopPath || !strings.Contains(m.Text, m.Unsubscribe) ||
		!strings.Contains(m.HTML, "Stop the alerts sent to this address</a></p>\n</body>") {
		t.Fatalf("the email: %+v, %v", m, err)
	}

	token := link.Query().Get("token")

	open := func(token string) (string, error) {
		ex := exchange("", nil)
		ex.Query.Set("token", token)

		out, err := r.req(r.h.AlertStopPage, ex, "")

		return stdhtml.UnescapeString(html(t, out)), err
	}

	page, err := open(token)
	if err != nil || !strings.Contains(page, `action="/alert-email/stop"`) || !strings.Contains(page, "ops@example.org") {
		t.Fatalf("opening the link: %v\n%s", err, page)
	}

	if p, _ := r.h.Profiles.Get(r.ctx, s.UserID); p.AlertEmail != "ops@example.org" {
		t.Fatal("opening the link stopped the alerts")
	}

	if _, err := open(token + "0"); statusOf(err) == 0 {
		t.Error("a changed token was taken")
	}

	out, err := r.req(r.h.AlertStop, exchange("", url.Values{"token": {token}}), "")
	if err != nil || !strings.Contains(html(t, out), "Alerts stopped") {
		t.Fatalf("pressing the button: %v", err)
	}

	if p, _ := r.h.Profiles.Get(r.ctx, s.UserID); p.AlertEmail != "" {
		t.Errorf("alerts still go to %s", p.AlertEmail)
	}

	if m := send("ops@example.org"); m.Unsubscribe != "" {
		t.Error("the address still gets the link")
	}

	if _, err := r.req(r.h.AlertStop, exchange("", url.Values{"token": {token}}), ""); statusOf(err) == 0 {
		t.Error("a used link says it stopped something")
	}
}

// The link is also in the headers a mail program's own button reads.
func TestAnUnsubscribeLinkIsInTheHeaders(t *testing.T) {
	var body string

	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		body = string(b)
	}))
	defer srv.Close()

	m := &Resend{Key: "k", From: "a@example.com", HTTP: srv.Client(), URL: srv.URL}

	if err := m.Send(context.Background(), Message{To: "b@example.org", Unsubscribe: "https://health.example/stop"}); err != nil {
		t.Fatal(err)
	}

	var sent struct {
		Headers map[string]string `json:"headers"`
	}

	if err := json.Unmarshal([]byte(body), &sent); err != nil || sent.Headers["List-Unsubscribe"] != "<https://health.example/stop>" ||
		sent.Headers["List-Unsubscribe-Post"] != "List-Unsubscribe=One-Click" {
		t.Errorf("sent %s, %v", body, err)
	}
}
