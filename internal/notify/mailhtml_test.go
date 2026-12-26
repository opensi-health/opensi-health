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
	"github.com/opensi-health/opensi-health/internal/myservices"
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

func TestNoAlertEmailRepeatsItself(t *testing.T) {
	mails := notifyMails(t)

	for _, ev := range []myservices.Event{myservices.Failing, myservices.Recovered, myservices.GaveUp} {
		m, err := serviceMessage(serviceAlert(ev, 5, t0), serviceExtra{times: 1}, "https://health.example", t0.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}

		mails = append(mails, sample{name: "own-" + serviceEvents[ev], msg: account.Message{Subject: m.Subject, HTML: m.HTML}})
	}

	many := servicesMessage([]myservices.Alert{serviceAlert(myservices.Failing, 5, t0), serviceAlert(myservices.Failing, 6, t0)}, "", "https://health.example", t0)
	mails = append(mails, sample{name: "own-many", msg: account.Message{Subject: many.Subject, HTML: many.HTML}})

	for _, s := range mails {
		for _, fault := range wording.Repeats(s.msg.Subject, s.msg.HTML) {
			t.Errorf("%s: %s", s.name, fault)
		}
	}
}

// A line that waited in the database since the version before is still read:
// whom it is about, and what happened.
func TestTheDailyEmailReadsOldAndNewLines(t *testing.T) {
	for line, want := range map[string][2]string{
		"4 Oct 03:00 UTC  OpenAI: now Partial outage\n  https://x":               {"OpenAI", "Now a partial outage"},
		"4 Oct 03:00 UTC  OpenAI: Major outage\n  https://x":                     {"OpenAI", "Major outage"},
		"4 Oct 03:00 UTC  Resolved: OpenAI\n  https://x":                         {"OpenAI", "Resolved"},
		"4 Oct 03:00 UTC  \"Shop\" is not answering\n  https://x":                {"Shop", "Not answering"},
		"4 Oct 03:00 UTC  Recovered: your check \"prod\"\n  https://x":           {"prod", "Recovered"},
		"4 Oct 03:00 UTC  We paused the checks of \"Shop\"\n  https://x":         {"Shop", "Paused"},
		"4 October, 03:00 UTC  OpenAI: now a partial outage\n  https://x":        {"OpenAI", "Now a partial outage"},
		"4 October, 03:00 UTC  OpenAI: Degraded, already in progress":            {"OpenAI", "Degraded, already in progress"},
		"4 October, 03:00 UTC  Resolved: OpenAI, after 20 minutes":               {"OpenAI", "Resolved after 20 minutes"},
		"4 October, 03:00 UTC  Shop is failing our checks\n  https://x":          {"Shop", "Failing"},
		"4 October, 03:00 UTC  Recovered: your check “prod”, after 2 minutes":    {"prod", "Recovered after 2 minutes"},
		"4 October, 03:00 UTC  Your check “prod” is failing":                     {"prod", "Failing"},
		"4 October, 03:00 UTC  OpenAI: one incident resolved, a problem remains": {"OpenAI", "One incident resolved, a problem remains"},
		"4 October, 03:00 UTC  Something else":                                   {"Something else", ""},
	} {
		it := digestItem(line)
		if it.Title != want[0] || it.Chip.Label != want[1] || it.When == "" {
			t.Errorf("%q reads as %+v", line, it)
		}
	}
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

// An alert says what happened, in the colour of the status, and when it
// started, in UTC.
func TestAnAlertEmailShowsTheIncident(t *testing.T) {
	m, err := incidentMessage(event(incident.Opened, status.Major), incLink, "https://health.example", t0)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"OpenAI has a major outage", `class="c-major-outage"`, ">New problem<", "4 October, 11:40 UTC",
		`href="` + incLink + `"`, "gpt-x, gpt-y", "Elevated error rates on chat completions.",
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
		">3 new alerts<", ">OpenAI</span>", ">Major outage<", `href="` + incLink + `"`, ">Resolved after 20 minutes<", `class="c-operational"`,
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
