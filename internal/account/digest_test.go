package account

import (
	"context"
	"errors"
	"fmt"
	stdhtml "html"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// monday is a slot of the default schedule: Monday 5 October 2026, 09:00 UTC,
// in ISO week 41.
var monday = time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)

// weekFacts is a week with something of everything.
func weekFacts(from, to time.Time, _ bool) DigestFacts {
	return DigestFacts{
		From: from, To: to, Services: 4,
		Incidents: []DigestIncident{
			{Service: "OpenAI", Severity: "Major outage", Started: to.Add(-5 * 24 * time.Hour), Lasted: "42 min", LeadMinutes: 6},
			{Service: "Groq", Severity: "Degraded", Started: to.Add(-30 * time.Hour), Open: true},
			{Service: "Mistral", Severity: "Partial outage", Started: to.Add(-3 * 24 * time.Hour), Lasted: "2 h", Official: true, Shown: "We show it as a partial outage."},
		},
		Lowest:  &DigestUptime{Service: "Groq", Uptime: 0.9721, Text: "97.21%"},
		Highest: &DigestUptime{Service: "Anthropic", Uptime: 1, Text: "100.00%"},
		Fastest: []DigestFast{
			{Service: "Groq", Model: "Llama 3.3 70B", P95: 180 * time.Millisecond, Text: "180 ms"},
			{Service: "Cerebras", Model: "Llama 3.1 8B", P95: 210 * time.Millisecond, Text: "210 ms"},
		},
		Drift: []DigestDrift{{Service: "OpenAI", Model: "GPT-4o", Score: 81, Delta: -6}},
	}
}

func TestScheduleParseSlotAndWeek(t *testing.T) {
	for in, want := range map[string]Schedule{
		"Mon 09:00": {time.Monday, 9, 0}, "mon 9:00": {time.Monday, 9, 0}, "Friday 16:30": {time.Friday, 16, 30},
		" sun  00:05 ": {time.Sunday, 0, 5}, "WED 23:59": {time.Wednesday, 23, 59},
	} {
		if got, ok := ParseSchedule(in); !ok || got != want {
			t.Errorf("ParseSchedule(%q) = %+v, %v; want %+v", in, got, ok, want)
		}
	}

	for _, in := range []string{"", "Monday", "09:00", "Mon 25:00", "Mon 09:60", "Mon 9", "Someday 09:00", "0 9 * * 1", "Mon 09:00 UTC"} {
		if _, ok := ParseSchedule(in); ok {
			t.Errorf("ParseSchedule(%q) was accepted", in)
		}
	}

	// A typo falls back to the default and says so.
	log := &logLines{}
	if got := weeklyAt("Mon 9am", log); got != DefaultSchedule || !strings.Contains(log.text(), "WEEKLY_EMAIL_AT") {
		t.Errorf("weeklyAt of a typo = %+v, log %q", got, log.text())
	}

	if got := weeklyAt("", log); got != DefaultSchedule {
		t.Errorf("weeklyAt of nothing = %+v", got)
	}

	if DefaultSchedule.String() != "Mon 09:00" || (Schedule{time.Friday, 16, 5}).String() != "Fri 16:05" {
		t.Errorf("String = %q, %q", DefaultSchedule, Schedule{time.Friday, 16, 5})
	}

	// The slot is the latest scheduled instant at or before now.
	for now, want := range map[time.Time]time.Time{
		monday:                         monday,
		monday.Add(-time.Second):       monday.AddDate(0, 0, -7),
		monday.Add(30 * time.Second):   monday,
		monday.Add(6*24*time.Hour + 1): monday,
		monday.AddDate(0, 0, 7):        monday.AddDate(0, 0, 7),
		monday.In(time.FixedZone("IST", 19800)).Add(time.Hour): monday,
	} {
		if got := DefaultSchedule.Slot(now); !got.Equal(want) || got.Location() != time.UTC {
			t.Errorf("Slot(%s) = %s, want %s", now.Format(time.RFC3339), got.Format(time.RFC3339), want.Format(time.RFC3339))
		}
	}

	if got := Week(monday); got != "2026-W41" {
		t.Errorf("Week = %q", got)
	}

	// The ISO year, not the calendar year, at the turn of the year.
	if got := Week(time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)); got != "2026-W53" {
		t.Errorf("Week of 1 January 2027 = %q", got)
	}
}

// The text states what the facts hold and nothing else. The numbers asserted
// here are the fixture's, found in the text; the sentences around them are
// not what is tested.
func TestDigestTextStatesTheFacts(t *testing.T) {
	f := weekFacts(monday.AddDate(0, 0, -7), monday, false)

	subject, body := DigestText(f, "https://health.example")

	if !strings.Contains(subject, fmt.Sprintf("%d incidents", len(f.Incidents))) || !strings.Contains(subject, f.Incidents[0].Service) {
		t.Errorf("subject %q does not carry the incident count %d and who it was", subject, len(f.Incidents))
	}

	for _, inc := range f.Incidents {
		line := ""

		for _, l := range strings.Split(body, "\n") {
			if strings.Contains(l, inc.Service) && strings.Contains(strings.ToLower(l), strings.ToLower(inc.Severity)) {
				line = l
			}
		}

		if line == "" {
			t.Fatalf("no line for the %s incident in:\n%s", inc.Service, body)
		}

		if !strings.Contains(line, inc.Started.Format("2 Jan, 15:04 UTC")) {
			t.Errorf("%s: the line does not carry its start in UTC: %q", inc.Service, line)
		}

		if inc.Open != strings.Contains(line, "still open") || (inc.Lasted != "" && !strings.Contains(line, "lasted "+inc.Lasted)) {
			t.Errorf("%s: duration wrong in %q", inc.Service, line)
		}

		// A lead is claimed only where there was one, and never for an
		// incident we know from the provider's page alone.
		if lead := strings.Contains(line, "before the provider"); lead != (inc.LeadMinutes > 0) {
			t.Errorf("%s: lead claimed=%v with %d minutes: %q", inc.Service, lead, inc.LeadMinutes, line)
		}

		if inc.LeadMinutes > 0 && !strings.Contains(line, fmt.Sprintf("%d min before", inc.LeadMinutes)) {
			t.Errorf("%s: lead minutes missing: %q", inc.Service, line)
		}

		if inc.Official != strings.Contains(line, "status page reported it") {
			t.Errorf("%s: official=%v: %q", inc.Service, inc.Official, line)
		}
	}

	for _, want := range []string{
		fmt.Sprintf("Started this week: %d", len(f.Incidents)),
		fmt.Sprintf("%d services measured", f.Services),
		"Lowest: " + f.Lowest.Service + ", " + f.Lowest.Text,
		"Highest: " + f.Highest.Service + ", " + f.Highest.Text,
		"1. " + f.Fastest[0].Service + ", " + f.Fastest[0].Model + ": " + f.Fastest[0].Text,
		"2. " + f.Fastest[1].Service + ", " + f.Fastest[1].Model + ": " + f.Fastest[1].Text,
		"GPT-4o (OpenAI): score 81, 6 points below",
		"28 September to 5 October",
		"https://health.example/",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the text lacks %q:\n%s", want, body)
		}
	}

	// The product's words: never "AI" or "SI" of our own, never "calm".
	for _, word := range strings.FieldsFunc(subject+" "+body, func(r rune) bool { return !(r >= 'A' && r <= 'Z') && !(r >= 'a' && r <= 'z') }) {
		if word == "AI" || word == "SI" || strings.EqualFold(word, "calm") {
			t.Errorf("the text uses %q", word)
		}
	}

	// A week with nothing: it says so, in one line, and claims nothing.
	subject, body = DigestText(DigestFacts{From: monday.AddDate(0, 0, -7), To: monday}, "https://health.example")

	if !strings.Contains(subject, "Nothing to report") || !strings.Contains(body, "Nothing to report this week") {
		t.Errorf("empty week: %q\n%s", subject, body)
	}

	for _, claim := range []string{"Incidents:", "Lowest", "Fastest", "drift", "uptime"} {
		if strings.Contains(body, claim) {
			t.Errorf("the empty week claims %q:\n%s", claim, body)
		}
	}

	// Measurements but no incident, and a single service: no "lowest", no
	// "highest", and the incident line says none.
	one := DigestFacts{From: monday.AddDate(0, 0, -7), To: monday, Services: 1}
	one.Fastest = f.Fastest[:1]

	_, body = DigestText(one, "https://health.example")
	if !strings.Contains(body, "Incidents: none") || strings.Contains(body, "Lowest") || strings.Contains(body, "Nothing to report") {
		t.Errorf("quiet week:\n%s", body)
	}

	// A drift that went up is "above".
	up := one
	up.Drift = []DigestDrift{{Service: "OpenAI", Model: "GPT-4o", Score: 90.5, Delta: 4.25}}

	if _, body = DigestText(up, "https://health.example"); !strings.Contains(body, "score 90.5, 4.25 points above") {
		t.Errorf("drift up:\n%s", body)
	}
}

// digestRig is the weekly job over the fake repository.
type digestRig struct {
	repo  *fakeRepo
	mail  *flakyMailer
	log   *logLines
	clk   *clock
	deps  Deps
	built int // how many times the text's facts were asked for
	mu    sync.Mutex
}

func newDigestRig(d Deps) *digestRig {
	r := &digestRig{repo: newFakeRepo(), mail: &flakyMailer{}, log: &logLines{}, clk: newClock(), deps: d}
	r.clk.t = monday.Add(30 * time.Second)

	return r
}

func (r *digestRig) job() *Digest {
	news := NewNewsletter(r.repo, r.mail, "https://health.example", r.deps.SessionSecret, r.clk.now)

	facts := func(from, to time.Time, preview bool) DigestFacts {
		r.mu.Lock()
		r.built++
		r.mu.Unlock()

		return weekFacts(from, to, preview)
	}

	d := NewDigest(r.repo, r.mail, news, r.deps.Capabilities(), "https://health.example", DefaultSchedule, facts, r.clk.now, r.log)
	d.sleep = func(time.Duration) {}

	return d
}

func (r *digestRig) subscribers(n int) []string {
	out := make([]string, 0, n)

	for i := 0; i < n; i++ {
		e := fmt.Sprintf("s%03d@example.com", i)
		r.repo.subscribe(e)
		out = append(out, e)
	}

	return out
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)

	return out
}

// Only a confirmed subscriber who has not unsubscribed gets the email, each
// with their own unsubscribe link, and the link is the one that works.
func TestDigestGoesToConfirmedSubscribersWithTheirOwnUnsubscribeLink(t *testing.T) {
	r := newDigestRig(mailOn)
	r.repo.subscribe("ada@example.com")
	r.repo.subscribe("bob@example.com")
	r.repo.news["pending@example.com"] = &fakeNews{hash: "h1"}
	r.repo.news["left@example.com"] = &fakeNews{hash: "h2", confirmed: true, unsubscribed: true}

	sent, err := r.job().Run(context.Background(), nil)
	if err != nil || sent != 2 {
		t.Fatalf("sent %d, %v; want 2", sent, err)
	}

	if got := sorted(r.mail.to()); !slices.Equal(got, []string{"ada@example.com", "bob@example.com"}) {
		t.Fatalf("mails went to %v", got)
	}

	news := NewNewsletter(r.repo, r.mail, "https://health.example", "s3cret", r.clk.now)
	subject, body := DigestText(weekFacts(monday.AddDate(0, 0, -7), monday, false), "https://health.example")

	links := map[string]bool{}

	for _, m := range r.mail.all() {
		want, ok := news.UnsubscribeURL(m.To)
		if !ok {
			t.Fatal("setup: no unsubscribe link can be built")
		}

		if m.Subject != subject || !strings.HasPrefix(m.Text, body) {
			t.Errorf("%s got another text than the week's", m.To)
		}

		if m.Unsubscribe != want {
			t.Errorf("%s: the unsubscribe header's address is %q, want %q", m.To, m.Unsubscribe, want)
		}

		if strings.Count(m.Text, "/newsletter/unsubscribe?token=") != 1 || !strings.Contains(m.Text, "Unsubscribe: "+want+"\n") {
			t.Errorf("%s: the mail does not carry its own unsubscribe link %s:\n%s", m.To, want, m.Text[len(body):])
		}

		if !strings.Contains(m.HTML, `href="`+stdhtml.EscapeString(want)+`"`) || !strings.Contains(m.HTML, ">Unsubscribe</a>") {
			t.Errorf("%s: the HTML part does not carry its own unsubscribe link %s", m.To, want)
		}

		links[want] = true
	}

	if len(links) != 2 {
		t.Fatal("two subscribers share an unsubscribe link")
	}

	// The link in ada's mail unsubscribes ada, and only ada. (The fake finds
	// a subscriber by the hash of the token, as the table does.)
	for _, e := range []string{"ada@example.com", "bob@example.com"} {
		r.repo.news[e].hash = HashToken(hmacHex("s3cret", "newsletter|"+e))
	}

	adaLink, _ := news.UnsubscribeURL("ada@example.com")
	if ok, _ := news.Unsubscribe(context.Background(), strings.SplitN(adaLink, "token=", 2)[1]); !ok {
		t.Fatal("the unsubscribe link of the mail is not recognised")
	}

	if !r.repo.news["ada@example.com"].unsubscribed || r.repo.news["bob@example.com"].unsubscribed {
		t.Fatal("ada's link did not unsubscribe ada alone")
	}

	// The text was built once for the run, not once per subscriber, and the
	// recipients were read in batches, not one by one.
	if r.built != 1 {
		t.Errorf("the facts were built %d times for one run", r.built)
	}

	if r.repo.launch.reads > 2 {
		t.Errorf("%d recipient reads for 2 subscribers", r.repo.launch.reads)
	}
}

// Exactly once per subscriber and week: across two runs, a restart, two runs
// at once, and a send that failed and was retried. The next week is a new
// mail.
func TestDigestIsSentOncePerSubscriberAndWeek(t *testing.T) {
	r := newDigestRig(mailOn)
	want := r.subscribers(40)

	// One address fails at first.
	var failed int

	r.mail.failing(func(m Message) error {
		if m.To == "s007@example.com" {
			failed++

			return errors.New("status 500")
		}

		return nil
	})

	first := r.job()

	// The failure ends the first run; after the wait the others go.
	sent, err := first.Run(context.Background(), nil)
	if err != nil || sent != 7 {
		t.Fatalf("first run: sent %d, %v; want 7", sent, err)
	}

	r.clk.add(5 * time.Minute)

	n, err := first.Run(context.Background(), nil)
	if sent += n; err != nil || sent != 39 {
		t.Fatalf("first run: sent %d, %v; want 39", sent, err)
	}

	if claimed, done := r.repo.digestSends("2026-W41"); claimed != 39 || done != 39 {
		t.Fatalf("after a failed send: %d claims, %d sent; the failed one must hold no claim", claimed, done)
	}

	if log := r.log.text(); !strings.Contains(log, "s***@example.com") || strings.Contains(log, "s007@example.com") {
		t.Errorf("log = %q", log)
	}

	// The same process again, a minute later; then a new process; then four
	// at once. The transport has recovered.
	r.mail.failing(nil)
	r.clk.add(time.Minute)

	total := sent

	for i := 0; i < 2; i++ {
		n, _ := first.Run(context.Background(), nil)
		total += n
	}

	n, _ = r.job().Run(context.Background(), nil)
	total += n

	var wg sync.WaitGroup

	for i := 0; i < 4; i++ {
		j := r.job()

		wg.Add(1)

		go func() {
			defer wg.Done()

			if _, err := j.Run(context.Background(), nil); err != nil {
				t.Error(err)
			}
		}()
	}

	wg.Wait()

	if total != 40 || failed != 1 {
		t.Fatalf("%d sends reported, %d failures; want 40 and 1", total, failed)
	}

	if got := sorted(r.mail.to()); !slices.Equal(got, want) {
		t.Fatalf("%d mails for 40 subscribers: %v", len(got), got)
	}

	// Later the same week, outside the sending window: nothing, and a new
	// subscriber waits for next Monday.
	r.repo.subscribe("late@example.com")
	r.clk.add(25 * time.Hour)

	if n, _ := r.job().Run(context.Background(), nil); n != 0 || len(r.mail.to()) != 40 {
		t.Fatalf("outside the window: sent %d", n)
	}

	// Next Monday: everyone again, once, as week 42.
	r.clk.t = monday.AddDate(0, 0, 7).Add(time.Minute)

	if n, _ := r.job().Run(context.Background(), nil); n != 41 {
		t.Fatalf("next week: sent %d, want 41", n)
	}

	if claimed, done := r.repo.digestSends("2026-W42"); claimed != 41 || done != 41 {
		t.Fatalf("week 42: %d claims, %d sent", claimed, done)
	}

	if n, _ := r.job().Run(context.Background(), nil); n != 0 {
		t.Fatalf("next week, second run: sent %d", n)
	}
}

// A claim whose process died is not sent again that week.
func TestDigestRestartMidSendSendsNoDuplicate(t *testing.T) {
	r := newDigestRig(mailOn)
	want := r.subscribers(20)

	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})

	r.mail.mu.Lock()
	r.mail.before = func(m Message) {
		if m.To == "s004@example.com" {
			close(stop)
			cancel()
		}
	}
	r.mail.mu.Unlock()

	if n, _ := r.job().Run(ctx, stop); n != 5 {
		t.Fatalf("the interrupted run sent %d, want 5", n)
	}

	r.mail.mu.Lock()
	r.mail.before = nil
	r.mail.mu.Unlock()

	if n, err := r.job().Run(context.Background(), nil); err != nil || n != 15 {
		t.Fatalf("after the restart: sent %d, %v; want 15", n, err)
	}

	if got := sorted(r.mail.to()); !slices.Equal(got, want) {
		t.Fatalf("%d mails for 20 subscribers", len(got))
	}

	// Claimed by a process that died before sending: skipped this week.
	r2 := newDigestRig(mailOn)
	r2.subscribers(2)

	if won, _ := r2.repo.ClaimDigest(context.Background(), 1, "2026-W41", r2.clk.now()); !won {
		t.Fatal("setup: claim not taken")
	}

	if n, _ := r2.job().Run(context.Background(), nil); n != 1 || !slices.Equal(r2.mail.to(), []string{"s001@example.com"}) {
		t.Fatalf("with a dead claim: sent %d to %v", n, r2.mail.to())
	}
}

// A run sends at most digestCap mails, with a pause after each; the next run
// takes the rest. A run that is told to stop sends nothing more.
func TestDigestCapResumeAndStop(t *testing.T) {
	r := newDigestRig(mailOn)
	want := r.subscribers(digestCap + 60)

	var pauses int

	j := r.job()
	j.sleep = func(d time.Duration) {
		if d != mailGap {
			t.Errorf("pause of %s, want %s", d, mailGap)
		}

		pauses++
	}

	if n, _ := j.Run(context.Background(), nil); n != digestCap || pauses != digestCap {
		t.Fatalf("first run sent %d with %d pauses, want %d", n, pauses, digestCap)
	}

	// The recipients are read in batches: a database read per batch, never
	// one per subscriber.
	if reads := r.repo.launch.reads; reads > digestCap/digestBatch+1 {
		t.Fatalf("%d recipient reads for %d mails", reads, digestCap)
	}

	stop := make(chan struct{})
	close(stop)

	if n, _ := j.Run(context.Background(), stop); n != 0 {
		t.Fatalf("a stopped run sent %d", n)
	}

	if claimed, done := r.repo.digestSends("2026-W41"); claimed != done {
		t.Fatalf("a stopped run left %d claims without a send", claimed-done)
	}

	r.clk.add(time.Minute)

	if n, _ := j.Run(context.Background(), nil); n != 60 {
		t.Fatalf("second run sent %d, want 60", n)
	}

	if got := sorted(r.mail.to()); !slices.Equal(got, want) {
		t.Fatalf("%d mails for %d subscribers", len(got), len(want))
	}
}

// The weekly email shares the site's daily email cap: past it the run stops,
// gives its claim back, and a later run sends the rest.
func TestDigestStopsAtTheDailyEmailCap(t *testing.T) {
	r := newDigestRig(mailOn)
	want := r.subscribers(5)

	left := 3
	j := r.job()
	j.Budget = func(context.Context) (func(), bool) {
		if left == 0 {
			return nil, false
		}

		left--

		return func() {}, true
	}

	if n, _ := j.Run(context.Background(), nil); n != 3 {
		t.Fatalf("run sent %d, want the 3 the cap allows", n)
	}

	if claimed, done := r.repo.digestSends("2026-W41"); claimed != done {
		t.Fatalf("the capped run left %d claims without a send", claimed-done)
	}

	left = 90
	r.clk.add(time.Minute)

	if n, _ := j.Run(context.Background(), nil); n != 2 {
		t.Fatalf("the next run sent %d, want 2", n)
	}

	if got := sorted(r.mail.to()); !slices.Equal(got, want) {
		t.Fatalf("%d mails for %d subscribers", len(got), len(want))
	}
}

// When no mail can leave, or no unsubscribe link can be built, the job sends
// nothing and claims nothing; for the missing secret it says why.
func TestDigestDoesNothingWithoutMailOrUnsubscribeLink(t *testing.T) {
	for name, c := range map[string]struct {
		d   Deps
		why string
	}{
		"nothing configured":         {Deps{}, ""},
		"no mail, a session secret":  {Deps{SessionSecret: "s3cret"}, ""},
		"dev mode":                   {Deps{Dev: true, SessionSecret: "s3cret"}, ""},
		"dev mode with Resend":       {Deps{Dev: true, ResendAPIKey: "re_1", SessionSecret: "s3cret"}, ""},
		"mail but no session secret": {Deps{ResendAPIKey: "re_1"}, "SESSION_SECRET"},
	} {
		r := newDigestRig(c.d)
		r.subscribers(5)

		n, err := r.job().Run(context.Background(), nil)
		claimed, _ := r.repo.digestSends("2026-W41")

		if err != nil || n != 0 || len(r.mail.all()) != 0 || claimed != 0 || r.repo.launch.reads != 0 {
			t.Errorf("%s: sent %d (%v), %d mails, %d claims, %d reads", name, n, err, len(r.mail.all()), claimed, r.repo.launch.reads)
		}

		if c.why != "" && !strings.Contains(r.log.text(), c.why) {
			t.Errorf("%s: the log does not say why: %q", name, r.log.text())
		}

		if c.why == "" && r.log.text() != "" {
			t.Errorf("%s: logged %q", name, r.log.text())
		}
	}

	// Generated data is never mailed, even if the builder lets it through.
	r := newDigestRig(mailOn)
	r.subscribers(3)

	news := NewNewsletter(r.repo, r.mail, "https://health.example", "s3cret", r.clk.now)
	sample := func(from, to time.Time, _ bool) DigestFacts { return DigestFacts{From: from, To: to, Sample: true} }

	j := NewDigest(r.repo, r.mail, news, mailOn.Capabilities(), "https://health.example", DefaultSchedule, sample, r.clk.now, r.log)
	if n, _ := j.Run(context.Background(), nil); n != 0 || len(r.mail.all()) != 0 {
		t.Fatalf("sample data was mailed to %d subscribers", len(r.mail.all()))
	}

	// No source of facts wired: nothing to send.
	j = NewDigest(r.repo, r.mail, news, mailOn.Capabilities(), "https://health.example", DefaultSchedule, nil, r.clk.now, r.log)
	if n, _ := j.Run(context.Background(), nil); n != 0 {
		t.Fatalf("sent %d with no facts", n)
	}
}

// /admin/digest: who may read it, the text as it would be sent, how many it
// would go to and when it last went.
func TestAdminDigest(t *testing.T) {
	r := newLaunchRig(t, func(d *Deps) { d.Digest = weekFacts })
	r.clk.t = monday.Add(2 * time.Hour)

	for _, e := range []string{"a@example.com", "b@example.com", "c@example.com"} {
		r.repo.subscribe(e)
	}

	if out, err := adminGet(r, r.h.AdminDigest, "", nil); err != nil || location(t, out) != "/signin" {
		t.Fatalf("signed out: %v, %v", bodyOf(out), err)
	}

	member, _ := r.signIn("ada@example.com")
	if out, err := adminGet(r, r.h.AdminDigest, member, nil); statusOf(err) != http.StatusNotFound || strings.Contains(bodyOf(out), "Started this week: 3") {
		t.Fatalf("a member: %v; want the 404 page", err)
	}

	admin, _ := r.signIn("root@example.com")

	out, err := adminGet(r, r.h.AdminDigest, admin, nil)
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	subject, body := DigestText(weekFacts(monday.AddDate(0, 0, -7), monday, true), "https://health.example")

	for _, want := range []string{
		subject, "Started this week: 3", "Lowest: Groq, 97.21%", "Mon 09:00", "2026-W41",
		`<dd id="digest-recipients">3</dd>`, `<dd id="digest-sent">0 of 3</dd>`, `<dd id="digest-last">never</dd>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	if !strings.Contains(page, strings.SplitN(body, "\n", 2)[0]) {
		t.Error("the page does not show the text of the mail")
	}

	// The text part is as sent: with why the reader gets it, and a link's
	// place that leads nowhere.
	for _, want := range []string{"Unsubscribe: (each reader’s own link)", digestWhy} {
		if !strings.Contains(r.h.Digest.Preview().Mail.Text, want) {
			t.Errorf("the plain text of the preview lacks %q", want)
		}
	}

	// No send button, and looking at the page sends nothing.
	if strings.Contains(page, "<form") || strings.Contains(page, "<button") || r.mail.count() != 0 {
		t.Fatal("the preview has a form, or sent something")
	}

	// After the job ran, the page says so.
	if n, err := r.h.Digest.Run(context.Background(), nil); err != nil || n != 3 {
		t.Fatalf("run: %d, %v", n, err)
	}

	out, _ = adminGet(r, r.h.AdminDigest, admin, nil)
	page = html(t, out)

	if !strings.Contains(page, `<dd id="digest-sent">3 of 3</dd>`) || !strings.Contains(page, `<dd id="digest-last">5 Oct 2026, 11:00:00 UTC</dd>`) {
		t.Errorf("after the run the page does not show 3 of 3 and the time of the last send")
	}

	// An instance that cannot send says why instead of pretending.
	off := newLaunchRig(t, func(d *Deps) {
		nothing(d)
		d.Digest = weekFacts
		d.AdminEmails = []string{"root@example.com"}
		d.GoogleClientID, d.GoogleClientSecret = "id", "x"
	})

	cookie, _ := off.signIn("root@example.com")

	out, err = adminGet(off, off.h.AdminDigest, cookie, nil)
	if err != nil || !strings.Contains(html(t, out), "Nothing is sent") || !strings.Contains(html(t, out), "Started this week: 3") {
		t.Fatalf("without mail: %v", err)
	}
}

// Hours we did not see are not hours without an incident.
func TestTheSubjectOfAWeekWithHoursUnread(t *testing.T) {
	to := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	f := DigestFacts{From: to.AddDate(0, 0, -7), To: to, Unread: 3 * time.Hour}

	subject, body := DigestText(f, "https://health.example")
	if subject != "No incidents recorded, 3 h without readings" || !strings.Contains(body, "We had no readings of any service for 3 h") ||
		strings.Contains(body, "Nothing to report") {
		t.Errorf("%q\n%s", subject, body)
	}
}
