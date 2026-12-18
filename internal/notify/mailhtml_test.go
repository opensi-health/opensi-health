package notify

import (
	"context"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/account"
	"github.com/opensi-health/opensi-health/internal/incident"
	"github.com/opensi-health/opensi-health/internal/probe"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
	"github.com/opensi-health/opensi-health/internal/wording"
)

var htmlButton = regexp.MustCompile(`<a href="([^"]*)" target="_blank"`)

func buttonOf(t *testing.T, what, page string) string {
	t.Helper()

	m := htmlButton.FindAllStringSubmatch(page, -1)
	if len(m) != 1 {
		t.Fatalf("%s: %d buttons, want 1", what, len(m))
	}

	return html.UnescapeString(m[0][1])
}

const incLink = "https://health.example/incidents/9007199254740993"

type sample struct {
	name   string
	msg    account.Message
	button string
	manage string
}

// notifyMails is every email this package sends, as it goes to the mailer.
func notifyMails(t *testing.T) []sample {
	t.Helper()

	var out []sample

	add := func(name string, m Message, err error, button, manage string) {
		t.Helper()

		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		out = append(out, sample{name, account.Message{To: "ops@example.com", Subject: m.Subject, Text: m.Text, HTML: m.HTML}, button, manage})
	}

	for _, c := range []struct {
		kind incident.EventKind
		sev  status.Status
	}{{incident.Opened, status.Major}, {incident.Opened, status.Degraded}, {incident.Updated, status.Partial}, {incident.Resolved, status.Major}} {
		m, err := incidentMessage(event(c.kind, c.sev), incLink, "https://health.example", t0)
		add("alert-"+string(c.kind)+"-"+c.sev.Slug(), m, err, incLink, "https://health.example/app/alerts")
	}

	m, err := driftMessage(DriftEvent{Service: "openai", ServiceName: "OpenAI", Model: "gpt-x", At: t0, Score: 81, Baseline: 92,
		Summary: "Score fell 11 points against its 14-day average."}, "https://health.example/drift", "https://health.example", t0)
	add("alert-drift", m, err, "https://health.example/drift", "https://health.example/app/alerts")

	for _, failing := range []bool{true, false} {
		a := checkAlert(failing)
		a.Class = probe.AuthError
		m, err := privateMessage(a, "https://health.example", t0)

		name := "check-recovered"
		if failing {
			name = "check-failing"
		}

		add(name, m, err, "https://health.example/app/checks", "https://health.example/app/checks")
	}

	opened, _ := incidentMessage(event(incident.Opened, status.Major), incLink, "https://health.example", t0)
	resolved, _ := incidentMessage(event(incident.Resolved, status.Major), incLink, "https://health.example", t0)
	failing, _ := privateMessage(checkAlert(true), "https://health.example", t0)
	items := []store.DigestItem{
		{To: "ops@example.com", Line: digestLine(opened, t0.Add(-20*time.Minute))},
		{To: "ops@example.com", Line: digestLine(failing, t0.Add(-10*time.Minute))},
		{To: "ops@example.com", Line: digestLine(resolved, t0)},
	}
	d := digestMessage(items, "https://health.example", UpgradeLine("https://health.example", "$9"))
	out = append(out, sample{"daily-digest", d, "https://health.example/app", "https://health.example/app/alerts"})

	return out
}

func TestEveryAlertEmailHasBothPartsAButtonAndAManageLink(t *testing.T) {
	for _, s := range notifyMails(t) {
		if s.msg.Text == "" || !strings.HasPrefix(s.msg.HTML, "<!DOCTYPE html>") {
			t.Errorf("%s: a part is missing", s.name)

			continue
		}

		if got := buttonOf(t, s.name, s.msg.HTML); got != s.button {
			t.Errorf("%s: the button goes to %q, want %q", s.name, got, s.button)
		}

		if !strings.Contains(s.msg.Text, s.manage) || !strings.Contains(s.msg.HTML, `href="`+s.manage+`"`) {
			t.Errorf("%s: no link to manage or stop these emails (%s) in both parts", s.name, s.manage)
		}

		for _, slip := range wording.Slips(s.msg.Subject + "\n" + s.msg.Text + "\n" + s.msg.HTML) {
			t.Errorf("%s: %q", s.name, slip)
		}
	}
}

// An alert names the service, links its page, shows the status as a chip
// and says when it started, in UTC.
func TestAnAlertEmailShowsTheIncident(t *testing.T) {
	m, err := incidentMessage(event(incident.Opened, status.Major), incLink, "https://health.example", t0)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"OpenAI has a major outage", `class="c-major-outage"`, ">Major outage<", "4 Oct 2026 11:40 UTC",
		`href="https://health.example/status/openai"`, "gpt-x, gpt-y", "Elevated error rates on chat completions.",
	} {
		if !strings.Contains(m.HTML, want) {
			t.Errorf("the alert's HTML lacks %q", want)
		}
	}

	r, _ := incidentMessage(event(incident.Resolved, status.Major), incLink, "https://health.example", t0)
	if !strings.Contains(r.HTML, `class="c-operational"`) || !strings.Contains(r.HTML, "OpenAI has recovered") {
		t.Error("a resolved alert is not shown as resolved")
	}
}

func TestAServiceNameIsEscapedInTheHTML(t *testing.T) {
	ev := event(incident.Opened, status.Major)
	ev.Incident.ServiceName = `<img src=x onerror=alert(1)>`
	ev.Incident.Summary = `<script>x</script>`

	m, err := incidentMessage(ev, incLink, "https://health.example", t0)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(m.HTML, "<img") || strings.Contains(m.HTML, "<script>x") {
		t.Error("a service's own text reaches the HTML unescaped")
	}
}

func TestTheDailyDigestListsEachAlert(t *testing.T) {
	var d account.Message

	for _, s := range notifyMails(t) {
		if s.name == "daily-digest" {
			d = s.msg
		}
	}

	for _, want := range []string{
		"Your alerts today", "OpenAI: Major outage", `href="` + incLink + `"`, "Resolved: OpenAI", `class="c-operational"`,
		`class="c-major-outage"`, "See the Pro plan", `href="https://health.example/pricing"`, "11:40 UTC",
	} {
		if !strings.Contains(d.HTML, want) {
			t.Errorf("the daily digest's HTML lacks %q", want)
		}
	}
}

func TestTheMailerGetsTheHTMLPart(t *testing.T) {
	r := newRig(t)
	r.team(1, "pro", 7)
	r.channel(t, 1, account.ChannelEmail, "ada@example.com", "")
	r.d.HandleIncident(context.Background(), event(incident.Opened, status.Major))

	if len(r.mail.sent) == 0 {
		t.Fatal("no email went out")
	}

	for _, m := range r.mail.sent {
		if !strings.HasPrefix(m.HTML, "<!DOCTYPE html>") {
			t.Errorf("the email to %s went out without its HTML part", m.To)
		}
	}
}

// TestWritePreviews writes every email of this package as an HTML file, for a
// person to look at. It runs only with MAIL_PREVIEW_DIR set:
//
//	MAIL_PREVIEW_DIR=/tmp/mail go test ./internal/notify/ -run TestWritePreviews
func TestWritePreviews(t *testing.T) {
	dir := os.Getenv("MAIL_PREVIEW_DIR")
	if dir == "" {
		t.Skip("MAIL_PREVIEW_DIR is not set")
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, s := range notifyMails(t) {
		for ext, body := range map[string]string{".html": s.msg.HTML, ".txt": "Subject: " + s.msg.Subject + "\n\n" + s.msg.Text} {
			if err := os.WriteFile(filepath.Join(dir, s.name+ext), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}
