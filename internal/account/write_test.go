package account

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"

	"github.com/opensi-health/opensi-health/internal/store"
)

// writeRig is an instance that can send, where root@example.com runs the site
// and nothing can be bought yet.
type writeRig struct {
	*launchRig
	admin string
	as    *Session
	audit *fakeAuditRepo
}

func newWriteRig(t *testing.T, change func(*Deps)) *writeRig {
	t.Helper()

	log := &fakeAuditRepo{}
	r := &writeRig{audit: log}

	r.launchRig = newLaunchRig(t, func(d *Deps) {
		d.Billing, d.ContactEmail, d.EmailFrom = BillingConfig{}, "Hello@Health.example", "OpenSI Health <alerts@health.example>"
		d.Audit, d.FreeProLimit = NewAudit(log, 0, d.Now, nil), 5

		if change != nil {
			change(d)
		}
	})
	r.h.Outbox.sleep = func(time.Duration) {}
	r.admin, r.as = r.signIn("root@example.com")

	return r
}

func (r *writeRig) joins(feature string, emails ...string) (ids []string) {
	r.t.Helper()

	for _, e := range emails {
		if err := r.repo.InsertWaitlist(r.t.Context(), e, feature, "/pricing", "", true, r.clk.now()); err != nil {
			r.t.Fatal(err)
		}

		ids = append(ids, idText(r.repo.launch.nextRow))
	}

	return ids
}

// asked is a message somebody left for an answer.
func (r *writeRig) asked(i store.Issue) string {
	i.ID, i.At = uint64(len(r.repo.written.issues)+1), r.clk.now()
	r.repo.written.issues = append(r.repo.written.issues, i)

	return idText(i.ID)
}

func (r *writeRig) show(query string) (string, error) {
	r.t.Helper()

	ex := exchange(r.admin, nil)
	ex.Path = writePath
	ex.Query, _ = url.ParseQuery(query)

	out, err := r.req(r.h.AdminWrite, ex, "")

	return bodyOf(out), err
}

func (r *writeRig) press(form url.Values) (string, error) {
	r.t.Helper()
	form.Set("csrf", r.as.CSRF)

	ex := exchange(r.admin, form)
	ex.Path = writePath

	out, err := r.req(r.h.AdminWritePost, ex, "")

	return bodyOf(out), err
}

var hiddenField = regexp.MustCompile(`<input type="hidden" name="([a-z]+)" value="([^"]*)">`)

// next reads what a page's first form would send with a press on do.
func next(t *testing.T, page, id, do string) url.Values {
	t.Helper()

	at := strings.Index(page, `id="`+id+`"`)
	if at < 0 {
		t.Fatalf("the page has no %s", id)
	}

	form, _, _ := strings.Cut(page[at:], "</form>")
	out := url.Values{"do": {do}}

	for _, f := range hiddenField.FindAllStringSubmatch(form, -1) {
		out.Add(f[1], htmlText(f[2]))
	}

	if _, body, ok := strings.Cut(form, "<textarea name=\"body\" hidden>\n"); ok {
		body, _, _ = strings.Cut(body, "</textarea>")
		out.Set("body", htmlText(body))
	}

	return out
}

func htmlText(s string) string {
	return strings.NewReplacer("&#39;", "'", "&#34;", `"`, "&lt;", "<", "&gt;", ">", "&#43;", "+", "&amp;", "&").Replace(s)
}

// send writes to people, through every page a person sees, and gives the
// address the last press leads to.
func (r *writeRig) send(form url.Values) string {
	r.t.Helper()
	form.Set("do", "preview")

	page, err := r.press(form)
	if err != nil {
		r.t.Fatalf("preview: %v", err)
	}

	page, err = r.press(next(r.t, page, "preview", "send"))
	if err != nil {
		r.t.Fatalf("send: %v", err)
	}

	if strings.Contains(page, `id="sure"`) {
		if page, err = r.press(next(r.t, page, "sure", "send")); err != nil {
			r.t.Fatalf("sure: %v", err)
		}
	}

	to, ok := strings.CutPrefix(page, "redirect ")
	if !ok {
		r.t.Fatal("the last press leads nowhere")
	}

	return to
}

func (r *writeRig) run() int {
	r.t.Helper()

	n, err := r.h.Outbox.Send(r.t.Context(), nil, 0)
	if err != nil {
		r.t.Fatal(err)
	}

	return n
}

func (r *writeRig) state(email string) store.WrittenMail {
	r.t.Helper()

	all := r.repo.readMails(func(m *store.WrittenMail) bool { return m.Email == email })
	if len(all) == 0 {
		r.t.Fatalf("nothing was written to %s", email)
	}

	return all[len(all)-1]
}

// writeMail is a mail service whose answers a test decides.
type writeMail struct {
	fakeMailer
	answer func(m Message) error
	asked  []Message
}

func (m *writeMail) Send(ctx context.Context, msg Message) error {
	m.asked = append(m.asked, msg)

	if m.answer != nil {
		if err := m.answer(msg); err != nil {
			return err
		}
	}

	return m.fakeMailer.Send(ctx, msg)
}

func refusal(status int, name string) error {
	return &Refused{Status: status, Body: `{"statusCode":` + fmt.Sprint(status) + `,"message":"to ada@example.com","name":"` + name + `"}`}
}

// From the waitlist to the emails: who is ticked, what is shown before, one
// more question for more than one person, and one email each.
func TestN6WriteToTheWaitlist(t *testing.T) {
	r := newWriteRig(t, nil)
	r.joins(FeaturePlanPro, "ada@example.com", "bob@example.com", "told@example.com", "free@example.com")
	_ = r.repo.MarkWaitlistNotified(t.Context(), 3, r.clk.now())

	if _, err := r.h.FreePros.Give(t.Context(), "free@example.com", "", "", r.clk.now().AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}

	page, err := r.show("list=plan_pro")
	if err != nil {
		t.Fatal(err)
	}

	// Those with no email yet are ticked, the others are not, and nobody with
	// Pro for free is there.
	for _, want := range []string{`name="to" value="1" data-fresh checked>`, `name="to" value="2" data-fresh checked>`, `name="to" value="3"><span`, "emailed 4 Oct 2026",
		"Answers go to <b>hello@health.example</b>"} {
		if !strings.Contains(page, want) {
			t.Errorf("the form lacks %q", want)
		}
	}

	if strings.Contains(page, "free@example.com") || strings.Contains(page, "mailto:") {
		t.Error("the form offers somebody with Pro for free, or a mail app")
	}

	form := url.Values{"list": {"plan_pro"}, "to": {"1", "2", "4", "99"}, "subject": {" Pro  is\r\nclose "}, "body": {"Hi,\r\n\r\nPro <b>opens</b> soon.\r\nIt is $9.\r\n\r\nAda"}, "do": {"preview"}}

	page, err = r.press(form)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"To 2 people on the waitlist", "<li>ada@example.com</li>", "<li>bob@example.com</li>", "Pro is close", "Pro &lt;b&gt;opens&lt;/b&gt; soon.",
		"<dt>Replies to</dt><dd>hello@health.example</dd>", "You got this email because you asked OpenSI Health to tell you about the Pro plan.", "/waitlist/leave?token=1.", "Send to 2 people"} {
		if !strings.Contains(page, want) {
			t.Errorf("the preview lacks %q", want)
		}
	}

	if strings.Contains(page, "free@example.com") || r.mail.count() != 0 || len(r.repo.written.texts) != 0 {
		t.Fatal("the preview sent or stored something, or names somebody with Pro for free")
	}

	sure, err := r.press(next(t, page, "preview", "send"))
	if err != nil || !strings.Contains(sure, "Send to 2 people?") || r.mail.count() != 0 {
		t.Fatalf("more than one person is not asked about once more: %v", err)
	}

	last := next(t, sure, "sure", "send")

	out, err := r.press(last)
	if err != nil || !strings.HasPrefix(out, "redirect /admin/write?id=") {
		t.Fatalf("send: %q, %v", out, err)
	}

	if r.mail.count() != 2 {
		t.Fatalf("%d emails went out, want 2", r.mail.count())
	}

	m := r.mail.sent[0]
	if m.To != "ada@example.com" || m.Subject != "Pro is close" || m.ReplyTo != "hello@health.example" || m.Key == "" || m.Key == r.mail.sent[1].Key ||
		!strings.HasPrefix(m.Unsubscribe, "https://health.example/waitlist/leave?token=1.") || strings.Contains(m.Text+m.HTML, "bob@example.com") {
		t.Errorf("the first email = %+v", m)
	}

	if !strings.HasPrefix(m.Text, "Hi,\n\nPro <b>opens</b> soon.\nIt is $9.\n\nAda\n\nYou got this email because") || !strings.Contains(m.HTML, "Pro &lt;b&gt;opens&lt;/b&gt; soon.<br>\nIt is $9.</p>") {
		t.Errorf("the text is not as it was typed: %q", m.Text)
	}

	// The same press again sends nothing and leads to the same page.
	if again, err := r.press(last); err != nil || again != out || r.mail.count() != 2 {
		t.Errorf("a second press: %q %v, %d emails", again, err, r.mail.count())
	}

	// What was written by hand leaves the notice owed.
	for _, w := range r.repo.waitlist()[:2] {
		if !w.NotifiedAt.IsZero() || !w.ClaimedAt.IsZero() {
			t.Error("the go-live notice is used up")
		}
	}

	one, err := r.show(strings.TrimPrefix(out, "redirect /admin/write?"))
	if err != nil || !strings.Contains(one, "2 of 2 sent") || strings.Count(one, ">Sent</span>") != 2 || strings.Contains(one, "Send again") {
		t.Errorf("the page of the text: %v", err)
	}

	list, err := r.show("")
	if err != nil || !strings.Contains(list, "Pro is close") || !strings.Contains(list, "ada@example.com</span> and 1 more") {
		t.Errorf("the list: %v", err)
	}

	// The log says that and to how many, not what or to whom.
	var rows []string

	for _, row := range r.audit.rows {
		if row.Action == ActWrote {
			rows = append(rows, describe(row))

			if strings.Contains(string(row.Detail), "@") || strings.Contains(string(row.Detail), "close") {
				t.Errorf("the audit log holds %s", row.Detail)
			}
		}
	}

	if len(rows) != 1 || rows[0] != "Wrote an email to 2 people on the waitlist for the Pro plan." {
		t.Errorf("audit = %q", rows)
	}
}

// One person needs one press less, and a list that changed between the preview
// and the press is shown again.
func TestWriteToOnePersonAndAChangedList(t *testing.T) {
	r := newWriteRig(t, nil)
	r.joins(FeatureAPI, "ada@example.com", "bob@example.com")

	page, err := r.show("list=api&to=2")
	if err != nil || strings.Count(page, "checked") != 1 || !strings.Contains(page, `value="2" data-fresh checked>`) {
		t.Fatalf("opened for one person: %v", err)
	}

	r.send(url.Values{"list": {"api"}, "to": {"2"}, "subject": {"S"}, "body": {"B"}})

	if r.mail.count() != 1 || r.mail.last().To != "bob@example.com" {
		t.Fatalf("%d emails, the last to %s", r.mail.count(), r.mail.last().To)
	}

	page, err = r.press(url.Values{"list": {"api"}, "to": {"1", "2"}, "subject": {"S"}, "body": {"B"}, "do": {"preview"}})
	if err != nil {
		t.Fatal(err)
	}

	form := next(t, page, "preview", "send")
	form.Set("sure", "2")

	if _, err := r.repo.LeaveWaitlist(t.Context(), "bob@example.com"); err != nil {
		t.Fatal(err)
	}

	if page, err = r.press(form); err != nil || !strings.Contains(page, "To 1 person") || r.mail.count() != 1 {
		t.Errorf("sent to a list that the page did not show: %v", err)
	}

	if page, err = r.show("list=api&to=2"); statusOf(err) != http.StatusNotFound || !strings.Contains(page, "left the waitlist") {
		t.Errorf("somebody who left: %v", err)
	}
}

func TestWriteRefusals(t *testing.T) {
	r := newWriteRig(t, nil)
	r.joins(FeaturePlanPro, "ada@example.com")
	r.joins(FeatureSignin, "eve@example.com")

	full := func(kv ...string) url.Values {
		f := url.Values{"list": {"plan_pro"}, "to": {"1"}, "subject": {"S"}, "body": {"B"}, "do": {"preview"}}
		for i := 0; i < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}

		return f
	}

	for _, tc := range []struct {
		name string
		form url.Values
		code int
		says string
	}{
		{"no subject", full("subject", " \n "), 400, "Write a subject."},
		{"no text", full("body", " \n\n "), 400, "Write a message."},
		{"a long subject", full("subject", strings.Repeat("é", 151)), 400, "The subject is too long"},
		{"a long text", full("body", strings.Repeat("é", 5001)), 400, "The message is too long"},
		{"nobody", full("to", "x"), 400, "Pick at least one person."},
		{"a stranger", full("to", "77"), 400, "Everybody you picked has left"},
		{"a list that is open", full("list", FeatureSignin, "to", "2"), 404, "no such waitlist"},
		{"a list that is none", full("list", "everything"), 404, "no such waitlist"},
		{"another press", full("do", "delete"), 400, "not something this page can do"},
		{"no such message", url.Values{"issue": {"5"}, "subject": {"S"}, "body": {"B"}, "do": {"preview"}}, 404, "That message is gone"},
	} {
		page, err := r.press(tc.form)
		if statusOf(err) != tc.code || !strings.Contains(page, tc.says) {
			t.Errorf("%s: %v, want %d with %q", tc.name, err, tc.code, tc.says)
		}
	}

	// What was typed stays.
	if page, _ := r.press(full("subject", "", "body", "Keep <this>")); !strings.Contains(page, "Keep &lt;this&gt;</textarea>") || !strings.Contains(page, `value="1" data-fresh checked>`) {
		t.Error("a refusal loses the text or the ticks")
	}

	// Not an operator, no session, no token.
	member, s := r.signIn("mem@example.com")

	ex := exchange(member, nil)
	ex.Path = writePath

	if _, err := r.req(r.h.AdminWrite, ex, ""); statusOf(err) != http.StatusNotFound {
		t.Errorf("a member opens it: %v", err)
	}

	f := full("csrf", s.CSRF)
	if _, err := r.req(r.h.AdminWritePost, exchange(member, f), ""); statusOf(err) != http.StatusNotFound {
		t.Errorf("a member writes: %v", err)
	}

	if _, err := r.req(r.h.AdminWritePost, exchange(r.admin, full()), ""); statusOf(err) != http.StatusForbidden {
		t.Errorf("without a token: %v", err)
	}

	if out, _ := r.req(r.h.AdminWrite, exchange("", nil), ""); !strings.HasPrefix(bodyOf(out), "redirect /signin") {
		t.Errorf("signed out: %s", bodyOf(out))
	}

	if r.mail.count() != 0 || len(r.repo.written.texts) != 0 {
		t.Error("something was sent or stored")
	}
}

// Where an answer could reach nobody, or nobody could leave the list, the page
// says so and nothing goes, also not what waits already.
func TestN6NothingGoesWhereAnswersReachNobody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Deps)
		says   string
		answer bool // an answer to a message can go all the same
	}{
		{"no contact address", func(d *Deps) { d.ContactEmail = "" }, "CONTACT_EMAIL is not set", false},
		{"not one address", func(d *Deps) { d.ContactEmail = "a@x.example, b@x.example" }, "CONTACT_EMAIL is not set", false},
		{"no mail", func(d *Deps) { d.Mailer = nil }, "This server cannot send email", false},
		{"no secret", func(d *Deps) { d.SessionSecret = "" }, "SESSION_SECRET is not set", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWriteRig(t, tc.change)
			r.joins(FeaturePlanPro, "ada@example.com")
			id := r.asked(store.Issue{About: "question", Text: "Hello", Email: "bob@example.com"})

			page, err := r.press(url.Values{"list": {"plan_pro"}, "to": {"1"}, "subject": {"S"}, "body": {"B"}, "do": {"preview"}})
			if statusOf(err) != http.StatusConflict || !strings.Contains(page, tc.says) {
				t.Errorf("preview: %v", err)
			}

			_, err = r.press(url.Values{"issue": {id}, "subject": {"S"}, "body": {"B"}, "do": {"preview"}})
			if (err == nil) != tc.answer {
				t.Errorf("an answer: %v", err)
			}

			for i, w := range []store.Written{{Form: "a", Feature: FeaturePlanPro}, {Form: "b", IssueID: 1}} {
				if _, _, err := r.repo.AddWritten(t.Context(), w, []string{[]string{"ada@example.com", "bob@example.com"}[i]}, r.clk.now()); err != nil {
					t.Fatal(err)
				}
			}

			if n := r.run(); n != b2i(tc.answer) || r.mail.count() != n {
				t.Errorf("%d emails went out", n)
			}
		})
	}
}

// An answer: the visitor's words are quoted with no link that opens, and the
// message is answered once the email went out.
func TestWriteAnAnswer(t *testing.T) {
	r := newWriteRig(t, nil)
	id := r.asked(store.Issue{About: "question", Text: "Is Pro for teams?\nSee https://evil.example/x <b>now</b>", Email: "ada@example.com", Direct: true})

	page, err := r.show("issue=" + id)
	if err != nil || !strings.Contains(page, "&lt;b&gt;now&lt;/b&gt;</blockquote>") || !strings.Contains(page, `value="Your message to OpenSI Health"`) {
		t.Fatalf("the form: %v", err)
	}

	r.send(url.Values{"issue": {id}, "subject": {"Your message"}, "body": {"Yes, it is.\n\nAda"}})

	m := r.mail.last()
	want := "Yes, it is.\n\nAda\n\nYou wrote on 4 October 2026:\n> Is Pro for teams?\n> See https[:]//evil[.]example/x <b>now</b>\n\nYou got this email because you wrote to OpenSI Health and left this address for the answer.\n"

	if m.To != "ada@example.com" || m.ReplyTo != "hello@health.example" || m.Text != want || m.Unsubscribe != "" || strings.Contains(m.HTML, "evil.example") {
		t.Errorf("the answer = %+v", m)
	}

	if i := r.repo.written.issues[0]; i.Answered.IsZero() || i.Closed.IsZero() {
		t.Error("the message is not answered")
	}

	var said []string
	for _, row := range r.audit.rows {
		said = append(said, describe(row))
	}

	for _, want := range []string{"Wrote an email to the sender of message #1.", "Marked 1 report from visitors as answered."} {
		if !slices.Contains(said, want) {
			t.Errorf("the log lacks %q: %q", want, said)
		}
	}

	if page, err := r.show("issue=" + id); statusOf(err) != http.StatusBadRequest || !strings.Contains(page, "answered already") {
		t.Errorf("answered twice: %v", err)
	}

	// What somebody wrote about security is on no email.
	id = r.asked(store.Issue{About: letterSecurity, Text: "The door is open", Email: "eve@example.com", Direct: true})

	if page, _ = r.show("issue=" + id); !strings.Contains(page, "The door is open") || !strings.Contains(page, "the answer does not repeat it") {
		t.Error("the form does not show it, or does not say that it stays here")
	}

	r.send(url.Values{"issue": {id}, "subject": {"Thanks"}, "body": {"Fixed."}})

	if m := r.mail.last(); m.To != "eve@example.com" || strings.Contains(m.Text+m.HTML, "door") {
		t.Errorf("the answer repeats it: %q", m.Text)
	}
}

// The day's emails run out: what is left waits, says so, and goes when there
// are emails again. An answer has a share of its own.
func TestN8WrittenEmailsStayWithinTheDay(t *testing.T) {
	r := newWriteRig(t, nil)
	left := 2
	r.h.Outbox.Left = func(_ context.Context, list bool) int {
		if list {
			return left
		}

		return 5
	}
	r.h.Outbox.ToList = func(context.Context) (func(), bool) {
		if left == 0 {
			return nil, false
		}

		left--

		return func() { left++ }, true
	}

	ids := r.joins(FeaturePlanPro, "a@example.com", "b@example.com", "c@example.com", "d@example.com")
	form := url.Values{"list": {"plan_pro"}, "to": ids, "subject": {"S"}, "body": {"B"}, "do": {"preview"}}

	page, err := r.press(form)
	if err != nil || !strings.Contains(page, "2 can go now, the other 2 after 5 Oct 2026, 00:00 UTC.") {
		t.Fatalf("the preview does not say so: %v", err)
	}

	to := r.send(form)
	if r.mail.count() != 2 || left != 0 {
		t.Fatalf("%d emails went out, %d left", r.mail.count(), left)
	}

	page, _ = r.show(strings.TrimPrefix(to, "/admin/write?"))
	if strings.Count(page, "The next ones go after 5 Oct 2026, 00:00 UTC") != 2 {
		t.Error("the page does not say when the rest goes")
	}

	id := r.asked(store.Issue{About: "question", Text: "Hello", Email: "bob@example.com"})
	r.send(url.Values{"issue": {id}, "subject": {"S"}, "body": {"B"}})

	if r.mail.count() != 3 || r.mail.last().To != "bob@example.com" {
		t.Error("an answer waits behind the list")
	}

	if n := r.run(); n != 0 {
		t.Errorf("%d more than the day has", n)
	}

	left = 10

	if n := r.run(); n != 2 || r.mail.count() != 5 {
		t.Errorf("the next day %d went out", n)
	}

	if n := r.run(); n != 0 {
		t.Errorf("%d went out twice", n)
	}
}

// What the mail service answers decides whether an email goes again, and with
// which key.
func TestN7AnEmailIsNeitherLostNorSentTwice(t *testing.T) {
	newRig := func(t *testing.T, answer func(Message) error) (*writeRig, *writeMail, *int) {
		t.Helper()

		m := &writeMail{answer: answer}
		r := newWriteRig(t, func(d *Deps) { d.Mailer = m })
		spent := 0
		take := func(context.Context) (func(), bool) {
			spent++

			return func() { spent-- }, true
		}
		r.h.Outbox.ToList, r.h.Outbox.Answer = take, take

		return r, m, &spent
	}

	write := func(r *writeRig, emails ...string) string {
		return r.send(url.Values{"list": {"plan_pro"}, "to": r.joins(FeaturePlanPro, emails...), "subject": {"S"}, "body": {"B"}})
	}

	t.Run("an address it does not take", func(t *testing.T) {
		r, m, spent := newRig(t, func(m Message) error {
			if m.To == "ada@example.com" {
				return refusal(422, "validation_error")
			}

			return nil
		})
		to := write(r, "ada@example.com", "bob@example.com")

		if s := r.state("ada@example.com"); s.State != store.WrittenFailed || s.Why != store.WrittenRefused || r.state("bob@example.com").State != store.WrittenSent || *spent != 1 {
			t.Fatalf("ada: %+v, %d spent", s, *spent)
		}

		page, _ := r.show(strings.TrimPrefix(to, "/admin/write?"))
		if !strings.Contains(page, "1 not sent") || !strings.Contains(page, "Send 1 failed email again") {
			t.Error("the page does not say so")
		}

		m.answer = nil
		mail := r.state("ada@example.com")

		if out, err := r.press(url.Values{"do": {"again"}, "id": {idText(mail.Message)}}); err != nil || out != "redirect "+to {
			t.Fatalf("again: %s %v", out, err)
		}

		if len(m.sent) != 2 || m.sent[1].To != "ada@example.com" || m.asked[0].Key == m.sent[1].Key {
			t.Errorf("the second try: %+v", m.sent)
		}

		if _, err := r.press(url.Values{"do": {"again"}, "id": {idText(mail.Message)}}); statusOf(err) != http.StatusConflict || len(m.sent) != 2 {
			t.Errorf("again with nothing that failed: %v", err)
		}
	})

	t.Run("no answer", func(t *testing.T) {
		r, m, spent := newRig(t, func(Message) error { return errors.New("connection reset") })
		write(r, "ada@example.com")

		s := r.state("ada@example.com")
		if s.State != store.WrittenWaiting || s.Tries != 1 || s.Unsure.IsZero() || *spent != 1 {
			t.Fatalf("after no answer: %+v, %d spent", s, *spent)
		}

		if r.run(); len(m.asked) != 1 {
			t.Error("asked again at once")
		}

		r.clk.add(10 * time.Minute)

		m.answer = nil

		if n := r.run(); n != 1 || m.asked[1].Key != m.asked[0].Key {
			t.Errorf("%d went out under %q after %q", n, m.asked[1].Key, m.asked[0].Key)
		}
	})

	t.Run("no answer at all", func(t *testing.T) {
		r, m, _ := newRig(t, func(Message) error { return errors.New("connection reset") })
		to := write(r, "ada@example.com")

		for range 100 {
			r.clk.add(30 * time.Minute)
			r.run()
		}

		s := r.state("ada@example.com")
		if s.State != store.WrittenFailed || s.Why != store.WrittenUnsure || len(m.asked) > writeTries {
			t.Fatalf("%d tries, %+v", len(m.asked), s)
		}

		for _, a := range m.asked {
			if a.Key != m.asked[0].Key {
				t.Error("it was tried under another key")
			}
		}

		page, _ := r.show(strings.TrimPrefix(to, "/admin/write?"))
		if !strings.Contains(page, "It may have arrived") || strings.Contains(page, "failed email again") || !strings.Contains(page, "Send again to ada@example.com") {
			t.Error("the page sends it again with the others, or not at all")
		}
	})

	// A gateway can give up on an email that the service has taken.
	for _, status := range []int{500, 502, 504} {
		t.Run(fmt.Sprintf("an answer with status %d", status), func(t *testing.T) {
			r, m, spent := newRig(t, func(Message) error { return refusal(status, "") })
			write(r, "ada@example.com")

			if s := r.state("ada@example.com"); s.Unsure.IsZero() || *spent != 1 {
				t.Fatalf("taken for not sent: %+v, %d spent", s, *spent)
			}

			for range 100 {
				r.clk.add(30 * time.Minute)
				r.run()
			}

			if s := r.state("ada@example.com"); s.Why != store.WrittenUnsure || slices.ContainsFunc(m.asked, func(a Message) bool { return a.Key != m.asked[0].Key }) {
				t.Errorf("= %+v", s)
			}
		})
	}

	t.Run("a key it knows with other words", func(t *testing.T) {
		r, _, _ := newRig(t, func(Message) error { return refusal(409, "invalid_idempotent_request") })
		write(r, "ada@example.com")

		if s := r.state("ada@example.com"); s.State != store.WrittenSent {
			t.Errorf("= %+v", s)
		}
	})

	t.Run("its own limit of the day", func(t *testing.T) {
		r, m, spent := newRig(t, func(Message) error { return refusal(429, "daily_quota_exceeded") })
		to := write(r, "ada@example.com", "bob@example.com")

		if len(m.asked) != 1 || *spent != 0 || r.state("ada@example.com").Tries != 0 {
			t.Fatalf("asked %d times, %d spent", len(m.asked), *spent)
		}

		page, _ := r.show(strings.TrimPrefix(to, "/admin/write?"))
		if strings.Count(page, "The next ones go after 5 Oct 2026, 00:00 UTC") == 0 {
			t.Error("the page does not say when it goes")
		}

		// The next text is told so before it is sent.
		page, err := r.press(url.Values{"list": {"plan_pro"}, "to": {"1"}, "subject": {"S"}, "body": {"C"}, "do": {"preview"}})
		if err != nil || !strings.Contains(page, "No email is left for now. It goes after 5 Oct 2026, 00:00 UTC.") {
			t.Errorf("the preview promises an email now: %v", err)
		}

		m.answer = nil

		if r.clk.add(11 * time.Hour); r.run() != 0 || len(m.asked) != 1 {
			t.Error("asked again on the same day")
		}

		if r.clk.add(time.Hour); r.run() != 2 {
			t.Error("not sent on the next day")
		}
	})

	t.Run("a key of ours that is wrong", func(t *testing.T) {
		r, m, _ := newRig(t, func(Message) error { return refusal(401, "restricted_api_key") })
		write(r, "ada@example.com", "bob@example.com")

		if len(m.asked) != 1 {
			t.Errorf("asked %d times in one run", len(m.asked))
		}

		for range 100 {
			r.clk.add(6 * time.Hour)
			r.run()
		}

		for _, e := range []string{"ada@example.com", "bob@example.com"} {
			if s := r.state(e); s.State != store.WrittenFailed || s.Why != store.WrittenTired {
				t.Errorf("%s: %+v", e, s)
			}
		}
	})

	t.Run("a process that stopped", func(t *testing.T) {
		r, m, _ := newRig(t, nil)

		if _, _, err := r.repo.AddWritten(t.Context(), store.Written{Form: "f", Feature: FeaturePlanPro, Subject: "S", Body: "B"}, []string{"ada@example.com"}, r.clk.now()); err != nil {
			t.Fatal(err)
		}

		r.joins(FeaturePlanPro, "ada@example.com")
		id := r.state("ada@example.com").ID

		if ok, _ := r.repo.TakeWritten(t.Context(), id, r.clk.now()); !ok || r.run() != 0 {
			t.Fatal("somebody else's email was sent")
		}

		r.clk.add(writeStuck + time.Second)

		if r.run() != 1 || len(m.sent) != 1 {
			t.Error("it is lost")
		}
	})

	// No address and no answer of the mail service is in the log.
	r, _, _ := newRig(t, func(Message) error { return refusal(500, "application_error") })
	write(r, "ada@example.com")

	if lines := r.log.text(); strings.Contains(lines, "ada@") || !strings.Contains(lines, "status 500 application_error") {
		t.Errorf("log = %s", lines)
	}
}

// Between the press and the email somebody can leave, or get Pro for free.
func TestWriteToSomebodyWhoLeft(t *testing.T) {
	r := newWriteRig(t, nil)
	r.h.Outbox.ToList = func(context.Context) (func(), bool) { return nil, false }
	ids := r.joins(FeaturePlanPro, "ada@example.com", "bob@example.com", "eve@example.com")
	to := r.send(url.Values{"list": {"plan_pro"}, "to": ids, "subject": {"S"}, "body": {"B"}})
	r.h.Outbox.ToList = nil

	if _, err := r.h.FreePros.Give(t.Context(), "bob@example.com", "", "", r.clk.now().AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}

	r.repo.launch.rows = slices.DeleteFunc(r.repo.launch.rows, func(w *store.WaitlistRow) bool { return w.Email == "ada@example.com" })

	if n := r.run(); n != 1 || r.mail.last().To != "eve@example.com" {
		t.Fatalf("%d emails, the last to %s", n, r.mail.last().To)
	}

	page, _ := r.show(strings.TrimPrefix(to, "/admin/write?"))
	if !strings.Contains(page, "They left the waitlist before it went out.") || !strings.Contains(page, "They have Pro for free now.") || strings.Contains(page, "again") {
		t.Error("the page does not say why, or offers to send it again")
	}
}

// The link in every email of the waitlist: opening it changes nothing, and it
// works without an account and only for the address it was made for.
func TestN9LeavingTheWaitlistNeedsNoAccount(t *testing.T) {
	r := newWriteRig(t, nil)
	ids := r.joins(FeaturePlanPro, "ada@example.com", "bob@example.com")
	r.joins(FeatureAPI, "ada@example.com")
	r.send(url.Values{"list": {"plan_pro"}, "to": ids[:1], "subject": {"S"}, "body": {"B"}})

	link, err := url.Parse(r.mail.last().Unsubscribe)
	if err != nil {
		t.Fatal(err)
	}

	open := func(token string, press bool) (string, error) {
		ex := exchange("", url.Values{})
		ex.Path, ex.Query = leavePath, url.Values{"token": {token}}

		h := r.h.WaitlistLeavePage
		if press {
			h = r.h.WaitlistLeave
		}

		out, err := r.req(h, ex, "")

		return bodyOf(out), err
	}

	token := link.Query().Get("token")

	page, err := open(token, false)
	if err != nil || !strings.Contains(page, "ada@example.com") || !strings.Contains(page, "Take me off the waitlist</button>") || len(r.repo.launch.rows) != 3 {
		t.Fatalf("the page: %v", err)
	}

	_, mac, _ := strings.Cut(token, ".")
	for _, bad := range []string{"", "1", "1.", "2." + mac, "x." + mac, token + "0", "0." + mac} {
		if page, err := open(bad, true); statusOf(err) != http.StatusNotFound || !strings.Contains(page, "no longer works") {
			t.Errorf("token %q: %v", bad, err)
		}
	}

	if len(r.repo.launch.rows) != 3 {
		t.Fatal("a wrong link took somebody off")
	}

	if page, err = open(token, true); err != nil || !strings.Contains(page, "You are off the waitlist") {
		t.Fatalf("the press: %v", err)
	}

	if rows := r.repo.waitlist(); len(rows) != 1 || rows[0].Email != "bob@example.com" || len(r.repo.written.mails) != 0 {
		t.Errorf("left on the list: %+v", rows)
	}

	if _, err = open(token, true); statusOf(err) != http.StatusNotFound {
		t.Errorf("a second press: %v", err)
	}
}

func TestWriteTextIsCleaned(t *testing.T) {
	for _, tc := range []struct{ in, line, text string }{
		{"  a \t b\r\nc\rd ", "a b c d", "  a   b\nc\nd"},
		{"\n\n a\x00\x1b[0m\u202Eb\u2028\n\n", "a[0mb", " a[0mb"},
		{"caf\xe9 \U0001F600", "caf \U0001F600", "caf \U0001F600"},
	} {
		if got := writeText(tc.in, false); got != tc.line {
			t.Errorf("a line of %q = %q, want %q", tc.in, got, tc.line)
		}

		if got := writeText(tc.in, true); got != tc.text {
			t.Errorf("a text of %q = %q, want %q", tc.in, got, tc.text)
		}
	}

	if got := paragraphs("a\nb\n\n\n\nc\n\n"); len(got) != 2 || got[0] != "a\nb" || got[1] != "c" {
		t.Errorf("paragraphs = %q", got)
	}
}

// How the waitlist's page and its export show what was written.
func TestWaitlistPageShowsWhatWasWritten(t *testing.T) {
	r := newWriteRig(t, nil)
	r.joins(FeaturePlanPro, "ada@example.com", "bob@example.com")
	r.send(url.Values{"list": {"plan_pro"}, "to": {"1"}, "subject": {"S"}, "body": {"B"}})

	out, err := adminGet(r.launchRig, r.h.AdminWaitlist, r.admin, nil)
	if err != nil {
		t.Fatal(err)
	}

	page := html(t, out)
	for _, want := range []string{`href="/admin/write?list=plan_pro">Email them</a>`, `2 people, 1 not emailed yet`, `>wrote to them</a> on 4 Oct 2026.`, `/admin/write?list=plan_pro&amp;to=2`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	if strings.Contains(page, "to=1\"") || strings.Contains(page, "mailto:") {
		t.Error("the page offers what is done, or a mail app")
	}
}

func TestWrittenEmailsAreKeptForAYear(t *testing.T) {
	r := newWriteRig(t, nil)

	if _, err := r.h.Outbox.Prune(t.Context()); err != nil || !r.repo.written.pruned.Equal(r.clk.now().AddDate(-1, 0, 0)) {
		t.Errorf("pruned before %v, %v", r.repo.written.pruned, err)
	}
}

// What somebody is told when they join is what the site does: more than the
// one notice only where every email can carry a link to leave with.
func TestN9TheWaitlistPromisesWhatItDoes(t *testing.T) {
	for secret, want := range map[string]string{
		"s3cret": "We will email you when it is ready, and before that only with news about it. A link in every email takes you off the list.",
		"":       "We will send one email when it is ready, and nothing else.",
	} {
		r := newWriteRig(t, func(d *Deps) { d.SessionSecret = secret })

		out, _, err := r.join("ada@example.com", FeaturePlanPro, "/pricing", "203.0.113.9", true)
		if err != nil || !strings.Contains(bodyOf(out), want) {
			t.Errorf("secret %q: %s, %v", secret, bodyOf(out), err)
		}

		// The notice that the feature is ready keeps the same promise.
		f, _ := FeatureOf(FeaturePlanPro)
		m := waitlistMail("ada@example.com", f, "https://health.example/pricing", leaveURL("https://health.example", secret, 1, "ada@example.com"))

		if link := m.Unsubscribe != ""; link != (secret != "") || link == strings.Contains(m.Text, "the only email") || link != strings.Contains(m.HTML, leaveLabel) || link != strings.Contains(m.Text, leaveLabel) {
			t.Errorf("secret %q: the notice says %q", secret, m.Text)
		}
	}
}

// A list longer than a day's share says how many go in a day. What waits can
// be stopped, and what is stopped can be sent after all.
func TestWriteStoppingWhatWaits(t *testing.T) {
	r := newWriteRig(t, nil)
	left := 1
	r.h.Outbox.Left = func(context.Context, bool) int { return left }
	r.h.Outbox.ADay = func(context.Context) int { return 2 }
	r.h.Outbox.ToList = func(context.Context) (func(), bool) {
		if left == 0 {
			return nil, false
		}

		left--

		return func() { left++ }, true
	}

	ids := r.joins(FeaturePlanPro, "a@example.com", "b@example.com", "c@example.com", "d@example.com")
	form := url.Values{"list": {"plan_pro"}, "to": ids, "subject": {"S"}, "body": {"B"}, "do": {"preview"}}

	if page, err := r.press(form); err != nil || !strings.Contains(page, "1 can go now, the other 3 after 5 Oct 2026, 00:00 UTC, at most 2 a day.") {
		t.Errorf("the preview does not say how long it takes: %v", err)
	}

	to := r.send(form)
	id := idText(r.state("a@example.com").Message)

	page, _ := r.show("id=" + id)
	if !strings.Contains(page, "Stop those that wait</button>") {
		t.Fatal("what waits can't be stopped")
	}

	if out, err := r.press(url.Values{"do": {"halt"}, "id": {id}}); err != nil || out != "redirect "+to {
		t.Fatalf("stopped: %s, %v", out, err)
	}

	left = 10

	if r.run() != 0 || r.mail.count() != 1 {
		t.Error("something went after it was stopped")
	}

	page, _ = r.show("id=" + id)
	if strings.Count(page, ">Stopped</span>") != 3 || strings.Contains(page, "Stop those that wait") || strings.Contains(page, "failed email") {
		t.Error("the page does not say what was stopped")
	}

	if _, err := r.press(url.Values{"do": {"halt"}, "id": {id}}); statusOf(err) != http.StatusConflict {
		t.Errorf("stopped twice: %v", err)
	}

	if _, err := r.press(url.Values{"do": {"again"}, "id": {id}, "mail": {idText(r.state("b@example.com").ID)}}); err != nil || r.mail.count() != 2 || r.mail.last().To != "b@example.com" {
		t.Errorf("one of them after all: %v, %d emails", err, r.mail.count())
	}

	if !slices.ContainsFunc(r.audit.rows, func(row store.AuditRow) bool { return describe(row) == "Stopped 3 emails before sending." }) {
		t.Error("the log does not say what was stopped")
	}
}

// Once the feature is open its own notice goes, so what still waits does not.
func TestWriteAboutAFeatureThatOpened(t *testing.T) {
	r := newWriteRig(t, func(d *Deps) {
		d.Billing = BillingConfig{StripeSecretKey: "sk", StripePricePro: "price_pro"}
	})
	r.joins(FeaturePlanPro, "ada@example.com")

	id, _, err := r.repo.AddWritten(t.Context(), store.Written{Form: "f", Feature: FeaturePlanPro, Subject: "Soon", Body: "B"}, []string{"ada@example.com"}, r.clk.now())
	if err != nil {
		t.Fatal(err)
	}

	if r.run() != 0 || r.mail.count() != 0 {
		t.Error("“coming soon” went out for a feature that is open")
	}

	if page, _ := r.show("id=" + idText(id)); !strings.Contains(page, "The feature opened before it went out.") || strings.Contains(page, "again") {
		t.Error("the page does not say why")
	}
}

// old puts people on a waitlist as they were before the words allowed news.
func (r *writeRig) old(feature string, emails ...string) []string {
	r.t.Helper()
	ids := r.joins(feature, emails...)

	for _, row := range r.repo.launch.rows {
		if slices.Contains(emails, row.Email) && row.Feature == feature {
			row.News = false
		}
	}

	return ids
}

// The weekly email's list sends one confirmation email, which has no link to
// leave the list with: its page doesn't promise one.
func TestTheWaitlistFormPromisesALinkWhereThereIsOne(t *testing.T) {
	r := newWriteRig(t, nil)

	for key, want := range map[string]bool{FeaturePlanPro: true, FeatureWeeklyEmail: false} {
		f, _ := FeatureOf(key)

		out, err := r.req(func(ctx *gofr.Context) (any, error) {
			return r.h.comingSoon(ctx, f, "/waitlist", "", nil)
		}, exchange("", nil), "")
		if err != nil {
			t.Fatal(err)
		}

		if got := strings.Contains(html(t, out), "Every email has a link that takes you off the list."); got != want {
			t.Errorf("%s: promises a link in every email: %v, want %v", key, got, want)
		}
	}
}

func TestOnePersonWasPromisedOneEmail(t *testing.T) {
	if got := onlyOne(1); !strings.HasPrefix(got, "1 person was promised one email,") {
		t.Errorf("one person: %q", got)
	}
}

// Who was promised one email is not offered, ticked, accepted
// or sent to, and both pages say how many and why.
func TestN9WhoWasPromisedOneEmailIsNotWrittenTo(t *testing.T) {
	const two = "2 people were promised one email, when it is ready. They get that one, and nothing before it, unless you give them Pro."

	r := newWriteRig(t, nil)
	old := r.old(FeaturePlanPro, "old@example.com", "older@example.com")

	waitlist := func() string {
		t.Helper()

		out, err := adminGet(r.launchRig, r.h.AdminWaitlist, r.admin, nil)
		if err != nil {
			t.Fatal(err)
		}

		return html(t, out)
	}

	// Nobody is left: no form, and no link to the page from the list.
	page, err := r.show("list=plan_pro")
	if err != nil || !strings.Contains(page, "Nobody is left to write to.") || !strings.Contains(page, two) || strings.Contains(page, `id="write"`) {
		t.Errorf("nobody left: %v\n%s", err, page)
	}

	page = waitlist()
	if !strings.Contains(page, two) || strings.Contains(page, "/admin/write?list=plan_pro") || strings.Contains(page, "has Pro for free") {
		t.Errorf("the list still offers to write:\n%s", page)
	}

	if page, err = r.show("list=plan_pro&to=" + old[0]); err == nil || !strings.Contains(page, "were promised one email only") {
		t.Errorf("opened for one of them: %v\n%s", err, page)
	}

	// With somebody who joined since, only they are offered, and a posted
	// number of one of the others is dropped.
	ids := r.joins(FeaturePlanPro, "new@example.com")

	page, err = r.show("list=plan_pro")
	if err != nil || !strings.Contains(page, "new@example.com") || strings.Contains(page, "old@example.com") || !strings.Contains(page, two) {
		t.Errorf("who is offered: %v\n%s", err, page)
	}

	page = waitlist()
	if !strings.Contains(page, `href="/admin/write?list=plan_pro">Email them</a>`) || !strings.Contains(page, two) ||
		!strings.Contains(page, "list=plan_pro&amp;to="+ids[0]) || strings.Contains(page, "list=plan_pro&amp;to="+old[0]+`"`) {
		t.Errorf("the list:\n%s", page)
	}

	r.send(url.Values{"list": {FeaturePlanPro}, "to": {old[0], old[1], ids[0]}, "subject": {"News"}, "body": {"A line"}})

	if r.mail.count() != 1 || r.mail.last().To != "new@example.com" {
		t.Errorf("%d emails, the last to %s", r.mail.count(), r.mail.last().To)
	}

	page, err = r.press(url.Values{"do": {"preview"}, "list": {FeaturePlanPro}, "to": {old[0]}, "subject": {"News"}, "body": {"A line"}})
	if err == nil || strings.Contains(page, `id="preview"`) {
		t.Errorf("one of them alone is shown a preview: %v", err)
	}

	if r.mail.count() != 1 {
		t.Error("an email went to somebody who was promised one")
	}
}

// What waits for somebody who may not be written to does not go.
func TestN9AWaitingEmailDoesNotGoToWhoWasPromisedOne(t *testing.T) {
	r := newWriteRig(t, nil)
	left := 0
	r.h.Outbox.ToList = func(context.Context) (func(), bool) { return func() {}, left > 0 }
	ids := r.joins(FeaturePlanPro, "ada@example.com")
	to := r.send(url.Values{"list": {FeaturePlanPro}, "to": {ids[0]}, "subject": {"News"}, "body": {"A line"}})

	r.repo.launch.rows[0].News = false
	left = 1

	if r.run() != 0 || r.mail.count() != 0 {
		t.Error("it went")
	}

	if m := r.state("ada@example.com"); m.State != store.WrittenFailed || m.Why != store.WrittenOne {
		t.Errorf("it stands as %s, %s", m.State, m.Why)
	}

	_, query, _ := strings.Cut(to, "?")

	page, err := r.show(query)
	if err != nil || !strings.Contains(page, "They were promised one email, when it is ready.") || strings.Contains(page, "Send again") {
		t.Errorf("the page of the text: %v\n%s", err, page)
	}
}

// A join allows news where the words it is answered with say so, and a join
// under other words takes nothing back.
func TestN9AJoinAllowsWhatItsWordsSay(t *testing.T) {
	for name, c := range map[string]struct {
		secret, feature, service, says string
		news                           bool
	}{
		"a feature":           {"s3cret", FeaturePlanPro, "", "before that only with news about it", true},
		"the weekly email":    {"s3cret", FeatureWeeklyEmail, "", "one confirmation link to your address.</p>", false},
		"no link to leave":    {"", FeaturePlanPro, "", "one email when it is ready, and nothing else", false},
		"a service unwatched": {"s3cret", FeatureAlerts, "midjourney", "one email when we watch it, and nothing else", false},
	} {
		r := newWriteRig(t, func(d *Deps) {
			watching(d)

			d.SessionSecret = c.secret
			// The weekly email is coming soon where no mail goes.
			if c.feature == FeatureWeeklyEmail {
				d.Mailer = nil
			}
		})

		ex := exchange("", url.Values{"email": {"ada@example.com"}, "feature": {c.feature}, "service": {c.service}})
		ex.IP = "203.0.113.9"
		ex.Header.Set("HX-Request", "true")

		out, err := r.req(r.h.WaitlistJoin, ex, "")
		if err != nil || len(r.repo.launch.rows) != 1 {
			t.Fatalf("%s: %v %s", name, err, bodyOf(out))
		}

		if got := r.repo.launch.rows[0].News; got != c.news || !strings.Contains(bodyOf(out), c.says) {
			t.Errorf("%s: news %v, told %s", name, got, bodyOf(out))
		}
	}
}

// The button of a signed-in account promises one email, so it allows no news.
// It takes back nothing that a join under other words allowed.
func TestN9TheOnePressJoinAllowsNoNews(t *testing.T) {
	r := newWriteRig(t, nil)
	cookie, s := r.signIn("ada@example.com")

	press := func(feature string) {
		t.Helper()

		ex := exchange(cookie, url.Values{"csrf": {s.CSRF}, "feature": {feature}, "from": {"/app/billing"}})
		ex.IP = "203.0.113.9"

		if out, err := r.req(r.h.AppWaitlistJoin, ex, ""); err != nil || !strings.Contains(location(t, out), "msg=waitlist_joined") {
			t.Fatalf("%s: %v %s", feature, err, bodyOf(out))
		}
	}

	press(FeaturePlanPro)

	if rows := r.repo.launch.rows; len(rows) != 1 || rows[0].News {
		t.Fatalf("one press wrote %+v", rows)
	}

	r.joins(FeaturePlanTeam, "ada@example.com")
	press(FeaturePlanTeam)

	if rows := r.repo.launch.rows; len(rows) != 2 || !rows[1].News {
		t.Errorf("one press took back news: %+v", rows[len(rows)-1])
	}
}
