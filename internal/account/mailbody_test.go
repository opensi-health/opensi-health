package account

import (
	"context"
	"encoding/json"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/opensi-health/opensi-health/internal/store"
	wordrule "github.com/opensi-health/opensi-health/internal/wording"
)

var mailButton = regexp.MustCompile(`<a href="([^"]*)" target="_blank"`)

// buttonURL is the href of an HTML email's one button, unescaped.
func buttonURL(t *testing.T, page string) string {
	t.Helper()

	m := mailButton.FindAllStringSubmatch(page, -1)
	if len(m) != 1 {
		t.Fatalf("the email has %d buttons, want 1", len(m))
	}

	return stdhtml.UnescapeString(m[0][1])
}

// accountMails is every email this package sends, with the link each one's
// button must go to.
func accountMails() []struct {
	name string
	m    Message
	link string
} {
	signin := "https://health.example/auth/magic?token=abc&next=%2Fapp%2Fbilling"
	f, _ := FeatureOf(FeaturePlanPro)
	confirm := "https://health.example/newsletter/confirm?token=xyz"
	unsub := "https://health.example/newsletter/unsubscribe?token=u1"
	week := weekFacts(monday.AddDate(0, 0, -7), monday, false)
	subject, body := DigestText(week, "https://health.example")

	return []struct {
		name string
		m    Message
		link string
	}{
		{"signin", signInMail("ada@example.com", signin, "ABC-234"), signin},
		{"invite", inviteMail("bob@example.com", "ada@example.com", "ada's team", "Sign in with this email address to see it:", "https://health.example/signin"), "https://health.example/signin"},
		{"waitlist", waitlistMail("ada@example.com", f, "https://health.example/pricing", "https://health.example/waitlist/leave?token=1.a"), "https://health.example/pricing"},
		{"newsletter-confirm", newsletterConfirmMail("ada@example.com", confirm), confirm},
		{"password", passwordMail("ada@example.com", "https://health.example/forgot", true, monday), "https://health.example/forgot"},
		{"passkey", passkeyMail("ada@example.com", "iPhone", "https://health.example/keys", monday), "https://health.example/keys"},
		{"passkey-removed", passkeyRemovedMail("ada@example.com", "iPhone", "https://health.example/keys", monday), "https://health.example/keys"},
		{"github", githubMail("ada@example.com", "https://health.example/app/settings", monday), "https://health.example/app/settings"},
		{"github-removed", githubRemovedMail("ada@example.com", "https://health.example/app/settings", monday), "https://health.example/app/settings"},
		{"alert-address", alertEmailMail("ops@example.com", "a***@example.com", confirm), confirm},
		{"alerts-stopped", alertsStoppedMail("ada@example.com", "o***@example.com", "https://health.example"), "https://health.example/app/settings#alert-email"},
		{"alerts-moved", alertsMovedMail(store.AlertEmailChange{SignIn: "ada@example.com", From: "ada@example.com", To: "ops@example.com"}, "https://health.example"), "https://health.example/app/settings#alert-email"},
		{"corrections", operatorMail("root@example.com", []string{"Beam", "Groq"}, 3, "https://health.example/admin/owners"), "https://health.example/admin/owners"},
		{"weekly", Message{To: "ada@example.com", Subject: subject, Text: body + footer(unsub), HTML: DigestHTML(week, "https://health.example", unsub)}, "https://health.example/"},
	}
}

// An email is read in an inbox first: its subject is short, what follows the
// subject adds to it, and nothing is said twice before the reader gets to it.
func TestNoAccountEmailRepeatsItself(t *testing.T) {
	mails := accountMails()
	mails = append(mails, struct {
		name string
		m    Message
		link string
	}{"deleted", accountDeletedMail("ada@example.com", "https://health.example"), ""})

	for _, c := range mails {
		for _, fault := range wordrule.Repeats(c.m.Subject, c.m.HTML) {
			t.Errorf("%s: %s", c.name, fault)
		}
	}
}

func TestEveryAccountEmailHasBothPartsAndOneButtonToItsLink(t *testing.T) {
	for _, c := range accountMails() {
		if c.m.Subject == "" || !strings.Contains(c.m.Text, c.link) {
			t.Errorf("%s: the text part lacks its link %s", c.name, c.link)
		}

		if !strings.HasPrefix(c.m.HTML, "<!DOCTYPE html>") {
			t.Errorf("%s: no HTML part", c.name)

			continue
		}

		if got := buttonURL(t, c.m.HTML); got != c.link {
			t.Errorf("%s: the button goes to %q, want %q", c.name, got, c.link)
		}

		for _, s := range wordrule.Slips(c.m.Subject + "\n" + c.m.Text + "\n" + c.m.HTML) {
			t.Errorf("%s: %q", c.name, s)
		}
	}
}

func TestTheSignInEmailSaysHowLongItWorks(t *testing.T) {
	m := signInMail("ada@example.com", "https://health.example/auth/magic?token=abc", "ABC-234")

	for _, part := range []string{m.Text, m.HTML} {
		if !strings.Contains(part, "works once, for 15 minutes") || strings.Contains(part, "press Sign in") {
			t.Errorf("the sign-in email does not say plainly when it expires:\n%s", part)
		}
	}
}

func TestTheWeeklyEmailCarriesTheWeek(t *testing.T) {
	unsub := "https://health.example/newsletter/unsubscribe?token=u1"
	page := DigestHTML(weekFacts(monday.AddDate(0, 0, -7), monday, false), "https://health.example", unsub)

	for _, want := range []string{
		"Started this week (3)", ">OpenAI</b>", "Major outage, found by our own checks.", ">Lowest, 97.21%</b>", "Fastest APIs", ">180 ms</b>", "Groq, Llama 3.3 70B",
		"Quality drift", ">GPT-4o (OpenAI)</b>", "Score 81, 6 points below", `href="` + unsub + `"`, ">Unsubscribe</a>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the weekly email lacks %q", want)
		}
	}
}

func TestATeamNameIsEscapedInTheInvite(t *testing.T) {
	m := inviteMail("bob@example.com", "ada@example.com", `<b>x</b>`, "Sign in:", "https://health.example/signin")

	if strings.Contains(m.HTML, "<b>x</b>") || !strings.Contains(m.HTML, "&lt;b&gt;x&lt;/b&gt;") {
		t.Error("the team name is not escaped in the HTML part")
	}
}

func TestResendSendsTheHTMLPart(t *testing.T) {
	var got map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_ = json.NewDecoder(req.Body).Decode(&got)

		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	r := &Resend{Key: "k", From: "OpenSI Health <alerts@example.com>", HTTP: srv.Client(), URL: srv.URL}

	if err := r.Send(context.Background(), Message{To: "a@example.com", Subject: "S", Text: "T", HTML: "<p>H</p>"}); err != nil {
		t.Fatal(err)
	}

	if got["text"] != "T" || got["html"] != "<p>H</p>" {
		t.Errorf("sent %v", got)
	}

	got = nil

	if err := r.Send(context.Background(), Message{To: "a@example.com", Subject: "S", Text: "T"}); err != nil {
		t.Fatal(err)
	}

	if _, ok := got["html"]; ok {
		t.Error("a text-only email was sent with an html field")
	}
}

// TestWritePreviews writes every email of this package as an HTML file, for a
// person to look at. It runs only with MAIL_PREVIEW_DIR set:
//
//	MAIL_PREVIEW_DIR=/tmp/mail go test ./internal/account/ -run TestWritePreviews
func TestWritePreviews(t *testing.T) {
	dir := os.Getenv("MAIL_PREVIEW_DIR")
	if dir == "" {
		t.Skip("MAIL_PREVIEW_DIR is not set")
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, c := range accountMails() {
		for ext, body := range map[string]string{".html": c.m.HTML, ".txt": "Subject: " + c.m.Subject + "\n\n" + c.m.Text} {
			if err := os.WriteFile(filepath.Join(dir, c.name+ext), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// The code is a line of its own, so that it can be read off a phone.
func TestTheSignInEmailShowsItsCodeLarge(t *testing.T) {
	m := signInMail("ada@example.com", "https://health.example/auth/magic?token=abc", "ABC-234")

	if !strings.Contains(m.HTML, "letter-spacing:5px;\">ABC-234</td>") || !strings.Contains(m.Text, "ABC-234") {
		t.Errorf("the code is not on a line of its own:\n%s", m.HTML)
	}
}
