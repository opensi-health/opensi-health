package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/myservices"
	"github.com/opensi-health/opensi-health/internal/status"
	"github.com/opensi-health/opensi-health/internal/store"
)

func pingAlert(event myservices.Event, why string) myservices.Alert {
	a := serviceAlert(event, 5, t0)
	a.Name, a.Ping, a.Count, a.Reason = "Nightly job", true, 1, why
	a.Why = myservices.Why(why, 0)

	return a
}

// We make no checks of a service that reports to us by ping, and no alert
// about one says that we do.
func TestAlertsAboutAServiceThatPingsSpeakOfNoChecks(t *testing.T) {
	missed, said := string(myservices.NoPing), string(myservices.SaidFailed)

	for _, c := range []struct {
		a       myservices.Alert
		subject string
		text    string
	}{
		{pingAlert(myservices.Failing, missed), "No ping from Nightly job when one was due", "No ping came when one was due."},
		{pingAlert(myservices.Failing, said), "Nightly job: its last ping said that something failed", "Its last ping said that something failed."},
		{pingAlert(myservices.Recovered, ""), "Recovered: Nightly job, after 42 minutes", "A ping says it is well again"},
		{pingAlert(myservices.GaveUp, missed), "We stopped watching Nightly job", "No ping has said it is well since"},
	} {
		m, err := serviceMessage(c.a, serviceExtra{}, "https://health.example", t0)
		if err != nil {
			t.Fatal(err)
		}

		if m.Subject != c.subject || !strings.Contains(m.Text, c.text) {
			t.Errorf("subject %q, text:\n%s", m.Subject, m.Text)
		}

		for _, part := range []string{m.Subject, m.Text, m.HTML, m.Slack, m.Discord, m.Chat} {
			for _, no := range []string{"checks", "checking", "check failed", "from one server"} {
				if strings.Contains(part, no) {
					t.Errorf("%q says %q:\n%s", m.Subject, no, part)
				}
			}
		}

		if x := digestItem(digestLine(m, t0)); x.Title != "Nightly job" || x.Chip.Label == "" {
			t.Errorf("the daily email reads %q as %+v", m.Subject, x)
		}

		many := servicesMessage([]myservices.Alert{c.a, c.a}, "", "https://health.example", t0)
		for _, no := range []string{"our checks", "from one server", "longer checked", "Passes again"} {
			if strings.Contains(many.Subject+many.Text+many.HTML, no) {
				t.Errorf("several together say %q: %s\n%s", no, many.Subject, many.Text)
			}
		}
	}

	// Beside one that we check, what is true of that one is still said.
	both := servicesMessage([]myservices.Alert{pingAlert(myservices.Failing, missed), serviceAlert(myservices.Failing, 6, t0)},
		"", "https://health.example", t0)
	if both.Subject != "2 of your services are failing" || !strings.Contains(both.Text, oneServer) {
		t.Errorf("together: %q\n%s", both.Subject, both.Text)
	}
}

func TestOneCheckIsNotChecks(t *testing.T) {
	a := serviceAlert(myservices.Failing, 5, t0)
	a.Count = 1

	m, err := serviceMessage(a, serviceExtra{}, "https://health.example", t0)
	if err != nil || !strings.Contains(m.Text, "1 check failed, on ") || strings.Contains(m.Text, "checks in a row") {
		t.Errorf("%v:\n%s", err, m.Text)
	}
}

// After failing again and again, the subject does not give the whole time as
// one failure.
func TestTheSubjectAfterFlappingSaysHowOften(t *testing.T) {
	a := serviceAlert(myservices.Recovered, 5, t0)
	a.At = t0.Add(30 * time.Hour)

	m, err := serviceMessage(a, serviceExtra{times: 4}, "https://health.example", t0)
	if err != nil || m.Subject != "Recovered: Checkout <API>, after failing 4 times in 30 hours" {
		t.Errorf("%v: %q", err, m.Subject)
	}
}

func TestTheDailyEmailKeepsNamesAndAlreadyInProgress(t *testing.T) {
	for line, want := range map[string][2]string{
		"4 October, 03:00 UTC  “Shop” is failing our checks":                  {"“Shop”", "Failing"},
		"4 October, 03:00 UTC  The \"beta\" is failing our checks":            {"The \"beta\"", "Failing"},
		"4 October, 03:00 UTC  Recovered: \"Shop\", after 2 minutes":          {"\"Shop\"", "Recovered after 2 minutes"},
		"4 October, 03:00 UTC  Your check “the “new” one” is failing":         {"the “new” one", "Failing"},
		"4 October, 03:00 UTC  OpenAI: Partial outage, already in progress":   {"OpenAI", "Partial outage, already in progress"},
		"4 October, 03:00 UTC  Recovered: your check “Shop”, after 2 minutes": {"Shop", "Recovered after 2 minutes"},
	} {
		if it := digestItem(line); it.Title != want[0] || it.Chip.Label != want[1] {
			t.Errorf("%q reads as %+v", line, it)
		}
	}

	m := digestMessage([]store.DigestItem{{To: "ada@example.com", Line: "4 October, 03:00 UTC  OpenAI: " +
		status.Major.Label() + ", already in progress"}}, "https://health.example", "")
	if !strings.Contains(strings.ToLower(m.HTML), "already in progress") {
		t.Error("the HTML part dropped that it was already in progress")
	}
}

// With no known start, the line an inbox shows is not the heading again.
func TestTheInboxLineOfAnEndWithNoStartIsNotItsHeading(t *testing.T) {
	e := alertEmail("resolved", view{GoneHead: "OpenAI has recovered", Gone: "OpenAI has recovered.", Worst: status.Major.Label(),
		Started: "before we started watching"})
	if e.Preheader != "Worst status: "+status.Major.Label()+"." {
		t.Errorf("inbox line %q under %q", e.Preheader, e.Heading)
	}
}
