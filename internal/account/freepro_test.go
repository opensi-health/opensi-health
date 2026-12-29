package account

import (
	"errors"
	"fmt"
	htmlpkg "html"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/opensi-health/opensi-health/internal/store"
)

// freeRig is an instance where root@example.com runs the site. The clock
// stands at 4 October 2026, noon.
type freeRig struct {
	*handlerRig
	admin string
	as    *Session
}

func newFreeRig(t *testing.T) *freeRig {
	t.Helper()

	r := &freeRig{handlerRig: newHandlerRig(t, "https://health.example")}
	r.h.d.Renderer = errorPage{newRenderer(t)}
	r.h.d.EmailFrom = "OpenSI Health <alerts@health.example>"
	r.h.FreePros.limit = 3
	r.admin, r.as = r.signIn("root@example.com")

	return r
}

// press posts the operators' form.
func (r *freeRig) press(kv ...string) (string, error) {
	r.t.Helper()

	form := url.Values{"csrf": {r.as.CSRF}}
	for i := 0; i+1 < len(kv); i += 2 {
		form.Set(kv[i], kv[i+1])
	}

	ex := exchange(r.admin, form)
	ex.Path = freeProPath

	out, err := r.req(r.h.AdminFreeProPost, ex, "")

	return bodyOf(out), err
}

func (r *freeRig) show(query string) string {
	r.t.Helper()

	ex := exchange(r.admin, nil)
	ex.Path = freeProPath
	ex.Query, _ = url.ParseQuery(query)

	out, err := r.req(r.h.AdminFreePro, ex, "")
	if err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}

	return bodyOf(out)
}

func (r *freeRig) run() {
	r.t.Helper()

	if err := r.h.FreePros.Run(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *freeRig) one() store.FreePro {
	r.t.Helper()

	if len(r.repo.free) == 0 {
		r.t.Fatal("nothing was given")
	}

	return *r.repo.free[len(r.repo.free)-1]
}

// Somebody with no account: nothing is given before the press on the page
// that shows it all, it starts with their first sign-in, and it ends by
// itself after its last day.
func TestFreeProFromAnAddressToItsEnd(t *testing.T) {
	r := newFreeRig(t)

	page, err := r.press("do", "review", "email", " Ada@Example.com ", "last", "2026-10-31", "note", "helped  us test", "send", "1")
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"ada@example.com", "31 October 2026", "Give Pro and send", "alerts@health.example"} {
		if !strings.Contains(page, want) {
			t.Errorf("the question does not say %q", want)
		}
	}

	if len(r.repo.free) != 0 || len(r.mail.sent) != 0 {
		t.Fatal("the question itself gave or sent something")
	}

	if to, err := r.press("do", "give", "email", "ada@example.com", "last", "2026-10-31", "note", "helped us test"); err != nil || to != "redirect "+freeProPath+"?done=given" {
		t.Fatalf("%q, %v", to, err)
	}

	r.run()

	if f := r.one(); !f.StartedAt.IsZero() || len(r.mail.sent) != 0 {
		t.Fatal("it started, or an email went out, without anybody signing in")
	}

	cookie, s := r.signIn("ada@example.com")
	if s.Plan != Pro {
		t.Fatalf("after the first sign-in the plan is %s", s.Plan)
	}

	// All that Pro has works, whether or not it can be bought here.
	if _, err := r.h.Keys.Create(t.Context(), s.TeamID, s.Plan, "ci"); err != nil {
		t.Errorf("an API key: %v", err)
	}

	bill := r.pages(cookie, "/app/billing")
	for _, want := range []string{"31 October 2026", "it never turns into a charge", "alerts for 3 services"} {
		if !strings.Contains(bill, want) {
			t.Errorf("Billing does not say %q", want)
		}
	}

	if strings.Contains(r.pages(cookie, "/app"), "free-pro-note") {
		t.Error("the overview speaks of the end four weeks before it")
	}

	// Two weeks before the end the overview says so.
	r.clk.add(20 * 24 * time.Hour)

	if home := r.pages(cookie, "/app"); !strings.Contains(home, "Your free Pro ends after 31 October 2026") {
		t.Error("the overview does not say that it ends")
	}

	// The last day counts whole.
	r.clk.add(time.Date(2026, 10, 31, 23, 59, 0, 0, time.UTC).Sub(r.clk.now()))
	r.run()

	if p := r.repo.plan(s.TeamID); p != "pro" {
		t.Fatalf("on the last day the plan is %s", p)
	}

	r.clk.add(time.Minute)
	r.run()
	r.run()

	if p := r.repo.plan(s.TeamID); p != "free" {
		t.Fatalf("after the last day the plan is %s", p)
	}

	if f := r.one(); f.EndedBy != store.FreeProByDate {
		t.Errorf("ended by %q", f.EndedBy)
	}

	cookie, _ = r.signIn("ada@example.com")
	if home := r.pages(cookie, "/app"); !strings.Contains(home, "Your free Pro ended on 31 October 2026") {
		t.Error("the overview does not say that it ended")
	}
}

// An address with an account has it at once.
func TestFreeProForAnAccountIsOnAtOnce(t *testing.T) {
	r := newFreeRig(t)
	cookie, s := r.signIn("ada@example.com")

	if _, err := r.press("do", "give", "email", "ada@example.com", "last", "2026-12-31"); err != nil {
		t.Fatal(err)
	}

	if p := r.repo.plan(s.TeamID); p != "pro" {
		t.Fatalf("the plan is %s", p)
	}

	if !strings.Contains(r.pages(cookie, "/app/billing"), "31 December 2026") {
		t.Error("Billing does not name the last day")
	}

	if !strings.Contains(r.show(""), "On since 4 Oct 2026") {
		t.Error("the list does not say since when")
	}
}

// An account that somebody else made for the address, by inviting it, proves
// nothing: only a sign-in does.
func TestFreeProWaitsForASignInNotForAnAccount(t *testing.T) {
	r := newFreeRig(t)

	if _, err := r.repo.CreateUser(t.Context(), "ada@example.com", "", "", r.clk.now()); err != nil {
		t.Fatal(err)
	}

	if _, err := r.press("do", "give", "email", "ada@example.com", "last", "2026-12-31"); err != nil {
		t.Fatal(err)
	}

	r.run()

	if f := r.one(); !f.StartedAt.IsZero() {
		t.Fatal("it started for an account nobody signed in to")
	}
}

func TestFreeProIsForOperatorsOnly(t *testing.T) {
	r := newFreeRig(t)
	r.admin, r.as = r.signIn("ada@example.com")

	if out, err := r.press("do", "give", "email", "ada@example.com", "last", "2026-12-31"); statusOf(err) != 404 {
		t.Errorf("a customer's press: %v, %.80s", err, out)
	}

	ex := exchange(r.admin, nil)
	if _, err := r.req(r.h.AdminFreePro, ex, ""); statusOf(err) != 404 {
		t.Errorf("a customer's look: %v", err)
	}

	r = newFreeRig(t)
	r.as = &Session{CSRF: "wrong"}

	if _, err := r.press("do", "give", "email", "ada@example.com", "last", "2026-12-31"); statusOf(err) != 403 {
		t.Errorf("a form without its token: %v", err)
	}

	if len(r.repo.free) != 0 {
		t.Error("something was given")
	}
}

func TestFreeProRefusals(t *testing.T) {
	r := newFreeRig(t)

	for name, c := range map[string]struct{ email, last, note, want string }{
		"no address":        {"ada", "2026-12-31", "", "Type one email address"},
		"two addresses":     {"ada@example.com, bob@example.com", "2026-12-31", "", "Type one email address"},
		"a day that passed": {"ada@example.com", "2026-10-03", "", "The last day has passed"},
		"too far":           {"ada@example.com", "2027-10-06", "", "within a year"},
		"no day":            {"ada@example.com", "", "", "Pick the last day"},
		"a long note":       {"ada@example.com", "2026-12-31", strings.Repeat("a", 301), "The note is too long"},
	} {
		for _, do := range []string{"review", "give", "give-mail"} {
			page, err := r.press("do", do, "email", c.email, "last", c.last, "note", c.note)
			if err == nil || !strings.Contains(page, c.want) || !strings.Contains(page, `value="`+c.email+`"`) {
				t.Errorf("%s, %s: %v; the page does not say %q beside what was typed", name, do, err, c.want)
			}
		}
	}

	// Today is a day.
	if _, err := r.press("do", "give", "email", "a@example.com", "last", "2026-10-04"); err != nil {
		t.Errorf("today: %v", err)
	}

	// One at a time for an address, and three in all.
	if page, err := r.press("do", "review", "email", "a@example.com", "last", "2026-12-31"); statusOf(err) != 409 || !strings.Contains(page, "has Pro for free already") {
		t.Errorf("a second one: %v", err)
	}

	for _, e := range []string{"b@example.com", "c@example.com"} {
		if _, err := r.press("do", "give", "email", e, "last", "2026-12-31"); err != nil {
			t.Fatal(err)
		}
	}

	if page, err := r.press("do", "give", "email", "d@example.com", "last", "2026-12-31"); statusOf(err) != 409 || !strings.Contains(page, "All 3 places are taken") {
		t.Errorf("a fourth one: %v", err)
	}

	if strings.Contains(r.show(""), "Give Pro free</a>") {
		t.Error("the page offers to give another one")
	}

	if len(r.repo.free) != 3 {
		t.Errorf("%d were given", len(r.repo.free))
	}
}

// A subscription and a free Pro never take the plan from each other.
func TestFreeProAndAPaymentLeaveEachOtherAlone(t *testing.T) {
	give := func(f *paidFlow) uint64 {
		f.t.Helper()

		f.h.FreePros.limit = 5

		id, err := f.h.FreePros.Give(f.t.Context(), "ada@example.com", "", "", f.clk.now().AddDate(0, 2, 0))
		if err != nil {
			f.t.Fatal(err)
		}

		return id
	}

	end := func(f *paidFlow, id uint64) {
		f.t.Helper()

		if _, err := f.h.FreePros.end(f.t.Context(), id, store.FreeProByAdmin); err != nil {
			f.t.Fatal(err)
		}
	}

	t.Run("somebody who pays is not given it", func(t *testing.T) {
		f := newPaidFlow(t)
		f.h.FreePros.limit = 5
		f.ok("subscription.active", "active", 30)

		if _, err := f.h.FreePros.Give(t.Context(), "ada@example.com", "", "", f.clk.now().AddDate(0, 2, 0)); !errors.Is(err, errFreeProPays) {
			t.Errorf("%v", err)
		}
	})

	t.Run("bought while it is free, then it ends", func(t *testing.T) {
		f := newPaidFlow(t)
		id := give(f)
		f.ok("subscription.active", "active", 30)

		if page := f.pages(f.cookie, "/app/billing"); strings.Contains(page, `id="free-pro"`) || !strings.Contains(page, "Paid through") {
			t.Error("Billing speaks of the free Pro to somebody who pays")
		}

		if pays, err := f.h.FreePros.pays(t.Context(), "ada@example.com"); err != nil || !pays {
			t.Errorf("the email about a free Pro may go to somebody who pays: %v", err)
		}

		end(f, id)

		if p := f.repo.plan(f.s.TeamID); p != "pro" {
			t.Errorf("the end of the free Pro took the plan that is paid for: %s", p)
		}

		f.ok("subscription.cancelled", "cancelled", 0)

		if p := f.repo.plan(f.s.TeamID); p != "free" {
			t.Errorf("after the subscription the plan is %s", p)
		}
	})

	t.Run("the subscription ends first", func(t *testing.T) {
		f := newPaidFlow(t)
		id := give(f)
		f.ok("subscription.active", "active", 30)
		f.ok("subscription.cancelled", "cancelled", 0)

		if p := f.repo.plan(f.s.TeamID); p != "pro" {
			t.Fatalf("the payment event took the free Pro: %s", p)
		}

		// A payment that never went through changes nothing either.
		f.ok("subscription.failed", "failed", 0)

		if p := f.repo.plan(f.s.TeamID); p != "pro" {
			t.Fatalf("a failed payment took the free Pro: %s", p)
		}

		end(f, id)

		if p := f.repo.plan(f.s.TeamID); p != "free" {
			t.Errorf("after both the plan is %s", p)
		}
	})

	t.Run("a plan that fell in between is put back", func(t *testing.T) {
		f := newPaidFlow(t)
		give(f)

		_ = f.repo.SetTeamPlan(t.Context(), f.s.TeamID, "free")

		if err := f.h.FreePros.Run(t.Context()); err != nil {
			t.Fatal(err)
		}

		if p := f.repo.plan(f.s.TeamID); p != "pro" {
			t.Errorf("the plan is %s", p)
		}
	})
}

// It can be bought, to keep it, once the trial covers the days that are left.
func TestFreeProCanBeKeptByBuying(t *testing.T) {
	f := newPaidFlow(t)
	f.h.FreePros.limit = 5

	if _, err := f.h.FreePros.Give(t.Context(), "ada@example.com", "", "", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}

	page := f.pages(f.cookie, "/app/billing")
	if strings.Contains(page, "/app/billing/checkout") || !strings.Contains(page, "From 18 October 2026 you can subscribe here") {
		t.Error("four weeks before the end: it is for sale, or the page does not say from when")
	}

	f.clk.add(14 * 24 * time.Hour)

	if page = f.pages(f.cookie, "/app/billing"); !strings.Contains(page, "Keep Pro") || !strings.Contains(page, "/app/billing/checkout") {
		t.Error("two weeks before the end it can't be bought")
	}
}

// The email goes out on a press, once for each last day, and is the one that
// was shown.
func TestFreeProEmailIsTheOneThatWasShown(t *testing.T) {
	r := newFreeRig(t)
	r.h.Outbox.contact = "hello@health.example"
	in := []string{"email", "ada@example.com", "last", "2026-12-31", "note", "a private word", "send", "1", "words", "Thank you <b>Ada</b>.\r\n\r\nYou found the bug."}

	page, err := r.press(append([]string{"do", "review"}, in...)...)
	if err != nil {
		t.Fatal(err)
	}

	if to, err := r.press(append([]string{"do", "give-mail"}, in...)...); err != nil || !strings.HasSuffix(to, "done=mailed") {
		t.Fatalf("%q, %v", to, err)
	}

	if len(r.mail.sent) != 1 {
		t.Fatalf("%d emails", len(r.mail.sent))
	}

	m := r.mail.sent[0]

	// The page escapes the text, and its frame the document; nothing else may
	// differ but that the document's links lead nowhere there.
	shown := htmlpkg.UnescapeString(page)
	if m.To != "ada@example.com" || !strings.Contains(shown, `<pre dir="auto">`+m.Text+"</pre>") || !strings.Contains(shown, `<b dir="auto">`+m.Subject+"</b>") {
		t.Errorf("the page did not show what was sent:\n%s", m.Text)
	}

	_, frame, _ := strings.Cut(page, `srcdoc="`)
	frame, _, _ = strings.Cut(frame, `"`)

	if frame = htmlpkg.UnescapeString(frame); frame != hrefs.ReplaceAllString(m.HTML, "") || strings.Contains(frame, "href") || !strings.Contains(frame, "<table") {
		t.Error("the frame does not hold the email that was sent, or a link in it leads somewhere")
	}

	if !strings.Contains(page, `sandbox="allow-same-origin"`) {
		t.Error("the frame may run scripts")
	}

	for _, want := range []string{"31 December 2026", "never turns into a charge", "https://health.example/signin", "calls a month", "gave Pro to this address",
		"Thank you <b>Ada</b>.\n\nYou found the bug.", "Reply to this email"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("the email does not say %q", want)
		}
	}

	if m.ReplyTo != "hello@health.example" || m.Preheader == "" || !strings.Contains(m.HTML, m.Preheader) || !strings.Contains(m.HTML, "Thank you &lt;b&gt;Ada") {
		t.Errorf("answers go to %q, an inbox shows %q", m.ReplyTo, m.Preheader)
	}

	if strings.Contains(m.Text+m.HTML, "private word") {
		t.Error("the note is in the email")
	}

	id := idText(r.one().ID)

	if _, err := r.press("do", "mail", "id", id); statusOf(err) != 409 || len(r.mail.sent) != 1 {
		t.Errorf("a second press: %v, %d emails", err, len(r.mail.sent))
	}

	// A new last day may be told, in words that say what it is.
	if _, err := r.press("do", "change", "id", id, "last", "2027-01-31", "note", ""); err != nil {
		t.Fatal(err)
	}

	if len(r.mail.sent) != 1 {
		t.Error("changing the day sent an email by itself")
	}

	if page := r.show("do=mail&id=" + id); !strings.Contains(page, "More time with Pro, free through 31 January 2027") {
		t.Error("the page does not show the email about the new day")
	}

	if _, err := r.press("do", "mail", "id", id); err != nil || !strings.Contains(r.mail.last().Text, "It was 31 December 2026.") {
		t.Errorf("%v, %q", err, r.mail.last().Subject)
	}
}

func TestFreeProEmailThatFailsCanBeSentAgain(t *testing.T) {
	r := newFreeRig(t)
	r.mail.down = errors.New("mail is down")

	if to, err := r.press("do", "give-mail", "email", "ada@example.com", "last", "2026-12-31", "words", "You found the bug."); err != nil || !strings.HasSuffix(to, "done=unsent") {
		t.Fatalf("%q, %v", to, err)
	}

	r.mail.down = nil

	if _, err := r.press("do", "mail", "id", idText(r.one().ID)); err != nil || len(r.mail.sent) != 1 {
		t.Errorf("%v, %d emails", err, len(r.mail.sent))
	}

	if !strings.Contains(r.mail.last().Text, "You found the bug.") {
		t.Error("the words were lost with the send that failed")
	}
}

// Without an email the question says so, and what comes back to the form is
// what was typed.
func TestFreeProWithoutAnEmail(t *testing.T) {
	r := newFreeRig(t)
	in := []string{"email", "ada@example.com", "last", "2026-12-31", "words", "Two\nlines"}

	page, err := r.press(append([]string{"do", "review"}, in...)...)
	if err != nil || strings.Contains(page, "<iframe") || strings.Contains(page, "Give Pro and send") || !strings.Contains(page, "No email goes out.") {
		t.Errorf("%v; the question shows an email, or does not say that none goes out", err)
	}

	if page, _ = r.press(append([]string{"do", "edit"}, in...)...); strings.Contains(page, `name="send" value="1" checked`) || !strings.Contains(page, "\nTwo\nlines</textarea>") {
		t.Error("the form forgot what was typed")
	}

	if page, _ = r.press("do", "review", "email", "ada@example.com", "last", "2026-12-31", "words", strings.Repeat("é", freeProWordMax+1)); !strings.Contains(page, "Your words are too long") {
		t.Error("too many words are taken")
	}

	if page = r.show("do=give"); !strings.Contains(page, `name="send" value="1" checked`) || !strings.Contains(page, `data-day="2027-01-04"`) {
		t.Error("the form does not start with an email, or offers no 3 months")
	}
}

// The email says why it came, each time in words that are true.
func TestFreeProEmailInEachCase(t *testing.T) {
	end := time.Date(2027, 3, 27, 0, 0, 0, 0, time.UTC)
	f := store.FreePro{Email: "ada@example.com", EndsAt: end}
	l := freeProLetter{SignIn: "https://health.example/signin"}

	first := freeProMail(f, l)
	if first.Subject != "Pro is yours, free through 26 March 2027" || strings.Contains(first.Text, "Hi ") || strings.Contains(first.Text, "Reply") ||
		!strings.Contains(first.Text, "Pro is our paid plan") || !strings.Contains(first.Text, "\nOpenSI Health\n\n--\n") {
		t.Errorf("with nothing known:\n%s", first.Text)
	}

	l.Name, l.From = "Ada", "Grace Hopper"
	if m := freeProMail(f, l); !strings.HasPrefix(m.Text, "Hi Ada,\n\n") || !strings.Contains(m.Text, "\nGrace Hopper\nOpenSI Health\n") ||
		!strings.Contains(m.Text, "because Grace Hopper at OpenSI Health gave Pro to this address") {
		t.Errorf("with both names:\n%s", m.Text)
	}

	if !strings.Contains(first.Text, "free through 26 March 2027 (UTC)") {
		t.Errorf("the last day has no time zone:\n%s", first.Text)
	}

	// Later than first said: whoever never signed in still has to.
	f.MailedAt, f.MailUntil = end.AddDate(0, -3, 0), end.AddDate(0, 0, -7)
	if m := freeProMail(f, l); !strings.Contains(m.Preheader, "Sign in") {
		t.Errorf("before the first sign-in an inbox shows %q", m.Preheader)
	}

	f.StartedAt = f.MailedAt
	if m := freeProMail(f, l); !strings.Contains(m.Preheader, "nothing to do") {
		t.Errorf("after it an inbox shows %q", m.Preheader)
	}

	f.MailUntil = end.AddDate(0, 0, 7)
	if m := freeProMail(f, l); m.Subject != "Your free Pro now runs through 26 March 2027" || !strings.Contains(m.Text, "It was going to run through 2 April 2027.") || strings.Contains(m.Text, "More time") {
		t.Errorf("a last day that came closer:\n%s", m.Text)
	}
}

func TestNamesThatCanBeWrittenTo(t *testing.T) {
	for name, want := range map[string][2]string{
		"Ada Lovelace": {"Ada", "Ada Lovelace"}, "ada": {"", ""}, "gajendra1512": {"", ""}, "ACME": {"", ""}, "Jo": {"Jo", "Jo"},
		"Anne-Marie O’Neil": {"Anne-Marie", "Anne-Marie O’Neil"}, "José": {"José", "José"}, "सीता शर्मा": {"सीता", "सीता शर्मा"},
		"": {"", ""}, "A": {"", ""}, "https://evil.example": {"", ""}, "Ada <x>": {"Ada", ""}, "Win a free Prize now today": {"Win", ""},
	} {
		if got := [2]string{firstName(name), fullName(name)}; got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
}

// Somebody on the waitlist who has Pro for free is not told that it can be
// bought, and is left out of the operators' own email to the list.
func TestFreeProAndTheWaitlist(t *testing.T) {
	r := newFreeRig(t)

	for _, e := range []string{"ada@example.com", "bob@example.com"} {
		if err := r.repo.InsertWaitlist(t.Context(), e, FeaturePlanPro, "/pricing", "", true, r.clk.now()); err != nil {
			t.Fatal(err)
		}
	}

	row := idText(r.repo.launch.rows[0].ID)

	form := r.show("do=give&waitlist=" + row)
	if !strings.Contains(form, `value="ada@example.com"`) || !strings.Contains(form, "On the waitlist") {
		t.Error("the form is not filled in from the waitlist")
	}

	if _, err := r.press("do", "give", "email", "ada@example.com", "last", "2026-12-31"); err != nil {
		t.Fatal(err)
	}

	pending := func() string {
		rows, err := r.repo.WaitlistPending(t.Context(), []string{FeaturePlanPro}, 0, 10)
		if err != nil {
			t.Fatal(err)
		}

		var out []string
		for _, w := range rows {
			out = append(out, w.Email)
		}

		return strings.Join(out, " ")
	}

	if got := pending(); got != "bob@example.com" {
		t.Errorf("owed a notice: %q", got)
	}

	// Ended before anybody was written to: the notice is owed again.
	id := idText(r.one().ID)

	if _, err := r.press("do", "end", "id", id); err != nil {
		t.Fatal(err)
	}

	if got := pending(); got != "ada@example.com bob@example.com" {
		t.Errorf("after the end, owed a notice: %q", got)
	}

	// Told by our own email: nothing more is owed, also after the end.
	if _, err := r.press("do", "give-mail", "email", "ada@example.com", "last", "2026-12-31"); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(r.mail.last().Text, "You asked us to tell you about Pro.") {
		t.Error("the email does not say why they got it")
	}

	if _, err := r.press("do", "end", "id", idText(r.one().ID)); err != nil {
		t.Fatal(err)
	}

	if got := pending(); got != "bob@example.com" {
		t.Errorf("after our email, owed a notice: %q", got)
	}
}

func TestWaitlistPageOffersFreePro(t *testing.T) {
	r := newLaunchRig(t, func(d *Deps) { d.Billing, d.FreeProLimit = BillingConfig{}, 5 })

	for _, e := range []string{"ada@example.com", "bob@example.com"} {
		if err := r.repo.InsertWaitlist(t.Context(), e, FeaturePlanPro, "/pricing", "", true, r.clk.now()); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := r.h.FreePros.Give(t.Context(), "ada@example.com", "", "", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}

	cookie, _ := r.signIn("root@example.com")

	out, err := r.req(r.h.AdminWaitlist, exchange(cookie, nil), "")
	if err != nil {
		t.Fatal(err)
	}

	page := bodyOf(out)
	if !strings.Contains(page, `Has <a href="/admin/free-pro">Pro for free</a> until 31 Dec 2026.`) || strings.Count(page, "do=give&amp;waitlist=") != 1 {
		t.Error("the list does not say who has it, or offers it to them again")
	}

	if strings.Contains(page, "list=plan_pro&amp;to=1") || !strings.Contains(page, "list=plan_pro&amp;to=2") {
		t.Error("the list offers to write to somebody who has Pro for free")
	}
}

func TestFreeProStepsAreInTheAuditLog(t *testing.T) {
	r := newFreeRig(t)
	log := &fakeAuditRepo{users: r.repo}
	r.h.d.Audit = NewAudit(log, 0, r.clk.now, nil)
	r.h.FreePros.audit = r.h.d.Audit
	_, s := r.signIn("ada@example.com")

	id := func() string { return idText(r.one().ID) }

	for _, step := range [][]string{
		{"do", "give-mail", "email", "ada@example.com", "last", "2026-12-31", "note", "a private word"},
		{"do", "change", "id", "", "last", "2027-01-31"},
		{"do", "end", "id", ""},
	} {
		if step[2] == "id" {
			step[3] = id()
		}

		if _, err := r.press(step...); err != nil {
			t.Fatal(err)
		}
	}

	var said []string

	for _, row := range log.rows {
		if row.Action == ActSignin {
			continue
		}

		if strings.Contains(row.Detail, "private word") || strings.Contains(row.Detail, "ada@") {
			t.Errorf("the log holds the note or the address: %s", row.Detail)
		}

		if row.Action == ActPlanChanged && (row.TeamID != s.TeamID || row.ActorUserID != 0) {
			t.Errorf("the plan's change belongs to %d, by %d", row.TeamID, row.ActorUserID)
		}

		said = append(said, describe(row))
	}

	want := []string{
		"The plan changed from Free to Pro: Pro was given to this account for free.",
		`Gave Pro for free to “a***@example.com”.`,
		`Emailed “a***@example.com” about their free Pro.`,
		`Changed the free Pro of “a***@example.com”.`,
		"The plan changed from Pro to Free: the free Pro is over.",
		`Ended the free Pro of “a***@example.com”.`,
	}

	if strings.Join(said, "\n") != strings.Join(want, "\n") {
		t.Errorf("the log says\n%s\nwant\n%s", strings.Join(said, "\n"), strings.Join(want, "\n"))
	}
}

func TestFreeProLimitSetting(t *testing.T) {
	for raw, want := range map[string]int{"": DefaultFreeProLimit, " 25 ": 25, "0": 0, "-1": DefaultFreeProLimit, "ten": DefaultFreeProLimit} {
		if got := freeProLimit(raw, nopLogger{}); got != want {
			t.Errorf("%q is %d, want %d", raw, got, want)
		}
	}
}

func TestFreeProIsForgottenAYearAfterItsEnd(t *testing.T) {
	r := newFreeRig(t)

	if _, err := r.press("do", "give", "email", "ada@example.com", "last", "2026-10-31"); err != nil {
		t.Fatal(err)
	}

	r.clk.add(30 * 24 * time.Hour)
	r.run()

	for _, c := range []struct{ days, left int }{{300, 1}, {70, 0}} {
		r.clk.add(time.Duration(c.days) * 24 * time.Hour)

		if _, err := r.h.FreePros.Prune(t.Context()); err != nil || len(r.repo.free) != c.left {
			t.Errorf("%d rows are left, %v; want %d", len(r.repo.free), err, c.left)
		}
	}
}

// An operator changes how many can have it on the page itself: no setting and
// no restart. A lower number ends nobody's.
func TestFreeProPlacesAreSetOnThePage(t *testing.T) {
	r := newFreeRig(t)
	log := &fakeAuditRepo{users: r.repo}
	r.h.d.Audit = NewAudit(log, 0, r.clk.now, nil)

	page := r.show("")
	for _, want := range []string{"3 at a time", `value="3"`, fmt.Sprintf("at most %d alert emails a day", SiteMails), fmt.Sprintf("The last %d are kept for those who pay.", PaidMails), "Slack, Discord, Google Chat and webhooks aren’t limited by that"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not say %q", want)
		}
	}

	if strings.Contains(page, "FREE_PRO_LIMIT") || strings.Contains(page, `id="places" open`) {
		t.Error("the page still sends the operator to the server's settings, or opens the part by itself")
	}

	for _, bad := range []string{"", "-1", "1001", "3.5", "many", "99999999999999999999"} {
		page, err := r.press("do", "places", "places", bad)
		if err != nil || !strings.Contains(page, "Type a whole number from 0 to 1,000.") || !strings.Contains(page, `id="places" open`) || r.repo.places != nil {
			t.Errorf("%q: %v, stored %v", bad, err, r.repo.places)
		}
	}

	if _, err := r.press("do", "places", "places", " 1 "); err != nil || r.repo.places == nil || *r.repo.places != 1 {
		t.Fatalf("it was not kept: %v, %v", r.repo.places, err)
	}

	give := func(email string) string {
		// A refusal comes with its status, and with the page.
		page, _ := r.press("do", "give", "email", email, "last", "2026-12-31")

		return page
	}

	give("ada@example.com")

	if page := give("grace@example.com"); !strings.Contains(page, "The one place is taken") || len(r.repo.free) != 1 {
		t.Errorf("a second one was given of one place, or the refusal is not said: %d", len(r.repo.free))
	}

	if page := r.show(""); !strings.Contains(page, "The one place is taken. End it, or allow more.") || !strings.Contains(page, `id="places" open`) {
		t.Error("a full list does not offer to allow more")
	}

	if _, err := r.press("do", "places", "places", "0"); err != nil || !r.one().EndedAt.IsZero() {
		t.Errorf("a lower number ended one that was open: %v", err)
	}

	if page := give("grace@example.com"); !strings.Contains(page, "The number of places is 0") {
		t.Error("with no place it does not say so")
	}

	// A database that is away: no word of its own on the page, and the page
	// still stands.
	away := errors.New("Error 1290 10.0.0.5 read-only")
	for _, lost := range []*error{&r.repo.placesErr, &r.repo.placesReadErr} {
		*lost = away

		page, err := r.press("do", "places", "places", "3")
		if err == nil || !strings.Contains(page, "Something went wrong on our side") || !strings.Contains(page, `id="places"`) || strings.Contains(page, "10.0.0.5") {
			t.Errorf("without a database: %v\n%.300s", err, page)
		}

		*lost = nil
	}

	if _, err := r.press("do", "places", "places", "50"); err != nil {
		t.Fatal(err)
	}

	if give("grace@example.com"); len(r.repo.free) != 2 {
		t.Error("with places again none was given")
	}

	// Once more to the same number changes nothing, and the log says so by
	// saying nothing.
	if _, err := r.press("do", "places", "places", "50"); err != nil {
		t.Fatal(err)
	}

	var said []string

	for _, row := range log.rows {
		if row.Action == ActFreeProPlaces && row.Outcome == OutcomeOK {
			said = append(said, describe(row))
		}
	}

	if want := "Changed how many can have Pro for free, “3 to 1”.|Changed how many can have Pro for free, “1 to 0”.|Changed how many can have Pro for free, “0 to 50”."; strings.Join(said, "|") != want {
		t.Errorf("the log says %s", strings.Join(said, "|"))
	}
}
