package account

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// weekly posts the switch of the weekly email from a page of the dashboard.
func (r *launchRig) weekly(page, cookie, csrf, to string) string {
	r.t.Helper()

	ex := exchange(cookie, url.Values{"csrf": {csrf}, "weekly": {to}})
	ex.Path = page + "/weekly"

	out, err := r.req(r.h.WeeklySet, ex, "")
	if err != nil {
		r.t.Fatalf("%s %s: %v", page, to, err)
	}

	return location(r.t, out)
}

func (r *launchRig) runWeekly() int {
	r.t.Helper()

	r.h.Digest.sleep = func(time.Duration) {}

	n, err := r.h.Digest.Run(context.Background(), nil)
	if err != nil {
		r.t.Fatal(err)
	}

	return n
}

const offerTitle = "Get the weekly email?"

// weeklyIsOff finds the switch's state, whatever sign is drawn before the word.
var weeklyIsOff = regexp.MustCompile(`id="weekly-state">(?:\s*<[^>]*>)*Off<`)

// A signed-in person gets the weekly email only by turning it on, with no
// second mail to confirm; then every week once. The switch, the home page's
// form and the unsubscribe link change one record, and the last word wins.
func TestI114TheWeeklyEmailIsSentToThoseWhoTurnedItOnAndNobodyElse(t *testing.T) {
	r := newLaunchRig(t, func(d *Deps) { d.Digest = weekFacts })
	r.clk.t = monday.Add(-48 * time.Hour)

	ada, sa := r.signIn("ada@example.com")
	bob, sb := r.signIn("bob@example.com")
	_, _ = r.signIn("cleo@example.com") // never answers

	// Off until turned on, and offered on the overview and the alerts page.
	if got := r.pages(ada, "/app/settings"); !weeklyIsOff.MatchString(got) || strings.Contains(got, offerTitle) {
		t.Error("Settings does not show the switch as off")
	}

	for _, p := range []string{"/app", "/app/alerts"} {
		if got := r.pages(ada, p); strings.Count(got, offerTitle) != 1 || !strings.Contains(got, "No thanks") {
			t.Errorf("%s does not offer the weekly email once, with a way to say no", p)
		}
	}

	if to := r.weekly("/app/alerts", ada, sa.CSRF, "on"); !strings.HasPrefix(to, "/app/alerts?") || !strings.Contains(to, "msg=weekly_on") {
		t.Errorf("turned on from the alerts page, it leads to %s", to)
	}

	if to := r.weekly("/app", bob, sb.CSRF, "off"); !strings.HasPrefix(to, "/app?") {
		t.Errorf("answered on the overview, it leads to %s", to)
	}

	// Answered either way, it is not offered again; a no adds nobody.
	for name, c := range map[string]string{"ada": ada, "bob": bob} {
		if strings.Contains(r.pages(c, "/app", "/app/alerts"), offerTitle) {
			t.Errorf("%s answered and is asked again", name)
		}
	}

	if _, listed := r.repo.news["bob@example.com"]; listed {
		t.Error("a no put the address on the list")
	}

	if r.mail.count() != 0 {
		t.Fatalf("turning it on sent %d mails, want none to confirm", r.mail.count())
	}

	// Monday: once to the one who turned it on, however often the job runs.
	r.clk.t = monday.Add(time.Minute)

	if n := r.runWeekly(); n != 1 || r.mail.last().To != "ada@example.com" {
		t.Fatalf("the slot sent %d", n)
	}

	link := r.mail.last().Text
	link = link[strings.Index(link, "token=")+len("token="):]
	link, _, _ = strings.Cut(link, "\n")

	r.clk.add(time.Minute)

	if n := r.runWeekly(); n != 0 {
		t.Fatalf("the next minute sent %d more", n)
	}

	// Off and on again in the same week is still one mail.
	r.weekly("/app/settings", ada, sa.CSRF, "off")
	r.weekly("/app/settings", ada, sa.CSRF, "on")

	if n := r.runWeekly(); n != 0 {
		t.Fatalf("off and on again sent %d more this week", n)
	}

	// The link in the mail turns the switch off.
	if ok, err := r.h.Newsletter.Unsubscribe(context.Background(), link); err != nil || !ok {
		t.Fatalf("the unsubscribe link of a switched-on address: %v, %v", ok, err)
	}

	if !weeklyIsOff.MatchString(r.pages(ada, "/app/settings")) || strings.Contains(r.pages(ada, "/app"), offerTitle) {
		t.Error("after the unsubscribe link the switch is not off, or it is offered again")
	}

	r.clk.t = monday.AddDate(0, 0, 7).Add(time.Minute)

	if n := r.runWeekly(); n != 0 {
		t.Fatalf("sent %d to people who are off the list", n)
	}
}

func TestTheWeeklySwitchNeedsASessionAndItsToken(t *testing.T) {
	r := newLaunchRig(t, func(d *Deps) { d.Digest = weekFacts })
	cookie, _ := r.signIn("ada@example.com")

	for name, c := range map[string]string{"no session": "", "a wrong token": cookie} {
		ex := exchange(c, url.Values{"csrf": {"nope"}, "weekly": {"on"}})
		ex.Path = "/app/weekly"

		_, _ = r.req(r.h.WeeklySet, ex, "")

		if len(r.repo.news) != 0 {
			t.Fatalf("%s: somebody was subscribed", name)
		}
	}
}

// A week in which nothing went out is not silent: it is logged once, and the
// operators' page says why. A failed send is counted and tried again.
func TestI115AWeekWithNoMailSaysWhy(t *testing.T) {
	r := newLaunchRig(t, func(d *Deps) { d.Digest = weekFacts })
	r.clk.t = monday.Add(time.Minute)

	for range 3 {
		if n := r.runWeekly(); n != 0 {
			t.Fatalf("sent %d to nobody", n)
		}

		r.clk.add(time.Minute)
	}

	if n := strings.Count(r.log.text(), "weekly email 2026-W41: nobody has turned it on"); n != 1 {
		t.Fatalf("logged %d times, want once: %q", n, r.log.text())
	}

	admin, _ := r.signIn("root@example.com")

	// Days later the page still says it of the slot that passed.
	r.clk.t = monday.AddDate(0, 0, 3)

	out, err := adminGet(r, r.h.AdminDigest, admin, nil)
	if err != nil {
		t.Fatal(err)
	}

	if got := html(t, out); !strings.Contains(got, "5 Oct 2026, 09:00:00 UTC. Sent 0: nobody has turned it on.") {
		t.Errorf("the page does not say why the last slot sent nothing")
	}

	// A slot nothing is recorded for.
	r.clk.t = monday.AddDate(0, 0, 10)

	out, _ = adminGet(r, r.h.AdminDigest, admin, nil)
	if got := html(t, out); !strings.Contains(got, "no reason is recorded") {
		t.Error("the page does not say that nothing is recorded for the slot")
	}

	// A failure, on the rig whose mailer can fail.
	d := newDigestRig(mailOn)
	d.subscribers(2)
	d.mail.failing(func(m Message) error {
		if m.To == "s001@example.com" {
			return errors.New("status 500")
		}

		return nil
	})

	j := d.job()
	_, _ = j.Run(context.Background(), nil)
	d.mail.failing(nil)
	d.clk.add(5 * time.Minute) // the wait after a failure

	sent := 0
	for range 3 {
		n, _ := j.Run(context.Background(), nil)
		sent += n
	}

	st, _ := j.Status(context.Background(), "2026-W41")
	if sent != 1 || st.Failed != 1 || st.Sent != 2 || len(d.mail.to()) != 2 {
		t.Errorf("after a failed send: %d sent later, %+v; want it sent once, and one failure counted", sent, st)
	}
}

// The day's email limit leaves a note, which goes when the rest is sent.
func TestI115TheDaysEmailLimitIsNoted(t *testing.T) {
	r := newDigestRig(mailOn)
	r.subscribers(3)

	left := 1
	j := r.job()
	j.Budget = func(context.Context) (func(), bool) { left--; return func() {}, left >= 0 }

	_, _ = j.Run(context.Background(), nil)

	if st, _ := j.Status(context.Background(), "2026-W41"); st.Sent != 1 || !strings.Contains(lastSlot(st, true), "the day's email limit for the weekly email") {
		t.Errorf("at the limit the page says %q", lastSlot(st, true))
	}

	left = 10

	for range 3 {
		r.clk.add(time.Minute)
		_, _ = j.Run(context.Background(), nil)
	}

	if st, _ := j.Status(context.Background(), "2026-W41"); lastSlot(st, true) != "Sent 3." {
		t.Errorf("after the rest went out the page says %q", lastSlot(st, true))
	}
}

// An incident from a provider's page is told in its words, our label is ours,
// and an end of our own reading is called that.
func TestTheWeeklyEmailKeepsOurLabelApart(t *testing.T) {
	line := incidentLine(DigestIncident{Service: "Mistral", Severity: "Partial outage", Started: monday, Lasted: "2 h",
		Shown: "We show it as a partial outage.", Official: true, Title: "API errors", EndRead: true}, monday)

	want := `- Mistral, reported by the provider's status page: "API errors". We show it as a partial outage. ` +
		`Started 5 Oct 09:00 UTC, lasted 2 h. The end is our own reading.`
	if line != want {
		t.Errorf("got  %s\nwant %s", line, want)
	}
}

// An end of our own reading is not said to be one the page left out: the page
// may have given an end that we could not take.
func TestTheWeeklyEmailDoesNotSayThePageGaveNoEnd(t *testing.T) {
	f := DigestFacts{From: monday.AddDate(0, 0, -7), To: monday, Incidents: []DigestIncident{{
		Service: "Acme", Severity: "Major outage", Official: true, Started: monday.Add(-50 * time.Hour), Lasted: "1 h", EndRead: true,
	}}}
	_, text := DigestText(f, "https://health.example")

	for _, part := range []string{text, DigestHTML(f, "https://health.example", "https://health.example/u")} {
		if !strings.Contains(part, "The end is our own reading.") || strings.Contains(part, "gave none") {
			t.Errorf("the end is not said as the site says it:\n%s", part)
		}
	}
}

// An incident of another product, or a long-running regional event, is
// recorded and not counted: a week with none of the others says which kind it
// has none of.
func TestTheWeeklyEmailSaysWhichIncidentsItCounts(t *testing.T) {
	const base = "https://health.example"

	quiet := DigestFacts{From: monday.AddDate(0, 0, -7), To: monday, Services: 1}
	subject, text := DigestText(quiet, base)
	page := DigestHTML(quiet, base, base+"/u")

	if !strings.Contains(subject, "no incidents counted against a service") {
		t.Errorf("subject %q", subject)
	}

	if !strings.Contains(text, "Incidents: none recorded in these days that counts against a service.") ||
		!strings.Contains(page, "None recorded in these days that counts against a service.") {
		t.Errorf("the quiet week says more than it counted:\n%s\n%s", text, page)
	}

	empty := DigestFacts{From: monday.AddDate(0, 0, -7), To: monday}
	_, text = DigestText(empty, base)

	for _, part := range []string{text, DigestHTML(empty, base, base+"/u")} {
		if !strings.Contains(part, "we recorded no incident that counts against a service in these days") {
			t.Errorf("the empty week says more than it counted:\n%s", part)
		}
	}
}

// Both parts say that the speed ranking is that of the moment of writing, not
// of the week.
func TestBothPartsSayWhenTheRankingWasRead(t *testing.T) {
	f := DigestFacts{From: monday.AddDate(0, 0, -7), To: monday, Fastest: []DigestFast{{Service: "Groq", Model: "Llama", Text: "180 ms"}}}
	_, text := DigestText(f, "https://health.example")

	for _, part := range []string{text, DigestHTML(f, "https://health.example", "https://health.example/u")} {
		if !strings.Contains(part, "Fastest APIs when this was written (p95 time to first token)") {
			t.Errorf("the ranking is not dated:\n%s", part)
		}
	}
}

// The uptime is of whole UTC days, which the header's window is not, and the
// drift is that of the moment of writing.
func TestTheWeeklyEmailDatesItsUptimeAndDrift(t *testing.T) {
	f := DigestFacts{From: monday.AddDate(0, 0, -7), To: monday, Services: 1, Drift: []DigestDrift{{Service: "OpenAI", Model: "GPT", Score: 80, Delta: -5}}}
	_, text := DigestText(f, "https://health.example")

	for _, part := range []string{text, DigestHTML(f, "https://health.example", "https://health.example/u")} {
		for _, want := range []string{"on the whole UTC days 28 Sep to 4 Oct", "Quality drift when this was written"} {
			if !strings.Contains(part, want) {
				t.Errorf("lacks %q:\n%s", want, part)
			}
		}
	}
}

// Tries that failed are a reason: the page does not say beside them that none
// is recorded, nor, after the day is over, that they are still tried.
func TestTheAdminPageNamesFailedSends(t *testing.T) {
	for _, due := range []bool{true, false} {
		got := lastSlot(store.DigestProgress{Failed: 2}, due)
		if !strings.Contains(got, "2 tries to send failed") || strings.Contains(got, "no reason") {
			t.Errorf("due %v: %q", due, got)
		}
	}
}
